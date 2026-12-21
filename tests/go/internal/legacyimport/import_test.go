package legacyimport

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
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
	if err := CheckFilesReady(ctx, database); err != nil {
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
		encoded, err := json.Marshal(fileDiagnostic{record, "prepared"})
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
	if err := CheckFilesReady(ctx, database); !errors.Is(err, ErrScriptsPending) {
		t.Fatal("pending publication did not block startup", err)
	}
	recovered, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || !recovered.Applied || recovered.Copied != 1 || recovered.Pending != 0 {
		t.Fatal(recovered, err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "scripts", ".fls-write", record.Temporary)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("owned stage not cleaned", err)
	}
	if err := CheckFilesReady(ctx, database); err != nil {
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
	if err := CheckFilesReady(ctx, database); !errors.Is(err, ErrScriptsPending) {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("DROP TRIGGER fail_script_commit"); err != nil {
		t.Fatal(err)
	}
	committed, err := ApplyScripts(ctx, database, sourceRoot, targetRoot)
	if err != nil || !committed.Applied || committed.Copied != 1 {
		t.Fatal(committed, err)
	}
	if err := CheckFilesReady(ctx, database); err != nil {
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
	encoded, err := json.Marshal(fileDiagnostic{unknownRecord, "reserved"})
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

func TestLogImportMappingIsolationAndRecovery(t *testing.T) {
	ctx := context.Background()
	targetRoot, sourceRoot := t.TempDir(), t.TempDir()
	database := openImportTargetAt(t, targetRoot)
	writeLegacySource(t, sourceRoot)
	history := []map[string]any{}
	for _, reference := range []struct {
		id   string
		path any
	}{
		{"shared-a", "/moved/old/log/shared.log"}, {"shared-b", `C:\old\log\shared.log`},
		{"empty", "empty.log"}, {"conflict", "log/conflict.log"}, {"same", "same.log"},
		{"missing", "missing.log"}, {"invalid", "../log/shared.log"}, {"foreign", "foreign.log"},
		{"malformed", map[string]string{"path": "shared.log"}}, {"linked", "linked.log"},
		{"public", "public.log"},
	} {
		history = append(history, map[string]any{"id": reference.id, "source": "manual", "status": "success", "log_file": reference.path})
	}
	encoded, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "task_history.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sourceRoot, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{"shared.log": "attempt 1\n\x00\xff\nattempt 2\n", "empty.log": "", "conflict.log": "source", "same.log": "identical", "foreign.log": "not ours", "public.log": "public target"}
	for name, content := range contents {
		if err := os.WriteFile(filepath.Join(sourceRoot, "log", name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(sourceRoot, "log", "shared.log"), filepath.Join(sourceRoot, "log", "linked.log")); err != nil && !errors.Is(err, os.ErrPermission) {
		t.Log("symlink fixture unavailable", err)
	}
	input, err := readSource(sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	foreignID := importedRunID("foreign")
	if _, err := database.DB.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,created_at)
VALUES(?,'Foreign','','manual','success',1,'2026-01-01T00:00:00Z')`, foreignID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("INSERT INTO legacy_run_owners VALUES(?,'other','foreign',?)", foreignID, input.hash); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewLogs(ctx, database, sourceRoot, targetRoot)
	if err != nil || preview.Applied || preview.Pending != 5 {
		t.Fatal("bad read-only log preview", preview, err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview created log directory", err)
	}
	var ledger int
	if err := database.DB.QueryRow("SELECT count(*) FROM migration_runs").Scan(&ledger); err != nil || ledger != 0 {
		t.Fatal("preview wrote ledger", ledger, err)
	}
	if _, err := PreviewLogs(ctx, database, sourceRoot, sourceRoot); !errors.Is(err, ErrSource) {
		t.Fatal("overlapping roots accepted", err)
	}
	t.Run("parent_directory_aliases", func(t *testing.T) {
		alias := filepath.Join(t.TempDir(), "parent")
		if err := os.Symlink(filepath.Dir(sourceRoot), alias); err != nil {
			t.Skipf("directory symlink fixture unavailable: %v", err)
		}
		aliasedSource := filepath.Join(alias, filepath.Base(sourceRoot))
		for _, roots := range [][2]string{
			{sourceRoot, aliasedSource}, {aliasedSource, sourceRoot},
			{sourceRoot, filepath.Join(aliasedSource, "log")},
			{filepath.Join(sourceRoot, "log"), aliasedSource},
		} {
			if _, _, err := importPaths(roots[0], roots[1]); !errors.Is(err, ErrSource) {
				t.Fatalf("aliased overlapping roots accepted: %v: %v", roots, err)
			}
		}
		if _, err := PreviewLogs(ctx, database, sourceRoot, aliasedSource); !errors.Is(err, ErrSource) {
			t.Fatal("log preview accepted aliased overlapping roots", err)
		}
		if _, err := PreviewLogs(ctx, database, aliasedSource, targetRoot); err != nil {
			t.Fatal("disjoint aliased root rejected", err)
		}
	})
	if _, err := Apply(ctx, database, sourceRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("default JSON import copied logs", err)
	}
	if err := os.Mkdir(filepath.Join(targetRoot, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"conflict.log": "keep target", "same.log": "identical"} {
		id := importedLogID(input.hash, name)
		if err := os.WriteFile(filepath.Join(targetRoot, "log", id+".log"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	publicPath := filepath.Join(targetRoot, "log", importedLogID(input.hash, "public.log")+".log")
	if err := os.WriteFile(publicPath, []byte("public target"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(publicPath, 0644); err != nil {
		t.Fatal(err)
	}
	wantIdentical, wantConflicts, wantBindings := 1, 2, 4
	if runtime.GOOS == "windows" {
		wantIdentical, wantConflicts, wantBindings = 2, 1, 5
	}
	result, err := ApplyLogs(ctx, database, sourceRoot, targetRoot)
	if err != nil || !result.Applied || result.Copied != 2 || result.Identical != wantIdentical || result.Conflicts != wantConflicts || result.Pending != 0 {
		t.Fatal(result, err)
	}
	service, err := runner.NewService(database, operations.New(database), runner.Options{RuntimeRoot: targetRoot})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close(ctx) })
	sharedID := importedLogID(input.hash, "shared.log")
	for _, id := range []string{"shared-a", "shared-b", "empty", "same"} {
		runID := importedRunID(id)
		run, err := service.Get(ctx, "admin", runID)
		if err != nil || run.LogID == nil || run.StartedAt != nil || run.LegacySourceID == nil {
			t.Fatal("log projection fabricated a start or lost history", run, err)
		}
		if strings.HasPrefix(id, "shared-") && *run.LogID != sharedID {
			t.Fatal("shared log was split", run)
		}
		var raw sql.NullString
		if err := database.DB.QueryRow("SELECT log_id FROM runs WHERE id=?", runID).Scan(&raw); err != nil || raw.Valid {
			t.Fatal("immutable snapshot was rewritten", raw, err)
		}
		file, err := service.OpenLog(ctx, "admin", *run.LogID)
		if err != nil {
			t.Fatal(err)
		}
		actual, readErr := io.ReadAll(file)
		closeErr := file.Close()
		name := id + ".log"
		if strings.HasPrefix(id, "shared-") {
			name = "shared.log"
		}
		if readErr != nil || closeErr != nil || string(actual) != contents[name] {
			t.Fatal("wrong log bytes", id, readErr, closeErr)
		}
		if _, err := service.GetOperation(ctx, "admin", runID); !errors.Is(err, operations.ErrNotFound) {
			t.Fatal("fabricated original operation", err)
		}
	}
	if _, err := service.OpenLog(ctx, "other", sharedID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("log crossed principal boundary", err)
	}
	for _, id := range []string{"conflict", "missing", "invalid", "malformed", "linked", "public"} {
		if id == "public" && runtime.GOOS == "windows" {
			continue
		}
		run, err := service.Get(ctx, "admin", importedRunID(id))
		if err != nil || run.LogID != nil {
			t.Fatal("unsafe or missing log was bound", id, run, err)
		}
	}
	page, err := service.List(ctx, "admin", runner.Query{}, 1, 20)
	if err != nil || page.Total != 10 {
		t.Fatal("history ownership changed", page, err)
	}
	bound := 0
	for _, run := range page.Items {
		if run.LogID != nil {
			bound++
		}
	}
	if bound != wantBindings {
		t.Fatal("list missed log projection", bound)
	}
	dashboard, err := service.ReadDashboard(ctx, "admin")
	if err != nil || len(dashboard.RecentRuns) != 10 {
		t.Fatal(dashboard, err)
	}
	bound = 0
	for _, run := range dashboard.RecentRuns {
		if run.LogID != nil {
			bound++
		}
	}
	if bound != wantBindings {
		t.Fatal("dashboard missed log projection", bound)
	}
	export, err := service.OpenExport(ctx, "admin", runner.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var csvData strings.Builder
	if err := export.WriteCSV(&csvData); err != nil {
		export.Close()
		t.Fatal(err)
	}
	export.Close()
	rows, err := csv.NewReader(strings.NewReader(csvData.String())).ReadAll()
	if err != nil || len(rows) != 11 || len(rows[0]) != 25 || !strings.Contains(csvData.String(), sharedID) {
		t.Fatal("CSV missed log binding", rows, err)
	}
	for _, statement := range []string{
		"UPDATE legacy_run_logs SET log_id=log_id", "DELETE FROM legacy_run_logs", "UPDATE legacy_log_files SET size=size", "DELETE FROM legacy_log_files",
		"UPDATE logs SET file_identity_json=file_identity_json WHERE source='legacy'", "DELETE FROM logs WHERE source='legacy'",
	} {
		if _, err := database.DB.Exec(statement); err == nil {
			t.Fatal("mutable imported log evidence", statement)
		}
	}
	conflict, err := os.ReadFile(filepath.Join(targetRoot, "log", importedLogID(input.hash, "conflict.log")+".log"))
	if err != nil || string(conflict) != "keep target" {
		t.Fatal("conflict overwritten", err)
	}
	for name, content := range contents {
		actual, err := os.ReadFile(filepath.Join(sourceRoot, "log", name))
		if err != nil || string(actual) != content {
			t.Fatal("source changed", name, err)
		}
	}
	replay, err := ApplyLogs(ctx, database, sourceRoot, targetRoot)
	if err != nil || !replay.AlreadyRun || replay.Applied {
		t.Fatal("log replay was not idempotent", replay, err)
	}

	// Completion failure rolls back bindings, not the already published bytes.
	missingPath := filepath.Join(sourceRoot, "log", "missing.log")
	if err := os.WriteFile(missingPath, []byte("recovered log"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(missingPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`CREATE TRIGGER fail_log_commit BEFORE UPDATE OF phase ON migration_runs WHEN NEW.phase='logs_complete' BEGIN SELECT RAISE(ABORT,'injected log commit failure'); END`); err != nil {
		t.Fatal(err)
	}
	failed, err := ApplyLogs(ctx, database, sourceRoot, targetRoot)
	if err == nil || failed.Applied || failed.Copied != 1 {
		t.Fatal("failed completion looked successful", failed, err)
	}
	if err := CheckFilesReady(ctx, database); !errors.Is(err, ErrLogsPending) {
		t.Fatal("pending logs did not block startup", err)
	}
	run, err := service.Get(ctx, "admin", importedRunID("missing"))
	if err != nil || run.LogID != nil {
		t.Fatal("failed binding transaction leaked", run, err)
	}
	if err := os.WriteFile(missingPath, []byte("changed source"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyLogs(ctx, database, sourceRoot, targetRoot); !errors.Is(err, ErrLogsPending) {
		t.Fatal("pending source change accepted", err)
	}
	if err := os.WriteFile(missingPath, []byte("recovered log"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(missingPath, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("DROP TRIGGER fail_log_commit"); err != nil {
		t.Fatal(err)
	}
	recovered, err := ApplyLogs(ctx, database, sourceRoot, targetRoot)
	if err != nil || !recovered.Applied || recovered.Copied != 1 {
		t.Fatal("log publication was not recovered", recovered, err)
	}
	if err := CheckFilesReady(ctx, database); err != nil {
		t.Fatal(err)
	}
	run, err = service.Get(ctx, "admin", importedRunID("missing"))
	if err != nil || run.LogID == nil {
		t.Fatal("recovered binding missing", run, err)
	}

	sharedPath := filepath.Join(targetRoot, "log", sharedID+".log")
	if err := os.WriteFile(sharedPath, []byte(strings.Repeat("x", len(contents["shared.log"]))), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.OpenLog(ctx, "admin", sharedID); !errors.Is(err, runner.ErrLog) {
		t.Fatal("same-inode content replacement accepted", err)
	}
	if err := os.Rename(sharedPath, sharedPath+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedPath, []byte(contents["shared.log"]), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.OpenLog(ctx, "admin", sharedID); !errors.Is(err, runner.ErrLog) {
		t.Fatal("same-content identity replacement accepted", err)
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

func TestOptionalSettingsImportIncludesLegacyTaskTypes(t *testing.T) {
	ctx := context.Background()
	target := openImportTarget(t)
	sourceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceRoot, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	types := map[string]bool{"py": true, "sh": true, "js": false, "ts": false, "ps1": false, "bat": false, "php": true, "rb": false, "pl": false, "lua": false, "jar": false}
	config, err := json.Marshal(map[string]any{"task_types": types, "task_timeout_seconds": 2400})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "data", "config.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewSettings(ctx, target, sourceRoot, t.TempDir())
	if err != nil || preview.Pending != 2 {
		t.Fatalf("settings preview: %#v %v", preview, err)
	}
	if len(preview.Items) != len(settingRules)+1 || preview.Items[len(preview.Items)-1].Key != "task_types" || preview.Items[len(preview.Items)-1].State != "new" {
		t.Fatalf("task_types was not previewed as a supported setting: %#v", preview.Items)
	}
	result, err := ApplySettings(ctx, target, sourceRoot, t.TempDir())
	if err != nil || !result.Applied || result.Imported != 2 {
		t.Fatalf("settings apply: %#v %v", result, err)
	}
	var revision int64
	var raw string
	if err := target.DB.QueryRow("SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&revision, &raw); err != nil {
		t.Fatal(err)
	}
	settings, err := panelsettings.Parse(raw, revision)
	if err != nil || settings.EnabledTypes["js"] || !settings.EnabledTypes["py"] {
		t.Fatalf("imported script type policy: %#v %v", settings.EnabledTypes, err)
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
