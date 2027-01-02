package subscriptions

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/tasks"
)

// SetTaskService links the task service used to reconcile managed tasks.
func (s *Service) SetTaskService(service *tasks.Service) {
	s.tasks = service
}

// SetQueue links the background job queue used to submit sync jobs.
func (s *Service) SetQueue(queue *jobs.Service) {
	s.queue = queue
}

func syncRequestID(subID string, scheduledAt time.Time) string {
	sum := sha256.Sum256([]byte(SyncKind + "|" + subID + "|" + scheduledAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:16])
}

func requestIDFromString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func syncInput(subID string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"subscription_id": subID})
	return data
}

// SubmitSync queues one sync job. scheduledAt is the planned trigger time for
// cron-driven runs and zero for manual runs (manual runs keep request.RequestID).
func (s *Service) SubmitSync(ctx context.Context, request operations.Request, id string, scheduledAt time.Time) (jobs.Submission, error) {
	if s.queue == nil || s.tasks == nil {
		return jobs.Submission{}, ErrInvalid
	}
	if !idPattern.MatchString(id) {
		return jobs.Submission{}, ErrInvalid
	}
	item, err := s.Get(ctx, id)
	if err != nil {
		return jobs.Submission{}, err
	}
	if !scheduledAt.IsZero() {
		if !item.Enabled || item.Cron == "" {
			return jobs.Submission{}, ErrInvalid
		}
		request.RequestID = syncRequestID(id, scheduledAt)
		request.Key = request.RequestID
	}
	if !operations.ValidRequestID(request.RequestID) {
		return jobs.Submission{}, operations.ErrInvalid
	}
	if request.Key == "" {
		request.Key = request.RequestID
	}
	request.Intent = operations.Intent{
		Kind:         SyncKind,
		ResourceType: "subscription",
		Options:      syncInput(id),
	}
	return s.queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		if err := checkIdle(ctx, tx, id); err != nil {
			return nil, nil, err
		}
		return syncInput(id), &id, nil
	})
}

type syncJobInput struct {
	SubscriptionID string `json:"subscription_id"`
}

func (s *Service) Handler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	if s.tasks == nil {
		return operations.Change{State: "failed", Code: "unavailable", Message: "订阅同步服务不可用"}, nil
	}
	var input syncJobInput
	if json.Unmarshal(job.Input, &input) != nil || !idPattern.MatchString(input.SubscriptionID) {
		return operations.Change{State: "failed", Code: "invalid_input", Message: "订阅同步参数无效"}, nil
	}
	item, err := s.Get(ctx, input.SubscriptionID)
	if err != nil {
		if ctx.Err() != nil {
			return s.cancelled(ctx, input.SubscriptionID), nil
		}
		if errors.Is(err, ErrInvalid) || errors.Is(err, operations.ErrNotFound) {
			return operations.Change{State: "failed", Code: "subscription_missing", Message: "订阅不存在或已删除"}, nil
		}
		return operations.Change{}, err
	}
	summary, err := s.runSync(ctx, item, job.ID, progress)
	if err != nil {
		if ctx.Err() != nil {
			return s.cancelled(ctx, item.ID), nil
		}
		message := boundedMessage(err)
		_ = s.markStatus(ctx, item.ID, "failed", message)
		code := "sync_failed"
		switch {
		case errors.Is(err, ErrTarget):
			code = "target_conflict"
		case errors.Is(err, ErrInvalid):
			code = "invalid_input"
		}
		return operations.Change{State: "failed", Code: code, Message: message}, nil
	}
	result, _ := json.Marshal(summary)
	return operations.Change{State: "succeeded", Result: result}, nil
}

func (s *Service) cancelled(ctx context.Context, id string) operations.Change {
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	const message = "订阅同步已取消"
	_ = s.markStatus(durable, id, "cancelled", message)
	return operations.Change{State: "cancelled", Code: "cancelled", Message: message}
}

func boundedMessage(err error) string {
	message := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, err.Error()))
	if len(message) > 400 {
		message = strings.ToValidUTF8(message[:400], "")
	}
	if message == "" {
		message = "订阅同步失败"
	}
	return message
}

func (s *Service) markStatus(ctx context.Context, id, status, message string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.DB.ExecContext(ctx, "UPDATE subscriptions SET last_synced_at=?, last_status=?, last_message=? WHERE id=?", now, status, message, id)
	return err
}

// desiredKey assigns a stable per-subscription name key, disambiguating
// duplicate names inside one repository.
func desiredKey(seen map[string]int, name string) string {
	seen[name]++
	if seen[name] == 1 {
		return name
	}
	return fmt.Sprintf("%s #%d", name, seen[name])
}

func extensionAllowed(allowed map[string]bool, command, sourceFile string) bool {
	if len(allowed) == 0 {
		return true
	}
	ext := ""
	base := sourceFile
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	if idx := strings.LastIndex(base, "."); idx > 0 {
		ext = strings.ToLower(base[idx+1:])
		if ext != "" && allowed[ext] {
			return true
		}
	}
	for _, token := range strings.FieldsFunc(command, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '"' || r == '\'' || r == ';' || r == '&' || r == '|'
	}) {
		if idx := strings.LastIndex(token, "."); idx > 0 && idx < len(token)-1 {
			candidate := strings.ToLower(token[idx+1:])
			if scanScriptExts[candidate] || allowed[candidate] {
				return allowed[candidate]
			}
		}
	}
	// No identifiable script (e.g. a dependency install step): keep it.
	return true
}

func (s *Service) runSync(ctx context.Context, item Subscription, jobID string, progress jobs.Progress) (SyncResult, error) {
	result := SyncResult{SubscriptionID: item.ID, Path: item.TargetDir}
	scriptsRoot := filepath.Join(s.dataDir, "scripts")
	if progress != nil {
		_ = progress(json.RawMessage(`{"phase":"pull"}`))
	}
	repoRoot, scanDir, baseRel, head, err := s.pullRepository(ctx, item, scriptsRoot)
	if err != nil {
		return result, err
	}
	result.Head = head
	if progress != nil {
		_ = progress(json.RawMessage(`{"phase":"discover"}`))
	}
	allowed := extensionSet(item.Extensions)
	var discovered []discoveredTask
	if item.UseTaskJSON {
		jsonPath, data, findErr := findTasksJSON(repoRoot)
		if findErr != nil {
			return result, findErr
		}
		if len(data) > 0 {
			listBase, relErr := filepath.Rel(scriptsRoot, filepath.Dir(jsonPath))
			if relErr != nil {
				return result, relErr
			}
			listBase = filepath.ToSlash(listBase)
			parsed, parseErr := parseTasksJSON(data, listBase, scriptsRoot)
			if parseErr != nil {
				return result, fmt.Errorf("%w: %v", ErrInvalid, parseErr)
			}
			if len(parsed) > 0 {
				discovered = parsed
				result.Source = "tasks_json"
				baseRel = listBase
			}
		}
	}
	if len(discovered) == 0 {
		// Qinglong repositories declare tasks either as parallel arrays in a
		// sample/task file or as name/cron comments inside each script.
		discovered, result.Source, err = scanRepository(ctx, scanDir, baseRel, scriptsRoot, allowed)
		if err != nil {
			return result, err
		}
	}
	result.Found = len(discovered)

	patterns := make(map[string]*regexp.Regexp, 3)
	for _, pattern := range []string{item.Whitelist, item.Blacklist, item.Dependence} {
		if pattern == "" {
			continue
		}
		patterns[pattern], err = regexp.Compile(pattern)
		if err != nil {
			return result, ErrInvalid
		}
	}
	whitelist, blacklist, dependence := patterns[item.Whitelist], patterns[item.Blacklist], patterns[item.Dependence]
	seen := map[string]int{}
	filtered := make([]discoveredTask, 0, len(discovered))
	keys := make([]string, 0, len(discovered))
	for _, task := range discovered {
		var targets []string
		if whitelist != nil || blacklist != nil || dependence != nil {
			targets = filterLabels(task, baseRel)
		}
		if matchesPattern(targets, dependence) {
			// Qinglong copies dependency files without scheduling them; the panel
			// still copies them with the repository, it just never tasks them.
			result.Dependence++
			if len(result.DependenceFiles) < 50 {
				file := declaredScriptRel(task.Command, baseRel)
				if file == "" {
					file = strings.TrimPrefix(task.SourceFile, baseRel+"/")
				}
				result.DependenceFiles = append(result.DependenceFiles, file)
			}
			continue
		}
		if !matchesFilter(targets, whitelist, blacklist) || !extensionAllowed(allowed, task.Command, task.SourceFile) {
			result.Skipped++
			if len(result.FilteredNames) < 50 {
				result.FilteredNames = append(result.FilteredNames, task.Name)
			}
			continue
		}
		filtered = append(filtered, task)
		keys = append(keys, desiredKey(seen, task.Name))
	}
	result.Matched = len(filtered)
	if len(filtered) > 300 {
		return result, fmt.Errorf("%w: 订阅匹配任务超过 300 个", ErrInvalid)
	}
	if progress != nil {
		_ = progress(json.RawMessage(`{"phase":"reconcile","found":` + fmt.Sprint(len(discovered)) + `}`))
	}

	now := s.now().UTC().Format(time.RFC3339Nano)
	options := map[string]any{"subscription_id": item.ID}
	requestID := requestIDFromString("subscriptions.sync-tasks|" + jobID)
	request := operations.Request{
		Principal: "service",
		RequestID: requestID,
		Key:       requestID,
	}
	_, err = s.tasks.WithSubscriptionTasks(ctx, request, "subscriptions.sync-tasks", options, func(ctx context.Context, tx *sql.Tx) (any, error) {
		return s.reconcileTx(ctx, tx, item, filtered, keys, &result, now)
	})
	return result, err
}

func syncStatus(result *SyncResult) (string, string) {
	status := "success"
	message := fmt.Sprintf("新增 %d，更新 %d，删除 %d，未变 %d，过滤 %d", result.Created, result.Updated, result.Deleted, result.Unchanged, result.Skipped)
	if result.Dependence > 0 {
		message += fmt.Sprintf("，依赖文件 %d", result.Dependence)
	}
	if result.BusySkipped > 0 {
		status = "partial"
		message += fmt.Sprintf("，占用跳过 %d", result.BusySkipped)
	}
	if len(result.Warnings) > 0 {
		message += "；" + strings.Join(result.Warnings, "；")
	}
	if len(message) > 1000 {
		message = strings.ToValidUTF8(message[:1000], "")
	}
	return status, message
}

func (s *Service) reconcileTx(ctx context.Context, tx *sql.Tx, item Subscription, desired []discoveredTask, keys []string, result *SyncResult, now string) (any, error) {
	rows, err := tx.QueryContext(ctx, "SELECT task_id, remote_name FROM subscription_tasks WHERE subscription_id=?", item.ID)
	if err != nil {
		return nil, err
	}
	existing := map[string]string{}
	ids := []string{}
	for rows.Next() {
		var taskID, remote string
		if err := rows.Scan(&taskID, &remote); err != nil {
			rows.Close()
			return nil, err
		}
		existing[remote] = taskID
		ids = append(ids, taskID)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	current := map[string]tasks.Task{}
	if len(ids) > 0 {
		loaded, err := s.tasks.LoadTasksByIDsTx(ctx, tx, ids)
		if err != nil {
			return nil, err
		}
		current = loaded
	}
	wanted := map[string]bool{}
	for index, task := range desired {
		key := keys[index]
		wanted[key] = true
		var configPath *string
		if path := task.ConfigPath; path != "" {
			if files.ValidPath(path) {
				configPath = &path
			} else if len(result.Warnings) < 20 {
				result.Warnings = append(result.Warnings, "任务 "+task.Name+" 的配置文件路径无效，已忽略")
			}
		}
		if task.Cron != "" && scheduler.Validate(task.Cron, time.UTC) != nil {
			if len(result.Warnings) < 20 {
				result.Warnings = append(result.Warnings, "任务 "+task.Name+" 的定时表达式无效，已设为手动触发")
			}
			task.Cron = ""
		} else if fields := strings.Fields(task.Cron); len(fields) >= 5 && fields[len(fields)-3] != "*" && fields[len(fields)-1] != "*" && len(result.Warnings) < 20 {
			result.Warnings = append(result.Warnings, "任务 "+task.Name+" 同时限制日期和星期，面板仅在两者都匹配时执行")
		}
		if configPath != nil {
			task.ConfigPath = *configPath
		} else {
			task.ConfigPath = ""
		}
		if taskID, ok := existing[key]; ok {
			row, exists := current[taskID]
			if !exists {
				if !item.AutoAdd {
					result.Unchanged++
					continue
				}
				created, createErr := s.createManagedTx(ctx, tx, item, key, task, configPath)
				if createErr != nil {
					return nil, createErr
				}
				delete(existing, key)
				existing[key] = created
				result.Created++
				continue
			}
			if !managedChanged(row, task, item.CollectionID, item.ProxyID) {
				result.Unchanged++
				if _, err := tx.ExecContext(ctx, "UPDATE subscription_tasks SET last_seen=?, source_file=? WHERE subscription_id=? AND task_id=?", now, task.SourceFile, item.ID, taskID); err != nil {
					return nil, err
				}
				continue
			}
			if err := s.tasks.UpdateManagedTaskTx(ctx, tx, row, task.Name, task.Remark, task.Command, task.Cron, configPath, item.CollectionID, item.ProxyID); err != nil {
				if errors.Is(err, tasks.ErrStale) {
					result.Unchanged++
					continue
				}
				return nil, err
			}
			result.Updated++
			if _, err := tx.ExecContext(ctx, "UPDATE subscription_tasks SET remote_name=?, source_file=?, last_seen=? WHERE subscription_id=? AND task_id=?", key, task.SourceFile, now, item.ID, taskID); err != nil {
				return nil, err
			}
			continue
		}
		if !item.AutoAdd {
			result.Skipped++
			if len(result.FilteredNames) < 50 {
				result.FilteredNames = append(result.FilteredNames, task.Name)
			}
			continue
		}
		created, createErr := s.createManagedTx(ctx, tx, item, key, task, configPath)
		if createErr != nil {
			return nil, createErr
		}
		existing[key] = created
		result.Created++
	}
	for key, taskID := range existing {
		if wanted[key] {
			continue
		}
		if !item.AutoRemove {
			result.Unchanged++
			continue
		}
		if err := s.tasks.DeleteManagedTaskTx(ctx, tx, taskID); err != nil {
			if errors.Is(err, tasks.ErrBusy) {
				result.BusySkipped++
				if len(result.BusyNames) < 50 {
					result.BusyNames = append(result.BusyNames, key)
				}
				continue
			}
			return nil, err
		}
		result.Deleted++
	}
	sort.Strings(result.BusyNames)
	// Commit the status alongside the task changes. Late cancellation must
	// not report an already committed reconciliation as cancelled.
	status, message := syncStatus(result)
	_, err = tx.ExecContext(ctx, "UPDATE subscriptions SET last_synced_at=?,last_status=?,last_message=? WHERE id=?", now, status, message, item.ID)
	return *result, err
}

func (s *Service) createManagedTx(ctx context.Context, tx *sql.Tx, item Subscription, key string, task discoveredTask, configPath *string) (string, error) {
	enabled := item.TaskEnabled
	if task.Enabled != nil {
		enabled = *task.Enabled
	}
	input := tasks.Input{
		Name:         task.Name,
		Remark:       task.Remark,
		Command:      task.Command,
		Cron:         task.Cron,
		ConfigPath:   configPath,
		CollectionID: item.CollectionID,
		ProxyID:      item.ProxyID,
		Enabled:      &enabled,
		Notify:       tasks.Notify{Mode: "none"},
		RandomDelay:  tasks.Delay{Mode: "none"},
		Retry:        tasks.Retry{IntervalSeconds: 60},
	}
	taskID, err := s.tasks.CreateTaskTx(ctx, tx, input)
	if err != nil {
		return "", err
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "INSERT INTO subscription_tasks(subscription_id,task_id,remote_name,source_file,last_seen) VALUES(?,?,?,?,?)", item.ID, taskID, key, task.SourceFile, now); err != nil {
		return "", err
	}
	return taskID, nil
}

func managedChanged(row tasks.Task, task discoveredTask, collectionID, proxyID *string) bool {
	if row.Name != task.Name || row.Remark != task.Remark || row.Command != task.Command || row.Cron != task.Cron {
		return true
	}
	rowConfig := ""
	if row.ConfigPath != nil {
		rowConfig = *row.ConfigPath
	}
	if rowConfig != task.ConfigPath {
		return true
	}
	return !samePtr(row.CollectionID, collectionID) || !samePtr(row.ProxyID, proxyID)
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// filterLabels lists the strings a whitelist/blacklist/dependence pattern is
// matched against. Qinglong patterns are written against the script path inside
// the repository (for example "GLaDOS/GLaDOS.py" or "notify.py"), while the panel
// also knows the task name and the full command, so all of them are offered.
func filterLabels(task discoveredTask, baseRel string) []string {
	labels := []string{task.Name, task.Command}
	prefix := strings.Trim(baseRel, "/") + "/"
	appendPath := func(value string) {
		value = filepath.ToSlash(strings.TrimSpace(value))
		if value == "" {
			return
		}
		if strings.HasPrefix(value, prefix) {
			value = strings.TrimPrefix(value, prefix)
		}
		for _, candidate := range labels {
			if candidate == value {
				return
			}
		}
		labels = append(labels, value)
		if base := filepath.Base(value); base != value {
			labels = append(labels, base)
		}
	}
	appendPath(task.SourceFile)
	appendPath(declaredScriptRel(task.Command, ""))
	if target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(task.Command), "task ")); target != "" {
		if fields := strings.Fields(target); len(fields) > 0 {
			appendPath(fields[0])
		}
	}
	return labels
}
