//go:build linux || android

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func assertPendingWithoutResources(t *testing.T, s *Service, root string, run Run) {
	t.Helper()
	if run.StartedAt != nil || run.ReturnCode != nil || run.EndedAt != nil || run.SlotReleased {
		t.Fatal("pending run invented execution evidence", run)
	}
	if _, err := os.Stat(filepath.Join(root, "log", *run.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pending run created a log", err)
	}
	s.mu.Lock()
	active := s.active[run.ID]
	started := active != nil && (active.execution != nil || active.preparing)
	s.mu.Unlock()
	if started {
		t.Fatal("pending run created process/build resources")
	}
}

func TestRunDelayUsesImmutableRandomPolicySnapshot(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 4)
	setTimeoutPolicy(t, db, `{"random_delay_seconds":17,"max_active_runs":null}`)
	var calls atomic.Int32
	s.pickDelay = func(max int) (int, error) { calls.Add(1); return max, nil }
	task := runTask(t, taskService, 1, tasks.Input{Name: "Default delay", Command: "echo never", RandomDelay: tasks.Delay{Mode: "default", Seconds: 120}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || first.Run.DelaySeconds == nil || *first.Run.DelaySeconds != 17 || first.Run.Status != "delaying" || first.Operation.State != "accepted" {
		t.Fatal("default policy snapshot", first, err)
	}
	assertPendingWithoutResources(t, s, root, first.Run)
	setTimeoutPolicy(t, db, `{"random_delay_seconds":1}`)
	*first.Run.DelaySeconds = 99
	replay, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || replay.Run.DelaySeconds == nil || *replay.Run.DelaySeconds != 17 || calls.Load() != 1 {
		t.Fatal("replay resampled or mutated the delay", replay, err)
	}
	if _, err := s.Stop(context.Background(), runRequest(3), task.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("task ID stopped a run", err)
	}
	if _, err := s.Stop(context.Background(), runRequest(4), replay.Run.ID); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, replay.Run.ID)
	if finished.Status != "stopped" || finished.Message != "stop_requested_while_delaying" || finished.ReturnCode != nil || finished.StartedAt != nil || !finished.SlotReleased {
		t.Fatal("delay cancellation evidence", finished)
	}
	receipt, _ := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if receipt.State != "cancelled" {
		t.Fatal("delay cancellation did not finish original operation")
	}
	for _, event := range receipt.Events {
		if event.State == "running" {
			t.Fatal("delayed cancellation fabricated a start", event)
		}
	}
}

func TestRunDelayEndsBeforeExecutionTimeoutStarts(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Real delay", Command: "printf after-delay", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 1}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || first.Run.Status != "delaying" || *first.Run.DelaySeconds != 1 {
		t.Fatal(first, err)
	}
	assertPendingWithoutResources(t, s, root, first.Run)
	current, err := taskService.Get(context.Background(), task.ID)
	if err != nil || current.RunCount != 0 {
		t.Fatal("delay counted as execution", current, err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "success" || finished.StartedAt == nil || finished.StartedAt.Sub(first.Run.CreatedAt) < time.Second || finished.DurationSeconds == nil || *finished.DurationSeconds >= 1 || !finished.SlotReleased {
		t.Fatal("delay did not exclude execution clock", finished)
	}
	receipt, _ := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	seen := false
	for _, event := range receipt.Events {
		if event.Phase == "delay_complete" && event.State == "accepted" {
			seen = true
		}
	}
	if !seen || receipt.State != "succeeded" {
		t.Fatal("delay completion was not durably recorded", receipt)
	}
}

func TestRunDelayCountsFromDequeueNotAdmission(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	writeScript(t, root, "hold.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	a := runTask(t, taskService, 1, tasks.Input{Name: "Active", Command: "task hold.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Delayed queued", Command: "echo delayed", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 1}})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	assertPendingWithoutResources(t, s, root, queued.Run)
	released := time.Now()
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	awaitRun(t, s, first.Run.ID)
	finished := awaitRun(t, s, queued.Run.ID)
	if finished.Status != "success" || finished.StartedAt == nil || finished.StartedAt.Before(released.Add(time.Second)) {
		t.Fatal("delay ran while still queued", finished)
	}
}

func TestRunDelayRejectsCorruptPoliciesAndRollsBackClaim(t *testing.T) {
	for _, value := range []string{`null`, `-1`, `121`, `1.5`, `"1"`, `true`} {
		t.Run(value, func(t *testing.T) {
			s, db, taskService, _ := serviceFixture(t, 1)
			task := runTask(t, taskService, 1, tasks.Input{Name: "Invalid policy", Command: "echo no", RandomDelay: tasks.Delay{Mode: "default"}})
			setTimeoutPolicy(t, db, `{"random_delay_seconds":`+value+`}`)
			if _, err := s.Submit(context.Background(), runRequest(2), task.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal("bad delay policy was accepted", err)
			}
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 0 {
				t.Fatal("bad policy left a run", count, err)
			}
			if _, err := s.ops.ByRequest(context.Background(), "admin", runRequest(2).RequestID); !errors.Is(err, operations.ErrNotFound) {
				t.Fatal("bad delay policy consumed claim", err)
			}
		})
	}
}

func TestRunDelayTaskDisableDeleteCancelAtomicallyAndDoNotReplay(t *testing.T) {
	for _, queued := range []bool{false, true} {
		for _, action := range []string{"disable", "delete", "update"} {
			t.Run(action+map[bool]string{true: "-queued", false: "-delaying"}[queued], func(t *testing.T) {
				s, _, taskService, root := serviceFixture(t, 1)
				s.pickDelay = func(max int) (int, error) { return max, nil }
				task := runTask(t, taskService, 1, tasks.Input{Name: "Cancelled", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
				if queued {
					hold := runTask(t, taskService, 2, tasks.Input{Name: "Occupied delay", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
					if _, err := s.Submit(context.Background(), runRequest(3), hold.ID, 1); err != nil {
						t.Fatal(err)
					}
				}
				first, err := s.Submit(context.Background(), runRequest(4), task.ID, 1)
				if err != nil {
					t.Fatal(err)
				}
				assertPendingWithoutResources(t, s, root, first.Run)
				apply := func() (operations.Receipt, error) {
					switch action {
					case "delete":
						return taskService.Delete(context.Background(), runRequest(5), task.ID, 1)
					case "update":
						disabled := false
						return taskService.Update(context.Background(), runRequest(5), task.ID, 1, tasks.Input{Name: "Disabled", Command: "echo updated", Enabled: &disabled, RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
					default:
						return taskService.Flag(context.Background(), runRequest(5), task.ID, 1, "enabled", false)
					}
				}
				change, err := apply()
				if err != nil || change.State != "succeeded" {
					t.Fatal("pending cancellation blocked task write", change, err)
				}
				finished := assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
				if finished.StartedAt != nil || finished.ReturnCode != nil || !finished.StopRequested || finished.StopReason != "stop_requested" {
					t.Fatal("task cancellation invented execution", finished)
				}
				if _, err := os.Stat(filepath.Join(root, "log", *first.Run.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("task cancellation created log", err)
				}
				if action == "delete" {
					if finished.TaskID != nil {
						t.Fatal("deleted task binding was retained", finished)
					}
					if replay, err := apply(); err != nil || replay.ID != change.ID {
						t.Fatal("delete replay did not return original receipt", replay, err)
					}
					return
				}
				if _, err := taskService.Flag(context.Background(), runRequest(6), task.ID, 2, "enabled", true); err != nil {
					t.Fatal(err)
				}
				next, err := s.Submit(context.Background(), runRequest(7), task.ID, 3)
				if err != nil {
					t.Fatal("reenabled task could not run", err)
				}
				if replay, err := apply(); err != nil || replay.ID != change.ID {
					t.Fatal("disable replay did not return original receipt", replay, err)
				}
				pending, _ := s.Get(context.Background(), "admin", next.Run.ID)
				if pending.StopRequested || pending.SlotReleased {
					t.Fatal("replayed task write cancelled a new run", pending)
				}
			})
		}
	}
}

func TestRunDelayTaskCancellationRollsBackOnWriteOrEventFailure(t *testing.T) {
	for _, target := range []string{"task", "event"} {
		t.Run(target, func(t *testing.T) {
			s, db, taskService, root := serviceFixture(t, 1)
			s.pickDelay = func(max int) (int, error) { return max, nil }
			task := runTask(t, taskService, 1, tasks.Input{Name: "Rollback", Command: "echo no", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
			first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			trigger := "CREATE TRIGGER reject_pending_cancel BEFORE UPDATE OF enabled ON tasks BEGIN SELECT RAISE(ABORT,'injected'); END"
			if target == "event" {
				trigger = "CREATE TRIGGER reject_pending_cancel BEFORE INSERT ON operation_events WHEN NEW.phase='task_cancel' BEGIN SELECT RAISE(ABORT,'injected'); END"
			}
			if _, err := db.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			if _, err := taskService.Flag(context.Background(), runRequest(3), task.ID, 1, "enabled", false); err == nil {
				t.Fatal("failed transaction accepted cancellation")
			}
			pending := assertRecoveryReceipt(t, s, first, "delaying", "accepted", false)
			assertPendingWithoutResources(t, s, root, pending)
			if pending.StopRequested {
				t.Fatal("failed write retained stop intent", pending)
			}
			if current, err := taskService.Get(context.Background(), task.ID); err != nil || !current.Enabled || current.Revision != 1 {
				t.Fatal("failed cancellation partially disabled task", current, err)
			}
			if _, err := db.DB.Exec("DROP TRIGGER reject_pending_cancel"); err != nil {
				t.Fatal(err)
			}
			if _, err := taskService.Flag(context.Background(), runRequest(3), task.ID, 1, "enabled", false); err != nil {
				t.Fatal("rolled-back key could not be retried", err)
			}
			assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
		})
	}
}

func TestRunDelayDisableDoesNotStopStartedProcess(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	writeScript(t, root, "hold.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	task := runTask(t, taskService, 1, tasks.Input{Name: "Do not kill", Command: "task hold.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	if _, err := taskService.Flag(context.Background(), runRequest(3), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Get(context.Background(), "admin", first.Run.ID)
	if current.Status != "running" || current.StopRequested || current.SlotReleased {
		t.Fatal("disabling implicitly terminated a started script", current)
	}
	if _, err := taskService.Delete(context.Background(), runRequest(4), task.ID, 2); !errors.Is(err, tasks.ErrBusy) {
		t.Fatal("deleting ignored a started script", err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if finished := awaitRun(t, s, first.Run.ID); finished.Status != "success" {
		t.Fatal("disabled script did not finish naturally", finished)
	}
}

func TestRunDelayDisableDuringPreparationWaitsForResourceRelease(t *testing.T) {
	s, _, taskService, _ := serviceFixture(t, 1)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Preparation", Command: "echo never"})
	release, entered := gateCommandBuild(t, s)
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("preparation did not reach controlled gate")
	}
	if _, err := taskService.Flag(context.Background(), runRequest(3), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Get(context.Background(), "admin", first.Run.ID)
	if !current.StopRequested || current.SlotReleased || current.ReturnCode != nil || current.Status != "starting" {
		t.Fatal("disable prematurely released preparation", current)
	}
	if _, err := taskService.Delete(context.Background(), runRequest(4), task.ID, 2); !errors.Is(err, tasks.ErrBusy) {
		t.Fatal("delete ignored a live preparation resource", err)
	}
	release()
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "start_failed" || finished.Message != "task_disabled_before_start" || finished.ReturnCode != nil || finished.StartedAt != nil || !finished.SlotReleased {
		t.Fatal("disable executed a prepared command", finished)
	}
}

func TestRunDelayTransitionFailureKeepsDurableClaimButReleasesShutdownResources(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Delay fault", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 1}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("CREATE TRIGGER reject_delay_transition BEFORE UPDATE OF status ON runs WHEN NEW.status='starting' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	s.wg.Wait()
	current := assertRecoveryReceipt(t, s, first, "delaying", "accepted", false)
	if _, err := os.Stat(filepath.Join(root, "log", *current.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed transition opened a log", err)
	}
	if _, err := s.Submit(context.Background(), runRequest(3), task.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("failed delay transition allowed new admission", err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_delay_transition"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err == nil {
		t.Fatal("close hid a delay transition persistence failure")
	}
	s.Wait()
}

func TestRunDelayPreviewDeleteIsReadOnlyAndBulkDisableUsesCoordinator(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	s.pickDelay = func(max int) (int, error) { return max, nil }
	if err := taskService.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Preview", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := s.ops.Preview(context.Background(), "admin", operations.PreviewRequest{Kind: "tasks.delete", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 1}, Options: []byte(`{}`)})
	if err != nil || len(preview.Items) != 1 || !preview.Items[0].CanApply {
		t.Fatal("preview rejected cancellable pending run", preview, err)
	}
	assertPendingWithoutResources(t, s, root, assertRecoveryReceipt(t, s, first, "delaying", "accepted", false))
	input, _ := json.Marshal(tasks.Bulk{Action: "disable", Items: []tasks.BulkItem{{ID: task.ID, Revision: 1}}})
	change, err := taskService.BulkHandler(context.Background(), jobs.Job{ID: "job-fixture", Principal: "admin", Input: input}, func(json.RawMessage) error { return nil })
	if err != nil || change.State != "succeeded" {
		t.Fatal("bulk disable bypassed pending cancellation", change, err)
	}
	assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
}

func TestRunDelayShutdownCancelsWithoutStartingResources(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	s.pickDelay = func(max int) (int, error) { return max, nil }
	task := runTask(t, taskService, 1, tasks.Input{Name: "Shutdown delay", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	assertPendingWithoutResources(t, s, root, first.Run)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal("shutdown waited for the uncancelled delay", err)
	}
	s.Wait()
	finished := assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
	if finished.StopReason != "service_shutdown" || finished.StartedAt != nil || finished.ReturnCode != nil {
		t.Fatal("delay shutdown invented process evidence", finished)
	}
}

func TestRunDelayRestartDoesNotAdoptOrStartPendingDelay(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Persisted delay", Command: "echo never", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 120}})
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
	if _, err := tx.Exec("INSERT INTO runs(id,task_id,task_name,command,source,status,delay_seconds,timeout_seconds,created_at) VALUES(?,?,?,?,'manual','delaying',120,1800,?)", id, task.ID, task.Name, task.Command, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_submissions VALUES(?,?,?)", "admin", claim.Receipt.ID, id); err != nil {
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
	replay, err := restarted.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || replay.Run.Status != "unknown" || replay.Run.DelaySeconds == nil || *replay.Run.DelaySeconds != 120 || replay.Run.SlotReleased || replay.Operation.State != "unknown" {
		t.Fatal("restart resampled or restarted pending delay", replay, err)
	}
	if _, err := restarted.Stop(context.Background(), runRequest(3), id); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("restart adopted a pending delay", err)
	}
	taskService.SetRunCoordinator(restarted)
	if _, err := taskService.Delete(context.Background(), runRequest(4), task.ID, 1); !errors.Is(err, tasks.ErrBusy) {
		t.Fatal("task mutation resolved an unowned unknown", err)
	}
}

func TestRunDelayRandomSamplerRespectsInclusiveBounds(t *testing.T) {
	for _, max := range []int{1, 2, 17, 120} {
		for i := 0; i < 32; i++ {
			value, err := randomDelay(max)
			if err != nil || value < 1 || value > max {
				t.Fatal("random delay exceeded policy limits", max, value, err)
			}
		}
	}
}
