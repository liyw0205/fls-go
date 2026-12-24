package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestServerBulkMembershipRetainsRunningTaskAndOriginalJobsAfterRestart(t *testing.T) {
	dir := t.TempDir()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	var task tasks.Task
	var target tasks.Collection
	var original [2]jobs.Submission
	var memberReceipts [2]operations.Receipt
	var body [2]string
	var cipher []byte
	counts := map[string]int{}
	for attempt := range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		ready, done := make(chan string, 1), make(chan error, 1)
		go func() {
			done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
		}()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(15 * time.Second):
				t.Error("membership server did not release ownership")
			}
		}
		t.Cleanup(stop)
		var origin string
		select {
		case address := <-ready:
			origin = "http://" + address
		case err := <-done:
			stopped = true
			cancel()
			t.Fatalf("membership startup failed: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("membership startup timeout")
		}
		token := ""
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
			if err != nil || response.StatusCode != status || response.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s: %d / %v / %s", method, path, response.StatusCode, err, data)
			}
			return data
		}
		parseReceipt := func(data []byte) operations.Receipt {
			t.Helper()
			var payload struct {
				Data operations.Receipt `json:"data"`
			}
			if err := json.Unmarshal(data, &payload); err != nil || payload.Data.ID == "" {
				t.Fatal("missing HTTP receipt", string(data), err)
			}
			return payload.Data
		}
		if attempt == 0 {
			request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, 0, 201)
		}
		var login struct {
			Data struct {
				Token string `json:"session_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, 0, 200), &login); err != nil || login.Data.Token == "" {
			t.Fatal(err)
		}
		token = login.Data.Token
		if attempt == 0 {
			var result struct {
				Collection tasks.Collection `json:"collection"`
			}
			created := parseReceipt(request("POST", "/api/v1/collections", `{"name":"Source"}`, 1, 201))
			if err := json.Unmarshal(created.Result, &result); err != nil {
				t.Fatal(err)
			}
			source := result.Collection
			created = parseReceipt(request("POST", "/api/v1/collections", `{"name":"Target"}`, 2, 201))
			if err := json.Unmarshal(created.Result, &result); err != nil {
				t.Fatal(err)
			}
			target = result.Collection
			created = parseReceipt(request("POST", "/api/v1/tasks", fmt.Sprintf(`{"name":"Live task","command":"sleep 30","collection_id":%q,"env":{"TOKEN":"synthetic-membership-secret"}}`, source.ID), 3, 201))
			var taskResult struct {
				Task tasks.Task `json:"task"`
			}
			if err := json.Unmarshal(created.Result, &taskResult); err != nil || taskResult.Task.ID == "" {
				t.Fatal(err)
			}
			task = taskResult.Task
			var submission struct {
				Data runner.Submission `json:"data"`
			}
			if err := json.Unmarshal(request("POST", "/api/v1/tasks/"+task.ID+"/runs", `{"revision":1}`, 4, 202), &submission); err != nil || submission.Data.Run.ID == "" {
				t.Fatal(err)
			}
			runPath := "/api/v1/runs/" + submission.Data.Run.ID
			readRun := func() runner.Run {
				t.Helper()
				var payload struct {
					Data runner.Run `json:"data"`
				}
				if err := json.Unmarshal(request("GET", runPath, "", 0, 200), &payload); err != nil {
					t.Fatal(err)
				}
				return payload.Data
			}
			deadline := time.Now().Add(5 * time.Second)
			for readRun().Status != "running" && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if run := readRun(); run.Status != "running" || run.SlotReleased {
				t.Fatal("no live process", run)
			}
			for i, action := range []string{"move", "remove"} {
				body[i] = fmt.Sprintf(`{"action":%q,"collection_id":%q,"items":[{"id":%q,"revision":%d}]}`, action, target.ID, task.ID, i+1)
				var payload struct {
					Data jobs.Submission `json:"data"`
				}
				if err := json.Unmarshal(request("POST", "/api/v1/tasks/bulk", body[i], i+5, 202), &payload); err != nil || payload.Data.Job.ID == "" {
					t.Fatal(err)
				}
				deadline = time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					var job struct {
						Data jobs.Job `json:"data"`
					}
					if err := json.Unmarshal(request("GET", "/api/v1/jobs/"+payload.Data.Job.ID, "", 0, 200), &job); err != nil {
						t.Fatal(err)
					}
					payload.Data.Job = job.Data
					if job.Data.Status != "queued" && job.Data.Status != "running" {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if payload.Data.Job.Status != "succeeded" || !bytes.Contains(payload.Data.Job.Result, []byte(`"applied":1`)) {
					t.Fatal("membership job failed", payload)
				}
				original[i] = payload.Data
				if run := readRun(); run.Status != "running" || run.StopRequested || run.SlotReleased || run.Command != task.Command || run.TaskID == nil || *run.TaskID != task.ID {
					t.Fatal("membership signaled running process", run)
				}
			}
			request("DELETE", "/api/v1/collections/"+target.ID, `{"revision":3}`, 7, 200)
			request("POST", runPath+"/stop", `{}`, 8, 202)
			deadline = time.Now().Add(5 * time.Second)
			for !readRun().SlotReleased && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if run := readRun(); run.Status != "stopped" || !run.SlotReleased {
				t.Fatal("explicit stop failed", run)
			}
		}
		for i := range original {
			var replay struct {
				Data jobs.Submission `json:"data"`
			}
			if err := json.Unmarshal(request("POST", "/api/v1/tasks/bulk", body[i], i+5, 202), &replay); err != nil || replay.Data.Job.ID != original[i].Job.ID || !bytes.Equal(replay.Data.Job.Result, original[i].Job.Result) {
				t.Fatal("restart replaced original job", replay, err)
			}
			var result struct {
				Items []struct {
					RequestID string `json:"request_id"`
				} `json:"items"`
			}
			if err := json.Unmarshal(replay.Data.Job.Result, &result); err != nil || len(result.Items) != 1 {
				t.Fatal(err)
			}
			receipt := parseReceipt(request("GET", "/api/v1/operations/by-request/"+result.Items[0].RequestID, "", 0, 200))
			state := "moved"
			if i == 1 {
				state = "removed"
			}
			if receipt.Kind != "tasks.collection" || !bytes.Contains(receipt.Result, []byte(`"state":"`+state+`"`)) {
				t.Fatal("restart lost original member receipt", receipt)
			}
			if attempt == 1 && (receipt.ID != memberReceipts[i].ID || !bytes.Equal(receipt.Result, memberReceipts[i].Result) || receipt.Version != memberReceipts[i].Version) {
				t.Fatal("restart replaced historical member result", receipt)
			}
			memberReceipts[i] = receipt
		}
		request("GET", "/api/v1/collections/"+target.ID, "", 0, 404)
		var retained struct {
			Data tasks.Task `json:"data"`
		}
		if err := json.Unmarshal(request("GET", "/api/v1/tasks/"+task.ID, "", 0, 200), &retained); err != nil || retained.Data.Revision != 3 || retained.Data.CollectionID != nil || retained.Data.Command != task.Command || !retained.Data.EnvSet["TOKEN"] {
			t.Fatal("restart/replay damaged task", retained, err)
		}
		stop()
		db, err := store.Open(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		var currentCipher []byte
		if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", task.ID).Scan(&currentCipher); err != nil || attempt == 1 && !bytes.Equal(cipher, currentCipher) {
			db.Close()
			t.Fatal("restart rewrote environment", err)
		}
		cipher = currentCipher
		for _, table := range []string{"collections", "tasks", "operations", "jobs", "runs"} {
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || attempt == 1 && count != counts[table] {
				db.Close()
				t.Fatal("restart/replay created or erased work", table, count, err)
			}
			counts[table] = count
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
