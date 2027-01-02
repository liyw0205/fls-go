package runner

import (
	"context"
	"time"

	"fls-go/internal/operations"
)

// Queue mutations run under s.mu. A queued claim owns its task, but does not
// create a worker, output descriptor or process until its start commits.
func (s *Service) removeQueued(active *activeRun) {
	for i, candidate := range s.queue {
		if candidate == active {
			copy(s.queue[i:], s.queue[i+1:])
			s.queue[len(s.queue)-1] = nil
			s.queue = s.queue[:len(s.queue)-1]
			active.queued = false
			return
		}
	}
}

func (s *Service) cancelQueued(active *activeRun) {
	defer s.wg.Done()
	defer close(active.workerDone)
	ended := time.Now().UTC()
	result := Result{Status: "stopped", Code: "stop_requested_while_queued", EndedAt: &ended, TreeReleased: true, LogReleased: true}
	if err := s.finish(active, result); err != nil {
		s.persistFault(active, err)
	}
}

func (s *Service) dispatchQueued() error {
	if s.closing || s.fault != nil || len(s.queue) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var occupied int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM runs WHERE slot_released=0 AND status NOT IN ('queued','retry_wait')").Scan(&occupied); err != nil {
		return err
	}
	count := min(s.maxActive-occupied-s.extraSlots, len(s.queue))
	if count <= 0 {
		return nil
	}
	for _, active := range s.queue[:count] {
		status := initialStatus(active.run.DelaySeconds)
		updated, err := tx.ExecContext(ctx, "UPDATE runs SET status=? WHERE id=? AND status='queued' AND stop_requested=0 AND slot_released=0", status, active.run.ID)
		if err != nil {
			return err
		}
		if changed, err := updated.RowsAffected(); err != nil || changed != 1 {
			return operations.ErrCorrupt
		}
		run := active.run
		run.Status = status
		receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
		if err != nil {
			return err
		}
		if _, err := s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "accepted", Phase: "dequeue", Result: runResult(run)}); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for i := 0; i < count; i++ {
		active := s.queue[0]
		s.removeQueued(active)
		active.run.Status = initialStatus(active.run.DelaySeconds)
		s.reserveAccounts(active, occupied+count-1)
		go s.execute(active)
	}
	return nil
}
