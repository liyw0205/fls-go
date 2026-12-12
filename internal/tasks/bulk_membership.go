package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

type taskMembershipResult struct {
	Member               CollectionMemberResult `json:"member"`
	PreviousCollectionID *string                `json:"previous_collection_id"`
}

func taskMembershipIntent(item BulkItem, action, collectionID string) (operations.Intent, error) {
	if !validID(item.ID) || item.Revision < 1 || !validID(collectionID) || action != "move" && action != "remove" {
		return operations.Intent{}, ErrInvalid
	}
	return taskIntent("tasks.collection", item.ID, item.Revision, struct {
		Action       string `json:"action"`
		CollectionID string `json:"collection_id"`
	}{action, collectionID})
}

func (s *Service) membershipCandidate(ctx context.Context, tx *sql.Tx, task Task, action, collectionID string) (CollectionMemberResult, error) {
	if _, err := s.loadCollection(ctx, tx, collectionID); err != nil {
		return CollectionMemberResult{}, err
	}
	member := CollectionMemberResult{ID: task.ID, Revision: task.Revision, State: "unchanged"}
	if action == "move" {
		member.CollectionID = &collectionID
		if task.CollectionID == nil || *task.CollectionID != collectionID {
			member.State = "moved"
		}
	} else if task.CollectionID != nil {
		if *task.CollectionID != collectionID {
			return CollectionMemberResult{}, ErrCollectionConflict
		}
		member.State = "removed"
	}
	return member, nil
}

func (s *Service) previewTaskMembership(ctx context.Context, tx *sql.Tx, item BulkItem, action, collectionID string) (operations.PreviewItem, error) {
	task, err := s.loadVersion(ctx, tx, item.ID, item.Revision)
	if err != nil {
		return operations.PreviewItem{}, err
	}
	if _, err := s.membershipCandidate(ctx, tx, task, action, collectionID); err != nil {
		return operations.PreviewItem{}, err
	}
	return operations.PreviewItem{ID: task.ID, Name: task.Name, Revision: task.Revision, CanApply: true}, nil
}

func (s *Service) changeTaskMembership(ctx context.Context, request operations.Request, item BulkItem, action, collectionID string) (operations.Receipt, error) {
	intent, err := taskMembershipIntent(item, action, collectionID)
	if err != nil {
		return operations.Receipt{}, err
	}
	request.Intent = intent
	changed := false
	execute := func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			task, err := s.loadVersion(ctx, tx, item.ID, item.Revision)
			if err != nil {
				return operations.Change{}, err
			}
			member, err := s.membershipCandidate(ctx, tx, task, action, collectionID)
			if err != nil {
				return operations.Change{}, err
			}
			if member.State != "unchanged" {
				result, err := tx.ExecContext(ctx, `UPDATE tasks SET collection_id=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, member.CollectionID, time.Now().UTC().Format(time.RFC3339Nano), item.ID, item.Revision)
				if err != nil {
					return operations.Change{}, err
				}
				count, err := result.RowsAffected()
				if err != nil || count != 1 {
					return operations.Change{}, errors.Join(err, ErrStale)
				}
				member.Revision++
			}
			data, err := json.Marshal(taskMembershipResult{Member: member, PreviousCollectionID: task.CollectionID})
			changed = err == nil && member.State != "unchanged"
			return operations.Change{ResourceID: &item.ID, Result: data}, err
		})
	}
	var receipt operations.Receipt
	if s.runner != nil {
		receipt, err = s.runner.WithTaskChange(execute)
	} else {
		receipt, err = execute(nil)
	}
	if err == nil && changed && s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, err
}

func validMembershipReceipt(data json.RawMessage, item BulkItem, action, collectionID string) bool {
	var result taskMembershipResult
	var fields, memberFields map[string]json.RawMessage
	if previewOptions(data, &result) != nil || json.Unmarshal(data, &fields) != nil || len(fields) != 2 || fields["previous_collection_id"] == nil ||
		json.Unmarshal(fields["member"], &memberFields) != nil || len(memberFields) != 4 || memberFields["collection_id"] == nil {
		return false
	}
	member, previous := result.Member, result.PreviousCollectionID
	if member.ID != item.ID || member.Revision < 1 || previous != nil && !validID(*previous) {
		return false
	}
	if action == "move" {
		if member.CollectionID == nil || *member.CollectionID != collectionID {
			return false
		}
		return member.State == "unchanged" && previous != nil && *previous == collectionID && member.Revision == item.Revision ||
			member.State == "moved" && (previous == nil || *previous != collectionID) && member.Revision == item.Revision+1
	}
	if action != "remove" || member.CollectionID != nil {
		return false
	}
	return member.State == "unchanged" && previous == nil && member.Revision == item.Revision ||
		member.State == "removed" && previous != nil && *previous == collectionID && member.Revision == item.Revision+1
}
