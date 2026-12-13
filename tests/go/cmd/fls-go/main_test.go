package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/legacyimport"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestVersionCLI(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run(context.Background(), []string{"version", "--json"}, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	var value map[string]any
	if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["version"] == "" {
		t.Fatal(out.String(), err)
	}
	for _, args := range [][]string{{"unknown"}, {"version", "--garbage"}, {"serve", "--unknown"}} {
		if code := run(context.Background(), args, &out, &stderr); code != 2 {
			t.Errorf("%q: %d", args, code)
		}
	}
}

func TestLegacyImportRuntimeSettingsAndInventory(t *testing.T) {
	ctx := context.Background()
	targetRoot, sourceRoot := t.TempDir(), t.TempDir()
	database, err := store.Open(ctx, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,1)", strings.Repeat("x", 80)); err != nil {
		t.Fatal(err)
	}
	original := `{"timezone_offset_hours":8,"unchanged":{"flag":true}}`
	if _, err := database.DB.Exec("UPDATE settings SET value_json=?", original); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sourceRoot, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"config.json":         `{"timezone_offset_hours":-5,"panel_time_offset_seconds":90,"task_timeout_seconds":0,"random_delay_seconds":121,"admin_token":"legacy-secret","totp_secret":"legacy-secret","theme":"deepseek"}`,
		"notify_history.json": `[{},{}]`, "proxy_diagnostics.json": `[{}]`, "script_debug_runs.json": `broken`,
		"dependency_install_jobs.json": `{"first":{},"second":{}}`, "online_script_refresh_requests.json": `{"refresh":{}}`,
		"secret_key.txt": "legacy-secret", "online_scripts_cache.json": `[]`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(sourceRoot, "data", name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, ".fls-instance.json"), []byte("legacy-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sourceRoot, "data", "native_notify_deliveries"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "native_notify_deliveries", "receipt.json"), []byte("legacy-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	linked := os.Symlink(filepath.Join(sourceRoot, "data", "notify_history.json"), filepath.Join(sourceRoot, "data", "script_pull_jobs.json")) == nil
	command := func(wantCode int, flags ...string) legacyimport.Report {
		t.Helper()
		var out, stderr bytes.Buffer
		args := append([]string{"--source-dir", sourceRoot, "--data-dir", targetRoot}, flags...)
		if code := runLegacyImport(ctx, args, &out, &stderr); code != wantCode {
			t.Fatalf("code=%d want=%d stderr=%s", code, wantCode, stderr.String())
		}
		if strings.Contains(out.String()+stderr.String(), "legacy-secret") {
			t.Fatal("inventory or setting report exposed legacy secrets")
		}
		var report legacyimport.Report
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal("missing partial or complete JSON report", out.String(), err)
		}
		if report.Inventory == nil || report.Inventory.TargetAfter == nil || report.Inventory.SourceSHA256 != report.SourceSHA256 {
			t.Fatal("missing reconciled inventory", report)
		}
		return report
	}
	preview := command(0, "--include-settings")
	if preview.Settings == nil || preview.Settings.Pending != 2 || preview.Settings.Invalid != 1 || preview.Settings.Conflicts != 1 || preview.Settings.Excluded != 3 || preview.Settings.Applied || preview.Settings.RevisionBefore != 1 || preview.Settings.RevisionAfter != 1 {
		t.Fatal("incorrect setting preview", preview.Settings)
	}
	for _, item := range preview.Inventory.Items {
		if item.Path == ".fls-instance.json" && (item.State != "metadata_only" || item.SourceCount == nil || *item.SourceCount != 1) {
			t.Fatal("root identity was parsed or lost", item)
		}
		if want, exists := map[string]int{"data/notify_history.json": 2, "data/proxy_diagnostics.json": 1, "data/dependency_install_jobs.json": 2, "data/online_script_refresh_requests.json": 1, "data/native_notify_deliveries": 1}[item.Path]; exists {
			if item.SourceCount == nil || *item.SourceCount != want || item.Policy != "not_migrated" || item.State != "counted" {
				t.Fatal("lost non-migration quantity or decision", item)
			}
		}
		if item.Path == "data/script_debug_runs.json" && (item.State != "malformed" || item.SourceCount != nil) {
			t.Fatal("malformed history was reported as empty", item)
		}
		if linked && item.Path == "data/script_pull_jobs.json" && (item.State != "unsafe_or_unreadable" || item.SourceCount != nil) {
			t.Fatal("linked history was read", item)
		}
	}
	defaultImport := command(0, "--apply")
	if !defaultImport.Applied || defaultImport.Settings != nil || defaultImport.Inventory.TargetAfter.Settings != 2 {
		t.Fatal("default import changed runtime settings", defaultImport)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "notify_history.json"), []byte(`[{}, {}, {}, {}]`), 0600); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(ctx, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`CREATE TRIGGER reject_settings_ledger BEFORE INSERT ON migration_runs WHEN NEW.phase='settings_complete' BEGIN SELECT RAISE(ABORT,'injected settings ledger failure'); END`); err != nil {
		t.Fatal(err)
	}
	database.Close()
	failed := command(1, "--include-settings", "--apply")
	if !failed.AlreadyRun || failed.Settings.Applied || failed.Settings.Imported != 0 || failed.Settings.Pending != 2 || *failed.Inventory.TargetAfter != failed.Inventory.TargetBefore {
		t.Fatal("failed ledger left a partial setting import", failed)
	}
	database, err = store.Open(ctx, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	var revision, ledgers int
	if err := database.DB.QueryRow("SELECT revision,value_json FROM settings").Scan(&revision, &raw); err != nil || revision != 1 || raw != original {
		t.Fatal("setting transaction failed to roll back", revision, raw, err)
	}
	if err := database.DB.QueryRow("SELECT count(*) FROM migration_runs WHERE phase='settings_complete'").Scan(&ledgers); err != nil || ledgers != 0 {
		t.Fatal("failed ledger survived", ledgers, err)
	}
	database.DB.Exec("DROP TRIGGER reject_settings_ledger")
	database.Close()
	applied := command(0, "--include-settings", "--apply")
	if !applied.AlreadyRun || applied.SourceSHA256 != defaultImport.SourceSHA256 || !applied.Settings.Applied || applied.Settings.Imported != 2 || applied.Settings.Pending != 0 || applied.Settings.KeysBefore != 2 || applied.Settings.KeysAfter != 4 || applied.Settings.RevisionAfter != 2 || applied.Inventory.TargetAfter.Settings != 4 {
		t.Fatal("setting opt-in did not work after JSON import", applied)
	}
	for _, item := range applied.Inventory.Items {
		if item.Path == "data/notify_history.json" && (item.SourceCount == nil || *item.SourceCount != 4) {
			t.Fatal("replay returned stale source inventory", item)
		}
	}
	replay := command(0, "--include-settings", "--apply")
	if !replay.Settings.AlreadyRun || replay.Settings.Applied || *replay.Inventory.TargetAfter != replay.Inventory.TargetBefore {
		t.Fatal("setting replay mutated the target", replay)
	}
	database, err = store.Open(ctx, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := tasks.New(database, operations.New(database))
	settings, err := service.ReadTimeSettings(ctx)
	if err != nil || settings.TimezoneOffsetHours != 8 || settings.PanelTimeOffsetSeconds != 90 || settings.Revision != 2 {
		t.Fatal("imported settings did not reach existing time API", settings, err)
	}
	clock, err := service.SchedulerClock(ctx)
	if err != nil || clock.Offset.Seconds() != 90 {
		t.Fatal("imported calibration did not reach the scheduler", clock, err)
	}
	if err := database.DB.QueryRow("SELECT value_json FROM settings").Scan(&raw); err != nil || !strings.Contains(raw, `"unchanged":{"flag":true}`) || !strings.Contains(raw, `"task_timeout_seconds":0`) || strings.Contains(raw, "random_delay_seconds") || strings.Contains(raw, "legacy-secret") {
		t.Fatal("unrelated, invalid or secret fields were imported or lost", raw, err)
	}
	for name, before := range files {
		if name == "notify_history.json" {
			continue
		}
		after, err := os.ReadFile(filepath.Join(sourceRoot, "data", name))
		if err != nil || string(after) != before {
			t.Fatal("source was modified", name, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(sourceRoot, ".fls-instance.json")); err != nil || string(data) != "legacy-secret" {
		t.Fatal("source identity was modified", err)
	}
	t.Run("numeric_bounds_and_duplicate_fields", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{
			`{"timezone_offset_hours":24,"panel_time_offset_seconds":-1,"task_timeout_seconds":9223372037,"random_delay_seconds":121}`,
			`{"timezone_offset_hours":"8","panel_time_offset_seconds":null,"task_timeout_seconds":true,"random_delay_seconds":1.0}`,
			`{"timezone_offset_hours":-23,"panel_time_offset_seconds":9223372036,"task_timeout_seconds":9223372036,"random_delay_seconds":120}`,
			`{"timezone_offset_hours":8,"timezone_offset_\u0068ours":0}`,
		} {
			if err := os.WriteFile(filepath.Join(root, "data", "config.json"), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			preview, err := legacyimport.PreviewSettings(ctx, database, root, targetRoot)
			switch {
			case strings.Contains(raw, "\\u0068"):
				if !errors.Is(err, legacyimport.ErrSource) {
					t.Fatal("duplicate decoded setting key accepted", preview, err)
				}
			case strings.Contains(raw, "-23"):
				if err != nil || preview.Invalid != 0 || preview.Pending != 1 || preview.Conflicts != 3 {
					t.Fatal("representable numeric bounds changed", preview, err)
				}
			default:
				if err != nil || preview.Invalid != 4 || preview.Pending != 0 {
					t.Fatal("invalid settings were coerced or clamped", preview, err)
				}
			}
		}
	})
}
