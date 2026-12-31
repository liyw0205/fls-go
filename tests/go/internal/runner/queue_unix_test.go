//go:build linux || android

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func TestRunQueueIsBoundedPersistentAndCancellable(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	ready := filepath.Join(root, "ready")
	env := map[string]*string{"READY": &ready}
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile :; do sleep 1; done\n")
	activeTask := runTask(t, taskService, 1, tasks.Input{Name: "Active", Command: "task wait.sh", Env: &env})
	queuedTask := runTask(t, taskService, 2, tasks.Input{Name: "Queued", Command: "echo should-not-run"})
	fullTask := runTask(t, taskService, 3, tasks.Input{Name: "Full", Command: "echo full"})
	if _, err := s.Submit(context.Background(), runRequest(4), activeTask.ID, 1); err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	queued, err := s.Submit(context.Background(), runRequest(5), queuedTask.ID, 1)
	if err != nil || queued.Run.Status != "queued" || queued.Operation.State != "accepted" {
		t.Fatalf("queue admission: %#v / %v", queued, err)
	}
	path := filepath.Join(root, "log", *queued.Run.LogID+".log")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("queued run opened log", err)
	}
	if _, err := s.Submit(context.Background(), runRequest(6), fullTask.ID, 1); !errors.Is(err, ErrQueue) {
		t.Fatal("full queue accepted work", err)
	}
	if _, err := s.ops.ByRequest(context.Background(), "admin", runRequest(6).RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("queue rejection left an accepted operation", err)
	}
	if _, err := s.Submit(context.Background(), runRequest(7), queuedTask.ID, 1); !errors.Is(err, ErrBusy) {
		t.Fatal("queued task lost its unique reservation", err)
	}
	replay, err := s.Submit(context.Background(), runRequest(5), queuedTask.ID, 1)
	if err != nil || replay.Run.ID != queued.Run.ID || replay.Run.Status != "queued" {
		t.Fatalf("queue replay: %#v / %v", replay, err)
	}
	other := runRequest(8)
	other.Principal = "other"
	if _, err := s.Stop(context.Background(), other, queued.Run.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("other principal cancelled queued execution", err)
	}
	stopRequest := runRequest(9)
	if _, err := s.Stop(context.Background(), stopRequest, queued.Run.ID); err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, queued.Run.ID)
	if finished.Status != "stopped" || !finished.StopRequested || !finished.SlotReleased || finished.StartedAt != nil || finished.ReturnCode != nil {
		t.Fatalf("queue cancellation evidence: %#v", finished)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancellation created queued output", err)
	}
	if replay, err := s.Stop(context.Background(), stopRequest, queued.Run.ID); err != nil || replay.Run.Status != "stopped" {
		t.Fatal("cancel replay lost its original operation", replay, err)
	}
	op, err := s.ops.Get(context.Background(), "admin", queued.Operation.ID)
	if err != nil || op.State != "cancelled" {
		t.Fatal("queue cancellation lost original receipt", op, err)
	}
	for _, event := range op.Events {
		if event.State == "running" {
			t.Fatal("queued cancellation invented an execution start", event)
		}
	}
	current, err := taskService.Get(context.Background(), queuedTask.ID)
	if err != nil || current.RunCount != 0 {
		t.Fatal("cancelled queue incremented execution count", current, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 2 {
		t.Fatal("rejection or replay created an extra run", count, err)
	}
	if next, err := s.Submit(context.Background(), runRequest(10), fullTask.ID, 1); err != nil || next.Run.Status != "queued" {
		t.Fatal("cancelled queue capacity was not released", next, err)
	}
}

func TestRunQueueStartsInOrderOnlyAfterReleasedCommit(t *testing.T) {
	s, _, taskService, root := serviceFixtureLimits(t, 1, 2)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	var submissions []Submission
	var created []tasks.Task
	for i := 0; i < 3; i++ {
		env := map[string]*string{"READY": envValue(filepath.Join(root, string(rune('a'+i))+".ready")), "RELEASE": envValue(filepath.Join(root, string(rune('a'+i))+".release"))}
		task := runTask(t, taskService, i+1, tasks.Input{Name: "Snapshot", Command: "task wait.sh", Env: &env})
		created = append(created, task)
		run, err := s.Submit(context.Background(), runRequest(10+i), task.ID, 1)
		if err != nil || i > 0 && run.Run.Status != "queued" {
			t.Fatal("ordered admission", run, err)
		}
		submissions = append(submissions, run)
	}
	awaitFile(t, filepath.Join(root, "a.ready"))
	if _, err := taskService.Update(context.Background(), runRequest(20), created[1].ID, 1, tasks.Input{Name: "Changed", Command: "echo changed"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		awaitFile(t, filepath.Join(root, string(rune('a'+i))+".ready"))
		if i < 2 {
			if _, err := os.Stat(filepath.Join(root, string(rune('b'+i))+".ready")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("next queued process started before predecessor released", err)
			}
		}
		if err := os.WriteFile(filepath.Join(root, string(rune('a'+i))+".release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		finished := awaitRun(t, s, submissions[i].Run.ID)
		if finished.Status != "success" || finished.Command != "task wait.sh" || finished.TaskName != "Snapshot" {
			t.Fatal("queued snapshot or completion changed", finished)
		}
		op, err := s.ops.Get(context.Background(), "admin", submissions[i].Operation.ID)
		if err != nil || op.State != "succeeded" || !strings.Contains(string(op.Result), submissions[i].Run.ID) {
			t.Fatal("queue completion diverged from original receipt", op, err)
		}
	}
}

func TestRunQueueCapacityChangesPreserveExistingClaims(t *testing.T) {
	s, _, taskService, root := serviceFixtureLimits(t, 2, 2)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	makeTask := func(id int, name string) (tasks.Task, map[string]string) {
		ready := filepath.Join(root, name+".ready")
		release := filepath.Join(root, name+".release")
		env := map[string]*string{"READY": &ready, "RELEASE": &release}
		return runTask(t, taskService, id, tasks.Input{Name: name, Command: "task wait.sh", Env: &env}), map[string]string{"ready": ready, "release": release}
	}
	activeA, filesA := makeTask(1, "active-a")
	activeB, filesB := makeTask(2, "active-b")
	queuedC, filesC := makeTask(3, "queued-c")
	queuedD, filesD := makeTask(4, "queued-d")
	first, err := s.Submit(context.Background(), runRequest(5), activeA.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Submit(context.Background(), runRequest(6), activeB.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, filesA["ready"])
	awaitFile(t, filesB["ready"])
	third, err := s.Submit(context.Background(), runRequest(7), queuedC.ID, 1)
	if err != nil || third.Run.Status != "queued" {
		t.Fatal("first queued claim was not admitted", third, err)
	}
	fourth, err := s.Submit(context.Background(), runRequest(8), queuedD.ID, 1)
	if err != nil || fourth.Run.Status != "queued" {
		t.Fatal("second queued claim was not admitted", fourth, err)
	}

	if err := s.SetCapacity(1, 1); err != nil {
		t.Fatal("lowering queue capacity disturbed existing claims", err)
	}
	for _, id := range []string{third.Run.ID, fourth.Run.ID} {
		current, err := s.Get(context.Background(), "admin", id)
		if err != nil || current.Status != "queued" || current.SlotReleased {
			t.Fatalf("existing queued claim was not preserved: %#v %v", current, err)
		}
	}
	fullTask := runTask(t, taskService, 9, tasks.Input{Name: "Over-capacity", Command: "echo must-not-run"})
	if _, err := s.Submit(context.Background(), runRequest(10), fullTask.ID, 1); !errors.Is(err, ErrQueue) {
		t.Fatal("admission ignored the reduced queue cap while older claims remained", err)
	}

	if err := os.WriteFile(filesA["release"], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if finished := awaitRun(t, s, first.Run.ID); finished.Status != "success" {
		t.Fatal("first active run did not finish", finished)
	}
	// Wait for completion to finish its synchronous queue dispatch before checking files.
	s.mu.Lock()
	s.mu.Unlock()
	if _, err := os.Stat(filesC["ready"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lowering active capacity dispatched before an existing run released", err)
	}
	if err := os.WriteFile(filesB["release"], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if finished := awaitRun(t, s, second.Run.ID); finished.Status != "success" {
		t.Fatal("second active run did not finish", finished)
	}
	awaitFile(t, filesC["ready"])
	if _, err := os.Stat(filesD["ready"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("queued run started before a slot was released", err)
	}
	if err := os.WriteFile(filesC["release"], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if finished := awaitRun(t, s, third.Run.ID); finished.Status != "success" {
		t.Fatal("first queued run did not finish", finished)
	}
	awaitFile(t, filesD["ready"])
	if err := os.WriteFile(filesD["release"], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if finished := awaitRun(t, s, fourth.Run.ID); finished.Status != "success" {
		t.Fatal("second queued run did not finish", finished)
	}
}

func TestRunQueueDoesNotStartAfterCompletionCommitFails(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	a := runTask(t, taskService, 1, tasks.Input{Name: "Commit fault", Command: "task wait.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Queued", Command: "echo must-not-run"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	if _, err := db.DB.Exec("CREATE TRIGGER reject_queue_finish BEFORE UPDATE OF slot_released ON runs WHEN OLD.id='" + first.Run.ID + "' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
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
			t.Fatal("completion fault was not recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	current, err := s.Get(context.Background(), "admin", queued.Run.ID)
	if err != nil || current.Status != "queued" || current.StartedAt != nil || current.SlotReleased {
		t.Fatal("failed completion dispatched the queue", current, err)
	}
	if _, err := os.Stat(filepath.Join(root, "log", *current.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("faulted queue created output", err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_queue_finish"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Close(ctx); err == nil {
		t.Fatal("close hid failed completion evidence")
	}
	s.Wait()
}

func TestRunQueueRestartPreservesUnknownWithoutDispatch(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Persisted queue", Command: "echo never-started"})
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	tx, err := db.DB.BeginTx(context.Background(), nil)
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
	if _, err := tx.Exec("INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES(?,?,?,?,'manual','queued',?)", id, task.ID, task.Name, task.Command, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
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
	restarted, err := NewService(db, s.ops, Options{RuntimeRoot: root, MaxActive: 1, MaxQueued: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := restarted.Close(context.Background()); err != nil {
			t.Error(err)
		}
		restarted.Wait()
	}()
	if err := restarted.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	replay, err := restarted.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || replay.Run.ID != id || replay.Run.Status != "unknown" || replay.Run.SlotReleased || replay.Operation.State != "unknown" {
		t.Fatal("restart dispatched or forgot persisted queue", replay, err)
	}
	if _, err := restarted.Stop(context.Background(), runRequest(3), id); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("restart adopted queued identity", err)
	}
	other := runTask(t, taskService, 4, tasks.Input{Name: "New claim", Command: "echo new"})
	queued, err := restarted.Submit(context.Background(), runRequest(5), other.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal("unknown record did not retain global capacity", queued, err)
	}
}

func TestRunQueueConcurrentAdmissionDoesNotExceedCapacity(t *testing.T) {
	s, db, taskService, _ := serviceFixtureLimits(t, 1, 2)
	var candidates []tasks.Task
	for i := 0; i < 12; i++ {
		candidates = append(candidates, runTask(t, taskService, i+1, tasks.Input{Name: "Concurrent", Command: "while :; do sleep 1; done"}))
	}
	start := make(chan struct{})
	results := make(chan error, len(candidates))
	for i, candidate := range candidates {
		go func() {
			<-start
			_, err := s.Submit(context.Background(), runRequest(100+i), candidate.ID, 1)
			results <- err
		}()
	}
	close(start)
	accepted, rejected := 0, 0
	for range candidates {
		switch err := <-results; {
		case err == nil:
			accepted++
		case errors.Is(err, ErrQueue):
			rejected++
		default:
			t.Fatal("concurrent admission", err)
		}
	}
	if accepted != 3 || rejected != 9 {
		t.Fatal("admission exceeded capacity", accepted, rejected)
	}
	var occupied, queued int
	if err := db.DB.QueryRow("SELECT count(*) FROM runs WHERE slot_released=0 AND status<>'queued'").Scan(&occupied); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.QueryRow("SELECT count(*) FROM runs WHERE status='queued'").Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if occupied != 1 || queued != 2 {
		t.Fatal("persisted capacity diverged", occupied, queued)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) != 0 || len(s.active) != 0 {
		t.Fatal("shutdown retained queued workers", len(s.queue), len(s.active))
	}
}

func TestRunQueueCancellationCompetesWithDequeueWithoutDoubleStart(t *testing.T) {
	s, _, taskService, root := serviceFixtureLimits(t, 1, 2)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	a := runTask(t, taskService, 1, tasks.Input{Name: "Predecessor", Command: "task wait.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Cancel race", Command: "while :; do sleep 1; done"})
	c := runTask(t, taskService, 3, tasks.Input{Name: "Following", Command: "echo following"})
	first, err := s.Submit(context.Background(), runRequest(4), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	queued, err := s.Submit(context.Background(), runRequest(5), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	following, err := s.Submit(context.Background(), runRequest(6), c.ID, 1)
	if err != nil || following.Run.Status != "queued" {
		t.Fatal(following, err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := s.Stop(context.Background(), runRequest(7), queued.Run.ID); err != nil {
				t.Error("competing stop replay", err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Error(err)
		}
	}()
	close(start)
	wg.Wait()
	if run := awaitRun(t, s, first.Run.ID); run.Status != "success" {
		t.Fatal("predecessor failed", run)
	}
	finished := awaitRun(t, s, queued.Run.ID)
	if !finished.StopRequested || !finished.SlotReleased || finished.Status != "stopped" && finished.Status != "start_failed" {
		t.Fatal("cancel race lost intent", finished)
	}
	if run := awaitRun(t, s, following.Run.ID); run.Status != "success" {
		t.Fatal("cancellation blocked following run", run)
	}
	current, err := taskService.Get(context.Background(), b.ID)
	if err != nil || current.RunCount > 1 {
		t.Fatal("cancelled run started twice", current, err)
	}
	op, err := s.ops.Get(context.Background(), "admin", queued.Operation.ID)
	if err != nil || op.State != "cancelled" && op.State != "failed" {
		t.Fatal("cancelled run lost original operation", op, err)
	}
}

func TestRunQueueDequeueFailureRollsBackRunAndReceipt(t *testing.T) {
	s, db, taskService, root := serviceFixtureLimits(t, 1, 1)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	a := runTask(t, taskService, 1, tasks.Input{Name: "Predecessor", Command: "task wait.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Dequeue fault", Command: "echo must-not-run"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	if _, err := db.DB.Exec("CREATE TRIGGER reject_dequeue_event BEFORE INSERT ON operation_events WHEN NEW.phase='dequeue' BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if run := awaitRun(t, s, first.Run.ID); run.Status != "success" || !run.SlotReleased {
		t.Fatal("dequeue fault rolled back completed predecessor", run)
	}
	s.mu.Lock()
	fault := s.fault
	s.mu.Unlock()
	if fault == nil {
		t.Fatal("dequeue failure not recorded")
	}
	current, err := s.Get(context.Background(), "admin", queued.Run.ID)
	if err != nil || current.Status != "queued" || current.StartedAt != nil || current.SlotReleased {
		t.Fatal("dequeue failure erased queued claim", current, err)
	}
	op, err := s.ops.Get(context.Background(), "admin", queued.Operation.ID)
	if err != nil || op.State != "accepted" || op.Version != queued.Operation.Version {
		t.Fatal("dequeue failure advanced original receipt", op, err)
	}
	if _, err := os.Stat(filepath.Join(root, "log", *queued.Run.LogID+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dequeue failure spawned output", err)
	}
	if _, err := s.Submit(context.Background(), runRequest(5), a.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("faulted runner accepted more work", err)
	}
	if _, err := s.Stop(context.Background(), runRequest(6), queued.Run.ID); err != nil {
		t.Fatal("faulted runner could not cancel its queue", err)
	}
	if run := awaitRun(t, s, queued.Run.ID); run.Status != "stopped" || !run.SlotReleased {
		t.Fatal("faulted queue cancellation", run)
	}
}

func TestRunQueueStopAfterDequeueBeforeStartDoesNotSpawn(t *testing.T) {
	s, _, taskService, root := serviceFixtureLimits(t, 1, 1)
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n")
	env := map[string]*string{"READY": &ready, "RELEASE": &release}
	a := runTask(t, taskService, 1, tasks.Input{Name: "Predecessor", Command: "task wait.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Dequeue stop", Command: "printf should-not-run"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	s.mu.Lock()
	resume, building := gateCommandBuild(t, s)
	s.mu.Unlock()
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued, err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-building:
	case <-time.After(10 * time.Second):
		t.Fatal("queued command did not reach build gate")
	}
	if run := awaitRun(t, s, first.Run.ID); run.Status != "success" {
		t.Fatal("predecessor failed", run)
	}
	stop, err := s.Stop(context.Background(), runRequest(5), queued.Run.ID)
	if err != nil || stop.Run.Status != "starting" || !stop.Run.StopRequested {
		t.Fatal("stop after dequeue", stop, err)
	}
	resume()
	finished := awaitRun(t, s, queued.Run.ID)
	if finished.Status != "start_failed" || finished.Message != "stop_requested_before_start" || !finished.SlotReleased || finished.StartedAt != nil || finished.ReturnCode != nil {
		t.Fatal("stop after dequeue spawned a process", finished)
	}
	current, err := taskService.Get(context.Background(), b.ID)
	if err != nil || current.RunCount != 0 {
		t.Fatal("stop after dequeue incremented execution count", current, err)
	}
}

func TestRunQueueOptionDefaultsAndBounds(t *testing.T) {
	s, db, _, root := serviceFixture(t, 1)
	for _, maxQueued := range []int{-1, 0, 1, 100, 101} {
		candidate, err := NewService(db, s.ops, Options{RuntimeRoot: root, MaxQueued: maxQueued})
		if maxQueued < 0 || maxQueued > 100 {
			if !errors.Is(err, ErrInvalid) {
				if candidate != nil {
					candidate.Close(context.Background())
				}
				t.Fatal("invalid queue capacity accepted", maxQueued, err)
			}
			continue
		}
		if err != nil {
			t.Fatal("valid queue capacity rejected", maxQueued, err)
		}
		want := maxQueued
		if want == 0 {
			want = 100
		}
		if candidate.maxQueued != want {
			t.Error("queue default changed", candidate.maxQueued, want)
		}
		if err := candidate.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		candidate.Wait()
	}
}
