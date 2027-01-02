package subscriptions

import (
	"context"
	"database/sql"
	"encoding/json"

	"fls-go/internal/operations"
)

type HistoryPage struct {
	Items    []HistoryItem `json:"items"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
	Total    int           `json:"total"`
}

type SyncProgress struct {
	Phase string `json:"phase"`
	Found *int   `json:"found,omitempty"`
}

type HistoryItem struct {
	ID              string        `json:"id"`
	Trigger         string        `json:"trigger"`
	Status          string        `json:"status"`
	Progress        *SyncProgress `json:"progress"`
	Result          *SyncResult   `json:"result"`
	Code            string        `json:"code"`
	Message         string        `json:"message"`
	CancelRequested bool          `json:"cancel_requested"`
	CreatedAt       string        `json:"created_at"`
	UpdatedAt       string        `json:"updated_at"`
	RequestID       string        `json:"request_id,omitempty"`
	OperationID     string        `json:"operation_id,omitempty"`
	Version         string        `json:"version,omitempty"`
}

// History shares scheduled outcomes with the panel. Only the original manual
// submitter can follow a receipt or use a version for cancellation.
func (s *Service) History(ctx context.Context, principal, id string, page, size int) (HistoryPage, error) {
	if principal == "" || !idPattern.MatchString(id) || page < 1 || page > 1000000 || size < 1 || size > 100 {
		return HistoryPage{}, ErrInvalid
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HistoryPage{}, err
	}
	defer tx.Rollback()
	if _, err = s.loadTx(ctx, tx, id); err != nil {
		return HistoryPage{}, err
	}
	result := HistoryPage{Items: make([]HistoryItem, 0, size), Page: page, PageSize: size}
	const where = ` WHERE j.kind=? AND j.resource_type='subscription' AND j.resource_id=? AND j.principal IN (?, 'scheduler')`
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM jobs j"+where, SyncKind, id, principal).Scan(&result.Total); err != nil {
		return HistoryPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT j.id,j.principal='scheduler',j.status,j.progress_json,j.result_json,
		j.code,j.message,j.cancel_requested,j.created_at,j.updated_at,coalesce(r.request_id,''),j.operation_id,j.version
		FROM jobs j LEFT JOIN operation_requests r ON r.principal=j.principal AND r.operation_id=j.operation_id AND r.original=1`+where+`
		ORDER BY j.created_at DESC,j.id DESC LIMIT ? OFFSET ?`, SyncKind, id, principal, size, (page-1)*size)
	if err != nil {
		return HistoryPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item HistoryItem
		var scheduled bool
		var progress, summary []byte
		if err := rows.Scan(&item.ID, &scheduled, &item.Status, &progress, &summary, &item.Code, &item.Message, &item.CancelRequested, &item.CreatedAt, &item.UpdatedAt, &item.RequestID, &item.OperationID, &item.Version); err != nil {
			return HistoryPage{}, err
		}
		item.Trigger = "manual"
		if scheduled {
			item.Trigger = "scheduled"
			item.RequestID, item.OperationID, item.Version = "", "", ""
		}
		if len(progress) > 0 && json.Unmarshal(progress, &item.Progress) != nil {
			return HistoryPage{}, operations.ErrCorrupt
		}
		if item.Status == "succeeded" || item.Status == "partial" {
			if json.Unmarshal(summary, &item.Result) != nil || item.Result == nil || item.Result.SubscriptionID != id {
				return HistoryPage{}, operations.ErrCorrupt
			}
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return HistoryPage{}, err
	}
	return result, tx.Commit()
}
