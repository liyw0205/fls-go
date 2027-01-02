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
	ID        string    `json:"id"`
	Slot      int       `json:"slot"`
	Position  int       `json:"position"`
	Enabled   bool      `json:"enabled"`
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
	now      func() time.Time
}

func New(database *store.Store, receipts *operations.Service) *Service {
	return &Service{database: database, ops: receipts, now: time.Now}
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func validKey(key string) bool {
	return utf8.ValidString(key) && len(key) <= 200 && keyPattern.MatchString(key)
}

func validValue(value string) bool {
	return utf8.ValidString(value) && len(value) <= 16<<10 && !strings.ContainsRune(value, 0)
}

func load(ctx context.Context, tx *sql.Tx, key string) (Variable, error) {
	return scanVariable(tx.QueryRowContext(ctx, variableSelect+" WHERE key=? AND slot=0", key))
}

const variableSelect = "SELECT id,key,revision,updated_at,group_id,slot,position,enabled FROM environment"

func scanVariable(row interface{ Scan(...any) error }) (Variable, error) {
	var result Variable
	var updated string
	var group sql.NullString
	err := row.Scan(&result.ID, &result.Key, &result.Revision, &updated, &group, &result.Slot, &result.Position, &result.Enabled)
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
	return s.list(ctx, false)
}

func (s *Service) ListAccounts(ctx context.Context) ([]Variable, error) {
	return s.list(ctx, true)
}

func (s *Service) list(ctx context.Context, accounts bool) ([]Variable, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, variableSelect+" WHERE ? OR slot=0 ORDER BY key,position,slot,id LIMIT 2001", accounts)
	if err != nil {
		return nil, err
	}
	items := make([]Variable, 0)
	for rows.Next() {
		item, err := scanVariable(rows)
		if err != nil {
			rows.Close()
			return nil, err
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
	fields := map[string]string{"value": input.Value}
	if input.SetGroup {
		fields["group_id"] = input.GroupID
	}
	options, _ := json.Marshal(fields)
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
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		if input.Revision == 0 {
			if _, err = tx.ExecContext(ctx, "INSERT INTO environment(key,value_cipher,revision,updated_at,group_id) VALUES(?,?,coalesce((SELECT revision FROM environment_retired_revisions WHERE key=?),0)+1,?,?)", key, ciphertext, key, now, groupValue); err != nil {
				return operations.Change{}, err
			}
		} else if input.SetGroup {
			if _, err = tx.ExecContext(ctx, "UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=?,group_id=? WHERE key=? AND slot=0 AND revision=?", ciphertext, now, groupValue, key, input.Revision); err != nil {
				return operations.Change{}, err
			}
		} else if _, err = tx.ExecContext(ctx, "UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=? WHERE key=? AND slot=0 AND revision=?", ciphertext, now, key, input.Revision); err != nil {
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
		if _, err := tx.ExecContext(ctx, "DELETE FROM environment WHERE key=? AND slot=0 AND revision=?", key, revision); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"key": key, "deleted": true})
		return operations.Change{ResourceID: &key, Result: result}, nil
	})
}
