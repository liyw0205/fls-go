package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

// SubscriptionManagedInput is one task a subscription wants to create or
// update. Existing TaskID with Revision pins an exact version; Revision 0 with
// TaskID "" creates a new task.
type SubscriptionManagedInput struct {
	TaskID   string
	Revision int64
	Input    Input
}

// SubscriptionManagedChange summarizes what a subscription reconciliation did.
type SubscriptionManagedChange struct {
	Created   []string `json:"created"`
	Updated   []string `json:"updated"`
	Deleted   []string `json:"deleted"`
	Skipped   []string `json:"skipped"`
	Unchanged int      `json:"unchanged"`
}

// WithSubscriptionTasks runs apply inside the task change coordinator and one
// operation receipt, then refreshes the scheduler once if anything changed.
func (s *Service) WithSubscriptionTasks(ctx context.Context, request operations.Request, kind string, options any, apply func(context.Context, *sql.Tx) (any, error)) (operations.Receipt, error) {
	encoded, err := json.Marshal(options)
	if err != nil {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = operations.Intent{Kind: kind, ResourceType: "subscription", ResourceID: optionsResourceID(options), Options: encoded}
	changed := false
	receipt, err := s.withTaskChange(func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			value, err := apply(ctx, tx)
			if err != nil {
				return operations.Change{}, err
			}
			changed = value != nil
			data, err := json.Marshal(map[string]any{"changed": changed, "detail": value})
			return operations.Change{Result: data}, err
		})
	})
	if err == nil && changed && s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, err
}

func optionsResourceID(options any) string {
	if value, ok := options.(map[string]any); ok {
		if id, ok := value["subscription_id"].(string); ok {
			return id
		}
	}
	return ""
}

// LoadTasksByIDsTx loads tasks with their env presence for reconciliation.
func (s *Service) LoadTasksByIDsTx(ctx context.Context, tx *sql.Tx, ids []string) (map[string]Task, error) {
	result := make(map[string]Task, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	// Old subscriptions may retain more than one batch when auto-remove is off.
	// json_each uses a single bound argument regardless of the number of IDs.
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	const selected = ` IN (SELECT value FROM json_each(?))`
	rows, err := tx.QueryContext(ctx, taskSelect+"WHERE id"+selected, string(encoded))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		result[task.ID] = task
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, ok := result[id]; !ok {
			return nil, operations.ErrNotFound
		}
	}
	rows, err = tx.QueryContext(ctx, "SELECT task_id,key FROM task_env WHERE task_id"+selected, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		env := result[id].EnvSet
		env[key] = true
		if len(env) > 200 {
			return nil, operations.ErrCapacity
		}
	}
	return result, rows.Err()
}

// CreateTaskTx inserts one validated task inside an existing transaction.
func (s *Service) CreateTaskTx(ctx context.Context, tx *sql.Tx, input Input) (string, error) {
	input, err := normalize(input)
	if err != nil {
		return "", err
	}
	if err := s.refs(ctx, tx, input); err != nil {
		return "", err
	}
	id, err := newID()
	if err != nil {
		return "", err
	}
	now := s.currentTime().UTC().Format(time.RFC3339Nano)
	notify, delay, retry := policy(input)
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,name,remark,command,cron,config_path,collection_id,proxy_id,enabled,pinned,notify_json,delay_json,retry_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, input.Name, input.Remark, input.Command, input.Cron, input.ConfigPath, input.CollectionID, input.ProxyID, enabled, false, notify, delay, retry, now, now); err != nil {
		return "", err
	}
	if err := s.env(ctx, tx, id, input.Env); err != nil {
		return "", err
	}
	return id, nil
}

// UpdateManagedTaskTx updates a subscription-owned task while preserving its
// notify/delay/retry policy, manual enabled state and task-level env when the
// subscription only owns name/command/cron/remark/config_path.
func (s *Service) UpdateManagedTaskTx(ctx context.Context, tx *sql.Tx, current Task, name, remark, command, cron string, configPath, collectionID, proxyID *string) error {
	next := Input{Name: name, Remark: remark, Command: command, Cron: cron, ConfigPath: configPath, CollectionID: collectionID, ProxyID: proxyID, Enabled: &current.Enabled, Notify: current.Notify, RandomDelay: current.RandomDelay, Retry: current.Retry}
	next, err := normalize(next)
	if err != nil {
		return err
	}
	if err := s.refs(ctx, tx, next); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET name=?,remark=?,command=?,cron=?,config_path=?,collection_id=?,proxy_id=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, next.Name, next.Remark, next.Command, next.Cron, next.ConfigPath, next.CollectionID, next.ProxyID, s.currentTime().UTC().Format(time.RFC3339Nano), current.ID, current.Revision)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrStale
	}
	return nil
}

// DeleteManagedTaskTx deletes a non-busy subscription-owned task.
func (s *Service) DeleteManagedTaskTx(ctx context.Context, tx *sql.Tx, id string) error {
	if err := s.deletable(ctx, tx, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id=?", id)
	return err
}

// ErrTaskNotDeletable reports a busy task skipped by subscription removal.
func IsTaskNotDeletable(err error) bool { return errors.Is(err, ErrBusy) }
