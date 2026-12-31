package logmanage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

var (
	ErrInvalid   = errors.New("invalid log request")
	ErrNotFound  = operations.ErrNotFound
	ErrBusy      = errors.New("log is still in use")
	ErrStale     = errors.New("log changed since it was listed")
	ErrUnsafe    = errors.New("log file identity is unsafe")
	ErrImmutable = errors.New("imported log evidence cannot be deleted")
)

const (
	maxPageSize  = 100
	maxTailBytes = 256 << 10
	maxTailLines = 1200
	cleanupBatch = 100
)

type Service struct {
	database  *store.Store
	ops       *operations.Service
	root      *os.Root
	mu        sync.Mutex
	lifecycle sync.Mutex
	cancel    context.CancelFunc
	started   bool
	done      chan struct{}
}

type Entry struct {
	ID           string    `json:"id"`
	Source       string    `json:"source"`
	ResourceType string    `json:"resource_type"`
	Name         string    `json:"name"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	Size         int64     `json:"size"`
	Version      string    `json:"version"`
	Available    bool      `json:"available"`
	Deletable    bool      `json:"deletable"`
}

type Page struct {
	Items    []Entry `json:"items"`
	Page     int     `json:"page"`
	PageSize int     `json:"page_size"`
	Total    int     `json:"total"`
}

type Policy struct {
	RetentionDays int        `json:"retention_days"`
	Revision      int64      `json:"revision"`
	UpdatedAt     *time.Time `json:"updated_at"`
}

func New(database *store.Store, ops *operations.Service, runtimeRoot string) (*Service, error) {
	if database == nil || database.DB == nil || ops == nil || runtimeRoot == "" {
		return nil, ErrInvalid
	}
	runtime, err := os.OpenRoot(runtimeRoot)
	if err != nil {
		return nil, err
	}
	defer runtime.Close()
	root, err := runtime.OpenRoot("log")
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		root.Close()
		return nil, store.ErrUnsafePath
	}
	return &Service{database: database, ops: ops, root: root, done: make(chan struct{})}, nil
}

func (s *Service) Close() error {
	if s == nil || s.root == nil {
		return nil
	}
	s.lifecycle.Lock()
	started := s.started
	if s.cancel != nil {
		s.cancel()
	}
	s.lifecycle.Unlock()
	if started {
		<-s.done
	}
	return s.root.Close()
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
		defer close(s.done)
		_ = s.cleanupPolicies(runCtx, time.Now().UTC())
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case now := <-ticker.C:
				_ = s.cleanupPolicies(runCtx, now.UTC())
			}
		}
	}()
}

func validPrincipal(value string) bool {
	return value != "" && len(value) <= 200 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n\t")
}

func validLogID(value string) bool {
	if len(value) != 36 || !strings.HasPrefix(value, "log_") {
		return false
	}
	for _, c := range value[4:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func logOwnerSQL() string {
	return `(EXISTS (SELECT 1 FROM runs r JOIN run_submissions rs ON rs.run_id=r.id WHERE r.log_id=l.id AND rs.principal=?) OR
EXISTS (SELECT 1 FROM legacy_run_logs lr JOIN legacy_run_owners lo ON lo.run_id=lr.run_id WHERE lr.log_id=l.id AND lo.principal=?) OR
EXISTS (SELECT 1 FROM jobs j WHERE j.log_id=l.id AND j.principal=?))`
}

type row struct {
	entry     Entry
	filename  string
	identity  string
	active    bool
	immutable bool
}

func (s *Service) List(ctx context.Context, principal, query string, page, size int) (Page, error) {
	if !validPrincipal(principal) || !utf8.ValidString(query) || len(query) > 200 || strings.ContainsRune(query, 0) || page < 1 || page > 1000000 || size < 1 || size > maxPageSize {
		return Page{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	filter := ` WHERE ` + logOwnerSQL() + ` AND (?='' OR instr(lower(l.id),lower(?))>0 OR instr(lower(l.source),lower(?))>0 OR
EXISTS(SELECT 1 FROM runs sr LEFT JOIN legacy_run_logs sl ON sl.log_id=l.id WHERE (sr.log_id=l.id OR sr.id=sl.run_id) AND instr(lower(sr.task_name),lower(?))>0) OR
EXISTS(SELECT 1 FROM jobs sj WHERE sj.log_id=l.id AND instr(lower(sj.kind),lower(?))>0))`
	args := []any{principal, principal, principal, query, query, query, query, query}
	result := Page{Items: []Entry{}, Page: page, PageSize: size}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM logs l`+filter, args...).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.id,l.relative_path,l.source,l.resource_type,l.file_identity_json,l.created_at,
COALESCE((SELECT sr.task_name FROM runs sr LEFT JOIN legacy_run_logs sl ON sl.log_id=l.id WHERE sr.log_id=l.id OR sr.id=sl.run_id LIMIT 1),(SELECT sj.kind FROM jobs sj WHERE sj.log_id=l.id LIMIT 1),''),
COALESCE((SELECT sr.status FROM runs sr LEFT JOIN legacy_run_logs sl ON sl.log_id=l.id WHERE sr.log_id=l.id OR sr.id=sl.run_id LIMIT 1),(SELECT sj.status FROM jobs sj WHERE sj.log_id=l.id LIMIT 1),''),
EXISTS(SELECT 1 FROM runs ar WHERE ar.log_id=l.id AND ar.slot_released=0) OR
EXISTS(SELECT 1 FROM legacy_run_logs al JOIN runs ar ON ar.id=al.run_id WHERE al.log_id=l.id AND ar.slot_released=0) OR
EXISTS(SELECT 1 FROM jobs aj WHERE aj.log_id=l.id AND aj.status NOT IN ('succeeded','failed','cancelled','partial')),
l.source='legacy'
FROM logs l`+filter+`
ORDER BY l.created_at DESC,l.id DESC LIMIT ? OFFSET ?`, append(args, size, (page-1)*size)...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item row
		var created string
		if err := rows.Scan(&item.entry.ID, &item.filename, &item.entry.Source, &item.entry.ResourceType, &item.identity, &created, &item.entry.Name, &item.entry.Status, &item.active, &item.immutable); err != nil {
			return Page{}, err
		}
		if !validLogID(item.entry.ID) || !validLogPath(item.filename) || !json.Valid([]byte(item.identity)) {
			return Page{}, operations.ErrCorrupt
		}
		item.entry.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return Page{}, operations.ErrCorrupt
		}
		file, info, version, inspectErr := s.inspect(item.entry.ID, item.filename, item.identity)
		if inspectErr != nil && !errors.Is(inspectErr, os.ErrNotExist) {
			item.entry.Version = versionFor(item.entry.ID, item.identity, nil)
			item.entry.Deletable = false
		} else {
			if file != nil {
				file.Close()
			}
			item.entry.Version = version
			item.entry.Available = info != nil
			if info != nil {
				item.entry.Size = info.Size()
			}
			item.entry.Deletable = !item.active && !item.immutable
		}
		result.Items = append(result.Items, item.entry)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return Page{}, err
	}
	return result, tx.Commit()
}

func validLogPath(value string) bool {
	return value != "" && path.Base(value) == value && !strings.ContainsAny(value, "/\\\x00") && strings.HasSuffix(value, ".log")
}

func versionFor(id, identity string, info os.FileInfo) string {
	state := "missing"
	size, modified := int64(0), int64(0)
	if info != nil {
		state = "present"
		size, modified = info.Size(), info.ModTime().UnixNano()
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", id, identity, state, size, modified)))
	return hex.EncodeToString(digest[:])
}

func (s *Service) inspect(id, filename, identity string) (*os.File, os.FileInfo, string, error) {
	if !validLogID(id) || !validLogPath(filename) || !json.Valid([]byte(identity)) {
		return nil, nil, "", ErrUnsafe
	}
	before, err := s.root.Lstat(filename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, versionFor(id, identity, nil), os.ErrNotExist
		}
		return nil, nil, "", err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 || identity == "{}" {
		return nil, nil, "", ErrUnsafe
	}
	file, err := s.root.Open(filename)
	if err != nil {
		return nil, nil, "", err
	}
	opened, err := file.Stat()
	actual, identityErr := runner.LogIdentity(file)
	if err != nil || identityErr != nil || !os.SameFile(before, opened) || actual != identity {
		file.Close()
		return nil, nil, "", ErrUnsafe
	}
	return file, opened, versionFor(id, identity, opened), nil
}

type Tail struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

func (s *Service) Tail(ctx context.Context, principal, id string, lines int) (Tail, error) {
	if !validPrincipal(principal) || !validLogID(id) || lines < 1 || lines > maxTailLines {
		return Tail{}, ErrInvalid
	}
	var filename, identity string
	err := s.database.DB.QueryRowContext(ctx, `SELECT l.relative_path,l.file_identity_json FROM logs l
LEFT JOIN legacy_run_logs lr ON lr.log_id=l.id LEFT JOIN runs r ON r.log_id=l.id OR r.id=lr.run_id LEFT JOIN jobs j ON j.log_id=l.id
WHERE l.id=? AND `+logOwnerSQL()+` LIMIT 1`, id, principal, principal, principal).Scan(&filename, &identity)
	if errors.Is(err, sql.ErrNoRows) {
		return Tail{}, ErrNotFound
	}
	if err != nil {
		return Tail{}, err
	}
	file, info, _, err := s.inspect(id, filename, identity)
	if err != nil || info == nil {
		if file != nil {
			file.Close()
		}
		return Tail{}, runner.ErrLog
	}
	defer file.Close()
	start := info.Size() - maxTailBytes
	if start < 0 {
		start = 0
	}
	data := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(data, start); err != nil && !errors.Is(err, io.EOF) {
		return Tail{}, err
	}
	truncated := start > 0
	if truncated {
		if index := strings.IndexByte(string(data), '\n'); index >= 0 {
			data = data[index+1:]
		} else {
			data = nil
		}
	}
	text := strings.ToValidUTF8(string(data), "�")
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
		truncated = true
	}
	return Tail{ID: id, Text: strings.TrimSuffix(strings.Join(parts, "\n"), "\n"), Truncated: truncated}, nil
}

type deleteInput struct {
	Version string `json:"version"`
}

func (s *Service) Delete(ctx context.Context, request operations.Request, id, expectedVersion string) (operations.Receipt, error) {
	if !validPrincipal(request.Principal) || !operations.ValidRequestID(request.RequestID) || !operations.ValidRequestID(request.Key) || !validLogID(id) || len(expectedVersion) != 64 {
		return operations.Receipt{}, ErrInvalid
	}
	for _, c := range expectedVersion {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return operations.Receipt{}, ErrInvalid
		}
	}
	options, _ := json.Marshal(deleteInput{Version: expectedVersion})
	request.Intent = operations.Intent{Kind: "logs.delete", ResourceType: "log", ResourceID: id, Versions: map[string]string{"file": expectedVersion}, Options: options}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	return s.ops.Execute(durable, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.removeOne(ctx, tx, request.Principal, id, &expectedVersion, nil)
	})
}

func (s *Service) removeOne(ctx context.Context, tx *sql.Tx, principal, id string, expected *string, cutoff *time.Time) (operations.Change, error) {
	if !validPrincipal(principal) || !validLogID(id) {
		return operations.Change{}, ErrInvalid
	}
	var filename, source, identity, created string
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT l.relative_path,l.source,l.file_identity_json,l.created_at,
EXISTS(SELECT 1 FROM runs r WHERE r.log_id=l.id AND r.slot_released=0) OR
EXISTS(SELECT 1 FROM legacy_run_logs lr JOIN runs r ON r.id=lr.run_id WHERE lr.log_id=l.id AND r.slot_released=0) OR
EXISTS(SELECT 1 FROM jobs j WHERE j.log_id=l.id AND j.status NOT IN ('succeeded','failed','cancelled','partial'))
FROM logs l WHERE l.id=? AND `+logOwnerSQL()+` LIMIT 1`, id, principal, principal, principal).Scan(&filename, &source, &identity, &created, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return operations.Change{}, ErrNotFound
	}
	if err != nil {
		return operations.Change{}, err
	}
	if source == "legacy" {
		return operations.Change{}, ErrImmutable
	}
	if active {
		return operations.Change{}, ErrBusy
	}
	createdAt, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return operations.Change{}, operations.ErrCorrupt
	}
	if cutoff != nil && createdAt.After(*cutoff) {
		return operations.Change{}, ErrStale
	}
	if !validLogPath(filename) || !json.Valid([]byte(identity)) {
		return operations.Change{}, ErrUnsafe
	}
	file, info, version, inspectErr := s.inspect(id, filename, identity)
	if inspectErr != nil && !errors.Is(inspectErr, os.ErrNotExist) {
		return operations.Change{}, ErrUnsafe
	}
	if expected != nil && version != *expected {
		if file != nil {
			file.Close()
		}
		return operations.Change{}, ErrStale
	}
	if file != nil {
		if err := file.Close(); err != nil {
			return operations.Change{}, err
		}
		if err := s.root.Remove(filename); err != nil && !errors.Is(err, os.ErrNotExist) {
			return operations.Change{}, err
		}
		if err := platform.SyncDirectory(s.root); err != nil {
			return operations.Change{}, err
		}
	} else if info != nil {
		return operations.Change{}, ErrUnsafe
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM logs WHERE id=? AND source!='legacy' AND file_identity_json=?`, id, identity)
	if err != nil {
		return operations.Change{}, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return operations.Change{}, operations.ErrStale
	}
	return operations.Change{State: "succeeded", Phase: "delete", Result: json.RawMessage(`{"deleted":true}`)}, nil
}

// DeleteExpired removes one expired log with logmanage's file-identity check.
// It is used by instance-wide history cleanup after expired runs/jobs are gone,
// so it does not require a run_submissions principal. Logs still referenced by
// any run or job row, legacy logs, or logs newer than cutoff are left alone.
func (s *Service) DeleteExpired(ctx context.Context, id string, cutoff time.Time) (bool, error) {
	if s == nil || !validLogID(id) {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var filename, source, identity, created string
	err = tx.QueryRowContext(ctx, `SELECT l.relative_path,l.source,l.file_identity_json,l.created_at FROM logs l
WHERE l.id=?
AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.log_id=l.id)
AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.log_id=l.id)
AND NOT EXISTS(SELECT 1 FROM legacy_run_logs lr WHERE lr.log_id=l.id)
AND NOT EXISTS(SELECT 1 FROM legacy_log_files lf WHERE lf.log_id=l.id)`, id).
		Scan(&filename, &source, &identity, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if source == "legacy" {
		return false, nil
	}
	createdAt, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return false, err
	}
	if createdAt.After(cutoff) {
		return false, nil
	}
	if !validLogPath(filename) || !json.Valid([]byte(identity)) {
		return false, nil
	}
	file, info, _, inspectErr := s.inspect(id, filename, identity)
	if inspectErr != nil {
		if !errors.Is(inspectErr, os.ErrNotExist) {
			return false, nil
		}
	} else {
		if file != nil {
			if err := file.Close(); err != nil {
				return false, err
			}
		}
		if info == nil {
			return false, nil
		}
		if err := s.root.Remove(filename); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err := platform.SyncDirectory(s.root); err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM logs WHERE id=? AND source!='legacy' AND file_identity_json=?`, id, identity)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) GetPolicy(ctx context.Context, principal string) (Policy, error) {
	if !validPrincipal(principal) {
		return Policy{}, ErrInvalid
	}
	var result Policy
	var updated string
	err := s.database.DB.QueryRowContext(ctx, `SELECT retention_days,revision,updated_at FROM log_retention WHERE principal=?`, principal).Scan(&result.RetentionDays, &result.Revision, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Policy{}, nil
	}
	if err != nil {
		return Policy{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Policy{}, operations.ErrCorrupt
	}
	result.UpdatedAt = &at
	return result, nil
}

func (s *Service) SetPolicy(ctx context.Context, request operations.Request, days int, revision int64) (operations.Receipt, Policy, error) {
	if !validPrincipal(request.Principal) || !operations.ValidRequestID(request.RequestID) || !operations.ValidRequestID(request.Key) || days < 0 || days > 3650 || revision < 0 || revision > 1<<62 {
		return operations.Receipt{}, Policy{}, ErrInvalid
	}
	options, _ := json.Marshal(struct {
		RetentionDays int `json:"retention_days"`
	}{days})
	request.Intent = operations.Intent{Kind: "logs.policy.update", ResourceType: "log_policy", Revisions: map[string]int64{"policy": revision}, Options: options}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	receipt, err := s.ops.Execute(durable, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		var current int64
		err := tx.QueryRowContext(ctx, `SELECT revision FROM log_retention WHERE principal=?`, request.Principal).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			current = 0
		} else if err != nil {
			return operations.Change{}, err
		}
		if current != revision {
			return operations.Change{}, operations.ErrStale
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if current == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO log_retention(principal,retention_days,revision,updated_at) VALUES(?,?,1,?)`, request.Principal, days, now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE log_retention SET retention_days=?,revision=revision+1,updated_at=? WHERE principal=? AND revision=?`, days, now, request.Principal, revision)
		}
		if err != nil {
			return operations.Change{}, err
		}
		value, err := json.Marshal(Policy{RetentionDays: days, Revision: revision + 1})
		if err != nil {
			return operations.Change{}, err
		}
		return operations.Change{State: "succeeded", Phase: "policy", Result: value}, nil
	})
	if err != nil {
		return operations.Receipt{}, Policy{}, err
	}
	policy, err := s.GetPolicy(ctx, request.Principal)
	return receipt, policy, err
}

func (s *Service) cleanupPolicies(ctx context.Context, now time.Time) error {
	rows, err := s.database.DB.QueryContext(ctx, `SELECT principal,retention_days FROM log_retention WHERE retention_days>0 ORDER BY principal`)
	if err != nil {
		return err
	}
	type policy struct {
		principal string
		days      int
	}
	var policies []policy
	for rows.Next() {
		var value policy
		if err := rows.Scan(&value.principal, &value.days); err != nil {
			rows.Close()
			return err
		}
		policies = append(policies, value)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, value := range policies {
		cutoff := now.AddDate(0, 0, -value.days)
		if err := s.cleanupPrincipal(ctx, value.principal, cutoff); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) cleanupPrincipal(ctx context.Context, principal string, cutoff time.Time) error {
	for {
		rows, err := s.database.DB.QueryContext(ctx, `SELECT l.id FROM logs l
WHERE julianday(l.created_at)<=julianday(?) AND `+logOwnerSQL()+`
AND l.source!='legacy'
AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.log_id=l.id AND r.slot_released=0)
AND NOT EXISTS(SELECT 1 FROM legacy_run_logs lr JOIN runs r ON r.id=lr.run_id WHERE lr.log_id=l.id AND r.slot_released=0)
AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.log_id=l.id AND j.status NOT IN ('succeeded','failed','cancelled','partial'))
ORDER BY l.created_at,l.id LIMIT ?`, cutoff.UTC().Format(time.RFC3339Nano), principal, principal, principal, cleanupBatch)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			tx, err := s.database.DB.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			s.mu.Lock()
			_, deleteErr := s.removeOne(ctx, tx, principal, id, nil, &cutoff)
			s.mu.Unlock()
			if deleteErr != nil {
				tx.Rollback()
				if errors.Is(deleteErr, ErrBusy) || errors.Is(deleteErr, ErrNotFound) || errors.Is(deleteErr, ErrStale) {
					continue
				}
				return deleteErr
			}
			if err := tx.Commit(); err != nil {
				return err
			}
		}
	}
}
