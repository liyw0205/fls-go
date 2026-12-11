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
	source       Source
	loc          *time.Location
	panelOffset  time.Duration
	reloadMu     sync.Mutex
	mu           sync.RWMutex
	state        string
	plan         Plan
	failures     []Failure
	revision     uint64
	fingerprint  [32]byte
	lastReloadAt time.Time
	done         chan struct{}
}

type Snapshot struct {
	State          string    `json:"state"`
	Revision       uint64    `json:"revision"`
	LastReloadAt   time.Time `json:"last_reload_at"`
	TaskCount      int       `json:"task_count"`
	ScheduledCount int       `json:"scheduled_count"`
	Entries        []Entry   `json:"entries"`
	Failures       []Failure `json:"failures"`
}

var ErrStaleRevision = errors.New("scheduler plan revision changed")
var ErrAlreadyStarted = errors.New("scheduler runtime already started")

func NewRuntime(source Source, loc *time.Location, panelOffset time.Duration) (*Runtime, error) {
	if source == nil || loc == nil {
		return nil, errors.New("scheduler runtime requires a source and location")
	}
	return &Runtime{source: source, loc: loc, panelOffset: panelOffset, state: "pending", plan: Plan{Entries: []Entry{}}, failures: []Failure{}}, nil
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
	tasks, err := r.source(ctx)
	if err != nil {
		r.mu.Lock()
		if expected != nil && r.revision != *expected {
			r.mu.Unlock()
			return ErrStaleRevision
		}
		r.state = "degraded"
		r.failures = failuresOf(err)
		r.lastReloadAt = time.Now().UTC()
		r.mu.Unlock()
		return err
	}
	candidate, err := BuildPlan(tasks, time.Now(), r.loc, r.panelOffset)
	fingerprint, fingerprintErr := taskFingerprint(tasks)
	if err == nil && fingerprintErr != nil {
		err = fingerprintErr
	}
	now := time.Now().UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	if expected != nil && r.revision != *expected {
		return ErrStaleRevision
	}
	r.lastReloadAt = now
	if err != nil {
		r.state = "degraded"
		r.failures = failuresOf(err)
		return err
	}
	r.plan = clonePlan(candidate)
	r.failures = []Failure{}
	if r.revision == 0 || r.fingerprint != fingerprint {
		r.revision++
		r.fingerprint = fingerprint
	}
	r.state = "ready"
	return nil
}

func taskFingerprint(tasks []Task) ([32]byte, error) {
	ordered := append([]Task(nil), tasks...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	data, err := json.Marshal(ordered)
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
		Entries: append([]Entry(nil), r.plan.Entries...), Failures: append([]Failure(nil), r.failures...),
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
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = r.Reload(ctx)
			}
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
