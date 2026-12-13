package onboarding

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/auth"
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
	service := New(database, ops, nil, nil)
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
	service = New(database, operations.New(database), nil, nil)
	state, err = service.Get(context.Background())
	if err != nil || !state.Complete || state.Revision != 3 {
		t.Fatalf("onboarding did not persist on reopen: %+v %v", state, err)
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
	service := New(database, ops, notifications, queue)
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
	service = New(database, operations.New(database), nil, nil)
	state, err = service.Get(ctx)
	if err != nil || !state.Complete || state.Revision != 3 || state.Notification.Configuration == nil || *state.Notification.Configuration != evidence || state.Bots.Status != "skipped" {
		t.Fatal("reopen lost original evidence", state, err)
	}
}
