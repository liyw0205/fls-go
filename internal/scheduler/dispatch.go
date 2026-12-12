package scheduler

import (
	"context"
	"errors"
	"sort"
	"time"
)

type Clock struct {
	Location *time.Location
	Offset   time.Duration
}
type ClockSource func(context.Context) (Clock, error)
type Dispatcher func(context.Context, Entry) (DispatchResult, error)
type DispatchResult struct{ State, Code, RunID, OperationID string }
type Dispatch struct {
	TaskID             string    `json:"task_id"`
	ScheduledAt        time.Time `json:"scheduled_at"`
	ScheduledVirtualAt time.Time `json:"scheduled_virtual_at"`
	AttemptedAt        time.Time `json:"attempted_at"`
	State              string    `json:"state"`
	Code               string    `json:"code"`
	RunID              string    `json:"run_id"`
	OperationID        string    `json:"operation_id"`
}

// Installation precedes Start; the callbacks are immutable during execution.
func (r *Runtime) SetDispatcher(dispatcher Dispatcher) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done != nil {
		return ErrAlreadyStarted
	}
	if dispatcher == nil {
		return errors.New("scheduler dispatcher is nil")
	}
	r.dispatcher = dispatcher
	return nil
}

func (r *Runtime) SetClockSource(source ClockSource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done != nil {
		return ErrAlreadyStarted
	}
	if source == nil {
		return errors.New("scheduler clock source is nil")
	}
	r.clockSource = source
	return nil
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
func (r *Runtime) RequestReload() { signal(r.reloadRequests) }

func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].NextReal.Equal(entries[j].NextReal) {
			return entries[i].TaskID < entries[j].TaskID
		}
		return entries[i].NextReal.Before(entries[j].NextReal)
	})
}

func (r *Runtime) nextDelay(idle time.Duration) time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.dispatcher == nil || len(r.plan.Entries) == 0 {
		return idle
	}
	// Recheck wall-clock changes even when the next scheduled time is far away.
	delay := min(time.Second, r.plan.Entries[0].NextReal.Sub(r.now()))
	return max(0, delay)
}

// Reload and firing share one owner. A deadline is consumed before admission,
// never retried on busy/full/error, and never backfilled after a restart.
func (r *Runtime) dispatchDue(ctx context.Context) {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	if ctx.Err() != nil || r.dispatcher == nil {
		return
	}
	now := r.now()
	r.mu.Lock()
	var due []Entry
	exhausted := make(map[string]bool)
	for i := range r.plan.Entries {
		entry := &r.plan.Entries[i]
		if entry.NextReal.After(now) || len(due) == 100 {
			break
		}
		due = append(due, *entry)
		r.lastReal[entry.TaskID] = entry.NextReal
		// Coalesce missed deadlines instead of walking an unbounded backlog.
		virtual := now.In(r.loc).Add(r.panelOffset).Add(time.Nanosecond)
		next, err := Next(entry.Cron, virtual, r.loc)
		if err != nil {
			r.state, r.failures = "degraded", []Failure{{TaskID: entry.TaskID, Code: "no_next_time", Error: err.Error()}}
			exhausted[entry.TaskID] = true
			continue
		}
		entry.NextVirtual, entry.NextReal = next, next.Add(-r.panelOffset)
	}
	if len(exhausted) > 0 {
		remaining := r.plan.Entries[:0]
		for _, entry := range r.plan.Entries {
			if !exhausted[entry.TaskID] {
				remaining = append(remaining, entry)
			}
		}
		r.plan.Entries, r.plan.ScheduledCount = remaining, len(remaining)
	}
	sortEntries(r.plan.Entries)
	r.mu.Unlock()
	for _, entry := range due {
		if ctx.Err() != nil {
			return
		}
		result := DispatchResult{State: "skipped", Code: "misfire"}
		if r.now().Sub(entry.NextReal) <= time.Second {
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var err error
			result, err = r.dispatcher(callCtx, entry)
			cancel()
			if err != nil {
				result = DispatchResult{State: "failed", Code: "dispatch_error"}
			}
		}
		if result.State != "accepted" && result.State != "skipped" && result.State != "failed" {
			result = DispatchResult{State: "failed", Code: "dispatch_error"}
		}
		r.mu.Lock()
		r.dispatches = append(r.dispatches, Dispatch{TaskID: entry.TaskID, ScheduledAt: entry.NextReal.UTC(), ScheduledVirtualAt: entry.NextVirtual, AttemptedAt: r.now().UTC(), State: result.State, Code: result.Code, RunID: result.RunID, OperationID: result.OperationID})
		if len(r.dispatches) > 100 {
			r.dispatches = append([]Dispatch(nil), r.dispatches[len(r.dispatches)-100:]...)
		}
		r.mu.Unlock()
	}
}
