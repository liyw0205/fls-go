package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestRuntimeDispatchConsumesOnceSkipsMisfiresAndClockRollback(t *testing.T) {
	now := utc(2026, 1, 1, 0, 0, 0).Add(500 * time.Millisecond)
	tasks := []Task{{ID: "task", Cron: "* * * * * *", Enabled: true, Revision: 1}}
	r, _ := NewRuntime(func(context.Context) ([]Task, error) { return tasks, nil }, time.UTC, 0)
	r.now = func() time.Time { return now }
	var calls []Entry
	r.SetDispatcher(func(_ context.Context, entry Entry) (DispatchResult, error) {
		calls = append(calls, entry)
		return DispatchResult{State: "accepted", RunID: "run"}, nil
	})
	if err := r.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = utc(2026, 1, 1, 0, 0, 1)
	r.dispatchDue(context.Background())
	r.dispatchDue(context.Background())
	if len(calls) != 1 || !calls[0].NextReal.Equal(now) || !r.Snapshot().Entries[0].NextReal.Equal(now.Add(time.Second)) {
		t.Fatal("deadline duplicated or not advanced", calls, r.Snapshot())
	}
	now = now.Add(10 * time.Second)
	r.dispatchDue(context.Background())
	if len(calls) != 1 || r.Snapshot().Dispatches[1].Code != "misfire" || !r.Snapshot().Entries[0].NextReal.Equal(now.Add(time.Second)) {
		t.Fatal("backfilled late executions", calls, r.Snapshot())
	}
	now = now.Add(-time.Hour)
	tasks[0].Cron = "*/2 * * * * *"
	tasks[0].Revision = 2
	if err := r.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.dispatchDue(context.Background())
	if len(calls) != 1 || !r.Snapshot().Entries[0].NextReal.After(utc(2026, 1, 1, 0, 0, 2)) {
		t.Fatal("clock rollback recreated consumed firing", r.Snapshot())
	}
}

func TestRuntimeReloadPreservesDueTimeButRefreshesTaskRevision(t *testing.T) {
	now := utc(2026, 1, 1, 0, 0, 0).Add(500 * time.Millisecond)
	tasks := []Task{{ID: "task", Name: "Old", Cron: "* * * * * *", Enabled: true, Revision: 1}}
	r, _ := NewRuntime(func(context.Context) ([]Task, error) { return tasks, nil }, time.UTC, 0)
	r.now = func() time.Time { return now }
	var fired Entry
	r.SetDispatcher(func(_ context.Context, entry Entry) (DispatchResult, error) {
		fired = entry
		return DispatchResult{State: "accepted"}, nil
	})
	r.Reload(context.Background())
	deadline := r.Snapshot().Entries[0].NextReal
	now = deadline.Add(100 * time.Millisecond)
	tasks[0].Revision, tasks[0].Name = 2, "New"
	if err := r.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r.Snapshot().Entries[0].NextReal.Equal(deadline) || r.Snapshot().Revision != 2 {
		t.Fatal("refresh postponed the due job", r.Snapshot())
	}
	r.dispatchDue(context.Background())
	if fired.TaskRevision != 2 || fired.TaskName != "New" {
		t.Fatal("old task revision dispatched", fired)
	}
	tasks[0].Enabled = false
	r.Reload(context.Background())
	if r.Snapshot().ScheduledCount != 0 {
		t.Fatal("disabled plan was not removed")
	}
	tasks[0].Enabled = true
	now = deadline.Add(-time.Hour)
	r.Reload(context.Background())
	if !r.Snapshot().Entries[0].NextReal.After(deadline) {
		t.Fatal("reenable restored consumed deadline", r.Snapshot())
	}
}

func TestRuntimeFailedCandidateRetainsValidDispatchAndBoundsDiagnostics(t *testing.T) {
	now := utc(2026, 1, 1, 0, 0, 0).Add(500 * time.Millisecond)
	tasks := []Task{{ID: "valid", Cron: "* * * * * *", Enabled: true}}
	r, _ := NewRuntime(func(context.Context) ([]Task, error) { return tasks, nil }, time.UTC, 0)
	r.now = func() time.Time { return now }
	calls := 0
	r.SetDispatcher(func(context.Context, Entry) (DispatchResult, error) {
		calls++
		return DispatchResult{}, errors.New("private error details")
	})
	r.Reload(context.Background())
	tasks = append(tasks, Task{ID: "bad", Cron: "invalid", Enabled: true})
	if err := r.Reload(context.Background()); err == nil {
		t.Fatal("bad candidate applied")
	}
	for i := 0; i < 105; i++ {
		now = now.Truncate(time.Second).Add(time.Second)
		r.dispatchDue(context.Background())
	}
	snapshot := r.Snapshot()
	if calls != 105 || snapshot.State != "degraded" || snapshot.ScheduledCount != 1 || len(snapshot.Dispatches) != 100 || snapshot.Dispatches[0].Code != "dispatch_error" || len(snapshot.Failures) != 1 {
		t.Fatal("dispatch or bounded diagnostics", snapshot)
	}
	snapshot.Dispatches[0].Code = "mutated"
	if r.Snapshot().Dispatches[0].Code != "dispatch_error" {
		t.Fatal("status exposes mutable diagnostics")
	}
}

func TestRuntimeSavedClockUsesVirtualDeadlineAndRejectsBadReplacement(t *testing.T) {
	now := utc(2026, 1, 1, 0, 0, 0).Add(500 * time.Millisecond)
	valid := true
	r, _ := NewRuntime(func(context.Context) ([]Task, error) {
		return []Task{{ID: "task", Cron: "0 2 8 * * *", Enabled: true}}, nil
	}, time.UTC, 0)
	r.now = func() time.Time { return now }
	r.SetClockSource(func(context.Context) (Clock, error) {
		if !valid {
			return Clock{}, errors.New("bad clock")
		}
		return Clock{Location: time.FixedZone("UTC+8", 8*3600), Offset: time.Minute}, nil
	})
	var fired Entry
	r.SetDispatcher(func(_ context.Context, entry Entry) (DispatchResult, error) {
		fired = entry
		return DispatchResult{State: "accepted"}, nil
	})
	if err := r.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	entry := r.Snapshot().Entries[0]
	if entry.NextVirtual.Hour() != 8 || entry.NextVirtual.Minute() != 2 || !entry.NextReal.Equal(utc(2026, 1, 1, 0, 1, 0)) {
		t.Fatal("virtual clock not converted", entry)
	}
	valid = false
	if err := r.Reload(context.Background()); err == nil || !r.Snapshot().Entries[0].NextReal.Equal(entry.NextReal) || r.Snapshot().Timezone != "UTC+8" {
		t.Fatal("bad clock replaced active clock", r.Snapshot())
	}
	now = entry.NextReal
	r.dispatchDue(context.Background())
	if !fired.NextVirtual.Equal(entry.NextVirtual) || !fired.NextReal.Equal(entry.NextReal) {
		t.Fatal("wrong clock dispatched", fired)
	}
}

func TestRuntimeStartLoadsChangesAndStopsRealTimer(t *testing.T) {
	var mu sync.Mutex
	var tasks []Task
	r, _ := NewRuntime(func(context.Context) ([]Task, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]Task(nil), tasks...), nil
	}, time.UTC, 0)
	fired := make(chan Entry, 8)
	r.SetDispatcher(func(_ context.Context, entry Entry) (DispatchResult, error) {
		fired <- entry
		return DispatchResult{State: "accepted"}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); r.Wait() })
	if err := r.Start(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	tasks = []Task{{ID: "live", Cron: "* * * * * *", Enabled: true, Revision: 1}}
	mu.Unlock()
	r.RequestReload()
	select {
	case entry := <-fired:
		if entry.TaskID != "live" {
			t.Fatal(entry)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live timer did not dispatch after task change")
	}
	cancel()
	r.Wait()
	if err := r.SetDispatcher(func(context.Context, Entry) (DispatchResult, error) { return DispatchResult{}, nil }); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatal("live dispatcher was replaced", err)
	}
}

func TestRuntimeRestartDoesNotBackfillPastDeadline(t *testing.T) {
	now := utc(2026, 1, 1, 0, 0, 5)
	r, _ := NewRuntime(func(context.Context) ([]Task, error) {
		return []Task{{ID: "task", Cron: "* * * * * *", Enabled: true}}, nil
	}, time.UTC, 0)
	r.now = func() time.Time { return now }
	calls := 0
	r.SetDispatcher(func(context.Context, Entry) (DispatchResult, error) {
		calls++
		return DispatchResult{State: "accepted"}, nil
	})
	r.Reload(context.Background())
	r.dispatchDue(context.Background())
	if calls != 0 || !r.Snapshot().Entries[0].NextReal.Equal(now.Add(time.Second)) {
		t.Fatal("startup backfilled inclusive deadline", r.Snapshot())
	}
}
