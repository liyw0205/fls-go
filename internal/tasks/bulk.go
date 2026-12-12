package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

type bulkItemResult struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	RequestID   string `json:"request_id"`
	OperationID string `json:"operation_id,omitempty"`
	Code        string `json:"code,omitempty"`
}

type bulkResult struct {
	Items       []bulkItemResult `json:"items"`
	Total       int              `json:"total"`
	Applied     int              `json:"applied"`
	Failed      int              `json:"failed"`
	Cancelled   bool             `json:"cancelled"`
	Unprocessed int              `json:"unprocessed"`
}

func bulkRequestID(jobID, taskID string) string {
	digest := sha256.Sum256([]byte(jobID + "\x00" + taskID))
	return hex.EncodeToString(digest[:16])
}

func bulkItemIntent(input Bulk, item BulkItem) (operations.Intent, error) {
	switch input.Action {
	case "enable", "disable":
		return taskIntent("tasks.enabled", item.ID, item.Revision, map[string]bool{"enabled": input.Action == "enable"})
	case "pin", "unpin":
		return taskIntent("tasks.pinned", item.ID, item.Revision, map[string]bool{"pinned": input.Action == "pin"})
	case "copy":
		return taskIntent("tasks.copy", item.ID, item.Revision, map[string]string{"source_id": item.ID, "name": ""})
	case "delete":
		return taskIntent("tasks.delete", item.ID, item.Revision, map[string]any{})
	case "move", "remove":
		if input.CollectionID == nil {
			return operations.Intent{}, ErrInvalid
		}
		return taskMembershipIntent(item, input.Action, *input.CollectionID)
	default:
		return operations.Intent{}, ErrUnsupported
	}
}

func BulkIntent(input Bulk) (operations.Intent, error) {
	if len(input.Items) == 0 || len(input.Items) > 100 {
		return operations.Intent{}, ErrInvalid
	}
	switch input.Action {
	case "enable", "disable", "pin", "unpin", "copy", "delete":
		if input.CollectionID != nil {
			return operations.Intent{}, ErrInvalid
		}
	case "move", "remove":
		if input.CollectionID == nil || !validID(*input.CollectionID) {
			return operations.Intent{}, ErrInvalid
		}
	default:
		return operations.Intent{}, ErrUnsupported
	}
	seen := make(map[string]int64)
	items := make([]BulkItem, 0, len(input.Items))
	for _, item := range input.Items {
		if !validID(item.ID) || item.Revision < 1 {
			return operations.Intent{}, ErrInvalid
		}
		if revision, ok := seen[item.ID]; ok {
			if revision != item.Revision {
				return operations.Intent{}, ErrInvalid
			}
			continue
		}
		seen[item.ID] = item.Revision
		items = append(items, item)
	}
	input.Items = items
	data, _ := json.Marshal(input)
	return operations.Intent{Kind: "tasks.bulk", ResourceType: "task_batch", Revisions: seen, Options: data}, nil
}

func (s *Service) BulkHandler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	var input Bulk
	if json.Unmarshal(job.Input, &input) != nil {
		return operations.Change{}, ErrInvalid
	}
	intent, err := BulkIntent(input)
	if err != nil {
		return operations.Change{}, err
	}
	if err = json.Unmarshal(intent.Options, &input); err != nil {
		return operations.Change{}, err
	}
	results := make([]bulkItemResult, 0, len(input.Items))
	applied, failed := 0, 0
	cancelled := false
	uncertain := false
	for _, item := range input.Items {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		key := bulkRequestID(job.ID, item.ID)
		request := operations.Request{Principal: job.Principal, RequestID: key, Key: key}
		var receipt operations.Receipt
		var err error
		switch input.Action {
		case "copy":
			receipt, err = s.Copy(ctx, request, item.ID, item.Revision, "")
		case "delete":
			receipt, err = s.Delete(ctx, request, item.ID, item.Revision)
		case "move", "remove":
			receipt, err = s.changeTaskMembership(ctx, request, item, input.Action, *input.CollectionID)
		default:
			kind := "pinned"
			if input.Action == "enable" || input.Action == "disable" {
				kind = "enabled"
			}
			receipt, err = s.Flag(ctx, request, item.ID, item.Revision, kind, input.Action == "enable" || input.Action == "pin")
		}
		row := bulkItemResult{ID: item.ID, State: "succeeded", RequestID: key, OperationID: receipt.ID}
		if err != nil {
			failed++
			row.State = "failed"
			switch {
			case errors.Is(err, ErrStale):
				row.Code = "stale_revision"
			case errors.Is(err, ErrBusy):
				row.Code = "resource_busy"
			case errors.Is(err, operations.ErrNotFound):
				row.Code = "not_found"
			case errors.Is(err, ErrCollectionConflict):
				row.Code = "collection_conflict"
			case errors.Is(err, ErrUnsupported):
				row.Code = "unsupported_operation"
			case errors.Is(err, ErrInvalid):
				row.Code = "invalid_request"
			case errors.Is(err, operations.ErrCapacity):
				row.Code = "maintenance_required"
			default:
				row.State = "unknown"
				row.Code = "storage_busy"
				uncertain = true
			}
		} else {
			applied++
		}
		results = append(results, row)
		state, _ := json.Marshal(map[string]int{"processed": len(results), "total": len(input.Items), "applied": applied, "failed": failed})
		if err = progress(state); err != nil {
			if ctx.Err() != nil {
				cancelled = true
				break
			}
			return operations.Change{}, err
		}
	}
	state := "succeeded"
	if failed > 0 {
		state = "partial"
		if applied == 0 {
			state = "failed"
		}
	}
	if cancelled {
		if applied > 0 || failed > 0 {
			state = "partial"
		} else {
			state = "cancelled"
		}
	}
	if uncertain {
		state = "unknown"
	}
	result, _ := json.Marshal(map[string]any{"items": results, "total": len(input.Items), "applied": applied, "failed": failed, "cancelled": cancelled, "unprocessed": len(input.Items) - len(results)})
	return operations.Change{State: state, Result: result}, nil
}

func (s *Service) ReconcileBulk(ctx context.Context, tx *sql.Tx, job jobs.Job, action string) (operations.Change, error) {
	if tx == nil {
		return operations.Change{}, operations.ErrInvalid
	}
	if job.Kind != "tasks.bulk" || action != "verify" && action != "confirm_applied" && action != "confirm_not_applied" {
		return operations.Change{}, operations.ErrUnsupported
	}
	var input Bulk
	if operations.ValidateObject(job.Input) != nil || json.Unmarshal(job.Input, &input) != nil {
		return operations.Change{}, operations.ErrCorrupt
	}
	intent, err := BulkIntent(input)
	if err != nil || !bytes.Equal(intent.Options, job.Input) {
		return operations.Change{}, operations.ErrCorrupt
	}
	if err = json.Unmarshal(intent.Options, &input); err != nil {
		return operations.Change{}, operations.ErrCorrupt
	}

	var previous bulkResult
	decoder := json.NewDecoder(bytes.NewReader(job.Result))
	decoder.DisallowUnknownFields()
	if operations.ValidateObject(job.Result) != nil || decoder.Decode(&previous) != nil {
		return operations.Change{}, operations.ErrCorrupt
	}
	if previous.Total != 0 && previous.Total != len(input.Items) || len(previous.Items) > len(input.Items) || previous.Applied < 0 || previous.Failed < 0 || previous.Unprocessed < 0 {
		return operations.Change{}, operations.ErrCorrupt
	}
	inputItems := make(map[string]BulkItem, len(input.Items))
	for _, item := range input.Items {
		inputItems[item.ID] = item
	}
	old := make(map[string]bulkItemResult, len(previous.Items))
	oldApplied, oldFailed := 0, 0
	for _, item := range previous.Items {
		_, exists := inputItems[item.ID]
		if !exists || old[item.ID].ID != "" || item.RequestID != bulkRequestID(job.ID, item.ID) || item.State != "succeeded" && item.State != "failed" && item.State != "unknown" {
			return operations.Change{}, operations.ErrCorrupt
		}
		if item.State == "succeeded" {
			if item.OperationID == "" || item.Code != "" {
				return operations.Change{}, operations.ErrCorrupt
			}
			oldApplied++
		} else {
			if item.OperationID != "" {
				return operations.Change{}, operations.ErrCorrupt
			}
			if _, err := operations.Digest("admin", operations.Intent{Kind: item.Code, ResourceType: "job"}); err != nil {
				return operations.Change{}, operations.ErrCorrupt
			}
			oldFailed++
		}
		old[item.ID] = item
	}
	if previous.Total == 0 {
		if !bytes.Equal(job.Result, []byte(`{}`)) {
			return operations.Change{}, operations.ErrCorrupt
		}
	} else if previous.Applied != oldApplied || previous.Failed != oldFailed || previous.Unprocessed != previous.Total-len(previous.Items) {
		return operations.Change{}, operations.ErrCorrupt
	}

	result := bulkResult{Items: make([]bulkItemResult, 0, len(input.Items)), Total: len(input.Items)}
	// Task writes and completion receipts commit together; never apply this rule to external effects.
	for _, item := range input.Items {
		key := bulkRequestID(job.ID, item.ID)
		var operationID string
		err = tx.QueryRowContext(ctx, "SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?", job.Principal, key).Scan(&operationID)
		applied := false
		switch {
		case errors.Is(err, sql.ErrNoRows):
			err = nil
		case err != nil:
			return operations.Change{}, err
		default:
			itemIntent, intentErr := bulkItemIntent(input, item)
			if intentErr != nil {
				return operations.Change{}, operations.ErrCorrupt
			}
			digest, digestErr := operations.Digest(job.Principal, itemIntent)
			if digestErr != nil {
				return operations.Change{}, operations.ErrCorrupt
			}
			receipt, getErr := s.ops.GetTx(ctx, tx, job.Principal, operationID)
			if getErr != nil {
				if errors.Is(getErr, operations.ErrNotFound) {
					return operations.Change{}, operations.ErrCorrupt
				}
				return operations.Change{}, getErr
			}
			if receipt.RequestID != key || receipt.IntentHash != digest || receipt.Kind != itemIntent.Kind || receipt.ResourceType != "task" || receipt.ResourceID == nil || receipt.State != "succeeded" {
				return operations.Change{}, operations.ErrCorrupt
			}
			if input.Action == "copy" {
				var copied struct {
					Task struct {
						ID string `json:"id"`
					} `json:"task"`
				}
				if json.Unmarshal(receipt.Result, &copied) != nil || copied.Task.ID != *receipt.ResourceID || !validID(copied.Task.ID) || copied.Task.ID == item.ID {
					return operations.Change{}, operations.ErrCorrupt
				}
			} else if *receipt.ResourceID != item.ID {
				return operations.Change{}, operations.ErrCorrupt
			}
			if (input.Action == "move" || input.Action == "remove") && !validMembershipReceipt(receipt.Result, item, input.Action, *input.CollectionID) {
				return operations.Change{}, operations.ErrCorrupt
			}
			applied = true
		}
		prior, hadPrior := old[item.ID]
		if applied {
			if hadPrior && prior.State == "succeeded" && prior.OperationID != "" && prior.OperationID != operationID {
				return operations.Change{}, operations.ErrCorrupt
			}
			result.Items = append(result.Items, bulkItemResult{ID: item.ID, State: "succeeded", RequestID: key, OperationID: operationID})
			result.Applied++
			continue
		}
		if hadPrior && (prior.State == "succeeded" || prior.OperationID != "") {
			return operations.Change{}, operations.ErrCorrupt
		}
		row := bulkItemResult{ID: item.ID, State: "failed", RequestID: key, Code: "not_applied"}
		if hadPrior && prior.State == "failed" && prior.Code != "" {
			if _, codeErr := operations.Digest("admin", operations.Intent{Kind: prior.Code, ResourceType: "job"}); codeErr != nil {
				return operations.Change{}, operations.ErrCorrupt
			}
			row.Code = prior.Code
		}
		result.Items = append(result.Items, row)
		result.Failed++
	}
	if action == "confirm_applied" && result.Applied != result.Total || action == "confirm_not_applied" && result.Applied != 0 {
		return operations.Change{}, operations.ErrTransition
	}
	state := "partial"
	code, message := "partial_applied", "Some task transactions have durable completion receipts"
	switch {
	case result.Applied == result.Total:
		state, code, message = "succeeded", "", ""
	case result.Applied == 0:
		state, code, message = "failed", "not_applied", "No task transaction has a durable completion receipt"
	}
	result.Cancelled = job.CancelRequested || previous.Cancelled
	result.Unprocessed = 0
	encoded, err := json.Marshal(result)
	if err != nil {
		return operations.Change{}, err
	}
	return operations.Change{State: state, Code: code, Message: message, Result: encoded}, nil
}
