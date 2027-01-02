package envmanage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"fls-go/internal/operations"
)

type BatchItem struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

type BatchInput struct {
	Action  string      `json:"action"`
	Items   []BatchItem `json:"items"`
	GroupID *string     `json:"group_id"`
}

var variableIDPattern = regexp.MustCompile(`^env_[0-9a-f]{32}$`)

func (s *Service) Batch(ctx context.Context, request operations.Request, input BatchInput) (operations.Receipt, error) {
	if len(input.Items) == 0 || len(input.Items) > 2000 || (input.Action != "move" && input.Action != "delete") ||
		(input.GroupID != nil && (input.Action != "move" || !validGroupID(*input.GroupID))) {
		return operations.Receipt{}, ErrInvalid
	}
	seen := make(map[string]bool, len(input.Items))
	for _, item := range input.Items {
		if !variableIDPattern.MatchString(item.ID) || item.Revision < 1 || seen[item.ID] {
			return operations.Receipt{}, ErrInvalid
		}
		seen[item.ID] = true
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: "environment.batch." + input.Action, ResourceType: "environment", ResourceID: "batch", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if input.GroupID != nil {
			if err := requireGroup(ctx, tx, *input.GroupID); err != nil {
				return operations.Change{}, err
			}
		}
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		for _, item := range input.Items {
			var key string
			var slot int
			var err error
			if input.Action == "delete" {
				err = tx.QueryRowContext(ctx, "DELETE FROM environment WHERE id=? AND revision=? RETURNING key,slot", item.ID, item.Revision).Scan(&key, &slot)
			} else {
				err = tx.QueryRowContext(ctx, "UPDATE environment SET group_id=?,updated_at=?,revision=revision+1 WHERE id=? AND revision=? RETURNING key", input.GroupID, now, item.ID, item.Revision).Scan(&key)
			}
			if errors.Is(err, sql.ErrNoRows) {
				return operations.Change{}, ErrStale
			}
			if err != nil {
				return operations.Change{}, err
			}
			if input.Action == "delete" && slot == 0 {
				if _, err = tx.ExecContext(ctx, "INSERT INTO environment_retired_revisions(key,revision) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET revision=max(revision,excluded.revision)", key, item.Revision); err != nil {
					return operations.Change{}, err
				}
			}
		}
		result, _ := json.Marshal(map[string]any{"action": input.Action, "count": len(input.Items), "group_id": input.GroupID})
		return operations.Change{ResourceID: strPtr("batch"), Result: result}, nil
	})
}
