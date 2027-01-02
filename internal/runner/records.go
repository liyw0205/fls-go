package runner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/proxies"
	"fls-go/internal/taskcommand"
)

const runColumns = `r.id,r.task_id,r.task_name,r.command,r.source,r.status,r.retry_attempt,r.max_retries,r.timeout_seconds,r.delay_seconds,r.retry_interval_seconds,r.retry_of,r.retry_run_id,r.scheduled_at,r.scheduled_virtual_at,r.start_at,r.end_at,r.duration_seconds,r.return_code,coalesce(r.log_id,s.legacy_log_id),r.message,r.stop_requested,r.stop_reason,r.slot_released,r.created_at,s.legacy_source_id`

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
	kind := map[string]string{"manual": "tasks.run", "cron": "tasks.cron", "retry": "tasks.retry", "debug": "scripts.debug"}[source.String]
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

func overlayEnvironment(environment []string, overrides map[string]string) []string {
	values := make(map[string]string, len(environment)+len(overrides))
	for _, entry := range environment {
		key, value, found := strings.Cut(entry, "=")
		if found {
			values[key] = value
		}
	}
	for key, value := range overrides {
		values[key] = value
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
	return result
}

func (s *Service) environment(ctx context.Context, tx *sql.Tx, id, proxyID string, selection *accountSelection) ([]string, error) {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, found := strings.Cut(entry, "=")
		if found && key != "" {
			values[key] = value
		}
	}
	var previous string
	for _, source := range []struct {
		table, query string
		args         []any
		limit        int
	}{
		{"environment", `SELECT key,id,slot,value_cipher,
            EXISTS (SELECT 1 FROM environment other WHERE other.key=e.key AND other.slot>0)
            FROM environment e WHERE enabled=1 ORDER BY key,position,slot,id LIMIT 2001`, nil, 2000},
		{"task_env", "SELECT key,task_id,0,value_cipher,0 FROM task_env WHERE task_id=? ORDER BY key LIMIT 201", []any{id}, 200},
	} {
		rows, err := tx.QueryContext(ctx, source.query, source.args...)
		if err != nil {
			return nil, err
		}
		count := 0
		for rows.Next() {
			var key, resourceID string
			var slot int
			var cipher []byte
			var multiAccount bool
			if err := rows.Scan(&key, &resourceID, &slot, &cipher, &multiAccount); err != nil {
				rows.Close()
				return nil, err
			}
			if !environmentName.MatchString(key) {
				rows.Close()
				return nil, operations.ErrCorrupt
			}
			count++
			selected := selection != nil && selection.task.Key == key
			if source.table == "environment" && key == previous && !selected {
				continue
			}
			field := key
			if source.table == "environment" {
				previous = key
				if slot == 0 {
					resourceID = key
				}
				field = "value"
			}
			plain, err := s.database.OpenSecret(source.table, resourceID, field, cipher)
			if err != nil && source.table == "environment" && slot == 0 {
				// Older imports authenticated globals with a shared legacy identity.
				plain, err = s.database.OpenSecret("environment", "global", key, cipher)
			}
			if err != nil || !utf8.Valid(plain) || strings.ContainsRune(string(plain), 0) {
				rows.Close()
				return nil, operations.ErrCorrupt
			}
			if selected {
				if source.table == "task_env" {
					selection.values = nil
				}
				selection.values = append(selection.values, string(plain))
			} else {
				values[key] = string(plain)
				if multiAccount && selection != nil {
					selection.defaults = append(selection.defaults, values[key])
				}
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		if count > source.limit {
			return nil, operations.ErrCapacity
		}
	}
	if selection != nil && selection.task.Key != "" {
		if err := selection.resolve(); err != nil {
			return nil, err
		}
		values[selection.task.Key] = selection.firstValue()
	}
	if proxyID != "" {
		if err := proxies.Inject(ctx, tx, s.database, proxyID, values); err != nil {
			return nil, err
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

// Only the selected values survive admission. The immutable slice is shared
// with retries, never marshalled into Run, process identity or receipt data.
type accountSelection struct {
	task     taskcommand.Task
	values   []string
	defaults []string // first enabled values of other multi-account keys
}

func (a *accountSelection) resolve() error {
	numbers, err := a.task.Accounts(len(a.values))
	if err != nil {
		return ErrInvalid
	}
	chosen := make([]string, len(numbers))
	for i, n := range numbers {
		chosen[i] = a.values[n-1]
	}
	a.values = chosen
	return nil
}

func (a *accountSelection) firstValue() string {
	if a.task.Mode == "desi" {
		return strings.Join(a.values, "&")
	}
	return a.values[0]
}

func (a *accountSelection) secrets(index int) []string {
	values := a.values
	if a.task.Mode == "conc" {
		values = values[index : index+1]
	}
	return append(values[:len(values):len(values)], a.defaults...)
}

// OpenLog exposes only an authenticated run's immutable log identity, never a
// caller-supplied file path. The caller owns the returned download descriptor.
func (s *Service) OpenLog(ctx context.Context, principal, id string) (*os.File, error) {
	if !validResource(principal) || !validResource(id) {
		return nil, ErrInvalid
	}
	var path string
	var identity sql.NullString
	var content sql.NullString
	var size sql.NullInt64
	err := s.database.DB.QueryRowContext(ctx, `SELECT l.relative_path,l.file_identity_json,f.content_sha256,f.size
FROM logs l LEFT JOIN legacy_log_files f ON f.log_id=l.id WHERE l.id=? AND (
EXISTS (SELECT 1 FROM runs r JOIN run_submissions s ON s.run_id=r.id WHERE r.log_id=l.id AND s.principal=?) OR
EXISTS (SELECT 1 FROM legacy_run_logs b JOIN legacy_run_owners o ON o.run_id=b.run_id WHERE b.log_id=l.id AND o.principal=?))`, id, principal, principal).Scan(&path, &identity, &content, &size)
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
		actual, identityErr := LogIdentity(file)
		if identityErr == nil && actual == identity.String {
			if content.Valid {
				if !size.Valid || size.Int64 < 0 || size.Int64 > 512<<20 || opened.Size() != size.Int64 {
					file.Close()
					return nil, ErrLog
				}
				hash := sha256.New()
				n, readErr := io.Copy(hash, io.LimitReader(logReader{ctx, file}, size.Int64+1))
				_, seekErr := file.Seek(0, io.SeekStart)
				if readErr != nil || seekErr != nil || n != size.Int64 || hex.EncodeToString(hash.Sum(nil)) != content.String {
					file.Close()
					return nil, ErrLog
				}
			}
			return file, nil
		}
	}
	file.Close()
	return nil, ErrLog
}

// TailDebugLog returns a bounded tail only for a principal-owned debug Run.
func (s *Service) TailDebugLog(ctx context.Context, principal, id string, lines int) (Run, string, error) {
	if lines < 1 || lines > 1200 {
		return Run{}, "", ErrInvalid
	}
	run, err := s.Get(ctx, principal, id)
	if err != nil {
		return Run{}, "", err
	}
	if run.Source != "debug" {
		return Run{}, "", ErrInvalid
	}
	if run.LogID == nil || run.StartedAt == nil && (run.Status == "queued" || run.Status == "delaying" || run.Status == "starting") {
		return run, "", nil
	}
	if run.StartedAt == nil && run.Status == "start_failed" && (run.Message == "log_create_failed" || run.Message == "log_identity_failed") {
		return run, "", nil
	}
	text, err := s.tailLog(ctx, principal, run, lines)
	if err != nil {
		return Run{}, "", err
	}
	return run, text, nil
}

// TailTaskLog returns the bounded log tail of the most recent Run that belongs
// to the authenticated principal and was submitted for the task. It is a pure
// read: no receipt, Operation or log record is written.
func (s *Service) TailTaskLog(ctx context.Context, principal, taskID string, lines int) (Run, string, error) {
	if lines < 1 || lines > 1200 {
		return Run{}, "", ErrInvalid
	}
	if !validResource(principal) || !validResource(taskID) {
		return Run{}, "", ErrInvalid
	}
	// Reuse the history snapshot and exact-instant ordering, including imported
	// log bindings. String ordering of RFC3339Nano timestamps is not sufficient.
	page, err := s.List(ctx, principal, Query{TaskID: taskID}, 1, 1)
	if err != nil {
		return Run{}, "", err
	}
	if len(page.Items) == 0 {
		return Run{}, "", operations.ErrNotFound
	}
	run := page.Items[0]
	if run.LogID == nil || run.StartedAt == nil && (run.Status == "queued" || run.Status == "delaying" || run.Status == "starting") {
		return run, "", nil
	}
	if run.StartedAt == nil && run.Status == "start_failed" && (run.Message == "log_create_failed" || run.Message == "log_identity_failed") {
		return run, "", nil
	}
	text, err := s.tailLog(ctx, principal, run, lines)
	if err != nil {
		return Run{}, "", err
	}
	return run, text, nil
}

// tailLog reads at most 256 KiB / lines lines from a verified run log.
func (s *Service) tailLog(ctx context.Context, principal string, run Run, lines int) (string, error) {
	if run.LogID == nil {
		return "", nil
	}
	file, err := s.OpenLog(ctx, principal, *run.LogID)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", ErrLog
	}
	const maxTailBytes = 256 << 10
	start := info.Size() - maxTailBytes
	if start < 0 {
		start = 0
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return "", ErrLog
	}
	data, err := io.ReadAll(io.LimitReader(logReader{ctx, file}, maxTailBytes))
	if err != nil {
		return "", err
	}
	if start > 0 {
		if newline := strings.IndexByte(string(data), '\n'); newline >= 0 {
			data = data[newline+1:]
		} else {
			data = nil
		}
	}
	if len(data) > 0 && data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	text = strings.ReplaceAll(strings.Join(parts, "\n"), s.builder.root, "<scripts>")
	if len(text) > maxTailBytes {
		start := len(text) - maxTailBytes
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		if newline := strings.IndexByte(text[start:], '\n'); newline >= 0 {
			start += newline + 1
		}
		text = text[start:]
	}
	return text, nil
}

type logReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r logReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}
