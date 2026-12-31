package tasks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
)

func fixture(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, operations.New(db)), db
}
func request(n int) operations.Request {
	key := fmt.Sprintf("%032x", n)
	return operations.Request{Principal: "admin", RequestID: key, Key: key}
}
func input() Input { return Input{Name: "Synthetic task", Command: "printf test"} }

// envValue wraps an environment variable value for the patch-shaped Input.Env map;
// a nil entry deletes that key while omitted keys keep their stored ciphertext.
func envValue(text string) *string { return &text }

func created(t *testing.T, s *Service, n int, in Input) (Task, operations.Receipt) {
	t.Helper()
	receipt, err := s.Create(context.Background(), request(n), in)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Task Task `json:"task"`
	}
	if err = json.Unmarshal(receipt.Result, &result); err != nil || result.Task.ID == "" {
		t.Fatal(receipt, err)
	}
	return result.Task, receipt
}

func TestCRUDReplayRevisionAndSecretRedaction(t *testing.T) {
	s, db := fixture(t)
	in := input()
	env := map[string]*string{"TOKEN": envValue("synthetic-private-value"), "EMPTY": envValue("")}
	in.Env = &env
	task, first := created(t, s, 1, in)
	data, _ := json.Marshal(task)
	if strings.Contains(string(data), *env["TOKEN"]) || !task.EnvSet["TOKEN"] || !task.Enabled || task.Revision != 1 {
		t.Fatal(task)
	}
	if bytes.Contains(first.Result, []byte(*env["TOKEN"])) {
		t.Fatal("receipt exposed environment")
	}
	var cipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='TOKEN'", task.ID).Scan(&cipher); err != nil || bytes.Contains(cipher, []byte(*env["TOKEN"])) {
		t.Fatal("plaintext stored", err)
	}
	flag, err := s.Flag(context.Background(), request(2), task.ID, 1, "enabled", false)
	if err != nil || flag.State != "succeeded" {
		t.Fatal(flag, err)
	}
	alias := request(1)
	alias.RequestID = request(3).RequestID
	replay, err := s.Create(context.Background(), alias, in)
	if err != nil || replay.ID != first.ID || !bytes.Equal(replay.Result, first.Result) {
		t.Fatal("original result lost", replay, err)
	}
	current, err := s.Get(context.Background(), task.ID)
	if err != nil || current.Enabled || current.Revision != 2 {
		t.Fatal(current, err)
	}
	in.Name = "Changed"
	if _, err = s.Create(context.Background(), request(1), in); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("different intent replayed", err)
	}
	in.Env = nil
	if _, err = s.Update(context.Background(), request(4), task.ID, 1, in); !errors.Is(err, ErrStale) {
		t.Fatal("stale update accepted", err)
	}
	if _, err = s.Update(context.Background(), request(4), task.ID, 2, in); err != nil {
		t.Fatal(err)
	}
	current, err = s.Get(context.Background(), task.ID)
	if err != nil || !current.EnvSet["TOKEN"] || current.Revision != 3 || current.Name != "Changed" {
		t.Fatal(current, err)
	}
	// 空补丁不再清空既有变量：一次无关保存不会把读不回来的秘密抹掉。
	empty := map[string]*string{}
	in.Env = &empty
	if _, err = s.Update(context.Background(), request(5), task.ID, 3, in); err != nil {
		t.Fatal(err)
	}
	current, err = s.Get(context.Background(), task.ID)
	if err != nil || !current.EnvSet["TOKEN"] || !current.EnvSet["EMPTY"] || len(current.EnvSet) != 2 {
		t.Fatal(current, err)
	}
	// 显式 null 才删除指定键，未提及的键保持不变。
	patch := map[string]*string{"EMPTY": nil}
	in.Env = &patch
	if _, err = s.Update(context.Background(), request(6), task.ID, 4, in); err != nil {
		t.Fatal(err)
	}
	current, err = s.Get(context.Background(), task.ID)
	if err != nil || len(current.EnvSet) != 1 || !current.EnvSet["TOKEN"] {
		t.Fatal(current, err)
	}
}

func TestEnvironmentPatchKeepsUntouchedCiphertext(t *testing.T) {
	s, db := fixture(t)
	in := input()
	env := map[string]*string{"KEPT": envValue("synthetic-kept-value"), "CHANGED": envValue("synthetic-old-value")}
	in.Env = &env
	task, _ := created(t, s, 1, in)
	var kept []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='KEPT'", task.ID).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	patch := map[string]*string{"CHANGED": envValue("synthetic-new-value"), "ADDED": envValue("synthetic-added-value")}
	updated := input()
	updated.Env = &patch
	if _, err := s.Update(context.Background(), request(2), task.ID, 1, updated); err != nil {
		t.Fatal(err)
	}
	var after []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='KEPT'", task.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(kept, after) {
		t.Fatal("untouched variable was rewritten")
	}
	current, err := s.Get(context.Background(), task.ID)
	if err != nil || len(current.EnvSet) != 3 || !current.EnvSet["KEPT"] || !current.EnvSet["CHANGED"] || !current.EnvSet["ADDED"] {
		t.Fatal(current, err)
	}
	var changed []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='CHANGED'", task.ID).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	plain, err := db.OpenSecret("task_env", task.ID, "CHANGED", changed)
	if err != nil || string(plain) != "synthetic-new-value" {
		t.Fatal("overwrite did not take effect", err)
	}
	overflow := map[string]*string{}
	for index := 0; index < 197; index++ {
		key := fmt.Sprintf("FILL_%d", index)
		overflow[key] = envValue("x")
	}
	filled := input()
	filled.Env = &overflow
	if _, err := s.Update(context.Background(), request(3), task.ID, 2, filled); err != nil {
		t.Fatal(err)
	}
	tooMany := map[string]*string{"OVER_LIMIT": envValue("x")}
	limited := input()
	limited.Env = &tooMany
	if _, err := s.Update(context.Background(), request(4), task.ID, 3, limited); !errors.Is(err, ErrInvalid) {
		t.Fatal("capacity beyond 200 accepted", err)
	}
}

func TestExplicitFileReferenceUpdateBindsRenameAndTaskRevision(t *testing.T) {
	s, db := fixture(t)
	if err := s.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	config := "jobs/config.json"
	taskInput := input()
	taskInput.ConfigPath = &config
	task, _ := created(t, s, 1, taskInput)
	changeResult, _ := json.Marshal(files.ChangeResult{Action: "rename", Path: "jobs", Destination: "renamed", ReferencesVersion: strings.Repeat("c", 64), Outcome: files.UpdateApplied, Version: strings.Repeat("a", 64)})
	changeRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32), Intent: operations.Intent{Kind: "scripts.change", ResourceType: "file_tree", Options: json.RawMessage(`{}`)}}
	change, err := s.ops.Execute(t.Context(), changeRequest, func(context.Context, *sql.Tx) (operations.Change, error) {
		return operations.Change{Result: changeResult}, nil
	})
	if err != nil || change.State != "succeeded" {
		t.Fatal(change, err)
	}
	updatedPath := "renamed/config.json"
	input := FileReferenceUpdateRequest{ChangeOperationID: change.ID, ChangeOperationVersion: change.Version, SourcePath: "jobs", DestinationPath: "renamed", ReferencesVersion: strings.Repeat("c", 64), Items: []FileReferenceUpdateItem{{TaskID: task.ID, Revision: task.Revision, CurrentPath: config, ConfigPath: &updatedPath}}}
	options, _ := json.Marshal(input)
	if _, err := s.ops.Preview(t.Context(), "other", operations.PreviewRequest{Kind: "tasks.file-references.update", Options: options}); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("foreign rename operation was visible in preview: %v", err)
	}
	preview, err := s.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "tasks.file-references.update", Options: options})
	if err != nil || len(preview.Items) != 1 {
		t.Fatal(preview, err)
	}
	req := request(2)
	req.Confirmation = preview.ConfirmationToken
	receipt, err := s.UpdateFileReferences(t.Context(), req, input)
	if err != nil || receipt.State != "succeeded" {
		t.Fatal(receipt, err)
	}
	current, err := s.Get(t.Context(), task.ID)
	if err != nil || current.ConfigPath == nil || *current.ConfigPath != updatedPath || current.Revision != task.Revision+1 {
		t.Fatal(current, err)
	}
	staleReference := input
	staleOptions, _ := json.Marshal(staleReference)
	if _, err := s.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "tasks.file-references.update", Options: staleOptions}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale reference intent was accepted: %v", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM tasks WHERE config_path=?", updatedPath).Scan(&count); err != nil || count != 1 {
		t.Fatal("explicit reference update did not persist", count, err)
	}
}

func TestConcurrentRevisionHasExactlyOneWinner(t *testing.T) {
	s, _ := fixture(t)
	task, _ := created(t, s, 1, input())
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Flag(context.Background(), request(i+2), task.ID, 1, "pinned", true)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	winners := 0
	for err := range errs {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	current, err := s.Get(context.Background(), task.ID)
	if err != nil || winners != 1 || current.Revision != 2 || !current.Pinned {
		t.Fatal(current, winners, err)
	}
}

func TestSchedulerTasksReturnsStableSchedulingSnapshot(t *testing.T) {
	service, _ := fixture(t)
	enabledInput := input()
	enabledInput.Name = "scheduled task"
	enabledInput.Cron = "0 8 * * *"
	enabled, _ := created(t, service, 1, enabledInput)
	disabledInput := input()
	disabledInput.Name = "disabled task"
	disabledInput.Cron = "0 9 * * *"
	disabled, _ := created(t, service, 2, disabledInput)
	if _, err := service.Flag(context.Background(), request(3), disabled.ID, disabled.Revision, "enabled", false); err != nil {
		t.Fatal(err)
	}

	items, err := service.SchedulerTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID >= items[1].ID {
		t.Fatalf("scheduler snapshot must include both rows in stable order: %#v", items)
	}
	got := map[string]scheduler.Task{items[0].ID: items[0], items[1].ID: items[1]}
	if got[enabled.ID] != (scheduler.Task{ID: enabled.ID, Name: enabled.Name, Cron: enabled.Cron, Enabled: true, Revision: 1}) {
		t.Fatalf("enabled scheduling fields were not preserved: %#v", got[enabled.ID])
	}
	if got[disabled.ID] != (scheduler.Task{ID: disabled.ID, Name: disabled.Name, Cron: disabled.Cron, Enabled: false, Revision: 2}) {
		t.Fatalf("disabled scheduling fields were not preserved: %#v", got[disabled.ID])
	}
}

func TestInputReferencesAndPoliciesRollBackEvidence(t *testing.T) {
	for _, mode := range []string{"empty", "cron", "path", "env", "collection", "proxy", "notify", "delay", "retry"} {
		t.Run(mode, func(t *testing.T) {
			s, db := fixture(t)
			in := input()
			switch mode {
			case "empty":
				in.Name = ""
			case "cron":
				in.Cron = "not cron"
			case "path":
				value := "../private"
				in.ConfigPath = &value
			case "env":
				bad := map[string]*string{"BAD=KEY": envValue("v")}
				in.Env = &bad
			case "collection":
				value := "missing"
				in.CollectionID = &value
			case "proxy":
				value := "missing"
				in.ProxyID = &value
			case "notify":
				in.Notify = Notify{Mode: "custom", IDs: []string{"missing"}}
			case "delay":
				in.RandomDelay.Seconds = 121
			case "retry":
				in.Retry.Attempts = 6
			}
			_, err := s.Create(context.Background(), request(1), in)
			if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrUnsupported) {
				t.Fatal(err)
			}
			for _, table := range []string{"tasks", "operations", "operation_requests"} {
				var count int
				if err = db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
					t.Fatal(table, count, err)
				}
			}
		})
	}
	s, db := fixture(t)
	for _, query := range []string{
		`INSERT INTO collections(id,name,created_at,updated_at) VALUES('c','Collection','2026-12-10T00:00:00Z','2026-12-10T00:00:00Z')`,
		`INSERT INTO proxies(id,name,type,host,port,created_at,updated_at) VALUES('p','Proxy','http','localhost',8080,'2026-12-10T00:00:00Z','2026-12-10T00:00:00Z')`,
		`INSERT INTO notification_channels(id,name,channel,created_at,updated_at) VALUES('n','Channel','webhook','2026-12-10T00:00:00Z','2026-12-10T00:00:00Z')`,
	} {
		if _, err := db.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	in := input()
	c, p := "c", "p"
	in.CollectionID = &c
	in.ProxyID = &p
	in.Notify = Notify{Mode: "custom", IDs: []string{"n"}}
	created(t, s, 1, in)
}

func TestCronTaskPersistsCopiesAndCanBeDisabledButNotEnabledWithoutApply(t *testing.T) {
	s, _ := fixture(t)
	in := input()
	in.Cron = " 0 8 * * 0 "
	task, _ := created(t, s, 1, in)
	if task.Cron != "0 8 * * 0" {
		t.Fatalf("cron was not normalized: %q", task.Cron)
	}

	copyReceipt, err := s.Copy(context.Background(), request(2), task.ID, task.Revision, "Cron copy")
	if err != nil {
		t.Fatal(err)
	}
	var copied struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal(copyReceipt.Result, &copied); err != nil || copied.Task.Cron != task.Cron || copied.Task.ID == task.ID {
		t.Fatal(copied, err)
	}

	if _, err := s.Flag(context.Background(), request(3), task.ID, task.Revision, "enabled", false); err != nil {
		t.Fatal("disabling a scheduled task must remain available", err)
	}
	if _, err := s.Flag(context.Background(), request(4), task.ID, task.Revision+1, "enabled", true); !errors.Is(err, ErrUnsupported) {
		t.Fatal("enabling must await a real schedule apply path", err)
	}
}

func TestConfigPathUsesScriptFilePathRules(t *testing.T) {
	service, _ := fixture(t)
	invalid := "folder/.fls-write/config.json"
	candidate := input()
	candidate.ConfigPath = &invalid
	if _, err := normalize(candidate); !errors.Is(err, ErrInvalid) {
		t.Errorf("normalize(%q) error = %v, want ErrInvalid", invalid, err)
	}
	if _, err := service.FileReferences(context.Background(), invalid); !errors.Is(err, ErrInvalid) {
		t.Errorf("FileReferences(%q) error = %v, want ErrInvalid", invalid, err)
	}

	validPath := "folder/config.json"
	candidate.ConfigPath = &validPath
	if _, err := normalize(candidate); err != nil {
		t.Fatalf("normalize(%q) error = %v", validPath, err)
	}
	if _, err := service.FileReferences(context.Background(), validPath); err != nil {
		t.Fatalf("FileReferences(%q) error = %v", validPath, err)
	}
}

func TestCopyRebindsSecretsAndDoesNotCopyHistoryOrOnlineIdentity(t *testing.T) {
	s, db := fixture(t)
	in := input()
	env := map[string]*string{"TOKEN": envValue("copy-private-value")}
	in.Env = &env
	source, _ := created(t, s, 1, in)
	for _, query := range []string{
		`INSERT INTO online_sources(id,url,version,created_at,updated_at) VALUES('source','https://example.test/repo','` + strings.Repeat("b", 64) + `','2026-12-10T00:00:00Z','2026-12-10T00:00:00Z')`,
		`INSERT INTO online_scripts(id,source_id,version,created_at,updated_at) VALUES('script','source','` + strings.Repeat("a", 64) + `','2026-12-10T00:00:00Z','2026-12-10T00:00:00Z')`,
	} {
		if _, err := db.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.Exec("UPDATE tasks SET run_count=9,last_run_at='2026-12-10T00:00:00Z',online_script_id='script',online_task_key='unique' WHERE id=?", source.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Copy(context.Background(), request(2), source.ID, 1, "Copied")
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Task Task `json:"task"`
	}
	if err = json.Unmarshal(receipt.Result, &result); err != nil {
		t.Fatal(err)
	}
	copy := result.Task
	if copy.ID == source.ID || copy.Name != "Copied" || copy.RunCount != 0 || copy.LastRunAt != nil || copy.Revision != 1 || !copy.EnvSet["TOKEN"] || bytes.Contains(receipt.Result, []byte(*env["TOKEN"])) {
		t.Fatal(copy)
	}
	var oldCipher, newCipher []byte
	if err = db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", source.ID).Scan(&oldCipher); err != nil {
		t.Fatal(err)
	}
	if err = db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", copy.ID).Scan(&newCipher); err != nil {
		t.Fatal(err)
	}
	plain, err := db.OpenSecret("task_env", copy.ID, "TOKEN", newCipher)
	if err != nil || string(plain) != *env["TOKEN"] || bytes.Equal(oldCipher, newCipher) {
		t.Fatal("copy did not rebind secret", err)
	}
	if _, err = db.OpenSecret("task_env", source.ID, "TOKEN", newCipher); err == nil {
		t.Fatal("copy ciphertext bound to source")
	}
	var count int
	if err = db.DB.QueryRow("SELECT count(*) FROM tasks WHERE id=? AND online_script_id IS NULL AND online_task_key IS NULL", copy.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestDeleteRejectsOccupiedTaskAndRetainsHistory(t *testing.T) {
	s, db := fixture(t)
	task, _ := created(t, s, 1, input())
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES('run',?,'Snapshot','printf original','manual','running','2026-12-10T00:00:00Z')`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete(context.Background(), request(2), task.ID, 1); !errors.Is(err, ErrBusy) {
		t.Fatal("deleted occupied task", err)
	}
	if _, err := db.DB.Exec("UPDATE runs SET status='success',slot_released=1 WHERE id='run'"); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Delete(context.Background(), request(2), task.ID, 1)
	if err != nil || !bytes.Contains(receipt.Result, []byte(`"history_retained":true`)) {
		t.Fatal(receipt, err)
	}
	var count int
	if err = db.DB.QueryRow("SELECT count(*) FROM runs WHERE id='run' AND task_id IS NULL AND task_name='Snapshot' AND command='printf original'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if _, err = s.Get(context.Background(), task.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal(err)
	}
	if again, err := s.Delete(context.Background(), request(2), task.ID, 1); err != nil || again.ID != receipt.ID {
		t.Fatal("delete replay failed", again, err)
	}
}

func TestListFilteringPagingAndAtomicFailure(t *testing.T) {
	s, db := fixture(t)
	first, _ := created(t, s, 1, input())
	created(t, s, 2, Input{Name: "Other", Command: "true"})
	if _, err := s.Flag(context.Background(), request(3), first.ID, 1, "pinned", true); err != nil {
		t.Fatal(err)
	}
	page, err := s.List(context.Background(), 1, 1, "", "", nil)
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].ID != first.ID {
		t.Fatal(page, err)
	}
	page, err = s.List(context.Background(), 1, 10, "other", "", nil)
	if err != nil || page.Total != 1 {
		t.Fatal(page, err)
	}
	if _, err = db.DB.Exec("CREATE TRIGGER reject_task BEFORE INSERT ON task_env BEGIN SELECT RAISE(ABORT,'private failure'); END"); err != nil {
		t.Fatal(err)
	}
	in := input()
	env := map[string]*string{"TOKEN": envValue("v")}
	in.Env = &env
	if _, err = s.Create(context.Background(), request(4), in); err == nil {
		t.Fatal("storage failure accepted")
	}
	var count int
	if err = db.DB.QueryRow("SELECT count(*) FROM tasks").Scan(&count); err != nil || count != 2 {
		t.Fatal("task escaped rollback", count, err)
	}
	if err = db.DB.QueryRow("SELECT count(*) FROM operation_requests WHERE request_id=?", request(4).RequestID).Scan(&count); err != nil || count != 0 {
		t.Fatal("receipt escaped rollback", count, err)
	}
}

func TestBulkDeduplicatesPartiallyFailsCancelsAndReplays(t *testing.T) {
	s, _ := fixture(t)
	a, _ := created(t, s, 1, input())
	b, _ := created(t, s, 2, input())
	in := Bulk{Action: "disable", Items: []BulkItem{{a.ID, 1}, {a.ID, 1}, {b.ID, 99}}}
	intent, err := BulkIntent(in)
	if err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{ID: "synthetic-job", Principal: "admin", Input: intent.Options}
	var updates int
	change, err := s.BulkHandler(context.Background(), job, func(progress json.RawMessage) error { updates++; return nil })
	if err != nil || change.State != "partial" || updates != 2 || !bytes.Contains(change.Result, []byte(`"applied":1`)) || !bytes.Contains(change.Result, []byte("stale_revision")) {
		t.Fatal(change, updates, err)
	}
	again, err := s.BulkHandler(context.Background(), job, func(json.RawMessage) error { return nil })
	if err != nil || !bytes.Equal(again.Result, change.Result) {
		t.Fatal("bulk repeated mutation", again, err)
	}
	current, err := s.Get(context.Background(), a.ID)
	if err != nil || current.Revision != 2 || current.Enabled {
		t.Fatal(current, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	intent, err = BulkIntent(Bulk{Action: "pin", Items: []BulkItem{{a.ID, 2}, {b.ID, 1}}})
	if err != nil {
		t.Fatal(err)
	}
	job.ID = "cancel-job"
	job.Input = intent.Options
	change, err = s.BulkHandler(ctx, job, func(json.RawMessage) error { cancel(); return context.Canceled })
	if err != nil || change.State != "partial" || !bytes.Contains(change.Result, []byte(`"unprocessed":1`)) || !bytes.Contains(change.Result, []byte(`"cancelled":true`)) {
		t.Fatal(change, err)
	}
	current, err = s.Get(context.Background(), b.ID)
	if err != nil || current.Pinned || current.Revision != 1 {
		t.Fatal("cancel executed remaining item", current, err)
	}
	for _, bad := range []Bulk{{}, {Action: "run", Items: []BulkItem{{a.ID, 1}}}, {Action: "copy", Items: []BulkItem{{a.ID, 1}, {a.ID, 2}}}, {Action: "copy", Items: make([]BulkItem, 101)}} {
		if _, err = BulkIntent(bad); err == nil {
			t.Fatal("invalid bulk accepted", bad)
		}
	}
}

func TestFileReferencePreviewCoversTaskGrammarOpaqueCommandsAndRunSnapshots(t *testing.T) {
	s, db := fixture(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	service, err := files.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	fixtures := []struct{ id, command, config string }{
		{"config", "printf private-command-marker", "jobs/nested/config.json"},
		{"literal", "task './jobs/nested/space name.py' 'private-command-marker'", ""},
		{"absolute", "task '" + filepath.ToSlash(filepath.Join(root, "scripts/jobs/absolute.py")) + "'", ""},
		{"shell", "python jobs/a.py; printf private-command-marker", ""},
		{"opaque", "python \"$SCRIPT\"", ""},
		{"malformed", "task 'jobs/b.py", ""},
		{"unrelated", "task jobs-other/a.py", "jobs-other/config.json"},
		{"normalized", "task jobs/../jobs/normal.py", ""},
	}
	for _, item := range fixtures {
		var config any
		if item.config != "" {
			config = item.config
		}
		if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES(?,?,?,?, '2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`, item.id, item.id, item.command, config); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES('old-run','unrelated','old snapshot','task jobs/old.py','manual','queued','2026-12-14T00:00:00Z'),('debug-run',NULL,'debug snapshot','task jobs/debug.py','debug','starting','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	preview, err := s.PreviewFileReferences(t.Context(), service, "jobs", "renamed")
	if err != nil || len(preview.Items) != 6 || preview.OpaqueTasks != 4 || len(preview.ActiveRuns) != 2 || preview.Scope != "config_path_and_literal_task_lines" || len(preview.Version) != 64 {
		t.Fatal("incomplete reference preview", preview, err)
	}
	items := map[string]FileReferenceImpact{}
	for _, item := range preview.Items {
		items[item.TaskID] = item
	}
	if item := items["config"]; item.SuggestedConfigPath == nil || *item.SuggestedConfigPath != "renamed/nested/config.json" || !item.Manual || len(item.Fields) != 1 || item.Fields[0] != "config_path" {
		t.Fatal("config mapping lost subtree or opaque warning", item)
	}
	for _, id := range []string{"literal", "absolute", "normalized"} {
		if item := items[id]; item.TaskID == "" || item.Manual || len(item.Fields) != 1 || item.Fields[0] != "command" {
			t.Fatal("execution grammar reference drift", id, item)
		}
	}
	if items["unrelated"].TaskID != "" || !items["malformed"].Manual || !items["shell"].Manual {
		t.Fatal("prefix false positive or uncertain command declared safe", items)
	}
	if _, referenced, _, err := s.InspectFileChangeReferences(t.Context(), service, "jobs", "renamed"); err != nil || !referenced {
		t.Fatalf("opaque or command references must still block rename: referenced=%v err=%v", referenced, err)
	}
	encoded, _ := json.Marshal(preview)
	if bytes.Contains(encoded, []byte("private-command-marker")) || bytes.Contains(encoded, []byte("$SCRIPT")) || bytes.Contains(encoded, []byte(filepath.ToSlash(root))) {
		t.Fatal("reference preview exposed raw command or absolute root")
	}
	again, err := s.PreviewFileReferences(t.Context(), service, "jobs", "renamed")
	if err != nil || again.Version != preview.Version {
		t.Fatal("read-only preview drift", again, err)
	}
	if _, err := db.DB.Exec("UPDATE tasks SET command='task jobs-other/new.py' WHERE id='unrelated'"); err != nil {
		t.Fatal(err)
	}
	changed, err := s.PreviewFileReferences(t.Context(), service, "jobs", "renamed")
	if err != nil || changed.Version == preview.Version || len(changed.ActiveRuns) != 2 {
		t.Fatal("task edit erased original active Run or version evidence", changed, err)
	}
	for i := 0; i < MaxFileReferences; i++ {
		if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES(?, 'reference','task unrelated.py','jobs/config.json','2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`, fmt.Sprintf("extra-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if result, err := s.PreviewFileReferences(t.Context(), service, "jobs", "renamed"); !errors.Is(err, operations.ErrCapacity) || result.Version != "" {
		t.Fatal("reference overflow returned partial usable preview", result, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("reference observation created operations", count, err)
	}
}

func TestConfigOnlyReferenceIsSafeForExplicitRenameMapping(t *testing.T) {
	s, db := fixture(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	service, err := files.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('config-only','Config only','task unrelated.py','jobs/config.json','2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	version, referenced, review, err := s.InspectFileChangeReferences(t.Context(), service, "jobs", "renamed")
	if err != nil || len(version) != 64 || referenced || review {
		t.Fatalf("config-only reference must enter explicit mapping flow: version=%q referenced=%v review=%v err=%v", version, referenced, review, err)
	}
	_, referenced, review, err = s.InspectFileChangeReferences(t.Context(), service, "jobs", "")
	if err != nil || !referenced || review {
		t.Fatalf("delete must still reject an unmappable config reference: referenced=%v review=%v err=%v", referenced, review, err)
	}
}

func TestOnlineTaskImportPinsCatalogEncryptsDefaultsAndReplaysOnce(t *testing.T) {
	s, db := fixture(t)
	ctx := context.Background()
	scriptID := "sample"
	metadata := []byte(`{"id":"sample","name":"Sample","type":"raw","link":"https://example.test/sample.py","link_name":"sample.py","install":"","doc_link":"","task_link":""}`)
	definitions, err := json.Marshal([]OnlineTask{{Name: "Sample task", Command: "task sample.py", Variables: map[string]string{"TOKEN": "source-secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	version := onlineDigest(metadata, definitions)
	now := "2026-12-15T00:00:00Z"
	if _, err := db.DB.Exec(`INSERT INTO online_sources(id,url,version,cache_json,sync_result_json,created_at,updated_at) VALUES('default','https://example.test/index.json',?,'{}','{}',?,?)`, strings.Repeat("0", 64), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,created_at,updated_at) VALUES(?, 'default', ?, ?, ?, '{}', ?, ?)`, scriptID, version, string(metadata), string(definitions), now, now); err != nil {
		t.Fatal(err)
	}
	firstRequest := request(100)
	first, err := s.ImportOnline(ctx, firstRequest, scriptID, version, metadata, definitions, []int{1}, false)
	if err != nil || first.State != "succeeded" {
		t.Fatal("online task was not imported", first, err)
	}
	var result struct {
		Imported int `json:"imported"`
		Skipped  int `json:"skipped"`
	}
	if err := json.Unmarshal(first.Result, &result); err != nil || result.Imported != 1 || result.Skipped != 0 || bytes.Contains(first.Result, []byte("source-secret")) {
		t.Fatal("unexpected import receipt", string(first.Result), err)
	}
	var id, storedScript, stableKey string
	var enabled bool
	if err := db.DB.QueryRow("SELECT id,online_script_id,online_task_key,enabled FROM tasks WHERE online_script_id=?", scriptID).Scan(&id, &storedScript, &stableKey, &enabled); err != nil || storedScript != scriptID || !strings.HasPrefix(stableKey, "sample:1:") || enabled {
		t.Fatal("task import metadata mismatch", id, storedScript, stableKey, enabled, err)
	}
	var cipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='TOKEN'", id).Scan(&cipher); err != nil || bytes.Contains(cipher, []byte("source-secret")) {
		t.Fatal("source variable was not encrypted", err)
	}
	duplicate, err := s.ImportOnline(ctx, request(101), scriptID, version, metadata, definitions, []int{1}, false)
	if err != nil || json.Unmarshal(duplicate.Result, &result) != nil || result.Imported != 0 || result.Skipped != 1 {
		t.Fatal("stable online task key did not prevent duplicate import", duplicate, err)
	}
	updatedMetadata := []byte(`{"id":"sample","name":"Sample v2","type":"raw","link":"https://example.test/sample.py","link_name":"sample.py","install":"","doc_link":"","task_link":""}`)
	updatedDefinitions, _ := json.Marshal([]OnlineTask{{Name: "Sample task", Command: "task sample-v2.py"}})
	updatedVersion := onlineDigest(updatedMetadata, updatedDefinitions)
	if _, err := db.DB.Exec("UPDATE online_scripts SET version=?,cache_json=?,tasks_json=? WHERE id=?", updatedVersion, string(updatedMetadata), string(updatedDefinitions), scriptID); err != nil {
		t.Fatal(err)
	}
	replay, err := s.ImportOnline(ctx, firstRequest, scriptID, version, updatedMetadata, updatedDefinitions, []int{1}, false)
	if err != nil || replay.ID != first.ID || !bytes.Equal(replay.Result, first.Result) {
		t.Fatal("original import replay changed after catalog refresh", replay, err)
	}
	if _, err := s.ImportOnline(ctx, request(102), scriptID, version, updatedMetadata, updatedDefinitions, []int{1}, false); !errors.Is(err, ErrOnlineVersion) {
		t.Fatal("stale catalog version imported new tasks", err)
	}
}
