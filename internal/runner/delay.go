package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"math/big"
	"time"

	"fls-go/internal/operations"
)

func randomDelay(max int) (int, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return 0, err
	}
	return int(value.Int64()) + 1, nil
}

func (s *Service) delayPolicy(ctx context.Context, tx *sql.Tx, raw string) (int, error) {
	var policy struct {
		Mode    string `json:"mode"`
		Seconds *int   `json:"seconds"`
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	if operations.ValidateObject([]byte(raw)) != nil || decoder.Decode(&policy) != nil || policy.Seconds == nil || *policy.Seconds < 0 || *policy.Seconds > 120 {
		return 0, operations.ErrCorrupt
	}
	max := *policy.Seconds
	switch policy.Mode {
	case "none":
		return 0, nil
	case "custom":
	case "default":
		var raw string
		if err := tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
			return 0, err
		}
		var settings map[string]json.RawMessage
		if operations.ValidateObject([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &settings) != nil {
			return 0, operations.ErrCorrupt
		}
		max = 0
		if value, exists := settings["random_delay_seconds"]; exists {
			var seconds *int
			if json.Unmarshal(value, &seconds) != nil || seconds == nil || *seconds < 0 || *seconds > 120 {
				return 0, operations.ErrCorrupt
			}
			max = *seconds
		}
	default:
		return 0, operations.ErrCorrupt
	}
	if max == 0 {
		return 0, nil
	}
	return s.pickDelay(max)
}

func initialStatus(delay *int) string {
	if delay != nil && *delay > 0 {
		return "delaying"
	}
	return "starting"
}

// Called under s.mu, including before the worker begins observing the timer.
func (s *Service) cancelDelay(active *activeRun) {
	select {
	case <-active.cancel:
	default:
		close(active.cancel)
	}
}

func (s *Service) waitDelay(active *activeRun) (bool, error) {
	if active.run.DelaySeconds != nil && *active.run.DelaySeconds > 0 {
		timer := time.NewTimer(time.Duration(*active.run.DelaySeconds) * time.Second)
		select {
		case <-timer.C:
		case <-active.cancel:
		}
		timer.Stop()
	}
	s.mu.Lock()
	if active.externallyCompleted {
		s.mu.Unlock()
		return false, nil
	}
	if active.run.DelaySeconds != nil && *active.run.DelaySeconds > 0 && (s.closing || active.stopRequested) {
		code := active.cancelCode
		if code == "" {
			code = "stop_requested_while_delaying"
		}
		s.mu.Unlock()
		ended := time.Now().UTC()
		return false, s.finish(active, Result{Status: "stopped", Code: code, EndedAt: &ended, TreeReleased: true, LogReleased: true})
	}
	active.preparing = true
	if active.run.Status != "delaying" {
		s.mu.Unlock()
		return true, nil
	}
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	updated, err := tx.ExecContext(ctx, "UPDATE runs SET status='starting' WHERE id=? AND status='delaying' AND slot_released=0 AND stop_requested=0", active.run.ID)
	if err != nil {
		return false, err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return false, operations.ErrCorrupt
	}
	run, err := s.loadRun(ctx, tx, active.principal, active.run.ID)
	if err != nil {
		return false, err
	}
	receipt, err := s.ops.GetTx(ctx, tx, active.principal, active.operationID)
	if err != nil {
		return false, err
	}
	if _, err := s.ops.AdvanceTx(ctx, tx, active.principal, active.operationID, receipt.Version, operations.Change{State: "accepted", Phase: "delay_complete", Result: runResult(run)}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	active.run.Status = "starting"
	return true, nil
}
