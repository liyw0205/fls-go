package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

const (
	defaultTimeoutSeconds int64 = 1800
	maxTimeoutSeconds     int64 = 9223372036
)

func (s *Service) timeoutPolicy(ctx context.Context, tx *sql.Tx) (int64, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
		return 0, err
	}
	if operations.ValidateObject([]byte(raw)) != nil {
		return 0, operations.ErrCorrupt
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return 0, operations.ErrCorrupt
	}
	value, exists := settings["task_timeout_seconds"]
	if !exists {
		return defaultTimeoutSeconds, nil
	}
	var seconds *int64
	if err := json.Unmarshal(value, &seconds); err != nil || seconds == nil || *seconds < 0 || *seconds > maxTimeoutSeconds {
		return 0, operations.ErrCorrupt
	}
	return *seconds, nil
}

func (s *Service) waitExecution(active *activeRun) (Result, error) {
	e := active.execution
	if e.PID() == 0 || active.run.TimeoutSeconds == nil || *active.run.TimeoutSeconds == 0 {
		result, _ := e.Wait(context.Background())
		return result, nil
	}
	// Preserve the process start's monotonic clock; queue/build time is excluded.
	deadline := e.started.Add(time.Duration(*active.run.TimeoutSeconds) * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	result, err := e.Wait(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		if err := s.requestTimeout(active); err != nil {
			return Result{}, err
		}
		result, _ = e.Wait(context.Background())
	}
	return result, nil
}

func (s *Service) requestTimeout(active *activeRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || active.stopRequested || active.execution.completed() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run, err := s.loadRun(ctx, tx, active.principal, active.run.ID)
	if err != nil {
		return err
	}
	if run.StopRequested || run.SlotReleased || run.Status != "running" {
		return nil
	}
	updated, err := tx.ExecContext(ctx, "UPDATE runs SET stop_requested=1,stop_reason='task_timeout',message='task_timeout_requested' WHERE id=? AND status='running' AND stop_requested=0 AND slot_released=0", run.ID)
	if err != nil {
		return err
	}
	if changed, err := updated.RowsAffected(); err != nil || changed != 1 {
		return operations.ErrCorrupt
	}
	run.StopRequested, run.StopReason, run.Message = true, "task_timeout", "task_timeout_requested"
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return err
	}
	if _, err := s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "running", Phase: "timeout", Code: "task_timeout_requested", Result: runResult(run)}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	active.stopRequested, active.stopReason = true, "task_timeout"
	active.stopSignalSent = active.execution.Interrupt(5*time.Second) == nil
	return nil
}
