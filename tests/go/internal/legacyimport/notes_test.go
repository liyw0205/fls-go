package legacyimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/store"
)

func TestMigrationNotesFollowInventoryAndSettingRules(t *testing.T) {
	want := []NotMigratedItem{}
	for _, spec := range inventorySpecs {
		if spec.policy == "not_migrated" {
			want = append(want, NotMigratedItem{Path: spec.path, Reason: spec.reason})
		}
	}
	for _, directory := range inventoryDirectories {
		want = append(want, NotMigratedItem{Path: directory, Reason: "legacy_receipts_not_replayed_or_resigned"})
	}
	if len(want) == 0 || !reflect.DeepEqual(notMigratedItems(), want) {
		t.Fatal("not_migrated diverged from the inventory policies")
	}
	keys := []string{"z_secret", "notify_items", "notify_default_ids", "task_types", "a_secret", "z_secret", ""}
	for _, rule := range settingRules {
		keys = append(keys, rule.key)
	}
	if got := manualSettingKeys(keys); !reflect.DeepEqual(got, []string{"a_secret", "z_secret"}) {
		t.Fatalf("unexpected manual keys: %v", got)
	}
	// A new runtime setting must not require a second exclusion list update.
	original := settingRules
	settingRules = append(append([]settingRule(nil), original...), settingRule{key: "future_runtime_setting"})
	t.Cleanup(func() { settingRules = original })
	if got := manualSettingKeys([]string{"future_runtime_setting", "custom_key"}); !reflect.DeepEqual(got, []string{"custom_key"}) {
		t.Fatalf("manual keys did not follow settingRules: %v", got)
	}
	if got := manualSettingKeys(nil); got != nil {
		t.Fatal("missing config should have no manual keys", got)
	}
}

func TestMigrationNotesPreviewApplyAndReplay(t *testing.T) {
	ctx := context.Background()
	database := openImportTarget(t)
	sourceRoot := t.TempDir()
	contents := writeLegacySource(t, sourceRoot)
	var config map[string]any
	if err := json.Unmarshal(contents["config.json"], &config); err != nil {
		t.Fatal(err)
	}
	config["admin_password"] = "never-report-this-password"
	config["custom_settings"] = map[string]any{"token": "never-report-this-nested-token"}
	config["theme"] = "never-report-this-setting-value"
	config["task_types"] = map[string]bool{"py": false}
	for _, rule := range settingRules {
		config[rule.key] = rule.min
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	contents["config.json"] = encoded
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "config.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := sha256.New()
	for _, name := range []string{"collections.json", "tasks.json", "task_history.json", "global_env.json", "proxies.json", "config.json"} {
		digest := sha256.Sum256(contents[name])
		fmt.Fprintf(manifest, "%s\x00%x\x00", name, digest)
	}
	wantHash := hex.EncodeToString(manifest.Sum(nil))
	wantKeys := []string{"admin_password", "custom_settings", "theme"}
	check := func(report Report) {
		t.Helper()
		if report.SourceSHA256 != wantHash || !reflect.DeepEqual(report.ManualSettings, wantKeys) || !reflect.DeepEqual(report.NotMigrated, notMigratedItems()) {
			t.Fatalf("migration notes or legacy source hash changed: %+v", report)
		}
		output, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"never-report-this-password", "never-report-this-nested-token", "never-report-this-setting-value", "notify-secret", "task-secret", "global-secret", "proxy-secret"} {
			if strings.Contains(string(output), secret) {
				t.Fatal("report exposed a configuration value")
			}
		}
	}
	preview, err := Preview(ctx, database, sourceRoot)
	if err != nil || preview.Applied || preview.AlreadyRun {
		t.Fatal("preview failed", err)
	}
	check(preview)
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM migration_runs").Scan(&count); err != nil || count != 0 {
		t.Fatal("preview wrote the ledger", count, err)
	}
	// Unsupported files do not join the JSON manifest and are never parsed.
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "notify_history.json"), []byte("invalid JSON with never-report-this-password"), 0600); err != nil {
		t.Fatal(err)
	}
	applied, err := Apply(ctx, database, sourceRoot)
	if err != nil || !applied.Applied || applied.AlreadyRun {
		t.Fatal("apply failed", err)
	}
	check(applied)
	var beforeStats, beforeUpdated string
	if err := database.DB.QueryRow("SELECT statistics_json,updated_at FROM migration_runs WHERE phase='complete'").Scan(&beforeStats, &beforeUpdated); err != nil {
		t.Fatal(err)
	}
	var persisted map[string]json.RawMessage
	if err := json.Unmarshal([]byte(beforeStats), &persisted); err != nil || persisted["not_migrated"] == nil || persisted["manual_settings"] == nil {
		t.Fatal("new ledger omitted migration notes", err)
	}
	previous, found, err := previousImport(ctx, database.DB, wantHash)
	if err != nil || !found {
		t.Fatal("previousImport failed", err)
	}
	check(previous)
	for _, replay := range []func(context.Context, *store.Store, string) (Report, error){Preview, Apply} {
		report, err := replay(ctx, database, sourceRoot)
		if err != nil || !report.AlreadyRun || report.Applied {
			t.Fatal("replay failed", err)
		}
		check(report)
	}
	var afterStats, afterUpdated string
	if err := database.DB.QueryRow("SELECT statistics_json,updated_at FROM migration_runs WHERE phase='complete'").Scan(&afterStats, &afterUpdated); err != nil || beforeStats != afterStats || beforeUpdated != afterUpdated {
		t.Fatal("replay rewrote a completed ledger", err)
	}
	// Simulate a pre-notes completed import, then prohibit all ledger writes.
	delete(persisted, "not_migrated")
	delete(persisted, "manual_settings")
	oldStats, err := json.Marshal(persisted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("UPDATE migration_runs SET statistics_json=? WHERE phase='complete'", string(oldStats)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`CREATE TRIGGER forbid_migration_rewrite BEFORE UPDATE ON migration_runs BEGIN SELECT RAISE(ABORT,'completed migration is immutable'); END`); err != nil {
		t.Fatal(err)
	}
	for _, replay := range []func(context.Context, *store.Store, string) (Report, error){Preview, Apply} {
		report, err := replay(ctx, database, sourceRoot)
		if err != nil || !report.AlreadyRun || report.Applied {
			t.Fatal("old-ledger replay failed", err)
		}
		check(report)
		if report.Collections != applied.Collections || report.Tasks != applied.Tasks || report.RunHistory != applied.RunHistory || !reflect.DeepEqual(report.Skipped, applied.Skipped) || !reflect.DeepEqual(report.Warnings, applied.Warnings) {
			t.Fatal("old-ledger replay replanned the recorded import")
		}
	}
	if err := database.DB.QueryRow("SELECT statistics_json,updated_at FROM migration_runs WHERE phase='complete'").Scan(&afterStats, &afterUpdated); err != nil || afterStats != string(oldStats) || afterUpdated != beforeUpdated {
		t.Fatal("old ledger was rewritten", err)
	}
	for name, before := range contents {
		after, err := os.ReadFile(filepath.Join(sourceRoot, "data", name))
		if err != nil || string(after) != string(before) {
			t.Fatal("source file changed", name, err)
		}
	}
}

func TestMigrationNotesWithoutLegacyConfig(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("config_present_%t", present), func(t *testing.T) {
			ctx := context.Background()
			database := openImportTarget(t)
			sourceRoot := t.TempDir()
			dataRoot := filepath.Join(sourceRoot, "data")
			if err := os.MkdirAll(dataRoot, 0700); err != nil {
				t.Fatal(err)
			}
			if present {
				if err := os.WriteFile(filepath.Join(dataRoot, "config.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var hash string
			for index, action := range []func(context.Context, *store.Store, string) (Report, error){Preview, Apply, Preview, Apply} {
				report, err := action(ctx, database, sourceRoot)
				if err != nil || len(report.ManualSettings) != 0 || !reflect.DeepEqual(report.NotMigrated, notMigratedItems()) || report.AlreadyRun != (index > 1) || report.Applied != (index == 1) {
					t.Fatalf("empty-source action %d: %+v %v", index, report, err)
				}
				if index == 0 {
					hash = report.SourceSHA256
				} else if report.SourceSHA256 != hash {
					t.Fatal("empty-source replay changed hash")
				}
			}
		})
	}
}
