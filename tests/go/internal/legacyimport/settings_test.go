package legacyimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/store"
)

const testTaskTypePolicy = `{"py":true,"sh":true,"js":false,"ts":false,"ps1":false,"bat":false,"php":true,"rb":false,"pl":false,"lua":false,"jar":false}`

func TestSettingsTaskTypesRejectMalformedSourceWithoutCoercion(t *testing.T) {
	for name, policy := range map[string]string{
		"null": "null", "empty": "{}", "partial": `{"py":false}`, "array": "[]",
		"null_member":    strings.Replace(testTaskTypePolicy, `"js":false`, `"js":null`, 1),
		"string_member":  strings.Replace(testTaskTypePolicy, `"js":false`, `"js":"false"`, 1),
		"numeric_member": strings.Replace(testTaskTypePolicy, `"js":false`, `"js":0`, 1),
		"unknown_key":    strings.Replace(testTaskTypePolicy, `"js":false`, `"unknown":false`, 1),
		"extra_key":      strings.TrimSuffix(testTaskTypePolicy, "}") + `,"unknown":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			database := openImportTarget(t)
			config, err := decodeObject([]byte(`{"task_types":` + policy + `,"task_timeout_seconds":2400}`))
			if err != nil {
				t.Fatal(err)
			}
			report, encoded, err := settingsPlan(context.Background(), database.DB, config, "test")
			if err != nil || report.Invalid != 1 || report.Pending != 1 || report.Excluded != 0 {
				t.Fatalf("invalid task policy was not reported independently: %+v %v", report, err)
			}
			item := report.Items[len(report.Items)-1]
			if item.Key != "task_types" || item.State != "invalid" || item.Types != nil {
				t.Fatal("invalid policy exposed coerced values", item)
			}
			var values map[string]json.RawMessage
			if err := json.Unmarshal([]byte(encoded), &values); err != nil || values["enabled_types"] != nil || string(values["task_timeout_seconds"]) != "2400" {
				t.Fatal("invalid policy contaminated independent settings", encoded, err)
			}
		})
	}
}

func TestSettingsTaskTypesTargetConflictsAreNonDestructive(t *testing.T) {
	for name, target := range map[string]string{
		"identical": testTaskTypePolicy,
		"different": strings.Replace(testTaskTypePolicy, `"js":false`, `"js":true`, 1),
		"partial":   `{"py":true}`, "null": "null",
		"null_member": strings.Replace(testTaskTypePolicy, `"js":false`, `"js":null`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			database := openImportTarget(t)
			raw := `{"unrelated":{"keep":true},"enabled_types":` + target + `}`
			if _, err := database.DB.Exec("UPDATE settings SET value_json=?", raw); err != nil {
				t.Fatal(err)
			}
			config, err := decodeObject([]byte(`{"task_types":` + testTaskTypePolicy + `}`))
			if err != nil {
				t.Fatal(err)
			}
			report, encoded, err := settingsPlan(context.Background(), database.DB, config, "test")
			wantState := "conflict"
			if name == "identical" {
				wantState = "identical"
			}
			if err != nil || report.Pending != 0 || report.Items[len(report.Items)-1].State != wantState || encoded != raw || report.Invalid != 0 {
				t.Fatalf("target policy overwritten or misclassified: %+v %s %v", report, encoded, err)
			}
		})
	}
}

func TestSettingsTaskTypesImportLedgerReplayAndLegacyLedgerImmutability(t *testing.T) {
	ctx := context.Background()
	targetRoot := t.TempDir()
	database := openImportTargetAt(t, targetRoot)
	sourceRoot := t.TempDir()
	dataRoot := filepath.Join(sourceRoot, "data")
	if err := os.MkdirAll(dataRoot, 0700); err != nil {
		t.Fatal(err)
	}
	source := []byte(`{"task_types":` + testTaskTypePolicy + `}`)
	if err := os.WriteFile(filepath.Join(dataRoot, "config.json"), source, 0600); err != nil {
		t.Fatal(err)
	}
	wantDigest := sha256.Sum256(append([]byte("fls-go-settings-import-v1\x00"), source...))
	wantHash := hex.EncodeToString(wantDigest[:])
	preview, err := PreviewSettings(ctx, database, sourceRoot, targetRoot)
	if err != nil || preview.SourceSHA256 != wantHash || preview.Pending != 1 || preview.KeysBefore != 0 || preview.KeysAfter != 0 {
		t.Fatal("preview changed legacy settings manifest contract", preview, err)
	}
	var ledgers int
	if err := database.DB.QueryRow("SELECT count(*) FROM migration_runs").Scan(&ledgers); err != nil || ledgers != 0 {
		t.Fatal("preview wrote a ledger", ledgers, err)
	}
	applied, err := ApplySettings(ctx, database, sourceRoot, targetRoot)
	if err != nil || !applied.Applied || applied.Imported != 1 || applied.Pending != 0 || applied.RevisionAfter != applied.RevisionBefore+1 || applied.KeysAfter != applied.KeysBefore+1 {
		t.Fatal("task type import accounting failed", applied, err)
	}
	var originalStats, originalUpdated string
	if err := database.DB.QueryRow("SELECT statistics_json,updated_at FROM migration_runs WHERE phase='settings_complete'").Scan(&originalStats, &originalUpdated); err != nil {
		t.Fatal(err)
	}
	for _, replay := range []func(context.Context, *store.Store, string, string) (SettingsReport, error){PreviewSettings, ApplySettings} {
		report, err := replay(ctx, database, sourceRoot, targetRoot)
		want := applied
		want.Applied, want.AlreadyRun = false, true
		if err != nil || !reflect.DeepEqual(report, want) {
			t.Fatalf("task policy replay changed original report: %+v %v", report, err)
		}
	}
	// A completed pre-policy settings ledger is authoritative: do not silently
	// import task_types or change its manifest to manufacture a second run.
	oldReport := applied
	oldReport.Items = oldReport.Items[:len(oldReport.Items)-1]
	oldReport.Imported, oldReport.Excluded = 0, 1
	oldReport.KeysAfter, oldReport.RevisionAfter = oldReport.KeysBefore, oldReport.RevisionBefore
	oldStats, err := json.Marshal(oldReport)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("UPDATE migration_runs SET statistics_json=? WHERE phase='settings_complete'", string(oldStats)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("UPDATE settings SET value_json='{}',revision=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`CREATE TRIGGER forbid_settings_ledger_update BEFORE UPDATE ON migration_runs BEGIN SELECT RAISE(ABORT,'immutable settings ledger'); END`); err != nil {
		t.Fatal(err)
	}
	for _, replay := range []func(context.Context, *store.Store, string, string) (SettingsReport, error){PreviewSettings, ApplySettings} {
		report, err := replay(ctx, database, sourceRoot, targetRoot)
		want := oldReport
		want.Applied, want.AlreadyRun = false, true
		if err != nil || !reflect.DeepEqual(report, want) {
			t.Fatalf("pre-policy ledger was replanned: %+v %v", report, err)
		}
	}
	var stats, updated, raw string
	var revision int64
	if err := database.DB.QueryRow("SELECT statistics_json,updated_at FROM migration_runs WHERE phase='settings_complete'").Scan(&stats, &updated); err != nil || stats != string(oldStats) || updated != originalUpdated || originalStats == stats {
		t.Fatal("replay rewrote original ledger", err)
	}
	if err := database.DB.QueryRow("SELECT revision,value_json FROM settings").Scan(&revision, &raw); err != nil || revision != 1 || raw != "{}" {
		t.Fatal("old settings ledger replay applied new data", revision, raw, err)
	}
	after, err := os.ReadFile(filepath.Join(dataRoot, "config.json"))
	if err != nil || string(after) != string(source) {
		t.Fatal("settings source was mutated", err)
	}
}
