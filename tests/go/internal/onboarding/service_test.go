package onboarding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/bots"
	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestSkippableStepsPersistAndUseOriginalReceipts(t *testing.T) {
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ops := operations.New(database)
	service := New(database, ops, nil, nil, nil)
	state, err := service.Get(context.Background())
	if err != nil || state.Revision != 1 || state.NextStep != "notification" || state.Complete || state.Notification.Status != "pending" || state.Notification.ConfigurationAvailable || state.Bots.ConfigurationAvailable {
		t.Fatalf("initial onboarding state: %+v %v", state, err)
	}
	request := func(number int) operations.Request {
		return operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 31) + string(rune('0'+number)), Key: strings.Repeat("b", 31) + string(rune('0'+number))}
	}
	if _, err = service.Skip(context.Background(), request(1), "bots", 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted out-of-order skip: %v", err)
	}
	firstRequest := request(1)
	first, err := service.Skip(context.Background(), firstRequest, "notification", 1)
	if err != nil || first.State != "succeeded" {
		t.Fatalf("skip notification: %+v %v", first, err)
	}
	replayed, err := service.Skip(context.Background(), firstRequest, "notification", 1)
	if err != nil || replayed.ID != first.ID || string(replayed.Result) != string(first.Result) {
		t.Fatalf("lost response replay did not return original receipt: %+v %v", replayed, err)
	}
	state, err = service.Get(context.Background())
	if err != nil || state.Revision != 2 || state.NextStep != "bots" || state.Notification.Status != "skipped" {
		t.Fatalf("notification skip not durable: %+v %v", state, err)
	}
	if _, err = service.Skip(context.Background(), request(2), "bots", 1); !errors.Is(err, operations.ErrStale) {
		t.Fatalf("accepted stale revision: %v", err)
	}
	if _, err = service.Skip(context.Background(), request(3), "bots", state.Revision); err != nil {
		t.Fatal("skip bots:", err)
	}
	state, err = service.Get(context.Background())
	if err != nil || state.Revision != 3 || !state.Complete || state.NextStep != "" || state.Bots.Status != "skipped" {
		t.Fatalf("onboarding did not finish: %+v %v", state, err)
	}
	if _, err = service.Skip(context.Background(), request(4), "bots", state.Revision); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepted a new skip after completion: %v", err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(context.Background(), root)
	if err != nil {
		t.Fatal("reopen:", err)
	}
	defer database.Close()
	service = New(database, operations.New(database), nil, nil, nil)
	state, err = service.Get(context.Background())
	if err != nil || !state.Complete || state.Revision != 3 {
		t.Fatalf("onboarding did not persist on reopen: %+v %v", state, err)
	}
}

func TestBotConfigurationRequiresOriginalEvidenceAndAtomicCommit(t *testing.T) {
	for _, kind := range []string{"telegram", "qq", "onebot-v11"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			database, err := store.Open(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { database.Close() }()
			ops := operations.New(database)
			botService := bots.New(database, ops)
			adapter := botService.ForKind(kind)
			n := 2000
			request := func() operations.Request {
				n++
				return operations.Request{Principal: "admin", RequestID: fmt.Sprintf("%032x", n), Key: fmt.Sprintf("%032x", n)}
			}
			secret, user, chat, self := "123:abcdefghijklmnopqrst", "7", "10", "123"
			config := bots.Configuration{APIBase: "https://api.telegram.org", Users: []string{user}, Chats: []string{chat}}
			if kind == "qq" {
				secret, user, chat, self = "qq-private-secret", "c2c:alice", "c2c:alice", "qq_bot"
				config = bots.Configuration{AppID: "123456", Users: []string{user}, Chats: []string{chat}}
			} else if kind == "onebot-v11" {
				secret, chat, self = "onebot-private-secret", "group:10", "600"
				config = bots.Configuration{SelfID: self, Sources: []string{"127.0.0.1/32"}, Users: []string{user}, Chats: []string{chat}}
			}
			if _, err = adapter.Write(ctx, request(), bots.Input{Revision: 1, Enabled: true, Configuration: config, Token: notify.Patch{Mode: "replace", Value: &secret}}); err != nil {
				t.Fatal(err)
			}
			bot, err := adapter.Get(ctx)
			if err != nil {
				t.Fatal(err)
			}
			binding := "binding_" + strings.Repeat("a", 32)
			if _, err = database.DB.Exec("INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) VALUES(?,?,?,'admin',?,?,'2026-12-14T00:00:00Z')", binding, kind, bot.Epoch, user, chat); err != nil {
				t.Fatal(err)
			}
			queue, err := jobs.New(database, ops, jobs.Options{})
			if err != nil {
				t.Fatal(err)
			}
			gate, entered := make(chan struct{}), make(chan struct{})
			var calls, mode atomic.Int32
			if err = queue.Register("bots."+kind+".test", func(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
				if calls.Add(1) == 1 {
					close(entered)
					select {
					case <-gate:
					case <-ctx.Done():
						return operations.Change{}, ctx.Err()
					}
				}
				if mode.Load() == 0 {
					return operations.Change{State: "unknown", Phase: "test"}, nil
				}
				result := map[string]any{"kind": kind, "revision": 2, "self_id": self, "tested": true}
				switch mode.Load() {
				case 2:
					result["tested"] = false
				case 3:
					result["revision"] = 3
				case 4:
					result["secret"] = "must-not-be-confirmed"
				}
				data, _ := json.Marshal(result)
				return operations.Change{State: "succeeded", Phase: "test", Result: data}, nil
			}); err != nil {
				t.Fatal(err)
			}
			if err = queue.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { queue.Stop(ctx); queue.Wait() }()
			service := New(database, ops, nil, queue, botService)
			wait := func(principal, id, status string) jobs.Job {
				t.Helper()
				end := time.Now().Add(5 * time.Second)
				for time.Now().Before(end) {
					job, err := queue.Get(ctx, principal, id)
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
			submitted, err := adapter.Test(ctx, request(), queue, 2)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("identity test not started")
			}
			job := wait("admin", submitted.Job.ID, "running")
			evidence := bots.TestEvidence{Kind: kind, BotRevision: 2, BindingID: binding, TestID: job.ID, TestVersion: job.Version}
			if _, err = service.ConfigureBots(ctx, request(), 1, evidence); !errors.Is(err, ErrInvalid) {
				t.Fatal("out-of-order confirmation", err)
			}
			if _, err = service.Skip(ctx, request(), "notification", 1); err != nil {
				t.Fatal(err)
			}
			if _, err = service.ConfigureBots(ctx, request(), 2, evidence); !errors.Is(err, operations.ErrTransition) {
				t.Fatal("running identity test accepted", err)
			}
			close(gate)
			job = wait("admin", job.ID, "unknown")
			evidence.TestVersion = job.Version
			if _, err = service.ConfigureBots(ctx, request(), 2, evidence); !errors.Is(err, operations.ErrTransition) {
				t.Fatal("unknown identity test accepted", err)
			}
			for _, value := range []int32{2, 3, 4, 1} {
				mode.Store(value)
				submitted, err = adapter.Test(ctx, request(), queue, 2)
				if err != nil {
					t.Fatal(err)
				}
				job = wait("admin", submitted.Job.ID, "succeeded")
				evidence.TestID, evidence.TestVersion = job.ID, job.Version
				if value != 1 {
					if _, err = service.ConfigureBots(ctx, request(), 2, evidence); !errors.Is(err, operations.ErrCorrupt) {
						t.Fatal("invalid original identity result accepted", value, err)
					}
				}
			}
			stale := evidence
			stale.TestVersion = submitted.Job.Version
			if _, err = service.ConfigureBots(ctx, request(), 2, stale); !errors.Is(err, operations.ErrStale) {
				t.Fatal("stale job version accepted", err)
			}
			stale = evidence
			stale.BotRevision--
			if _, err = service.ConfigureBots(ctx, request(), 2, stale); !errors.Is(err, notify.ErrBotTarget) {
				t.Fatal("stale configuration accepted", err)
			}
			if _, err = service.ConfigureBots(ctx, request(), 1, evidence); !errors.Is(err, operations.ErrStale) {
				t.Fatal("stale onboarding revision accepted", err)
			}
			foreign := request()
			foreign.Principal = "other"
			if _, err = service.ConfigureBots(ctx, foreign, 2, evidence); !errors.Is(err, notify.ErrBotTarget) {
				t.Fatal("foreign binding accepted", err)
			}
			other, err := adapter.Test(ctx, foreign, queue, 2)
			if err != nil {
				t.Fatal(err)
			}
			other.Job = wait("other", other.Job.ID, "succeeded")
			foreignEvidence := evidence
			foreignEvidence.TestID = other.Job.ID
			if _, err = service.ConfigureBots(ctx, request(), 2, foreignEvidence); !errors.Is(err, operations.ErrNotFound) {
				t.Fatal("foreign test accepted", err)
			}
			for _, change := range []string{"enabled=0", "revision=3"} {
				if _, err = database.DB.Exec("UPDATE bots SET "+change+" WHERE kind=?", kind); err != nil {
					t.Fatal(err)
				}
				if _, err = service.ConfigureBots(ctx, request(), 2, evidence); !errors.Is(err, notify.ErrBotTarget) {
					t.Fatal("changed/disabled bot accepted", err)
				}
				if _, err = database.DB.Exec("UPDATE bots SET enabled=1,revision=2 WHERE kind=?", kind); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = database.DB.Exec("UPDATE bot_bindings SET epoch=epoch+1 WHERE id=?", binding); err != nil {
				t.Fatal(err)
			}
			if _, err = service.ConfigureBots(ctx, request(), 2, evidence); !errors.Is(err, notify.ErrBotTarget) {
				t.Fatal("stale binding epoch accepted", err)
			}
			if _, err = database.DB.Exec("UPDATE bot_bindings SET epoch=epoch-1 WHERE id=?", binding); err != nil {
				t.Fatal(err)
			}
			if _, err = database.DB.Exec(`CREATE TRIGGER reject_bot_confirmation BEFORE INSERT ON operation_events WHEN NEW.phase='configure' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
				t.Fatal(err)
			}
			confirmation := request()
			if _, err = service.ConfigureBots(ctx, confirmation, 2, evidence); err == nil {
				t.Fatal("receipt failure ignored")
			}
			state, err := service.Get(ctx)
			if err != nil || state.Revision != 2 || state.Bots.Status != "pending" || state.Bots.Configuration != nil || !state.Bots.ConfigurationAvailable {
				t.Fatal("Bot confirmation escaped rollback", state, err)
			}
			if _, err = ops.ByRequest(ctx, "admin", confirmation.RequestID); !errors.Is(err, operations.ErrNotFound) {
				t.Fatal("failed confirmation retained receipt", err)
			}
			if _, err = database.DB.Exec("DROP TRIGGER reject_bot_confirmation"); err != nil {
				t.Fatal(err)
			}
			before := calls.Load()
			confirmed, err := service.ConfigureBots(ctx, confirmation, 2, evidence)
			if err != nil || confirmed.State != "succeeded" || strings.Contains(string(confirmed.Result), secret) {
				t.Fatal("Bot confirmation", confirmed, err)
			}
			state, err = service.Get(ctx)
			if err != nil || !state.Complete || state.Revision != 3 || state.Bots.Configuration == nil || *state.Bots.Configuration != evidence || state.Notification.Status != "skipped" {
				t.Fatal("Bot confirmation not durable", state, err)
			}
			if _, err = adapter.DeleteBinding(ctx, request(), 2, binding); err != nil {
				t.Fatal(err)
			}
			if _, err = adapter.Write(ctx, request(), bots.Input{Revision: 2, Configuration: config, Token: notify.Patch{Mode: "clear"}}); err != nil {
				t.Fatal(err)
			}
			replayed, err := service.ConfigureBots(ctx, confirmation, 2, evidence)
			if err != nil || replayed.ID != confirmed.ID || string(replayed.Result) != string(confirmed.Result) || calls.Load() != before {
				t.Fatal("replay rechecked/retested changed Bot", replayed, err)
			}
			stale = evidence
			stale.BotRevision++
			if _, err = service.ConfigureBots(ctx, confirmation, 2, stale); !errors.Is(err, operations.ErrConflict) {
				t.Fatal("changed evidence reused original", err)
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
			service = New(database, operations.New(database), nil, nil, nil)
			state, err = service.Get(ctx)
			if err != nil || !state.Complete || state.Bots.Configuration == nil || *state.Bots.Configuration != evidence {
				t.Fatal("restart lost Bot evidence", state, err)
			}
		})
	}
}

func TestNotificationConfigurationRequiresOriginalSuccessfulTestAndCommitsAtomically(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = account.SetupAccount(ctx, "admin", "Onboarding-test-password!1"); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(database)
	notifications := notify.New(database, ops)
	queue, err := jobs.New(database, ops, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	gate, entered := make(chan struct{}), make(chan struct{})
	var gated atomic.Bool
	for _, kind := range []string{notify.DeliveryKind, notify.EventKind} {
		if err = queue.Register(kind, func(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
			if job.Kind == notify.DeliveryKind && gated.CompareAndSwap(false, true) {
				close(entered)
				select {
				case <-gate:
				case <-ctx.Done():
					return operations.Change{}, ctx.Err()
				}
			}
			return notifications.DeliveryHandler(ctx, job, progress)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err = queue.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { queue.Stop(ctx); queue.Wait() }()
	service := New(database, ops, notifications, queue, nil)
	request := func(n int) operations.Request {
		return operations.Request{Principal: "admin", RequestID: fmt.Sprintf("%032x", n), Key: fmt.Sprintf("%032x", n+1000)}
	}
	var calls atomic.Int64
	var reject atomic.Bool
	reject.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer private" {
			t.Error("missing real channel secret")
		}
		if reject.Load() {
			w.WriteHeader(307)
			return
		}
		w.Write([]byte("accepted"))
	}))
	defer server.Close()
	url, headers := server.URL+"/hook?private=secret", "Authorization: Bearer private"
	input := notify.Input{Name: "First channel", Channel: "webhook", Enabled: true, Fields: map[string]notify.Patch{"WEBHOOK_URL": {Mode: "replace", Value: &url}, "WEBHOOK_HEADERS": {Mode: "replace", Value: &headers}}}
	created, err := notifications.Write(ctx, request(1), "", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	channel := *created.ResourceID
	queued, err := notifications.Test(ctx, request(2), queue, channel, 1)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("test job was not admitted")
	}
	inFlight, err := queue.Get(ctx, "admin", queued.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	evidence := notify.TestEvidence{ChannelID: channel, ChannelRevision: 1, DeliveryID: queued.Job.ID, DeliveryVersion: inFlight.Version}
	if _, err = service.ConfigureNotification(ctx, request(3), 1, evidence); !errors.Is(err, operations.ErrTransition) {
		t.Fatal("unfinished test was accepted", err)
	}
	close(gate)
	wait := func(id, status string) jobs.Job {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			job, err := queue.Get(ctx, "admin", id)
			if err != nil {
				t.Fatal(err)
			}
			if job.Status == status {
				return job
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("test job did not reach", status)
		return jobs.Job{}
	}
	unknown := wait(queued.Job.ID, "unknown")
	evidence.DeliveryVersion = unknown.Version
	if _, err = service.ConfigureNotification(ctx, request(4), 1, evidence); !errors.Is(err, operations.ErrTransition) {
		t.Fatal("unknown test was accepted", err)
	}
	input.Enabled = false
	if _, err = notifications.Write(ctx, request(5), channel, 1, input); err != nil {
		t.Fatal(err)
	}
	evidence.ChannelRevision = 2
	if _, err = service.ConfigureNotification(ctx, request(6), 1, evidence); !errors.Is(err, notify.ErrDisabled) {
		t.Fatal("disabled channel was accepted", err)
	}
	input.Enabled = true
	if _, err = notifications.Write(ctx, request(7), channel, 2, input); err != nil {
		t.Fatal(err)
	}
	reject.Store(false)
	queued, err = notifications.Test(ctx, request(8), queue, channel, 3)
	if err != nil {
		t.Fatal(err)
	}
	job := wait(queued.Job.ID, "succeeded")
	evidence = notify.TestEvidence{ChannelID: channel, ChannelRevision: 3, DeliveryID: job.ID, DeliveryVersion: job.Version}
	for _, row := range []struct {
		evidence  notify.TestEvidence
		principal string
		revision  int64
		expected  error
	}{
		{notify.TestEvidence{ChannelID: channel, ChannelRevision: 2, DeliveryID: job.ID, DeliveryVersion: job.Version}, "admin", 1, notify.ErrStale},
		{notify.TestEvidence{ChannelID: channel, ChannelRevision: 3, DeliveryID: job.ID, DeliveryVersion: queued.Job.Version}, "admin", 1, operations.ErrStale},
		{evidence, "other", 1, operations.ErrNotFound},
		{evidence, "admin", 2, operations.ErrStale},
	} {
		r := request(9)
		r.Principal = row.principal
		if _, err = service.ConfigureNotification(ctx, r, row.revision, row.evidence); !errors.Is(err, row.expected) {
			t.Fatal("invalid confirmation accepted", row, err)
		}
	}
	if _, err = database.DB.Exec("INSERT INTO auth_notification(admin_id,channel_id) VALUES(1,?)", channel); err != nil {
		t.Fatal(err)
	}
	if _, err = service.ConfigureNotification(ctx, request(10), 1, evidence); !errors.Is(err, notify.ErrAuthBound) {
		t.Fatal("auth-bound test accepted", err)
	}
	if _, err = database.DB.Exec("DELETE FROM auth_notification"); err != nil {
		t.Fatal(err)
	}
	if _, err = notifications.PageOpen(ctx, request(11), "onboarding", "peer", "agent"); err != nil {
		t.Fatal(err)
	}
	if err = notifications.Dispatch(ctx, queue); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err = database.DB.QueryRow("SELECT job_id FROM notification_events WHERE json_extract(snapshot_json,'$.system_event.event_id')=?", request(11).RequestID).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	event := wait(eventID, "succeeded")
	eventEvidence := evidence
	eventEvidence.DeliveryID = event.ID
	eventEvidence.DeliveryVersion = event.Version
	if _, err = service.ConfigureNotification(ctx, request(12), 1, eventEvidence); !errors.Is(err, operations.ErrTransition) {
		t.Fatal("system event accepted as test", err)
	}
	if _, err = database.DB.Exec(`CREATE TRIGGER reject_confirmation_receipt BEFORE INSERT ON operation_events BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	confirmation := request(13)
	if _, err = service.ConfigureNotification(ctx, confirmation, 1, evidence); err == nil {
		t.Fatal("receipt failure ignored")
	}
	state, err := service.Get(ctx)
	if err != nil || state.Revision != 1 || state.Notification.Status != "pending" || state.Notification.Configuration != nil || !state.Notification.ConfigurationAvailable {
		t.Fatal("configuration escaped rollback", state, err)
	}
	if _, err = ops.ByRequest(ctx, "admin", confirmation.RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("failed confirmation left receipt", err)
	}
	if _, err = database.DB.Exec("DROP TRIGGER reject_confirmation_receipt"); err != nil {
		t.Fatal(err)
	}
	confirmed, err := service.ConfigureNotification(ctx, confirmation, 1, evidence)
	if err != nil || confirmed.State != "succeeded" || strings.Contains(string(confirmed.Result), "private") {
		t.Fatal("configuration confirmation", confirmed, err)
	}
	state, err = service.Get(ctx)
	if err != nil || state.Revision != 2 || state.NextStep != "bots" || state.Complete || state.Notification.Status != "configured" || state.Notification.Configuration == nil || *state.Notification.Configuration != evidence || state.Bots.Status != "pending" {
		t.Fatal("durable evidence missing or bot incorrectly completed", state, err)
	}
	if _, err = notifications.Delete(ctx, request(14), channel, 3); err != nil {
		t.Fatal(err)
	}
	replay, err := service.ConfigureNotification(ctx, confirmation, 1, evidence)
	if err != nil || replay.ID != confirmed.ID || string(replay.Result) != string(confirmed.Result) || calls.Load() != 3 {
		t.Fatal("original replay used current channel or sent again", replay, err, calls.Load())
	}
	changed := evidence
	changed.ChannelRevision++
	if _, err = service.ConfigureNotification(ctx, confirmation, 1, changed); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("changed intent reused original", err)
	}
	if _, err = service.Skip(ctx, request(15), "bots", 2); err != nil {
		t.Fatal(err)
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
	defer database.Close()
	service = New(database, operations.New(database), nil, nil, nil)
	state, err = service.Get(ctx)
	if err != nil || !state.Complete || state.Revision != 3 || state.Notification.Configuration == nil || *state.Notification.Configuration != evidence || state.Bots.Status != "skipped" {
		t.Fatal("reopen lost original evidence", state, err)
	}
}
