package envmanage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
)

type ImportItem struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Slot     int    `json:"slot"`
	Position *int   `json:"position,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
	line     int
}

type ImportInput struct {
	Text        string       `json:"text"`
	Items       []ImportItem `json:"items"`
	Conflict    string       `json:"conflict"`
	GroupID     *string      `json:"group_id"`
	PreviewHash string       `json:"preview_hash,omitempty"`
}

type ImportResultItem struct {
	Slot     int `json:"slot,omitempty"`
	id       string
	Key      string `json:"key"`
	State    string `json:"state"`
	Revision int64  `json:"revision"`
	Line     int    `json:"line,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
}

type ImportResult struct {
	Items       []ImportResultItem `json:"items"`
	Created     int                `json:"created"`
	Updated     int                `json:"updated"`
	Skipped     int                `json:"skipped"`
	ErrorLine   int                `json:"error_line,omitempty"`
	ErrorCode   string             `json:"error_code,omitempty"`
	PreviewHash string             `json:"preview_hash,omitempty"`
}

type ExportItem struct {
	Key   string
	Value string
}

func (s *Service) resolveImportItems(input ImportInput) ([]ImportItem, error) {
	var items []ImportItem
	if len(input.Items) > 0 {
		items = append([]ImportItem(nil), input.Items...)
		type identity struct {
			key  string
			slot int
		}
		seen := make(map[identity]bool, len(items))
		for i, item := range items {
			if !validKey(item.Key) || !validValue(item.Value) || item.Slot < 0 || item.Slot > 2147483647 || item.Position != nil && (*item.Position < 0 || *item.Position > 2147483647) {
				return nil, &importLineError{i + 1, "invalid_line"}
			}
			account := identity{item.Key, item.Slot}
			if seen[account] {
				return nil, &importLineError{i + 1, "duplicate_key"}
			}
			seen[account] = true
			items[i].line = i + 1
		}
	} else if strings.TrimSpace(input.Text) != "" {
		parsed, err := ParseEnvText(input.Text)
		if err != nil {
			return nil, err
		}
		items = parsed
	}
	if len(items) == 0 {
		return nil, ErrInvalid
	}
	if len(items) > 2000 {
		return nil, operations.ErrCapacity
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

type importPlan struct {
	items             []ImportItem
	conflict, groupID string
}

func (s *Service) prepareImport(input ImportInput) (importPlan, error) {
	conflict, err := normalizeConflict(input.Conflict)
	if err != nil {
		return importPlan{}, err
	}
	groupID := ""
	if input.GroupID != nil {
		groupID = strings.TrimSpace(*input.GroupID)
		if groupID != "" && !validGroupID(groupID) {
			return importPlan{}, ErrInvalid
		}
	}
	items, err := s.resolveImportItems(input)
	return importPlan{items, conflict, groupID}, err
}

// The preview and the write transaction derive decisions from the same metadata.
// Only the affected keys and versions enter the preview hash, never their values.
func (p importPlan) evaluate(ctx context.Context, tx *sql.Tx) (ImportResult, error) {
	if p.groupID != "" {
		if err := requireGroup(ctx, tx, p.groupID); err != nil {
			return ImportResult{}, err
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM environment").Scan(&count); err != nil {
		return ImportResult{}, err
	}
	result := ImportResult{Items: make([]ImportResultItem, 0, len(p.items))}
	ids := make([]string, 0, len(p.items))
	for _, item := range p.items {
		row := ImportResultItem{Key: item.Key, Line: item.line, Slot: item.Slot}
		var retired int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(e.id,''),coalesce(e.revision,0),coalesce(r.revision,0)
			FROM (SELECT ? AS key, ? AS slot) requested LEFT JOIN environment e USING(key,slot)
			LEFT JOIN environment_retired_revisions r ON r.key=requested.key AND requested.slot=0`, item.Key, item.Slot).Scan(&row.id, &row.Revision, &retired); err != nil {
			return ImportResult{}, err
		}
		ids = append(ids, row.id)
		row.Conflict = row.Revision > 0
		switch {
		case !row.Conflict:
			row.State, row.Revision = "created", retired+1
			result.Created++
		case p.conflict == "skip":
			row.State = "skipped"
			result.Skipped++
		default:
			row.State = "updated"
			row.Revision++
			result.Updated++
		}
		result.Items = append(result.Items, row)
	}
	if count+result.Created > 2000 {
		return ImportResult{}, operations.ErrCapacity
	}
	metadata, _ := json.Marshal([]any{p.groupID, p.conflict, result.Items, ids})
	digest := sha256.Sum256(metadata)
	result.PreviewHash = hex.EncodeToString(digest[:])
	return result, nil
}

func (s *Service) PreviewImport(ctx context.Context, input ImportInput) (ImportResult, error) {
	plan, err := s.prepareImport(input)
	var invalid *importLineError
	if errors.As(err, &invalid) {
		return ImportResult{Items: []ImportResultItem{}, ErrorLine: invalid.line, ErrorCode: invalid.code}, nil
	}
	if err != nil {
		return ImportResult{}, err
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ImportResult{}, err
	}
	defer tx.Rollback()
	result, err := plan.evaluate(ctx, tx)
	if err != nil {
		return ImportResult{}, err
	}
	return result, tx.Commit()
}

func (s *Service) Import(ctx context.Context, request operations.Request, input ImportInput) (operations.Receipt, error) {
	plan, err := s.prepareImport(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	// Stream normalized entries into the intent digest, never into a receipt.
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	for _, item := range plan.items {
		if err := encoder.Encode(item); err != nil {
			return operations.Receipt{}, err
		}
	}
	options, _ := json.Marshal(map[string]any{"conflict": plan.conflict, "group_id": plan.groupID, "items_sha256": hex.EncodeToString(hash.Sum(nil)), "preview_hash": input.PreviewHash})
	request.Intent = operations.Intent{Kind: "environment.import", ResourceType: "environment", ResourceID: "import", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		result, err := plan.evaluate(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if input.PreviewHash != "" && input.PreviewHash != result.PreviewHash {
			return operations.Change{}, ErrStale
		}
		result.PreviewHash = ""
		now := s.currentTime().UTC().Format(time.RFC3339Nano)
		for i, item := range plan.items {
			row := &result.Items[i]
			// Keep the existing compact receipt format for up to 2,000 variables.
			row.Line, row.Conflict, row.Slot = 0, false, 0
			if row.State == "skipped" {
				continue
			}
			if row.State == "created" {
				row.id, err = accountID()
				if err != nil {
					return operations.Change{}, err
				}
			}
			ciphertext, err := s.database.SealSecret("environment", secretIdentity(item.Key, row.id, item.Slot), "value", []byte(item.Value))
			if err != nil {
				return operations.Change{}, err
			}
			if row.State == "created" {
				_, err = tx.ExecContext(ctx, `INSERT INTO environment(id,key,value_cipher,revision,updated_at,group_id,slot,position,enabled)
					VALUES(?,?,?,?,?,nullif(?,''),?,coalesce(?,?),coalesce(?,1))`, row.id, item.Key, ciphertext, row.Revision, now, plan.groupID, item.Slot, item.Position, item.Slot, item.Enabled)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE environment SET value_cipher=?,revision=revision+1,updated_at=?,group_id=coalesce(nullif(?,''),group_id),
					position=coalesce(?,position),enabled=coalesce(?,enabled) WHERE id=? AND revision=?`, ciphertext, now, plan.groupID, item.Position, item.Enabled, row.id, row.Revision-1)
			}
			if err != nil {
				return operations.Change{}, err
			}
		}
		encoded, _ := json.Marshal(result)
		return operations.Change{ResourceID: strPtr("import"), Result: encoded}, nil
	})
}

func strPtr(value string) *string { return &value }

// Export reads current variables and decrypts values only in memory. When
// includeValues is false the values are skipped entirely.
func (s *Service) Export(ctx context.Context, groupID string, includeValues bool) ([]ImportItem, error) {
	return s.ExportRecorded(ctx, groupID, includeValues, "")
}

// ExportRecorded validates a recorded selection in the same snapshot used for download.
func (s *Service) ExportRecorded(ctx context.Context, groupID string, includeValues bool, scopeHash string) ([]ImportItem, error) {
	return s.exportRows(ctx, groupID, includeValues, scopeHash, false)
}

func (s *Service) ExportAccounts(ctx context.Context, groupID string, includeValues bool, scopeHash string) ([]ImportItem, error) {
	return s.exportRows(ctx, groupID, includeValues, scopeHash, true)
}

func FormatAccounts(items []ImportItem, includeValues bool) string {
	if !includeValues {
		items = append([]ImportItem{}, items...)
		for i := range items {
			items[i].Value = ""
		}
	}
	data, _ := json.MarshalIndent(items, "", "  ")
	return string(data) + "\n"
}

func (s *Service) exportRows(ctx context.Context, groupID string, includeValues bool, scopeHash string, accounts bool) ([]ImportItem, error) {
	if groupID != "" && !validGroupID(groupID) {
		return nil, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if scopeHash != "" {
		_, expected, err := exportScope(ctx, tx, groupID, includeValues, accounts)
		if err != nil {
			return nil, err
		}
		if expected != scopeHash {
			return nil, ErrStale
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,key,value_cipher,slot,position,enabled "+exportRowsSQL, groupID, groupID, accounts)
	if err != nil {
		return nil, err
	}
	items := make([]ImportItem, 0)
	for rows.Next() {
		var id, key string
		var slot, position int
		var enabled bool
		var cipher []byte
		if err := rows.Scan(&id, &key, &cipher, &slot, &position, &enabled); err != nil {
			rows.Close()
			return nil, err
		}
		if !validKey(key) {
			rows.Close()
			return nil, operations.ErrCorrupt
		}
		value := ""
		if includeValues {
			plain, err := s.database.OpenSecret("environment", secretIdentity(key, id, slot), "value", cipher)
			if err != nil && slot == 0 {
				plain, err = s.database.OpenSecret("environment", "global", key, cipher)
			}
			if err != nil || !utf8.Valid(plain) || strings.ContainsRune(string(plain), 0) {
				rows.Close()
				return nil, operations.ErrCorrupt
			}
			value = string(plain)
		}
		item := ImportItem{Key: key, Value: value, Slot: slot}
		if accounts {
			item.Position = &position
			item.Enabled = &enabled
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

const exportRowsSQL = `FROM environment WHERE (?='' OR group_id=?) AND (? OR slot=0) ORDER BY key,position,slot,id LIMIT 2001`

func exportScope(ctx context.Context, tx *sql.Tx, groupID string, includeValues, accounts bool) ([]string, string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,key,revision `+exportRowsSQL, groupID, groupID, accounts)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	keys := make([]string, 0)
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode([]any{groupID, includeValues, accounts}); err != nil {
		return nil, "", err
	}
	for rows.Next() {
		var id, key string
		var rev int64
		if err := rows.Scan(&id, &key, &rev); err != nil {
			return nil, "", err
		}
		if !validKey(key) {
			return nil, "", operations.ErrCorrupt
		}
		if err := encoder.Encode([]any{id, key, rev}); err != nil {
			return nil, "", err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(keys) > 2000 {
		return nil, "", operations.ErrCapacity
	}
	return keys, hex.EncodeToString(hash.Sum(nil)), nil
}

// RecordExport stores an operation receipt that records only the exported
// keys and settings, never the plaintext values. The caller streams the
// plaintext separately through Export.
func (s *Service) RecordExport(ctx context.Context, request operations.Request, groupID string, includeValues bool) (operations.Receipt, error) {
	return s.recordExport(ctx, request, groupID, includeValues, false)
}

func (s *Service) RecordAccountsExport(ctx context.Context, request operations.Request, groupID string, includeValues bool) (operations.Receipt, error) {
	return s.recordExport(ctx, request, groupID, includeValues, true)
}

func (s *Service) recordExport(ctx context.Context, request operations.Request, groupID string, includeValues, accounts bool) (operations.Receipt, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID != "" && !validGroupID(groupID) {
		return operations.Receipt{}, ErrInvalid
	}
	settings := map[string]any{"group_id": groupID, "include_values": includeValues}
	if accounts {
		settings["accounts"] = true
	}
	options, _ := json.Marshal(settings)
	request.Intent = operations.Intent{Kind: "environment.export", ResourceType: "environment", ResourceID: "export", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if groupID != "" {
			if err := requireGroup(ctx, tx, groupID); err != nil {
				return operations.Change{}, operations.ErrInvalid
			}
		}
		keys, scopeHash, err := exportScope(ctx, tx, groupID, includeValues, accounts)
		if err != nil {
			return operations.Change{}, err
		}
		settings["keys"], settings["count"], settings["scope_hash"] = keys, len(keys), scopeHash
		result, _ := json.Marshal(settings)
		return operations.Change{ResourceID: strPtr("export"), Result: result}, nil
	})
}
