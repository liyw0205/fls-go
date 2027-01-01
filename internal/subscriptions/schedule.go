package subscriptions

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/tasks"
)

func (s *Service) reload() {
	if s.runtime != nil {
		s.runtime.RequestReload()
	}
}

// SchedulerSource lists enabled subscriptions with a valid cron expression.
func (s *Service) SchedulerSource(ctx context.Context) ([]scheduler.Task, error) {
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id,name,cron,revision FROM subscriptions WHERE enabled=1 AND cron<>'' ORDER BY id LIMIT 101")
	if err != nil {
		return nil, err
	}
	items := make([]scheduler.Task, 0)
	for rows.Next() {
		var item scheduler.Task
		if err := rows.Scan(&item.ID, &item.Name, &item.Cron, &item.Revision); err != nil {
			rows.Close()
			return nil, err
		}
		if scheduler.Validate(item.Cron, time.UTC) != nil {
			continue
		}
		item.Enabled = true
		items = append(items, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

// NewRuntime builds the subscription scheduler runtime. It shares the task
// service clock so panel time offset changes apply to both schedules.
func (s *Service) NewRuntime(taskService *tasks.Service) (*scheduler.Runtime, error) {
	if taskService == nil {
		return nil, errors.New("task service is required")
	}
	rt, err := scheduler.NewRuntime(s.SchedulerSource, time.Local, 0)
	if err != nil {
		return nil, err
	}
	if err := rt.SetClockSource(taskService.SchedulerClock); err != nil {
		return nil, err
	}
	if err := rt.SetDispatcher(s.dispatchSync); err != nil {
		return nil, err
	}
	s.runtime = rt
	return rt, nil
}

func (s *Service) dispatchSync(ctx context.Context, entry scheduler.Entry) (scheduler.DispatchResult, error) {
	request := operations.Request{Principal: "scheduler"}
	submission, err := s.SubmitSync(ctx, request, entry.TaskID, entry.NextReal)
	if err != nil {
		code, state := "sync_unavailable", "failed"
		switch {
		case errors.Is(err, ErrInvalid), errors.Is(err, operations.ErrNotFound), errors.Is(err, operations.ErrStale):
			code, state = "subscription_changed", "skipped"
		case errors.Is(err, ErrActive):
			code, state = "already_syncing", "skipped"
		case errors.Is(err, jobs.ErrQueue), errors.Is(err, operations.ErrCapacity):
			code, state = "queue_full", "skipped"
		case errors.Is(err, jobs.ErrClosed):
			code, state = "service_closing", "skipped"
		case errors.Is(err, operations.ErrCorrupt):
			code, state = "maintenance_required", "failed"
		}
		return scheduler.DispatchResult{State: state, Code: code}, nil
	}
	s.advanceNextRun(ctx, entry)
	return scheduler.DispatchResult{State: "accepted", OperationID: submission.Operation.ID}, nil
}

// advanceNextRun records the anticipated next trigger time for the UI.
func (s *Service) advanceNextRun(ctx context.Context, entry scheduler.Entry) {
	if s.tasks == nil {
		return
	}
	clock, err := s.tasks.SchedulerClock(ctx)
	if err != nil {
		return
	}
	next, err := scheduler.Next(entry.Cron, entry.NextVirtual, clock.Location)
	if err != nil {
		return
	}
	nextReal := next.Add(-clock.Offset).UTC().Format(time.RFC3339Nano)
	_, _ = s.db.DB.ExecContext(ctx, "UPDATE subscriptions SET next_run_at=? WHERE id=?", nextReal, entry.TaskID)
}
