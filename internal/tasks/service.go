package tasks

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/taskcommand"
)

type Service struct {
	database  *store.Store
	ops       *operations.Service
	now       func() time.Time
	runner    RunCoordinator
	scheduler interface{ RequestReload() }
}

func (s *Service) withTaskChange(apply func(func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error)) (operations.Receipt, error) {
	if s.runner == nil {
		return apply(nil)
	}
	return s.runner.WithTaskChange(apply)
}

// The coordinator serializes task writes with process admission. Cancellation
// participates in the task transaction; in-memory changes follow its commit.
type RunCoordinator interface {
	WithTaskChange(func(func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error)) (operations.Receipt, error)
}

func (s *Service) SetRunCoordinator(coordinator RunCoordinator)      { s.runner = coordinator }
func (s *Service) SetScheduler(runtime interface{ RequestReload() }) { s.scheduler = runtime }

func New(database *store.Store, receipts *operations.Service) *Service {
	return &Service{database: database, ops: receipts, now: time.Now}
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func text(value string, max int, empty bool) bool {
	return utf8.ValidString(value) && len(value) <= max && (empty || value != "") && !strings.ContainsRune(value, 0)
}
func validID(id string) bool { return text(id, 200, false) && !strings.ContainsAny(id, "\r\n\t") }

func normalize(input Input) (Input, error) {
	if !text(input.Name, 200, false) || !text(input.Remark, 2000, true) || !text(input.Command, 65536, false) || !text(input.Cron, 300, true) {
		return Input{}, ErrInvalid
	}
	input.Cron = strings.TrimSpace(input.Cron)
	if input.Cron != "" && scheduler.Validate(input.Cron, time.UTC) != nil {
		return Input{}, ErrInvalid
	}
	if input.ConfigPath != nil && !files.ValidPath(*input.ConfigPath) {
		return Input{}, ErrInvalid
	}
	for _, id := range []*string{input.CollectionID, input.ProxyID} {
		if id != nil && !validID(*id) {
			return Input{}, ErrInvalid
		}
	}
	if input.Notify.Mode == "" {
		input.Notify.Mode = "none"
	}
	if input.Notify.IDs == nil {
		input.Notify.IDs = []string{}
	}
	if input.Notify.Mode != "none" && input.Notify.Mode != "default" && input.Notify.Mode != "custom" || len(input.Notify.IDs) > 100 || input.Notify.Mode == "custom" && len(input.Notify.IDs) == 0 || input.Notify.Mode != "custom" && len(input.Notify.IDs) != 0 {
		return Input{}, ErrInvalid
	}
	seen := make(map[string]bool)
	for _, id := range input.Notify.IDs {
		if !validID(id) || seen[id] {
			return Input{}, ErrInvalid
		}
		seen[id] = true
	}
	if input.RandomDelay.Mode == "" {
		input.RandomDelay.Mode = "none"
	}
	if input.RandomDelay.Mode != "none" && input.RandomDelay.Mode != "default" && input.RandomDelay.Mode != "custom" || input.RandomDelay.Seconds < 0 || input.RandomDelay.Seconds > 120 {
		return Input{}, ErrInvalid
	}
	if input.Retry.IntervalSeconds == 0 {
		input.Retry.IntervalSeconds = 60
	}
	if input.Retry.Attempts < 0 || input.Retry.Attempts > 5 || input.Retry.IntervalSeconds < 5 || input.Retry.IntervalSeconds > 3600 {
		return Input{}, ErrInvalid
	}
	if input.Env != nil {
		if len(*input.Env) > 200 {
			return Input{}, ErrInvalid
		}
		for key, value := range *input.Env {
			if len(key) > 200 || !envName.MatchString(key) {
				return Input{}, ErrInvalid
			}
			if value != nil && !text(*value, 16384, true) {
				return Input{}, ErrInvalid
			}
		}
	}
	return input, nil
}

func (s *Service) refs(ctx context.Context, tx *sql.Tx, input Input) error {
	for _, ref := range []struct {
		table string
		id    *string
	}{{"collections", input.CollectionID}, {"proxies", input.ProxyID}} {
		if ref.id == nil {
			continue
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+ref.table+" WHERE id=?)", *ref.id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrInvalid
		}
	}
	for _, id := range input.Notify.IDs {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM notification_channels WHERE id=?)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrInvalid
		}
	}
	return nil
}

const taskSelect = `SELECT id,name,remark,command,cron,config_path,collection_id,proxy_id,enabled,pinned,notify_json,delay_json,retry_json,run_count,revision,created_at,updated_at,last_run_at,
	(SELECT status FROM runs WHERE runs.task_id=tasks.id ORDER BY runs.created_at DESC,runs.id DESC LIMIT 1),
	(SELECT log_id FROM runs WHERE runs.task_id=tasks.id ORDER BY runs.created_at DESC,runs.id DESC LIMIT 1) FROM tasks `

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var task Task
	var config, collection, proxy, last, lastStatus, lastLogID sql.NullString
	var notify, delay, retry, created, updated string
	err := row.Scan(&task.ID, &task.Name, &task.Remark, &task.Command, &task.Cron, &config, &collection, &proxy, &task.Enabled, &task.Pinned, &notify, &delay, &retry, &task.RunCount, &task.Revision, &created, &updated, &last, &lastStatus, &lastLogID)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, operations.ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	if config.Valid {
		task.ConfigPath = &config.String
	}
	if collection.Valid {
		task.CollectionID = &collection.String
	}
	if proxy.Valid {
		task.ProxyID = &proxy.String
	}
	if last.Valid {
		task.LastRunAt = &last.String
	}
	if lastStatus.Valid {
		task.LastRunStatus = &lastStatus.String
	}
	if lastLogID.Valid {
		task.LastRunLogID = &lastLogID.String
	}
	if len(notify) > 65536 || len(delay) > 4096 || len(retry) > 4096 || json.Unmarshal([]byte(notify), &task.Notify) != nil || json.Unmarshal([]byte(delay), &task.RandomDelay) != nil || json.Unmarshal([]byte(retry), &task.Retry) != nil {
		return Task{}, operations.ErrCorrupt
	}
	task.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Task{}, operations.ErrCorrupt
	}
	task.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Task{}, operations.ErrCorrupt
	}
	task.EnvSet = make(map[string]bool)
	return task, nil
}

func (s *Service) load(ctx context.Context, tx *sql.Tx, id string) (Task, error) {
	task, err := scanTask(tx.QueryRowContext(ctx, taskSelect+"WHERE id=?", id))
	if err != nil {
		return Task{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT key FROM task_env WHERE task_id=? ORDER BY key LIMIT 201", id)
	if err != nil {
		return Task{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return Task{}, err
		}
		task.EnvSet[key] = true
	}
	if len(task.EnvSet) > 200 {
		return Task{}, operations.ErrCapacity
	}
	return task, rows.Err()
}

func (s *Service) Get(ctx context.Context, id string) (Task, error) {
	if !validID(id) {
		return Task{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	task, err := s.load(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	return task, tx.Commit()
}

func (s *Service) List(ctx context.Context, page, size int, q, collection string, enabled *bool) (Page, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 || !text(q, 200, true) || collection != "" && !validID(collection) {
		return Page{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: make([]Task, 0), Page: page, PageSize: size}
	var flag any
	if enabled != nil {
		flag = *enabled
	}
	where := "instr(lower(name),lower(?))>0 AND (?='' OR collection_id=?) AND (? IS NULL OR enabled=?)"
	args := []any{q, collection, collection, flag, flag}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE "+where, args...).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM tasks WHERE "+where+" ORDER BY pinned DESC,created_at DESC,id DESC LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		return Page{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return Page{}, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return Page{}, err
	}
	for _, id := range ids {
		task, err := s.load(ctx, tx, id)
		if err != nil {
			return Page{}, err
		}
		result.Items = append(result.Items, task)
	}
	return result, tx.Commit()
}

// SchedulerTasks returns one consistent, bounded task snapshot for candidate
// plan construction. It intentionally reads no command or secret fields.
func (s *Service) SchedulerTasks(ctx context.Context) ([]scheduler.Task, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id,name,cron,enabled,revision FROM tasks ORDER BY id LIMIT 100001")
	if err != nil {
		return nil, err
	}
	items := make([]scheduler.Task, 0)
	for rows.Next() {
		var task scheduler.Task
		if err = rows.Scan(&task.ID, &task.Name, &task.Cron, &task.Enabled, &task.Revision); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, task)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(items) > 100000 {
		return nil, operations.ErrCapacity
	}
	return items, tx.Commit()
}

// env applies a variable patch: a string value upserts that key, a null value
// deletes it, and keys absent from the patch keep their stored ciphertext.
func (s *Service) env(ctx context.Context, tx *sql.Tx, id string, patch *map[string]*string) error {
	if patch == nil {
		return nil
	}
	for key, value := range *patch {
		if value == nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM task_env WHERE task_id=? AND key=?", id, key); err != nil {
				return err
			}
			continue
		}
		cipher, err := s.database.SealSecret("task_env", id, key, []byte(*value))
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO task_env VALUES(?,?,?) ON CONFLICT(task_id,key) DO UPDATE SET value_cipher=excluded.value_cipher", id, key, cipher); err != nil {
			return err
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM task_env WHERE task_id=?", id).Scan(&count); err != nil {
		return err
	}
	if count > 200 {
		return ErrInvalid
	}
	return nil
}

func policy(input Input) (string, string, string) {
	a, _ := json.Marshal(input.Notify)
	b, _ := json.Marshal(input.RandomDelay)
	c, _ := json.Marshal(input.Retry)
	return string(a), string(b), string(c)
}
func newID() (string, error) {
	var value [16]byte
	_, err := rand.Read(value[:])
	return "task_" + hex.EncodeToString(value[:]), err
}
func (s *Service) snapshot(task Task) operations.Change {
	state := "not_available"
	if s.scheduler != nil {
		state = "pending"
	}
	result, _ := json.Marshal(map[string]any{"task": task, "saved": true, "scheduler_apply": map[string]string{"state": state, "code": "scheduler_pending"}})
	return operations.Change{ResourceID: &task.ID, Result: result}
}

func (s *Service) Create(ctx context.Context, request operations.Request, input Input) (operations.Receipt, error) {
	input, err := normalize(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	intent, err := taskIntent("tasks.create", "", 0, input)
	if err != nil {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = intent
	changed := false
	execute := func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			if err := taskcommand.CheckPlatform(input.Command); err != nil {
				return operations.Change{}, err
			}
			if err := s.refs(ctx, tx, input); err != nil {
				return operations.Change{}, err
			}
			id, err := newID()
			if err != nil {
				return operations.Change{}, err
			}
			now := s.currentTime().UTC().Format(time.RFC3339Nano)
			notify, delay, retry := policy(input)
			enabled, pinned := true, false
			if input.Enabled != nil {
				enabled = *input.Enabled
			}
			if input.Pinned != nil {
				pinned = *input.Pinned
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,name,remark,command,cron,config_path,collection_id,proxy_id,enabled,pinned,notify_json,delay_json,retry_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, input.Name, input.Remark, input.Command, input.Cron, input.ConfigPath, input.CollectionID, input.ProxyID, enabled, pinned, notify, delay, retry, now, now)
			if err != nil {
				return operations.Change{}, err
			}
			if err = s.env(ctx, tx, id, input.Env); err != nil {
				return operations.Change{}, err
			}
			task, err := s.load(ctx, tx, id)
			changed = err == nil
			return s.snapshot(task), err
		})
	}
	var receipt operations.Receipt
	// Keep new config-path references ordered with writes, rebinds, and process admission.
	receipt, err = s.withTaskChange(execute)
	if err == nil && changed && s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, err
}

func (s *Service) existing(ctx context.Context, request operations.Request, kind, id string, revision int64, options any, cancelReason string, apply func(context.Context, *sql.Tx, Task) (operations.Change, error)) (operations.Receipt, error) {
	if !validID(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	intent, err := taskIntent(kind, id, revision, options)
	if err != nil {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = intent
	changed := false
	execute := func(cancel func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			task, err := s.loadVersion(ctx, tx, id, revision)
			if err != nil {
				return operations.Change{}, err
			}
			if cancel != nil && cancelReason != "" {
				if err := cancel(ctx, tx, id, cancelReason); err != nil {
					return operations.Change{}, err
				}
			}
			change, err := apply(ctx, tx, task)
			changed = err == nil
			return change, err
		})
	}
	var receipt operations.Receipt
	receipt, err = s.withTaskChange(execute)
	if err == nil && changed && s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, err
}

func (s *Service) Update(ctx context.Context, request operations.Request, id string, revision int64, input Input) (operations.Receipt, error) {
	input, err := normalize(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	reason := ""
	if input.Enabled != nil && !*input.Enabled {
		reason = "task_disabled_before_start"
	}
	return s.existing(ctx, request, "tasks.update", id, revision, input, reason, func(ctx context.Context, tx *sql.Tx, current Task) (operations.Change, error) {
		if input.Command != current.Command {
			if err := taskcommand.CheckPlatform(input.Command); err != nil {
				return operations.Change{}, err
			}
		}
		if s.scheduler == nil && current.Cron != "" && !current.Enabled && input.Enabled != nil && *input.Enabled {
			return operations.Change{}, ErrUnsupported
		}
		if err := s.refs(ctx, tx, input); err != nil {
			return operations.Change{}, err
		}
		notify, delay, retry := policy(input)
		enabled, pinned := current.Enabled, current.Pinned
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		if input.Pinned != nil {
			pinned = *input.Pinned
		}
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET name=?,remark=?,command=?,cron=?,config_path=?,collection_id=?,proxy_id=?,enabled=?,pinned=?,notify_json=?,delay_json=?,retry_json=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, input.Name, input.Remark, input.Command, input.Cron, input.ConfigPath, input.CollectionID, input.ProxyID, enabled, pinned, notify, delay, retry, s.currentTime().UTC().Format(time.RFC3339Nano), id, revision)
		if err != nil {
			return operations.Change{}, err
		}
		if err = s.env(ctx, tx, id, input.Env); err != nil {
			return operations.Change{}, err
		}
		task, err := s.load(ctx, tx, id)
		return s.snapshot(task), err
	})
}

func (s *Service) Delete(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	return s.existing(ctx, request, "tasks.delete", id, revision, map[string]any{}, "task_deleted_before_start", func(ctx context.Context, tx *sql.Tx, task Task) (operations.Change, error) {
		if err := s.deletable(ctx, tx, id); err != nil {
			return operations.Change{}, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id=? AND revision=?", id, revision); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"task_id": id, "deleted": true, "history_retained": true})
		return operations.Change{Result: result}, nil
	})
}

func (s *Service) Copy(ctx context.Context, request operations.Request, id string, revision int64, name string) (operations.Receipt, error) {
	if !text(name, 200, true) {
		return operations.Receipt{}, ErrInvalid
	}
	return s.existing(ctx, request, "tasks.copy", id, revision, map[string]string{"source_id": id, "name": name}, "", func(ctx context.Context, tx *sql.Tx, current Task) (operations.Change, error) {
		next, err := newID()
		if err != nil {
			return operations.Change{}, err
		}
		if name == "" {
			name = current.Name
		}
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,name,remark,command,cron,config_path,collection_id,proxy_id,enabled,pinned,notify_json,delay_json,retry_json,created_at,updated_at) SELECT ?,?,remark,command,cron,config_path,collection_id,proxy_id,enabled,pinned,notify_json,delay_json,retry_json,?,? FROM tasks WHERE id=?`, next, name, now, now, id)
		if err != nil {
			return operations.Change{}, err
		}
		rows, err := tx.QueryContext(ctx, "SELECT key,value_cipher FROM task_env WHERE task_id=? ORDER BY key LIMIT 201", id)
		if err != nil {
			return operations.Change{}, err
		}
		values := make(map[string]*string)
		for rows.Next() {
			var key string
			var cipher []byte
			if err = rows.Scan(&key, &cipher); err != nil {
				rows.Close()
				return operations.Change{}, err
			}
			plain, openErr := s.database.OpenSecret("task_env", id, key, cipher)
			if openErr != nil {
				rows.Close()
				return operations.Change{}, operations.ErrCorrupt
			}
			value := string(plain)
			values[key] = &value
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return operations.Change{}, err
		}
		if len(values) > 200 {
			return operations.Change{}, operations.ErrCapacity
		}
		if err = s.env(ctx, tx, next, &values); err != nil {
			return operations.Change{}, err
		}
		task, err := s.load(ctx, tx, next)
		return s.snapshot(task), err
	})
}

func (s *Service) Flag(ctx context.Context, request operations.Request, id string, revision int64, kind string, value bool) (operations.Receipt, error) {
	if kind != "enabled" && kind != "pinned" {
		return operations.Receipt{}, ErrUnsupported
	}
	reason := ""
	if kind == "enabled" && !value {
		reason = "task_disabled_before_start"
	}
	return s.existing(ctx, request, "tasks."+kind, id, revision, map[string]bool{kind: value}, reason, func(ctx context.Context, tx *sql.Tx, current Task) (operations.Change, error) {
		if s.scheduler == nil && kind == "enabled" && value && !current.Enabled && current.Cron != "" {
			return operations.Change{}, ErrUnsupported
		}
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET "+kind+"=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?", value, s.currentTime().UTC().Format(time.RFC3339Nano), id, revision)
		if err != nil {
			return operations.Change{}, err
		}
		task, err := s.load(ctx, tx, id)
		return s.snapshot(task), err
	})
}
