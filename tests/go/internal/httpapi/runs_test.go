package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func runsRouterFixture(t *testing.T) (http.Handler, *runner.Service) {
	t.Helper()
	return runsRouterFixtureOptions(t, runner.Options{})
}

func runsRouterFixtureOptions(t *testing.T, options runner.Options) (http.Handler, *runner.Service) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	authentication, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(db)
	options.RuntimeRoot = root
	service, err := runner.NewService(db, ops, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	logs, err := logmanage.New(db, ops, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := service.Close(ctx); err != nil {
			t.Error(err)
		}
		service.Wait()
	})
	return NewRouter("run-test", time.Now(), authentication, ops, Services{Tasks: tasks.New(db, ops), Runner: service, Logs: logs}), service
}

func TestRunHTTPQueueAdmissionRejectionAndCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process fixture")
	}
	handler, _ := runsRouterFixtureOptions(t, runner.Options{MaxActive: 1, MaxQueued: 1})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	var queued runner.Submission
	for i := 0; i < 3; i++ {
		response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", `{"name":"Queue API","command":"while :; do sleep 1; done"}`, writeHeaders(token, 201+i))
		assertAuthCode(t, response, 201, "")
		_, task := receiptTask(t, response.Body.Bytes())
		response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/runs", `{"revision":1}`, writeHeaders(token, 210+i))
		if i == 2 {
			assertAuthCode(t, response, 429, "queue_full")
			if response.Header().Get("Retry-After") != "5" {
				t.Fatal("queue rejection missing retry hint")
			}
			continue
		}
		assertAuthCode(t, response, 202, "")
		var body struct {
			Data runner.Submission `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			queued = body.Data
			if queued.Run.Status != "queued" || queued.Run.StartedAt != nil {
				t.Fatal("full concurrency did not queue", queued)
			}
		}
	}
	stopPath := "http://example.test/api/v1/runs/" + queued.Run.ID + "/stop"
	logPath := "http://example.test/api/v1/logs/" + *queued.Run.LogID + "/download"
	response := authRequest(t, handler, http.MethodGet, logPath, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 409, "log_unavailable")
	response = authRequest(t, handler, http.MethodPost, stopPath, `{}`, writeHeaders(token, 220))
	assertAuthCode(t, response, 202, "")
	deadline := time.Now().Add(10 * time.Second)
	for {
		response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+queued.Run.ID, "", map[string]string{"Authorization": "Bearer " + token})
		assertAuthCode(t, response, 200, "")
		var body struct {
			Data runner.Run `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Data.SlotReleased {
			if body.Data.Status != "stopped" || body.Data.StartedAt != nil || body.Data.ReturnCode != nil {
				t.Fatal("queue cancellation spawned a process", body.Data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue cancellation did not complete")
		}
		time.Sleep(5 * time.Millisecond)
	}
	response = authRequest(t, handler, http.MethodGet, logPath, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 409, "log_unavailable")
}

func TestRunHTTPRealExecutionReplayAndDownload(t *testing.T) {
	command := "printf 'HTTP stdout'; printf 'HTTP stderr' >&2; exit 7"
	if runtime.GOOS == "windows" {
		command = "echo HTTP stdout & echo HTTP stderr 1>&2 & exit /b 7"
	} else if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("POSIX command fixture needs sh")
	}
	handler, service := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	body, err := json.Marshal(map[string]string{"name": "HTTP run", "command": command})
	if err != nil {
		t.Fatal(err)
	}
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", string(body), writeHeaders(token, 1))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	path := "http://example.test/api/v1/tasks/" + task.ID + "/runs"
	for i, body := range []string{`{}`, `{"revision":0}`, `{"revision":1,"extra":true}`, `{"revision":1}{}`} {
		response = authRequest(t, handler, http.MethodPost, path, body, writeHeaders(token, 10+i))
		assertAuthCode(t, response, 400, "invalid_request")
	}
	response = authRequest(t, handler, http.MethodPost, path, `{"revision":1}`, nil)
	assertAuthCode(t, response, 401, "")
	response = authRequest(t, handler, http.MethodPost, path+"?extra=1", `{"revision":1}`, writeHeaders(token, 20))
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, http.MethodPost, path, `{"revision":1}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	var first struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || first.Data.Operation.State != "accepted" || first.Data.Run.ID == "" {
		t.Fatalf("HTTP admission: %s / %v", response.Body, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+first.Data.Run.ID, "", map[string]string{"Authorization": "Bearer " + token})
		assertAuthCode(t, response, 200, "")
		var payload struct {
			Data runner.Run `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Data.SlotReleased {
			if payload.Data.Status != "failed" || payload.Data.ReturnCode == nil || *payload.Data.ReturnCode != 7 {
				t.Fatal(payload)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("HTTP run did not finish", response.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
	response = authRequest(t, handler, http.MethodPost, path, `{"revision":1}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	var replay struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.Run.ID != first.Data.Run.ID || replay.Data.Run.Status != "failed" {
		t.Fatal("HTTP retry reran task", response.Body, err)
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/logs/"+*replay.Data.Run.LogID+"/download", "", map[string]string{"Authorization": "Bearer " + token})
	if response.Code != 200 || !strings.Contains(response.Body.String(), "HTTP stdout") || !strings.Contains(response.Body.String(), "HTTP stderr") || !strings.Contains(response.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("download failed", response.Code, response.Body)
	}
	logURL := "http://example.test/api/v1/logs/" + *replay.Data.Run.LogID + "/download"
	response = authRequest(t, handler, http.MethodGet, logURL, "", map[string]string{"Authorization": "Bearer " + token, "Range": "bytes=0-3"})
	if response.Code != http.StatusPartialContent || response.Body.String() != "HTTP" {
		t.Fatal("range download failed", response.Code, response.Body)
	}
	response = authRequest(t, handler, http.MethodGet, logURL, "", nil)
	assertAuthCode(t, response, 401, "")
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := writeHeaders("", 2)
	delete(headers, "Authorization")
	headers["Cookie"] = cookie.String()
	response = authRequest(t, handler, http.MethodPost, path, `{"revision":1}`, headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	response = authRequest(t, handler, http.MethodPost, path, `{"revision":1}`, headers)
	assertAuthCode(t, response, 202, "")
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.Run.ID != first.Data.Run.ID {
		t.Fatal("cookie replay differed from bearer", err, response.Body)
	}
	response = authRequest(t, handler, http.MethodGet, logURL, "", map[string]string{"Cookie": cookie.String()})
	if response.Code != 200 || !strings.Contains(response.Body.String(), "HTTP stdout") {
		t.Fatal("cookie download failed", response.Code, response.Body)
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+first.Data.Run.ID, "", nil)
	assertAuthCode(t, response, 401, "")
	if _, err := service.Get(context.Background(), "other", first.Data.Run.ID); err != operations.ErrNotFound {
		t.Fatal("principal isolation", err)
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+first.Data.Run.ID+"?unexpected=1", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 400, "invalid_request")
}

func TestScriptDebugHTTPSubmissionAndLogTail(t *testing.T) {
	handler, service := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := func(n int) map[string]string { return writeHeaders(token, n) }
	path := "http://example.test/api/v1/scripts/debug-runs"
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, path, `{"path":"missing.sh"}`, nil), 401, "unauthenticated")
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, path, `{"path":"../outside.sh"}`, headers(301)), 400, "invalid_request")
	response := authRequest(t, handler, http.MethodPost, path, `{"path":"missing.sh"}`, headers(302))
	assertAuthCode(t, response, 202, "")
	var submitted struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil || submitted.Data.Operation.Kind != "scripts.debug" || submitted.Data.Run.Source != "debug" || submitted.Data.Run.TaskID != nil {
		t.Fatal("debug route did not return the taskless debug Run", response.Body.String(), err)
	}
	response = authRequest(t, handler, http.MethodPost, path, `{"path":"missing.sh"}`, headers(302))
	assertAuthCode(t, response, 202, "")
	var replay struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.Run.ID != submitted.Data.Run.ID {
		t.Fatal("debug request replay created a different Run", response.Body.String(), err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, err := service.Get(t.Context(), "admin", submitted.Data.Run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.SlotReleased {
			if run.Source != "debug" || run.Status != "start_failed" || run.Message != "script_not_found" {
				t.Fatal("missing script did not produce an explicit failed debug Run", run)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("debug Run did not settle", run)
		}
		time.Sleep(5 * time.Millisecond)
	}
	logURL := "http://example.test/api/v1/scripts/debug-runs/" + submitted.Data.Run.ID + "/log?lines=20"
	response = authRequest(t, handler, http.MethodGet, logURL, "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	response = authRequest(t, handler, http.MethodGet, logURL, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), "script_not_found") || !strings.Contains(response.Body.String(), `"source":"debug"`) || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("authenticated debug log tail lost its run identity or error evidence", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/scripts/debug-runs/"+submitted.Data.Run.ID+"/log?lines=0", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/scripts/debug-runs/"+submitted.Data.Run.ID+"/log?lines=10&lines=20", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+submitted.Data.Run.ID+"/operation", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"kind":"scripts.debug"`) {
		t.Fatal("debug operation binding was not readable", response.Body.String())
	}
}

func TestRunHTTPStopUsesIdempotentOwnedProcessHandle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process fixture")
	}
	handler, service := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", `{"name":"Stop API","command":"while :; do sleep 1; done"}`, writeHeaders(token, 101))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	path := "http://example.test/api/v1/tasks/" + task.ID + "/runs"
	response = authRequest(t, handler, http.MethodPost, path, `{"revision":1}`, writeHeaders(token, 102))
	assertAuthCode(t, response, 202, "")
	var submitted struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if run, err := service.Get(context.Background(), "admin", submitted.Data.Run.ID); err != nil {
			t.Fatal(err)
		} else if run.Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not enter running state")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopPath := "http://example.test/api/v1/runs/" + submitted.Data.Run.ID + "/stop"
	response = authRequest(t, handler, http.MethodPost, stopPath, `{}`, writeHeaders(token, 103))
	assertAuthCode(t, response, 202, "")
	var first struct {
		Data runner.StopSubmission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || first.Data.Operation.State != "succeeded" || !first.Data.Run.StopRequested {
		t.Fatal("stop request not durably accepted", response.Body, err)
	}
	var stopResult struct {
		RunID         string `json:"run_id"`
		StopRequested bool   `json:"stop_requested"`
	}
	if err := json.Unmarshal(first.Data.Operation.Result, &stopResult); err != nil || stopResult.RunID != submitted.Data.Run.ID || !stopResult.StopRequested {
		t.Fatal("stop operation result drifted", string(first.Data.Operation.Result), err)
	}
	response = authRequest(t, handler, http.MethodPost, stopPath, `{}`, writeHeaders(token, 103))
	assertAuthCode(t, response, 202, "")
	var replay struct {
		Data runner.StopSubmission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.Operation.ID != first.Data.Operation.ID {
		t.Fatal("stop replay differed", response.Body, err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+submitted.Data.Run.ID, "", map[string]string{"Authorization": "Bearer " + token})
		var payload struct {
			Data runner.Run `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Data.SlotReleased {
			if payload.Data.Status != "stopped" || payload.Data.ReturnCode == nil || *payload.Data.ReturnCode >= 0 {
				t.Fatal("stop completed without process release evidence", payload.Data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stopped process did not release its slot", response.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
