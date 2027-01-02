package runner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

func retryPolicy(raw string) (int, int, error) {
	var policy struct {
		Attempts *int `json:"attempts"`
		Interval *int `json:"interval_seconds"`
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	if operations.ValidateObject([]byte(raw)) != nil || decoder.Decode(&policy) != nil || policy.Attempts == nil || policy.Interval == nil || *policy.Attempts < 0 || *policy.Attempts > 5 || *policy.Interval < 5 || *policy.Interval > 3600 {
		return 0, 0, operations.ErrCorrupt
	}
	return *policy.Attempts, *policy.Interval, nil
}

// The failed attempt, its receipt and the next claim commit together. The new
// claim owns the task, not execution capacity; no timer exists before commit.
func (s *Service) scheduleRetryTx(ctx context.Context, tx *sql.Tx, active *activeRun, run *Run) (*activeRun, error) {
	if s.closing || s.fault != nil || active.recovering || active.retryCancelled || !run.SlotReleased || run.StopRequested && run.StopReason != "task_timeout" || run.TaskID == nil || run.RetryAttempt >= run.MaxRetries || run.RetryIntervalSeconds == nil || run.Status != "failed" && run.Status != "timeout" && run.Status != "start_failed" {
		return nil, nil
	}
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT enabled FROM tasks WHERE id=?", *run.TaskID).Scan(&enabled); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, nil
	}
	if run.TimeoutSeconds == nil || run.DelaySeconds == nil {
		return nil, operations.ErrCorrupt
	}
	if run.Status != "start_failed" && (run.StartedAt == nil || run.ReturnCode == nil) {
		return nil, nil
	}
	id, err := randomID("run_")
	if err != nil {
		return nil, err
	}
	logID, err := randomID("log_")
	if err != nil {
		return nil, err
	}
	key, err := randomID("")
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	parent := run.ID
	task := *run.TaskID
	interval := *run.RetryIntervalSeconds
	timeout, delay := *run.TimeoutSeconds, 0
	if active.delayLimit > 0 {
		delay, err = s.pickDelay(active.delayLimit)
		if err != nil {
			return nil, err
		}
	}
	next := Run{ID: id, TaskID: &task, TaskName: run.TaskName, Command: run.Command, Source: "retry", Status: "retry_wait", RetryAttempt: run.RetryAttempt + 1, MaxRetries: run.MaxRetries, RetryIntervalSeconds: &interval, RetryOf: &parent, TimeoutSeconds: &timeout, DelaySeconds: &delay, LogID: &logID, CreatedAt: now}
	options, _ := json.Marshal(map[string]string{"retry_of": parent})
	claim, err := s.ops.ClaimTx(ctx, tx, operations.Request{Principal: active.principal, RequestID: key, Key: key, Intent: operations.Intent{Kind: "tasks.retry", ResourceType: "run", ResourceID: id, Options: options}})
	if err != nil {
		return nil, err
	}
	if !claim.Owner {
		return nil, operations.ErrCorrupt
	}
	logPath := logID + ".log"
	if _, err := tx.ExecContext(ctx, "INSERT INTO logs(id,relative_path,source,resource_type,resource_id,created_at,updated_at) VALUES(?,?,'task','run',?,?,?)", logID, logPath, id, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO runs(id,task_id,task_name,command,source,status,retry_attempt,max_retries,retry_interval_seconds,retry_of,timeout_seconds,delay_seconds,log_id,created_at)
        VALUES(?,?,?,?,'retry','retry_wait',?,?,?,?,?,?,?,?)`, id, task, next.TaskName, next.Command, next.RetryAttempt, next.MaxRetries, interval, parent, timeout, delay, logID, now.Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO run_submissions VALUES(?,?,?)", active.principal, claim.Receipt.ID, id); err != nil {
		return nil, err
	}
	if s.notifications != nil {
		if err := s.notifications.CopyRunTx(ctx, tx, active.principal, parent, id); err != nil {
			return nil, err
		}
	}
	linked, err := tx.ExecContext(ctx, "UPDATE runs SET retry_run_id=? WHERE id=? AND retry_run_id IS NULL", id, parent)
	if err != nil {
		return nil, err
	}
	if count, err := linked.RowsAffected(); err != nil || count != 1 {
		return nil, operations.ErrCorrupt
	}
	if _, err := s.ops.AdvanceTx(ctx, tx, active.principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "accepted", Phase: "retry_wait", Result: runResult(next)}); err != nil {
		return nil, err
	}
	run.RetryRunID = &id
	env, err := s.withRunNotification(append([]string(nil), active.env...), active.principal, id)
	if err != nil {
		return nil, err
	}
	return &activeRun{run: next, principal: active.principal, operationID: claim.Receipt.ID, logPath: logPath, env: env, accounts: active.accounts, commandTimeout: active.commandTimeout, workerDone: make(chan struct{}), cancel: make(chan struct{}), delayLimit: active.delayLimit, enabledTypes: active.enabledTypes}, nil
}

func (s *Service) awaitRetry(active *activeRun) {
	transferred := false
	defer func() {
		if !transferred {
			s.wg.Done()
			close(active.workerDone)
		}
	}()
	wait := s.retryWait(*active.run.RetryIntervalSeconds)
	for {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-active.cancel:
		}
		timer.Stop()
		s.mu.Lock()
		// A cancelled/replaced timer can never claim a newer task execution.
		if s.active[active.run.ID] != active || active.externallyCompleted {
			s.mu.Unlock()
			return
		}
		if s.closing || active.stopRequested {
			s.mu.Unlock()
			ended := time.Now().UTC()
			if err := s.finish(active, Result{Status: "stopped", Code: "stop_requested_while_retry_wait", EndedAt: &ended, TreeReleased: true, LogReleased: true}); err != nil {
				s.persistFault(active, err)
			}
			return
		}
		status, err := s.promoteRetry(active)
		if err != nil && !errors.Is(err, ErrQueue) {
			active.released = true
		}
		s.mu.Unlock()
		if errors.Is(err, ErrQueue) {
			wait = 250 * time.Millisecond
			continue
		}
		if err != nil {
			s.persistFault(active, err)
			return
		}
		if status == "cancelled" {
			return
		}
		// Queue/execute now owns the existing lifecycle counter and barrier.
		transferred = true
		if status != "queued" {
			s.execute(active)
		}
		return
	}
}

// Called under s.mu, like manual admission and task mutations.
func (s *Service) promoteRetry(active *activeRun) (string, error) {
	if s.fault != nil {
		return "", operations.ErrCorrupt
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var enabled bool
	err = tx.QueryRowContext(ctx, "SELECT enabled FROM tasks WHERE id=?", *active.run.TaskID).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !enabled {
		reason := "task_disabled_before_start"
		if errors.Is(err, sql.ErrNoRows) {
			reason = "task_deleted_before_start"
		}
		finish, err := s.cancelPendingTx(ctx, tx, active, reason)
		if err != nil {
			return "", err
		}
		if err := tx.Commit(); err != nil {
			return "", err
		}
		if finish == nil {
			return "", operations.ErrCorrupt
		}
		finish()
		return "cancelled", nil
	}
	if err != nil {
		return "", err
	}
	var occupied int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM runs WHERE slot_released=0 AND status NOT IN ('queued','retry_wait')").Scan(&occupied); err != nil {
		return "", err
	}
	queued := occupied+s.extraSlots >= s.maxActive || len(s.queue) > 0
	if queued && len(s.queue) >= s.maxQueued {
		return "", ErrQueue
	}
	status := initialStatus(active.run.DelaySeconds)
	if queued {
		status = "queued"
	}
	updated, err := tx.ExecContext(ctx, "UPDATE runs SET status=? WHERE id=? AND status='retry_wait' AND stop_requested=0 AND slot_released=0", status, active.run.ID)
	if err != nil {
		return "", err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return "", operations.ErrCorrupt
	}
	run, err := s.loadRun(ctx, tx, active.principal, active.run.ID)
	if err != nil {
		return "", err
	}
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return "", err
	}
	if _, err := s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "accepted", Phase: "retry_ready", Result: runResult(run)}); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	active.run.Status, active.queued = status, queued
	if queued {
		s.queue = append(s.queue, active)
	} else {
		s.reserveAccounts(active, occupied)
	}
	return status, nil
}
