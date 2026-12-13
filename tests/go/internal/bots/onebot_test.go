package bots

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"github.com/gorilla/websocket"
)

func TestOneBotActualReverseWebSocketAuthorizationEchoAndRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { database.Close() }()
	ops := operations.New(database)
	service := New(database, ops).ForKind("onebot-v11")
	request := func(n int) operations.Request {
		key := fmt.Sprintf("%032x", n)
		return operations.Request{Principal: "admin", RequestID: key, Key: key}
	}
	wait := func(label string, check func() bool) {
		t.Helper()
		end := time.Now().Add(5 * time.Second)
		for time.Now().Before(end) {
			if check() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timeout:", label)
	}
	secret := "onebot-private-secret"
	input := Input{Revision: 1, Enabled: true, Configuration: Configuration{SelfID: "600", Sources: []string{"127.0.0.1/32"}, Users: []string{"7"}, Chats: []string{"private:7", "group:10"}}, Token: notify.Patch{Mode: "replace", Value: &secret}}
	original, err := service.Write(ctx, request(4001), input)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := service.Write(ctx, request(4001), input)
	if err != nil || replay.ID != original.ID {
		t.Fatal("configuration replay", err)
	}
	state, err := service.Get(ctx)
	if err != nil || !state.Configured || state.Revision != 2 || !state.Available {
		t.Fatal("OneBot configuration", state, err)
	}
	var cipher []byte
	if err := database.DB.QueryRow("SELECT token_cipher FROM bots WHERE kind='onebot-v11'").Scan(&cipher); err != nil || strings.Contains(string(cipher), secret) {
		t.Fatal("OneBot secret plaintext", err)
	}
	var queue *jobs.Service
	var stop context.CancelFunc
	var done chan struct{}
	var route sync.RWMutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route.RLock()
		adapter, q := service, queue
		route.RUnlock()
		adapter.ServeOneBot(w, r, q)
	}))
	defer server.Close()
	start := func() {
		q, e := jobs.New(database, ops, jobs.Options{})
		if e != nil {
			t.Fatal(e)
		}
		if e = q.Register(OneBotTestKind, service.TestHandler); e != nil {
			t.Fatal(e)
		}
		if e = q.Register(OneBotCommandKind, service.CommandHandler); e != nil {
			t.Fatal(e)
		}
		if e = q.Recover(ctx); e != nil {
			t.Fatal(e)
		}
		if e = q.Start(); e != nil {
			t.Fatal(e)
		}
		route.Lock()
		queue = q
		route.Unlock()
		run, c := context.WithCancel(ctx)
		stop = c
		done = make(chan struct{})
		adapter := service
		go func() { defer close(done); adapter.Run(run, q) }()
		wait("OneBot accepting connection", func() bool { s, e := service.Get(ctx); return e == nil && s.RuntimeState == "connecting" })
	}
	start()
	defer func() { stop(); <-done; queue.Stop(ctx); queue.Wait() }()
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	headers := func() http.Header {
		return http.Header{"Authorization": []string{"Bearer " + secret}, "X-Self-Id": []string{"600"}, "X-Client-Role": []string{"Universal"}}
	}
	reject := func(header http.Header, url string, status int, dialer *websocket.Dialer) {
		t.Helper()
		c, r, e := dialer.DialContext(ctx, url, header)
		if c != nil {
			c.Close()
		}
		if r != nil {
			r.Body.Close()
		}
		if e == nil || r == nil || r.StatusCode != status {
			t.Fatalf("handshake: wanted %d, got %v %v", status, r, e)
		}
	}
	bad := headers()
	bad.Set("Authorization", "Bearer wrong-token")
	reject(bad, address, 401, websocket.DefaultDialer)
	bad = headers()
	bad.Add("Authorization", "Bearer "+secret)
	reject(bad, address, 401, websocket.DefaultDialer)
	bad = headers()
	bad.Set("X-Self-ID", "601")
	reject(bad, address, 400, websocket.DefaultDialer)
	bad = headers()
	bad.Set("X-Client-Role", "Event")
	reject(bad, address, 400, websocket.DefaultDialer)
	bad = headers()
	bad.Set("Origin", server.URL)
	reject(bad, address, 400, websocket.DefaultDialer)
	bad = headers()
	bad.Set("X-Forwarded-For", "127.0.0.1")
	reject(bad, address, 403, websocket.DefaultDialer)
	reject(headers(), address+"?access_token="+secret, 400, websocket.DefaultDialer)
	native := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}}
	dialer := *websocket.DefaultDialer
	dialer.NetDialContext = native.DialContext
	reject(headers(), address, 403, &dialer)
	var sent atomic.Int32
	var mode atomic.Int32
	entered := make(chan struct{}, 4)
	var socket *websocket.Conn
	var writes sync.Mutex
	var peerDone chan struct{}
	connect := func() {
		var e error
		socket, _, e = websocket.DefaultDialer.DialContext(ctx, address, headers())
		if e != nil {
			t.Fatal(e)
		}
		peer := socket
		peerDone = make(chan struct{})
		finished := peerDone
		go func() {
			defer close(finished)
			for {
				var action struct {
					Action string                     `json:"action"`
					Echo   string                     `json:"echo"`
					Params map[string]json.RawMessage `json:"params"`
				}
				if peer.ReadJSON(&action) != nil {
					return
				}
				if len(action.Echo) != 32 {
					t.Error("uncorrelated OneBot action")
					return
				}
				result := map[string]any{"echo": action.Echo, "status": "ok", "retcode": 0, "data": map[string]any{"user_id": 600, "nickname": "Fixture"}}
				if action.Action != "get_login_info" {
					if action.Action != "send_private_msg" && action.Action != "send_group_msg" {
						t.Error("unknown OneBot action", action.Action)
						return
					}
					if action.Action == "send_private_msg" && string(action.Params["user_id"]) != "7" || action.Action == "send_group_msg" && string(action.Params["group_id"]) != "10" {
						t.Error("wrong OneBot reply target")
						return
					}
					if strings.Contains(string(action.Params["message"]), secret) {
						t.Error("secret reply")
					}
					sent.Add(1)
					result["data"] = map[string]any{"message_id": -99}
					switch mode.Load() {
					case 1:
						result["status"] = "failed"
						result["retcode"] = 100
					case 2:
						result["data"] = map[string]any{}
					case 3:
						entered <- struct{}{}
						continue
					case 4:
						result["retcode"] = 100
					}
				}
				writes.Lock()
				e := peer.WriteJSON(result)
				writes.Unlock()
				if e != nil {
					return
				}
			}
		}()
		wait("real get_login_info", func() bool { s, e := service.Get(ctx); return e == nil && s.RuntimeState == "running" })
	}
	connect()
	defer func() { socket.Close(); <-peerDone }()
	reject(headers(), address, 409, websocket.DefaultDialer)
	emit := func(id, text, user, group string) {
		t.Helper()
		frame := map[string]any{"post_type": "message", "message_type": "private", "self_id": 600, "message_id": json.Number(id), "user_id": json.Number(user), "message": []map[string]any{{"type": "text", "data": map[string]string{"text": text}}}}
		if group != "" {
			frame["message_type"] = "group"
			frame["group_id"] = json.Number(group)
			frame["message"] = []map[string]any{{"type": "at", "data": map[string]string{"qq": "600"}}, {"type": "text", "data": map[string]string{"text": text}}}
		}
		writes.Lock()
		e := socket.WriteJSON(frame)
		writes.Unlock()
		if e != nil {
			t.Fatal(e)
		}
	}
	barrier := func(id string) {
		emit(id, "/ignored", "7", "")
		wait("durable message barrier", func() bool {
			var count int
			return database.DB.QueryRow("SELECT count(*) FROM bot_messages WHERE kind='onebot-v11' AND message_id=?", id).Scan(&count) == nil && count == 1
		})
	}
	jobFor := func(id, status string) jobs.Job {
		t.Helper()
		var job jobs.Job
		wait("command "+id+" "+status, func() bool {
			var jobID string
			if database.DB.QueryRow("SELECT id FROM jobs WHERE kind=? AND json_extract(input_json,'$.message_id')=?", OneBotCommandKind, id).Scan(&jobID) != nil {
				return false
			}
			var e error
			job, e = queue.Get(ctx, "admin", jobID)
			return e == nil && job.Status == status
		})
		return job
	}
	challenge, err := service.CreateBinding(ctx, request(4002), 2, "7", "private:7")
	if err != nil {
		t.Fatal(err)
	}
	emit("1", "/bind "+challenge.Code, "7", "")
	bound := jobFor("1", "succeeded")
	if strings.Contains(string(bound.Input), challenge.Code) || strings.Contains(string(bound.Input), secret) {
		t.Fatal("private input persisted")
	}
	emit("1", "/status", "7", "")
	emit("2", "/status", "8", "")
	emit("3", "/tasks 1", "7", "10")
	barrier("100")
	if sent.Load() != 1 {
		t.Fatal("duplicate or unbound identity replied", sent.Load())
	}
	challenge, err = service.CreateBinding(ctx, request(4003), 2, "7", "group:10")
	if err != nil {
		t.Fatal(err)
	}
	emit("4", "/bind "+challenge.Code, "7", "10")
	jobFor("4", "succeeded")
	emit("5", "/tasks 1", "7", "10")
	jobFor("5", "succeeded")
	test, err := service.Test(ctx, request(4004), queue, 2)
	if err != nil {
		t.Fatal(err)
	}
	wait("explicit live identity test", func() bool {
		j, e := queue.Get(ctx, "admin", test.Job.ID)
		return e == nil && j.Status == "succeeded" && strings.Contains(string(j.Result), `"self_id":"600"`)
	})
	for _, scenario := range []struct {
		id     string
		mode   int32
		status string
	}{{"6", 1, "failed"}, {"7", 2, "unknown"}, {"8", 4, "unknown"}} {
		mode.Store(scenario.mode)
		before := sent.Load()
		emit(scenario.id, "/help", "7", "")
		jobFor(scenario.id, scenario.status)
		barrier("10" + scenario.id)
		if sent.Load() != before+1 {
			t.Fatal("reply retried")
		}
	}
	mode.Store(3)
	emit("9", "/status", "7", "")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("unconfirmed action not entered")
	}
	socket.Close()
	<-peerDone
	unknown := jobFor("9", "unknown")
	stop()
	<-done
	queue.Stop(ctx)
	queue.Wait()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	ops = operations.New(database)
	route.Lock()
	service = New(database, ops).ForKind("onebot-v11")
	route.Unlock()
	mode.Store(0)
	start()
	connect()
	before := sent.Load()
	emit("9", "/help", "7", "")
	barrier("110")
	saved, err := queue.Get(ctx, "admin", unknown.ID)
	if err != nil || saved.Status != "unknown" || sent.Load() != before {
		t.Fatal("unknown replayed after reopen", saved, err)
	}
	if _, err := database.DB.Exec("CREATE TRIGGER fail_onebot_admission BEFORE INSERT ON jobs WHEN json_extract(NEW.input_json,'$.message_id')='10' BEGIN SELECT RAISE(ABORT,'forced'); END"); err != nil {
		t.Fatal(err)
	}
	emit("10", "/status", "7", "10")
	wait("admission failure stops consumer", func() bool { s, e := service.Get(ctx); return e == nil && s.RuntimeState == "failed" })
	socket.Close()
	<-peerDone
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM bot_messages WHERE kind='onebot-v11' AND message_id='10'").Scan(&count); err != nil || count != 0 {
		t.Fatal("rolled-back admission consumed event", count, err)
	}
	if _, err := database.DB.Exec("DROP TRIGGER fail_onebot_admission"); err != nil {
		t.Fatal(err)
	}
	input.Revision = 2
	input.Token = notify.Patch{Mode: "keep"}
	if _, err := service.Write(ctx, request(4005), input); err != nil {
		t.Fatal(err)
	}
	wait("explicit restart ready", func() bool { s, e := service.Get(ctx); return e == nil && s.RuntimeState == "connecting" })
	connect()
	emit("10", "/status", "7", "10")
	jobFor("10", "succeeded")
	state, err = service.Get(ctx)
	if err != nil || len(state.Bindings) != 2 {
		t.Fatal("binding persistence", state, err)
	}
	var binding string
	for _, b := range state.Bindings {
		if b.ChatID == "private:7" {
			binding = b.ID
		}
	}
	if _, err := service.DeleteBinding(ctx, request(4006), state.Revision, binding); err != nil {
		t.Fatal(err)
	}
	socket.Close()
	<-peerDone
	wait("revocation reconnect ready", func() bool {
		s, e := service.Get(ctx)
		service.mu.Lock()
		empty := service.onebotSession == nil
		service.mu.Unlock()
		return e == nil && s.RuntimeState == "connecting" && empty
	})
	connect()
	before = sent.Load()
	emit("11", "/status", "7", "")
	barrier("111")
	if sent.Load() != before {
		t.Fatal("revoked identity obtained data")
	}
	if err := database.DB.QueryRow("SELECT count(*) FROM jobs WHERE kind=? AND json_extract(input_json,'$.message_id')='11'", OneBotCommandKind).Scan(&count); err != nil || count != 0 {
		t.Fatal("revoked command admitted", count, err)
	}
	mode.Store(3)
	emit("12", "/help", "7", "10")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("bounded frame check did not enter reply")
	}
	writes.Lock()
	err = socket.WriteMessage(websocket.TextMessage, []byte(`{"padding":"`+strings.Repeat("x", (1<<20)+1)+`"}`))
	writes.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	jobFor("12", "unknown")
	socket.Close()
	<-peerDone
	input.Revision = state.Revision
	input.SelfID = "601"
	input.Enabled = false
	if _, err := service.Write(ctx, request(4007), input); err != nil {
		t.Fatal(err)
	}
	state, err = service.Get(ctx)
	if err != nil || state.Enabled || len(state.Bindings) != 0 || state.Epoch != 3 {
		t.Fatal("self identity change did not revoke", state, err)
	}
}
