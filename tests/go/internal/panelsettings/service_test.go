package panelsettings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func openSettingsTest(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database, New(database, operations.New(database), nil, nil)
}

func TestEnabledTypesStrictParsingAndNarrowRead(t *testing.T) {
	database, _ := openSettingsTest(t)
	valid := `{"py":true,"sh":true,"js":false,"ts":false,"ps1":false,"bat":false,"php":true,"rb":false,"pl":false,"lua":false,"jar":false}`
	for name, raw := range map[string]string{
		"null": "null", "empty": "{}", "partial": `{"py":false}`, "array": "[]",
		"null_member":    strings.Replace(valid, `"js":false`, `"js":null`, 1),
		"string_member":  strings.Replace(valid, `"js":false`, `"js":"false"`, 1),
		"numeric_member": strings.Replace(valid, `"js":false`, `"js":0`, 1),
		"unknown_key":    strings.Replace(valid, `"js":false`, `"unknown":false`, 1),
		"extra_key":      strings.TrimSuffix(valid, "}") + `,"unknown":false}`,
		"duplicate_key":  strings.TrimSuffix(valid, "}") + `,"py":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseEnabledTypes([]byte(raw)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("explicit invalid policy accepted: %s %v", raw, err)
			}
			stored := `{"enabled_types":` + raw + `}`
			if _, err := Parse(stored, 1); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatalf("corrupt stored policy accepted: %s %v", raw, err)
			}
			if _, err := database.DB.Exec("UPDATE settings SET value_json=?", stored); err != nil {
				t.Fatal(err)
			}
			tx, err := database.DB.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := ReadEnabledTypesTx(context.Background(), tx); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal("narrow reader accepted corrupt policy", err)
			}
		})
	}
	for _, raw := range []string{"{}", `{"enabled_types":` + valid + `}`} {
		parsed, err := Parse(raw, 1)
		if err != nil || len(parsed.EnabledTypes) != len(scriptTypes) {
			t.Fatalf("valid settings rejected: %+v %v", parsed, err)
		}
		if _, err := database.DB.Exec("UPDATE settings SET value_json=?", raw); err != nil {
			t.Fatal(err)
		}
		tx, err := database.DB.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		narrow, err := ReadEnabledTypesTx(context.Background(), tx)
		_ = tx.Rollback()
		if err != nil || !maps.Equal(narrow, parsed.EnabledTypes) {
			t.Fatal("full and narrow readers disagree", narrow, parsed.EnabledTypes, err)
		}
		// Input copies, repeated parses, and narrow reads must not alias defaults.
		input := parsed.Input()
		input.EnabledTypes["py"] = false
		narrow["py"] = false
		if !parsed.EnabledTypes["py"] {
			t.Fatal("policy snapshots share mutable maps")
		}
	}
	// A policy read does not adopt full settings validation as a side effect.
	if _, err := database.DB.Exec("UPDATE settings SET value_json=?", `{"task_timeout_seconds":null,"enabled_types":`+valid+`}`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := ReadEnabledTypesTx(context.Background(), tx); err != nil {
		t.Fatal("narrow policy read validated unrelated settings", err)
	}
}

func TestWriteOmittedPolicyPreservesLegacyDigestAndOriginalReceipt(t *testing.T) {
	ctx := context.Background()
	database, service := openSettingsTest(t)
	request := operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32)}
	legacyOptions := json.RawMessage(`{"revision":1,"timezone_offset_hours":8,"panel_time_offset_seconds":0,"task_timeout_seconds":1800,"random_delay_seconds":0,"max_active_runs":4,"max_queued_runs":100}`)
	request.Intent = operations.Intent{Kind: "settings.panel.update", ResourceType: "settings", ResourceID: "panel", Revisions: map[string]int64{"panel": 1}, Options: legacyOptions}
	original, err := service.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		_, err := tx.ExecContext(ctx, "UPDATE settings SET revision=revision+1")
		return operations.Change{ResourceID: stringPointer("panel"), Result: json.RawMessage(`{"settings":{"revision":2},"scheduler_apply":{"state":"pending","code":"scheduler_pending"}}`)}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	// This input has no enabled_types member, just like pre-policy clients.
	var legacyInput Input
	if err := json.Unmarshal(legacyOptions, &legacyInput); err != nil {
		t.Fatal(err)
	}
	replayed, err := service.Write(ctx, request, legacyInput)
	if err != nil || !reflect.DeepEqual(original, replayed) {
		t.Fatalf("legacy request digest or receipt changed: %v\n%+v\n%+v", err, original, replayed)
	}
	current, err := service.List(ctx)
	if err != nil || current.Revision != 2 {
		t.Fatal("replay mutated settings", current, err)
	}
	var operationCount int
	if err := database.DB.QueryRow("SELECT count(*) FROM operations").Scan(&operationCount); err != nil || operationCount != 1 {
		t.Fatal("legacy replay created an operation", operationCount, err)
	}
}

func TestWritePolicyPersistsAndOmissionPreservesCurrentPolicy(t *testing.T) {
	ctx := context.Background()
	database, service := openSettingsTest(t)
	if _, err := database.DB.Exec("UPDATE settings SET value_json=?", `{"future_setting":{"keep":true}}`); err != nil {
		t.Fatal(err)
	}
	current, err := service.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	input := current.Input()
	input.EnabledTypes["js"] = false
	input.EnabledTypes["ps1"] = runtime.GOOS == "windows"
	request := operations.Request{Principal: "admin", RequestID: strings.Repeat("3", 32), Key: strings.Repeat("4", 32)}
	first, err := service.Write(ctx, request, input)
	if err != nil {
		t.Fatal(err)
	}
	current, err = service.List(ctx)
	if err != nil || current.Revision != 2 || !maps.Equal(current.EnabledTypes, input.EnabledTypes) {
		t.Fatal("explicit policy not persisted", current, err)
	}
	legacyInput := current.Input()
	legacyInput.EnabledTypes = nil
	legacyInput.MaxActiveRuns++
	request.RequestID, request.Key = strings.Repeat("5", 32), strings.Repeat("6", 32)
	if _, err := service.Write(ctx, request, legacyInput); err != nil {
		t.Fatal(err)
	}
	current, err = service.List(ctx)
	if err != nil || current.Revision != 3 || !maps.Equal(current.EnabledTypes, input.EnabledTypes) {
		t.Fatal("omitted policy reset configured policy", current, err)
	}
	var raw string
	if err := database.DB.QueryRow("SELECT value_json FROM settings").Scan(&raw); err != nil || !strings.Contains(raw, `"future_setting":{"keep":true}`) {
		t.Fatal("write discarded unrelated settings", raw, err)
	}
	request.RequestID, request.Key = strings.Repeat("3", 32), strings.Repeat("4", 32)
	replayed, err := service.Write(ctx, request, input)
	if err != nil || !reflect.DeepEqual(first, replayed) {
		t.Fatal("replay replaced original policy receipt", replayed, err)
	}
	input.Revision = 3
	input.EnabledTypes = map[string]bool{"py": true}
	if _, err := service.Write(ctx, request, input); !errors.Is(err, ErrInvalid) {
		t.Fatal("partial policy accepted by service", err)
	}
}

func TestWriteDoesNotRepairCorruptStoredPolicyOrLeaveReceipts(t *testing.T) {
	ctx := context.Background()
	database, service := openSettingsTest(t)
	current, err := service.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	input := current.Input()
	raw := `{"enabled_types":{"py":true}}`
	if _, err := database.DB.Exec("UPDATE settings SET value_json=?", raw); err != nil {
		t.Fatal(err)
	}
	request := operations.Request{Principal: "admin", RequestID: strings.Repeat("7", 32), Key: strings.Repeat("8", 32)}
	if _, err := service.Write(ctx, request, input); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("write silently filled a corrupt stored policy", err)
	}
	var actual string
	var revision, count int
	if err := database.DB.QueryRow("SELECT revision,value_json FROM settings").Scan(&revision, &actual); err != nil || actual != raw || revision != 1 {
		t.Fatal("failed write mutated stored data", revision, actual, err)
	}
	for _, table := range []string{"operations", "operation_requests", "operation_events"} {
		if err := database.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("failed write left partial receipt evidence", table, count, err)
		}
	}
}
