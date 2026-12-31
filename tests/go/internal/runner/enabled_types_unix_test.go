//go:build linux || android

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

// The fixture shell interprets these test scripts regardless of their suffix;
// exercising type policy must not depend on bash or Node being installed.
func enabledTypesFakeRunner(t *testing.T, s *Service) {
	t.Helper()
	shell := s.builder.runners["sh"]
	if shell == "" {
		t.Fatal("service fixture has no shell")
	}
	s.builder.lookPath = func(string) (string, error) { return shell, nil }
}

func setRunEnabledType(t *testing.T, s *Service, db *store.Store, request int, kind string, enabled bool) {
	t.Helper()
	settings, err := panelsettings.Read(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	input := settings.Input()
	input.EnabledTypes[kind] = enabled
	service := panelsettings.New(db, s.ops, nil, nil)
	if _, err := service.Write(context.Background(), runRequest(request), input); err != nil {
		t.Fatal("update enabled script types", err)
	}
}

func assertRunTypeDisabled(t *testing.T, s *Service, submission Submission) {
	t.Helper()
	run := awaitRun(t, s, submission.Run.ID)
	if run.Status != "start_failed" || run.Message != "script_type_disabled" || run.StartedAt != nil || run.ReturnCode != nil || !run.SlotReleased {
		t.Fatal("disabled type did not fail before process start", run)
	}
	receipt, err := s.ops.Get(context.Background(), "admin", submission.Operation.ID)
	if err != nil || receipt.State != "failed" || receipt.Code != "script_type_disabled" {
		t.Fatal("disabled Run and operation evidence diverged", receipt, err)
	}
	if log := taskEnvironmentLog(t, s, run); !strings.Contains(log, "script_type_disabled") || strings.Contains(log, "POLICY_EXECUTED") {
		t.Fatal("disabled script executed or omitted diagnostic", log)
	}
}

func TestRunEnabledTypesQueuedAndDebugRetainAdmissionPolicy(t *testing.T) {
	for _, alias := range []struct{ suffix, kind string }{{"bash", "sh"}, {"mjs", "js"}} {
		t.Run(alias.suffix, func(t *testing.T) {
			s, db, taskService, root := serviceFixture(t, 1)
			enabledTypesFakeRunner(t, s)
			ctx := context.Background()
			ready, release := filepath.Join(root, "ready"), filepath.Join(root, "release")
			env := map[string]*string{"READY": &ready, "RELEASE": &release}
			writeScript(t, root, "hold."+alias.suffix, "echo ready > \"$READY\"\nwhile [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\nprintf POLICY_EXECUTED\n")
			writeScript(t, root, "policy."+alias.suffix, "printf POLICY_EXECUTED\n")
			t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })
			hold := runTask(t, taskService, 1, tasks.Input{Name: "Already running alias", Command: "task hold." + alias.suffix, Env: &env})
			active, err := s.Submit(ctx, runRequest(2), hold.ID, hold.Revision)
			if err != nil {
				t.Fatal(err)
			}
			awaitFile(t, ready)
			awaitRunStatus(t, s, active.Run.ID, "running")
			task := runTask(t, taskService, 3, tasks.Input{Name: "Queued allowed alias", Command: "task policy." + alias.suffix})
			allowed, err := s.Submit(ctx, runRequest(4), task.ID, task.Revision)
			if err != nil || allowed.Run.Status != "queued" {
				t.Fatal("allowed task was not queued", allowed, err)
			}
			debug, err := s.SubmitDebug(ctx, runRequest(5), "policy."+alias.suffix)
			if err != nil || debug.Run.Status != "queued" {
				t.Fatal("allowed debug was not queued", debug, err)
			}
			assertPendingWithoutResources(t, s, root, allowed.Run)
			assertPendingWithoutResources(t, s, root, debug.Run)

			setRunEnabledType(t, s, db, 6, alias.kind, false)
			stillRunning, err := s.Get(ctx, "admin", active.Run.ID)
			if err != nil || stillRunning.Status != "running" || stillRunning.StopRequested {
				t.Fatal("toggle stopped an already-running script", stillRunning, err)
			}
			deniedTask := runTask(t, taskService, 7, tasks.Input{Name: "New disabled alias", Command: "task policy." + alias.suffix})
			denied, err := s.Submit(ctx, runRequest(8), deniedTask.ID, deniedTask.Revision)
			if err != nil || denied.Run.Status != "queued" {
				t.Fatal("new task did not enter the regular Run lifecycle", denied, err)
			}
			deniedDebug, err := s.SubmitDebug(ctx, runRequest(9), "policy."+alias.suffix)
			if err != nil || deniedDebug.Run.Status != "queued" {
				t.Fatal("new debug did not enter the regular Run lifecycle", deniedDebug, err)
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			for _, accepted := range []Submission{active, allowed, debug} {
				run := awaitRun(t, s, accepted.Run.ID)
				if run.Status != "success" || run.ReturnCode == nil || *run.ReturnCode != 0 || !strings.Contains(taskEnvironmentLog(t, s, run), "POLICY_EXECUTED") {
					t.Fatal("toggle changed previously admitted execution", run)
				}
			}
			assertRunTypeDisabled(t, s, denied)
			assertRunTypeDisabled(t, s, deniedDebug)
			// A replay retains its accepted Run despite the newly disabled type.
			replayed, err := s.Submit(ctx, runRequest(4), task.ID, task.Revision)
			if err != nil || replayed.Run.ID != allowed.Run.ID || replayed.Run.Status != "success" {
				t.Fatal("replay reapplied current type policy", replayed, err)
			}
		})
	}
}

func TestRunEnabledTypesDelayedRetainsAdmissionPolicy(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	enabledTypesFakeRunner(t, s)
	s.pickDelay = func(int) (int, error) { return 1, nil }
	writeScript(t, root, "delayed.mjs", "printf POLICY_EXECUTED\n")
	task := runTask(t, taskService, 1, tasks.Input{Name: "Delayed alias", Command: "task delayed.mjs", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 1}})
	accepted, err := s.Submit(context.Background(), runRequest(2), task.ID, task.Revision)
	if err != nil || accepted.Run.Status != "delaying" {
		t.Fatal("task did not enter delay", accepted, err)
	}
	assertPendingWithoutResources(t, s, root, accepted.Run)
	setRunEnabledType(t, s, db, 3, "js", false)
	finished := awaitRun(t, s, accepted.Run.ID)
	if finished.Status != "success" || !strings.Contains(taskEnvironmentLog(t, s, finished), "POLICY_EXECUTED") {
		t.Fatal("delayed Run reread type policy at process start", finished)
	}
	denied, err := s.SubmitDebug(context.Background(), runRequest(4), "delayed.mjs")
	if err != nil {
		t.Fatal(err)
	}
	assertRunTypeDisabled(t, s, denied)
}

func TestRunEnabledTypesRetryRetainsOriginalAdmissionPolicy(t *testing.T) {
	s, db, taskService, root := serviceFixture(t, 1)
	enabledTypesFakeRunner(t, s)
	s.retryWait = func(int) time.Duration { return 5 * time.Millisecond }
	ready, release, once := filepath.Join(root, "ready"), filepath.Join(root, "release"), filepath.Join(root, "once")
	env := map[string]*string{"READY": &ready, "RELEASE": &release, "ONCE": &once}
	writeScript(t, root, "retry.bash", "if [ ! -f \"$ONCE\" ]; then\n  echo first > \"$ONCE\"\n  echo ready > \"$READY\"\n  while [ ! -f \"$RELEASE\" ]; do sleep 0.01; done\n  exit 7\nfi\nprintf POLICY_EXECUTED\n")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })
	task := runTask(t, taskService, 1, tasks.Input{Name: "Retry allowed alias", Command: "task retry.bash", Env: &env, Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 5}})
	accepted, err := s.Submit(context.Background(), runRequest(2), task.ID, task.Revision)
	if err != nil {
		t.Fatal(err)
	}
	awaitFile(t, ready)
	// Disable before the parent fails, so even retry creation sees the new
	// stored policy and must inherit the original admission snapshot instead.
	setRunEnabledType(t, s, db, 3, "sh", false)
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	parent := awaitRun(t, s, accepted.Run.ID)
	if parent.Status != "failed" || parent.ReturnCode == nil || *parent.ReturnCode != 7 || parent.RetryRunID == nil {
		t.Fatal("first attempt did not create retry evidence", parent)
	}
	retried := awaitRun(t, s, *parent.RetryRunID)
	if retried.Status != "success" || retried.Source != "retry" || retried.RetryAttempt != 1 || retried.RetryOf == nil || *retried.RetryOf != parent.ID || !strings.Contains(taskEnvironmentLog(t, s, retried), "POLICY_EXECUTED") {
		t.Fatal("retry lost original type policy", retried)
	}
	if receipt := retryReceipt(t, s, db, retried); receipt.State != "succeeded" {
		t.Fatal("retry operation did not finish successfully", receipt)
	}
	denied, err := s.SubmitDebug(context.Background(), runRequest(4), "retry.bash")
	if err != nil {
		t.Fatal(err)
	}
	assertRunTypeDisabled(t, s, denied)
}

func TestRunEnabledTypesCorruptAdmissionRollsBackClaim(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"sh":false}`, `[]`, `true`} {
		for _, debug := range []bool{false, true} {
			name := "task/" + raw
			if debug {
				name = "debug/" + raw
			}
			t.Run(name, func(t *testing.T) {
				s, db, taskService, root := serviceFixture(t, 1)
				enabledTypesFakeRunner(t, s)
				writeScript(t, root, "policy.bash", "printf POLICY_EXECUTED\n")
				task := runTask(t, taskService, 1, tasks.Input{Name: "Corrupt type policy", Command: "task policy.bash"})
				setTimeoutPolicy(t, db, `{"enabled_types":`+raw+`}`)
				submit := func() (Submission, error) {
					if debug {
						return s.SubmitDebug(context.Background(), runRequest(2), "policy.bash")
					}
					return s.Submit(context.Background(), runRequest(2), task.ID, task.Revision)
				}
				if _, err := submit(); !errors.Is(err, operations.ErrCorrupt) {
					t.Fatal("corrupt enabled_types policy reached admission", err)
				}
				var count int
				if err := db.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 0 {
					t.Fatal("failed policy read left a Run", count, err)
				}
				if _, err := s.ops.ByRequest(context.Background(), "admin", runRequest(2).RequestID); !errors.Is(err, operations.ErrNotFound) {
					t.Fatal("failed policy read consumed the operation claim", err)
				}
				// Missing optional policy remains backward compatible, and the
				// exact failed request can be admitted after repairing settings.
				setTimeoutPolicy(t, db, `{}`)
				accepted, err := submit()
				if err != nil {
					t.Fatal("repaired policy could not reuse rolled-back claim", err)
				}
				if run := awaitRun(t, s, accepted.Run.ID); run.Status != "success" {
					t.Fatal("omitted policy did not retain default enabled types", run)
				}
			})
		}
	}
}
