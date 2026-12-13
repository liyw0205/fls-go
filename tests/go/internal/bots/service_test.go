package bots

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"github.com/go-telegram/bot/models"
	"github.com/gorilla/websocket"
)

func TestTelegramActualProtocolBindingAtomicCursorAndUnknownRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { database.Close() }()
	ops := operations.New(database)
	service := New(database, ops)
	request := func(n int) operations.Request {
		key := fmt.Sprintf("%032x", n)
		return operations.Request{Principal: "admin", RequestID: key, Key: key}
	}
	wait := func(label string, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timeout:", label)
	}
	list, err := service.List(ctx)
	if err != nil || len(list) != 3 || !list[0].Available || list[0].Configured || !list[1].Available || list[1].Configured || !list[2].Available || list[2].Configured {
		t.Fatal("capabilities", list, err)
	}
	var mu sync.Mutex
	var updates []*models.Update
	var offsets []int64
	var texts []string
	var sent atomic.Int32
	var conflict atomic.Bool
	entered := make(chan struct{})
	notifyPoll := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/bot123:abcdefghijklmnopqrst/") {
			t.Error("wrong protocol target")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			fmt.Fprint(w, `{"ok":true,"result":{"id":123,"is_bot":true,"first_name":"FLS","username":"fls_test_bot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			if conflict.Load() {
				w.WriteHeader(409)
				fmt.Fprint(w, `{"ok":false,"error_code":409,"description":"private-token"}`)
				return
			}
			if err := r.ParseMultipartForm(4096); err != nil {
				t.Error("getUpdates form", err)
				w.WriteHeader(400)
				return
			}
			defer r.MultipartForm.RemoveAll()
			offset, _ := strconv.ParseInt(r.FormValue("offset"), 10, 64)
			mu.Lock()
			offsets = append(offsets, offset)
			result := []*models.Update{}
			for _, update := range updates {
				if update.ID >= offset {
					result = append(result, update)
				}
			}
			mu.Unlock()
			select {
			case notifyPoll <- struct{}{}:
			default:
			}
			if len(result) == 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(40 * time.Millisecond):
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var input struct {
				Chat string `json:"chat_id"`
				Text string `json:"text"`
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Chat != "10" {
				t.Error("reply identity")
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			texts = append(texts, input.Text)
			mu.Unlock()
			if sent.Add(1) == 4 {
				close(entered)
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":1}}`)
		default:
			t.Error("unexpected Bot API", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	value := "123:abcdefghijklmnopqrst"
	input := Input{Revision: 1, Configuration: Configuration{APIBase: server.URL, Users: []string{"7"}, Chats: []string{"10"}}, Token: notify.Patch{Mode: "replace", Value: &value}}
	first, err := service.Write(ctx, request(1), input)
	if err != nil || first.State != "succeeded" || strings.Contains(string(first.Result), value) {
		t.Fatal("configuration", first, err)
	}
	if again, err := service.Write(ctx, request(1), input); err != nil || again.ID != first.ID {
		t.Fatal("original configuration", again, err)
	}
	if _, err = service.Write(ctx, request(2), input); !errors.Is(err, operations.ErrStale) {
		t.Fatal("stale configuration", err)
	}
	var cipher []byte
	if err = database.DB.QueryRowContext(ctx, "SELECT token_cipher FROM bots WHERE kind='telegram'").Scan(&cipher); err != nil || strings.Contains(string(cipher), value) {
		t.Fatal("plaintext token", err)
	}
	if _, err = database.OpenSecret("bots", "qq", "token", cipher); err == nil {
		t.Fatal("token crosses adapters")
	}
	if _, err = database.DB.ExecContext(ctx, "CREATE TRIGGER fail_bot_receipt BEFORE INSERT ON operation_events BEGIN SELECT RAISE(ABORT,'forced'); END"); err != nil {
		t.Fatal(err)
	}
	input.Revision = 2
	input.Enabled = true
	input.Token = notify.Patch{Mode: "keep"}
	if _, err = service.Write(ctx, request(3), input); err == nil {
		t.Fatal("failed receipt committed configuration")
	}
	state, _ := service.Get(ctx)
	if state.Revision != 2 || state.Enabled {
		t.Fatal("configuration transaction did not roll back", state)
	}
	if _, err = database.DB.ExecContext(ctx, "DROP TRIGGER fail_bot_receipt"); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Write(ctx, request(4), input); err != nil {
		t.Fatal(err)
	}
	start := func() (*jobs.Service, context.CancelFunc, chan struct{}) {
		t.Helper()
		queue, err := jobs.New(database, ops, jobs.Options{Workers: 1, PerKindLimit: map[string]int{CommandKind: operations.MaxOperations}})
		if err != nil {
			t.Fatal(err)
		}
		if err = queue.Register(TestKind, service.TestHandler); err != nil {
			t.Fatal(err)
		}
		if err = queue.Register(CommandKind, service.CommandHandler); err != nil {
			t.Fatal(err)
		}
		if err = queue.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if err = queue.Start(); err != nil {
			t.Fatal(err)
		}
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); service.Run(run, queue) }()
		return queue, stop, done
	}
	queue, stop, done := start()
	defer func() { stop(); <-done; queue.Stop(context.Background()); queue.Wait() }()
	wait("running", func() bool { state, _ := service.Get(ctx); return state.RuntimeState == "running" })
	submission, err := service.Test(ctx, request(5), queue, 3)
	if err != nil {
		t.Fatal(err)
	}
	wait("explicit getMe test", func() bool { job, _ := queue.Get(ctx, "admin", submission.Job.ID); return job.Status == "succeeded" })
	push := func(number int64, text string, user, chat int64) {
		mu.Lock()
		updates = append(updates, &models.Update{ID: number, Message: &models.Message{ID: int(number), From: &models.User{ID: user}, Chat: models.Chat{ID: chat, Type: "private"}, Text: text}})
		mu.Unlock()
	}
	cursor := func(want int64) {
		wait("durable cursor", func() bool { state, _ := service.Get(ctx); return state.Cursor >= want })
	}
	push(1, "/status", 7, 10)
	cursor(2)
	if sent.Load() != 0 {
		t.Fatal("unbound sender obtained data")
	}
	if _, err = service.CreateBinding(ctx, request(6), 3, "8", "10"); !errors.Is(err, ErrBinding) {
		t.Fatal("non-allowlisted binding", err)
	}
	challenge, err := service.CreateBinding(ctx, request(7), 3, "7", "10")
	if err != nil || len(challenge.Code) != 32 || strings.Contains(string(challenge.Operation.Result), challenge.Code) {
		t.Fatal("one-use challenge", challenge, err)
	}
	again, err := service.CreateBinding(ctx, request(7), 3, "7", "10")
	if err != nil || again.Code != "" || again.Operation.ID != challenge.Operation.ID {
		t.Fatal("challenge replay disclosed code", again, err)
	}
	var hash []byte
	if err = database.DB.QueryRowContext(ctx, "SELECT code_hash FROM bot_binding_challenges").Scan(&hash); err != nil || strings.Contains(string(hash), challenge.Code) {
		t.Fatal("plaintext binding code", err)
	}
	push(2, "/bind "+challenge.Code, 7, 10)
	cursor(3)
	wait("binding reply", func() bool { return sent.Load() == 1 })
	state, _ = service.Get(ctx)
	if len(state.Bindings) != 1 {
		t.Fatal("binding not committed", state)
	}
	push(3, "/status", 7, 11)
	push(4, "/status", 8, 10)
	push(5, "/help@another_bot", 7, 10)
	cursor(6)
	if sent.Load() != 1 {
		t.Fatal("chat/sender allowlist or addressed command bypass")
	}
	push(6, "/help@fls_test_bot", 7, 10)
	push(7, "/tasks 1", 7, 10)
	cursor(8)
	wait("authorized replies", func() bool { return sent.Load() == 3 })
	if err = service.receive(ctx, queue, state, "fls_test_bot", updates[1]); err != nil {
		t.Fatal("duplicate update", err)
	}
	if sent.Load() != 3 {
		t.Fatal("duplicate reply")
	}
	if _, err = database.DB.ExecContext(ctx, "CREATE TRIGGER fail_bot_admission BEFORE INSERT ON jobs WHEN json_extract(NEW.input_json,'$.update_id')=8 BEGIN SELECT RAISE(ABORT,'forced'); END"); err != nil {
		t.Fatal(err)
	}
	push(8, "/status", 7, 10)
	wait("failed command admission", func() bool {
		state, _ := service.Get(ctx)
		return state.RuntimeState == "failed" && state.Code == "bot_command_pending"
	})
	state, _ = service.Get(ctx)
	mu.Lock()
	lastOffset := offsets[len(offsets)-1]
	mu.Unlock()
	if state.Cursor != 8 || lastOffset > 8 || sent.Load() != 3 {
		t.Fatal("SDK acknowledged before durable admission", state.Cursor, lastOffset, sent.Load())
	}
	if _, err = database.DB.ExecContext(ctx, "DROP TRIGGER fail_bot_admission"); err != nil {
		t.Fatal(err)
	}
	input.Revision = state.Revision
	if _, err = service.Write(ctx, request(50), input); err != nil {
		t.Fatal("explicit polling restart", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		state, stateErr := service.Get(ctx)
		page, jobsErr := queue.List(ctx, "admin", CommandKind, "", 1, 10)
		t.Fatal("interrupted reply not sent", state, stateErr, page, jobsErr)
	}
	stop()
	<-done
	var unknown jobs.Job
	wait("unknown reply", func() bool {
		page, _ := queue.List(ctx, "admin", CommandKind, "unknown", 1, 10)
		if len(page.Items) == 1 {
			unknown = page.Items[0]
			return true
		}
		return false
	})
	if strings.Contains(string(unknown.Input), challenge.Code) || strings.Contains(string(unknown.Result), value) {
		t.Fatal("private material in job")
	}
	if err = queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	queue.Wait()
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	ops = operations.New(database)
	service = New(database, ops)
	queue, stop, done = start()
	wait("restarted polling cursor", func() bool { mu.Lock(); defer mu.Unlock(); return len(offsets) > 0 && offsets[len(offsets)-1] >= 9 })
	job, err := queue.Get(ctx, "admin", unknown.ID)
	if err != nil || job.Status != "unknown" || sent.Load() != 4 {
		t.Fatal("unknown was resent after restart", job, err, sent.Load())
	}
	state, _ = service.Get(ctx)
	if state.Cursor != 9 || len(state.Bindings) != 1 {
		t.Fatal("cursor/binding persistence", state)
	}
	push(9, "/bind "+challenge.Code, 7, 10)
	push(10, "/execute arbitrary shell", 7, 10)
	cursor(11)
	if sent.Load() != 4 {
		t.Fatal("consumed code or arbitrary command executed")
	}
	if _, err = service.DeleteBinding(ctx, request(8), state.Revision, state.Bindings[0].ID); err != nil {
		t.Fatal(err)
	}
	push(11, "/status", 7, 10)
	cursor(12)
	if sent.Load() != 4 {
		t.Fatal("revoked identity obtained data")
	}
	conflict.Store(true)
	wait("conflicting consumer stopped", func() bool {
		state, _ := service.Get(ctx)
		return state.RuntimeState == "failed" && state.Code == "bot_consumer_conflict"
	})
	state, _ = service.Get(ctx)
	input.Revision = state.Revision
	input.Enabled = false
	if _, err = service.Write(ctx, request(9), input); err != nil {
		t.Fatal(err)
	}
	stop()
	<-done
	if err = queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	queue.Wait()
	state, _ = service.Get(ctx)
	if state.Enabled || state.RuntimeState != "disabled" {
		t.Fatal("disable", state)
	}
	if _, err = service.Write(ctx, request(1), Input{Revision: 1, Configuration: Configuration{APIBase: server.URL, Users: []string{"7"}, Chats: []string{"10"}}, Token: notify.Patch{Mode: "replace", Value: &value}}); err != nil {
		t.Fatal("original result after newer configuration", err)
	}
	if _, err = database.DB.ExecContext(ctx, "DELETE FROM encryption_metadata"); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(root, "secrets", "instance.key"), filepath.Join(root, "secrets", "preserved.key")); err != nil {
		t.Fatal(err)
	}
	if reopened, err := store.Open(ctx, root); !errors.Is(err, store.ErrSecretKey) {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatal("bot-only ciphertext allowed key rebinding", err)
	}
}

type qqTestTransport func(*http.Request) (*http.Response, error)

func (f qqTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type qqTestSocket struct {
	conn *websocket.Conn
	mu   sync.Mutex
	seq  atomic.Int64
}

func (s *qqTestSocket) write(value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn.WriteJSON(value)
}

func TestQQActualSDKProtocolBindingDedupeAndUnknownRecovery(t *testing.T) {
	// Isolate system CA initialization so the real SDK can dial the local TLS
	// gateway without changing trust roots for any other package test.
	if os.Getenv("FLS_QQ_PROTOCOL_CHILD") != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestQQActualSDKProtocolBindingDedupeAndUnknownRecovery$", "-test.v")
		child.Env = append(os.Environ(), "FLS_QQ_PROTOCOL_CHILD=1")
		output, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated QQ protocol: %v\n%s", err, output)
		}
		t.Log(string(output))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { database.Close() }()
	ops := operations.New(database)
	service := New(database, ops).ForKind("qq")
	request := func(n int) operations.Request {
		key := fmt.Sprintf("%032x", n)
		return operations.Request{Principal: "admin", RequestID: key, Key: key}
	}
	wait := func(label string, check func() bool) {
		t.Helper()
		until := time.Now().Add(6 * time.Second)
		for time.Now().Before(until) {
			if check() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timeout", label)
	}
	var tokens, sent atomic.Int64
	var identityStatus, identityMode, identityRequests, replyStatus, probeRequests atomic.Int64
	var sandboxProbe, missingReplyID atomic.Bool
	var block atomic.Bool
	entered := make(chan struct{}, 1)
	connections := make(chan *qqTestSocket, 8)
	var mu sync.Mutex
	var replies []string
	var fixture *httptest.Server
	fixture = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			var input map[string]string
			if json.NewDecoder(r.Body).Decode(&input) != nil || input["appId"] != "123456" || input["clientSecret"] != "qq-private-secret" {
				t.Error("wrong QQ credentials")
				w.WriteHeader(400)
				return
			}
			fmt.Fprintf(w, `{"access_token":"access-%d","expires_in":"600"}`, tokens.Add(1))
		case "/users/@me", "/gateway":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "QQBot access-") || r.Header.Get("X-Union-Appid") != "123456" {
				t.Error("wrong QQ authorization")
				w.WriteHeader(401)
				return
			}
			if r.URL.Path == "/users/@me" {
				identityRequests.Add(1)
				if status := identityStatus.Load(); status != 0 {
					w.WriteHeader(int(status))
					fmt.Fprint(w, `{"code":1,"message":"qq-private-secret"}`)
					return
				}
				switch identityMode.Load() {
				case 1:
					fmt.Fprintf(w, `{"id":"%s"}`, strings.Repeat("a", 1<<20))
					return
				case 2:
					fmt.Fprint(w, `{"id":""}`)
					return
				case 3:
					w.Header().Set("Location", "https://foreign.test/credentials")
					w.WriteHeader(http.StatusFound)
					fmt.Fprint(w, `{"id":"bot-self"}`)
					return
				case 4:
					fmt.Fprint(w, `{broken`)
					return
				case 5:
					fmt.Fprint(w, `{"id":"bot-self","bot":false}`)
					return
				}
				fmt.Fprint(w, `{"id":"bot-self","bot":true}`)
			} else {
				json.NewEncoder(w).Encode(map[string]string{"url": "wss" + strings.TrimPrefix(fixture.URL, "https") + "/ws"})
			}
		case "/ws":
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			socket := &qqTestSocket{conn: conn}
			if socket.write(map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 100}}) != nil {
				return
			}
			var login struct {
				Op   int `json:"op"`
				Data struct {
					Token   string `json:"token"`
					Intents int    `json:"intents"`
					Session string `json:"session_id"`
					Seq     int64  `json:"seq"`
				} `json:"d"`
			}
			if conn.ReadJSON(&login) != nil {
				return
			}
			if login.Op == 2 {
				if !strings.HasPrefix(login.Data.Token, "QQBot access-") || login.Data.Intents != 1<<25 {
					t.Error("invalid QQ Identify")
				}
				socket.write(map[string]any{"op": 0, "t": "READY", "s": 1, "d": map[string]string{"session_id": "fixture-session"}})
			} else {
				if login.Op != 6 || !strings.HasPrefix(login.Data.Token, "access-") || login.Data.Session != "fixture-session" || login.Data.Seq < 2 {
					t.Error("invalid QQ Resume", login.Op, login.Data.Seq)
				}
				socket.write(map[string]any{"op": 0, "t": "RESUMED", "s": login.Data.Seq, "d": map[string]any{}})
			}
			select {
			case connections <- socket:
			case <-r.Context().Done():
				return
			}
			for {
				var frame struct {
					Op   int   `json:"op"`
					Data int64 `json:"d"`
				}
				if conn.ReadJSON(&frame) != nil {
					return
				}
				if frame.Op != 1 {
					t.Error("unexpected gateway client frame", frame.Op)
					return
				}
				socket.seq.Store(frame.Data)
				if socket.write(map[string]any{"op": 11}) != nil {
					return
				}
			}
		case "/v2/users/alice/messages", "/v2/groups/g1/messages":
			var input struct {
				Content string `json:"content"`
				ID      string `json:"msg_id"`
				Type    int    `json:"msg_type"`
				Seq     int    `json:"msg_seq"`
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Type != 0 || input.Seq != 1 || input.ID == "" || input.Content == "" || !strings.HasPrefix(r.Header.Get("Authorization"), "QQBot access-") {
				t.Error("invalid QQ reply")
				w.WriteHeader(400)
				return
			}
			if strings.HasPrefix(input.ID, "probe-") {
				probeRequests.Add(1)
				if status := replyStatus.Load(); status != 0 {
					w.WriteHeader(int(status))
					fmt.Fprint(w, `{"code":1,"message":"qq-private-secret"}`)
					return
				}
				if missingReplyID.Load() {
					fmt.Fprint(w, `{}`)
					return
				}
				fmt.Fprint(w, `{"id":"probe-confirmed"}`)
				return
			}
			sent.Add(1)
			mu.Lock()
			replies = append(replies, r.URL.Path+":"+input.ID+":"+input.Content)
			mu.Unlock()
			if block.Load() {
				entered <- struct{}{}
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `{"id":"reply-confirmed"}`)
		default:
			t.Error("unexpected QQ endpoint", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer fixture.Close()
	cert := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fixture.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	target, _ := url.Parse(fixture.URL)
	transport := qqTestTransport(func(r *http.Request) (*http.Response, error) {
		expectedHost := "api.bot.qq.com"
		if sandboxProbe.Load() && r.URL.Path != "/app/getAppAccessToken" {
			expectedHost = "sandbox.api.sgroup.qq.com"
		}
		if r.URL.Host != expectedHost {
			t.Error("QQ host changed", r.URL.Path, r.URL.Host, expectedHost)
		}
		clone := r.Clone(r.Context())
		u := *r.URL
		clone.URL = &u
		clone.URL.Scheme, clone.URL.Host = target.Scheme, target.Host
		return fixture.Client().Transport.RoundTrip(clone)
	})
	service.qqHTTP = transport
	sandbox := false
	secret := "qq-private-secret"
	input := Input{Revision: 1, Enabled: true, Configuration: Configuration{AppID: "123456", Sandbox: &sandbox, Users: []string{"c2c:alice", "group:member1"}, Chats: []string{"c2c:alice", "group:g1"}}, Token: notify.Patch{Mode: "replace", Value: &secret}}
	first, err := service.Write(ctx, request(3000), input)
	if err != nil || strings.Contains(string(first.Result), secret) {
		t.Fatal("QQ configure", first, err)
	}
	if replay, err := service.Write(ctx, request(3000), input); err != nil || replay.ID != first.ID {
		t.Fatal("QQ original write", err)
	}
	if _, err := service.Write(ctx, request(3001), input); !errors.Is(err, operations.ErrStale) {
		t.Fatal("QQ stale", err)
	}
	state, err := service.Get(ctx)
	if err != nil || state.Revision != 2 {
		t.Fatal(state, err)
	}
	var cipher []byte
	if err := database.DB.QueryRow("SELECT token_cipher FROM bots WHERE kind='qq'").Scan(&cipher); err != nil || strings.Contains(string(cipher), secret) {
		t.Fatal("QQ cipher", err)
	}
	if _, err := database.OpenSecret("bots", "telegram", "token", cipher); err == nil {
		t.Fatal("QQ secret crosses adapter")
	}
	if _, err := service.CreateBinding(ctx, request(3002), 2, "alice", "c2c:alice"); !errors.Is(err, ErrInvalid) {
		t.Fatal("unscoped identity accepted", err)
	}
	if _, err := service.CreateBinding(ctx, request(3003), 2, "c2c:alice", "group:g1"); !errors.Is(err, ErrInvalid) {
		t.Fatal("cross-scene identity accepted", err)
	}
	client := service.qqProtocol(state, secret, false)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if _, err := client.AccessToken(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if tokens.Load() != 1 {
		t.Fatal("concurrent token refresh duplicated", tokens.Load())
	}
	client.InvalidateToken("access-1")
	if _, err := client.AccessToken(ctx); err != nil || tokens.Load() != 2 {
		t.Fatal("token refresh", tokens.Load(), err)
	}
	sandboxState := state
	probeSandbox := true
	sandboxState.Sandbox = &probeSandbox
	sandboxProbe.Store(true)
	if self, err := qqIdentity(ctx, service.qqProtocol(sandboxState, secret, false)); err != nil || self != "bot-self" {
		t.Fatal("sandbox identity or token host", self, err)
	}
	sandboxProbe.Store(false)
	for _, status := range []int{401, 403, 429} {
		identityStatus.Store(int64(status))
		before := identityRequests.Load()
		_, err := qqIdentity(ctx, client)
		want := map[int]string{401: "bot_unauthorized", 403: "bot_forbidden", 429: "bot_rate_limited"}[status]
		if err == nil || qqCode(err) != want || strings.Contains(err.Error(), secret) || identityRequests.Load() != before+1 {
			t.Fatal("identity rejection or automatic retry", status, err)
		}
	}
	identityStatus.Store(0)
	for mode := int64(1); mode <= 5; mode++ {
		identityMode.Store(mode)
		if _, err := qqIdentity(ctx, client); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("unsafe or unconfirmed identity accepted", mode, err)
		}
	}
	identityMode.Store(0)
	service.qqClient = client
	for _, check := range []struct {
		status int
		state  string
		code   string
	}{{401, "failed", "bot_unauthorized"}, {403, "failed", "bot_forbidden"}, {429, "failed", "bot_rate_limited"}, {408, "unknown", "bot_reply_unknown"}, {500, "unknown", "bot_reply_unknown"}} {
		replyStatus.Store(int64(check.status))
		before := probeRequests.Load()
		change, err := service.replyQQ(ctx, command{ChatID: "c2c:alice", MessageID: fmt.Sprintf("probe-%d", check.status)}, "status")
		if err != nil || change.State != check.state || change.Code != check.code || probeRequests.Load() != before+1 || strings.Contains(string(change.Result), secret) {
			t.Fatal("reply rejection, unknown or automatic retry", check.status, change, err)
		}
	}
	replyStatus.Store(0)
	missingReplyID.Store(true)
	change, err := service.replyQQ(ctx, command{ChatID: "c2c:alice", MessageID: "probe-missing-confirmation"}, "status")
	if err != nil || change.State != "unknown" || change.Code != "bot_reply_unknown" {
		t.Fatal("missing reply confirmation accepted", change, err)
	}
	missingReplyID.Store(false)
	start := func() (*jobs.Service, context.CancelFunc, chan struct{}) {
		queue, err := jobs.New(database, ops, jobs.Options{Workers: 1, PerKindLimit: map[string]int{QQCommandKind: operations.MaxOperations}})
		if err != nil {
			t.Fatal(err)
		}
		if err := queue.Register(QQTestKind, service.TestHandler); err != nil {
			t.Fatal(err)
		}
		if err := queue.Register(QQCommandKind, service.CommandHandler); err != nil {
			t.Fatal(err)
		}
		if err := queue.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if err := queue.Start(); err != nil {
			t.Fatal(err)
		}
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); service.Run(run, queue) }()
		return queue, stop, done
	}
	queue, stop, done := start()
	defer func() { stop(); <-done; queue.Stop(context.Background()); queue.Wait() }()
	connect := func() *qqTestSocket {
		t.Helper()
		select {
		case c := <-connections:
			return c
		case <-time.After(6 * time.Second):
			state, _ := service.Get(ctx)
			t.Fatal("QQ did not connect", state)
			return nil
		}
	}
	socket := connect()
	send := func(c *qqTestSocket, seq int64, id, text, user, chat string) {
		t.Helper()
		event := "C2C_MESSAGE_CREATE"
		author := map[string]string{"user_openid": user}
		data := map[string]any{"id": id, "content": text, "author": author}
		if chat != "" {
			event = "GROUP_AT_MESSAGE_CREATE"
			author = map[string]string{"member_openid": user}
			data["author"] = author
			data["group_openid"] = chat
		}
		if err := c.write(map[string]any{"op": 0, "t": event, "s": seq * 2, "d": data}); err != nil {
			t.Fatal(err)
		}
	}
	completed := func(want int64) {
		t.Helper()
		// Heartbeats acknowledge receipt, not handler completion. A subsequent
		// ignored message proves this connection's ordered worker has committed.
		marker := fmt.Sprintf("barrier-%p-%d", socket, want)
		if err := socket.write(map[string]any{"op": 0, "t": "C2C_MESSAGE_CREATE", "s": want*2 + 1, "d": map[string]any{"id": marker, "content": "/ignored", "author": map[string]string{"user_openid": "alice"}}}); err != nil {
			t.Fatal(err)
		}
		wait("gateway durable completion", func() bool {
			var count int
			return socket.seq.Load() >= want*2+1 && database.DB.QueryRow("SELECT count(*) FROM bot_messages WHERE kind='qq' AND message_id=?", marker).Scan(&count) == nil && count == 1
		})
	}
	submitted, err := service.Test(ctx, request(3010), queue, 2)
	if err != nil {
		t.Fatal(err)
	}
	wait("QQ identity test", func() bool { j, _ := queue.Get(ctx, "admin", submitted.Job.ID); return j.Status == "succeeded" })
	challenge, err := service.CreateBinding(ctx, request(3011), 2, "c2c:alice", "c2c:alice")
	if err != nil {
		t.Fatal(err)
	}
	send(socket, 2, "bind-c2c", "/bind "+challenge.Code, "alice", "")
	completed(2)
	wait("C2C reply", func() bool { return sent.Load() == 1 })
	send(socket, 3, "bind-c2c", "/status", "alice", "")
	completed(3)
	if sent.Load() != 1 {
		t.Fatal("duplicate message resent")
	}
	send(socket, 4, "same-openid", "/status", "alice", "g1")
	completed(4)
	if sent.Load() != 1 {
		t.Fatal("C2C identity authorized group sender")
	}
	if err := socket.write(map[string]any{"op": 7}); err != nil {
		t.Fatal(err)
	}
	socket = connect()
	challenge, err = service.CreateBinding(ctx, request(3012), 2, "group:member1", "group:g1")
	if err != nil {
		t.Fatal(err)
	}
	send(socket, 5, "bind-group", "/bind "+challenge.Code, "member1", "g1")
	completed(5)
	wait("group reply", func() bool { return sent.Load() == 2 })
	send(socket, 6, "list-tasks", "/tasks 1", "member1", "g1")
	completed(6)
	wait("group tasks", func() bool { return sent.Load() == 3 })
	mu.Lock()
	joined := strings.Join(replies, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "/v2/groups/g1/messages:list-tasks:Tasks:") || strings.Contains(joined, secret) || strings.Contains(joined, challenge.Code) {
		t.Fatal("reply scope or privacy", joined)
	}
	if _, err := database.DB.Exec("CREATE TRIGGER fail_qq_admission BEFORE INSERT ON jobs WHEN json_extract(NEW.input_json,'$.message_id')='failed-admission' BEGIN SELECT RAISE(ABORT,'forced'); END"); err != nil {
		t.Fatal(err)
	}
	send(socket, 7, "failed-admission", "/status", "alice", "")
	wait("failed admission stops SDK", func() bool {
		s, _ := service.Get(ctx)
		return s.RuntimeState == "failed" && s.Code == "bot_command_pending"
	})
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM bot_messages WHERE message_id='failed-admission'").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed admission advanced dedupe", count, err)
	}
	if _, err := database.DB.Exec("DROP TRIGGER fail_qq_admission"); err != nil {
		t.Fatal(err)
	}
	input.Revision = 2
	input.Token = notify.Patch{Mode: "keep"}
	if _, err := service.Write(ctx, request(3020), input); err != nil {
		t.Fatal(err)
	}
	socket = connect()
	send(socket, 2, "failed-admission", "/status", "alice", "")
	wait("explicit restart reply", func() bool { return sent.Load() == 4 })
	block.Store(true)
	send(socket, 3, "unknown-reply", "/status", "alice", "")
	select {
	case <-entered:
	case <-time.After(6 * time.Second):
		t.Fatal("unknown send did not enter")
	}
	stop()
	<-done
	var unknown jobs.Job
	wait("QQ unknown original", func() bool {
		page, _ := queue.List(ctx, "admin", QQCommandKind, "unknown", 1, 10)
		if len(page.Items) == 1 {
			unknown = page.Items[0]
			return true
		}
		return false
	})
	if strings.Contains(string(unknown.Input), secret) || strings.Contains(string(unknown.Input), challenge.Code) {
		t.Fatal("secret in QQ job")
	}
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
	service = New(database, ops).ForKind("qq")
	service.qqHTTP = transport
	block.Store(false)
	queue, stop, done = start()
	socket = connect()
	send(socket, 2, "unknown-reply", "/help", "alice", "")
	completed(2)
	original, err := queue.Get(ctx, "admin", unknown.ID)
	if err != nil || original.Status != "unknown" || sent.Load() != 5 {
		t.Fatal("unknown resent", original, err, sent.Load())
	}
	state, err = service.Get(ctx)
	if err != nil || len(state.Bindings) != 2 {
		t.Fatal("QQ binding persistence", state, err)
	}
	var c2c Binding
	for _, b := range state.Bindings {
		if b.UserID == "c2c:alice" {
			c2c = b
		}
	}
	if _, err := service.DeleteBinding(ctx, request(3021), state.Revision, c2c.ID); err != nil {
		t.Fatal(err)
	}
	socket = connect()
	send(socket, 2, "after-revoke", "/status", "alice", "")
	completed(2)
	if sent.Load() != 5 {
		t.Fatal("revoked identity obtained data", sent.Load())
	}
	input.Revision = state.Revision
	input.Enabled = false
	if _, err := service.Write(ctx, request(3022), input); err != nil {
		t.Fatal(err)
	}
	stop()
	<-done
	queue.Stop(ctx)
	queue.Wait()
	state, _ = service.Get(ctx)
	if state.Enabled || state.RuntimeState != "disabled" {
		t.Fatal("QQ disable", state)
	}
	if err := database.DB.QueryRow("PRAGMA integrity_check").Scan(&joined); err != nil || joined != "ok" {
		t.Fatal("QQ database integrity", joined, err)
	}
}
