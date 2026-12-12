//go:build linux || android

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func serviceFixture(t *testing.T, max int) (*Service, *store.Store, *tasks.Service, string) {
	t.Helper()
	return serviceFixtureLimits(t, max, 100)
}

func serviceFixtureLimits(t *testing.T, max, queued int) (*Service, *store.Store, *tasks.Service, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ops := operations.New(db)
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(db, ops, Options{RuntimeRoot: root, MaxActive: max, MaxQueued: queued, Builder: Config{Runners: map[string]string{"sh": shell}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil && s.fault == nil {
			t.Error(err)
		}
		s.Wait()
	})
	taskService := tasks.New(db, ops)
	taskService.SetRunCoordinator(s)
	return s, db, taskService, root
}

func runRequest(n int) operations.Request {
	key := fmt.Sprintf("%032x", n)
	return operations.Request{Principal: "admin", RequestID: key, Key: key}
}

func runTask(t *testing.T, service *tasks.Service, n int, input tasks.Input) tasks.Task {
	t.Helper()
	receipt, err := service.Create(context.Background(), runRequest(n), input)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Task tasks.Task `json:"task"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result.Task
}

func awaitRun(t *testing.T, s *Service, id string) Run {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, err := s.Get(context.Background(), "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if run.SlotReleased || run.Status == "unknown" {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run did not finish: %#v", run)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func awaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture missing: %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func writeScript(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, "scripts", name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRunServiceRealExecutionSecretsSnapshotsAndReplay(t *testing.T) {
	t.Setenv("GLOBAL", "host fixture")
	t.Setenv("TOKEN", "host token")
	s, db, taskService, root := serviceFixture(t, 4)
	writeScript(t, root, "jobs/hello world.sh", "pwd\nprintf '<%s>\\n' \"$@\"\nprintf 'env=%s global=%s\\n' \"$TOKEN\" \"$GLOBAL\"\nprintf 'fixture stderr\\n' >&2\nexit 7\n")
	global, err := db.SealSecret("environment", "GLOBAL", "value", []byte("global fixture"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("INSERT INTO environment(key,value_cipher,updated_at) VALUES('GLOBAL',?,'2026-12-12T00:00:00Z')", global); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"TOKEN": "synthetic-private-value"}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Snapshot task", Command: `task 'jobs/hello world.sh' 'two words' '' 'a\q'`, Env: &values})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, task.Revision)
	if err != nil || first.Operation.State != "accepted" || first.Run.Status != "starting" {
		t.Fatalf("submission: %#v / %v", first, err)
	}
	run := awaitRun(t, s, first.Run.ID)
	if run.Status != "failed" || run.ReturnCode == nil || *run.ReturnCode != 7 || run.StartedAt == nil || run.EndedAt == nil || run.DurationSeconds == nil || !run.SlotReleased {
		t.Fatalf("terminal evidence: %#v", run)
	}
	file, err := s.OpenLog(context.Background(), "admin", *run.LogID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{filepath.Join(root, "scripts", "jobs"), "<two words>", "<>", `<a\q>`, "synthetic-private-value", "global fixture", "fixture stderr"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q: %s", want, data)
		}
	}
	receipt, err := s.ops.Get(context.Background(), "admin", first.Operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "failed" || strings.Contains(string(receipt.Result), values["TOKEN"]) {
		t.Fatalf("receipt: %#v", receipt)
	}
	current, err := taskService.Get(context.Background(), task.ID)
	if err != nil || current.RunCount != 1 || current.LastRunAt == nil || current.Revision != 1 {
		t.Fatalf("run counters: %#v / %v", current, err)
	}
	if _, err := taskService.Update(context.Background(), runRequest(3), task.ID, 1, tasks.Input{Name: "Changed", Command: "echo changed"}); err != nil {
		t.Fatal(err)
	}
	alias := runRequest(2)
	alias.RequestID = runRequest(4).RequestID
	replay, err := s.Submit(context.Background(), alias, task.ID, 1)
	if err != nil || replay.Run.ID != run.ID || replay.Run.Command != task.Command || replay.Run.TaskName != task.Name || replay.Operation.ID != first.Operation.ID {
		t.Fatalf("original snapshot was lost: %#v / %v", replay, err)
	}
	if _, err := s.Get(context.Background(), "other", run.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross-principal run read", err)
	}
	if _, err := s.OpenLog(context.Background(), "other", *run.LogID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross-principal log read", err)
	}
	if _, err := taskService.Delete(context.Background(), runRequest(5), task.ID, 2); err != nil {
		t.Fatal(err)
	}
	retained, err := s.Get(context.Background(), "admin", run.ID)
	if err != nil || retained.TaskID != nil || retained.TaskName != task.Name {
		t.Fatalf("deleted task lost history: %#v / %v", retained, err)
	}
	var count int
	db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count)
	if count != 1 {
		t.Fatalf("replay created %d runs", count)
	}
}

func TestRunServiceConcurrentAdmissionHasOneExecution(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 2)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.02; done\n")
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	values := map[string]string{"READY": ready, "RELEASE": release}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Busy", Command: "task wait.sh", Env: &values})
	var wg sync.WaitGroup
	results := make(chan Submission, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
			results <- result
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	id := ""
	for result := range results {
		if id == "" {
			id = result.Run.ID
		}
		if result.Run.ID != id {
			t.Fatal("duplicate execution", result)
		}
	}
	awaitFile(t, ready)
	if _, err := s.Submit(context.Background(), runRequest(3), task.ID, 1); !errors.Is(err, ErrBusy) {
		t.Fatal("busy task admitted", err)
	}
	if _, err := taskService.Delete(context.Background(), runRequest(4), task.ID, 1); !errors.Is(err, tasks.ErrBusy) {
		t.Fatal("occupied task deleted", err)
	}
	if _, err := s.Submit(context.Background(), runRequest(2), task.ID, 2); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("changed intent replayed", err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if run := awaitRun(t, s, id); run.Status != "success" {
		t.Fatalf("run: %#v", run)
	}
	var count int
	db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count)
	if count != 1 {
		t.Fatalf("created %d executions", count)
	}
}

func TestRunServiceLimitsAndShutdownUseOnlyOwnedHandles(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 1)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile :; do sleep 1; done\n")
	ready := filepath.Join(root, "ready")
	env := map[string]string{"READY": ready}
	a := runTask(t, taskService, 1, tasks.Input{Name: "Active", Command: "task wait.sh", Env: &env})
	b := runTask(t, taskService, 2, tasks.Input{Name: "Other", Command: "echo other"})
	first, err := s.Submit(context.Background(), runRequest(3), a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	queued, err := s.Submit(context.Background(), runRequest(4), b.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal("full concurrency did not queue", queued, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	run := awaitRun(t, s, first.Run.ID)
	if run.Status != "stopped" || !run.StopRequested || !run.SlotReleased || run.ReturnCode == nil {
		t.Fatalf("shutdown evidence: %#v", run)
	}
	if run := awaitRun(t, s, queued.Run.ID); run.Status != "stopped" || !run.SlotReleased || run.StartedAt != nil || run.ReturnCode != nil {
		t.Fatalf("shutdown spawned queued command: %#v", run)
	}
	if _, err := s.Submit(context.Background(), runRequest(5), b.ID, 1); !errors.Is(err, ErrClosed) {
		t.Fatal("closed service admitted execution", err)
	}
}

func TestRunServiceStopIsScopedIdempotentAndWaitsForTreeRelease(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 4)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile :; do sleep 1; done\n")
	ready := filepath.Join(root, "ready")
	env := map[string]string{"READY": ready}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Stop target", Command: "task wait.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	other := runRequest(3)
	other.Principal = "other"
	if _, err := s.Stop(context.Background(), other, first.Run.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("other principal stopped execution", err)
	}
	stopRequest := runRequest(4)
	stopped, err := s.Stop(context.Background(), stopRequest, first.Run.ID)
	if err != nil || stopped.Operation.Kind != "tasks.stop" || stopped.Operation.State != "succeeded" || !stopped.Run.StopRequested {
		t.Fatalf("stop admission: %#v / %v", stopped, err)
	}
	replay, err := s.Stop(context.Background(), stopRequest, first.Run.ID)
	if err != nil || replay.Operation.ID != stopped.Operation.ID || replay.Run.ID != first.Run.ID {
		t.Fatalf("stop replay: %#v / %v", replay, err)
	}
	if _, err := s.Stop(context.Background(), runRequest(5), first.Run.ID); !errors.Is(err, ErrStopUnavailable) {
		t.Fatal("a second stop request re-signalled the process", err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "stopped" || finished.Message != "stop_requested" || !finished.StopRequested || !finished.SlotReleased || finished.ReturnCode == nil || *finished.ReturnCode >= 0 {
		t.Fatalf("stop claimed completion before release or lost exit evidence: %#v", finished)
	}
	replay, err = s.Stop(context.Background(), stopRequest, first.Run.ID)
	if err != nil || replay.Operation.ID != stopped.Operation.ID || replay.Run.Status != "stopped" {
		t.Fatalf("terminal stop replay: %#v / %v", replay, err)
	}
	if _, err := s.Stop(context.Background(), runRequest(6), first.Run.ID); !errors.Is(err, ErrStopUnavailable) {
		t.Fatalf("completed run accepted a new stop intent: %v", err)
	}
}

func TestRunServiceGracefulStopCanExitSuccessfully(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 4)
	ready, stopped := filepath.Join(root, "ready"), filepath.Join(root, "stopped")
	writeScript(t, root, "grace.sh", "trap 'echo stopped > \"$STOPPED\"; exit 0' TERM\necho ready > \"$READY\"\nwhile :; do sleep 1; done\n")
	env := map[string]string{"READY": ready, "STOPPED": stopped}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Graceful stop", Command: "task grace.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	if _, err := s.Stop(context.Background(), runRequest(3), first.Run.ID); err != nil {
		t.Fatal("request graceful stop:", err)
	}
	finished := awaitRun(t, s, first.Run.ID)
	if finished.Status != "stopped" || finished.Message != "stop_requested" || !finished.SlotReleased || finished.ReturnCode == nil || *finished.ReturnCode != 0 {
		t.Fatalf("graceful stop evidence: %#v", finished)
	}
	awaitFile(t, stopped)
}

func TestRunServiceStartFailureAndPoliciesDoNotInventSuccess(t *testing.T) {
	s, _, taskService, _ := serviceFixture(t, 4)
	missing := runTask(t, taskService, 1, tasks.Input{Name: "Missing", Command: "task missing.sh"})
	first, err := s.Submit(context.Background(), runRequest(2), missing.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	run := awaitRun(t, s, first.Run.ID)
	if run.Status != "start_failed" || run.ReturnCode != nil || run.StartedAt != nil || run.Message != "script_not_found" || !run.SlotReleased {
		t.Fatalf("start failure: %#v", run)
	}
	if _, err := s.Submit(context.Background(), runRequest(3), missing.ID, 2); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	policy := runTask(t, taskService, 4, tasks.Input{Name: "Retry", Command: "echo no", Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 60}})
	if _, err := s.Submit(context.Background(), runRequest(5), policy.ID, 1); !errors.Is(err, ErrUnsupported) {
		t.Fatal("unsupported retry policy silently ignored", err)
	}
}

func TestRunLogReplacementAndLinksAreRejected(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 4)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Log", Command: "printf fixture"})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	run := awaitRun(t, s, first.Run.ID)
	path := filepath.Join(root, "log", *run.LogID+".log")
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"replacement", "symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			var err error
			defer os.Remove(path)
			switch kind {
			case "replacement":
				err = os.WriteFile(path, []byte("replacement"), 0600)
			case "symlink":
				err = os.Symlink(path+".original", path)
			case "hardlink":
				err = os.Link(path+".original", path)
				if runtime.GOOS == "android" && errors.Is(err, os.ErrPermission) {
					t.Skip("Android filesystem does not permit hardlink fixtures")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if file, err := s.OpenLog(context.Background(), "admin", *run.LogID); !errors.Is(err, ErrLog) {
				if file != nil {
					file.Close()
				}
				t.Fatalf("%s accepted: %v", kind, err)
			}
		})
	}
}

func gateCommandBuild(t *testing.T, s *Service) (func(), <-chan struct{}) {
	t.Helper()
	ready, release := make(chan struct{}), make(chan struct{})
	lookup := s.builder.lookPath
	s.builder.lookPath = func(name string) (string, error) {
		close(ready)
		<-release
		return lookup(name)
	}
	var once sync.Once
	unlock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unlock)
	return func() {
		select {
		case <-ready:
		case <-time.After(10 * time.Second):
			t.Fatal("command build did not reach gate")
		}
		unlock()
	}, ready
}

func TestRunServicePreservesStopIntentWhenMarkingRunning(t *testing.T) {
	s, db, taskService, _ := serviceFixture(t, 4)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Stop intent", Command: "printf fixture"})
	release, _ := gateCommandBuild(t, s)
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("UPDATE runs SET stop_requested=1 WHERE id=?", first.Run.ID); err != nil {
		t.Fatal(err)
	}
	release()
	run := awaitRun(t, s, first.Run.ID)
	if !run.StopRequested || !run.SlotReleased || run.Status == "unknown" {
		t.Fatalf("running transition erased stop intent: %#v", run)
	}
}

func TestRunServiceShutdownBeforeProcessStartRecordsIntent(t *testing.T) {
	s, _, taskService, _ := serviceFixture(t, 4)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Starting", Command: "printf fixture"})
	release, _ := gateCommandBuild(t, s)
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked builder close: %v", err)
	}
	release()
	run := awaitRun(t, s, first.Run.ID)
	if !run.StopRequested || run.Status != "start_failed" || run.Message != "stop_requested_before_start" || run.StartedAt != nil || run.ReturnCode != nil {
		t.Fatalf("pre-start shutdown evidence: %#v", run)
	}
}

func TestRunServiceStopBeforeProcessStartDoesNotSpawn(t *testing.T) {
	s, _, taskService, _ := serviceFixture(t, 4)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Early stop", Command: "printf should-not-run"})
	release, ready := gateCommandBuild(t, s)
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("command build did not reach gate")
	}
	stop, err := s.Stop(context.Background(), runRequest(3), first.Run.ID)
	if err != nil || !stop.Run.StopRequested {
		t.Fatalf("early stop: %#v / %v", stop, err)
	}
	release()
	finished := awaitRun(t, s, first.Run.ID)
	if !finished.StopRequested || finished.Status != "start_failed" || finished.Message != "stop_requested_before_start" || finished.StartedAt != nil || finished.ReturnCode != nil {
		t.Fatalf("execution started after durable stop request: %#v", finished)
	}
}

func TestRunServiceCancelledShutdownStillPersistsStopIntent(t *testing.T) {
	s, _, taskService, root := serviceFixture(t, 4)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile :; do sleep 1; done\n")
	ready := filepath.Join(root, "ready")
	env := map[string]string{"READY": ready}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Cancelled shutdown", Command: "task wait.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled shutdown observation: %v", err)
	}
	run := awaitRun(t, s, first.Run.ID)
	if !run.StopRequested || run.Status != "stopped" || !run.SlotReleased {
		t.Fatalf("failed shutdown flag write lost intent: %#v", run)
	}
}

func TestRunServiceSubmissionDoesNotShareSnapshotPointers(t *testing.T) {
	s, _, taskService, _ := serviceFixture(t, 4)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Snapshot", Command: "printf fixture"})
	release, _ := gateCommandBuild(t, s)
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	*first.Run.TaskID, *first.Run.LogID = "changed", "changed"
	*first.Run.TimeoutSeconds = 0
	release()
	s.wg.Wait()
	run, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || run.Status != "success" || !run.SlotReleased || run.TaskID == nil || *run.TaskID != task.ID || run.LogID == nil || *run.LogID == "changed" || run.TimeoutSeconds == nil || *run.TimeoutSeconds != defaultTimeoutSeconds {
		t.Fatalf("caller changed worker snapshot: %#v / %v", run, err)
	}
	file, err := s.OpenLog(context.Background(), "admin", *run.LogID)
	if err != nil {
		t.Fatal("caller changed log identity", err)
	}
	file.Close()
	current, err := taskService.Get(context.Background(), task.ID)
	if err != nil || current.RunCount != 1 {
		t.Fatal("caller changed execution task", current, err)
	}
}

func TestRunServiceLogIdentityCommitFailureCanClose(t *testing.T) {
	s, db, taskService, _ := serviceFixture(t, 4)
	task := runTask(t, taskService, 1, tasks.Input{Name: "Identity fault", Command: "printf fixture"})
	if _, err := db.DB.Exec("CREATE TRIGGER reject_log_identity BEFORE UPDATE OF file_identity_json ON logs BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.wg.Wait()
	run, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || run.SlotReleased || run.Status != "starting" {
		t.Fatalf("identity failure erased claim: %#v / %v", run, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Close(ctx); err == nil || errors.Is(err, ErrBusy) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("closed descriptor retained physical ownership: %v", err)
	}
	waited := make(chan struct{})
	go func() { s.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-ctx.Done():
		t.Fatal("no-process fault blocked shutdown")
	}
}

func TestRunFinalCommitFailureKeepsClaimAndPreventsReplay(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 4)
	writeScript(t, root, "wait.sh", "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.02; done\n")
	ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
	env := map[string]string{"READY": ready, "RELEASE": release}
	task := runTask(t, taskService, 1, tasks.Input{Name: "Commit fault", Command: "task wait.sh", Env: &env})
	first, err := s.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	if _, err := db.DB.Exec("CREATE TRIGGER reject_run_finish BEFORE UPDATE OF slot_released ON runs BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.wg.Wait()
	run, err := s.Get(context.Background(), "admin", first.Run.ID)
	if err != nil || run.SlotReleased || run.Status != "running" {
		t.Fatalf("commit failure erased claim: %#v / %v", run, err)
	}
	if _, err := s.Submit(context.Background(), runRequest(3), task.ID, 1); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("faulted service ran again", err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_run_finish"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.Close(ctx)
	s.Wait()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewService(db, s.ops, Options{RuntimeRoot: root, Builder: Config{Runners: map[string]string{"sh": shell}}})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(context.Background())
	if err := restarted.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	unknown, err := restarted.Get(context.Background(), "admin", run.ID)
	if err != nil || unknown.Status != "unknown" || unknown.SlotReleased || unknown.ReturnCode != nil {
		t.Fatalf("restart fabricated evidence: %#v / %v", unknown, err)
	}
	replay, err := restarted.Submit(context.Background(), runRequest(2), task.ID, 1)
	if err != nil || replay.Run.ID != run.ID || replay.Operation.State != "unknown" {
		t.Fatalf("unknown request replayed: %#v / %v", replay, err)
	}
	if _, err := restarted.Submit(context.Background(), runRequest(4), task.ID, 1); !errors.Is(err, ErrBusy) {
		t.Fatal("unknown slot ignored", err)
	}
}
