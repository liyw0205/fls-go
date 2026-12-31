//go:build linux || android

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/tasks"
)

var errControlledRelease = errors.New("controlled release failure")

type retainedProcess struct {
	managedProcess
	observationFailed       chan struct{}
	denySignal, denyRelease atomic.Bool
	signals, releaseChecks  atomic.Int32
	releaseGate             <-chan struct{}
	releaseEntered          chan struct{}
	waitGate                <-chan struct{}
}

func (p *retainedProcess) Wait(ctx context.Context) (platform.ProcessExit, error) {
	select {
	case <-p.observationFailed:
		if p.waitGate != nil {
			select {
			case <-p.waitGate:
			case <-ctx.Done():
				return platform.ProcessExit{}, ctx.Err()
			}
		}
		return platform.ProcessExit{}, errControlledRelease
	case <-ctx.Done():
		return platform.ProcessExit{}, ctx.Err()
	}
}

func (p *retainedProcess) StopRetryAvailable() bool { return true }

func (p *retainedProcess) ReleasePending() bool {
	if p.waitGate != nil {
		select {
		case <-p.observationFailed:
			return true
		default:
		}
	}
	return p.managedProcess.ReleasePending()
}

func (p *retainedProcess) Interrupt(grace time.Duration) error {
	p.signals.Add(1)
	if p.denySignal.Load() {
		return errControlledRelease
	}
	return p.managedProcess.Interrupt(grace)
}

func (p *retainedProcess) RetryRelease(ctx context.Context) (platform.ProcessExit, error) {
	p.releaseChecks.Add(1)
	if p.releaseGate != nil {
		select {
		case p.releaseEntered <- struct{}{}:
		default:
		}
		select {
		case <-p.releaseGate:
		case <-ctx.Done():
			return platform.ProcessExit{}, ctx.Err()
		}
	}
	if p.denyRelease.Load() {
		return platform.ProcessExit{}, errControlledRelease
	}
	return p.managedProcess.RetryRelease(ctx)
}

// Gate only observation/release; the command, owned handle, logs and database
// are real. No process is adopted and no global production hook is installed.
func retainedRunFixture(t *testing.T, s *Service, taskService *tasks.Service, root string, n int) (Submission, *activeRun, *retainedProcess) {
	t.Helper()
	ready := filepath.Join(root, fmt.Sprintf("recovery-ready-%d", n))
	env := map[string]*string{"READY": &ready}
	task := runTask(t, taskService, n, tasks.Input{Name: fmt.Sprintf("Recovery %d", n), Command: `trap 'printf stopped; exit 0' TERM; printf ready > "$READY"; while :; do sleep 0.01; done`, Env: &env})
	for i := 0; i < s.maxActive; i++ {
		if _, err := s.database.DB.Exec("INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES(?,'capacity','fixture','manual','starting',?)", fmt.Sprintf("guard-%d-%d", n, i), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	submission, err := s.Submit(context.Background(), runRequest(n+1), task.ID, 1)
	if err != nil || submission.Run.Status != "queued" {
		t.Fatal("fixture failed to claim a queued run", submission, err)
	}
	for i := 0; i < s.maxActive; i++ {
		if _, err := s.database.DB.Exec("DELETE FROM runs WHERE id=?", fmt.Sprintf("guard-%d-%d", n, i)); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	active := s.active[submission.Run.ID]
	s.removeQueued(active)
	active.run.Status = "starting"
	s.mu.Unlock()
	if _, err := s.database.DB.Exec("UPDATE runs SET status='starting' WHERE id=?", active.run.ID); err != nil {
		t.Fatal(err)
	}
	file, err := s.logs.OpenFile(active.logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := LogIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.beginExecution(active, identity); err != nil {
		t.Fatal(err)
	}
	command, err := s.builder.Build(active.run.Command)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	process, err := platform.StartManagedProcess(platform.ProcessSpec{Args: command.Args, WorkingDir: command.WorkingDir, Env: active.env, Output: file})
	if err != nil {
		t.Fatal(err)
	}
	probe := &retainedProcess{managedProcess: process, observationFailed: make(chan struct{})}
	s.mu.Lock()
	active.execution = trackExecution(probe, started, file)
	active.env = nil
	s.mu.Unlock()
	if err := s.markRunning(active); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer s.wg.Done()
		defer close(active.workerDone)
		result, _ := active.execution.Wait(context.Background())
		if err := s.finish(active, result); err != nil {
			s.persistFault(active, err)
		}
	}()
	t.Cleanup(func() {
		probe.denySignal.Store(false)
		probe.denyRelease.Store(false)
		select {
		case <-probe.observationFailed:
		default:
			close(probe.observationFailed)
		}
		_ = process.Terminate()
	})
	awaitFile(t, ready)
	return submission, active, probe
}

func awaitRecovery(t *testing.T, s *Service, active *activeRun) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		pending := active.recovering
		s.mu.Unlock()
		if !pending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("owned recovery did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func assertRecoveryReceipt(t *testing.T, s *Service, submission Submission, status, state string, released bool) Run {
	t.Helper()
	run, err := s.Get(context.Background(), "admin", submission.Run.ID)
	if err != nil || run.Status != status || run.SlotReleased != released {
		t.Fatal("wrong persisted recovery run", run, err)
	}
	receipt, err := s.ops.Get(context.Background(), "admin", submission.Operation.ID)
	if err != nil || receipt.State != state {
		t.Fatal("original operation diverged", receipt, err)
	}
	var snapshot struct{ Run Run }
	if json.Unmarshal(receipt.Result, &snapshot) != nil || snapshot.Run.Status != status || snapshot.Run.SlotReleased != released {
		t.Fatal("original result diverged from run", string(receipt.Result))
	}
	return run
}

func TestRunRecoveryRetriesStopAndReleaseWithoutReplayingOrDispatchingEarly(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	b := runTask(t, taskService, 20, tasks.Input{Name: "After recovery", Command: "printf after-recovery"})
	queued, err := s.Submit(context.Background(), runRequest(21), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	close(probe.observationFailed)
	<-active.workerDone
	assertRecoveryReceipt(t, s, first, "unknown", "unknown", false)
	replay, err := s.Submit(context.Background(), runRequest(11), *first.Run.TaskID, 1)
	if err != nil || replay.Run.ID != first.Run.ID || replay.Operation.State != "unknown" {
		t.Fatal("faulted replay did not return its original claim", replay, err)
	}
	probe.denySignal.Store(true)
	probe.denyRelease.Store(true)
	stop, err := s.Stop(context.Background(), runRequest(30), first.Run.ID)
	if err != nil || stop.Operation.State != "succeeded" || !stop.Run.StopRequested {
		t.Fatal("failed signal lost durable stop intent", stop, err)
	}
	awaitRecovery(t, s, active)
	assertRecoveryReceipt(t, s, first, "unknown", "unknown", false)
	repeated, err := s.Stop(context.Background(), runRequest(30), first.Run.ID)
	if err != nil || repeated.Operation.ID != stop.Operation.ID || probe.signals.Load() != 1 || probe.releaseChecks.Load() != 1 {
		t.Fatal("same stop key repeated work", repeated, err)
	}
	probe.denySignal.Store(false)
	if _, err := s.Stop(context.Background(), runRequest(31), first.Run.ID); err != nil {
		t.Fatal("new key could not retry failed signal", err)
	}
	awaitRecovery(t, s, active)
	assertRecoveryReceipt(t, s, first, "unknown", "unknown", false)
	if _, err := os.Stat(filepath.Join(root, "log", *queued.Run.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed release dispatched queue", err)
	}
	if _, err := s.Submit(context.Background(), runRequest(32), b.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("pending release admitted new work", err)
	}
	probe.denyRelease.Store(false)
	if _, err := s.Stop(context.Background(), runRequest(33), first.Run.ID); err != nil {
		t.Fatal("accepted signal prevented failed release retry", err)
	}
	awaitRecovery(t, s, active)
	run := assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
	if run.ReturnCode == nil || *run.ReturnCode != 0 || run.DurationSeconds == nil || *run.DurationSeconds <= 0 || run.EndedAt == nil || run.StopReason != "stop_requested" {
		t.Fatal("recovery fabricated or lost evidence", run)
	}
	receipt, _ := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if receipt.Events[len(receipt.Events)-1].Phase != "reconcile" {
		t.Fatal("unknown outcome lacked explicit reconciliation event")
	}
	if run := awaitRun(t, s, queued.Run.ID); run.Status != "success" || !run.SlotReleased {
		t.Fatal("queue failed to resume after verified recovery", run)
	}
	file, err := s.OpenLog(context.Background(), "admin", *run.LogID)
	if err != nil {
		t.Fatal("recovered log identity was lost", err)
	}
	file.Close()
	if _, err := active.execution.output.WriteString("after release"); err == nil {
		t.Fatal("recovery retained output descriptor")
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM runs WHERE task_id=?", *first.Run.TaskID).Scan(&count); err != nil || count != 1 {
		t.Fatal("recovery started another run", count, err)
	}
	if _, err := s.Stop(context.Background(), runRequest(34), first.Run.ID); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("released run accepted another fresh stop", err)
	}
}

func TestRunRecoveryKeepsOtherReleaseAndPersistentFaults(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 2)
	a, aa, pa := retainedRunFixture(t, s, taskService, root, 10)
	b, ab, pb := retainedRunFixture(t, s, taskService, root, 20)
	close(pa.observationFailed)
	close(pb.observationFailed)
	<-aa.workerDone
	<-ab.workerDone
	if _, err := s.Stop(context.Background(), runRequest(30), a.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, s, aa)
	assertRecoveryReceipt(t, s, a, "stopped", "cancelled", true)
	assertRecoveryReceipt(t, s, b, "unknown", "unknown", false)
	if _, err := s.Submit(context.Background(), runRequest(31), *a.Run.TaskID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("one recovery erased another release fault", err)
	}
	s.persistFault(ab, errControlledRelease)
	if _, err := s.Stop(context.Background(), runRequest(32), b.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, s, ab)
	assertRecoveryReceipt(t, s, b, "stopped", "cancelled", true)
	s.mu.Lock()
	fault, remaining := s.fault, len(s.releaseFaults)
	s.mu.Unlock()
	if !errors.Is(fault, errControlledRelease) || remaining != 0 {
		t.Fatal("resource recovery erased an unrelated persistent fault", fault, remaining)
	}
}

func TestRunRecoveryReconcileFailureRollsBackRunAndOriginalOperation(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	close(probe.observationFailed)
	<-active.workerDone
	if _, err := db.DB.Exec("CREATE TRIGGER reject_run_reconcile BEFORE INSERT ON operation_events WHEN NEW.phase='reconcile' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stop(context.Background(), runRequest(20), first.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, s, active)
	assertRecoveryReceipt(t, s, first, "unknown", "unknown", false)
	s.mu.Lock()
	fault := s.persistentFault
	s.mu.Unlock()
	if fault == nil {
		t.Fatal("reconciliation transaction failure was not retained")
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_run_reconcile"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(context.Background(), runRequest(21), *first.Run.TaskID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("failed reconciliation released durable capacity", err)
	}
}

func TestRunRecoveryShutdownWaitPersistsOriginalHandleEvidence(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	close(probe.observationFailed)
	<-active.workerDone
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Close(ctx); err == nil {
		t.Fatal("close claimed success before failed drain was verified")
	}
	s.Wait()
	run := assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
	if run.StopReason != "service_shutdown" || run.ReturnCode == nil || *run.ReturnCode != 0 {
		t.Fatal("shutdown recheck only changed memory", run)
	}
}

func TestRunRecoveryPreservesOriginalTimeoutReason(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	if err := s.requestTimeout(active); err != nil {
		t.Fatal(err)
	}
	close(probe.observationFailed)
	<-active.workerDone
	if _, err := s.Stop(context.Background(), runRequest(20), first.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, s, active)
	run := assertRecoveryReceipt(t, s, first, "timeout", "failed", true)
	if run.StopReason != "task_timeout" || run.Message != "task_timeout" || run.ReturnCode == nil || *run.ReturnCode != 0 {
		t.Fatal("manual recovery replaced the first stop reason", run)
	}
}

func TestRunRecoveryFailedStopCommitDoesNotSignalOrConsumeKey(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	close(probe.observationFailed)
	<-active.workerDone
	if _, err := db.DB.Exec("CREATE TRIGGER reject_recovery_stop BEFORE UPDATE OF stop_requested ON runs BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stop(context.Background(), runRequest(20), first.Run.ID); err == nil {
		t.Fatal("failed stop commit reported acceptance")
	}
	run := assertRecoveryReceipt(t, s, first, "unknown", "unknown", false)
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations WHERE kind='tasks.stop'").Scan(&count); err != nil || count != 0 || run.StopRequested || probe.signals.Load() != 0 || probe.releaseChecks.Load() != 0 {
		t.Fatal("failed intent commit touched handle or consumed claim", count, run, err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_recovery_stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stop(context.Background(), runRequest(20), first.Run.ID); err != nil {
		t.Fatal("rolled back key could not be retried", err)
	}
	awaitRecovery(t, s, active)
	assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
}

func TestRunRecoveryRejectsConcurrentNewKeyButReplaysOriginalStop(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	close(probe.observationFailed)
	<-active.workerDone
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	probe.releaseGate, probe.releaseEntered = gate, make(chan struct{}, 1)
	stop, err := s.Stop(context.Background(), runRequest(20), first.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-probe.releaseEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not reach retained handle")
	}
	if _, err := s.Stop(context.Background(), runRequest(21), first.Run.ID); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("concurrent recovery used another key", err)
	}
	replay, err := s.Stop(context.Background(), runRequest(20), first.Run.ID)
	if err != nil || replay.Operation.ID != stop.Operation.ID || probe.signals.Load() != 1 || probe.releaseChecks.Load() != 1 {
		t.Fatal("recovery replay repeated signal/release work", replay, err)
	}
	release()
	awaitRecovery(t, s, active)
	assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
}

func TestRunRecoveryHandlesProcessObservationBeforeExecutionWorker(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	first, active, probe := retainedRunFixture(t, s, taskService, root, 10)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	probe.waitGate = gate
	close(probe.observationFailed)
	if active.execution.completed() {
		t.Fatal("fixture did not retain the execution observation race")
	}
	if _, err := s.Stop(context.Background(), runRequest(20), first.Run.ID); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	recovering := active.recovering
	s.mu.Unlock()
	if !recovering {
		t.Fatal("accepted recovery was lost before execution worker completed")
	}
	release()
	awaitRecovery(t, s, active)
	assertRecoveryReceipt(t, s, first, "stopped", "cancelled", true)
}
