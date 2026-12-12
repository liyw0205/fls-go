//go:build linux || android

package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func cronFire() Scheduled {
	at := time.Now().UTC().Truncate(time.Second)
	return Scheduled{Cron: "* * * * * *", At: at, Virtual: at.In(time.FixedZone("UTC+8", 8*3600)).Add(time.Minute)}
}

func TestCronSubmissionPersistsTimesAndDeduplicatesAfterMutationDeletionRestart(t *testing.T) {
	s, db, service, root := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Cron", Command: "printf cron-fixture", Cron: "* * * * * *"})
	fire := cronFire()
	first, err := s.SubmitCron(context.Background(), task.ID, 1, fire)
	if err != nil || first.Run.Source != "cron" || first.Operation.Kind != "tasks.cron" || first.Run.ScheduledAt == nil || first.Run.ScheduledVirtualAt == nil {
		t.Fatal("cron claim", first, err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "success" || !finished.ScheduledAt.Equal(fire.At) || finished.ScheduledVirtualAt.Format(time.RFC3339Nano) != fire.Virtual.Format(time.RFC3339Nano) {
		t.Fatal("cron times changed", finished)
	}
	if _, err := s.Get(context.Background(), "other", finished.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cron crossed principal", err)
	}
	if _, err := service.Flag(context.Background(), runRequest(2), task.ID, 1, "pinned", true); err != nil {
		t.Fatal(err)
	}
	replay, err := s.SubmitCron(context.Background(), task.ID, 2, fire)
	if err != nil || replay.Run.ID != finished.ID || replay.Operation.State != "succeeded" {
		t.Fatal("changed revision duplicated firing", replay, err)
	}
	if _, err := service.Delete(context.Background(), runRequest(3), task.ID, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	restarted, err := NewService(db, s.ops, Options{RuntimeRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { restarted.Close(context.Background()); restarted.Wait() }()
	if err := restarted.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	replay, err = restarted.SubmitCron(context.Background(), task.ID, 9, fire)
	if err != nil || replay.Run.ID != finished.ID || replay.Run.TaskID != nil {
		t.Fatal("restart/deletion lost firing identity", replay, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM run_schedules").Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate schedule bindings", count, err)
	}
}

func TestCronAdmissionRejectsStaleDisabledAndChangedPlanWithoutEvidence(t *testing.T) {
	s, db, service, _ := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Cron", Command: "echo never", Cron: "* * * * * *"})
	fire := cronFire()
	if _, err := s.SubmitCron(context.Background(), task.ID, 2, fire); !errors.Is(err, ErrStale) {
		t.Fatal("stale plan", err)
	}
	wrong := fire
	wrong.Cron = "*/2 * * * * *"
	if _, err := s.SubmitCron(context.Background(), task.ID, 1, wrong); !errors.Is(err, ErrScheduleChanged) {
		t.Fatal("changed cron", err)
	}
	if _, err := service.Flag(context.Background(), runRequest(2), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitCron(context.Background(), task.ID, 2, fire); !errors.Is(err, ErrScheduleChanged) {
		t.Fatal("disabled cron", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM run_schedules").Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected schedule left identity", count, err)
	}
	if err := db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected schedule left run", count, err)
	}
}

func TestCronDoesNotCancelPendingRetry(t *testing.T) {
	s, _, service, _, task, _, next := retryFixture(t)
	if _, err := service.Update(context.Background(), runRequest(3), task.ID, 1, tasks.Input{Name: task.Name, Command: task.Command, Retry: task.Retry, Cron: "* * * * * *"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitCron(context.Background(), task.ID, 2, cronFire()); !errors.Is(err, ErrBusy) {
		t.Fatal("cron replaced retry", err)
	}
	current, err := s.Get(context.Background(), "admin", next.ID)
	if err != nil || current.Status != "retry_wait" || current.StopRequested {
		t.Fatal("cron cancelled old retry", current, err)
	}
}

func TestCronQueuedCancellationAndQueueFullKeepTransactionalBindings(t *testing.T) {
	s, db, service, root := serviceFixtureLimits(t, 1, 1)
	s.pickDelay = func(max int) (int, error) { return max, nil }
	holder := runTask(t, service, 1, tasks.Input{Name: "Holder", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
	s.Submit(context.Background(), runRequest(2), holder.ID, 1)
	task := runTask(t, service, 3, tasks.Input{Name: "Cron queue", Command: "echo never", Cron: "* * * * * *"})
	first, err := s.SubmitCron(context.Background(), task.ID, 1, cronFire())
	if err != nil || first.Run.Status != "queued" {
		t.Fatal("cron queue", first, err)
	}
	assertPendingWithoutResources(t, s, root, first.Run)
	other := runTask(t, service, 4, tasks.Input{Name: "Full", Command: "echo never", Cron: "* * * * * *"})
	if _, err := s.SubmitCron(context.Background(), other.ID, 1, cronFire()); !errors.Is(err, ErrQueue) {
		t.Fatal("full cron queue", err)
	}
	if _, err := service.Flag(context.Background(), runRequest(5), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "stopped" || retryReceipt(t, s, db, finished).State != "cancelled" || finished.ScheduledAt == nil {
		t.Fatal("queued cron cancellation", finished)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM run_schedules").Scan(&count); err != nil || count != 1 {
		t.Fatal("queue full left firing identity", count, err)
	}
}

func TestCronBindingFailureRollsBackRunLogAndOriginalReceipt(t *testing.T) {
	s, db, service, _ := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Fault", Command: "echo fixture", Cron: "* * * * * *"})
	if _, err := db.DB.Exec("CREATE TRIGGER reject_cron BEFORE INSERT ON run_schedules BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	fire := cronFire()
	if _, err := s.SubmitCron(context.Background(), task.ID, 1, fire); err == nil {
		t.Fatal("binding failure ignored")
	}
	for _, table := range []string{"runs", "logs", "run_submissions", "run_schedules"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("binding failure partially committed", table, count, err)
		}
	}
	var claims int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations WHERE kind='tasks.cron'").Scan(&claims); err != nil || claims != 0 {
		t.Fatal("binding failure left original operation", claims, err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_cron"); err != nil {
		t.Fatal(err)
	}
	first, err := s.SubmitCron(context.Background(), task.ID, 1, fire)
	if err != nil {
		t.Fatal("failed firing consumed request key", err)
	}
	awaitRun(t, s, first.Run.ID)
}

func TestCronEqualRealAndVirtualTimesRemainIndependent(t *testing.T) {
	s, _, service, _ := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "UTC", Command: "echo cron-fixture", Cron: "* * * * * *"})
	fire := cronFire()
	fire.Virtual = fire.At
	first, err := s.SubmitCron(context.Background(), task.ID, 1, fire)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.ScheduledAt == nil || finished.ScheduledVirtualAt == nil || !finished.ScheduledAt.Equal(fire.At) || !finished.ScheduledVirtualAt.Equal(fire.Virtual) {
		t.Fatal("equal times lost one snapshot", finished)
	}
}

func TestCronFailureRetriesWithoutCopyingScheduleIdentity(t *testing.T) {
	s, db, service, _ := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Retry Cron", Command: "exit 7", Cron: "* * * * * *", Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 3600}})
	first, err := s.SubmitCron(context.Background(), task.ID, 1, cronFire())
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "failed" || finished.RetryRunID == nil || retryReceipt(t, s, db, finished).State != "failed" {
		t.Fatal("Cron failed attempt did not retain retry evidence", finished)
	}
	next, err := s.Get(context.Background(), "admin", *finished.RetryRunID)
	if err != nil || next.Source != "retry" || next.Status != "retry_wait" || next.RetryOf == nil || *next.RetryOf != first.Run.ID || next.ScheduledAt != nil || next.ScheduledVirtualAt != nil {
		t.Fatal("retry duplicated original Cron identity", next, err)
	}
	var bindings int
	if err := db.DB.QueryRow("SELECT count(*) FROM run_schedules").Scan(&bindings); err != nil || bindings != 1 {
		t.Fatal("retry claimed another Cron identity", bindings, err)
	}
}

func TestCronRestartUnknownDoesNotAdoptFiringOrStartAnotherRun(t *testing.T) {
	s, db, service, root := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Persisted", Command: "echo never", Cron: "* * * * * *"})
	fire := cronFire()
	tx, err := db.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	request := runRequest(2)
	request.Intent = operations.Intent{Kind: "tasks.cron", ResourceType: "run", Options: []byte(`{}`)}
	claim, err := s.ops.ClaimTx(context.Background(), tx, request)
	if err != nil {
		t.Fatal(err)
	}
	id := "run_" + strings.Repeat("e", 32)
	if _, err := tx.Exec("INSERT INTO runs(id,task_id,task_name,command,source,status,scheduled_at,scheduled_virtual_at,created_at) VALUES(?,?,?,?,'cron','queued',?,?,?)", id, task.ID, task.Name, task.Command, fire.At.Format(time.RFC3339Nano), fire.Virtual.Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_submissions VALUES(?,?,?)", "admin", claim.Receipt.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_schedules VALUES(?,?,?)", task.ID, fire.At.Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ops.AdvanceTx(context.Background(), tx, "admin", claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "accepted", Phase: "admission", ResourceID: &id}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewService(db, s.ops, Options{RuntimeRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { restarted.Close(context.Background()); restarted.Wait() }()
	if err := restarted.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	replay, err := restarted.SubmitCron(context.Background(), task.ID, 1, fire)
	if err != nil || replay.Run.ID != id || replay.Run.Status != "unknown" || replay.Operation.State != "unknown" {
		t.Fatal("unknown firing adopted", replay, err)
	}
	if _, err := restarted.Stop(context.Background(), runRequest(3), id); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("unknown handle adopted", err)
	}
	fire.At = fire.At.Add(time.Second)
	fire.Virtual = fire.Virtual.Add(time.Second)
	if _, err := restarted.SubmitCron(context.Background(), task.ID, 1, fire); !errors.Is(err, ErrBusy) {
		t.Fatal("next firing replaced unknown", err)
	}
}
