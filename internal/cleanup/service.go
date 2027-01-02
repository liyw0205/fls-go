// Package cleanup deletes expired run history, terminal background jobs and
// their unreferenced log files on a retention schedule.
//
// Deletion boundary:
//   - runs: only status in (success, failed, timeout, stopped, start_failed) with
//     slot_released = 1 and no legacy_run_owners row. Legacy-imported runs,
//     unknown runs and unreleased runs are never deleted.
//   - jobs: only status in (succeeded, failed, cancelled, partial).
//   - per-run / per-job execution details (run_submissions, run_schedules,
//     run_notification_policies, job_submissions, proxy_checks, preflights,
//     restores, deliveries, notification_events, legacy backups rows) are removed
//     together with their run/job. A run whose notification event still points to
//     a kept (or pending) notification job is kept so notifications stay intact.
//   - operations receipts and their operation_events / operation_requests are
//     intentionally NEVER deleted: they power idempotent replay and unknown-result
//     reconciliation. A separate opt-in policy archives unreferenced successes
//     in place. Task definitions (tasks) are never deleted either.
//   - logs rows and their on-disk files are removed only when older than cutoff,
//     non-legacy, unreferenced by active runs/jobs, and pass logmanage's file
//     identity checks.
package cleanup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrInvalid  = errors.New("invalid cleanup settings")
	ErrStale    = errors.New("cleanup settings revision changed")
	ErrDisabled = errors.New("cleanup retention is disabled")
)

const (
	maxDays     = 3650
	batchSize   = 100
	pullSize    = 1000
	logsPerPass = 200
)

type Settings struct {
	HistoryDays int                 `json:"history_days"`
	ReceiptDays int                 `json:"receipt_days"`
	Capacity    operations.Capacity `json:"capacity"`
	Revision    int64               `json:"revision"`
	LastResult  *RunSummary         `json:"last_result"`
	UpdatedAt   string              `json:"updated_at"`
}

type RunSummary struct {
	At               string `json:"at"`
	RunsDeleted      int64  `json:"runs_deleted"`
	JobsDeleted      int64  `json:"jobs_deleted"`
	LogsDeleted      int64  `json:"logs_deleted"`
	ReceiptsArchived int64  `json:"receipts_archived"`
	DurationMS       int64  `json:"duration_ms"`
}

type Service struct {
	database  *store.Store
	logs      *logmanage.Service
	now       func() time.Time
	mu        sync.Mutex
	lifecycle sync.Mutex
	cancel    context.CancelFunc
	started   bool
}

func New(db *store.Store, logs *logmanage.Service) *Service {
	return &Service{database: db, logs: logs, now: time.Now}
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) Get(ctx context.Context) (Settings, error) {
	var result Settings
	capacity, err := operations.ReadCapacity(ctx, s.database.DB)
	if err != nil {
		return Settings{}, err
	}
	result.Capacity = capacity
	var last string
	err = s.database.DB.QueryRowContext(ctx, `SELECT history_days,receipt_days,last_result_json,revision,updated_at FROM cleanup_settings WHERE id=1`).
		Scan(&result.HistoryDays, &result.ReceiptDays, &last, &result.Revision, &result.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return Settings{}, err
	}
	if last != "" && last != "{}" {
		var summary RunSummary
		if err := json.Unmarshal([]byte(last), &summary); err != nil {
			return Settings{}, err
		}
		if summary.At != "" {
			result.LastResult = &summary
		}
	}
	return result, nil
}

func (s *Service) Save(ctx context.Context, days int, revision int64) (Settings, error) {
	return s.SaveRetention(ctx, days, nil, revision)
}

// SaveRetention preserves the receipt policy for clients that only know history_days.
func (s *Service) SaveRetention(ctx context.Context, days int, receiptDays *int, revision int64) (Settings, error) {
	if days < 0 || days > maxDays || revision < 0 || revision > 1<<62 || receiptDays != nil && (*receiptDays < 0 || *receiptDays > maxDays) {
		return Settings{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()

	var current int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM cleanup_settings WHERE id=1`).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Settings{}, err
	}
	if revision != current && !(current == 0 && revision == 1) {
		return Settings{}, ErrStale
	}
	now := s.currentTime().UTC().Format(time.RFC3339Nano)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO cleanup_settings(id,history_days,receipt_days,revision,updated_at) VALUES(1,?,coalesce(?,0),1,?)`, days, receiptDays, now)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE cleanup_settings SET history_days=?,receipt_days=coalesce(?,receipt_days),revision=revision+1,updated_at=? WHERE id=1`, days, receiptDays, now)
	}
	if err != nil {
		return Settings{}, err
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, err
	}
	return s.Get(ctx)
}

func (s *Service) RunNow(ctx context.Context) (RunSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, err := s.Get(ctx)
	if err != nil {
		return RunSummary{}, err
	}
	if settings.HistoryDays <= 0 && settings.ReceiptDays <= 0 {
		return RunSummary{}, ErrDisabled
	}
	return s.run(ctx, settings.HistoryDays, settings.ReceiptDays)
}

func (s *Service) Start(ctx context.Context) {
	s.lifecycle.Lock()
	if s.started {
		s.lifecycle.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.started = true
	s.lifecycle.Unlock()

	go func() {
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-timer.C:
			}
			if _, err := s.RunNow(runCtx); err != nil && !errors.Is(err, ErrDisabled) && runCtx.Err() == nil {
				slog.Warn("history cleanup run failed", "error", err)
			}
			timer.Reset(time.Hour)
		}
	}()
}

func (s *Service) run(ctx context.Context, days, receiptDays int) (RunSummary, error) {
	started := s.currentTime().UTC()
	cutoff := started.AddDate(0, 0, -days).UTC().Format(time.RFC3339Nano)
	var totalRuns, totalJobs, totalLogs int64
	var runErr error
	for days > 0 {
		runs, jobs, err := s.cleanBatch(ctx, cutoff)
		totalRuns += runs
		totalJobs += jobs
		if err != nil {
			runErr = err
			break
		}
		if runs == 0 && jobs == 0 {
			break
		}
	}
	if days > 0 && s.logs != nil {
		for {
			n, err := s.cleanLogs(ctx, cutoff)
			totalLogs += n
			if err != nil {
				if runErr == nil {
					runErr = err
				}
				break
			}
			if n == 0 {
				break
			}
		}
	}

	var archived int64
	if receiptDays > 0 {
		var err error
		archived, err = operations.ArchiveExpired(ctx, s.database.DB, started.AddDate(0, 0, -receiptDays), started)
		runErr = errors.Join(runErr, err)
	}
	summary := RunSummary{
		At:               started.UTC().Format(time.RFC3339Nano),
		RunsDeleted:      totalRuns,
		JobsDeleted:      totalJobs,
		LogsDeleted:      totalLogs,
		ReceiptsArchived: archived,
		DurationMS:       time.Since(started).Milliseconds(),
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return summary, err
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err = s.database.DB.ExecContext(saveCtx, `INSERT INTO cleanup_settings(id,history_days,last_result_json,revision,updated_at) VALUES(1,?,?,0,?)
	ON CONFLICT(id) DO UPDATE SET last_result_json=excluded.last_result_json,updated_at=excluded.updated_at`, days, string(raw), s.currentTime().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return summary, err
	}
	return summary, runErr
}

// cleanBatch deletes up to batchSize expired runs and jobs plus their detail rows
// in one short transaction. Triggers that intentionally protect submission
// identities from manual deletion are suspended only for the duration of this
// transaction and recreated from sqlite_master SQL before commit.
func (s *Service) cleanBatch(ctx context.Context, cutoff string) (int64, int64, error) {
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	names := []string{
		"run_submissions_no_delete",
		"run_schedules_no_delete",
		"run_notification_policy_no_delete",
		"job_submissions_no_delete",
		"notification_event_no_delete",
		"submitted_run_retry_snapshot",
		"submitted_run_retry_link",
	}
	marks, args := placeholders(len(names))
	for i, name := range names {
		args[i] = name
	}
	rows, err := tx.QueryContext(ctx, `SELECT name,sql FROM sqlite_master WHERE type='trigger' AND name IN (`+marks+`)`, args...)
	if err != nil {
		return 0, 0, err
	}
	type triggerDef struct{ name, sql string }
	var triggers []triggerDef
	for rows.Next() {
		var def triggerDef
		if err := rows.Scan(&def.name, &def.sql); err != nil {
			rows.Close()
			return 0, 0, err
		}
		triggers = append(triggers, def)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, 0, err
	}
	for _, def := range triggers {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER "`+def.name+`"`); err != nil {
			return 0, 0, err
		}
	}

	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS clean_batch_runs(id TEXT PRIMARY KEY)`); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS clean_batch_jobs(id TEXT PRIMARY KEY)`); err != nil {
		return 0, 0, err
	}
	exec := func(query string, params ...any) (sql.Result, error) {
		return tx.ExecContext(ctx, query, params...)
	}
	for _, q := range []string{`DELETE FROM clean_batch_runs`, `DELETE FROM clean_batch_jobs`} {
		if _, err := exec(q); err != nil {
			return 0, 0, err
		}
	}

	if _, err := exec(`INSERT INTO clean_batch_runs
SELECT r.id FROM runs r
WHERE julianday(r.created_at)<=julianday(?)
  AND r.status IN ('success','failed','timeout','stopped','start_failed')
  AND r.slot_released=1
  AND NOT EXISTS(SELECT 1 FROM legacy_run_owners lo WHERE lo.run_id=r.id)
ORDER BY r.created_at,r.id LIMIT ?`, cutoff, pullSize); err != nil {
		return 0, 0, err
	}
	if _, err := exec(`INSERT INTO clean_batch_jobs
SELECT j.id FROM jobs j
WHERE julianday(j.created_at)<=julianday(?)
  AND j.status IN ('succeeded','failed','cancelled','partial')
ORDER BY j.created_at,j.id LIMIT ?`, cutoff, pullSize); err != nil {
		return 0, 0, err
	}

	// Runs and notification_events reference each other; prune pairs until only
	// combinations that can be removed together remain.
	for range 100 {
		var before int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM clean_batch_runs)+(SELECT count(*) FROM clean_batch_jobs)`).Scan(&before); err != nil {
			return 0, 0, err
		}
		if _, err := exec(`DELETE FROM clean_batch_runs WHERE id IN (
SELECT e.run_id FROM notification_events e WHERE e.run_id IN (SELECT id FROM clean_batch_runs)
AND (e.job_id IS NULL OR e.job_id NOT IN (SELECT id FROM clean_batch_jobs)))`); err != nil {
			return 0, 0, err
		}
		if _, err := exec(`DELETE FROM clean_batch_jobs WHERE id IN (
SELECT e.job_id FROM notification_events e WHERE e.job_id IN (SELECT id FROM clean_batch_jobs)
AND e.run_id IS NOT NULL AND e.run_id NOT IN (SELECT id FROM clean_batch_runs))`); err != nil {
			return 0, 0, err
		}
		// Old system notification events (run_id IS NULL) expire with their job.
		if _, err := exec(`DELETE FROM clean_batch_jobs WHERE id IN (
SELECT e.job_id FROM notification_events e WHERE e.job_id IN (SELECT id FROM clean_batch_jobs)
AND e.run_id IS NULL AND julianday(e.created_at)>julianday(?))`, cutoff); err != nil {
			return 0, 0, err
		}
		var after int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM clean_batch_runs)+(SELECT count(*) FROM clean_batch_jobs)`).Scan(&after); err != nil {
			return 0, 0, err
		}
		if after == before {
			break
		}
	}

	if _, err := exec(`DELETE FROM clean_batch_runs WHERE id NOT IN (SELECT id FROM clean_batch_runs ORDER BY id LIMIT ?)`, batchSize); err != nil {
		return 0, 0, err
	}
	if _, err := exec(`DELETE FROM clean_batch_jobs WHERE id NOT IN (SELECT id FROM clean_batch_jobs ORDER BY id LIMIT ?)`, batchSize); err != nil {
		return 0, 0, err
	}

	statements := []string{
		`UPDATE runs SET retry_of=NULL WHERE retry_of IN (SELECT id FROM clean_batch_runs)`,
		`UPDATE runs SET retry_run_id=NULL WHERE retry_run_id IN (SELECT id FROM clean_batch_runs)`,
		`DELETE FROM run_submissions WHERE run_id IN (SELECT id FROM clean_batch_runs)`,
		`DELETE FROM run_schedules WHERE run_id IN (SELECT id FROM clean_batch_runs)`,
		`DELETE FROM run_notification_policies WHERE run_id IN (SELECT id FROM clean_batch_runs)`,
		`UPDATE deliveries SET retry_of=NULL WHERE retry_of IN (SELECT id FROM deliveries WHERE job_id IN (SELECT id FROM clean_batch_jobs))`,
		`DELETE FROM deliveries WHERE job_id IN (SELECT id FROM clean_batch_jobs)`,
		`DELETE FROM notification_events WHERE run_id IN (SELECT id FROM clean_batch_runs) OR job_id IN (SELECT id FROM clean_batch_jobs)`,
		`UPDATE proxy_checks SET retry_of=NULL WHERE retry_of IN (SELECT id FROM proxy_checks WHERE job_id IN (SELECT id FROM clean_batch_jobs))`,
		`DELETE FROM proxy_checks WHERE job_id IN (SELECT id FROM clean_batch_jobs)`,
		`DELETE FROM restores WHERE job_id IN (SELECT id FROM clean_batch_jobs) OR preflight_id IN (SELECT id FROM preflights WHERE job_id IN (SELECT id FROM clean_batch_jobs))`,
		`DELETE FROM preflights WHERE job_id IN (SELECT id FROM clean_batch_jobs)`,
		`DELETE FROM backups WHERE job_id IN (SELECT id FROM clean_batch_jobs)`,
		`DELETE FROM job_submissions WHERE job_id IN (SELECT id FROM clean_batch_jobs)`,
		`UPDATE jobs SET retry_of=NULL WHERE retry_of IN (SELECT id FROM clean_batch_jobs)`,
	}
	for _, statement := range statements {
		if _, err := exec(statement); err != nil {
			return 0, 0, err
		}
	}

	runsRes, err := exec(`DELETE FROM runs WHERE id IN (SELECT id FROM clean_batch_runs)`)
	if err != nil {
		return 0, 0, err
	}
	jobsRes, err := exec(`DELETE FROM jobs WHERE id IN (SELECT id FROM clean_batch_jobs)`)
	if err != nil {
		return 0, 0, err
	}
	runsDeleted, err := runsRes.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	jobsDeleted, err := jobsRes.RowsAffected()
	if err != nil {
		return 0, 0, err
	}

	for _, def := range triggers {
		if _, err := tx.ExecContext(ctx, def.sql); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return runsDeleted, jobsDeleted, nil
}

func (s *Service) cleanLogs(ctx context.Context, cutoff string) (int64, error) {
	rows, err := s.database.DB.QueryContext(ctx, `SELECT l.id FROM logs l
WHERE julianday(l.created_at)<=julianday(?)
  AND l.source!='legacy'
  AND NOT EXISTS(SELECT 1 FROM legacy_log_files lf WHERE lf.log_id=l.id)
  AND NOT EXISTS(SELECT 1 FROM legacy_run_logs lr WHERE lr.log_id=l.id)
  AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.log_id=l.id)
  AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.log_id=l.id)
ORDER BY l.created_at,l.id LIMIT ?`, cutoff, logsPerPass)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	cutoffTime, err := time.Parse(time.RFC3339Nano, cutoff)
	if err != nil {
		return 0, err
	}
	var deleted int64
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		ok, err := s.logs.DeleteExpired(ctx, id, cutoffTime)
		if err != nil {
			return deleted, err
		}
		if ok {
			deleted++
		}
	}
	return deleted, nil
}

func placeholders(n int) (string, []any) {
	marks := make([]byte, 0, 2*n)
	args := make([]any, n)
	for i := 0; i < n; i++ {
		if i > 0 {
			marks = append(marks, ',')
		}
		marks = append(marks, '?')
	}
	return string(marks), args
}
