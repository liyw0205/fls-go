package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRuntimeKeepsLastValidPlanAfterFailedReload(t *testing.T) {
	valid := true
	source := func(context.Context) ([]Task, error) {
		if !valid {
			return []Task{{ID: "bad", Enabled: true, Cron: "not cron"}}, nil
		}
		return []Task{{ID: "morning", Enabled: true, Cron: "0 8 * * *"}}, nil
	}
	runtime, err := NewRuntime(source, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := runtime.Snapshot()
	if first.State != "ready" || first.Revision != 1 || first.ScheduledCount != 1 || len(first.Entries) != 1 {
		t.Fatalf("unexpected initial snapshot: %#v", first)
	}
	valid = false
	if err := runtime.Reload(context.Background()); err == nil {
		t.Fatal("invalid candidate unexpectedly applied")
	}
	second := runtime.Snapshot()
	if second.State != "degraded" || second.Revision != first.Revision || second.ScheduledCount != first.ScheduledCount || len(second.Entries) != 1 || len(second.Failures) != 1 {
		t.Fatalf("failed reload changed active plan: %#v", second)
	}
}

func TestRuntimeRecordsSourceFailureWithoutPanicking(t *testing.T) {
	want := errors.New("database unavailable")
	runtime, err := NewRuntime(func(context.Context) ([]Task, error) { return nil, want }, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(context.Background()); !errors.Is(err, want) {
		t.Fatal(err)
	}
	snapshot := runtime.Snapshot()
	if snapshot.State != "degraded" || len(snapshot.Failures) != 1 || snapshot.Failures[0].Code != "source_error" {
		t.Fatalf("source failure diagnosis missing: %#v", snapshot)
	}
}

func TestRuntimeReloadExpectedRejectsStalePlan(t *testing.T) {
	cron := "0 8 * * *"
	runtime, err := NewRuntime(func(context.Context) ([]Task, error) {
		return []Task{{ID: "task", Cron: cron, Enabled: true}}, nil
	}, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := runtime.ReloadExpected(context.Background(), 0); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale reload accepted: %v", err)
	}
	if got := runtime.Snapshot().Revision; got != 1 {
		t.Fatalf("stale reload changed revision: %d", got)
	}
	cron = "0 9 * * *"
	if err := runtime.ReloadExpected(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if got := runtime.Snapshot().Revision; got != 2 {
		t.Fatalf("expected reload did not advance revision: %d", got)
	}
}

func TestRuntimeWaitStopsRefreshLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runtime, err := NewRuntime(func(context.Context) ([]Task, error) { return nil, nil }, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Start(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	cancel()
	runtime.Wait()
	if err := runtime.Start(context.Background(), time.Hour); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("runtime started a second refresh loop: %v", err)
	}
}
