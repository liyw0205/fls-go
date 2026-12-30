package runner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"fls-go/internal/operations"
)

var ErrScheduleChanged = errors.New("scheduled task is disabled or its cron has changed")

type Scheduled struct {
	Cron    string    `json:"cron"`
	At      time.Time `json:"scheduled_at"`
	Virtual time.Time `json:"scheduled_virtual_at"`
}

// Only the internal scheduler calls this entrypoint; no HTTP route accepts
// a caller-selected source, deadline or administrator identity.
func (s *Service) SubmitCron(ctx context.Context, taskID string, revision int64, fire Scheduled) (Submission, error) {
	if fire.At.IsZero() || fire.Virtual.IsZero() || fire.Cron == "" || strings.TrimSpace(fire.Cron) != fire.Cron || fire.At.Nanosecond() != 0 || fire.Virtual.Nanosecond() != 0 {
		return Submission{}, ErrInvalid
	}
	digest := sha256.Sum256([]byte("cron\x00" + taskID + "\x00" + fire.At.UTC().Format(time.RFC3339Nano)))
	key := hex.EncodeToString(digest[:16])
	return s.submit(ctx, operations.Request{Principal: "admin", RequestID: key, Key: key}, taskID, revision, &fire, "")
}

func (s *Service) scheduledReplay(ctx context.Context, tx *sql.Tx, principal, taskID string, at time.Time) (Submission, bool, error) {
	var id, operation string
	err := tx.QueryRowContext(ctx, `SELECT run_id,operation_id FROM run_schedules JOIN run_submissions USING(run_id) WHERE task_id=? AND scheduled_at=? AND principal=?`, taskID, at.UTC().Format(time.RFC3339Nano), principal).Scan(&id, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return Submission{}, false, nil
	}
	if err != nil {
		return Submission{}, false, err
	}
	run, err := s.loadRun(ctx, tx, principal, id)
	if err != nil {
		return Submission{}, false, err
	}
	receipt, err := s.ops.GetTx(ctx, tx, principal, operation)
	if err == nil && (run.Source != "cron" || run.ScheduledAt == nil || !run.ScheduledAt.Equal(at) || receipt.Kind != "tasks.cron" || receipt.ResourceID == nil || *receipt.ResourceID != id) {
		return Submission{}, false, operations.ErrCorrupt
	}
	return Submission{Operation: receipt, Run: run}, true, err
}

// SubmitWebhook fires a run for a webhook token hit. Each call must carry a
// fresh unique key; the run follows the normal manual submission lifecycle and
// inherits queue, capacity, timeout and notification behaviour unchanged.
func (s *Service) SubmitWebhook(ctx context.Context, taskID string, revision int64, key string) (Submission, error) {
	if len(key) != 32 {
		return Submission{}, ErrInvalid
	}
	return s.submit(ctx, operations.Request{Principal: "admin", RequestID: key, Key: key}, taskID, revision, nil, "")
}
