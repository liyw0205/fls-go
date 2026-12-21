package legacyimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/store"
)

type SettingItem struct {
	Key   string          `json:"key"`
	State string          `json:"state"`
	Value *int64          `json:"value,omitempty"`
	Types map[string]bool `json:"types,omitempty"`
}

type SettingsReport struct {
	SourceSHA256   string        `json:"source_sha256"`
	AlreadyRun     bool          `json:"already_run"`
	Applied        bool          `json:"applied"`
	SourceFields   int           `json:"source_fields"`
	Excluded       int           `json:"excluded"`
	Pending        int           `json:"pending"`
	Imported       int           `json:"imported"`
	Identical      int           `json:"identical"`
	Conflicts      int           `json:"conflicts"`
	Invalid        int           `json:"invalid"`
	KeysBefore     int           `json:"keys_before"`
	KeysAfter      int           `json:"keys_after"`
	RevisionBefore int64         `json:"revision_before"`
	RevisionAfter  int64         `json:"revision_after"`
	Items          []SettingItem `json:"items"`
}

type settingRule struct {
	key      string
	min, max int64
}

var settingRules = []settingRule{
	{"timezone_offset_hours", -23, 23},
	{"panel_time_offset_seconds", 0, 9223372036},
	{"task_timeout_seconds", 0, 9223372036},
	{"random_delay_seconds", 0, 120},
}

func readSettingsSource(sourceRoot, targetRoot string) (map[string]any, string, error) {
	sourcePath, _, err := importPaths(sourceRoot, targetRoot)
	if err != nil {
		return nil, "", err
	}
	root, _, err := openSourceData(sourcePath)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	data, err := readSourceFile(root, "config.json")
	config := map[string]any{}
	if errors.Is(err, errSourceMissing) {
		data = []byte("missing")
	} else if err != nil {
		return nil, "", errors.Join(ErrSource, err)
	} else {
		if operations.ValidateObject(data) != nil {
			return nil, "", ErrSource
		}
		config, err = decodeObject(data)
		if err != nil {
			return nil, "", err
		}
		if len(config) > maxSourceRows {
			return nil, "", ErrSource
		}
	}
	manifest := sha256.New()
	manifest.Write([]byte("fls-go-settings-import-v1\x00"))
	manifest.Write(data)
	return config, hex.EncodeToString(manifest.Sum(nil)), nil
}

func previousSettings(ctx context.Context, db queryer, hash string) (SettingsReport, bool, error) {
	var encoded string
	err := db.QueryRowContext(ctx, "SELECT statistics_json FROM migration_runs WHERE source_manifest_sha256=? AND phase='settings_complete'", hash).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return SettingsReport{}, false, nil
	}
	if err != nil {
		return SettingsReport{}, false, err
	}
	var report SettingsReport
	if json.Unmarshal([]byte(encoded), &report) != nil || report.SourceSHA256 != hash || !report.Applied {
		return SettingsReport{}, false, operations.ErrCorrupt
	}
	report.AlreadyRun, report.Applied = true, false
	return report, true, nil
}

func settingsPlan(ctx context.Context, db queryer, config map[string]any, hash string) (SettingsReport, string, error) {
	report := SettingsReport{SourceSHA256: hash, SourceFields: len(config), Excluded: len(config), Items: []SettingItem{}}
	var raw string
	if err := db.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&report.RevisionBefore, &raw); err != nil {
		return report, "", err
	}
	values := map[string]json.RawMessage{}
	if report.RevisionBefore < 1 || operations.ValidateObject([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &values) != nil {
		return report, "", operations.ErrCorrupt
	}
	report.RevisionAfter = report.RevisionBefore
	report.KeysBefore, report.KeysAfter = len(values), len(values)
	for _, rule := range settingRules {
		item := SettingItem{Key: rule.key, State: "missing"}
		if source, exists := config[rule.key]; exists {
			report.Excluded--
			number, ok := source.(json.Number)
			value, err := strconv.ParseInt(number.String(), 10, 64)
			if !ok || err != nil || value < rule.min || value > rule.max {
				item.State = "invalid"
				report.Invalid++
			} else {
				item.Value = &value
				if target, exists := values[rule.key]; exists {
					var existing *int64
					if json.Unmarshal(target, &existing) == nil && existing != nil && *existing == value {
						item.State = "identical"
						report.Identical++
					} else {
						item.State = "conflict"
						report.Conflicts++
					}
				} else {
					item.State = "new"
					values[rule.key] = json.RawMessage(strconv.FormatInt(value, 10))
					report.Pending++
				}
			}
		}
		report.Items = append(report.Items, item)
	}
	if source, exists := config["task_types"]; exists {
		report.Excluded--
		item := SettingItem{Key: "task_types", State: "invalid"}
		encoded, _ := json.Marshal(source)
		types, err := panelsettings.ParseEnabledTypes(encoded)
		if err == nil {
			item.Types = types
			if target, exists := values["enabled_types"]; exists {
				current, err := panelsettings.ParseEnabledTypes(target)
				if err == nil && equalTaskTypes(current, types) {
					item.State = "identical"
					report.Identical++
				} else {
					item.State = "conflict"
					report.Conflicts++
				}
			} else {
				item.State = "new"
				encoded, _ := json.Marshal(types)
				values["enabled_types"] = encoded
				report.Pending++
			}
		} else {
			report.Invalid++
		}
		report.Items = append(report.Items, item)
	}
	if report.Pending == 0 {
		return report, raw, nil
	}
	if report.RevisionBefore == math.MaxInt64 {
		return report, "", operations.ErrCorrupt
	}
	encoded, err := json.Marshal(values)
	return report, string(encoded), err
}

func equalTaskTypes(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}

func PreviewSettings(ctx context.Context, target *store.Store, sourceRoot, targetRoot string) (SettingsReport, error) {
	config, hash, err := readSettingsSource(sourceRoot, targetRoot)
	if err != nil {
		return SettingsReport{}, err
	}
	if previous, found, err := previousSettings(ctx, target.DB, hash); err != nil || found {
		return previous, err
	}
	report, _, err := settingsPlan(ctx, target.DB, config, hash)
	return report, err
}

// Runtime settings use their own transaction and ledger, so an already imported
// JSON source can opt in without changing history or log ownership digests.
func ApplySettings(ctx context.Context, target *store.Store, sourceRoot, targetRoot string) (SettingsReport, error) {
	config, hash, err := readSettingsSource(sourceRoot, targetRoot)
	if err != nil {
		return SettingsReport{}, err
	}
	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return SettingsReport{}, err
	}
	defer tx.Rollback()
	if previous, found, err := previousSettings(ctx, tx, hash); err != nil || found {
		return previous, err
	}
	var admins int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM auth_admin").Scan(&admins); err != nil {
		return SettingsReport{}, err
	}
	if admins != 1 {
		return SettingsReport{}, ErrAccount
	}
	report, raw, err := settingsPlan(ctx, tx, config, hash)
	if err != nil {
		return report, err
	}
	if report.Pending != 0 {
		result, err := tx.ExecContext(ctx, "UPDATE settings SET value_json=?,revision=revision+1 WHERE singleton=1 AND revision=?", raw, report.RevisionBefore)
		if err != nil {
			return report, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed != 1 {
			return report, errors.Join(operations.ErrCorrupt, err)
		}
	}
	completed := report
	completed.Items = append([]SettingItem(nil), report.Items...)
	completed.Applied, completed.Imported, completed.Pending = true, report.Pending, 0
	completed.KeysAfter += report.Pending
	if report.Pending != 0 {
		completed.RevisionAfter++
	}
	for i := range completed.Items {
		if completed.Items[i].State == "new" {
			completed.Items[i].State = "imported"
		}
	}
	encoded, err := json.Marshal(completed)
	if err != nil {
		return report, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,statistics_json,phase,version,created_at,updated_at)
VALUES(?,?,(SELECT max(version) FROM schema_migrations),?,'settings_complete',?,?,?)`, "legacy_settings_"+hash[:32], hash, string(encoded), hash, now, now)
	if err != nil {
		return report, err
	}
	if err := tx.Commit(); err != nil {
		return report, err
	}
	return completed, nil
}
