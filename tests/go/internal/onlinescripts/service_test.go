package onlinescripts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestRefreshPublishesCatalogAtomicallyAndHidesVariableValues(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	payload := `[{"id":"sample","name":"Sample","type":"raw","link":"https://example.test/sample.py","link_name":"sample.py","task_cron":[{"name":"Check","command":"task sample.py","var":{"TOKEN":"upstream-secret"}}]}]`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(payload)) }))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 2 * time.Second
	service, err := New(database, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.ExecContext(ctx, "UPDATE online_sources SET url=? WHERE id=?", server.URL, defaultSourceID); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(RefreshKind, service.Handler); err != nil {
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
	})
	run := func(requestID, key string) jobs.Job {
		t.Helper()
		request := operations.Request{Principal: "admin", RequestID: requestID, Key: key}
		submission, err := service.Submit(ctx, queue, request)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := service.Submit(ctx, queue, request)
		if err != nil || replay.Job.ID != submission.Job.ID {
			t.Fatalf("refresh replay created another job: %+v, %v", replay, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			job, err := queue.Get(ctx, "admin", submission.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if job.Status == "succeeded" || job.Status == "failed" || job.Status == "cancelled" || job.Status == "partial" || job.Status == "unknown" {
				return job
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("refresh job did not finish")
		return jobs.Job{}
	}
	first := run(strings.Repeat("1", 32), strings.Repeat("a", 32))
	if first.Status != "succeeded" {
		t.Fatalf("valid source was not published: %+v", first)
	}
	catalog, err := service.List(ctx, 1, 20, "", "")
	if err != nil || catalog.Source.SyncStatus != "succeeded" || catalog.Total != 1 || len(catalog.Items[0].Tasks) != 1 {
		t.Fatalf("unexpected published catalog: %+v, %v", catalog, err)
	}
	publicItem, err := json.Marshal(catalog.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	var scriptItem map[string]any
	if err := json.Unmarshal(publicItem, &scriptItem); err != nil {
		t.Fatal(err)
	}
	version, _ := scriptItem["version"].(string)
	if !validDigest(version) || version == catalog.Source.Version {
		t.Fatalf("catalog omitted per-script import version: %s", publicItem)
	}
	public, _ := json.Marshal(catalog)
	if strings.Contains(string(public), "upstream-secret") || len(catalog.Items[0].Tasks[0].VariableKeys) != 1 || catalog.Items[0].Tasks[0].VariableKeys[0] != "TOKEN" {
		t.Fatalf("catalog exposed a template variable value: %s", public)
	}
	previousVersion := catalog.Source.Version
	payload = `null`
	failed := run(strings.Repeat("2", 32), strings.Repeat("b", 32))
	if failed.Status != "failed" || failed.Code != "source_fetch_failed" {
		t.Fatalf("invalid source did not fail: %+v", failed)
	}
	catalog, err = service.List(ctx, 1, 20, "", "")
	if err != nil || catalog.Source.SyncStatus != "failed" || catalog.Source.Version != previousVersion || catalog.Total != 1 || catalog.Items[0].ID != "sample" {
		t.Fatalf("failed refresh did not retain the previous catalog: %+v, %v", catalog, err)
	}
	if _, err := decodeIndex([]byte(`null`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("null index root accepted: %v", err)
	}
}

func TestRepoInstallPublicationIsAtomicAndDoesNotOverwrite(t *testing.T) {
	parentPath := t.TempDir()
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	stageName := ".fls-repo-online-install-test"
	if err := parent.Mkdir(stageName, 0700); err != nil {
		t.Fatal(err)
	}
	stage, err := parent.OpenRoot(stageName)
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.WriteFile("payload", []byte("staged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishInstallDirectory(parent, stage, stageName, "repo"); err != nil {
		t.Fatal("staged repository was not published", err)
	}
	stage.Close()
	if value, err := os.ReadFile(filepath.Join(parentPath, "repo", "payload")); err != nil || string(value) != "staged" {
		t.Fatalf("published repository content mismatch: %q, %v", value, err)
	}
	if err := parent.Mkdir(stageName, 0700); err != nil {
		t.Fatal(err)
	}
	stage, err = parent.OpenRoot(stageName)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	if err := stage.WriteFile("payload", []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishInstallDirectory(parent, stage, stageName, "repo"); err == nil {
		t.Fatal("repository publication replaced an existing target")
	}
	if value, err := os.ReadFile(filepath.Join(parentPath, "repo", "payload")); err != nil || string(value) != "staged" {
		t.Fatalf("existing repository was changed: %q, %v", value, err)
	}
}

func TestFailedInstallWaitsForBoundedOutputCapture(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell is unavailable")
	}
	log, err := os.Create(filepath.Join(t.TempDir(), "install.log"))
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := runManaged(context.Background(), []string{shell, "-c", "dd if=/dev/zero bs=1048576 count=1 2>/dev/null; exit 7"}, t.TempDir(), installEnvironment(), log)
	if runErr == nil {
		t.Fatal("nonzero install command was reported as successful")
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(log.Name())
	if err != nil || int64(len(content)) < maxInstallLogBytes || !strings.Contains(string(content), "process output truncated") {
		t.Fatalf("failed command output was not fully drained to the log limit: size=%d err=%v", len(content), err)
	}
}

func TestInstallJobDownloadsRunsExplicitCommandAndKeepsOwnerLog(t *testing.T) {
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
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("print('downloaded')\n")) }))
	defer server.Close()
	client := server.Client()
	client.Timeout = 2 * time.Second
	service, err := New(database, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRuntimeRoot(root); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(InstallKind, service.InstallHandler); err != nil {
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
		_ = service.Close()
		_ = database.Close()
	})
	if err := service.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	metadata := `{"id":"sample","name":"Sample","type":"raw","link":"` + server.URL + `/sample.py","link_name":"sample.py","install":"printf '%300000s' x; printf installed > install-marker.txt","doc_link":"","task_link":""}`
	tasksJSON := `[]`
	scriptVersion := digest(append([]byte(metadata), []byte(tasksJSON)...))
	catalogVersion := digest([]byte("catalog-v1"))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := database.DB.Exec(`UPDATE online_sources SET version=? WHERE id=?`, catalogVersion, defaultSourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,created_at,updated_at) VALUES('sample','default',?,?,?,'{}',?,?)`, scriptVersion, metadata, tasksJSON, now, now); err != nil {
		t.Fatal(err)
	}
	request := operations.Request{Principal: "admin", RequestID: "1234567890abcdef1234567890abcdef", Key: "abcdef1234567890abcdef1234567890"}
	submission, err := service.SubmitInstall(ctx, queue, request, "sample", catalogVersion)
	if err != nil || submission.Job.Status != "queued" {
		t.Fatalf("install was not accepted: %+v, %v", submission, err)
	}
	replay, err := service.SubmitInstall(ctx, queue, request, "sample", catalogVersion)
	if err != nil || replay.Job.ID != submission.Job.ID {
		t.Fatalf("install replay created another job: %+v, %v", replay, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var completed jobs.Job
	for time.Now().Before(deadline) {
		completed, err = queue.Get(ctx, "admin", submission.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if completed.Status == "succeeded" || completed.Status == "failed" || completed.Status == "partial" || completed.Status == "unknown" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if completed.Status != "succeeded" {
		log, logErr := service.TailInstallLog(ctx, "admin", completed.ID, 100)
		t.Fatalf("install job did not succeed: %+v; log=%+v (%v)", completed, log, logErr)
	}
	for _, name := range []string{"sample.py", "install-marker.txt"} {
		if _, err := os.Stat(filepath.Join(root, "scripts", name)); err != nil {
			t.Fatalf("install output %s missing: %v", name, err)
		}
	}
	log, err := service.TailInstallLog(ctx, "admin", completed.ID, 100)
	logInfo, statErr := os.Stat(filepath.Join(root, "log", "online-install-"+completed.ID+".log"))
	if err != nil || statErr != nil || logInfo.Size() > maxInstallLogBytes+512 || log.Status != "succeeded" || !log.Truncated || !strings.Contains(log.Text, "process output truncated") {
		t.Fatalf("install log was not bounded or recoverable: status=%s size=%d truncated=%t err=%v stat=%v", log.Status, logInfo.Size(), log.Truncated, err, statErr)
	}
	if _, err := service.TailInstallLog(ctx, "other", completed.ID, 100); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("another principal read the install log: %v", err)
	}

	slowMetadata := `{"id":"slow","name":"Slow","type":"raw","link":"` + server.URL + `/slow.py","link_name":"slow.py","install":"sleep 30; printf late > cancel-marker.txt","doc_link":"","task_link":""}`
	slowVersion := digest(append([]byte(slowMetadata), []byte(tasksJSON)...))
	if _, err := database.DB.Exec(`INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,created_at,updated_at) VALUES('slow','default',?,?,?,'{}',?,?)`, slowVersion, slowMetadata, tasksJSON, now, now); err != nil {
		t.Fatal(err)
	}
	cancelRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("2", 32), Key: strings.Repeat("3", 32)}
	cancelSubmission, err := service.SubmitInstall(ctx, queue, cancelRequest, "slow", catalogVersion)
	if err != nil {
		t.Fatal("slow install was not accepted", err)
	}
	logDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(logDeadline) {
		installLog, logErr := service.TailInstallLog(ctx, "admin", cancelSubmission.Job.ID, 100)
		if logErr == nil && strings.Contains(installLog.Text, "Running the install command") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	running, err := queue.Get(ctx, "admin", cancelSubmission.Job.ID)
	if err != nil || running.Status != "running" {
		t.Fatalf("install command did not start: %+v, %v", running, err)
	}
	if _, err := queue.Cancel(ctx, operations.Request{Principal: "admin", RequestID: strings.Repeat("4", 32), Key: strings.Repeat("5", 32)}, running.ID, running.Version); err != nil {
		t.Fatal("install cancellation was not accepted", err)
	}
	cancelDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(cancelDeadline) {
		completed, err = queue.Get(ctx, "admin", running.ID)
		if err != nil {
			t.Fatal(err)
		}
		if completed.Status == "partial" || completed.Status == "cancelled" || completed.Status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if completed.Status != "partial" {
		t.Fatalf("stopped install did not retain its partial result: %+v", completed)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "cancel-marker.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled install command continued running: %v", err)
	}
	if err := queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	recovered, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := recovered.Register(InstallKind, service.InstallHandler); err != nil {
		t.Fatal(err)
	}
	if err := recovered.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	queue = recovered
	recoveredLog, err := service.TailInstallLog(ctx, "admin", running.ID, 100)
	if err != nil || recoveredLog.Status != "partial" || !strings.Contains(recoveredLog.Text, "Running the install command") {
		t.Fatalf("install log was not recoverable after queue restart: %+v, %v", recoveredLog, err)
	}
}
