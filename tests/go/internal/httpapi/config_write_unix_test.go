//go:build linux || android

package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

type configWriteCoordinator struct {
	mu               sync.Mutex
	entered, release chan struct{}
	calls            int
}

func (c *configWriteCoordinator) WithTaskChange(apply func(func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error)) (operations.Receipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.calls == 1 && c.entered != nil {
		close(c.entered)
		<-c.release
	}
	return apply(nil)
}

func TestConfigFileWriteHTTPStrictPreviewBindingAndDeletedTaskReplay(t *testing.T) {
	h, s, db, root, taskService := configWriteRouter(t)
	fileWriteBody(t, s, root, "unused")
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('task-config','Config','private command','content','2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	before, err := s.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ := apiLoginTest(t, h, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": strings.Repeat("a", 32), "Idempotency-Key": strings.Repeat("a", 32)}
	url := "http://example.test/api/v1/tasks/task-config/config-file"
	body := fmt.Sprintf(`{"content":"replacement","expected_version":"%s","task_revision":1}`, before.Version)
	for _, bad := range []string{`{}`, strings.TrimSuffix(body, "}") + `,"path":"other"}`, strings.TrimSuffix(body, "}") + `,"task_revision":2}`, strings.Replace(body, `"task_revision":1`, `"task_revision":null`, 1), strings.Replace(body, `"content":"replacement"`, `"Content":"replacement"`, 1), strings.TrimSuffix(body, "}") + `,"confirmation_token":null}`} {
		assertAuthCode(t, authRequest(t, h, "PUT", url, bad, headers), 400, "invalid_request")
	}
	assertAuthCode(t, authRequest(t, h, "PUT", url+"?", body, headers), 400, "invalid_request")
	assertAuthCode(t, authRequest(t, h, "PUT", url, strings.Replace(body, `"task_revision":1`, `"task_revision":2`, 1), headers), 409, "stale_revision")
	assertAuthCode(t, authRequest(t, h, "PUT", strings.Replace(url, "task-config", "missing", 1), body, headers), 404, "not_found")
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task-empty','Empty','private command','2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	assertAuthCode(t, authRequest(t, h, "PUT", strings.Replace(url, "task-config", "task-empty", 1), body, headers), 404, "config_file_not_set")
	cookie, _, _ := apiLoginTest(t, h, "cookie")
	assertAuthCode(t, authRequest(t, h, "PUT", url, body, map[string]string{"Cookie": cookie.String(), "X-Request-ID": strings.Repeat("a", 32), "Idempotency-Key": strings.Repeat("a", 32)}), 403, "csrf_failed")
	hash := sha256.Sum256([]byte("replacement"))
	previewBody, _ := json.Marshal(operations.PreviewRequest{Kind: "tasks.config.update", Targets: []string{"task-config"}, Revisions: map[string]int64{"task-config": 1}, Versions: map[string]string{"file": before.Version}, Options: json.RawMessage(fmt.Sprintf(`{"content_sha256":"%s"}`, hex.EncodeToString(hash[:])))})
	r := authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", string(previewBody), headers)
	assertAuthCode(t, r, 200, "")
	var preview struct {
		Data operations.Preview `json:"data"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &preview); err != nil || preview.Data.Effects["path"] != "content" || preview.Data.Effects["evidence_checked"] != false {
		t.Fatal(r.Body.String(), err)
	}
	body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"confirmation_token":"%s"}`, preview.Data.ConfirmationToken)
	r = authRequest(t, h, "PUT", url, body, headers)
	assertAuthCode(t, r, 200, "")
	original, _ := fileWritePayload(t, r)
	if original.State != "succeeded" || original.IntentHash != preview.Data.IntentHash || original.Kind != "tasks.config.update" {
		t.Fatal(original)
	}
	var revision int64
	if err := db.DB.QueryRow("SELECT revision FROM tasks WHERE id='task-config'").Scan(&revision); err != nil || revision != 1 {
		t.Fatal("configuration write changed task revision", revision, err)
	}
	path := "other"
	if _, err := db.DB.Exec("CREATE TRIGGER synthetic_failure BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	changeRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32)}
	if _, err := taskService.Update(t.Context(), changeRequest, "task-config", 1, tasks.Input{Name: "Rebound", Command: "private command", ConfigPath: &path}); err == nil {
		t.Fatal("synthetic task transaction failure was ignored")
	}
	r = authRequest(t, h, "PUT", url, body, headers)
	assertAuthCode(t, r, 200, "")
	if replay, _ := fileWritePayload(t, r); replay.ID != original.ID || replay.Version != original.Version {
		t.Fatal("failed task transaction changed original config receipt", replay)
	}
	if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
		t.Fatal(err)
	}
	changed, err := taskService.Update(t.Context(), changeRequest, "task-config", 1, tasks.Input{Name: "Rebound", Command: "private command", ConfigPath: &path})
	if err != nil || changed.State != "succeeded" {
		t.Fatal(changed, err)
	}
	if err := os.Remove(filepath.Join(root, "scripts/content")); err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		headers["X-Request-ID"] = fmt.Sprintf("%032x", attempt+10)
		r = authRequest(t, h, "PUT", url, body, headers)
		assertAuthCode(t, r, 200, "")
		replay, _ := fileWritePayload(t, r)
		if replay.ID != original.ID || replay.Version != original.Version {
			t.Fatal("config replay reread current binding", replay)
		}
		if attempt == 0 {
			if _, err := taskService.Delete(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("c", 32), Key: strings.Repeat("c", 32)}, "task-config", 2); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestConfigFileWriteSharesTaskMutationCoordinator(t *testing.T) {
	for _, mutation := range []string{"create", "copy", "update", "delete"} {
		t.Run(mutation, func(t *testing.T) { testConfigFileWriteSharesTaskMutationCoordinator(t, mutation) })
	}
}

func testConfigFileWriteSharesTaskMutationCoordinator(t *testing.T, mutation string) {
	h, s, db, root, taskService := configWriteRouter(t)
	fileWriteBody(t, s, root, "unused")
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('task-config','Config','private command','content','2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	before, err := s.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ := apiLoginTest(t, h, "bearer")
	c := &configWriteCoordinator{entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(c.release) }) }
	defer release()
	taskService.SetRunCoordinator(c)
	writeDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		writeDone <- authRequest(t, h, "PUT", "http://example.test/api/v1/tasks/task-config/config-file", fmt.Sprintf(`{"content":"replacement","expected_version":"%s","task_revision":1}`, before.Version), map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": strings.Repeat("a", 32), "Idempotency-Key": strings.Repeat("a", 32)})
	}()
	select {
	case <-c.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("config writer did not enter shared coordinator")
	}
	changeDone := make(chan error, 1)
	go func() {
		if mutation == "create" {
			path := "content"
			_, err := taskService.Create(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("d", 32), Key: strings.Repeat("d", 32)}, tasks.Input{Name: "Created", Command: "private command", ConfigPath: &path})
			changeDone <- err
			return
		}
		if mutation == "copy" {
			_, err := taskService.Copy(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("e", 32), Key: strings.Repeat("e", 32)}, "task-config", 1, "Copy")
			changeDone <- err
			return
		}
		if mutation == "delete" {
			_, err := taskService.Delete(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32)}, "task-config", 1)
			changeDone <- err
			return
		}
		path := "other"
		_, err := taskService.Update(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32)}, "task-config", 1, tasks.Input{Name: "Rebound", Command: "private command", ConfigPath: &path})
		changeDone <- err
	}()
	select {
	case err := <-changeDone:
		t.Fatal("task rebinding bypassed file coordination", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case r := <-writeDone:
		assertAuthCode(t, r, 200, "")
		receipt, _ := fileWritePayload(t, r)
		if receipt.State != "succeeded" {
			t.Fatal(receipt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("config write stalled")
	}
	select {
	case err := <-changeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("task change stalled")
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "replacement" {
		t.Fatal("original configuration was not updated", err)
	}
	if mutation == "create" || mutation == "copy" {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM tasks WHERE config_path='content'").Scan(&count); err != nil || count != 2 {
			t.Fatal("task reference creation bypassed the shared coordinator", count, err)
		}
	}
}
