package tasks

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"fls-go/internal/operations"
)

var ErrCollectionConflict = errors.New("task belongs to a different collection")

type CollectionInput struct {
	Name   string `json:"name"`
	Remark string `json:"remark"`
}

type CollectionMembers struct {
	TaskIDs       []string         `json:"task_ids"`
	TaskRevisions map[string]int64 `json:"task_revisions"`
}

type CollectionMemberResult struct {
	ID           string  `json:"id"`
	Revision     int64   `json:"revision"`
	CollectionID *string `json:"collection_id"`
	State        string  `json:"state"`
}

func normalizeCollection(input CollectionInput) (CollectionInput, error) {
	if !collectionText(input.Name, 200, false) || !collectionText(input.Remark, 2000, true) {
		return CollectionInput{}, ErrInvalid
	}
	return input, nil
}

func normalizeMembers(input CollectionMembers) (CollectionMembers, error) {
	if len(input.TaskIDs) == 0 || len(input.TaskIDs) > 100 || len(input.TaskRevisions) != len(input.TaskIDs) {
		return CollectionMembers{}, ErrInvalid
	}
	ids := append([]string(nil), input.TaskIDs...)
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validID(id) || seen[id] || input.TaskRevisions[id] < 1 {
			return CollectionMembers{}, ErrInvalid
		}
		seen[id] = true
	}
	sort.Strings(ids)
	versions := make(map[string]int64, len(ids))
	for _, id := range ids {
		versions[id] = input.TaskRevisions[id]
	}
	return CollectionMembers{TaskIDs: ids, TaskRevisions: versions}, nil
}

func collectionIntent(kind, id string, revision int64, options any) (operations.Intent, error) {
	data, err := json.Marshal(options)
	if err != nil {
		return operations.Intent{}, ErrInvalid
	}
	intent := operations.Intent{Kind: kind, ResourceType: "collection", ResourceID: id, Options: data}
	if id != "" {
		intent.Revisions = map[string]int64{id: revision}
	}
	return intent, nil
}

func collectionChange(collection Collection) operations.Change {
	data, _ := json.Marshal(map[string]any{"collection": collection, "saved": true})
	return operations.Change{ResourceID: &collection.ID, Result: data}
}

func (s *Service) loadCollection(ctx context.Context, tx *sql.Tx, id string) (Collection, error) {
	result, err := scanCollection(tx.QueryRowContext(ctx, `SELECT `+collectionColumns+` FROM collections c WHERE c.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, operations.ErrNotFound
	}
	return result, err
}

func (s *Service) loadCollectionVersion(ctx context.Context, tx *sql.Tx, id string, revision int64) (Collection, error) {
	result, err := s.loadCollection(ctx, tx, id)
	if err != nil {
		return Collection{}, err
	}
	if result.Revision != revision {
		return Collection{}, ErrStale
	}
	return result, nil
}

func (s *Service) CreateCollection(ctx context.Context, request operations.Request, input CollectionInput) (operations.Receipt, error) {
	input, err := normalizeCollection(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	request.Intent, err = collectionIntent("collections.create", "", 0, input)
	if err != nil {
		return operations.Receipt{}, err
	}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return operations.Change{}, err
		}
		id, now := "collection_"+hex.EncodeToString(random[:]), time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, `INSERT INTO collections(id,name,remark,created_at,updated_at) VALUES(?,?,?,?,?)`, id, input.Name, input.Remark, now, now); err != nil {
			return operations.Change{}, err
		}
		collection, err := s.loadCollection(ctx, tx, id)
		return collectionChange(collection), err
	})
}

func (s *Service) changeCollection(ctx context.Context, request operations.Request, kind, id string, revision int64, options any, affectsTasks bool, apply func(context.Context, *sql.Tx, Collection) (operations.Change, bool, error)) (operations.Receipt, error) {
	if !validID(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	intent, err := collectionIntent(kind, id, revision, options)
	if err != nil {
		return operations.Receipt{}, err
	}
	request.Intent = intent
	changed := false
	execute := func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			collection, err := s.loadCollectionVersion(ctx, tx, id, revision)
			if err != nil {
				return operations.Change{}, err
			}
			change, taskChange, err := apply(ctx, tx, collection)
			changed = err == nil && taskChange
			return change, err
		})
	}
	var receipt operations.Receipt
	if affectsTasks && s.runner != nil {
		receipt, err = s.runner.WithTaskChange(execute)
	} else {
		receipt, err = execute(nil)
	}
	if err == nil && changed && affectsTasks && s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, err
}

func (s *Service) UpdateCollection(ctx context.Context, request operations.Request, id string, revision int64, input CollectionInput) (operations.Receipt, error) {
	input, err := normalizeCollection(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	return s.changeCollection(ctx, request, "collections.update", id, revision, input, false, func(ctx context.Context, tx *sql.Tx, _ Collection) (operations.Change, bool, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE collections SET name=?,remark=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, input.Name, input.Remark, time.Now().UTC().Format(time.RFC3339Nano), id, revision); err != nil {
			return operations.Change{}, false, err
		}
		collection, err := s.loadCollection(ctx, tx, id)
		return collectionChange(collection), false, err
	})
}

func (s *Service) DeleteCollection(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	return s.changeCollection(ctx, request, "collections.delete", id, revision, struct{}{}, true, func(ctx context.Context, tx *sql.Tx, collection Collection) (operations.Change, bool, error) {
		// Membership triggers protect the collection version across every task writer.
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET collection_id=NULL,revision=revision+1,updated_at=? WHERE collection_id=?`, time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
			return operations.Change{}, false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM collections WHERE id=?`, id); err != nil {
			return operations.Change{}, false, err
		}
		data, _ := json.Marshal(map[string]any{"collection_id": id, "deleted": true, "tasks_retained": true, "detached": collection.TaskCount})
		return operations.Change{ResourceID: &id, Result: data}, collection.TaskCount > 0, nil
	})
}

func (s *Service) memberCandidates(ctx context.Context, tx *sql.Tx, id string, input CollectionMembers, add bool) ([]CollectionMemberResult, error) {
	items := make([]CollectionMemberResult, 0, len(input.TaskIDs))
	for _, taskID := range input.TaskIDs {
		task, err := s.loadVersion(ctx, tx, taskID, input.TaskRevisions[taskID])
		if err != nil {
			return nil, err
		}
		if task.CollectionID != nil && *task.CollectionID != id {
			return nil, ErrCollectionConflict
		}
		state := "unchanged"
		if add && task.CollectionID == nil {
			state = "added"
		} else if !add && task.CollectionID != nil {
			state = "removed"
		}
		items = append(items, CollectionMemberResult{ID: task.ID, Revision: task.Revision, CollectionID: task.CollectionID, State: state})
	}
	return items, nil
}

func (s *Service) ChangeCollectionMembers(ctx context.Context, request operations.Request, id string, revision int64, input CollectionMembers, add bool) (operations.Receipt, error) {
	input, err := normalizeMembers(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	kind := "collections.members.remove"
	if add {
		kind = "collections.members.add"
	}
	return s.changeCollection(ctx, request, kind, id, revision, input, true, func(ctx context.Context, tx *sql.Tx, _ Collection) (operations.Change, bool, error) {
		items, err := s.memberCandidates(ctx, tx, id, input, add)
		if err != nil {
			return operations.Change{}, false, err
		}
		applied := 0
		for i := range items {
			item := &items[i]
			if item.State == "unchanged" {
				continue
			}
			var target *string
			if add {
				target = &id
			}
			result, err := tx.ExecContext(ctx, `UPDATE tasks SET collection_id=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, target, time.Now().UTC().Format(time.RFC3339Nano), item.ID, item.Revision)
			if err != nil {
				return operations.Change{}, false, err
			}
			count, err := result.RowsAffected()
			if err != nil || count != 1 {
				return operations.Change{}, false, errors.Join(err, ErrStale)
			}
			item.CollectionID, item.Revision = target, item.Revision+1
			applied++
		}
		collection, err := s.loadCollection(ctx, tx, id)
		if err != nil {
			return operations.Change{}, false, err
		}
		data, _ := json.Marshal(map[string]any{"collection": collection, "items": items, "applied": applied, "skipped": len(items) - applied})
		return operations.Change{ResourceID: &id, Result: data}, applied > 0, nil
	})
}
