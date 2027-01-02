package envmanage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
)

var (
	ErrGroupInvalid = errors.New("invalid environment group")
	ErrGroupStale   = errors.New("environment group revision changed")
	ErrGroupExists  = errors.New("environment group already exists")
)

type Group struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Prefix    string    `json:"prefix"`
	Remark    string    `json:"remark"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type GroupInput struct {
	Name     string `json:"name"`
	Prefix   string `json:"prefix"`
	Remark   string `json:"remark"`
	Revision int64  `json:"revision"`
}

func groupID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "envgrp_" + hex.EncodeToString(buf), nil
}

func validGroupID(id string) bool {
	return len(id) <= 200 && strings.HasPrefix(id, "envgrp_") && len(id) == len("envgrp_")+32 && strings.Trim(id[len("envgrp_"):], "0123456789abcdef") == ""
}

func normalizeGroup(input GroupInput) (string, string, string, error) {
	name := strings.TrimSpace(input.Name)
	prefix := strings.TrimSpace(input.Prefix)
	remark := strings.TrimSpace(input.Remark)
	if name == "" || len(name) > 200 || !utf8.ValidString(name) || strings.ContainsAny(name, "\r\n\t\x00") {
		return "", "", "", ErrGroupInvalid
	}
	if len(prefix) > 200 || !utf8.ValidString(prefix) || strings.ContainsAny(prefix, "\r\n\x00") {
		return "", "", "", ErrGroupInvalid
	}
	if len(remark) > 2000 || !utf8.ValidString(remark) || strings.ContainsRune(remark, 0) {
		return "", "", "", ErrGroupInvalid
	}
	return name, prefix, remark, nil
}

func requireGroup(ctx context.Context, tx *sql.Tx, id string) error {
	if !validGroupID(id) {
		return operations.ErrNotFound
	}
	var found string
	err := tx.QueryRowContext(ctx, "SELECT id FROM environment_groups WHERE id=?", id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return operations.ErrNotFound
	}
	return err
}

func loadGroup(ctx context.Context, tx *sql.Tx, id string) (Group, error) {
	var group Group
	var created, updated string
	err := tx.QueryRowContext(ctx, "SELECT id,name,prefix,remark,revision,created_at,updated_at FROM environment_groups WHERE id=?", id).
		Scan(&group.ID, &group.Name, &group.Prefix, &group.Remark, &group.Revision, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, operations.ErrNotFound
	}
	if err != nil {
		return Group{}, err
	}
	if !validGroupID(group.ID) || group.Revision < 1 {
		return Group{}, operations.ErrCorrupt
	}
	if group.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return Group{}, operations.ErrCorrupt
	}
	if group.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return Group{}, operations.ErrCorrupt
	}
	return group, nil
}

func (s *Service) ListGroups(ctx context.Context) ([]Group, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id,name,prefix,remark,revision,created_at,updated_at FROM environment_groups ORDER BY name,id")
	if err != nil {
		return nil, err
	}
	items := make([]Group, 0)
	for rows.Next() {
		var group Group
		var created, updated string
		if err := rows.Scan(&group.ID, &group.Name, &group.Prefix, &group.Remark, &group.Revision, &created, &updated); err != nil {
			rows.Close()
			return nil, err
		}
		if !validGroupID(group.ID) || group.Revision < 1 {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		if group.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		if group.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		items = append(items, group)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Service) CreateGroup(ctx context.Context, request operations.Request, input GroupInput) (operations.Receipt, error) {
	name, prefix, remark, err := normalizeGroup(input)
	if err != nil || input.Revision != 0 {
		return operations.Receipt{}, ErrGroupInvalid
	}
	options, _ := json.Marshal(GroupInput{Name: name, Prefix: prefix, Remark: remark})
	request.Intent = operations.Intent{Kind: "environment.group.create", ResourceType: "environment_group", Options: options, Revisions: map[string]int64{"environment_group": 0}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		id, err := groupID()
		if err != nil {
			return operations.Change{}, err
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM environment_groups WHERE name=?", name).Scan(&count); err != nil {
			return operations.Change{}, err
		}
		if count > 0 {
			return operations.Change{}, ErrGroupExists
		}
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, "INSERT INTO environment_groups(id,name,prefix,remark,revision,created_at,updated_at) VALUES(?,?,?,?,1,?,?)", id, name, prefix, remark, now, now); err != nil {
			return operations.Change{}, err
		}
		group, err := loadGroup(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"group": group})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}

func (s *Service) UpdateGroup(ctx context.Context, request operations.Request, id string, input GroupInput) (operations.Receipt, error) {
	name, prefix, remark, err := normalizeGroup(input)
	if err != nil || input.Revision < 1 || !validGroupID(id) {
		return operations.Receipt{}, ErrGroupInvalid
	}
	options, _ := json.Marshal(GroupInput{Name: name, Prefix: prefix, Remark: remark})
	request.Intent = operations.Intent{Kind: "environment.group.update", ResourceType: "environment_group", ResourceID: id, Options: options, Revisions: map[string]int64{"environment_group": input.Revision}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := loadGroup(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		if current.Revision != input.Revision {
			return operations.Change{}, ErrGroupStale
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM environment_groups WHERE name=? AND id<>?", name, id).Scan(&count); err != nil {
			return operations.Change{}, err
		}
		if count > 0 {
			return operations.Change{}, ErrGroupExists
		}
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, "UPDATE environment_groups SET name=?,prefix=?,remark=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?", name, prefix, remark, now, id, input.Revision); err != nil {
			return operations.Change{}, err
		}
		group, err := loadGroup(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"group": group})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}

func (s *Service) DeleteGroup(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	if !validGroupID(id) || revision < 1 {
		return operations.Receipt{}, ErrGroupInvalid
	}
	request.Intent = operations.Intent{Kind: "environment.group.delete", ResourceType: "environment_group", ResourceID: id, Revisions: map[string]int64{"environment_group": revision}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := loadGroup(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		if current.Revision != revision {
			return operations.Change{}, ErrGroupStale
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM environment_groups WHERE id=? AND revision=?", id, revision); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"id": id, "deleted": true, "variables_retained": true})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}
