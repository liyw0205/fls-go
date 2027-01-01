package envmanage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
)

type ImportItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ImportInput struct {
	Text     string       `json:"text"`
	Items    []ImportItem `json:"items"`
	Conflict string       `json:"conflict"`
	GroupID  *string      `json:"group_id"`
}

type ImportResultItem struct {
	Key      string `json:"key"`
	State    string `json:"state"`
	Revision int64  `json:"revision"`
}

type ImportResult struct {
	Items   []ImportResultItem `json:"items"`
	Created int                `json:"created"`
	Updated int                `json:"updated"`
	Skipped int                `json:"skipped"`
}

type ExportItem struct {
	Key   string
	Value string
}

func (s *Service) resolveImportItems(input ImportInput) ([]ImportItem, error) {
	var items []ImportItem
	if len(input.Items) > 0 {
		items = input.Items
	} else if strings.TrimSpace(input.Text) != "" {
		parsed, err := ParseEnvText(input.Text)
		if err != nil {
			return nil, ErrInvalid
		}
		items = parsed
	}
	if len(items) == 0 {
		return nil, ErrInvalid
	}
	if len(items) > 2000 {
		return nil, operations.ErrCapacity
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !validKey(item.Key) || !validValue(item.Value) || !utf8.ValidString(item.Value) || seen[item.Key] {
			return nil, ErrInvalid
		}
		seen[item.Key] = true
	}
	return items, nil
}

func normalizeConflict(value string) (string, error) {
	switch value {
	case "", "skip":
		return "skip", nil
	case "overwrite":
		return "overwrite", nil
	default:
		return "", ErrInvalid
	}
}

func (s *Service) Import(ctx context.Context, request operations.Request, input ImportInput) (operations.Receipt, error) {
	items, err := s.resolveImportItems(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	conflict, err := normalizeConflict(input.Conflict)
	if err != nil {
		return operations.Receipt{}, err
	}
	groupID := ""
	if input.GroupID != nil {
		groupID = strings.TrimSpace(*input.GroupID)
		if groupID != "" && !validGroupID(groupID) {
			return operations.Receipt{}, ErrInvalid
		}
	}
	// Never persist values in operation intent or result; only action facts.
	options, _ := json.Marshal(map[string]any{"conflict": conflict, "group_id": groupID, "count": len(items)})
	request.Intent = operations.Intent{Kind: "environment.import", ResourceType: "environment", ResourceID: "import", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if groupID != "" {
			if err := requireGroup(ctx, tx, groupID); err != nil {
				return operations.Change{}, operations.ErrInvalid
			}
		}
		result := ImportResult{Items: make([]ImportResultItem, 0, len(items))}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		var groupValue any
		if groupID != "" {
			groupValue = groupID
		}
		for _, item := range items {
			current, err := load(ctx, tx, item.Key)
			exists := err == nil
			if err != nil && !errors.Is(err, operations.ErrNotFound) {
				return operations.Change{}, err
			}
			if exists && conflict == "skip" {
				result.Skipped++
				result.Items = append(result.Items, ImportResultItem{Key: item.Key, State: "skipped", Revision: current.Revision})
				continue
			}
			if !exists {
				var count int
				if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM environment").Scan(&count); err != nil {
					return operations.Change{}, err
				}
				if count >= 2000 {
					return operations.Change{}, operations.ErrCapacity
				}
			}
			ciphertext, err := s.database.SealSecret("environment", item.Key, "value", []byte(item.Value))
			if err != nil {
				return operations.Change{}, err
			}
			if !exists {
				if _, err := tx.ExecContext(ctx, "INSERT INTO environment(key,value_cipher,revision,updated_at,group_id) VALUES(?,?,coalesce((SELECT revision FROM environment_retired_revisions WHERE key=?),0)+1,?,?)", item.Key, ciphertext, item.Key, now, groupValue); err != nil {
					return operations.Change{}, err
				}
				result.Created++
			} else if groupID != "" {
				if _, err := tx.ExecContext(ctx, "UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=?,group_id=? WHERE key=? AND revision=?", ciphertext, now, groupValue, item.Key, current.Revision); err != nil {
					return operations.Change{}, err
				}
				result.Updated++
			} else {
				if _, err := tx.ExecContext(ctx, "UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=? WHERE key=? AND revision=?", ciphertext, now, item.Key, current.Revision); err != nil {
					return operations.Change{}, err
				}
				result.Updated++
			}
			updated, err := load(ctx, tx, item.Key)
			if err != nil {
				return operations.Change{}, err
			}
			state := "created"
			if exists {
				state = "updated"
			}
			result.Items = append(result.Items, ImportResultItem{Key: item.Key, State: state, Revision: updated.Revision})
		}
		encoded, _ := json.Marshal(result)
		return operations.Change{ResourceID: strPtr("import"), Result: encoded}, nil
	})
}

func strPtr(value string) *string { return &value }

// Export reads current variables and decrypts values only in memory. When
// includeValues is false the values are skipped entirely.
func (s *Service) Export(ctx context.Context, groupID string, includeValues bool) ([]ImportItem, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	query := "SELECT key,value_cipher FROM environment ORDER BY key LIMIT 2001"
	args := []any{}
	if groupID != "" {
		if !validGroupID(groupID) {
			return nil, ErrInvalid
		}
		query = "SELECT key,value_cipher FROM environment WHERE group_id=? ORDER BY key LIMIT 2001"
		args = append(args, groupID)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	items := make([]ImportItem, 0)
	for rows.Next() {
		var key string
		var cipher []byte
		if err := rows.Scan(&key, &cipher); err != nil {
			rows.Close()
			return nil, err
		}
		if !validKey(key) {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		value := ""
		if includeValues {
			plain, err := s.database.OpenSecret("environment", key, "value", cipher)
			if err != nil {
				plain, err = s.database.OpenSecret("environment", "global", key, cipher)
			}
			if err != nil || !utf8.Valid(plain) || strings.ContainsRune(string(plain), 0) {
				rows.Close()
				return nil, operations.ErrCorrupt
			}
			value = string(plain)
		}
		items = append(items, ImportItem{Key: key, Value: value})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(items) > 2000 {
		return nil, operations.ErrCapacity
	}
	return items, tx.Commit()
}

// RecordExport stores an operation receipt that records only the exported
// keys and settings, never the plaintext values. The caller streams the
// plaintext separately through Export.
func (s *Service) RecordExport(ctx context.Context, request operations.Request, groupID string, includeValues bool) (operations.Receipt, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID != "" && !validGroupID(groupID) {
		return operations.Receipt{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]any{"group_id": groupID, "include_values": includeValues})
	request.Intent = operations.Intent{Kind: "environment.export", ResourceType: "environment", ResourceID: "export", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if groupID != "" {
			if err := requireGroup(ctx, tx, groupID); err != nil {
				return operations.Change{}, operations.ErrInvalid
			}
		}
		query := "SELECT key FROM environment ORDER BY key LIMIT 2001"
		args := []any{}
		if groupID != "" {
			query = "SELECT key FROM environment WHERE group_id=? ORDER BY key LIMIT 2001"
			args = append(args, groupID)
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return operations.Change{}, err
		}
		keys := make([]string, 0)
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return operations.Change{}, err
			}
			if !validKey(key) {
				rows.Close()
				return operations.Change{}, operations.ErrCorrupt
			}
			keys = append(keys, key)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return operations.Change{}, err
		}
		if len(keys) > 2000 {
			return operations.Change{}, operations.ErrCapacity
		}
		result, _ := json.Marshal(map[string]any{"keys": keys, "count": len(keys), "include_values": includeValues, "group_id": groupID})
		return operations.Change{ResourceID: strPtr("export"), Result: result}, nil
	})
}
