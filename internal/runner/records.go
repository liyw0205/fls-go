package runner

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
)

const runColumns = `r.id,r.task_id,r.task_name,r.command,r.source,r.status,r.retry_attempt,r.max_retries,r.timeout_seconds,r.delay_seconds,r.retry_interval_seconds,r.retry_of,r.retry_run_id,r.scheduled_at,r.scheduled_virtual_at,r.start_at,r.end_at,r.duration_seconds,r.return_code,r.log_id,r.message,r.stop_requested,r.stop_reason,r.slot_released,r.created_at,s.legacy_source_id`

var runIDPattern = regexp.MustCompile(`^run_[a-f0-9]{32}$`)

func (s *Service) loadRun(ctx context.Context, tx *sql.Tx, principal, id string) (Run, error) {
	return scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+historyFrom+"s.principal=? AND r.id=?", principal, id))
}

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var run Run
	var task, log, start, end, retryOf, retryRun, scheduled, virtual sql.NullString
	var duration sql.NullFloat64
	var code, timeout, delay, interval sql.NullInt64
	var created string
	var legacy sql.NullString
	err := row.Scan(&run.ID, &task, &run.TaskName, &run.Command, &run.Source, &run.Status, &run.RetryAttempt, &run.MaxRetries, &timeout, &delay, &interval, &retryOf, &retryRun, &scheduled, &virtual, &start, &end, &duration, &code, &log, &run.Message, &run.StopRequested, &run.StopReason, &run.SlotReleased, &created, &legacy)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, operations.ErrNotFound
	}
	if err != nil {
		return Run{}, err
	}
	if task.Valid {
		run.TaskID = &task.String
	}
	if legacy.Valid {
		run.LegacySourceID = &legacy.String
	}
	if log.Valid {
		run.LogID = &log.String
	}
	if duration.Valid {
		run.DurationSeconds = &duration.Float64
	}
	if code.Valid {
		value := int(code.Int64)
		run.ReturnCode = &value
	}
	if timeout.Valid {
		run.TimeoutSeconds = &timeout.Int64
	}
	if delay.Valid {
		value := int(delay.Int64)
		run.DelaySeconds = &value
	}
	if interval.Valid {
		value := int(interval.Int64)
		run.RetryIntervalSeconds = &value
	}
	if retryOf.Valid {
		run.RetryOf = &retryOf.String
	}
	if retryRun.Valid {
		run.RetryRunID = &retryRun.String
	}
	for _, item := range []struct {
		raw sql.NullString
		dst **time.Time
	}{{scheduled, &run.ScheduledAt}, {virtual, &run.ScheduledVirtualAt}} {
		if item.raw.Valid {
			value, err := time.Parse(time.RFC3339Nano, item.raw.String)
			if err != nil {
				return Run{}, operations.ErrCorrupt
			}
			*item.dst = &value
		}
	}
	if start.Valid {
		value, err := time.Parse(time.RFC3339Nano, start.String)
		if err != nil {
			return Run{}, operations.ErrCorrupt
		}
		run.StartedAt = &value
	}
	if end.Valid {
		value, err := time.Parse(time.RFC3339Nano, end.String)
		if err != nil {
			return Run{}, operations.ErrCorrupt
		}
		run.EndedAt = &value
	}
	run.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Run{}, operations.ErrCorrupt
	}
	return run, nil
}

func (s *Service) Get(ctx context.Context, principal, id string) (Run, error) {
	if !validResource(principal) || !runIDPattern.MatchString(id) {
		return Run{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	run, err := s.loadRun(ctx, tx, principal, id)
	if err != nil {
		return Run{}, err
	}
	return run, tx.Commit()
}

// GetOperation reads the immutable submission binding, not a later stop receipt
// or a receipt inferred from the current task or retry chain.
func (s *Service) GetOperation(ctx context.Context, principal, id string) (operations.Receipt, error) {
	if !validResource(principal) || !runIDPattern.MatchString(id) {
		return operations.Receipt{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	var operation string
	var source sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT s.operation_id,r.source FROM run_submissions s LEFT JOIN runs r ON r.id=s.run_id WHERE s.principal=? AND s.run_id=?`, principal, id).Scan(&operation, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return operations.Receipt{}, operations.ErrNotFound
	}
	if err != nil {
		return operations.Receipt{}, err
	}
	kind := map[string]string{"manual": "tasks.run", "cron": "tasks.cron", "retry": "tasks.retry"}[source.String]
	if !source.Valid || kind == "" {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	receipt, err := s.ops.GetTx(ctx, tx, principal, operation)
	if errors.Is(err, operations.ErrNotFound) {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	if err != nil {
		return operations.Receipt{}, err
	}
	if receipt.Kind != kind || receipt.ResourceType != "run" || receipt.ResourceID == nil || *receipt.ResourceID != id {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	return receipt, tx.Commit()
}

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func environmentKey(key, goos string) string {
	if goos == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

func (s *Service) environment(ctx context.Context, tx *sql.Tx, id string) ([]string, error) {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, found := strings.Cut(entry, "=")
		if found && key != "" {
			values[environmentKey(key, runtime.GOOS)] = value
		}
	}
	for _, source := range []struct {
		table, query string
		args         []any
	}{
		{"environment", "SELECT key,value_cipher FROM environment ORDER BY key LIMIT 201", nil},
		{"task_env", "SELECT key,value_cipher FROM task_env WHERE task_id=? ORDER BY key LIMIT 201", []any{id}},
	} {
		rows, err := tx.QueryContext(ctx, source.query, source.args...)
		if err != nil {
			return nil, err
		}
		count := 0
		for rows.Next() {
			var key string
			var cipher []byte
			if err := rows.Scan(&key, &cipher); err != nil {
				rows.Close()
				return nil, err
			}
			if !environmentName.MatchString(key) {
				rows.Close()
				return nil, operations.ErrCorrupt
			}
			resourceID := id
			field := key
			if source.table == "environment" {
				resourceID = key
				field = "value"
			}
			plain, err := s.database.OpenSecret(source.table, resourceID, field, cipher)
			if err != nil || !utf8.Valid(plain) || strings.ContainsRune(string(plain), 0) {
				rows.Close()
				return nil, operations.ErrCorrupt
			}
			values[environmentKey(key, runtime.GOOS)] = string(plain)
			count++
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		if count > 200 {
			return nil, operations.ErrCapacity
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result, nil
}

// OpenLog exposes only an authenticated run's immutable log identity, never a
// caller-supplied file path. The caller owns the returned download descriptor.
func (s *Service) OpenLog(ctx context.Context, principal, id string) (*os.File, error) {
	if !validResource(principal) || !validResource(id) {
		return nil, ErrInvalid
	}
	var path string
	var identity sql.NullString
	err := s.database.DB.QueryRowContext(ctx, `SELECT relative_path,file_identity_json FROM logs l JOIN runs r ON r.log_id=l.id JOIN run_submissions s ON s.run_id=r.id WHERE s.principal=? AND l.id=?`, principal, id).Scan(&path, &identity)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, operations.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !identity.Valid || path != id+".log" || strings.ContainsAny(path, "/\\") {
		return nil, ErrLog
	}
	info, err := s.logs.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrLog
	}
	file, err := s.logs.Open(path)
	if err != nil {
		return nil, ErrLog
	}
	opened, err := file.Stat()
	if err == nil && os.SameFile(info, opened) {
		actual, identityErr := logIdentity(file)
		if identityErr == nil && actual == identity.String {
			return file, nil
		}
	}
	file.Close()
	return nil, ErrLog
}
