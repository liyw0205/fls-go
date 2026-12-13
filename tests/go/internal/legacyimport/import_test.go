package legacyimport

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

const legacyTaskID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const legacyCollectionID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func openImportTarget(t *testing.T) *store.Store {
	t.Helper()
	return openImportTargetAt(t, t.TempDir())
}

func openImportTargetAt(t *testing.T, root string) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if _, err := database.DB.Exec("INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,1)", strings.Repeat("x", 80)); err != nil {
		t.Fatal(err)
	}
	return database
}

func TestScriptImportPreviewConflictsAndRecovery(t *testing.T) {
	ctx := context.Background()
	targetRoot := t.TempDir()
	database := openImportTargetAt(t, targetRoot)
	sourceRoot := t.TempDir()
	writeLegacySource(t, sourceRoot)
	for _, root := range []string{sourceRoot, targetRoot} {
		directory := filepath.Join(root, "scripts")
		if root == sourceRoot {
			directory = filepath.Join(directory, "jobs")
		}
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	contents := map[string]string{"jobs/task file.py": "print('imported')\n", "config.yml": "label: imported\n", "binary.dat": "\x00\xff\x01", "empty.txt": "", "same.txt": "same", "conflict.txt": "source"}
	for name, content := range contents {
		if err := os.WriteFile(filepath.Join(sourceRoot, "scripts", filepath.FromSlash(name)), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("do not copy"), 0600); err != nil {
		t.Fatal(err)
	}
	linked := os.Symlink(outside, filepath.Join(sourceRoot, "scripts", "unsafe.txt")) == nil
	for name, content := range map[string]string{"same.txt": "same", "conflict.txt": "keep-target"} {
		if err := os.WriteFile(filepath.Join(targetRoot, "scripts", name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	preview, err := PreviewScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || preview.Applied || preview.Pending != 4 || preview.Identical != 1 || preview.Conflicts != 1 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if linked && (len(preview.Skipped) != 1 || preview.Skipped[0] != "unsafe.txt") {
		t.Fatal("source symlink was not skipped", preview)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "scripts", "config.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview published a file", err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "scripts", "jobs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview created a directory", err)
	}
	var rows int
	if err := database.DB.QueryRow("SELECT count(*) FROM migration_runs").Scan(&rows); err != nil || rows != 0 {
		t.Fatal("preview changed ledger", rows, err)
	}
	if _, err := PreviewScripts(ctx, database, sourceRoot, sourceRoot); !errors.Is(err, ErrSource) {
		t.Fatal("overlapping roots accepted", err)
	}
	result, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || !result.Applied || result.Copied != 4 || result.Pending != 0 || result.Identical != 1 || result.Conflicts != 1 {
		t.Fatalf("apply=%+v err=%v", result, err)
	}
	for name, content := range contents {
		source, err := os.ReadFile(filepath.Join(sourceRoot, "scripts", filepath.FromSlash(name)))
		if err != nil || string(source) != content {
			t.Fatal("source changed", name, err)
		}
		want := content
		if name == "conflict.txt" {
			want = "keep-target"
		}
		actual, err := os.ReadFile(filepath.Join(targetRoot, "scripts", filepath.FromSlash(name)))
		if err != nil || string(actual) != want {
			t.Fatal("wrong destination", name, string(actual), err)
		}
	}
	if err := CheckScriptsReady(ctx, database); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "scripts", "unsafe.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source link was copied", err)
	}
	replay, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || !replay.AlreadyRun {
		t.Fatal(replay, err)
	}

	// Simulate a crash after atomic publication, before committing the outcome.
	if err := os.WriteFile(filepath.Join(sourceRoot, "scripts", "recovery.txt"), []byte("recover me"), 0600); err != nil {
		t.Fatal(err)
	}
	source, destination, err := scriptRoots(sourceRoot, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	defer destination.Close()
	plan, err := scriptPlan(ctx, source, destination)
	if err != nil {
		t.Fatal(err)
	}
	id := "legacy_scripts_" + plan.SourceSHA256[:32]
	if err := recordScriptPlan(ctx, database, id, plan); err != nil {
		t.Fatal(err)
	}
	var item files.ImportFile
	for _, entry := range plan.Files {
		if entry.Path == "recovery.txt" {
			item = entry.ImportFile
		}
	}
	record, err := destination.ReserveImport(item)
	if err != nil {
		t.Fatal(err)
	}
	save := func(record files.ImportRecord) error {
		encoded, err := json.Marshal(scriptDiagnostic{record, "prepared"})
		if err != nil {
			return err
		}
		_, err = database.DB.Exec("UPDATE legacy_records SET diagnostic_json=? WHERE migration_id=? AND source_id='recovery.txt'", string(encoded), id)
		return err
	}
	if err := save(record); err != nil {
		t.Fatal(err)
	}
	record, err = destination.PrepareImport(ctx, source, record, save)
	if err != nil {
		t.Fatal(err)
	}
	if err := save(record); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(targetRoot, "scripts", ".fls-write", record.Temporary), filepath.Join(targetRoot, "scripts", "recovery.txt")); err != nil {
		t.Fatal(err)
	}
	if err := CheckScriptsReady(ctx, database); !errors.Is(err, ErrScriptsPending) {
		t.Fatal("pending publication did not block startup", err)
	}
	recovered, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || !recovered.Applied || recovered.Copied != 1 || recovered.Pending != 0 {
		t.Fatal(recovered, err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "scripts", ".fls-write", record.Temporary)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("owned stage not cleaned", err)
	}
	if err := CheckScriptsReady(ctx, database); err != nil {
		t.Fatal(err)
	}
	if _, err := destination.Inspect(ctx, "recovery.txt", ""); err != nil {
		t.Fatal("recovered target is not a safe single-link file", err)
	}

	// A failed ledger commit must leave the service blocked, without losing a published file.
	if err := os.WriteFile(filepath.Join(sourceRoot, "scripts", "commit.txt"), []byte("committed payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`CREATE TRIGGER fail_script_commit BEFORE UPDATE OF phase ON migration_runs WHEN NEW.phase='scripts_complete' BEGIN SELECT RAISE(ABORT,'injected commit failure'); END`); err != nil {
		t.Fatal(err)
	}
	failed, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err == nil || failed.Applied || failed.Copied != 1 {
		t.Fatal("failed commit misreported", failed, err)
	}
	if err := CheckScriptsReady(ctx, database); !errors.Is(err, ErrScriptsPending) {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("DROP TRIGGER fail_script_commit"); err != nil {
		t.Fatal(err)
	}
	committed, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || !committed.Applied || committed.Copied != 1 {
		t.Fatal(committed, err)
	}
	if err := CheckScriptsReady(ctx, database); err != nil {
		t.Fatal(err)
	}

	// A reserved name alone must not authorize deletion or publication of a foreign file.
	if err := os.WriteFile(filepath.Join(sourceRoot, "scripts", "unknown.txt"), []byte("unknown payload"), 0600); err != nil {
		t.Fatal(err)
	}
	unknownPlan, err := scriptPlan(ctx, source, destination)
	if err != nil {
		t.Fatal(err)
	}
	unknownID := "legacy_scripts_" + unknownPlan.SourceSHA256[:32]
	if err := recordScriptPlan(ctx, database, unknownID, unknownPlan); err != nil {
		t.Fatal(err)
	}
	for _, entry := range unknownPlan.Files {
		if entry.Path == "unknown.txt" {
			item = entry.ImportFile
		}
	}
	unknownRecord, err := destination.ReserveImport(item)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(scriptDiagnostic{unknownRecord, "reserved"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("UPDATE legacy_records SET diagnostic_json=? WHERE migration_id=? AND source_id='unknown.txt'", string(encoded), unknownID); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(targetRoot, "scripts", ".fls-write", unknownRecord.Temporary)
	if err := os.WriteFile(foreign, []byte("foreign content"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyScripts(ctx, database, sourceRoot, targetRoot); !errors.Is(err, ErrScriptsPending) {
		t.Fatal("unowned staging file was accepted", err)
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "foreign content" {
		t.Fatal("unowned file changed", err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "scripts", "unknown.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unowned file was published", err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "scripts", "unknown.txt"), []byte("different source"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyScripts(ctx, database, sourceRoot, targetRoot); !errors.Is(err, ErrScriptsPending) {
		t.Fatal("changed source replaced pending intent", err)
	}
}

func writeLegacySource(t *testing.T, root string) map[string][]byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "jobs", "task file.py")
	task := map[string]any{
		"id": legacyTaskID, "name": "Import me", "command": "task \"" + script + "\" --label \"hello there\"",
		"config_path": filepath.Join(root, "scripts", "config.yml"), "collection_id": legacyCollectionID, "proxy_id": "proxy-1",
		"env": map[string]string{"TASK_TOKEN": "task-secret"}, "enabled": true,
		"notify":       map[string]any{"mode": "custom", "ids": []string{"notify-1"}},
		"random_delay": map[string]any{"mode": "custom", "seconds": 5},
		"retry":        map[string]any{"attempts": 2, "interval_seconds": 30},
		"run_count":    4, "pinned": true, "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z",
	}
	files := map[string]any{
		"collections.json": []any{map[string]any{"id": legacyCollectionID, "name": "Imported", "remark": "kept", "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z"}, "not-an-object"},
		"tasks.json":       []any{task, "not-an-object"},
		"task_history.json": []any{
			map[string]any{
				"id": "history-running", "task_id": legacyTaskID, "task_name": "Import me", "command": task["command"],
				"source": "manual", "status": "running", "retry_attempt": 0, "max_retries": 2,
				"start_at": "2026-01-04 03:04:05", "duration_seconds": 0, "log_file": "logs/task-1.log", "message": "仍在运行",
			},
			map[string]any{
				"id": "history-finished", "task_id": "deleted-task", "task_name": "Deleted task", "command": "python old.py",
				"source": "retry", "status": "success", "retry_attempt": 1, "max_retries": 2,
				"start_at": "2026-01-05T03:04:05Z", "end_at": "2026-01-05T03:04:17.5Z", "duration_seconds": 12.5, "return_code": 0,
			},
		},
		"global_env.json": map[string]string{"GLOBAL_TOKEN": "global-secret", "SHARED": "source-value"},
		"proxies.json": []any{map[string]any{
			"id": "proxy-1", "name": "Imported proxy", "type": "socks5", "host": "proxy.example.test", "port": "1080",
			"username": "user", "password": "proxy-secret", "enabled": true,
			"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z",
		}},
		"config.json": map[string]any{
			"timezone_offset_hours": -5,
			"notify_items": []any{map[string]any{
				"id": "notify-1", "name": "Imported channel", "channel": "pushplus",
				"config": map[string]string{"PUSH_PLUS_TOKEN": "notify-secret"}, "enabled": true, "log_mode": "trimmed",
				"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z",
			}},
			"notify_default_ids": []string{"notify-1"},
		},
	}
	contents := make(map[string][]byte, len(files))
	for name, value := range files {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		contents[name] = data
		if err := os.WriteFile(filepath.Join(root, "data", name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return contents
}

func TestPreviewAndApplyImportsSupportedDataWithoutOverwriting(t *testing.T) {
	ctx := context.Background()
	database := openImportTarget(t)
	oldGlobal, err := database.SealSecret("environment", "global", "SHARED", []byte("keep-target-value"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("INSERT INTO environment(key,value_cipher,updated_at) VALUES('SHARED',?, '2026-01-01T00:00:00Z')", oldGlobal); err != nil {
		t.Fatal(err)
	}
	sourceRoot := t.TempDir()
	sourceFiles := writeLegacySource(t, sourceRoot)
	preview, err := Preview(ctx, database, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Collections != 1 || preview.Tasks != 1 || preview.RunHistory != 2 || preview.Proxies != 1 || preview.NotificationChannels != 1 || preview.NotificationDefaults != 1 || preview.GlobalEnv != 1 || preview.Skipped["global_env_conflict"] != 1 || preview.Skipped["invalid_collection"] != 1 || preview.Skipped["invalid_task"] != 1 || preview.Skipped["unmapped_run_history_task"] != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	for table, want := range map[string]int{"collections": 0, "tasks": 0, "runs": 0, "legacy_run_owners": 0, "task_env": 0, "proxies": 0, "notification_channels": 0, "notification_defaults": 0, "migration_runs": 0} {
		var count int
		if err := database.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
			t.Fatalf("preview changed %s: count=%d err=%v", table, count, err)
		}
	}
	for name, before := range sourceFiles {
		after, err := os.ReadFile(filepath.Join(sourceRoot, "data", name))
		if err != nil || string(after) != string(before) {
			t.Fatalf("preview changed source file %s: %v", name, err)
		}
	}

	result, err := Apply(ctx, database, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Applied || result.AlreadyRun || result.Collections != 1 || result.Tasks != 1 || result.RunHistory != 2 || result.Proxies != 1 || result.NotificationChannels != 1 || result.NotificationDefaults != 1 || result.GlobalEnv != 1 || result.Skipped["global_env_conflict"] != 1 || result.Skipped["unmapped_run_history_task"] != 1 {
		t.Fatalf("unexpected apply result: %+v", result)
	}
	var taskID, status, endAt, logID, message string
	var released int
	if err := database.DB.QueryRow(`SELECT COALESCE(task_id,''),status,COALESCE(end_at,''),COALESCE(log_id,''),message,slot_released FROM runs WHERE id=?`, importedRunID("history-running")).Scan(&taskID, &status, &endAt, &logID, &message, &released); err != nil {
		t.Fatal(err)
	}
	if taskID != legacyTaskID || status != "unknown" || endAt != "" || logID != "" || released != 1 || !strings.Contains(message, "无法确认") {
		t.Fatalf("active history was not made an unoccupied unknown snapshot: task=%q status=%q end=%q log=%q released=%d message=%q", taskID, status, endAt, logID, released, message)
	}
	var source string
	var duration float64
	var returnCode int64
	if err := database.DB.QueryRow(`SELECT COALESCE(task_id,''),source,status,duration_seconds,return_code FROM runs WHERE id=?`, importedRunID("history-finished")).Scan(&taskID, &source, &status, &duration, &returnCode); err != nil {
		t.Fatal(err)
	}
	if taskID != "" || source != "retry" || status != "success" || duration != 12.5 || returnCode != 0 {
		t.Fatalf("historical snapshot was not preserved: task=%q source=%q status=%q duration=%v return=%d", taskID, source, status, duration, returnCode)
	}
	var owner string
	if err := database.DB.QueryRow("SELECT principal FROM legacy_run_owners WHERE run_id=?", importedRunID("history-running")).Scan(&owner); err != nil || owner != "admin" {
		t.Fatalf("legacy run ownership was not recorded: owner=%q err=%v", owner, err)
	}
	runs, err := runner.NewService(database, operations.New(database), runner.Options{RuntimeRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runs.Close(context.Background()); runs.Wait() })
	page, err := runs.List(ctx, "admin", runner.Query{}, 1, 10)
	if err != nil || page.Total != 2 {
		t.Fatalf("imported history not visible to admin: total=%d err=%v", page.Total, err)
	}
	other, err := runs.List(ctx, "other", runner.Query{}, 1, 10)
	if err != nil || other.Total != 0 {
		t.Fatalf("imported history crossed principals: total=%d err=%v", other.Total, err)
	}
	detail, err := runs.Get(ctx, "admin", importedRunID("history-running"))
	if err != nil || detail.LegacySourceID == nil || *detail.LegacySourceID != "history-running" || detail.StartedAt == nil || detail.StartedAt.Format(time.RFC3339Nano) != "2026-01-04T08:04:05Z" {
		t.Fatalf("imported history detail or source timezone was lost: %+v %v", detail, err)
	}
	if _, err := runs.Get(ctx, "other", detail.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("imported history detail crossed principals: %v", err)
	}
	if _, err := runs.GetOperation(ctx, "admin", importedRunID("history-running")); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("legacy history fabricated an original operation receipt: %v", err)
	}
	dashboard, err := runs.ReadDashboard(ctx, "admin")
	if err != nil || dashboard.Runs.Total != 2 || dashboard.Runs.Occupied != 0 || dashboard.Runs.ByStatus["unknown"] != 1 || len(dashboard.RecentRuns) != 2 {
		t.Fatalf("dashboard lost imported snapshots or occupied capacity: %+v %v", dashboard, err)
	}
	export, err := runs.OpenExport(ctx, "admin", runner.Query{TaskID: legacyTaskID})
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	writeErr := export.WriteCSV(&output)
	if err := errors.Join(writeErr, export.Close()); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(output.String())).ReadAll()
	if err != nil || len(rows) != 2 || len(rows[0]) != 25 || rows[1][0] != detail.ID || rows[1][18] != "" || rows[1][19] != "" || rows[1][23] != "true" {
		t.Fatalf("filtered export lost legacy snapshot or invented exit/log evidence: %v %v", rows, err)
	}
	var command, configPath string
	if err := database.DB.QueryRow("SELECT command,config_path FROM tasks WHERE id=?", legacyTaskID).Scan(&command, &configPath); err != nil {
		t.Fatal(err)
	}
	if command != "task 'jobs/task file.py' --label 'hello there'" || configPath != "config.yml" {
		t.Fatalf("legacy script paths were not rebased: command=%q config_path=%q", command, configPath)
	}
	var proxyID, notifyJSON string
	if err := database.DB.QueryRow("SELECT proxy_id,notify_json FROM tasks WHERE id=?", legacyTaskID).Scan(&proxyID, &notifyJSON); err != nil {
		t.Fatal(err)
	}
	if proxyID != "proxy-1" || notifyJSON != `{"ids":["notify-1"],"mode":"custom"}` {
		t.Fatalf("task references were not preserved: proxy=%q notify=%s", proxyID, notifyJSON)
	}
	var defaultChannel string
	if err := database.DB.QueryRow("SELECT channel_id FROM notification_defaults").Scan(&defaultChannel); err != nil || defaultChannel != "notify-1" {
		t.Fatalf("notification default was not imported: channel=%q err=%v", defaultChannel, err)
	}
	for _, item := range []struct {
		query, resource, id, key, want string
	}{
		{"SELECT value_cipher FROM task_env WHERE task_id='" + legacyTaskID + "' AND key='TASK_TOKEN'", "task_env", legacyTaskID, "TASK_TOKEN", "task-secret"},
		{"SELECT value_cipher FROM environment WHERE key='GLOBAL_TOKEN'", "environment", "global", "GLOBAL_TOKEN", "global-secret"},
		{"SELECT password_cipher FROM proxies WHERE id='proxy-1'", "proxies", "proxy-1", "password", "proxy-secret"},
		{"SELECT secrets_cipher FROM notification_channels WHERE id='notify-1'", "notification_channels", "notify-1", "secrets", `{"PUSH_PLUS_TOKEN":"notify-secret"}`},
	} {
		var ciphertext []byte
		if err := database.DB.QueryRow(item.query).Scan(&ciphertext); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(ciphertext), item.want) {
			t.Fatalf("plaintext secret stored for %s", item.key)
		}
		plain, err := database.OpenSecret(item.resource, item.id, item.key, ciphertext)
		if err != nil || string(plain) != item.want {
			t.Fatalf("secret could not be opened for %s: %q %v", item.key, plain, err)
		}
	}
	shared, err := database.OpenSecret("environment", "global", "SHARED", oldGlobal)
	if err != nil || string(shared) != "keep-target-value" {
		t.Fatalf("target value was overwritten: %q %v", shared, err)
	}
	again, err := Apply(ctx, database, sourceRoot)
	if err != nil || !again.AlreadyRun || again.Applied || again.Tasks != 1 || again.RunHistory != 2 || again.Proxies != 1 || again.NotificationChannels != 1 || again.NotificationDefaults != 1 {
		t.Fatalf("repeat import was not idempotent: %+v %v", again, err)
	}
	historyData, err := os.ReadFile(filepath.Join(sourceRoot, "data", "task_history.json"))
	if err != nil {
		t.Fatal(err)
	}
	var history []map[string]any
	if err := json.Unmarshal(historyData, &history); err != nil {
		t.Fatal(err)
	}
	history = append(history, map[string]any{
		"id": "history-new", "task_id": legacyTaskID, "task_name": "Import me", "command": "python new.py",
		"source": "manual", "status": "failed", "start_at": "2026-01-06T03:04:05Z", "end_at": "2026-01-06T03:04:08Z", "return_code": 1,
	}, map[string]any{
		"id": "history-incomplete", "source": "cron", "status": "stopped", "command": "",
		"start_at": "invalid", "return_code": json.Number("9007199254740993"),
	})
	updatedHistory, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "task_history.json"), updatedHistory, 0600); err != nil {
		t.Fatal(err)
	}
	updated, err := Apply(ctx, database, sourceRoot)
	if err != nil || !updated.Applied || updated.RunHistory != 2 || updated.Skipped["run_history_id_conflict"] != 2 || updated.Skipped["invalid_run_history_start_time"] != 1 || updated.Skipped["invalid_run_history_return_code"] != 1 {
		t.Fatalf("changed source duplicated prior history instead of importing only the new record: %+v %v", updated, err)
	}
	var importedTask string
	if err := database.DB.QueryRow("SELECT COALESCE(task_id,'') FROM runs WHERE id=?", importedRunID("history-new")).Scan(&importedTask); err != nil || importedTask != legacyTaskID {
		t.Fatalf("new history did not retain the existing task reference: task=%q err=%v", importedTask, err)
	}
	incomplete, err := runs.Get(ctx, "admin", importedRunID("history-incomplete"))
	if err != nil || incomplete.StartedAt != nil || incomplete.EndedAt != nil || incomplete.ReturnCode != nil || incomplete.Command != "" || !strings.Contains(incomplete.Message, "缺少有效开始时间") {
		t.Fatalf("incomplete history fabricated an execution snapshot: %+v %v", incomplete, err)
	}
	for _, statement := range []string{
		"UPDATE legacy_run_owners SET principal='other' WHERE run_id=?",
		"DELETE FROM legacy_run_owners WHERE run_id=?",
		"UPDATE runs SET command='changed' WHERE id=?",
		"UPDATE runs SET stop_requested=1 WHERE id=?",
		"UPDATE runs SET delay_seconds=5 WHERE id=?",
		"INSERT INTO run_submissions(principal,operation_id,run_id) VALUES('admin','fake',?)",
	} {
		if _, err := database.DB.Exec(statement, detail.ID); err == nil {
			t.Fatalf("legacy ownership or snapshot became mutable: %s", statement)
		}
	}
	if _, err := database.DB.Exec("UPDATE runs SET task_id=? WHERE id=?", legacyTaskID, importedRunID("history-finished")); err == nil {
		t.Fatal("unmapped legacy history was rebound to a new task")
	}
	if _, err := database.DB.Exec("DELETE FROM tasks WHERE id=?", legacyTaskID); err != nil {
		t.Fatalf("task deletion was blocked by released legacy history: %v", err)
	}
	deleted, err := runs.Get(ctx, "admin", detail.ID)
	if err != nil || deleted.TaskID != nil || deleted.TaskName != detail.TaskName || deleted.Command != detail.Command || deleted.LegacySourceID == nil {
		t.Fatalf("task deletion lost the legacy snapshot: %+v %v", deleted, err)
	}
}

func TestApplyRollsBackAllSupportedDataOnLedgerFailure(t *testing.T) {
	database := openImportTarget(t)
	sourceRoot := t.TempDir()
	writeLegacySource(t, sourceRoot)
	if _, err := database.DB.Exec(`CREATE TRIGGER reject_import_ledger BEFORE INSERT ON migration_runs BEGIN SELECT RAISE(ABORT,'injected ledger failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), database, sourceRoot); err == nil {
		t.Fatal("injected ledger failure did not abort import")
	}
	for table, want := range map[string]int{"collections": 0, "tasks": 0, "runs": 0, "legacy_run_owners": 0, "task_env": 0, "environment": 0, "proxies": 0, "notification_channels": 0, "notification_defaults": 0, "migration_runs": 0} {
		var count int
		if err := database.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
			t.Fatalf("partial import remained in %s: count=%d err=%v", table, count, err)
		}
	}
}

func TestRebaseLegacyPathFindsScriptsRootAfterInstallationMove(t *testing.T) {
	root := filepath.Join(t.TempDir(), "scripts")
	for legacyPath, want := range map[string]string{
		`/old/install/fls/scripts/jobs/task.py`:   "jobs/task.py",
		`C:\old\install\fls\scripts\jobs\task.py`: "jobs/task.py",
	} {
		if got := rebaseLegacyPath(legacyPath, root); got != want {
			t.Errorf("rebaseLegacyPath(%q) = %q, want %q", legacyPath, got, want)
		}
	}
}
