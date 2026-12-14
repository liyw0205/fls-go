package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func filesRouterTest(t *testing.T) (http.Handler, *files.Service, *store.Store, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	authentication, err := auth.New(t.Context(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.SetupAccount(t.Context(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	service, err := files.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close() })
	receipts := operations.New(db)
	taskService := tasks.New(db, receipts)
	if err := taskService.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	return NewRouter("file-test", time.Now(), authentication, receipts, Services{Files: service, Tasks: taskService}), service, db, root
}

func fileFixture(t *testing.T, root, name string, data []byte) {
	t.Helper()
	filename := filepath.Join(root, "scripts", name)
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestScriptReadHTTPAuthenticationQueriesReferencesAndReadOnly(t *testing.T) {
	handler, _, db, root := filesRouterTest(t)
	fileFixture(t, root, "nested/space name.txt", []byte("original"))
	for i := 0; i < 106; i++ {
		if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES(?,?,?,?,'2026-12-12T00:00:00Z','2026-12-12T00:00:00Z')`, fmt.Sprintf("task-%03d", i), "reference", "private command", "nested/space name.txt"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('no-config','No config','private command','2026-12-12T00:00:00Z','2026-12-12T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	base := "http://example.test"
	fileURL := "/api/v1/scripts/file?path=nested%2Fspace%20name.txt"
	for _, path := range []string{"/api/v1/scripts/tree", fileURL, "/api/v1/scripts/file/download?path=missing", "/api/v1/tasks/task-000/config-file"} {
		assertAuthCode(t, authRequest(t, handler, "GET", base+path, "", nil), 401, "unauthenticated")
	}
	for _, mode := range []string{"cookie", "bearer"} {
		cookie, token, _ := apiLoginTest(t, handler, mode)
		headers := map[string]string{"Authorization": "Bearer " + token}
		if mode == "cookie" {
			headers = map[string]string{"Cookie": cookie.String()}
		}
		response := authRequest(t, handler, "GET", base+fileURL, "", headers)
		assertAuthCode(t, response, 200, "")
		var payload struct {
			Data scriptFile `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.Content == nil || *payload.Data.Content != "original" || !payload.Data.Editable || payload.Data.References.ConfigTasks != 106 || payload.Data.ReferenceScope != "config_path" || len(payload.Data.Version) != 64 || strings.Contains(response.Body.String(), "private command") {
			t.Fatal("file metadata/reference drift", response.Body.String(), err)
		}
		if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Request-ID") != "" {
			t.Fatal("file read cache/identity drift")
		}
		response = authRequest(t, handler, "GET", base+"/api/v1/tasks/task-000/config-file", "", headers)
		assertAuthCode(t, response, 200, "")
		var config struct {
			Data struct {
				scriptFile
				TaskID       string `json:"task_id"`
				TaskRevision int64  `json:"task_revision"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil || config.Data.TaskID != "task-000" || config.Data.TaskRevision != 1 || config.Data.Version != payload.Data.Version || config.Data.Content == nil || *config.Data.Content != "original" {
			t.Fatal("configuration binding drift", response.Body.String(), err)
		}
		response = authRequest(t, handler, "GET", base+"/api/v1/scripts/tree?path=nested&q=SPACE&page_size=1", "", headers)
		assertAuthCode(t, response, 200, "")
		var tree struct {
			Data files.Tree `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &tree); err != nil || tree.Data.Total != 1 || tree.Data.Items[0].Path != "nested/space name.txt" || len(tree.Data.Breadcrumbs) != 2 {
			t.Fatal("file tree drift", response.Body.String(), err)
		}
		for _, path := range []string{"/api/v1/scripts/tree?", "/api/v1/scripts/tree?page=0", "/api/v1/scripts/tree?page_size=101", "/api/v1/scripts/tree?path=x&path=y", "/api/v1/scripts/tree?q=%zz", "/api/v1/scripts/tree?q=%00", "/api/v1/scripts/tree?q=" + strings.Repeat("x", 201), "/api/v1/scripts/file", "/api/v1/scripts/file?path=..%2Fsecret", "/api/v1/scripts/file?path=%2Fsecret", "/api/v1/scripts/file?path=a%5Cb", "/api/v1/scripts/file?path=CON", fileURL + "&extra=1", "/api/v1/scripts/file/download?path=x", "/api/v1/scripts/file/download?path=x&expected_version=bad", "/api/v1/tasks/task-000/config-file?", "/api/v1/tasks/task-000/config-file?page=1"} {
			assertAuthCode(t, authRequest(t, handler, "GET", base+path, "", headers), 400, "invalid_request")
		}
		assertAuthCode(t, authRequest(t, handler, "GET", base+"/api/v1/scripts/file?path=missing", "", headers), 404, "not_found")
		assertAuthCode(t, authRequest(t, handler, "GET", base+"/api/v1/tasks/no-config/config-file", "", headers), 404, "config_file_not_set")
		assertAuthCode(t, authRequest(t, handler, "GET", base+"/api/v1/tasks/missing/config-file", "", headers), 404, "not_found")
	}
	for _, table := range []string{"operations", "operation_events", "jobs", "runs"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("read created business work", table, count, err)
		}
	}
	var revision int
	if err := db.DB.QueryRow("SELECT revision FROM tasks WHERE id='task-000'").Scan(&revision); err != nil || revision != 1 {
		t.Fatal("read changed task", revision, err)
	}
}

func TestFileChangePreviewHTTPObservesWholeTreeAndNeverMutates(t *testing.T) {
	handler, _, db, root := filesRouterTest(t)
	fileFixture(t, root, "jobs/nested/a.py", []byte("private-file-body"))
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('ref','reference','task jobs/nested/a.py private-command-body','jobs/config.json','2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	base := "http://example.test/api/v1/scripts/change-preview"
	query := "?action=rename&path=jobs&destination=renamed"
	assertAuthCode(t, authRequest(t, handler, "GET", base+query, "", nil), 401, "unauthenticated")
	for _, mode := range []string{"cookie", "bearer"} {
		cookie, token, csrf := apiLoginTest(t, handler, mode)
		headers := map[string]string{"Authorization": "Bearer " + token}
		if mode == "cookie" {
			headers = map[string]string{"Cookie": cookie.String(), "Origin": "http://example.test", "X-CSRF-Token": csrf.CSRFToken}
		}
		response := authRequest(t, handler, "GET", base+query, "", headers)
		assertAuthCode(t, response, 200, "")
		var payload struct {
			Data scriptChangePreview `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.Snapshot.Files != 1 || payload.Data.Snapshot.Directories != 2 || len(payload.Data.References.Items) != 1 || payload.Data.References.Items[0].SuggestedConfigPath == nil || *payload.Data.References.Items[0].SuggestedConfigPath != "renamed/config.json" || len(payload.Data.Version) != 64 || len(payload.Data.DestinationVersion) != 64 {
			t.Fatal("preview shape or mapping drift", response.Body.String(), err)
		}
		if response.Header().Get("Cache-Control") != "no-store" || strings.Contains(response.Body.String(), "private-file-body") || strings.Contains(response.Body.String(), "private-command-body") || strings.Contains(response.Body.String(), root) {
			t.Fatal("preview caching or privacy boundary drift", response.Header())
		}
		response = authRequest(t, handler, "GET", base+"?action=delete&path=jobs", "", headers)
		assertAuthCode(t, response, 200, "")
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.Action != "delete" || payload.Data.Destination != "" || payload.Data.DestinationVersion != "" || payload.Data.References.Items[0].SuggestedConfigPath != nil {
			t.Fatal("delete inspection offered a rename or mutation", payload, err)
		}
		for _, query := range []string{"", "?", "?action=rename&path=jobs", "?action=delete&path=", "?action=delete&path=jobs&destination=", "?action=rename&path=jobs&destination=jobs/sub", "?action=rename&path=jobs&destination=jobs", "?action=delete&path=../jobs", "?action=delete&path=jobs&path=other", "?action=delete&path=jobs&extra=1", "?action=invalid&path=jobs", "?action=delete&path=%zz"} {
			assertAuthCode(t, authRequest(t, handler, "GET", base+query, "", headers), 400, "invalid_request")
		}
		assertAuthCode(t, authRequest(t, handler, "GET", base+"?action=rename&path=jobs&destination=jobs/nested/a.py", "", headers), 400, "invalid_request")
		assertAuthCode(t, authRequest(t, handler, "GET", base+"?action=rename&path=jobs/nested/a.py&destination=jobs/config.json", "", headers), 200, "")
		assertAuthCode(t, authRequest(t, handler, "GET", base+"?action=rename&path=jobs/nested/a.py&destination=jobs/absent/new.py", "", headers), 404, "not_found")
		assertAuthCode(t, authRequest(t, handler, "GET", base+"?action=delete&path=missing", "", headers), 404, "not_found")
		for _, method := range []string{"POST", "PUT", "DELETE"} {
			assertAuthCode(t, authRequest(t, handler, method, base+query, "", headers), 405, "method_not_allowed")
		}
	}
	for _, table := range []string{"operations", "operation_requests", "operation_confirmations", "jobs", "runs"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("preview created business work", table, count, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/jobs/nested/a.py")); err != nil || string(data) != "private-file-body" {
		t.Fatal("preview changed original bytes", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "scripts/renamed")); !os.IsNotExist(err) {
		t.Fatal("preview moved or created destination", err)
	}
}

func TestTaskFileReferenceUpdateHTTPUsesSuccessfulRenameAndStrictMapping(t *testing.T) {
	handler, service, db, _ := filesRouterTest(t)
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('config-task','Config task','printf safe','jobs/config.json','2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	taskService := tasks.New(db, receipts)
	references, err := taskService.PreviewFileReferences(t.Context(), service, "jobs", "renamed")
	if err != nil {
		t.Fatal(err)
	}
	referencesVersion := references.Version
	result, _ := json.Marshal(files.ChangeResult{Action: "rename", Path: "jobs", Destination: "renamed", ReferencesVersion: referencesVersion, Outcome: files.UpdateApplied, Version: strings.Repeat("a", 64)})
	change, err := receipts.Execute(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32), Intent: operations.Intent{Kind: "scripts.change", ResourceType: "file_tree", Options: json.RawMessage(`{}`)}}, func(context.Context, *sql.Tx) (operations.Change, error) {
		return operations.Change{Result: result}, nil
	})
	if err != nil || change.State != "succeeded" {
		t.Fatal(change, err)
	}
	input := tasks.FileReferenceUpdateRequest{ChangeOperationID: change.ID, ChangeOperationVersion: change.Version, SourcePath: "jobs", DestinationPath: "renamed", ReferencesVersion: referencesVersion}
	updatedConfig := "renamed/config.json"
	input.Items = []tasks.FileReferenceUpdateItem{{TaskID: "config-task", Revision: 1, CurrentPath: "jobs/config.json", ConfigPath: &updatedConfig}}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/tasks/file-references/preview?source_path=jobs&destination_path=renamed", "", headers)
	assertAuthCode(t, response, 200, "")
	var impacts struct {
		Data tasks.FileReferencePreview `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &impacts); err != nil || impacts.Data.Version != referencesVersion || len(impacts.Data.Items) != 1 || impacts.Data.Items[0].SuggestedConfigPath == nil || *impacts.Data.Items[0].SuggestedConfigPath != updatedConfig {
		t.Fatal("post-rename reference recovery preview drift", response.Body.String(), err)
	}
	assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/tasks/file-references/preview?source_path=jobs&source_path=other&destination_path=renamed", "", headers), 400, "invalid_request")
	previewBody := map[string]any{"kind": "tasks.file-references.update", "options": input}
	previewJSON, _ := json.Marshal(previewBody)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/operations/preview", string(previewJSON), headers)
	assertAuthCode(t, response, 200, "")
	var preview struct {
		Data operations.Preview `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil || len(preview.Data.Items) != 1 {
		t.Fatal("reference preview did not bind selected task", response.Body.String(), err)
	}
	inputBody := map[string]any{"change_operation_id": input.ChangeOperationID, "change_operation_version": input.ChangeOperationVersion, "source_path": input.SourcePath, "destination_path": input.DestinationPath, "references_version": input.ReferencesVersion, "items": input.Items, "confirmation_token": preview.Data.ConfirmationToken}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("d", 32), strings.Repeat("e", 32)
	inputJSON, _ := json.Marshal(inputBody)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks/file-references", string(inputJSON), headers)
	assertAuthCode(t, response, 200, "")
	var updated string
	var revision int
	if err := db.DB.QueryRow("SELECT config_path,revision FROM tasks WHERE id='config-task'").Scan(&updated, &revision); err != nil || updated != "renamed/config.json" || revision != 2 {
		t.Fatal("explicit config mapping was not committed", updated, revision, err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/tasks/file-references/preview?source_path=jobs&destination_path=renamed", "", headers)
	assertAuthCode(t, response, 200, "")
	if err := json.Unmarshal(response.Body.Bytes(), &impacts); err != nil || impacts.Data.Version == referencesVersion || len(impacts.Data.Items) != 0 {
		t.Fatal("reference preview did not advance after task mapping", response.Body.String(), err)
	}
}

func TestConfigOnlyRenameProceedsButUnsafeReferencesAreRejected(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	service, err := files.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	ops := operations.New(db)
	writer := files.NewWriter(db, ops, service)
	defer writer.Close()
	taskService := tasks.New(db, ops)
	writer.SetChangeReferenceInspector(func(ctx context.Context, source, destination string) (string, bool, bool, error) {
		return taskService.InspectFileChangeReferences(ctx, service, source, destination)
	})
	if err := writer.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := writer.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"jobs", "cmd", "active", "opaque"} {
		if err := os.Mkdir(filepath.Join(root, "scripts", name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", name, "entry.py"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config := "jobs/config.json"
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('config-only','Config only','task unrelated.py',?,'2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`, config); err != nil {
		t.Fatal(err)
	}
	request := func(action, source, destination, key string) operations.Receipt {
		t.Helper()
		referencesVersion, referenced, review, err := taskService.InspectFileChangeReferences(t.Context(), service, source, destination)
		if err != nil || referenced || review && action == "rename" && source == "jobs" {
			t.Fatalf("unexpected preflight for %s: referenced=%v review=%v err=%v", source, referenced, review, err)
		}
		snapshot, err := service.InspectChange(t.Context(), source)
		if err != nil {
			t.Fatal(err)
		}
		change := files.ChangeRequest{Principal: "admin", RequestID: key, Key: key, Action: action, SourcePath: source, DestinationPath: destination, SnapshotVersion: snapshot.Version, ReferencesVersion: referencesVersion, ManualReviewed: true}
		if action == "rename" {
			change.DestinationVersion, err = service.InspectDestination(t.Context(), destination)
			if err != nil {
				t.Fatal(err)
			}
		}
		options, _ := json.Marshal(map[string]any{"action": action, "path": source, "destination": destination, "snapshot_version": change.SnapshotVersion, "destination_version": change.DestinationVersion, "references_version": referencesVersion, "manual_reviewed": true})
		preview, err := ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "scripts.change", Options: options})
		if err != nil {
			t.Fatal(err)
		}
		change.Confirmation = preview.ConfirmationToken
		receipt, err := writer.Change(t.Context(), change)
		if err != nil {
			t.Fatalf("change %s %s failed: receipt=%#v err=%v", action, source, receipt, err)
		}
		return receipt
	}
	if receipt := request("rename", "jobs", "renamed", strings.Repeat("1", 32)); receipt.State != "succeeded" {
		t.Fatalf("config-only rename was blocked: %#v", receipt)
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('command-ref','Command ref','task cmd/entry.py','2026-12-14T00:00:00Z','2026-12-14T00:00:00Z'),('opaque-ref','Opaque ref','python "$SCRIPT"','2026-12-14T00:00:00Z','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES('active-ref','Active ref','task active/entry.py','manual','running','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for i, source := range []string{"cmd", "active", "opaque"} {
		referencesVersion, _, _, err := taskService.InspectFileChangeReferences(t.Context(), service, source, source+"-new")
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := service.InspectChange(t.Context(), source)
		if err != nil {
			t.Fatal(err)
		}
		destination := source + "-new"
		destinationVersion, err := service.InspectDestination(t.Context(), destination)
		if err != nil {
			t.Fatal(err)
		}
		options, _ := json.Marshal(map[string]any{"action": "rename", "path": source, "destination": destination, "snapshot_version": snapshot.Version, "destination_version": destinationVersion, "references_version": referencesVersion, "manual_reviewed": true})
		preview, err := ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "scripts.change", Options: options})
		if err != nil {
			t.Fatal(err)
		}
		request := files.ChangeRequest{Principal: "admin", RequestID: fmt.Sprintf("%032x", i+2), Key: fmt.Sprintf("%032x", i+2), Confirmation: preview.ConfirmationToken, Action: "rename", SourcePath: source, DestinationPath: destination, SnapshotVersion: snapshot.Version, DestinationVersion: destinationVersion, ReferencesVersion: referencesVersion, ManualReviewed: true}
		receipt, err := writer.Change(t.Context(), request)
		if err != nil || receipt.State != "failed" || receipt.Code != "referenced_path" {
			t.Fatalf("unsafe reference %s was not rejected: %#v err=%v", source, receipt, err)
		}
	}
}

func TestScriptDownloadHTTPBinaryLargeVersionAndNativeRange(t *testing.T) {
	handler, _, _, root := filesRouterTest(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	for _, data := range [][]byte{{0, 0xff, 1, 2}, bytes.Repeat([]byte{'x'}, files.MaxContent+10000)} {
		fileFixture(t, root, "binary.dat", data)
		response := authRequest(t, handler, "GET", "http://example.test/api/v1/scripts/file?path=binary.dat", "", headers)
		assertAuthCode(t, response, 200, "")
		var payload struct {
			Data scriptFile `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.Content != nil || payload.Data.Editable {
			t.Fatal("binary/large content exposed as editor text", err)
		}
		path := "http://example.test/api/v1/scripts/file/download?" + url.Values{"path": {"binary.dat"}, "expected_version": {payload.Data.Version}}.Encode()
		response = authRequest(t, handler, "GET", path, "", headers)
		if response.Code != 200 || !bytes.Equal(response.Body.Bytes(), data) || response.Header().Get("Content-Type") != "application/octet-stream" || response.Header().Get("Content-Disposition") != "attachment; filename=binary.dat" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("download content/headers drift", response.Code, response.Header())
		}
		headers["Range"] = "bytes=1-2"
		response = authRequest(t, handler, "GET", path, "", headers)
		if response.Code != 206 || !bytes.Equal(response.Body.Bytes(), data[1:3]) {
			t.Fatal("range bytes drift", response.Code)
		}
		delete(headers, "Range")
		fileFixture(t, root, "binary.dat", []byte("replacement"))
		assertAuthCode(t, authRequest(t, handler, "GET", path, "", headers), 409, "stale_file")
		entries, err := os.ReadDir(filepath.Join(root, ".file-read"))
		if err != nil || len(entries) != 0 {
			t.Fatal("HTTP download leaked snapshots", len(entries), err)
		}
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "HEAD"} {
		for _, path := range []string{"/api/v1/scripts/tree", "/api/v1/scripts/file", "/api/v1/scripts/file/download", "/api/v1/tasks/missing/config-file"} {
			assertAuthCode(t, authRequest(t, handler, method, "http://example.test"+path, "", headers), 405, "method_not_allowed")
		}
	}
}

func TestScriptHTTPReadCapacityStorageFailureAndClosedRecovery(t *testing.T) {
	handler, service, db, root := filesRouterTest(t)
	fileFixture(t, root, "content", []byte("small"))
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	info, err := service.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	var downloads []*files.Download
	for i := 0; i < files.MaxReads; i++ {
		d, err := service.OpenDownload(t.Context(), "content", info.Version)
		if err != nil {
			t.Fatal(err)
		}
		downloads = append(downloads, d)
		t.Cleanup(func() { d.Close() })
	}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/scripts/file?path=content", "", headers)
	assertAuthCode(t, response, 429, "read_capacity")
	if response.Header().Get("Retry-After") != "5" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("capacity headers drift")
	}
	for _, d := range downloads {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.Exec("ALTER TABLE tasks RENAME TO unavailable_tasks"); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/scripts/file?path=content", "", headers)
	assertAuthCode(t, response, 503, "storage_busy")
	if strings.Contains(response.Body.String(), `"data"`) || response.Header().Get("Retry-After") != "5" {
		t.Fatal("reference error looked successful")
	}
	if _, err := db.DB.Exec("ALTER TABLE unavailable_tasks RENAME TO tasks"); err != nil {
		t.Fatal(err)
	}
	assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/scripts/file?path=content", "", headers), 200, "")
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/scripts/file?path=content", "", headers), 503, "service_stopping")
}

func TestScriptDownloadHTTPConditionsAndRangeErrorsKeepNoStore(t *testing.T) {
	t.Setenv("GODEBUG", "httpservecontentkeepheaders=0")
	handler, service, _, root := filesRouterTest(t)
	data := []byte("private snapshot content")
	fileFixture(t, root, "content", data)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	snapshot, err := service.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	path := "http://example.test/api/v1/scripts/file/download?" + url.Values{"path": {"content"}, "expected_version": {snapshot.Version}}.Encode()
	for _, test := range []struct {
		name    string
		headers map[string]string
		status  int
		body    []byte
	}{
		{"not-modified", map[string]string{"If-None-Match": `"` + snapshot.Version + `"`}, 304, nil},
		{"precondition-failed", map[string]string{"If-Match": `"other-version"`}, 412, nil},
		{"if-range-changed", map[string]string{"Range": "bytes=1-2", "If-Range": `"other-version"`}, 200, data},
		{"no-overlap", map[string]string{"Range": "bytes=1000-"}, 416, nil},
		{"malformed-range", map[string]string{"Range": "bytes=invalid"}, 416, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.headers["Authorization"] = "Bearer " + token
			response := authRequest(t, handler, "GET", path, "", test.headers)
			if response.Code != test.status || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("conditional/range status or cache policy drift", response.Code, response.Header())
			}
			if test.status == 416 {
				if bytes.Contains(response.Body.Bytes(), data) {
					t.Fatal("range failure exposed file bytes")
				}
			} else if !bytes.Equal(response.Body.Bytes(), test.body) {
				t.Fatal("conditional/range body drift")
			}
			entries, err := os.ReadDir(filepath.Join(root, ".file-read"))
			if err != nil || len(entries) != 0 {
				t.Fatal("conditional/range response leaked snapshots", len(entries), err)
			}
		})
	}
	fileFixture(t, root, "content", []byte("replacement"))
	assertAuthCode(t, authRequest(t, handler, "GET", path, "", map[string]string{"Authorization": "Bearer " + token, "If-None-Match": `"` + snapshot.Version + `"`}), 409, "stale_file")
}
