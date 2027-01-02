package subscriptions

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"

	"fls-go/internal/operations"
)

var idPattern = regexp.MustCompile(`^sub_[a-f0-9]{32}$`)

func newID(prefix string) (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(value[:]), nil
}

func (s *Service) List(ctx context.Context, page, size int) (Page, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return Page{}, ErrInvalid
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: []Subscription{}, Page: page, PageSize: size}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM subscriptions").Scan(&result.Total); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,repository_url,ref,target_dir,cron,whitelist,blacklist,dependence,extensions,use_task_json,auto_add,auto_remove,enabled,task_enabled,collection_id,proxy_id,remark,revision,last_synced_at,last_status,last_message,next_run_at,created_at,updated_at,(SELECT count(*) FROM subscription_tasks st WHERE st.subscription_id=s.id) FROM subscriptions s ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?`, size, (page-1)*size)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		item, err := scanSub(rows)
		if err != nil {
			rows.Close()
			return result, err
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func (s *Service) Get(ctx context.Context, id string) (Subscription, error) {
	if !idPattern.MatchString(id) {
		return Subscription{}, ErrInvalid
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Subscription{}, err
	}
	defer tx.Rollback()
	item, err := s.loadTx(ctx, tx, id)
	if err != nil {
		return item, err
	}
	return item, tx.Commit()
}

func (s *Service) Create(ctx context.Context, request operations.Request, input Input) (operations.Receipt, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: "subscriptions.create", ResourceType: "subscription", Options: options}
	return s.execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if err := checkRefs(ctx, tx, input); err != nil {
			return operations.Change{}, err
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM subscriptions").Scan(&count); err != nil {
			return operations.Change{}, err
		}
		if count >= maxSubscriptions {
			return operations.Change{}, operations.ErrCapacity
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM subscriptions WHERE target_dir=?)", input.TargetDir).Scan(&exists); err != nil {
			return operations.Change{}, err
		}
		if exists {
			return operations.Change{}, ErrTarget
		}
		id, err := newID("sub_")
		if err != nil {
			return operations.Change{}, err
		}
		next, err := s.nextRun(ctx, tx, input.Cron)
		if err != nil {
			return operations.Change{}, err
		}
		now := s.now().UTC().Format(timeFormat)
		if _, err := tx.ExecContext(ctx, `INSERT INTO subscriptions(id,name,repository_url,ref,target_dir,cron,whitelist,blacklist,dependence,extensions,use_task_json,auto_add,auto_remove,enabled,task_enabled,collection_id,proxy_id,remark,next_run_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, input.Name, input.RepositoryURL, input.Ref, input.TargetDir, input.Cron, input.Whitelist, input.Blacklist, input.Dependence, input.Extensions, input.UseTaskJSON, input.AutoAdd, input.AutoRemove, input.Enabled, input.TaskEnabled, input.CollectionID, input.ProxyID, input.Remark, next, now, now); err != nil {
			return operations.Change{}, err
		}
		item, err := s.loadTx(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"subscription": item})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}

const timeFormat = "2006-01-02T15:04:05.999999999Z07:00"

func checkIdle(ctx context.Context, tx *sql.Tx, id string) error {
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE kind IN (?, 'subscriptions.install') AND status IN ('queued','running') AND json_extract(input_json,'$.subscription_id')=?)`, SyncKind, id).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrActive
	}
	return nil
}

func (s *Service) Update(ctx context.Context, request operations.Request, id string, revision int64, input Input) (operations.Receipt, error) {
	if !idPattern.MatchString(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	input, err := normalizeInput(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: "subscriptions.update", ResourceType: "subscription", ResourceID: id, Revisions: map[string]int64{id: revision}, Options: options}
	return s.execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := s.loadTx(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		if current.Revision != revision {
			return operations.Change{}, ErrStale
		}
		if err := checkIdle(ctx, tx, id); err != nil {
			return operations.Change{}, err
		}
		if err := checkRefs(ctx, tx, input); err != nil {
			return operations.Change{}, err
		}
		var conflict bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM subscriptions WHERE target_dir=? AND id<>?)", input.TargetDir, id).Scan(&conflict); err != nil {
			return operations.Change{}, err
		}
		if conflict {
			return operations.Change{}, ErrTarget
		}
		next, err := s.nextRun(ctx, tx, input.Cron)
		if err != nil {
			return operations.Change{}, err
		}
		now := s.now().UTC().Format(timeFormat)
		_, err = tx.ExecContext(ctx, `UPDATE subscriptions SET name=?,repository_url=?,ref=?,target_dir=?,cron=?,whitelist=?,blacklist=?,dependence=?,extensions=?,use_task_json=?,auto_add=?,auto_remove=?,enabled=?,task_enabled=?,collection_id=?,proxy_id=?,remark=?,next_run_at=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, input.Name, input.RepositoryURL, input.Ref, input.TargetDir, input.Cron, input.Whitelist, input.Blacklist, input.Dependence, input.Extensions, input.UseTaskJSON, input.AutoAdd, input.AutoRemove, input.Enabled, input.TaskEnabled, input.CollectionID, input.ProxyID, input.Remark, next, now, id, revision)
		if err != nil {
			return operations.Change{}, err
		}
		item, err := s.loadTx(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"subscription": item})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}

func (s *Service) Delete(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	if !idPattern.MatchString(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = operations.Intent{Kind: "subscriptions.delete", ResourceType: "subscription", ResourceID: id, Revisions: map[string]int64{id: revision}}
	return s.execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := s.loadTx(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		if current.Revision != revision {
			return operations.Change{}, ErrStale
		}
		if err := checkIdle(ctx, tx, id); err != nil {
			return operations.Change{}, err
		}
		// Detach owned tasks from the subscription so deleting the subscription
		// never silently deletes the user's tasks.
		if _, err := tx.ExecContext(ctx, "DELETE FROM subscription_tasks WHERE subscription_id=?", id); err != nil {
			return operations.Change{}, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM subscriptions WHERE id=? AND revision=?", id, revision); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"id": id, "deleted": true, "tasks_retained": true})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}

func (s *Service) ListManagedTasks(ctx context.Context, id string) ([]ManagedTask, error) {
	if !idPattern.MatchString(id) {
		return nil, ErrInvalid
	}
	rows, err := s.db.DB.QueryContext(ctx, `SELECT st.task_id,t.name,st.remote_name,st.source_file,t.enabled,t.revision,t.cron FROM subscription_tasks st JOIN tasks t ON t.id=st.task_id WHERE st.subscription_id=? ORDER BY t.name,t.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ManagedTask{}
	for rows.Next() {
		var item ManagedTask
		if err := rows.Scan(&item.TaskID, &item.Name, &item.RemoteName, &item.SourceFile, &item.Enabled, &item.Revision, &item.Cron); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// matchesPattern reports whether any filter label of a task matches a single
// regular expression, the rule Qinglong applies to its dependence keywords.
func matchesPattern(targets []string, re *regexp.Regexp) bool {
	if re == nil {
		return false
	}
	for _, target := range targets {
		if re.MatchString(target) {
			return true
		}
	}
	return false
}

func matchesFilter(targets []string, whitelist, blacklist *regexp.Regexp) bool {
	return (whitelist == nil || matchesPattern(targets, whitelist)) && !matchesPattern(targets, blacklist)
}

func (s *Service) parseWhitelist(whitelist, blacklist string) error {
	for _, pattern := range []string{whitelist, blacklist} {
		if pattern != "" {
			if _, err := regexp.Compile(pattern); err != nil {
				return ErrInvalid
			}
		}
	}
	return nil
}

func (s *Service) execute(ctx context.Context, request operations.Request, apply func(context.Context, *sql.Tx) (operations.Change, error)) (operations.Receipt, error) {
	receipt, err := s.ops.Execute(ctx, request, apply)
	if err == nil {
		s.reload()
	}
	return receipt, err
}
