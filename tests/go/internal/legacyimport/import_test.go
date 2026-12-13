package legacyimport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/store"
)

func openImportTarget(t *testing.T) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if _, err := database.DB.Exec("INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,1)", strings.Repeat("x", 80)); err != nil {
		t.Fatal(err)
	}
	return database
}

func writeLegacySource(t *testing.T, root string) map[string][]byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "jobs", "task file.py")
	task := map[string]any{
		"id": "task-1", "name": "Import me", "command": "task \"" + script + "\" --label \"hello there\"",
		"config_path": filepath.Join(root, "scripts", "config.yml"), "collection_id": "collection-1", "proxy_id": "proxy-1",
		"env": map[string]string{"TASK_TOKEN": "task-secret"}, "enabled": true,
		"notify":       map[string]any{"mode": "custom", "ids": []string{"notify-1"}},
		"random_delay": map[string]any{"mode": "custom", "seconds": 5},
		"retry":        map[string]any{"attempts": 2, "interval_seconds": 30},
		"run_count":    4, "pinned": true, "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z",
	}
	files := map[string]any{
		"collections.json": []any{map[string]any{"id": "collection-1", "name": "Imported", "remark": "kept", "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z"}, "not-an-object"},
		"tasks.json":       []any{task, "not-an-object"},
		"global_env.json":  map[string]string{"GLOBAL_TOKEN": "global-secret", "SHARED": "source-value"},
		"proxies.json": []any{map[string]any{
			"id": "proxy-1", "name": "Imported proxy", "type": "socks5", "host": "proxy.example.test", "port": "1080",
			"username": "user", "password": "proxy-secret", "enabled": true,
			"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z",
		}},
		"config.json": map[string]any{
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
	if preview.Collections != 1 || preview.Tasks != 1 || preview.Proxies != 1 || preview.NotificationChannels != 1 || preview.NotificationDefaults != 1 || preview.GlobalEnv != 1 || preview.Skipped["global_env_conflict"] != 1 || preview.Skipped["invalid_collection"] != 1 || preview.Skipped["invalid_task"] != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	for table, want := range map[string]int{"collections": 0, "tasks": 0, "task_env": 0, "proxies": 0, "notification_channels": 0, "notification_defaults": 0, "migration_runs": 0} {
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
	if !result.Applied || result.AlreadyRun || result.Collections != 1 || result.Tasks != 1 || result.Proxies != 1 || result.NotificationChannels != 1 || result.NotificationDefaults != 1 || result.GlobalEnv != 1 || result.Skipped["global_env_conflict"] != 1 {
		t.Fatalf("unexpected apply result: %+v", result)
	}
	var command, configPath string
	if err := database.DB.QueryRow("SELECT command,config_path FROM tasks WHERE id='task-1'").Scan(&command, &configPath); err != nil {
		t.Fatal(err)
	}
	if command != "task 'jobs/task file.py' --label 'hello there'" || configPath != "config.yml" {
		t.Fatalf("legacy script paths were not rebased: command=%q config_path=%q", command, configPath)
	}
	var proxyID, notifyJSON string
	if err := database.DB.QueryRow("SELECT proxy_id,notify_json FROM tasks WHERE id='task-1'").Scan(&proxyID, &notifyJSON); err != nil {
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
		{"SELECT value_cipher FROM task_env WHERE task_id='task-1' AND key='TASK_TOKEN'", "task_env", "task-1", "TASK_TOKEN", "task-secret"},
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
	if err != nil || !again.AlreadyRun || again.Applied || again.Tasks != 1 || again.Proxies != 1 || again.NotificationChannels != 1 || again.NotificationDefaults != 1 {
		t.Fatalf("repeat import was not idempotent: %+v %v", again, err)
	}
}

func TestApplyRollsBackAllSupportedDataOnTaskFailure(t *testing.T) {
	database := openImportTarget(t)
	sourceRoot := t.TempDir()
	writeLegacySource(t, sourceRoot)
	if _, err := database.DB.Exec(`CREATE TRIGGER reject_imported_task BEFORE INSERT ON tasks BEGIN SELECT RAISE(ABORT,'injected task failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), database, sourceRoot); err == nil {
		t.Fatal("injected task failure did not abort import")
	}
	for table, want := range map[string]int{"collections": 0, "tasks": 0, "task_env": 0, "environment": 0, "proxies": 0, "notification_channels": 0, "notification_defaults": 0, "migration_runs": 0} {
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
