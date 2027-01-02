package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
)

func (s *Service) execute(active *activeRun) {
	defer s.wg.Done()
	defer close(active.workerDone)
	proceed, err := s.waitDelay(active)
	if err != nil {
		s.mu.Lock()
		active.released = true
		s.mu.Unlock()
		s.persistFault(active, err)
		return
	}
	if !proceed {
		return
	}
	file, err := s.logs.OpenFile(active.logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		s.failBeforeStart(active, nil, "log_create_failed")
		return
	}
	identity, err := LogIdentity(file)
	if err != nil {
		s.failBeforeStart(active, file, "log_identity_failed")
		return
	}
	command, err := s.builder.BuildWithEnvironment(active.run.Command, active.enabledTypes, active.env)
	if err != nil {
		code := "command_build_failed"
		var diagnostic *BuildError
		if errors.As(err, &diagnostic) {
			code = diagnostic.Code
		}
		fmt.Fprintln(file, "[fls-go] "+code)
		if err := s.beginExecution(active, identity); err != nil {
			closeOutput(file)
			s.mu.Lock()
			active.released = true
			s.mu.Unlock()
			s.persistFault(active, err)
			return
		}
		s.failBeforeStart(active, file, code)
		return
	}
	if err := s.beginExecution(active, identity); err != nil {
		closeOutput(file)
		s.mu.Lock()
		active.released = true
		s.mu.Unlock()
		s.persistFault(active, err)
		return
	}
	s.mu.Lock()
	if s.closing || active.stopRequested {
		code := "cancelled_before_start"
		if active.stopRequested {
			code = "stop_requested_before_start"
		}
		if active.cancelCode != "" {
			code = active.cancelCode
		}
		s.mu.Unlock()
		s.failBeforeStart(active, file, code)
		return
	}
	var execution *Execution
	if active.accounts != nil {
		started := time.Now()
		process, startErr := startAccountProcess(command, active.env, file, active.accounts.secrets(0))
		if startErr != nil {
			s.mu.Unlock()
			s.failBeforeStart(active, file, "process_start_failed")
			return
		}
		var managed managedProcess = process
		if active.accounts.task.Mode == "conc" && len(active.accounts.values) > 1 {
			managed = s.concurrentAccounts(active, process, file)
		}
		execution = trackExecution(managed, started, file)
	} else {
		execution = StartExecution(command, active.env, file)
	}
	active.execution = execution
	s.mu.Unlock()
	if execution.PID() > 0 {
		if err := s.markRunning(active); err != nil {
			s.failExecution(active, err)
			return
		}
	}
	result, err := s.waitExecution(active)
	if err != nil {
		s.failExecution(active, err)
		return
	}
	if err := s.finish(active, result); err != nil {
		s.persistFault(active, err)
	}
}

func (s *Service) failExecution(active *activeRun, err error) {
	s.persistFault(active, err)
	active.execution.Terminate()
	result, _ := active.execution.Wait(context.Background())
	s.mu.Lock()
	active.released = result.TreeReleased
	s.mu.Unlock()
}

func (s *Service) beginExecution(active *activeRun, identity string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE logs SET file_identity_json=?,updated_at=? WHERE id=?", identity, time.Now().UTC().Format(time.RFC3339Nano), *active.run.LogID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return operations.ErrCorrupt
	}
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return err
	}
	if _, err = s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "running", Phase: "start", Result: runResult(active.run)}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) markRunning(active *activeRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := active.execution.StartedAt()
	if now == nil {
		return operations.ErrCorrupt
	}
	identity, _ := json.Marshal(map[string]any{"pid": active.execution.PID(), "session": s.session})
	result, err := tx.ExecContext(ctx, "UPDATE runs SET status='running',start_at=?,process_identity_json=?,stop_requested=stop_requested OR ? WHERE id=? AND status='starting' AND slot_released=0", now.Format(time.RFC3339Nano), string(identity), active.stopRequested, active.run.ID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return operations.ErrCorrupt
	}
	if active.run.TaskID != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET run_count=run_count+1,last_run_at=? WHERE id=?", now.Format(time.RFC3339Nano), *active.run.TaskID); err != nil {
			return err
		}
	}
	run, err := s.loadRun(ctx, tx, active.principal, active.run.ID)
	if err != nil {
		return err
	}
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return err
	}
	if _, err = s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "running", Phase: "execute", Result: runResult(run)}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) failBeforeStart(active *activeRun, file *os.File, code string) {
	logErr := closeOutput(file)
	ended := time.Now().UTC()
	result := Result{Status: "start_failed", TreeReleased: true, LogReleased: logErr == nil, EndedAt: &ended, Code: code}
	if err := s.finish(active, result); err != nil {
		s.persistFault(active, err)
	}
}

func (s *Service) finish(active *activeRun, result Result) error {
	log := ""
	if result.LogReleased {
		log = s.notificationLog(active)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	active.released = result.TreeReleased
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
	run.Status, run.StartedAt, run.EndedAt, run.DurationSeconds, run.ReturnCode, run.Message = result.Status, result.StartedAt, result.EndedAt, result.DurationSeconds, result.ReturnCode, result.Code
	run.StopRequested = run.StopRequested || active.stopRequested
	if run.StopReason == "" {
		run.StopReason = active.stopReason
	}
	run.SlotReleased = result.TreeReleased && result.LogReleased
	if !run.SlotReleased {
		run.Status = "unknown"
	}
	state := "failed"
	if run.Status == "success" {
		state = "succeeded"
	}
	if run.Status == "stopped" {
		state = "cancelled"
	}
	if run.Status == "unknown" {
		state = "unknown"
	}
	stopped := active.stopSignalSent && run.SlotReleased && result.ReturnCode != nil && result.Status != "unknown"
	if stopped && run.Status != "start_failed" {
		reason := active.stopReason
		if reason == "" {
			reason = "service_shutdown"
		}
		run.Status, run.Message, state = "stopped", reason, "cancelled"
		if reason == "task_timeout" {
			run.Status, state = "timeout", "failed"
		}
	}
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return err
	}
	// Failed attempts require a running transition; queued cancellation does not.
	if receipt.State == "accepted" && state == "failed" {
		receipt, err = s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "running", Phase: "start"})
		if err != nil {
			return err
		}
	}
	updated, err := tx.ExecContext(ctx, "UPDATE runs SET status=?,start_at=?,end_at=?,duration_seconds=?,return_code=?,message=?,stop_requested=?,stop_reason=?,slot_released=? WHERE id=? AND slot_released=0", run.Status, timeValue(run.StartedAt), timeValue(run.EndedAt), run.DurationSeconds, run.ReturnCode, run.Message, run.StopRequested, run.StopReason, run.SlotReleased, run.ID)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return operations.ErrCorrupt
	}
	var next *activeRun
	if receipt.State != "unknown" {
		next, err = s.scheduleRetryTx(ctx, tx, active, &run)
		if err != nil {
			return err
		}
	}
	if run.SlotReleased && next == nil {
		if err := s.notifyRunTx(ctx, tx, active.principal, run, log); err != nil {
			return err
		}
	}
	change := operations.Change{State: state, Phase: "complete", Code: run.Message, Result: runResult(run)}
	if receipt.State == "unknown" && run.SlotReleased && state != "unknown" {
		change.Phase = "reconcile"
		_, err = s.ops.ReconcileTx(ctx, tx, active.principal, active.operationID, receipt.Version, change)
	} else {
		_, err = s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, change)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if run.SlotReleased {
		delete(s.active, active.run.ID)
		s.releaseAccounts(active)
	}
	if next != nil {
		s.active[next.run.ID] = next
		s.wg.Add(1)
		go s.awaitRetry(next)
	}
	if !run.SlotReleased {
		s.releaseFaults[run.ID] = true
	} else {
		delete(s.releaseFaults, run.ID)
	}
	s.refreshFault()
	if err := s.dispatchQueued(); err != nil {
		if s.persistentFault == nil {
			s.persistentFault = err
		}
		s.refreshFault()
	}
	return nil
}

func timeValue(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// Close stops admission before touching live handles. It never resolves old
// unknown records by PID, and a timed-out observation does not release roots.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.closing {
		s.closing = true
		go func() { s.wg.Wait(); close(s.done) }()
	}
	var ids []string
	var stopErr error
	for _, active := range s.active {
		active.stopRequested = true
		s.cancelDelay(active)
		if active.stopReason == "" {
			active.stopReason = "service_shutdown"
		}
		ids = append(ids, active.run.ID)
		if active.queued {
			s.removeQueued(active)
			go s.cancelQueued(active)
		} else if active.execution != nil && (!active.stopSignalSent || active.execution.StopRetryAvailable()) {
			err := active.execution.Interrupt(5 * time.Second)
			active.stopSignalSent = active.stopSignalSent || err == nil
			if !errors.Is(err, platform.ErrProcessGone) {
				stopErr = errors.Join(stopErr, err)
			}
		}
	}
	s.mu.Unlock()
	// Claim IDs include workers not yet marked running. If this write fails,
	// completion still persists the in-memory intent with the final evidence.
	flagErr := s.flagShutdown(ctx, ids)
	select {
	case <-s.done:
		s.mu.Lock()
		fault := s.fault
		for _, active := range s.active {
			if !active.released {
				fault = errors.Join(fault, ErrBusy)
			}
		}
		s.mu.Unlock()
		if errors.Is(fault, ErrBusy) {
			return errors.Join(fault, flagErr, stopErr)
		}
		return errors.Join(fault, flagErr, stopErr, s.closeLogs())
	case <-ctx.Done():
		return errors.Join(ctx.Err(), flagErr, stopErr)
	}
}

func (s *Service) flagShutdown(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET stop_requested=1,stop_reason=CASE WHEN stop_reason='' THEN 'service_shutdown' ELSE stop_reason END WHERE id=? AND slot_released=0", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Wait retains the instance's ownership while a worker still holds a process
// or output descriptor. Failure to confirm release is not a successful close.
func (s *Service) Wait() {
	<-s.done
	for {
		s.mu.Lock()
		var pending []*activeRun
		for _, active := range s.active {
			if !active.released {
				pending = append(pending, active)
			}
		}
		s.mu.Unlock()
		if len(pending) == 0 {
			_ = s.closeLogs()
			return
		}
		for _, active := range pending {
			if active.execution == nil {
				continue
			}
			if err := s.recheckRelease(active); err != nil {
				s.persistFault(active, err)
			}
		}
		interval := s.recheckInterval
		if interval <= 0 {
			interval = time.Second
		}
		time.Sleep(interval)
	}
}

func (s *Service) closeLogs() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rootClosed {
		return nil
	}
	s.rootClosed = true
	return s.logs.Close()
}
