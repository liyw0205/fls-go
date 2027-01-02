package runner

import (
	"context"
	"database/sql"
	"time"

	"fls-go/internal/operations"
)

// Task writes and process starts share s.mu; no pending cancellation can race
// past a committed disable/delete. Failed/replayed task writes change no handle.
func (s *Service) WithTaskChange(apply func(func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error)) (operations.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var committed []func()
	cancel := func(ctx context.Context, tx *sql.Tx, id, reason string) error {
		for _, active := range s.active {
			if active.run.TaskID == nil || *active.run.TaskID != id || active.execution != nil || active.stopRequested {
				continue
			}
			finish, err := s.cancelPendingTx(ctx, tx, active, reason)
			if err != nil {
				return err
			}
			if finish != nil {
				committed = append(committed, finish)
			}
		}
		return nil
	}
	receipt, err := apply(cancel)
	if err != nil {
		return receipt, err
	}
	for _, finish := range committed {
		finish()
	}
	if len(committed) > 0 {
		if err := s.dispatchQueued(); err != nil && s.persistentFault == nil {
			s.persistentFault = err
			s.refreshFault()
		}
	}
	return receipt, nil
}

// WithFileChange serializes destructive script operations with task updates
// and process admission, so their last reference check stays authoritative.
func (s *Service) WithFileChange(apply func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return apply()
}

func (s *Service) cancelPendingTx(ctx context.Context, tx *sql.Tx, active *activeRun, reason string) (func(), error) {
	run, err := s.loadRun(ctx, tx, active.principal, active.run.ID)
	if err != nil {
		return nil, err
	}
	if run.SlotReleased || run.Status != "queued" && run.Status != "delaying" && run.Status != "starting" && run.Status != "retry_wait" {
		return nil, nil
	}
	run.StopRequested = true
	if run.StopReason == "" {
		run.StopReason = "stop_requested"
	}
	run.Message = reason
	state := "accepted"
	if !active.preparing {
		ended := time.Now().UTC()
		run.Status, run.SlotReleased, run.EndedAt = "stopped", true, &ended
		state = "cancelled"
	}
	updated, err := tx.ExecContext(ctx, "UPDATE runs SET status=?,stop_requested=1,stop_reason=?,message=?,slot_released=?,end_at=? WHERE id=? AND slot_released=0", run.Status, run.StopReason, run.Message, run.SlotReleased, timeValue(run.EndedAt), run.ID)
	if err != nil {
		return nil, err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return nil, operations.ErrCorrupt
	}
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return nil, err
	}
	if state == "accepted" {
		state = receipt.State
	}
	if _, err := s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: state, Phase: "task_cancel", Code: reason, Result: runResult(run)}); err != nil {
		return nil, err
	}
	if run.SlotReleased {
		if err := s.notifyRunTx(ctx, tx, active.principal, run, ""); err != nil {
			return nil, err
		}
	}
	return func() {
		active.stopRequested, active.stopReason, active.cancelCode = true, run.StopReason, reason
		s.cancelDelay(active)
		if run.SlotReleased {
			active.externallyCompleted, active.released = true, true
			s.releaseAccounts(active)
			if active.queued {
				s.removeQueued(active)
				s.wg.Done()
				close(active.workerDone)
			}
			delete(s.active, run.ID)
		}
	}, nil
}
