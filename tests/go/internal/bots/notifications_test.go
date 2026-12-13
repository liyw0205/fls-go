package bots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"github.com/gorilla/websocket"
)

func TestBotNotificationTargetsActualProtocolsAndRevocation(t *testing.T) {
	for _, kind := range []string{"telegram", "qq", "onebot-v11"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			db, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ops := operations.New(db)
			bots := New(db, ops)
			adapter := bots.ForKind(kind)
			notifications := notify.New(db, ops)
			notifications.SetBotSender(bots)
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
					time.Sleep(time.Millisecond)
				}
				t.Fatal("timeout", label)
			}
			var sent atomic.Int32
			var mode atomic.Int32
			var mu sync.Mutex
			var body string
			record := func(text string) { mu.Lock(); body = text; mu.Unlock(); sent.Add(1) }
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/app/getAppAccessToken" {
					w.Write([]byte(`{"access_token":"sdk-token","expires_in":7200}`))
					return
				}
				var input map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&input) != nil {
					t.Error("invalid message body")
				}
				var text string
				if kind == "qq" {
					if r.URL.Path != "/v2/users/alice/messages" || input["msg_id"] != nil || input["msg_seq"] != nil {
						t.Error("passive reply used for notification", r.URL.Path)
					}
					_ = json.Unmarshal(input["content"], &text)
				} else {
					_ = json.Unmarshal(input["text"], &text)
				}
				record(text)
				if mode.Load() == 1 {
					w.Write([]byte(`{}`))
					return
				}
				if mode.Load() == 2 {
					w.WriteHeader(403)
					if kind == "telegram" {
						w.Write([]byte(`{"ok":false,"error_code":403,"description":"denied"}`))
					} else {
						w.Write([]byte(`{"code":112,"message":"denied"}`))
					}
					return
				}
				if kind == "qq" {
					w.Write([]byte(`{"id":"accepted"}`))
				} else {
					w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
				}
			}))
			defer httpServer.Close()
			secret := "123:abcdefghijklmnopqrst"
			user, chat := "7", "10"
			config := Configuration{APIBase: httpServer.URL, Users: []string{user}, Chats: []string{chat}}
			if kind == "qq" {
				secret = "qq-private-secret"
				user, chat = "c2c:alice", "c2c:alice"
				config = Configuration{AppID: "123456", Users: []string{user}, Chats: []string{chat}}
			}
			if kind == "onebot-v11" {
				secret = "onebot-private-secret"
				chat = "group:10"
				config = Configuration{SelfID: "600", Sources: []string{"127.0.0.1/32"}, Users: []string{user}, Chats: []string{chat}}
			}
			if _, err = adapter.Write(ctx, request(6001), Input{Revision: 1, Enabled: true, Configuration: config, Token: notify.Patch{Mode: "replace", Value: &secret}}); err != nil {
				t.Fatal(err)
			}
			state, err := adapter.Get(ctx)
			if err != nil {
				t.Fatal(err)
			}
			binding := "binding_" + strings.Repeat("a", 32)
			if _, err = db.DB.Exec("INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) VALUES(?,?,?,'admin',?,?,'2026-12-14T00:00:00Z')", binding, kind, state.Epoch, user, chat); err != nil {
				t.Fatal(err)
			}
			active, stopRuntime := context.WithCancel(ctx)
			defer stopRuntime()
			adapter.mu.Lock()
			adapter.active = active
			adapter.cancel = stopRuntime
			adapter.activeRevision = state.Revision
			adapter.mu.Unlock()
			if kind == "qq" {
				adapter.qqHTTP = qqTestTransport(func(r *http.Request) (*http.Response, error) {
					clone := r.Clone(r.Context())
					u := *r.URL
					clone.URL = &u
					clone.URL.Scheme = "http"
					clone.URL.Host = strings.TrimPrefix(httpServer.URL, "http://")
					return httpServer.Client().Transport.RoundTrip(clone)
				})
				adapter.qqClient = adapter.qqProtocol(state, secret, false)
			}
			var queue *jobs.Service
			newQueue := func() *jobs.Service {
				t.Helper()
				q, err := jobs.New(db, ops, jobs.Options{})
				if err != nil {
					t.Fatal(err)
				}
				for _, kind := range []string{notify.DeliveryKind, notify.EventKind} {
					if err = q.Register(kind, notifications.DeliveryHandler); err != nil {
						t.Fatal(err)
					}
				}
				if err = q.Recover(ctx); err != nil {
					t.Fatal(err)
				}
				if err = q.Start(); err != nil {
					t.Fatal(err)
				}
				return q
			}
			queue = newQueue()
			defer func() { _ = queue.Stop(ctx) }()
			if kind == "onebot-v11" {
				wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { adapter.ServeOneBot(w, r, queue) }))
				defer wsServer.Close()
				conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(wsServer.URL, "http")+"/ws", http.Header{"Authorization": {"Bearer " + secret}, "X-Self-Id": {"600"}, "X-Client-Role": {"Universal"}})
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				finished := make(chan struct{})
				defer func() { conn.Close(); <-finished }()
				go func() {
					defer close(finished)
					for {
						var frame struct {
							Action string                     `json:"action"`
							Echo   string                     `json:"echo"`
							Params map[string]json.RawMessage `json:"params"`
						}
						if conn.ReadJSON(&frame) != nil {
							return
						}
						data := map[string]any{"user_id": 600}
						if frame.Action != "get_login_info" {
							var segments []struct {
								Data struct {
									Text string `json:"text"`
								} `json:"data"`
							}
							_ = json.Unmarshal(frame.Params["message"], &segments)
							if len(segments) != 1 || frame.Action != "send_group_msg" || string(frame.Params["group_id"]) != "10" {
								t.Error("OneBot notification target")
							}
							if len(segments) > 0 {
								record(segments[0].Data.Text)
							}
							data = map[string]any{"message_id": 123}
							if mode.Load() == 1 {
								data = map[string]any{}
							}
						}
						response := map[string]any{"status": "ok", "retcode": 0, "data": data, "echo": frame.Echo}
						if mode.Load() == 2 && frame.Action != "get_login_info" {
							response["status"], response["retcode"] = "failed", 100
						}
						if conn.WriteJSON(response) != nil {
							return
						}
					}
				}()
				wait("verified OneBot", func() bool { state, err := adapter.Get(ctx); return err == nil && state.RuntimeState == "running" })
			}
			target := notify.BotTarget{Kind: kind, BindingID: binding, Revision: 2}
			patch := func(v string) notify.Patch { return notify.Patch{Mode: "replace", Value: &v} }
			input := notify.Input{Name: "Bot target", Channel: "bot", Enabled: true, Fields: map[string]notify.Patch{"BOT_KIND": patch(kind), "BOT_BINDING_ID": patch(binding), "BOT_REVISION": patch("2")}}
			created, err := notifications.Write(ctx, request(6002), "", 0, input)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Channel notify.Channel `json:"channel"`
			}
			if json.Unmarshal(created.Result, &result) != nil || len(result.Channel.SecretSet) != 0 {
				t.Fatal("target receipt or copied secret")
			}
			channel := result.Channel
			foreign := request(6003)
			foreign.Principal = "other"
			if _, err = notifications.Write(ctx, foreign, "", 0, input); !errors.Is(err, notify.ErrBotTarget) {
				t.Fatal("foreign binding admitted", err)
			}
			if _, err = notifications.SetDefaults(ctx, request(6004), 1, []string{channel.ID}, map[string]int64{channel.ID: 1}); err != nil {
				t.Fatal(err)
			}
			await := func(id, status string) jobs.Job {
				t.Helper()
				var job jobs.Job
				wait("job "+status, func() bool { job, err = queue.Get(ctx, "admin", id); return err == nil && job.Status == status })
				return job
			}
			submission, err := notifications.Test(ctx, request(6005), queue, channel.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			await(submission.Job.ID, "succeeded")
			if sent.Load() != 1 {
				t.Fatal("test not delivered once")
			}
			replay, err := notifications.Test(ctx, request(6005), queue, channel.ID, 1)
			if err != nil || replay.Job.ID != submission.Job.ID || sent.Load() != 1 {
				t.Fatal("test replay resent", err)
			}
			mode.Store(1)
			tx, err := db.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			run := "run_" + strings.Repeat("b", 32)
			if _, err = tx.Exec("INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES(?,'Task','true','manual','success','2026-12-14T00:00:00Z')", run); err != nil {
				t.Fatal(err)
			}
			if err = notifications.CaptureRunTx(ctx, tx, "admin", run, `{"mode":"default","ids":[]}`); err != nil {
				t.Fatal(err)
			}
			if err = notifications.CompleteRunTx(ctx, tx, "admin", notify.RunEvent{RunID: run, Status: "success"}, "Task", "", strings.Repeat("日志", 5000)); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err = notifications.Dispatch(ctx, queue); err != nil {
				t.Fatal(err)
			}
			page, err := notifications.ListDeliveries(ctx, queue, "admin", 1, 20)
			if err != nil {
				t.Fatal(err)
			}
			var event jobs.Job
			for _, delivery := range page.Items {
				if delivery.Event != nil {
					event = delivery.Job
				}
			}
			if event.ID == "" {
				t.Fatal("missing event")
			}
			event = await(event.ID, "unknown")
			mu.Lock()
			text := body
			mu.Unlock()
			if sent.Load() != 2 || !utf8.ValidString(text) || len(text) > 2000 || !strings.HasSuffix(text, "notification truncated") || strings.Contains(string(event.Input), "日志") || strings.Contains(string(event.Result), "日志") {
				t.Fatal("bounded private event", sent.Load(), len(text))
			}
			if err = queue.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			queue = newQueue()
			if err = notifications.Dispatch(ctx, queue); err != nil {
				t.Fatal(err)
			}
			if await(event.ID, "unknown").Version != event.Version || sent.Load() != 2 {
				t.Fatal("restart resent original event")
			}
			mode.Store(2)
			rejected, err := notifications.Test(ctx, request(6006), queue, channel.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			await(rejected.Job.ID, "failed")
			if sent.Load() != 3 {
				t.Fatal("rejection retried")
			}
			if _, err = adapter.DeleteBinding(ctx, request(6007), 2, binding); err != nil {
				t.Fatal(err)
			}
			if err = bots.SendNotification(ctx, "admin", target, "not authorized"); !errors.Is(err, notify.ErrBotTarget) || sent.Load() != 3 {
				t.Fatal("revoked notification sent", err)
			}
			if _, err = notifications.Test(ctx, request(6008), queue, channel.ID, 1); !errors.Is(err, notify.ErrBotTarget) {
				t.Fatal("revoked test admitted", err)
			}
			if _, err = notifications.Retry(ctx, request(6009), queue, event.ID, event.Version, 1); !errors.Is(err, notify.ErrBotTarget) {
				t.Fatal("revoked retry admitted", err)
			}
			input.Enabled = false
			if _, err = notifications.Write(ctx, request(6010), channel.ID, 1, input); err != nil {
				t.Fatal("cannot disable revoked target", err)
			}
			if _, err = notifications.SetDefaults(ctx, request(6011), 2, []string{}, map[string]int64{}); err != nil {
				t.Fatal(err)
			}
			if _, err = notifications.Delete(ctx, request(6012), channel.ID, 2); err != nil {
				t.Fatal(err)
			}
			if _, err = notifications.GetDelivery(ctx, queue, "admin", event.ID); err != nil {
				t.Fatal("deletion destroyed original evidence", err)
			}
		})
	}
}
