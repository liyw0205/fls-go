package envmanage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrInvalid = errors.New("invalid environment variable")
	ErrStale   = errors.New("environment variable revision changed")
	ErrExists  = errors.New("environment variable already exists")
)

var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Variable struct {
	Key       string    `json:"key"`
	ValueSet  bool      `json:"value_set"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
	GroupID   *string   `json:"group_id"`
}

type Input struct {
	Value    string `json:"value"`
	Revision int64  `json:"revision"`
	SetGroup bool   `json:"-"`
	GroupID  string `json:"-"`
}

type Service struct {
	database *store.Store
	ops      *operations.Service
}

func New(database *store.Store, receipts *operations.Service) *Service {
	return &Service{database: database, ops: receipts}
}

func validKey(key string) bool {
	return utf8.ValidString(key) && len(key) <= 200 && keyPattern.MatchString(key)
}

func validValue(value string) bool {
	return utf8.ValidString(value) && len(value) <= 16<<10 && !strings.ContainsRune(value, 0)
}

func load(ctx context.Context, tx *sql.Tx, key string) (Variable, error) {
	var result Variable
	var updated string
	var group sql.NullString
	err := tx.QueryRowContext(ctx, "SELECT key,revision,updated_at,group_id FROM environment WHERE key=?", key).Scan(&result.Key, &result.Revision, &updated, &group)
	if errors.Is(err, sql.ErrNoRows) {
		return Variable{}, operations.ErrNotFound
	}
	if err != nil {
		return Variable{}, err
	}
	if !validKey(result.Key) || result.Revision < 1 {
		return Variable{}, operations.ErrCorrupt
	}
	result.ValueSet = true
	if group.Valid && group.String != "" {
		value := group.String
		result.GroupID = &value
	}
	result.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Variable{}, operations.ErrCorrupt
	}
	return result, nil
}

func (s *Service) List(ctx context.Context) ([]Variable, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT key,revision,updated_at,group_id FROM environment ORDER BY key LIMIT 2001")
	if err != nil {
		return nil, err
	}
	items := make([]Variable, 0)
	for rows.Next() {
		var item Variable
		var updated string
		var group sql.NullString
		if err := rows.Scan(&item.Key, &item.Revision, &updated, &group); err != nil {
			rows.Close()
			return nil, err
		}
		if !validKey(item.Key) || item.Revision < 1 {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		item.ValueSet = true
		if group.Valid && group.String != "" {
			value := group.String
			item.GroupID = &value
		}
		item.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		items = append(items, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(items) > 2000 {
		return nil, operations.ErrCapacity
	}
	return items, tx.Commit()
}

func (s *Service) Write(ctx context.Context, request operations.Request, key string, input Input) (operations.Receipt, error) {
	if !validKey(key) || input.Revision < 0 || !validValue(input.Value) {
		return operations.Receipt{}, ErrInvalid
	}
	kind := "environment.update"
	if input.Revision == 0 {
		kind = "environment.create"
	}
	// The secret participates in the digest but is never stored in operation evidence.
	options, _ := json.Marshal(map[string]string{"value": input.Value})
	request.Intent = operations.Intent{Kind: kind, ResourceType: "environment", ResourceID: key, Revisions: map[string]int64{"environment": input.Revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := load(ctx, tx, key)
		if input.Revision == 0 {
			if err == nil {
				return operations.Change{}, ErrExists
			}
			if !errors.Is(err, operations.ErrNotFound) {
				return operations.Change{}, err
			}
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM environment").Scan(&count); err != nil {
				return operations.Change{}, err
			}
			if count >= 2000 {
				return operations.Change{}, operations.ErrCapacity
			}
		} else {
			if err != nil {
				return operations.Change{}, err
			}
			if current.Revision != input.Revision {
				return operations.Change{}, ErrStale
			}
		}
		var groupValue any
		if input.SetGroup && input.GroupID != "" {
			if err := requireGroup(ctx, tx, input.GroupID); err != nil {
				return operations.Change{}, err
			}
			groupValue = input.GroupID
		}
		ciphertext, err := s.database.SealSecret("environment", key, "value", []byte(input.Value))
		if err != nil {
			return operations.Change{}, err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if input.Revision == 0 {
			if _, err = tx.ExecContext(ctx, "INSERT INTO environment(key,value_cipher,revision,updated_at,group_id) VALUES(?,?,coalesce((SELECT revision FROM environment_retired_revisions WHERE key=?),0)+1,?,?)", key, ciphertext, key, now, groupValue); err != nil {
				return operations.Change{}, err
			}
		} else if input.SetGroup {
			if _, err = tx.ExecContext(ctx, "UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=?,group_id=? WHERE key=? AND revision=?", ciphertext, now, groupValue, key, input.Revision); err != nil {
				return operations.Change{}, err
			}
		} else if _, err = tx.ExecContext(ctx, "UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=? WHERE key=? AND revision=?", ciphertext, now, key, input.Revision); err != nil {
			return operations.Change{}, err
		}
		item, err := load(ctx, tx, key)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"variable": item})
		return operations.Change{ResourceID: &key, Result: result}, nil
	})
}

func (s *Service) Delete(ctx context.Context, request operations.Request, key string, revision int64) (operations.Receipt, error) {
	if !validKey(key) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = operations.Intent{Kind: "environment.delete", ResourceType: "environment", ResourceID: key, Revisions: map[string]int64{"environment": revision}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := load(ctx, tx, key)
		if err != nil {
			return operations.Change{}, err
		}
		if current.Revision != revision {
			return operations.Change{}, ErrStale
		}
		// Keep the generation across deletion so old confirmations cannot hit a recreated key.
		if _, err := tx.ExecContext(ctx, "INSERT INTO environment_retired_revisions(key,revision) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET revision=max(revision,excluded.revision)", key, revision); err != nil {
			return operations.Change{}, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM environment WHERE key=? AND revision=?", key, revision); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"key": key, "deleted": true})
		return operations.Change{ResourceID: &key, Result: result}, nil
	})
}
