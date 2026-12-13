package notify

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOrdinaryChannelProtocolsAndEvidence(t *testing.T) {
	for _, row := range []struct {
		channel, path, response string
		config                  map[string]string
	}{
		{"bark", "/device", `{"code":200}`, map[string]string{"BARK_PUSH": "https://example.test/device", "BARK_GROUP": "FLS"}},
		{"serverj", "/secret.send", `{"errno":0}`, map[string]string{"PUSH_KEY": "secret"}},
		{"pushplus", "/send", `{"code":200}`, map[string]string{"PUSH_PLUS_TOKEN": "secret"}},
		{"telegram", "/bot" + testBot + "/sendMessage", `{"ok":true,"result":{"message_id":1}}`, map[string]string{"TG_BOT_TOKEN": testBot, "TG_USER_ID": "123"}},
		{"qywxbot", "/cgi-bin/webhook/send", `{"errcode":0}`, map[string]string{"QYWX_KEY": "secret"}},
		{"dingding", "/robot/send", `{"errcode":0}`, map[string]string{"DD_BOT_TOKEN": "secret", "DD_BOT_SECRET": "sign-secret"}},
		{"feishu", "/open-apis/bot/v2/hook/secret", `{"code":0}`, map[string]string{"FSKEY": "secret", "FSSECRET": "sign-secret"}},
		{"ntfy", "/topic", `{"id":"accepted-id","event":"message"}`, map[string]string{"NTFY_URL": "https://example.test", "NTFY_TOPIC": "topic", "NTFY_TOKEN": "secret"}},
		{"wxpusher", "/api/send/message", `{"code":1000}`, map[string]string{"WXPUSHER_APP_TOKEN": "secret", "WXPUSHER_TOPIC_IDS": "1;2"}},
		{"gotify", "/message", `{"id":1}`, map[string]string{"GOTIFY_URL": "https://example.test", "GOTIFY_TOKEN": "secret"}},
		{"pushdeer", "/message/push", `{"code":0,"content":{"result":["ok"]}}`, map[string]string{"DEER_KEY": "secret"}},
		{"webhook", "/hook", `{}`, map[string]string{"WEBHOOK_URL": "https://example.test/hook", "WEBHOOK_HEADERS": "Authorization: Bearer secret", "WEBHOOK_BODY": `{"title":"$title","content":"$content","sequence":9223372036854775807}`}},
	} {
		t.Run(row.channel, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.URL.Path != row.path {
					t.Error("wrong method or path", r.Method, r.URL.Path)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if row.channel == "dingding" {
					query := r.URL.Query()
					mac := hmac.New(sha256.New, []byte("sign-secret"))
					mac.Write([]byte(query.Get("timestamp") + "\nsign-secret"))
					if query.Get("access_token") != "secret" || query.Get("timestamp") == "" || query.Get("sign") != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
						t.Error("missing signed fields")
					}
				}
				if row.channel == "feishu" {
					var data map[string]any
					if json.Unmarshal(body, &data) != nil || data["sign"] == nil || data["timestamp"] == nil {
						t.Error("missing signed body")
					}
					mac := hmac.New(sha256.New, []byte(fmt.Sprint(data["timestamp"])+"\nsign-secret"))
					if data["sign"] != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
						t.Error("invalid Feishu signature")
					}
				}
				if row.channel == "webhook" {
					var data map[string]any
					decoder := json.NewDecoder(strings.NewReader(string(body)))
					decoder.UseNumber()
					if decoder.Decode(&data) != nil || data["title"] != `Title "quoted"` || data["content"] != "line\nnext" || data["sequence"] != json.Number("9223372036854775807") || r.Header.Get("Authorization") != "Bearer secret" {
						t.Error("template or headers corrupted")
					}
				}
				if row.channel == "ntfy" && (string(body) != "line\nnext" || r.Header.Get("Authorization") != "Bearer secret") {
					t.Error("ntfy payload")
				}
				w.Write([]byte(row.response))
			}))
			defer server.Close()
			sender := NewChannelSender()
			base := sender.client.Transport
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				clone := r.Clone(r.Context())
				clone.URL.Scheme = "http"
				clone.URL.Host = strings.TrimPrefix(server.URL, "http://")
				return base.RoundTrip(clone)
			})
			sender.client.Transport = transport
			telegram := NewTelegramSender()
			telegram.client.Transport = transport
			sender.telegram = telegram
			if err := sender.Send(context.Background(), row.channel, row.config, `Title "quoted"`, "line\nnext"); err != nil || calls.Load() != 1 {
				t.Fatal("real protocol send", err, calls.Load())
			}
			if row.channel != "telegram" && row.channel != "webhook" {
				if !errors.Is(confirmation(row.channel, 200, []byte(`{}`)), ErrUnknown) || !errors.Is(confirmation(row.channel, 200, []byte(`{"code":"0","errcode":"0","id":true}`)), ErrUnknown) {
					t.Fatal("missing or wrong-type acknowledgement was accepted")
				}
			}
		})
	}
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/duplicate")
		w.WriteHeader(307)
	}))
	defer server.Close()
	sender := NewChannelSender()
	config := map[string]string{"WEBHOOK_URL": server.URL}
	if !errors.Is(sender.Send(context.Background(), "webhook", config, "Test", "body"), ErrUnknown) || calls.Load() != 1 {
		t.Fatal("redirect followed or send repeated")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(sender.Send(ctx, "webhook", config, "Test", "body"), ErrUnknown) || calls.Load() != 1 {
		t.Fatal("cancelled send dispatched")
	}
	oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(strings.Repeat("x", 16*1024+1))) }))
	defer oversized.Close()
	if !errors.Is(sender.Send(context.Background(), "webhook", map[string]string{"WEBHOOK_URL": oversized.URL}, "Test", "body"), ErrUnknown) {
		t.Fatal("incomplete oversized response was accepted")
	}
	if !errors.Is(sender.Send(context.Background(), "webhook", map[string]string{"WEBHOOK_URL": server.URL, "WEBHOOK_HEADERS": "Host: other.test"}, "Test", "body"), ErrConfig) || calls.Load() != 1 {
		t.Fatal("unsafe header dispatched")
	}
}

func TestOrdinarySMTPActualTransaction(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		reader := textproto.NewReader(bufio.NewReader(conn))
		fmt.Fprint(conn, "220 test\r\n")
		for {
			line, err := reader.ReadLine()
			if err != nil {
				done <- err
				return
			}
			switch {
			case strings.HasPrefix(line, "EHLO "):
				fmt.Fprint(conn, "250-test\r\n250 AUTH PLAIN\r\n")
			case strings.HasPrefix(line, "AUTH PLAIN "):
				decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "AUTH PLAIN "))
				if err != nil || string(decoded) != "\x00from@example.test\x00secret" {
					done <- fmt.Errorf("auth payload")
					return
				}
				fmt.Fprint(conn, "235 accepted\r\n")
			case line == "MAIL FROM:<from@example.test>" || line == "RCPT TO:<to@example.test>":
				fmt.Fprint(conn, "250 accepted\r\n")
			case line == "DATA":
				fmt.Fprint(conn, "354 send\r\n")
				data, err := reader.ReadDotBytes()
				if err != nil {
					done <- err
					return
				}
				msg, err := mail.ReadMessage(strings.NewReader(string(data)))
				if err != nil {
					done <- err
					return
				}
				body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
				if err != nil || strings.TrimSuffix(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n") != "content\nsecond" || msg.Header.Get("Subject") == "" {
					done <- fmt.Errorf("mail payload")
					return
				}
				fmt.Fprint(conn, "250 committed\r\n")
				done <- nil
				return
			default:
				done <- fmt.Errorf("unexpected command %s", line)
				return
			}
		}
	}()
	config := map[string]string{"SMTP_SERVER": listener.Addr().String(), "SMTP_EMAIL": "from@example.test", "SMTP_TO": "to@example.test", "SMTP_PASSWORD": "secret", "SMTP_SSL": "false"}
	sendErr := NewChannelSender().Send(context.Background(), "smtp", config, "Mail title", "content\nsecond")
	if peerErr := <-done; peerErr != nil || sendErr != nil {
		t.Fatal("SMTP transaction", sendErr, peerErr)
	}
}

func notifyRequest(n int) operations.Request {
	return operations.Request{Principal: "admin", RequestID: fmt.Sprintf("%032x", n), Key: fmt.Sprintf("%032x", n)}
}
func fieldReplace(value string) Patch { return Patch{Mode: "replace", Value: &value} }
func decodeChannel(t *testing.T, receipt operations.Receipt) Channel {
	t.Helper()
	var data struct {
		Channel Channel `json:"channel"`
	}
	if json.Unmarshal(receipt.Result, &data) != nil {
		t.Fatal("channel receipt")
	}
	return data.Channel
}

func TestOrdinaryManagementSecretsRecoveryAndRetry(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ops := operations.New(database)
	service := New(database, ops)
	var calls atomic.Int64
	var reject atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if reject.Load() {
			w.WriteHeader(307)
			return
		}
		w.Write([]byte("accepted"))
	}))
	defer server.Close()
	secretURL := server.URL + "/hook?private=secret"
	input := Input{Name: "Webhook", Channel: "webhook", Enabled: true, Fields: map[string]Patch{"WEBHOOK_URL": fieldReplace(secretURL), "WEBHOOK_HEADERS": fieldReplace("Authorization: Bearer secret")}}
	created, err := service.Write(ctx, notifyRequest(1), "", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	channel := decodeChannel(t, created)
	if !channel.SecretSet["WEBHOOK_URL"] || strings.Contains(string(created.Result), secretURL) || strings.Contains(string(created.Result), "Bearer secret") {
		t.Fatal("secret leaked")
	}
	var cipher []byte
	if err := database.DB.QueryRow("SELECT secrets_cipher FROM notification_channels WHERE id=?", channel.ID).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	plain, err := database.OpenSecret("notification_channels", channel.ID, "secrets", cipher)
	if err != nil || !strings.Contains(string(plain), secretURL) {
		t.Fatal("cipher", err)
	}
	if _, err = database.OpenSecret("notification_channels", "other", "secrets", cipher); err == nil {
		t.Fatal("secret resource binding")
	}
	policy, err := service.Defaults(ctx)
	if err != nil || policy.Revision != 1 {
		t.Fatal(policy, err)
	}
	defaultReceipt, err := service.SetDefaults(ctx, notifyRequest(2), 1, []string{channel.ID}, map[string]int64{channel.ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Delete(ctx, notifyRequest(3), channel.ID, 1); !errors.Is(err, ErrReferenced) {
		t.Fatal("default deletion", err)
	}
	if _, err = service.SetDefaults(ctx, notifyRequest(4), 1, []string{}, map[string]int64{}); !errors.Is(err, ErrStale) {
		t.Fatal("stale default", err)
	}
	policy, err = service.Defaults(ctx)
	if err != nil || policy.Revision != 2 {
		t.Fatal(policy, err)
	}
	if _, err = service.SetDefaults(ctx, notifyRequest(4), 2, []string{}, map[string]int64{}); err != nil {
		t.Fatal(err)
	}
	if replay, err := service.SetDefaults(ctx, notifyRequest(2), 1, []string{channel.ID}, map[string]int64{channel.ID: 1}); err != nil || replay.ID != defaultReceipt.ID {
		t.Fatal("default replay", err)
	}
	input.Fields = map[string]Patch{}
	input.Name = "Changed"
	updated, err := service.Write(ctx, notifyRequest(5), channel.ID, 1, input)
	if err != nil {
		t.Fatal(err)
	}
	channel = decodeChannel(t, updated)
	if channel.Revision != 2 || !channel.SecretSet["WEBHOOK_HEADERS"] {
		t.Fatal("keep")
	}
	if _, err = database.DB.Exec(`CREATE TRIGGER fail_notification_receipt BEFORE INSERT ON operation_events BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	input.Fields = map[string]Patch{"WEBHOOK_HEADERS": {Mode: "clear"}}
	if _, err = service.Write(ctx, notifyRequest(6), channel.ID, 2, input); err == nil {
		t.Fatal("receipt failure ignored")
	}
	if current, err := service.Get(ctx, channel.ID); err != nil || current.Revision != 2 || !current.SecretSet["WEBHOOK_HEADERS"] {
		t.Fatal("rollback", err)
	}
	if _, err = database.DB.Exec("DROP TRIGGER fail_notification_receipt"); err != nil {
		t.Fatal(err)
	}
	updated, err = service.Write(ctx, notifyRequest(6), channel.ID, 2, input)
	if err != nil {
		t.Fatal(err)
	}
	channel = decodeChannel(t, updated)
	if channel.SecretSet["WEBHOOK_HEADERS"] {
		t.Fatal("clear")
	}
	input.Channel = "bark"
	if _, err = service.Write(ctx, notifyRequest(7), channel.ID, 3, input); !errors.Is(err, ErrConfig) {
		t.Fatal("channel switch without clear", err)
	}
	input.Channel = "webhook"
	if _, err := tasks.New(database, ops).Create(ctx, notifyRequest(8), tasks.Input{Name: "Bound", Command: "true", Notify: tasks.Notify{Mode: "custom", IDs: []string{channel.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Delete(ctx, notifyRequest(9), channel.ID, 3); !errors.Is(err, ErrReferenced) {
		t.Fatal("task deletion", err)
	}
	if page, err := service.List(ctx, 1, 20, "changed"); err != nil || page.Total != 1 || page.Items[0].TaskCount != 1 {
		t.Fatal("page", err)
	}
	queue, err := jobs.New(database, ops, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = queue.Register(DeliveryKind, func(context.Context, jobs.Job, jobs.Progress) (operations.Change, error) {
		return operations.Change{State: "unknown", Code: "synthetic_interrupted"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err = queue.Start(); err != nil {
		t.Fatal(err)
	}
	await := func(id, status string) jobs.Job {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			job, err := queue.Get(ctx, "admin", id)
			if err != nil {
				t.Fatal(err)
			}
			if job.Status == status {
				return job
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("job did not reach", status)
		return jobs.Job{}
	}
	first, err := service.Test(ctx, notifyRequest(10), queue, channel.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := service.Test(ctx, notifyRequest(10), queue, channel.ID, 3); err != nil || replay.Job.ID != first.Job.ID || calls.Load() != 0 {
		t.Fatal("admission replay", err)
	}
	if _, err = service.GetDelivery(ctx, queue, "other", first.Job.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("principal isolation", err)
	}
	await(first.Job.ID, "unknown")
	if err = queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	queue.Wait()
	queue, err = jobs.New(database, ops, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = queue.Register(DeliveryKind, service.DeliveryHandler); err != nil {
		t.Fatal(err)
	}
	if err = queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	original, err := queue.Get(ctx, "admin", first.Job.ID)
	if err != nil || original.Status != "unknown" || calls.Load() != 0 {
		t.Fatal("recovery repeated send", err)
	}
	if err = queue.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { queue.Stop(ctx); queue.Wait() }()
	if _, err = service.Retry(ctx, notifyRequest(11), queue, first.Job.ID, first.Job.Version, 3); !errors.Is(err, operations.ErrStale) {
		t.Fatal("stale retry", err)
	}
	retried, err := service.Retry(ctx, notifyRequest(11), queue, first.Job.ID, original.Version, 3)
	if err != nil {
		t.Fatal(err)
	}
	completed := await(retried.Job.ID, "succeeded")
	if calls.Load() != 1 || strings.Contains(string(completed.Result), secretURL) {
		t.Fatal("result evidence or repeated dispatch")
	}
	if _, err = service.Retry(ctx, notifyRequest(12), queue, completed.ID, completed.Version, 3); !errors.Is(err, operations.ErrTransition) {
		t.Fatal("successful send retry allowed", err)
	}
	reject.Store(true)
	uncertain, err := service.Test(ctx, notifyRequest(13), queue, channel.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	await(uncertain.Job.ID, "unknown")
	if calls.Load() != 2 {
		t.Fatal("unknown delivery auto retried")
	}
	if history, err := service.ListDeliveries(ctx, queue, "admin", 1, 20); err != nil || history.Total != 3 {
		t.Fatal("history", err)
	}
	// Imported uppercase configuration remains usable without exposing endpoints.
	legacyPlain, _ := json.Marshal(map[string]string{"TG_BOT_TOKEN": testBot, "TG_USER_ID": "123"})
	legacyCipher, err := database.SealSecret("notification_channels", "legacy", "secrets", legacyPlain)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = database.DB.Exec(`INSERT INTO notification_channels(id,name,channel,secrets_cipher,created_at,updated_at) VALUES('legacy','Legacy','telegram',?,?,?)`, legacyCipher, now, now); err != nil {
		t.Fatal(err)
	}
	if legacy, err := service.Get(ctx, "legacy"); err != nil || !legacy.SecretSet["TG_BOT_TOKEN"] || !legacy.SecretSet["TG_USER_ID"] {
		t.Fatal("legacy representation", err)
	}
	if _, err = database.DB.Exec("INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,1)", strings.Repeat("x", 80)); err != nil {
		t.Fatal(err)
	}
	if _, err = database.DB.Exec("INSERT INTO auth_notification(admin_id,channel_id) VALUES(1,?)", channel.ID); err != nil {
		t.Fatal(err)
	}
	for _, action := range []func() error{
		func() error { _, err := service.Write(ctx, notifyRequest(20), channel.ID, 3, input); return err },
		func() error { _, err := service.Delete(ctx, notifyRequest(21), channel.ID, 3); return err },
		func() error { _, err := service.Test(ctx, notifyRequest(22), queue, channel.ID, 3); return err },
		func() error {
			p, _ := service.Defaults(ctx)
			_, err := service.SetDefaults(ctx, notifyRequest(23), p.Revision, []string{channel.ID}, map[string]int64{channel.ID: 3})
			return err
		},
	} {
		if err := action(); !errors.Is(err, ErrAuthBound) {
			t.Fatal("authentication bypass", err)
		}
	}
}
