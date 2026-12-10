package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"fls-go/internal/operations"
)

func invoke(ctx context.Context, handler Handler, job Job, progress Progress) (change operations.Change, err error) {
	defer func() {
		if recover() != nil {
			change = operations.Change{State: "unknown", Code: "executor_panic", Message: "Job executor did not provide completion evidence"}
			err = nil
		}
	}()
	return handler(ctx, job, progress)
}

func (s *Service) update(ctx context.Context, principal, id string, apply func(*sql.Tx, Job) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := s.load(ctx, tx, principal, id)
	if err != nil {
		return err
	}
	if err = apply(tx, job); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) worker() {
	defer s.wg.Done()
	for id := range s.queue {
		s.mu.Lock()
		if s.closing || s.fault != nil {
			s.mu.Unlock()
			continue
		}
		ctx, cancel := context.WithCancel(s.ctx)
		var job Job
		var principal string
		err := s.db.QueryRowContext(ctx, "SELECT principal FROM jobs WHERE id=?", id).Scan(&principal)
		if err == nil {
			err = s.update(ctx, principal, id, func(tx *sql.Tx, current Job) error {
				job = current
				if current.Status != "queued" {
					return nil
				}
				return s.transition(ctx, tx, current, "running", "execute", nil, nil, "", "")
			})
		}
		if err != nil {
			s.fault = err
			cancel()
			s.mu.Unlock()
			continue
		}
		if job.Status != "queued" {
			cancel()
			s.mu.Unlock()
			continue
		}
		s.active[id] = cancel
		handler := s.handlers[job.Kind]
		s.mu.Unlock()
		job.Status = "running"
		progress := func(value json.RawMessage) error {
			return s.update(ctx, principal, id, func(tx *sql.Tx, current Job) error {
				if current.Status != "running" {
					return operations.ErrTransition
				}
				return s.transition(ctx, tx, current, "running", "progress", nil, value, "", "")
			})
		}
		change, runErr := invoke(ctx, handler, job, progress)
		cancel()
		if runErr != nil {
			change = operations.Change{State: "unknown", Code: "executor_unknown", Message: "Job executor did not provide durable completion evidence"}
		}
		switch change.State {
		case "succeeded", "failed", "cancelled", "partial", "unknown":
		default:
			change = operations.Change{State: "unknown", Code: "invalid_completion", Message: "Job executor returned invalid completion evidence"}
		}
		if change.Result != nil && operations.ValidateObject(change.Result) != nil || !metadata(change.Code, change.Message) {
			change = operations.Change{State: "unknown", Code: "invalid_completion", Message: "Job executor returned invalid completion evidence"}
		}
		durable, done := context.WithTimeout(context.Background(), 5*time.Second)
		err = s.update(durable, principal, id, func(tx *sql.Tx, current Job) error {
			return s.transition(durable, tx, current, change.State, "complete", change.Result, nil, change.Code, change.Message)
		})
		done()
		s.mu.Lock()
		delete(s.active, id)
		if err != nil {
			s.fault = err
		}
		s.mu.Unlock()
	}
}
