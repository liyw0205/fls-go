package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"
)

// Source supplies the task rows used to build a candidate plan. Keeping this
// boundary as a function avoids making the pure scheduler depend on storage.
type Source func(context.Context) ([]Task, error)

type Runtime struct {
	source         Source
	loc            *time.Location
	panelOffset    time.Duration
	reloadMu       sync.Mutex
	mu             sync.RWMutex
	state          string
	plan           Plan
	failures       []Failure
	revision       uint64
	fingerprint    [32]byte
	lastReloadAt   time.Time
	done           chan struct{}
	now            func() time.Time
	clockSource    ClockSource
	dispatcher     Dispatcher
	dispatches     []Dispatch
	lastReal       map[string]time.Time
	reloadRequests chan struct{}
	wake           chan struct{}
}

type Snapshot struct {
	State              string     `json:"state"`
	Revision           uint64     `json:"revision"`
	LastReloadAt       time.Time  `json:"last_reload_at"`
	TaskCount          int        `json:"task_count"`
	ScheduledCount     int        `json:"scheduled_count"`
	Entries            []Entry    `json:"entries"`
	Failures           []Failure  `json:"failures"`
	Timezone           string     `json:"timezone"`
	PanelOffsetSeconds int64      `json:"panel_offset_seconds"`
	DispatchEnabled    bool       `json:"dispatch_enabled"`
	Dispatches         []Dispatch `json:"dispatches"`
}

var ErrStaleRevision = errors.New("scheduler plan revision changed")
var ErrAlreadyStarted = errors.New("scheduler runtime already started")

func NewRuntime(source Source, loc *time.Location, panelOffset time.Duration) (*Runtime, error) {
	if source == nil || loc == nil {
		return nil, errors.New("scheduler runtime requires a source and location")
	}
	return &Runtime{source: source, loc: loc, panelOffset: panelOffset, state: "pending", plan: Plan{Entries: []Entry{}}, failures: []Failure{}, now: time.Now, lastReal: make(map[string]time.Time), reloadRequests: make(chan struct{}, 1), wake: make(chan struct{}, 1)}, nil
}

// Reload builds a candidate off-lock and atomically replaces the active plan
// only when every enabled scheduled task is valid. A failed reload leaves the
// previous plan intact and records bounded diagnostics for the status API.
func (r *Runtime) Reload(ctx context.Context) error {
	return r.reload(ctx, nil)
}

// ReloadExpected applies a candidate only when the caller still observes the
// active plan revision. It prevents a stale UI from overwriting a newer plan.
func (r *Runtime) ReloadExpected(ctx context.Context, expected uint64) error {
	return r.reload(ctx, &expected)
}

func (r *Runtime) reload(ctx context.Context, expected *uint64) error {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	if expected != nil {
		r.mu.RLock()
		current := r.revision
		r.mu.RUnlock()
		if current != *expected {
			return ErrStaleRevision
		}
	}
	clock := Clock{Location: r.loc, Offset: r.panelOffset}
	var err error
	if r.clockSource != nil {
		clock, err = r.clockSource(ctx)
		if err == nil && clock.Location == nil {
			err = errors.New("scheduler clock location is nil")
		}
	}
	var tasks []Task
	if err == nil {
		tasks, err = r.source(ctx)
	}
	if err != nil {
		r.mu.Lock()
		if expected != nil && r.revision != *expected {
			r.mu.Unlock()
			return ErrStaleRevision
		}
		r.state = "degraded"
		r.failures = failuresOf(err)
		r.lastReloadAt = r.now().UTC()
		r.mu.Unlock()
		return err
	}
	now := r.now()
	candidate, err := BuildPlan(tasks, now.Add(time.Nanosecond), clock.Location, clock.Offset)
	fingerprint, fingerprintErr := taskFingerprint(tasks, clock)
	if err == nil && fingerprintErr != nil {
		err = fingerprintErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if expected != nil && r.revision != *expected {
		return ErrStaleRevision
	}
	r.lastReloadAt = now.UTC()
	if err != nil {
		r.state = "degraded"
		r.failures = failuresOf(err)
		return err
	}
	previous := make(map[string]Entry, len(r.plan.Entries))
	for _, entry := range r.plan.Entries {
		previous[entry.TaskID] = entry
	}
	for i := range candidate.Entries {
		entry := &candidate.Entries[i]
		if old, exists := previous[entry.TaskID]; exists && old.Cron == entry.Cron && r.loc.String() == clock.Location.String() && r.panelOffset == clock.Offset {
			entry.NextReal, entry.NextVirtual = old.NextReal, old.NextVirtual
		} else if last := r.lastReal[entry.TaskID]; !last.IsZero() && !entry.NextReal.After(last) {
			next, nextErr := Next(entry.Cron, last.Add(time.Nanosecond).In(clock.Location).Add(clock.Offset), clock.Location)
			if nextErr != nil {
				r.state, r.failures = "degraded", failuresOf(nextErr)
				return nextErr
			}
			entry.NextVirtual, entry.NextReal = next, next.Add(-clock.Offset)
		}
	}
	present := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		present[task.ID] = true
	}
	for id := range r.lastReal {
		if !present[id] {
			delete(r.lastReal, id)
		}
	}
	r.loc, r.panelOffset = clock.Location, clock.Offset
	r.plan = clonePlan(candidate)
	sortEntries(r.plan.Entries)
	r.failures = []Failure{}
	if r.revision == 0 || r.fingerprint != fingerprint {
		r.revision++
		r.fingerprint = fingerprint
	}
	r.state = "ready"
	signal(r.wake)
	return nil
}

func taskFingerprint(tasks []Task, clock Clock) ([32]byte, error) {
	ordered := append([]Task(nil), tasks...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	data, err := json.Marshal(struct {
		Tasks    []Task
		Timezone string
		Offset   time.Duration
	}{ordered, clock.Location.String(), clock.Offset})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func failuresOf(err error) []Failure {
	var planErr *PlanError
	if errors.As(err, &planErr) {
		return boundedFailures(planErr.Failures)
	}
	return boundedFailures([]Failure{{Code: "source_error", Error: err.Error()}})
}

func boundedFailures(values []Failure) []Failure {
	const max = 100
	if len(values) > max {
		values = values[:max]
	}
	result := make([]Failure, 0, len(values))
	for _, value := range values {
		if len(value.TaskID) > 200 {
			value.TaskID = value.TaskID[:200]
		}
		if len(value.TaskName) > 200 {
			value.TaskName = value.TaskName[:200]
		}
		if len(value.Code) > 64 {
			value.Code = value.Code[:64]
		}
		if len(value.Error) > 1024 {
			value.Error = value.Error[:1024]
		}
		result = append(result, value)
	}
	return result
}

func clonePlan(plan Plan) Plan {
	plan.Entries = append([]Entry(nil), plan.Entries...)
	return plan
}

func (r *Runtime) Snapshot() Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return Snapshot{
		State: r.state, Revision: r.revision, LastReloadAt: r.lastReloadAt,
		TaskCount: r.plan.TaskCount, ScheduledCount: r.plan.ScheduledCount,
		Entries: append([]Entry{}, r.plan.Entries...), Failures: append([]Failure{}, r.failures...),
		Timezone: r.loc.String(), PanelOffsetSeconds: int64(r.panelOffset / time.Second), DispatchEnabled: r.dispatcher != nil, Dispatches: append([]Dispatch{}, r.dispatches...),
	}
}

// Start performs one initial reload and keeps the active plan fresh. Reload
// failures are intentionally non-fatal: callers can expose the diagnostics
// while the last valid plan remains available.
func (r *Runtime) Start(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("scheduler reload interval must be positive")
	}
	r.mu.Lock()
	if r.done != nil {
		r.mu.Unlock()
		return ErrAlreadyStarted
	}
	done := make(chan struct{})
	r.done = done
	r.mu.Unlock()
	_ = r.Reload(ctx)
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			timer := time.NewTimer(r.nextDelay(interval))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-ticker.C:
				_ = r.Reload(ctx)
			case <-r.reloadRequests:
				_ = r.Reload(ctx)
			case <-r.wake:
			case <-timer.C:
				r.dispatchDue(ctx)
			}
			timer.Stop()
		}
	}()
	return nil
}

func (r *Runtime) Wait() {
	r.mu.RLock()
	done := r.done
	r.mu.RUnlock()
	if done != nil {
		<-done
	}
}
