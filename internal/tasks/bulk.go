package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

func BulkIntent(input Bulk) (operations.Intent, error) {
	if len(input.Items) == 0 || len(input.Items) > 100 {
		return operations.Intent{}, ErrInvalid
	}
	switch input.Action {
	case "enable", "disable", "pin", "unpin", "copy", "delete":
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
	type itemResult struct {
		ID          string `json:"id"`
		State       string `json:"state"`
		RequestID   string `json:"request_id"`
		OperationID string `json:"operation_id,omitempty"`
		Code        string `json:"code,omitempty"`
	}
	results := make([]itemResult, 0, len(input.Items))
	applied, failed := 0, 0
	cancelled := false
	uncertain := false
	for _, item := range input.Items {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		digest := sha256.Sum256([]byte(job.ID + "\x00" + item.ID))
		key := hex.EncodeToString(digest[:16])
		request := operations.Request{Principal: job.Principal, RequestID: key, Key: key}
		var receipt operations.Receipt
		var err error
		switch input.Action {
		case "copy":
			receipt, err = s.Copy(ctx, request, item.ID, item.Revision, "")
		case "delete":
			receipt, err = s.Delete(ctx, request, item.ID, item.Revision)
		default:
			kind := "pinned"
			if input.Action == "enable" || input.Action == "disable" {
				kind = "enabled"
			}
			receipt, err = s.Flag(ctx, request, item.ID, item.Revision, kind, input.Action == "enable" || input.Action == "pin")
		}
		row := itemResult{ID: item.ID, State: "succeeded", RequestID: key, OperationID: receipt.ID}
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
