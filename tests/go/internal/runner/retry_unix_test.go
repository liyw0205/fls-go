//go:build linux || android

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func retryFixture(t *testing.T) (*Service, *store.Store, *tasks.Service, string, tasks.Task, Submission, Run) {
	t.Helper()
	s, db, service, root := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Retry fixture", Command: "exit 7", Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 3600}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	parent := awaitRun(t, s, first.Run.ID)
	if parent.RetryRunID == nil || parent.Status != "failed" || parent.ReturnCode == nil || *parent.ReturnCode != 7 {
		t.Fatal("failure did not create a retry claim", parent)
	}
	next, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
	if err != nil || next.Status != "retry_wait" || next.RetryAttempt != 1 || next.RetryOf == nil || *next.RetryOf != parent.ID {
		t.Fatal("retry claim linkage", next, err)
	}
	assertPendingWithoutResources(t, s, root, next)
	return s, db, service, root, task, first, next
}

func retryReceipt(t *testing.T, s *Service, db *store.Store, run Run) operations.Receipt {
	t.Helper()
	var id string
	if err := db.DB.QueryRow("SELECT operation_id FROM run_submissions WHERE run_id=?", run.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ops.Get(context.Background(), "admin", id)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func awaitRunStatus(t *testing.T, s *Service, id, status string) Run {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, err := s.Get(context.Background(), "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == status {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not reach expected status", status, run)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunRetryRealIntervalAndIndependentEvidence(t *testing.T) {
	for _, key := range []string{"FLS_TASK_ID", "FLS_TASK_NAME", "FLS_TASK_PROCESS_NAME", "PYTHONUNBUFFERED"} {
		t.Setenv(key, "parent-value")
	}
	s, db, service, root := serviceFixture(t, 1)
	marker := filepath.Join(root, "once")
	env := map[string]*string{"MARKER": &marker, "TOKEN": envValue("retry-private-fixture"), "FLS_TASK_ID": envValue("task-value"), "FLS_TASK_NAME": envValue("task-value"), "FLS_TASK_PROCESS_NAME": envValue("task-value"), "PYTHONUNBUFFERED": envValue("0")}
	writeScript(t, root, "once.sh", "printf 'task-id=%s\\ntask-name=%s\\nprocess-name=%s\\nunbuffered=%s\\n' \"$FLS_TASK_ID\" \"$FLS_TASK_NAME\" \"$FLS_TASK_PROCESS_NAME\" \"$PYTHONUNBUFFERED\"\nif [ ! -f \"$MARKER\" ]; then echo first > \"$MARKER\"; exit 7; fi\nprintf retry-success\n")
	task := runTask(t, service, 1, tasks.Input{Name: "Real//retry::name", Command: "task once.sh", Retry: tasks.Retry{Attempts: 2, IntervalSeconds: 5}, Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	parent := awaitRun(t, s, first.Run.ID)
	if parent.RetryRunID == nil || parent.Status != "failed" || parent.ReturnCode == nil || *parent.ReturnCode != 7 {
		t.Fatal("missing original failure", parent)
	}
	next, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
	if err != nil || next.Status != "retry_wait" || next.LogID == nil || *next.LogID == *parent.LogID || *next.RetryIntervalSeconds != 5 {
		t.Fatal("missing independent retry evidence", next, err)
	}
	assertPendingWithoutResources(t, s, root, next)
	if _, err := s.Get(context.Background(), "other", next.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("retry crossed principal boundary", err)
	}
	// A committed retry retains its accepted command/environment/policy snapshot.
	changed := map[string]*string{"MARKER": envValue("wrong"), "TOKEN": envValue("changed")}
	if _, err := service.Update(context.Background(), runRequest(3), task.ID, 1, tasks.Input{Name: "Edited", Command: "exit 9", Retry: tasks.Retry{Attempts: 0}, Env: &changed}); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, next.ID)
	if finished.Status != "success" || finished.RetryAttempt != 1 || finished.MaxRetries != 2 || finished.RetryRunID != nil || finished.Command != "task once.sh" || finished.StartedAt == nil || finished.StartedAt.Before(next.CreatedAt.Add(5*time.Second)) || finished.DurationSeconds == nil || *finished.DurationSeconds >= 1 {
		t.Fatal("retry snapshot/interval/execution clock", finished)
	}
	for _, run := range []Run{parent, finished} {
		log := taskEnvironmentLog(t, s, run)
		for _, want := range []string{"task-id=" + task.ID, "task-name=Real//retry::name", "process-name=fls-task-Real_retry_name", "unbuffered=1"} {
			if !strings.Contains(log, want) {
				t.Fatalf("task/retry lost reserved environment snapshot %q: %s", want, log)
			}
		}
		if strings.Contains(log, "parent-value") || strings.Contains(log, "task-value") || strings.Contains(log, "Edited") {
			t.Fatal("task/retry reread a conflicting environment or name", log)
		}
	}
	current, err := service.Get(context.Background(), task.ID)
	if err != nil || current.RunCount != 2 {
		t.Fatal("waiting retry counted as an execution", current, err)
	}
	parentReceipt, err := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil || parentReceipt.State != "failed" || strings.Contains(string(parentReceipt.Result), "retry-private-fixture") {
		t.Fatal("parent result changed or leaked environment", parentReceipt, err)
	}
	var evidence struct {
		Run Run `json:"run"`
	}
	if json.Unmarshal(parentReceipt.Result, &evidence) != nil || evidence.Run.RetryRunID == nil || *evidence.Run.RetryRunID != next.ID {
		t.Fatal("parent receipt omitted next attempt", parentReceipt)
	}
	if receipt := retryReceipt(t, s, db, finished); receipt.State != "succeeded" || receipt.Kind != "tasks.retry" {
		t.Fatal("retry receipt did not finish independently", receipt)
	}
	replay, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || replay.Run.ID != parent.ID || replay.Run.RetryRunID == nil || replay.Operation.Version != parentReceipt.Version {
		t.Fatal("replay created another chain", replay, err)
	}
}

func TestRunRetryAttemptsAreBoundedAndStartFailuresDoNotInventExit(t *testing.T) {
	for _, command := range []string{"exit 7", "task missing.sh"} {
		t.Run(command, func(t *testing.T) {
			s, db, service, _ := serviceFixture(t, 1)
			s.retryWait = func(int) time.Duration { return 5 * time.Millisecond }
			task := runTask(t, service, 1, tasks.Input{Name: "Bounded retry", Command: command, Retry: tasks.Retry{Attempts: 5, IntervalSeconds: 5}})
			first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			id := first.Run.ID
			for attempt := 0; attempt <= 5; attempt++ {
				run := awaitRun(t, s, id)
				if run.RetryAttempt != attempt || run.MaxRetries != 5 || !run.SlotReleased {
					t.Fatal("retry count", run)
				}
				if command == "task missing.sh" && (run.Status != "start_failed" || run.StartedAt != nil || run.ReturnCode != nil) {
					t.Fatal("start failure fabricated execution evidence", run)
				}
				if receipt := retryReceipt(t, s, db, run); receipt.State != "failed" {
					t.Fatal("attempt did not retain failed receipt", receipt)
				}
				if attempt == 5 {
					if run.RetryRunID != nil {
						t.Fatal("retry exceeded maximum", run)
					}
				} else {
					if run.RetryRunID == nil {
						t.Fatal("retry stopped before maximum", run)
					}
					id = *run.RetryRunID
				}
			}
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 6 {
				t.Fatal("unexpected retry chain size", count, err)
			}
		})
	}
}

func TestRunRetryStopDisableDeleteAndUpdateCancelPendingToken(t *testing.T) {
	for _, action := range []string{"stop", "disable", "delete", "update", "bulk"} {
		t.Run(action, func(t *testing.T) {
			s, db, service, root, task, _, next := retryFixture(t)
			var err error
			switch action {
			case "stop":
				_, err = s.Stop(context.Background(), runRequest(3), next.ID)
			case "disable":
				_, err = service.Flag(context.Background(), runRequest(3), task.ID, 1, "enabled", false)
			case "delete":
				_, err = service.Delete(context.Background(), runRequest(3), task.ID, 1)
			case "update":
				no := false
				_, err = service.Update(context.Background(), runRequest(3), task.ID, 1, tasks.Input{Name: task.Name, Command: task.Command, Enabled: &no, Retry: task.Retry})
			case "bulk":
				input, _ := json.Marshal(tasks.Bulk{Action: "disable", Items: []tasks.BulkItem{{ID: task.ID, Revision: 1}}})
				var change operations.Change
				change, err = service.BulkHandler(context.Background(), jobs.Job{ID: "retry-bulk-fixture", Principal: "admin", Input: input}, func(json.RawMessage) error { return nil })
				if err == nil && change.State != "succeeded" {
					t.Fatal("bulk did not complete", change)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			finished := awaitRun(t, s, next.ID)
			if finished.Status != "stopped" || !finished.StopRequested || finished.StopReason != "stop_requested" || finished.RetryRunID != nil || finished.StartedAt != nil || finished.ReturnCode != nil {
				t.Fatal("pending retry cancellation", finished)
			}
			if action == "delete" && finished.TaskID != nil {
				t.Fatal("deleted task retained mutable reference", finished)
			}
			if _, err := os.Stat(filepath.Join(root, "log", *next.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cancelled retry created log", err)
			}
			if receipt := retryReceipt(t, s, db, finished); receipt.State != "cancelled" {
				t.Fatal("retry cancellation receipt", receipt)
			}
		})
	}
}

func TestRunRetryNewManualAdmissionCancelsOnlyCommittedPendingRetry(t *testing.T) {
	s, db, _, _, task, first, next := retryFixture(t)
	if replay, err := s.Submit(context.Background(), runRequest(2), task.ID, 1); err != nil || replay.Run.ID != first.Run.ID {
		t.Fatal("parent replay", replay, err)
	}
	assertWaiting := func() {
		t.Helper()
		run, err := s.Get(context.Background(), "admin", next.ID)
		if err != nil || run.Status != "retry_wait" || run.StopRequested || run.SlotReleased {
			t.Fatal("failed/replayed request changed pending retry", run, err)
		}
	}
	assertWaiting()
	if _, err := s.Submit(context.Background(), runRequest(3), task.ID, 2); !errors.Is(err, ErrStale) {
		t.Fatal("stale manual run", err)
	}
	if _, err := db.DB.Exec("CREATE TRIGGER reject_new_manual BEFORE INSERT ON runs WHEN NEW.source='manual' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(context.Background(), runRequest(4), task.ID, 1); err == nil {
		t.Fatal("manual insertion failure was ignored")
	}
	assertWaiting()
	if _, err := db.DB.Exec("DROP TRIGGER reject_new_manual"); err != nil {
		t.Fatal(err)
	}
	newRun, err := s.Submit(context.Background(), runRequest(4), task.ID, 1)
	if err != nil || newRun.Run.Source != "manual" || newRun.Run.RetryAttempt != 0 {
		t.Fatal("fresh manual admission", newRun, err)
	}
	old := awaitRun(t, s, next.ID)
	if old.Status != "stopped" || old.Message != "task_superseded_before_start" || retryReceipt(t, s, db, old).State != "cancelled" {
		t.Fatal("old retry token was not cancelled atomically", old)
	}
	parent := awaitRun(t, s, newRun.Run.ID)
	if parent.RetryRunID == nil {
		t.Fatal("fresh manual run did not retain own retry", parent)
	}
	if _, err := s.Submit(context.Background(), runRequest(4), task.ID, 1); err != nil {
		t.Fatal(err)
	}
	current, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
	if err != nil || current.Status != "retry_wait" {
		t.Fatal("manual replay cancelled the newer retry", current, err)
	}
}

func TestRunRetryScheduleAndReadyFailuresPreserveClaims(t *testing.T) {
	for _, phase := range []string{"retry_wait", "retry_ready"} {
		t.Run(phase, func(t *testing.T) {
			s, db, service, root := serviceFixture(t, 1)
			s.retryWait = func(int) time.Duration { return 5 * time.Millisecond }
			task := runTask(t, service, 1, tasks.Input{Name: "Fault", Command: "exit 7", Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 5}})
			if _, err := db.DB.Exec("CREATE TRIGGER reject_retry_event BEFORE INSERT ON operation_events WHEN NEW.phase='" + phase + "' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
				t.Fatal(err)
			}
			first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				s.mu.Lock()
				fault := s.fault
				s.mu.Unlock()
				if fault != nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("runner failed to record retry persistence fault")
				}
				time.Sleep(5 * time.Millisecond)
			}
			parent, err := s.Get(context.Background(), "admin", first.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "retry_wait" {
				if parent.SlotReleased || parent.RetryRunID != nil || retryReceipt(t, s, db, parent).State != "running" {
					t.Fatal("retry schedule fault partially committed parent", parent)
				}
				var count int
				if err := db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 1 {
					t.Fatal("retry fault left orphan child", count, err)
				}
			} else {
				if !parent.SlotReleased || parent.RetryRunID == nil {
					t.Fatal("missing committed parent", parent)
				}
				next, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
				if err != nil || next.Status != "retry_wait" || next.SlotReleased || retryReceipt(t, s, db, next).State != "accepted" {
					t.Fatal("retry ready fault lost waiting claim", next, err)
				}
				assertPendingWithoutResources(t, s, root, next)
			}
		})
	}
}

func TestRunRetryTaskCancellationFailureRollsBackTimerAndReceipt(t *testing.T) {
	s, db, service, root, task, _, next := retryFixture(t)
	if _, err := db.DB.Exec("CREATE TRIGGER reject_retry_cancel BEFORE INSERT ON operation_events WHEN NEW.phase='task_cancel' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Flag(context.Background(), runRequest(3), task.ID, 1, "enabled", false); err == nil {
		t.Fatal("cancellation event failure was ignored")
	}
	current, err := service.Get(context.Background(), task.ID)
	if err != nil || !current.Enabled || current.Revision != 1 {
		t.Fatal("task cancellation partially committed", current, err)
	}
	run, err := s.Get(context.Background(), "admin", next.ID)
	if err != nil || run.Status != "retry_wait" || run.StopRequested || retryReceipt(t, s, db, run).State != "accepted" {
		t.Fatal("retry cancellation partially committed", run, err)
	}
	assertPendingWithoutResources(t, s, root, run)
	if _, err := db.DB.Exec("DROP TRIGGER reject_retry_cancel"); err != nil {
		t.Fatal(err)
	}
}

func TestRunRetryShutdownWakesLongTimerAndDisabledManualDoesNotRetry(t *testing.T) {
	s, db, _, _, task, _, next := retryFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal("shutdown waited for retry interval", err)
	}
	s.Wait()
	finished, err := s.Get(context.Background(), "admin", next.ID)
	if err != nil || !finished.SlotReleased || finished.Status != "stopped" || finished.StopReason != "service_shutdown" || finished.RetryRunID != nil {
		t.Fatal("shutdown retry cancellation", finished, err)
	}
	if receipt := retryReceipt(t, s, db, finished); receipt.State != "cancelled" {
		t.Fatal("shutdown retry receipt", receipt)
	}
	other, _, service2, _ := serviceFixture(t, 1)
	no := false
	task = runTask(t, service2, 1, tasks.Input{Name: "Disabled manual", Command: "exit 7", Enabled: &no, Retry: tasks.Retry{Attempts: 2, IntervalSeconds: 5}})
	first, err := other.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if run := awaitRun(t, other, first.Run.ID); run.Status != "failed" || run.RetryRunID != nil {
		t.Fatal("disabled task retried after explicit manual execution", run)
	}
}

func TestRunRetryPolicyRejectsMissingNullAndDuplicateFields(t *testing.T) {
	for _, raw := range []string{`{}`, `{"attempts":1}`, `{"attempts":null,"interval_seconds":5}`, `{"attempts":1,"interval_seconds":null}`, `{"attempts":1,"attempts":2,"interval_seconds":5}`, `{"attempts":6,"interval_seconds":5}`, `{"attempts":1,"interval_seconds":4}`, `{"attempts":1,"interval_seconds":3601}`, `{"attempts":1,"interval_seconds":5,"unknown":0}`} {
		if _, _, err := retryPolicy(raw); !errors.Is(err, operations.ErrCorrupt) {
			t.Fatal("corrupt retry policy accepted", raw, err)
		}
	}
}

func TestRunRetryReadyWaitsForBoundedQueueWithoutExecutionCapacity(t *testing.T) {
	s, db, service, root := serviceFixtureLimits(t, 1, 1)
	s.retryWait = func(int) time.Duration { return time.Second }
	s.pickDelay = func(max int) (int, error) { return max, nil }
	task := runTask(t, service, 1, tasks.Input{Name: "Waiting retry", Command: "exit 7", Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 5}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	parent := awaitRun(t, s, first.Run.ID)
	if parent.RetryRunID == nil {
		t.Fatal("missing waiting retry", parent)
	}
	hold := runTask(t, service, 3, tasks.Input{Name: "Holder", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
	queued := runTask(t, service, 4, tasks.Input{Name: "FIFO", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
	a, err := s.Submit(context.Background(), runRequest(5), hold.ID, 1)
	if err != nil || a.Run.Status != "delaying" {
		t.Fatal("retry_wait consumed execution capacity", a, err)
	}
	b, err := s.Submit(context.Background(), runRequest(6), queued.ID, 1)
	if err != nil || b.Run.Status != "queued" {
		t.Fatal("FIFO queue admission", b, err)
	}
	time.Sleep(1200 * time.Millisecond)
	next, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
	if err != nil || next.Status != "retry_wait" {
		t.Fatal("retry exceeded queue capacity", next, err)
	}
	assertPendingWithoutResources(t, s, root, next)
	if _, err := s.Stop(context.Background(), runRequest(7), b.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitRun(t, s, b.Run.ID)
	awaitRunStatus(t, s, next.ID, "queued")
	manual, err := s.Submit(context.Background(), runRequest(8), task.ID, 1)
	if err != nil || manual.Run.Status != "queued" {
		t.Fatal("manual request could not replace a full queued retry", manual, err)
	}
	old := awaitRun(t, s, next.ID)
	if old.Status != "stopped" || old.Message != "task_superseded_before_start" {
		t.Fatal("full queue replacement did not cancel old token", old)
	}
	if _, err := service.Flag(context.Background(), runRequest(9), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, manual.Run.ID)
	if finished.Status != "stopped" || retryReceipt(t, s, db, finished).State != "cancelled" {
		t.Fatal("queued retry was not cancelled", finished)
	}
	if _, err := s.Stop(context.Background(), runRequest(10), a.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitRun(t, s, a.Run.ID)
}

func TestRunRetrySamplesEachClaimFromFixedDelayPolicy(t *testing.T) {
	s, db, service, root := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"random_delay_seconds":3}`)
	calls := 0
	s.pickDelay = func(max int) (int, error) {
		calls++
		if max != 3 {
			return 0, errors.New("accepted delay limit changed")
		}
		if calls == 1 {
			return 1, nil
		}
		return max, nil
	}
	task := runTask(t, service, 1, tasks.Input{Name: "Retry delay", Command: "exit 7", RandomDelay: tasks.Delay{Mode: "default"}, Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 3600}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	setTimeoutPolicy(t, db, `{"random_delay_seconds":99}`)
	parent := awaitRun(t, s, first.Run.ID)
	if parent.RetryRunID == nil || *parent.DelaySeconds != 1 {
		t.Fatal("original sampled delay", parent)
	}
	next, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
	if err != nil || next.DelaySeconds == nil || *next.DelaySeconds != 3 {
		t.Fatal("retry did not sample its own fixed-policy delay", next, err)
	}
	assertPendingWithoutResources(t, s, root, next)
	if _, err := s.Submit(context.Background(), runRequest(2), task.ID, 1); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	count := calls
	s.mu.Unlock()
	if count != 2 {
		t.Fatal("replay resampled retry", count)
	}
}

func TestRunRetryTimeoutCanRetryButManualStopCancelsStartedAttempt(t *testing.T) {
	s, db, service, root := serviceFixture(t, 1)
	s.retryWait = func(int) time.Duration { return 5 * time.Millisecond }
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	marker, ready := filepath.Join(root, "once"), filepath.Join(root, "ready")
	env := map[string]*string{"MARKER": &marker, "READY": &ready}
	writeScript(t, root, "timeout.sh", "trap 'exit 0' TERM\nif [ -f \"$MARKER\" ]; then echo ready > \"$READY\"; else echo first > \"$MARKER\"; fi\nwhile :; do sleep 0.01; done\n")
	task := runTask(t, service, 1, tasks.Input{Name: "Timeout retry", Command: "task timeout.sh", Retry: tasks.Retry{Attempts: 2, IntervalSeconds: 5}, Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	parent := awaitRun(t, s, first.Run.ID)
	if parent.Status != "timeout" || parent.RetryRunID == nil || !parent.StopRequested || parent.StopReason != "task_timeout" || parent.ReturnCode == nil || *parent.ReturnCode != 0 {
		t.Fatal("verified timeout did not create retry", parent)
	}
	awaitFile(t, ready)
	awaitRunStatus(t, s, *parent.RetryRunID, "running")
	if _, err := s.Submit(context.Background(), runRequest(3), task.ID, 1); !errors.Is(err, ErrBusy) {
		t.Fatal("manual run replaced a started retry", err)
	}
	if _, err := service.Flag(context.Background(), runRequest(4), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	current, err := s.Get(context.Background(), "admin", *parent.RetryRunID)
	if err != nil || current.Status != "running" || current.StopRequested {
		t.Fatal("disable implicitly stopped a started retry", current, err)
	}
	if _, err := s.Stop(context.Background(), runRequest(5), current.ID); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, current.ID)
	if finished.Status != "stopped" || finished.StopReason != "stop_requested" || finished.RetryRunID != nil || retryReceipt(t, s, db, finished).State != "cancelled" {
		t.Fatal("manual stop did not cancel further retries", finished)
	}
}

func TestRunRetryRestartPreservesUnknownWithoutAdoptingToken(t *testing.T) {
	s, db, service, root := serviceFixture(t, 1)
	task := runTask(t, service, 1, tasks.Input{Name: "Persisted retry", Command: "echo never", Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 5}})
	tx, err := db.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	request := runRequest(2)
	request.Intent = operations.Intent{Kind: "tasks.run", ResourceType: "run", Revisions: map[string]int64{task.ID: 1}, Options: []byte(`{"task_id":"` + task.ID + `"}`)}
	claim, err := s.ops.ClaimTx(context.Background(), tx, request)
	if err != nil {
		t.Fatal(err)
	}
	id := "run_" + strings.Repeat("e", 32)
	if _, err := tx.Exec("INSERT INTO runs(id,task_id,task_name,command,source,status,retry_attempt,max_retries,retry_interval_seconds,delay_seconds,timeout_seconds,created_at) VALUES(?,?,?,?,'retry','retry_wait',1,1,5,0,1800,?)", id, task.ID, task.Name, task.Command, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_submissions VALUES(?,?,?)", "admin", claim.Receipt.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ops.AdvanceTx(context.Background(), tx, "admin", claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "accepted", Phase: "retry_wait", ResourceID: &id}); err != nil {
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
	replay, err := restarted.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || replay.Run.Status != "unknown" || replay.Run.RetryAttempt != 1 || replay.Run.RetryIntervalSeconds == nil || *replay.Run.RetryIntervalSeconds != 5 || replay.Run.SlotReleased || replay.Operation.State != "unknown" {
		t.Fatal("restart adopted or lost pending retry", replay, err)
	}
	if _, err := restarted.Stop(context.Background(), runRequest(3), id); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("restart adopted a pending retry", err)
	}
	if _, err := restarted.Submit(context.Background(), runRequest(4), task.ID, 1); !errors.Is(err, ErrBusy) {
		t.Fatal("manual run replaced unowned unknown retry", err)
	}
}
