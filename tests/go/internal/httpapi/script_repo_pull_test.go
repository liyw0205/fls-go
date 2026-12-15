package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestScriptRepoPullHTTPReplayAndSourceURLPrivacy(t *testing.T) {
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
	if err := os.MkdirAll(filepath.Join(root, "scripts", "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	fileService, err := files.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fileService.Close() })
	receipts := operations.New(database)
	repo, err := files.NewRepoService(database, receipts, fileService, root)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(files.RepoKind, func(ctx context.Context, _ jobs.Job, _ jobs.Progress) (operations.Change, error) {
		<-ctx.Done()
		return operations.Change{State: "cancelled", Code: "cancelled", Message: "cancelled"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := queue.RegisterReconciler(files.RepoKind, repo.Reconcile); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := queue.Stop(stopCtx); err != nil {
			t.Error(err)
		}
		queue.Wait()
	})
	handler := NewRouter("repo-pull-test", time.Now(), account, receipts, Services{Files: fileService, Repo: repo, Jobs: queue})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	url := "https://git.example.test/team/private-repo.git"
	body := `{"repository_url":"` + url + `","path":"projects/pulled"}`
	headers := writeHeaders(token, 934)
	request := func(value string) *httptest.ResponseRecorder {
		return authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/scripts/repo-pull", value, headers)
	}
	first := request(body)
	assertAuthCode(t, first, http.StatusAccepted, "")
	if strings.Contains(first.Body.String(), url) {
		t.Fatal("repository URL leaked into the response")
	}
	var original struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil || original.Data.Job.ID == "" {
		t.Fatal("repository job response is invalid", err)
	}
	replay := request(body)
	assertAuthCode(t, replay, http.StatusAccepted, "")
	var repeated struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &repeated); err != nil || repeated.Data.Job.ID != original.Data.Job.ID || repeated.Data.Operation.ID != original.Data.Operation.ID {
		t.Fatal("replay did not return the original job", err)
	}
	if strings.Contains(replay.Body.String(), url) {
		t.Fatal("repository URL leaked into the replay response")
	}
	changed := strings.Replace(body, "private-repo.git", "different-repo.git", 1)
	assertAuthCode(t, request(changed), http.StatusConflict, "")
	var input string
	if err := database.DB.QueryRow("SELECT input_json FROM jobs WHERE id=?", original.Data.Job.ID).Scan(&input); err != nil || strings.Contains(input, url) {
		t.Fatal("repository URL was persisted in Job input", err)
	}
	var host, digest string
	if err := database.DB.QueryRow("SELECT source_host,source_sha256 FROM script_repo_pulls WHERE operation_id=?", original.Data.Operation.ID).Scan(&host, &digest); err != nil || host != "git.example.test" || len(digest) != 64 || strings.Contains(digest, url) {
		t.Fatal("repository ledger contains unexpected source data", host, err)
	}
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM jobs WHERE kind=?", files.RepoKind).Scan(&count); err != nil || count != 1 {
		t.Fatal("idempotent replay created another repository job", count, err)
	}
}
