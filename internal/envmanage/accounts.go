package envmanage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

type AccountInput struct {
	Key      string  `json:"key,omitempty"`
	Value    *string `json:"value,omitempty"`
	Revision int64   `json:"revision"`
	Position *int    `json:"position,omitempty"`
	Enabled  *bool   `json:"enabled,omitempty"`
	GroupID  *string `json:"group_id,omitempty"`
}

func accountID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "env_" + hex.EncodeToString(raw[:]), nil
}

func secretIdentity(key, id string, slot int) string {
	if slot == 0 {
		return key
	}
	return id
}

func (s *Service) CreateAccount(ctx context.Context, request operations.Request, input AccountInput) (operations.Receipt, error) {
	if input.Revision != 0 || !validKey(input.Key) || input.Value == nil {
		return operations.Receipt{}, ErrInvalid
	}
	return s.writeAccount(ctx, request, "", input)
}

func (s *Service) UpdateAccount(ctx context.Context, request operations.Request, id string, input AccountInput) (operations.Receipt, error) {
	if !variableIDPattern.MatchString(id) || input.Revision < 1 || input.Key != "" || (input.GroupID == nil && input.Position == nil && input.Enabled == nil && input.Value == nil) {
		return operations.Receipt{}, ErrInvalid
	}
	return s.writeAccount(ctx, request, id, input)
}

func (s *Service) writeAccount(ctx context.Context, request operations.Request, id string, input AccountInput) (operations.Receipt, error) {
	if input.Value != nil && !validValue(*input.Value) || input.Position != nil && (*input.Position < 0 || *input.Position > 2147483647) {
		return operations.Receipt{}, ErrInvalid
	}
	kind := "environment.account.update"
	if id == "" {
		kind = "environment.account.create"
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: kind, ResourceType: "environment", ResourceID: id, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if input.GroupID != nil && *input.GroupID != "" {
			if err := requireGroup(ctx, tx, *input.GroupID); err != nil {
				return operations.Change{}, err
			}
		}
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		if id == "" {
			var slot, count int
			if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM environment),coalesce(max(slot),0)+1 FROM environment WHERE key=?`, input.Key).Scan(&count, &slot); err != nil {
				return operations.Change{}, err
			}
			if count >= 2000 {
				return operations.Change{}, operations.ErrCapacity
			}
			var err error
			id, err = accountID()
			if err != nil {
				return operations.Change{}, err
			}
			cipher, err := s.database.SealSecret("environment", id, "value", []byte(*input.Value))
			if err != nil {
				return operations.Change{}, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO environment(id,key,slot,position,enabled,value_cipher,updated_at,group_id)
				VALUES(?,?,?,coalesce(?,?),coalesce(?,1),?,?,nullif(?,''))`, id, input.Key, slot, input.Position, slot, input.Enabled, cipher, now, input.GroupID)
			if err != nil {
				return operations.Change{}, err
			}
		} else {
			var ciphertext any
			if input.Value != nil {
				var key string
				var slot int
				err := tx.QueryRowContext(ctx, "SELECT key,slot FROM environment WHERE id=?", id).Scan(&key, &slot)
				if errors.Is(err, sql.ErrNoRows) {
					return operations.Change{}, ErrStale
				}
				if err != nil {
					return operations.Change{}, err
				}
				ciphertext, err = s.database.SealSecret("environment", secretIdentity(key, id, slot), "value", []byte(*input.Value))
				if err != nil {
					return operations.Change{}, err
				}
			}
			updated, err := tx.ExecContext(ctx, `UPDATE environment SET value_cipher=coalesce(?,value_cipher),
				position=coalesce(?,position),enabled=coalesce(?,enabled),group_id=nullif(coalesce(?,group_id),''),
				updated_at=?,revision=revision+1 WHERE id=? AND revision=?`, ciphertext, input.Position, input.Enabled, input.GroupID, now, id, input.Revision)
			if err != nil {
				return operations.Change{}, err
			}
			if n, err := updated.RowsAffected(); err != nil {
				return operations.Change{}, err
			} else if n == 0 {
				return operations.Change{}, ErrStale
			}
		}
		item, err := scanVariable(tx.QueryRowContext(ctx, variableSelect+" WHERE id=?", id))
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"variable": item})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}
