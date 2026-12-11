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
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func runsRouterFixture(t *testing.T) (http.Handler, *runner.Service) {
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
	service, err := runner.NewService(db, ops, runner.Options{RuntimeRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := service.Close(ctx); err != nil {
			t.Error(err)
		}
		service.Wait()
	})
	return NewRouter("run-test", time.Now(), authentication, ops, Services{Tasks: tasks.New(db, ops), Runner: service}), service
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
