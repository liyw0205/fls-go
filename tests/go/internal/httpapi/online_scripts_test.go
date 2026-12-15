package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/onlinescripts"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestOnlineTaskImportHTTPIsAuthenticatedPinnedAndIdempotent(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	onlineService, err := onlinescripts.New(database, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := onlineService.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	taskService := tasks.New(database, receipts)
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	metadata := `{"id":"http-sample","name":"HTTP sample","type":"raw","link":"https://example.test/sample.py","link_name":"sample.py","install":"","doc_link":"","task_link":""}`
	taskDefinitions := `[{"name":"Sample task","cron":"","command":"task sample.py","remark":"","config_path":"","var":{"TOKEN":"http-secret"}}]`
	hash := sha256.Sum256([]byte(metadata + taskDefinitions))
	version := hex.EncodeToString(hash[:])
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := database.DB.Exec(`INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,created_at,updated_at) VALUES('http-sample','default',?,?,?,'{}',?,?)`, version, metadata, taskDefinitions, now, now); err != nil {
		t.Fatal(err)
	}
	handler := NewRouter("online-scripts-test", time.Now(), account, receipts, Services{OnlineScripts: onlineService, Tasks: taskService, Jobs: queue})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	url := "http://example.test/api/v1/online-scripts/tasks/import"
	body := `{"script_id":"http-sample","expected_version":"` + version + `","task_indexes":[1],"enabled":false}`
	headers := writeHeaders(token, 931)
	request := func(data string, headers map[string]string) *httptest.ResponseRecorder {
		return authRequest(t, handler, "POST", url, data, headers)
	}
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest("GET", "http://example.test/api/v1/online-scripts", nil))
	assertAuthCode(t, unauthorized, http.StatusUnauthorized, "")
	first := request(body, headers)
	assertAuthCode(t, first, http.StatusOK, "")
	var firstResponse struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstResponse); err != nil || firstResponse.Data.Kind != "online_scripts.tasks.import" || firstResponse.Data.State != "succeeded" {
		t.Fatal("task import receipt invalid", first.Body.String(), err)
	}
	if strings.Contains(first.Body.String(), "http-secret") {
		t.Fatal("task template default leaked in API response")
	}
	replay := request(body, headers)
	assertAuthCode(t, replay, http.StatusOK, "")
	var replayResponse struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &replayResponse); err != nil || replayResponse.Data.ID != firstResponse.Data.ID {
		t.Fatal("idempotent HTTP replay changed receipt", replay.Body.String(), err)
	}
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM tasks WHERE online_script_id='http-sample'").Scan(&count); err != nil || count != 1 {
		t.Fatal("HTTP replay duplicated online tasks", count, err)
	}
	staleHeaders := writeHeaders(token, 932)
	stale := strings.Replace(body, version, strings.Repeat("0", 64), 1)
	assertAuthCode(t, request(stale, staleHeaders), http.StatusConflict, "stale_version")
}

func TestOnlineInstallHTTPRequiresSessionAndReturnsRecoverableJobLog(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, name := range []string{"scripts", "log"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("print('installed')\n"))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 2 * time.Second
	receipts := operations.New(database)
	onlineService, err := onlinescripts.New(database, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := onlineService.SetRuntimeRoot(root); err != nil {
		t.Fatal(err)
	}
	if err := onlineService.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(onlinescripts.InstallKind, onlineService.InstallHandler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = queue.Stop(stopCtx)
		_ = onlineService.Close()
	})
	metadata := `{"id":"http-install","name":"HTTP install","type":"raw","link":"` + server.URL + `/sample.py","link_name":"http-install.py","install":"printf installed > http-install-marker.txt","doc_link":"","task_link":""}`
	tasksJSON := `[]`
	hash := sha256.Sum256([]byte(metadata + tasksJSON))
	version := hex.EncodeToString(hash[:])
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := database.DB.Exec(`UPDATE online_sources SET version=? WHERE id='default'`, version); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,created_at,updated_at) VALUES('http-install','default',?,?,?,'{}',?,?)`, version, metadata, tasksJSON, now, now); err != nil {
		t.Fatal(err)
	}
	handler := NewRouter("online-install-test", time.Now(), account, receipts, Services{OnlineScripts: onlineService, Jobs: queue})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	path := "http://example.test/api/v1/online-scripts/install"
	body := `{"script_id":"http-install","catalog_version":"` + version + `"}`
	unauthorized := authRequest(t, handler, "POST", path, body, nil)
	assertAuthCode(t, unauthorized, http.StatusUnauthorized, "")
	response := authRequest(t, handler, "POST", path, body, writeHeaders(token, 933))
	assertAuthCode(t, response, http.StatusAccepted, "")
	var submission struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil || submission.Data.Job.Kind != onlinescripts.InstallKind {
		t.Fatalf("install submission response invalid: %s (%v)", response.Body.String(), err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var completed jobs.Job
	for time.Now().Before(deadline) {
		completed, err = queue.Get(ctx, "admin", submission.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if completed.Status == "succeeded" || completed.Status == "failed" || completed.Status == "partial" || completed.Status == "unknown" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if completed.Status != "succeeded" {
		t.Fatalf("HTTP install did not finish: %+v", completed)
	}
	logPath := "http://example.test/api/v1/online-scripts/installs/" + completed.ID + "/log?lines=20"
	logResponse := authRequest(t, handler, "GET", logPath, "", writeHeaders(token, 934))
	assertAuthCode(t, logResponse, http.StatusOK, "")
	var recovered struct {
		Data onlinescripts.InstallLog `json:"data"`
	}
	if err := json.Unmarshal(logResponse.Body.Bytes(), &recovered); err != nil || recovered.Data.JobID != completed.ID || recovered.Data.Status != "succeeded" || !strings.Contains(recovered.Data.Text, "Running the install command") {
		t.Fatalf("owner install log unavailable: %s (%v)", logResponse.Body.String(), err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "http-install-marker.txt")); err != nil {
		t.Fatal("confirmed command did not execute", err)
	}
}
