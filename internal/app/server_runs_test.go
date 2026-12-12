package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestServerRunHTTPExecutionAndRestart(t *testing.T) {
	serverRunHTTPExecutionAndRestart(t, "echo production-fixture", "success", 1800)
}

func TestServerRunHTTPTimeoutAndRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX timeout command fixture")
	}
	serverRunHTTPExecutionAndRestart(t, "echo production-fixture; trap 'exit 0' TERM; while :; do sleep 0.01; done", "timeout", 1)
}

func serverRunHTTPExecutionAndRestart(t *testing.T, command, expectedStatus string, timeout int64) {
	t.Helper()
	serverRunHTTPPoliciesAndRestart(t, command, expectedStatus, timeout, 0, "")
}

func TestServerRunHTTPDelayDisableAndRestart(t *testing.T) {
	serverRunHTTPPoliciesAndRestart(t, "echo production-fixture", "stopped", 1800, 120, "disable")
}

func TestServerRunHTTPDelayStopAndRestart(t *testing.T) {
	serverRunHTTPPoliciesAndRestart(t, "echo production-fixture", "stopped", 1800, 120, "stop")
}

func serverRunHTTPPoliciesAndRestart(t *testing.T, command, expectedStatus string, timeout int64, delay int, action string) {
	t.Helper()
	serverRunHTTPRetryPoliciesAndRestart(t, command, expectedStatus, timeout, delay, action, 0)
}

func TestServerRunHTTPRetryStopAndRestart(t *testing.T) {
	serverRunHTTPRetryAndRestart(t, "retry_stop")
}

func TestServerRunHTTPRetryDisableAndRestart(t *testing.T) {
	serverRunHTTPRetryAndRestart(t, "retry_disable")
}

func serverRunHTTPRetryAndRestart(t *testing.T, action string) {
	t.Helper()
	command := "echo production-fixture; exit 7"
	if runtime.GOOS == "windows" {
		command = "echo production-fixture & exit /b 7"
	}
	serverRunHTTPRetryPoliciesAndRestart(t, command, "failed", 1800, 0, action, 1)
}

func serverRunHTTPRetryPoliciesAndRestart(t *testing.T, command, expectedStatus string, timeout int64, delay int, action string, attempts int) {
	t.Helper()
	dir := t.TempDir()
	if timeout != 1800 {
		database, err := store.Open(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = database.DB.Exec("UPDATE settings SET value_json=?", fmt.Sprintf(`{"task_timeout_seconds":%d}`, timeout))
		database.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	var cancel context.CancelFunc
	var done chan error
	stop := func() {
		if cancel == nil {
			return
		}
		cancel()
		cancel = nil
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("HTTP service did not release execution ownership")
		}
	}
	t.Cleanup(stop)
	start := func() string {
		ctx, stopContext := context.WithCancel(context.Background())
		cancel = stopContext
		done = make(chan error, 1)
		ready := make(chan string, 1)
		go func() {
			done <- Run(ctx, Config{Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
		}()
		select {
		case address := <-ready:
			return "http://" + address
		case err := <-done:
			cancel()
			cancel = nil
			t.Fatalf("startup failed: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("startup timeout")
		}
		return ""
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	origin, token := start(), ""
	request := func(method, path, body string, key, status int) []byte {
		t.Helper()
		r, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if key > 0 {
			id := fmt.Sprintf("%032x", key)
			r.Header.Set("X-Request-ID", id)
			r.Header.Set("Idempotency-Key", id)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %s: %d / %v / %s", method, path, response.StatusCode, err, data)
		}
		return data
	}
	login := func() {
		token = ""
		data := request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, 0, 200)
		var payload struct {
			Data struct {
				Token string `json:"session_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(data, &payload); err != nil || payload.Data.Token == "" {
			t.Fatal("missing bearer session", err)
		}
		token = payload.Data.Token
	}
	request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, 0, 201)
	login()
	body, err := json.Marshal(map[string]any{"name": "Production run", "command": command, "random_delay": tasks.Delay{Mode: "custom", Seconds: delay}, "retry": tasks.Retry{Attempts: attempts, IntervalSeconds: 3600}})
	if err != nil {
		t.Fatal(err)
	}
	data := request("POST", "/api/v1/tasks", string(body), 1, 201)
	var created struct {
		Data struct {
			Result struct {
				Task tasks.Task `json:"task"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &created); err != nil || created.Data.Result.Task.ID == "" {
		t.Fatal("missing task", err)
	}
	path := "/api/v1/tasks/" + created.Data.Result.Task.ID + "/runs"
	data = request("POST", path, `{"revision":1}`, 2, 202)
	var submitted struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(data, &submitted); err != nil || submitted.Data.Operation.State != "accepted" || submitted.Data.Run.ID == "" {
		t.Fatal("missing execution claim", err)
	}
	if delay > 0 && action != "" {
		if submitted.Data.Run.Status != "delaying" || submitted.Data.Run.DelaySeconds == nil || *submitted.Data.Run.DelaySeconds < 1 || submitted.Data.Run.StartedAt != nil || submitted.Data.Run.ReturnCode != nil {
			t.Fatal("missing real pending delay snapshot", submitted.Data)
		}
		request("GET", "/api/v1/logs/"+*submitted.Data.Run.LogID+"/download", "", 0, 409)
		if action == "disable" {
			request("POST", "/api/v1/tasks/"+created.Data.Result.Task.ID+"/enabled", `{"revision":1,"enabled":false}`, 3, 200)
		} else {
			request("POST", "/api/v1/runs/"+submitted.Data.Run.ID+"/stop", `{}`, 3, 202)
		}
	}
	var run runner.Run
	deadline := time.Now().Add(10 * time.Second)
	for {
		data = request("GET", "/api/v1/runs/"+submitted.Data.Run.ID, "", 0, 200)
		var payload struct {
			Data runner.Run `json:"data"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		run = payload.Data
		if run.SlotReleased {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("production execution did not finish", run)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if run.Status != expectedStatus || run.LogID == nil || run.TimeoutSeconds == nil || *run.TimeoutSeconds != timeout || run.DelaySeconds == nil {
		t.Fatal("missing real terminal evidence", run)
	}
	if expectedStatus == "stopped" {
		if run.ReturnCode != nil || run.StartedAt != nil || !run.StopRequested || run.StopReason != "stop_requested" {
			t.Fatal("delayed stop invented execution evidence", run)
		}
	} else if run.ReturnCode == nil || expectedStatus != "failed" && *run.ReturnCode != 0 || expectedStatus == "failed" && *run.ReturnCode != 7 {
		t.Fatal("missing real process exit code", run)
	}
	if expectedStatus == "timeout" && (!run.StopRequested || run.StopReason != "task_timeout" || run.Message != "task_timeout") {
		t.Fatal("production timeout evidence missing", run)
	}
	logStatus := 200
	if expectedStatus == "stopped" {
		logStatus = 409
	}
	data = request("GET", "/api/v1/logs/"+*run.LogID+"/download", "", 0, logStatus)
	if logStatus == 200 && !strings.Contains(string(data), "production-fixture") {
		t.Fatal("production log did not contain stdout", string(data))
	}
	data = request("GET", "/api/v1/operations/"+submitted.Data.Operation.ID, "", 0, 200)
	var receipt struct {
		Data operations.Receipt `json:"data"`
	}
	expectedState := "succeeded"
	if expectedStatus == "timeout" || expectedStatus == "failed" {
		expectedState = "failed"
	}
	if expectedStatus == "stopped" {
		expectedState = "cancelled"
	}
	if err := json.Unmarshal(data, &receipt); err != nil || receipt.Data.State != expectedState {
		t.Fatal("run and receipt did not commit together", err, string(data))
	}
	if attempts > 0 {
		if run.RetryRunID == nil || run.RetryIntervalSeconds == nil || *run.RetryIntervalSeconds != 3600 {
			t.Fatal("production failure omitted retry claim", run)
		}
		data = request("GET", "/api/v1/runs/"+*run.RetryRunID, "", 0, 200)
		var next struct {
			Data runner.Run `json:"data"`
		}
		if json.Unmarshal(data, &next) != nil || next.Data.Status != "retry_wait" || next.Data.RetryOf == nil || *next.Data.RetryOf != run.ID || next.Data.RetryAttempt != 1 || next.Data.StartedAt != nil {
			t.Fatal("production retry missing independent waiting evidence", string(data))
		}
		request("GET", "/api/v1/logs/"+*next.Data.LogID+"/download", "", 0, 409)
		if action == "retry_disable" {
			request("POST", "/api/v1/tasks/"+created.Data.Result.Task.ID+"/enabled", `{"revision":1,"enabled":false}`, 3, 200)
		} else {
			request("POST", "/api/v1/runs/"+next.Data.ID+"/stop", `{}`, 3, 202)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			data = request("GET", "/api/v1/runs/"+next.Data.ID, "", 0, 200)
			if err := json.Unmarshal(data, &next); err != nil {
				t.Fatal(err)
			}
			if next.Data.SlotReleased {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("production retry cancellation did not complete", next.Data)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if next.Data.Status != "stopped" || next.Data.ReturnCode != nil || next.Data.StartedAt != nil || next.Data.RetryRunID != nil {
			t.Fatal("production retry cancellation invented process evidence", next.Data)
		}
	}
	stop()
	lock, err := platform.AcquireLock(filepath.Join(dir, "instance.lock"))
	if err != nil {
		t.Fatal("shutdown retained instance lock", err)
	}
	lock.Close()
	origin = start()
	login()
	data = request("POST", path, `{"revision":1}`, 2, 202)
	var replay struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(data, &replay); err != nil || replay.Data.Run.ID != run.ID || replay.Data.Run.Status != expectedStatus || replay.Data.Operation.ID != submitted.Data.Operation.ID || replay.Data.Run.TimeoutSeconds == nil || *replay.Data.Run.TimeoutSeconds != timeout {
		t.Fatal("restart replayed a completed execution", err, string(data))
	}
	request("GET", "/api/v1/logs/"+*run.LogID+"/download", "", 0, logStatus)
}
