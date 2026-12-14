package tasks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"fls-go/internal/operations"
)

func (s *Service) RegisterPreviews(bulk bool) error {
	kinds := []string{"tasks.create", "tasks.update", "tasks.delete", "tasks.copy", "tasks.enabled", "tasks.pinned"}
	for _, kind := range kinds {
		if err := s.ops.RegisterPreview(kind, s.preview); err != nil {
			return err
		}
	}
	if err := s.registerCollectionPreviews(); err != nil {
		return err
	}
	if bulk {
		if err := s.ops.RegisterPreview("tasks.bulk", s.previewBulk); err != nil {
			return err
		}
	}
	return s.ops.RegisterPreview("tasks.file-references.update", s.previewFileReferenceUpdate)
}

func taskIntent(kind, id string, revision int64, options any) (operations.Intent, error) {
	data, err := json.Marshal(options)
	if err != nil {
		return operations.Intent{}, ErrInvalid
	}
	intent := operations.Intent{Kind: kind, ResourceType: "task", Options: data}
	if kind != "tasks.create" {
		intent.Revisions = map[string]int64{id: revision}
		if kind != "tasks.copy" {
			intent.ResourceID = id
		}
	}
	return intent, nil
}

func previewOptions(data json.RawMessage, value any) error {
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	if operations.ValidateObject(data) != nil {
		return ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil {
		return ErrInvalid
	}
	return nil
}

func (s *Service) loadVersion(ctx context.Context, tx *sql.Tx, id string, revision int64) (Task, error) {
	task, err := s.load(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	if task.Revision != revision {
		return Task{}, ErrStale
	}
	return task, nil
}

func (s *Service) deletable(ctx context.Context, tx *sql.Tx, id string) error {
	var busy bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM runs WHERE task_id=? AND slot_released=0)", id).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return ErrBusy
	}
	return nil
}

func (s *Service) previewDeletable(ctx context.Context, tx *sql.Tx, id string) error {
	if s.runner == nil {
		return s.deletable(ctx, tx, id)
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs WHERE task_id=? AND slot_released=0 AND
        (status NOT IN ('queued','delaying','retry_wait') OR NOT EXISTS(SELECT 1 FROM run_submissions WHERE run_id=runs.id)))`, id).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return ErrBusy
	}
	return nil
}

func previewInputEffects(input Input, current *Task, creating bool) map[string]any {
	enabled, pinned := true, false
	mode := "set"
	keys := make([]string, 0)
	if current != nil {
		enabled, pinned = current.Enabled, current.Pinned
		mode = "preserve"
		for key := range current.EnvSet {
			keys = append(keys, key)
		}
	}
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	if input.Pinned != nil {
		pinned = *input.Pinned
	}
	if input.Env != nil {
		mode = "replace"
		keys = keys[:0]
		for key := range *input.Env {
			keys = append(keys, key)
		}
	}
	if creating {
		mode = "set"
	}
	sort.Strings(keys)
	return map[string]any{
		"name": input.Name, "remark": input.Remark, "command": input.Command, "cron": input.Cron,
		"config_path": input.ConfigPath, "collection_id": input.CollectionID, "proxy_id": input.ProxyID,
		"enabled": enabled, "pinned": pinned, "notify": input.Notify, "random_delay": input.RandomDelay, "retry": input.Retry,
		"environment": map[string]any{"mode": mode, "keys": keys, "count": len(keys)},
	}
}

func sortedEnvKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (s *Service) preview(ctx context.Context, tx *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
	if len(request.Versions) != 0 {
		return operations.PreviewDetails{}, ErrInvalid
	}
	id := ""
	var revision int64
	if request.Kind == "tasks.create" {
		if len(request.Targets) != 0 || len(request.Revisions) != 0 {
			return operations.PreviewDetails{}, ErrInvalid
		}
	} else {
		if len(request.Targets) != 1 || !validID(request.Targets[0]) || len(request.Revisions) != 1 {
			return operations.PreviewDetails{}, ErrInvalid
		}
		id = request.Targets[0]
		revision = request.Revisions[id]
		if revision < 1 {
			return operations.PreviewDetails{}, ErrInvalid
		}
	}
	var options any
	effects := make(map[string]any)
	var input Input
	switch request.Kind {
	case "tasks.create", "tasks.update":
		if err := previewOptions(request.Options, &input); err != nil {
			return operations.PreviewDetails{}, err
		}
		var err error
		input, err = normalize(input)
		if err != nil {
			return operations.PreviewDetails{}, err
		}
		options = input
		effects["task"] = previewInputEffects(input, nil, request.Kind == "tasks.create")
		effects["scheduler_apply"] = "scheduler_pending"
	case "tasks.delete":
		if err := previewOptions(request.Options, &struct{}{}); err != nil {
			return operations.PreviewDetails{}, err
		}
		options = map[string]any{}
		effects["history_retained"] = true
	case "tasks.copy":
		var copy struct {
			Name string `json:"name"`
		}
		if previewOptions(request.Options, &copy) != nil || !text(copy.Name, 200, true) {
			return operations.PreviewDetails{}, ErrInvalid
		}
		options = map[string]string{"source_id": id, "name": copy.Name}
		effects["name"] = copy.Name
		effects["new_identity"] = true
	case "tasks.enabled", "tasks.pinned":
		var flags struct {
			Enabled *bool `json:"enabled"`
			Pinned  *bool `json:"pinned"`
		}
		if previewOptions(request.Options, &flags) != nil {
			return operations.PreviewDetails{}, ErrInvalid
		}
		if request.Kind == "tasks.enabled" {
			if flags.Enabled == nil || flags.Pinned != nil {
				return operations.PreviewDetails{}, ErrInvalid
			}
			options = map[string]bool{"enabled": *flags.Enabled}
			effects["enabled"] = *flags.Enabled
		} else {
			if flags.Pinned == nil || flags.Enabled != nil {
				return operations.PreviewDetails{}, ErrInvalid
			}
			options = map[string]bool{"pinned": *flags.Pinned}
			effects["pinned"] = *flags.Pinned
		}
	default:
		return operations.PreviewDetails{}, ErrUnsupported
	}
	intent, err := taskIntent(request.Kind, id, revision, options)
	if err != nil {
		return operations.PreviewDetails{}, err
	}
	item := operations.PreviewItem{ID: id, Revision: revision, Name: input.Name, CanApply: true}
	if request.Kind == "tasks.create" {
		if err := s.refs(ctx, tx, input); err != nil {
			return operations.PreviewDetails{}, err
		}
	} else {
		task, err := s.loadVersion(ctx, tx, id, revision)
		if err != nil {
			return operations.PreviewDetails{}, err
		}
		item.Name = task.Name
		switch request.Kind {
		case "tasks.update":
			if s.scheduler == nil && task.Cron != "" && !task.Enabled && input.Enabled != nil && *input.Enabled {
				return operations.PreviewDetails{}, ErrUnsupported
			}
			effects["task"] = previewInputEffects(input, &task, false)
			if err := s.refs(ctx, tx, input); err != nil {
				return operations.PreviewDetails{}, err
			}
		case "tasks.delete":
			if err := s.previewDeletable(ctx, tx, id); err != nil {
				return operations.PreviewDetails{}, err
			}
		case "tasks.copy":
			effects["source"] = task
			effects["environment"] = map[string]any{"mode": "copied_and_reencrypted", "keys": sortedEnvKeys(task.EnvSet), "count": len(task.EnvSet)}
		case "tasks.enabled":
			if s.scheduler == nil && task.Cron != "" {
				var flags struct {
					Enabled *bool `json:"enabled"`
				}
				if previewOptions(request.Options, &flags) != nil || flags.Enabled == nil || *flags.Enabled && !task.Enabled {
					return operations.PreviewDetails{}, ErrUnsupported
				}
			}
		}
	}
	return operations.PreviewDetails{Intent: intent, Items: []operations.PreviewItem{item}, Effects: effects}, nil
}

func (s *Service) previewBulk(ctx context.Context, tx *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
	if len(request.Versions) != 0 {
		return operations.PreviewDetails{}, ErrInvalid
	}
	var input Bulk
	var options struct {
		Action       string  `json:"action"`
		CollectionID *string `json:"collection_id"`
	}
	if err := previewOptions(request.Options, &options); err != nil {
		return operations.PreviewDetails{}, err
	}
	input.Action = options.Action
	input.CollectionID = options.CollectionID
	seen := make(map[string]bool)
	for _, id := range request.Targets {
		input.Items = append(input.Items, BulkItem{ID: id, Revision: request.Revisions[id]})
		seen[id] = true
	}
	if len(seen) != len(request.Revisions) {
		return operations.PreviewDetails{}, ErrInvalid
	}
	intent, err := BulkIntent(input)
	if err != nil {
		return operations.PreviewDetails{}, err
	}
	if err = json.Unmarshal(intent.Options, &input); err != nil {
		return operations.PreviewDetails{}, err
	}
	items := make([]operations.PreviewItem, 0, len(input.Items))
	for _, target := range input.Items {
		var item operations.PreviewItem
		var err error
		if input.Action == "move" || input.Action == "remove" {
			item, err = s.previewTaskMembership(ctx, tx, target, input.Action, *input.CollectionID)
		} else {
			kind := "tasks." + input.Action
			var option any = map[string]any{}
			switch input.Action {
			case "enable", "disable":
				kind = "tasks.enabled"
				option = map[string]bool{"enabled": input.Action == "enable"}
			case "pin", "unpin":
				kind = "tasks.pinned"
				option = map[string]bool{"pinned": input.Action == "pin"}
			}
			data, _ := json.Marshal(option)
			var detail operations.PreviewDetails
			detail, err = s.preview(ctx, tx, operations.PreviewRequest{Kind: kind, Targets: []string{target.ID}, Revisions: map[string]int64{target.ID: target.Revision}, Options: data})
			if err == nil {
				item = detail.Items[0]
			}
		}
		if err == nil {
			items = append(items, item)
			continue
		}
		item = operations.PreviewItem{ID: target.ID, Revision: target.Revision}
		switch {
		case errors.Is(err, operations.ErrNotFound):
			item.Code = "not_found"
		case errors.Is(err, ErrStale):
			item.Code = "stale_revision"
		case errors.Is(err, ErrBusy):
			item.Code = "resource_busy"
		case errors.Is(err, ErrCollectionConflict):
			item.Code = "collection_conflict"
		case errors.Is(err, ErrUnsupported):
			item.Code = "unsupported_operation"
		case errors.Is(err, ErrInvalid):
			item.Code = "invalid_request"
		default:
			return operations.PreviewDetails{}, err
		}
		items = append(items, item)
	}
	effects := map[string]any{"action": input.Action, "total": len(items)}
	if input.CollectionID != nil {
		effects["collection_id"] = *input.CollectionID
		effects["tasks_retained"] = true
		effects["runs_retained"] = true
	}
	return operations.PreviewDetails{Intent: intent, Items: items, Effects: effects}, nil
}
