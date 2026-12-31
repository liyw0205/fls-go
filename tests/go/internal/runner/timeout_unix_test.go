//go:build linux || android

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func setTimeoutPolicy(t *testing.T, db *store.Store, value string) {
	t.Helper()
	if _, err := db.DB.Exec("UPDATE settings SET value_json=? WHERE singleton=1", value); err != nil {
		t.Fatal(err)
	}
}

func TestRunTimeoutPersistsBeforeSignalAndReleasesBeforeDispatch(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	ready, term, release := filepath.Join(root, "ready"), filepath.Join(root, "term"), filepath.Join(root, "release")
	env := map[string]*string{"READY": &ready, "TERM": &term, "RELEASE": &release}
	writeScript(t, root, "timeout.sh", "trap 'echo term > \"$TERM\"; while [ ! -f \"$RELEASE\" ]; do sleep 0.01; done; exit 0' TERM\necho ready > \"$READY\"\nwhile :; do sleep 0.01; done\n")
	t.Cleanup(func() { os.WriteFile(release, nil, 0600) })
	a := runTask(t, taskService, 1, tasks.Input{Name: "Timeout", Command: "task timeout.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Following", Command: "echo following"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil || first.Run.TimeoutSeconds == nil || *first.Run.TimeoutSeconds != 1 {
		t.Fatal("timeout snapshot missing", first, err)
	}
	awaitFile(t, ready)
	following, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || following.Run.Status != "queued" {
		t.Fatal(following, err)
	}
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":0}`)
	awaitFile(t, term)
	pending, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || pending.Status != "running" || !pending.StopRequested || pending.StopReason != "task_timeout" || pending.SlotReleased || pending.EndedAt != nil || pending.ReturnCode != nil {
		t.Fatal("timeout completed before resource release", pending, err)
	}
	op, err := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil || op.State != "running" || op.Events[len(op.Events)-1].Phase != "timeout" {
		t.Fatal("signal preceded durable timeout receipt", op, err)
	}
	if _, err := os.Stat(filepath.Join(root, "log", *following.Run.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("timeout released capacity before log/process release", err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "timeout" || finished.Message != "task_timeout" || finished.StopReason != "task_timeout" || !finished.SlotReleased || finished.ReturnCode == nil || *finished.ReturnCode != 0 || finished.DurationSeconds == nil || *finished.DurationSeconds < 1 {
		t.Fatal("graceful zero exit erased timeout evidence", finished)
	}
	op, err = s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil || op.State != "failed" || op.Code != "task_timeout" {
		t.Fatal("timeout diverged from original receipt", op, err)
	}
	if run := awaitRun(t, s, following.Run.ID); run.Status != "success" {
		t.Fatal("timeout blocked queue dispatch", run)
	}
	replay, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil || replay.Run.ID != finished.ID || replay.Run.Status != "timeout" || replay.Run.TimeoutSeconds == nil || *replay.Run.TimeoutSeconds != 1 {
		t.Fatal("timeout replay used current settings or restarted", replay, err)
	}
}

func TestRunTimeoutExcludesQueueWait(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":0}`)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	a := runTask(t, taskService, 1, tasks.Input{Name: "Unbounded", Command: "task wait.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Queued timeout", Command: "trap 'exit 0' TERM; while :; do sleep 0.01; done"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	time.Sleep(1200 * time.Millisecond)
	pending, err := s.Get(context.Background(), "admin", queued.Run.ID)
	if err != nil || pending.Status != "queued" || pending.StopRequested || pending.StartedAt != nil {
		t.Fatal("queue consumed execution timeout", pending, err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if run := awaitRun(t, s, first.Run.ID); run.Status != "success" || run.StopRequested {
		t.Fatal("zero timeout was not disabled", run)
	}
	finished := awaitRun(t, s, queued.Run.ID)
	if finished.Status != "timeout" || finished.DurationSeconds == nil || *finished.DurationSeconds < 1 || finished.StartedAt == nil || finished.StartedAt.Sub(finished.CreatedAt) < time.Second {
		t.Fatal("queued timeout did not start at execution", finished)
	}
}

func TestRunTimeoutDoesNotReplaceEarlierManualStop(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	ready, term, release := filepath.Join(root, "ready"), filepath.Join(root, "term"), filepath.Join(root, "release")
	env := map[string]*string{"READY": &ready, "TERM": &term, "RELEASE": &release}
	writeScript(t, root, "stop.sh", "trap 'echo term > \"$TERM\"; while [ ! -f \"$RELEASE\" ]; do sleep 0.01; done; exit 0' TERM\necho ready > \"$READY\"\nwhile :; do sleep 0.01; done\n")
	t.Cleanup(func() { os.WriteFile(release, nil, 0600) })
	a := runTask(t, taskService, 1, tasks.Input{Name: "Manual first", Command: "task stop.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	if _, err := s.Stop(context.Background(), runRequest(3), first.Run.ID); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, term)
	time.Sleep(1200 * time.Millisecond)
	pending, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || pending.StopReason != "stop_requested" || pending.SlotReleased {
		t.Fatal("timeout replaced earlier manual stop", pending, err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "stopped" || finished.StopReason != "stop_requested" || finished.Message != "stop_requested" {
		t.Fatal("manual stop became a timeout", finished)
	}
	op, err := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil || op.State != "cancelled" {
		t.Fatal(op, err)
	}
	for _, event := range op.Events {
		if event.Phase == "timeout" {
			t.Fatal("manual stop acquired an automatic timeout event", event)
		}
	}
}

func TestRunTimeoutReasonSurvivesServiceShutdown(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	ready, term, release := filepath.Join(root, "ready"), filepath.Join(root, "term"), filepath.Join(root, "release")
	env := map[string]*string{"READY": &ready, "TERM": &term, "RELEASE": &release}
	writeScript(t, root, "stop.sh", "trap 'echo term > \"$TERM\"; while [ ! -f \"$RELEASE\" ]; do sleep 0.01; done; exit 0' TERM\necho ready > \"$READY\"\nwhile :; do sleep 0.01; done\n")
	t.Cleanup(func() { os.WriteFile(release, nil, 0600) })
	a := runTask(t, taskService, 1, tasks.Input{Name: "Timeout first", Command: "task stop.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	awaitFile(t, term)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown observation released pending timeout", err)
	}
	pending, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || pending.StopReason != "task_timeout" || pending.SlotReleased {
		t.Fatal("shutdown replaced timeout reason", pending, err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "timeout" || finished.StopReason != "task_timeout" || !finished.SlotReleased {
		t.Fatal("shutdown erased timeout evidence", finished)
	}
}

func TestRunTimeoutRequestCommitFailurePreservesClaim(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	ready := filepath.Join(root, "ready")
	env := map[string]*string{"READY": &ready}
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile :; do sleep 0.01; done\n")
	a := runTask(t, taskService, 1, tasks.Input{Name: "Timeout fault", Command: "task wait.sh", Env: &env})
	if _, err := db.DB.Exec("CREATE TRIGGER reject_timeout BEFORE INSERT ON operation_events WHEN NEW.phase='timeout' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	first, err := s.Submit(context.Background(), runRequest(2), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	s.wg.Wait()
	run, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || run.Status != "running" || run.StopRequested || run.StopReason != "" || run.SlotReleased || run.ReturnCode != nil {
		t.Fatal("failed timeout transaction fabricated evidence", run, err)
	}
	if _, err := s.Submit(context.Background(), runRequest(3), a.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("faulted timeout runner accepted work", err)
	}
	op, err := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil || op.State != "running" {
		t.Fatal(op, err)
	}
	for _, event := range op.Events {
		if event.Phase == "timeout" {
			t.Fatal("failed timeout transaction committed a partial event", event)
		}
	}
}

func TestRunTimeoutSettingsValidationAndReplay(t *testing.T) {
	s, db, taskService, _ := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":0,"random_delay_seconds":null}`)
	tx, err := db.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if timeout, err := s.timeoutPolicy(context.Background(), tx); err != nil || timeout != 0 {
		t.Fatal("timeout policy depended on an unrelated panel field", timeout, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	a := runTask(t, taskService, 1, tasks.Input{Name: "Policy", Command: "echo policy"})
	for _, raw := range []string{`{"task_timeout_seconds":-1}`, `{"task_timeout_seconds":null}`, `{"task_timeout_seconds":"1"}`, `{"task_timeout_seconds":1.5}`, `{"task_timeout_seconds":9223372037}`, `{"task_timeout_seconds":1,"task_timeout_seconds":0}`} {
		setTimeoutPolicy(t, db, raw)
		if _, err := s.Submit(context.Background(), runRequest(2), a.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
			t.Fatal("invalid timeout policy accepted", raw, err)
		}
		if _, err := s.ops.ByRequest(context.Background(), "admin", runRequest(2).RequestID); !errors.Is(err, operations.ErrNotFound) {
			t.Fatal("invalid policy left an accepted receipt", raw, err)
		}
	}
	setTimeoutPolicy(t, db, `{"unrelated":true}`)
	first, err := s.Submit(context.Background(), runRequest(2), a.ID, 1)
	if err != nil || first.Run.TimeoutSeconds == nil || *first.Run.TimeoutSeconds != defaultTimeoutSeconds {
		t.Fatal("default timeout policy changed", first, err)
	}
	if run := awaitRun(t, s, first.Run.ID); run.Status != "success" || run.StopRequested {
		t.Fatal("completed process incorrectly timed out", run)
	}
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":null}`)
	replay, err := s.Submit(context.Background(), runRequest(2), a.ID, 1)
	if err != nil || replay.Run.ID != first.Run.ID || replay.Run.TimeoutSeconds == nil || *replay.Run.TimeoutSeconds != defaultTimeoutSeconds {
		t.Fatal("replay revalidated current timeout settings", replay, err)
	}
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":9223372036}`)
	bounded, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil || bounded.Run.TimeoutSeconds == nil || *bounded.Run.TimeoutSeconds != maxTimeoutSeconds {
		t.Fatal("representable timeout bound rejected", bounded, err)
	}
	if run := awaitRun(t, s, bounded.Run.ID); run.Status != "success" || run.StopRequested {
		t.Fatal("maximum timeout overflowed", run)
	}
}

func TestRunTimeoutEscalatesIgnoringProcessTree(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	ready := filepath.Join(root, "ready")
	env := map[string]*string{"READY": &ready}
	writeScript(t, root, "ignore.sh", "trap '' TERM\nsleep 30 &\necho ready > \"$READY\"\nwhile :; do sleep 0.01; done\n")
	a := runTask(t, taskService, 1, tasks.Input{Name: "Ignored timeout", Command: "task ignore.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	time.Sleep(1200 * time.Millisecond)
	pending, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || !pending.StopRequested || pending.StopReason != "task_timeout" || pending.SlotReleased || pending.EndedAt != nil || pending.ReturnCode != nil {
		t.Fatal("ignored TERM released timeout early", pending, err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "timeout" || finished.ReturnCode == nil || *finished.ReturnCode != -9 || !finished.SlotReleased || finished.DurationSeconds == nil || *finished.DurationSeconds < 6 {
		t.Fatal("timeout did not escalate and release the managed tree", finished)
	}
}

func TestRunTimeoutFinalCommitFailureDoesNotDispatchQueue(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	setTimeoutPolicy(t, db, `{"task_timeout_seconds":1}`)
	a := runTask(t, taskService, 1, tasks.Input{Name: "Terminal fault", Command: "trap 'exit 0' TERM; while :; do sleep 0.01; done"})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Queued", Command: "echo must-not-run"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	if _, err := db.DB.Exec("CREATE TRIGGER reject_timeout_finish BEFORE UPDATE OF slot_released ON runs WHEN OLD.id='" + first.Run.ID + "' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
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
			t.Fatal("timeout final commit failure not recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || run.Status != "running" || !run.StopRequested || run.StopReason != "task_timeout" || run.SlotReleased || run.ReturnCode != nil {
		t.Fatal("timeout final commit failure erased claim", run, err)
	}
	op, err := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil || op.State != "running" || op.Events[len(op.Events)-1].Phase != "timeout" {
		t.Fatal("timeout final commit failure split original receipt", op, err)
	}
	if _, err := os.Stat(filepath.Join(root, "log", *queued.Run.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("timeout commit failure dispatched queued process", err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_timeout_finish"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err == nil {
		t.Fatal("shutdown hid timeout final commit failure")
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
	replay, err := restarted.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil || replay.Run.ID != first.Run.ID || replay.Run.Status != "unknown" || replay.Run.StopReason != "task_timeout" || replay.Run.TimeoutSeconds == nil || *replay.Run.TimeoutSeconds != 1 || replay.Run.SlotReleased || replay.Operation.State != "unknown" {
		t.Fatal("restart lost timeout evidence or restarted execution", replay, err)
	}
}
