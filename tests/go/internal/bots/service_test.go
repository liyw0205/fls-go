package bots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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
	if err != nil || len(list) != 3 || !list[0].Available || list[0].Configured || list[1].Available || list[2].Available {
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
	if err = database.DB.QueryRowContext(ctx, "SELECT token_cipher FROM bots").Scan(&cipher); err != nil || strings.Contains(string(cipher), value) {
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
