package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestServerRunHTTPExecutionAndRestart(t *testing.T) {
	serverRunHTTPExecutionAndRestart(t, "echo production-fixture", "success", 1800)
}

func TestServerRunHTTPCronDisableAndRestart(t *testing.T) {
	serverRunHTTPCronPoliciesAndRestart(t, "echo production-fixture", "success", 1800, 0, "", 0, true)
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
	serverRunHTTPCronPoliciesAndRestart(t, command, expectedStatus, timeout, delay, action, attempts, false)
}

func serverRunHTTPCronPoliciesAndRestart(t *testing.T, command, expectedStatus string, timeout int64, delay int, action string, attempts int, cron bool) {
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
			done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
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
	readDashboard := func() runner.Dashboard {
		t.Helper()
		var payload struct {
			Data struct {
				runner.Dashboard
				Scheduler scheduler.Snapshot `json:"scheduler"`
			} `json:"data"`
		}
		data := request("GET", "/api/v1/dashboard", "", 0, 200)
		if err := json.Unmarshal(data, &payload); err != nil || !payload.Data.Scheduler.DispatchEnabled || len(payload.Data.Runs.ByStatus) != 11 || payload.Data.RecentRuns == nil {
			t.Fatal("missing production dashboard", err, string(data))
		}
		return payload.Data.Dashboard
	}
	if initial := readDashboard(); initial.Tasks.Total != 0 || initial.Runs.Total != 0 || len(initial.RecentRuns) != 0 {
		t.Fatal("new production dashboard is not empty", initial)
	}
	input := map[string]any{"name": "Production run", "command": command, "random_delay": tasks.Delay{Mode: "custom", Seconds: delay}, "retry": tasks.Retry{Attempts: attempts, IntervalSeconds: 3600}}
	if cron {
		input["cron"] = "*/2 * * * * *"
	}
	body, err := json.Marshal(input)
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
	var submitted struct {
		Data runner.Submission `json:"data"`
	}
	readScheduler := func() scheduler.Snapshot {
		t.Helper()
		var payload struct {
			Data scheduler.Snapshot `json:"data"`
		}
		data := request("GET", "/api/v1/scheduler", "", 0, 200)
		if err := json.Unmarshal(data, &payload); err != nil || !payload.Data.DispatchEnabled {
			t.Fatal("missing live scheduler", err, string(data))
		}
		return payload.Data
	}
	if cron {
		deadline := time.Now().Add(10 * time.Second)
		for {
			snapshot := readScheduler()
			for _, dispatch := range snapshot.Dispatches {
				if dispatch.TaskID != created.Data.Result.Task.ID {
					continue
				}
				if dispatch.State != "accepted" || dispatch.RunID == "" || dispatch.OperationID == "" || dispatch.ScheduledAt.IsZero() || dispatch.ScheduledVirtualAt.IsZero() {
					t.Fatal("missing real Cron claim", dispatch)
				}
				submitted.Data.Run.ID, submitted.Data.Operation.ID = dispatch.RunID, dispatch.OperationID
			}
			if submitted.Data.Run.ID != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("Cron never reached runner", snapshot)
			}
			time.Sleep(5 * time.Millisecond)
		}
	} else {
		data = request("POST", path, `{"revision":1}`, 2, 202)
		if err := json.Unmarshal(data, &submitted); err != nil || submitted.Data.Operation.State != "accepted" || submitted.Data.Run.ID == "" {
			t.Fatal("missing execution claim", err)
		}
	}
	if delay > 0 && action != "" {
		if submitted.Data.Run.Status != "delaying" || submitted.Data.Run.DelaySeconds == nil || *submitted.Data.Run.DelaySeconds < 1 || submitted.Data.Run.StartedAt != nil || submitted.Data.Run.ReturnCode != nil {
			t.Fatal("missing real pending delay snapshot", submitted.Data)
		}
		data = request("GET", "/api/v1/runs?task_id="+created.Data.Result.Task.ID+"&slot_released=false", "", 0, 200)
		var occupied struct {
			Data runner.Page `json:"data"`
		}
		if err := json.Unmarshal(data, &occupied); err != nil || occupied.Data.Total != 1 || len(occupied.Data.Items) != 1 || occupied.Data.Items[0].ID != submitted.Data.Run.ID || occupied.Data.Items[0].Status != "delaying" || occupied.Data.Items[0].ReturnCode != nil || occupied.Data.Items[0].StartedAt != nil {
			t.Fatal("real HTTP refresh could not discover the occupied Run", err, string(data))
		}
		if dashboard := readDashboard(); dashboard.Runs.Total != 1 || dashboard.Runs.Occupied != 1 || dashboard.Runs.ByStatus["delaying"] != 1 || len(dashboard.RecentRuns) != 1 || dashboard.RecentRuns[0].StartedAt != nil || dashboard.RecentRuns[0].ReturnCode != nil {
			t.Fatal("production dashboard misrepresented the occupied delay", dashboard)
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
	data = request("GET", "/api/v1/runs?task_id="+created.Data.Result.Task.ID, "", 0, 200)
	var history struct {
		Data runner.Page `json:"data"`
	}
	if err := json.Unmarshal(data, &history); err != nil || history.Data.Total < 1 {
		t.Fatal("real HTTP history did not discover the run", err, string(data))
	}
	found := false
	for _, item := range history.Data.Items {
		if item.ID == run.ID {
			found = item.Status == expectedStatus
			if (item.ReturnCode == nil) != (run.ReturnCode == nil) || item.ReturnCode != nil && *item.ReturnCode != *run.ReturnCode {
				t.Fatal("real HTTP history changed the exit code", item, run)
			}
		}
	}
	if !found {
		t.Fatal("real HTTP history lost terminal evidence", string(data))
	}
	if cron {
		request("POST", "/api/v1/tasks/"+created.Data.Result.Task.ID+"/enabled", `{"revision":1,"enabled":false}`, 3, 200)
		deadline := time.Now().Add(5 * time.Second)
		for snapshot := readScheduler(); snapshot.ScheduledCount != 0; snapshot = readScheduler() {
			if time.Now().After(deadline) {
				t.Fatal("disable did not remove Cron plan", snapshot)
			}
			time.Sleep(5 * time.Millisecond)
		}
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
	if cron && (run.Source != "cron" || run.ScheduledAt == nil || run.ScheduledVirtualAt == nil || receipt.Data.Kind != "tasks.cron") {
		t.Fatal("Cron lost immutable schedule or original receipt", run, receipt.Data)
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
		if dashboard := readDashboard(); dashboard.Runs.Total != 2 || dashboard.Runs.Occupied != 1 || dashboard.Runs.ByStatus["retry_wait"] != 1 || dashboard.Runs.ByStatus["failed"] != 1 || len(dashboard.RecentRuns) != 2 {
			t.Fatal("production dashboard misrepresented the independent retry wait", dashboard)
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
	var missed time.Time
	if cron {
		request("POST", "/api/v1/tasks/"+created.Data.Result.Task.ID+"/enabled", `{"revision":2,"enabled":true}`, 4, 200)
		deadline := time.Now().Add(5 * time.Second)
		for {
			snapshot := readScheduler()
			if len(snapshot.Entries) == 1 && snapshot.Entries[0].TaskRevision == 3 {
				missed = snapshot.Entries[0].NextReal
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("reenable did not reload Cron plan", snapshot)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	var savedDashboard runner.Dashboard
	if !cron {
		savedDashboard = readDashboard()
		if savedDashboard.Tasks.Total != 1 || savedDashboard.Runs.Total != 1+attempts || savedDashboard.Runs.Occupied != 0 || savedDashboard.Runs.ByStatus[expectedStatus] != 1 || len(savedDashboard.RecentRuns) != 1+attempts {
			t.Fatal("production dashboard disagrees with completed execution", savedDashboard)
		}
		found := false
		for _, item := range savedDashboard.RecentRuns {
			if item.ID == run.ID {
				found = reflect.DeepEqual(item, run)
			}
		}
		if !found {
			t.Fatal("production dashboard lost original execution evidence", savedDashboard, run)
		}
	}
	stop()
	lock, err := platform.AcquireLock(filepath.Join(dir, "instance.lock"))
	if err != nil {
		t.Fatal("shutdown retained instance lock", err)
	}
	lock.Close()
	if cron {
		time.Sleep(max(0, time.Until(missed.Add(100*time.Millisecond))))
	}
	origin = start()
	if cron {
		// The persisted bearer session remains usable before a slow new login.
		snapshot := readScheduler()
		if len(snapshot.Dispatches) != 0 || len(snapshot.Entries) != 1 || !snapshot.Entries[0].NextReal.After(missed) {
			t.Fatal("restart backfilled missed Cron deadline", snapshot)
		}
		request("POST", "/api/v1/tasks/"+created.Data.Result.Task.ID+"/enabled", `{"revision":3,"enabled":false}`, 5, 200)
		data = request("GET", "/api/v1/runs/"+run.ID, "", 0, 200)
		var persisted struct {
			Data runner.Run `json:"data"`
		}
		if err := json.Unmarshal(data, &persisted); err != nil || persisted.Data.ID != run.ID || persisted.Data.Status != expectedStatus || persisted.Data.ScheduledAt == nil || !persisted.Data.ScheduledAt.Equal(*run.ScheduledAt) || persisted.Data.ScheduledVirtualAt == nil || !persisted.Data.ScheduledVirtualAt.Equal(*run.ScheduledVirtualAt) {
			t.Fatal("restart lost original Cron evidence", err, string(data))
		}
		request("GET", "/api/v1/logs/"+*run.LogID+"/download", "", 0, logStatus)
		return
	}
	login()
	data = request("POST", path, `{"revision":1}`, 2, 202)
	var replay struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(data, &replay); err != nil || replay.Data.Run.ID != run.ID || replay.Data.Run.Status != expectedStatus || replay.Data.Operation.ID != submitted.Data.Operation.ID || replay.Data.Run.TimeoutSeconds == nil || *replay.Data.Run.TimeoutSeconds != timeout {
		t.Fatal("restart replayed a completed execution", err, string(data))
	}
	request("GET", "/api/v1/logs/"+*run.LogID+"/download", "", 0, logStatus)
	if restored := readDashboard(); !reflect.DeepEqual(restored, savedDashboard) {
		t.Fatal("restart or original request replay changed dashboard evidence", restored, savedDashboard)
	}
}
