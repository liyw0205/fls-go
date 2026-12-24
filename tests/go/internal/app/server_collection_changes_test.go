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

	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestServerCollectionWritesRetainRunningTaskAndReplayAfterRestart(t *testing.T) {
	dir := t.TempDir()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	var collection tasks.Collection
	var task tasks.Task
	var original operations.Receipt
	var membershipBody, deletionBody string
	var cipher []byte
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
				t.Error("collection service did not release ownership")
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
			t.Fatalf("collection startup failed: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("collection startup timeout")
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
		request("POST", "/api/v1/collections", `{"name":"Unauthenticated"}`, 1, 401)
		if attempt == 0 {
			request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, 0, 201)
		}
		var login struct {
			Data struct {
				Token string `json:"session_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, 0, 200), &login); err != nil || login.Data.Token == "" {
			t.Fatal("missing HTTP session", err)
		}
		token = login.Data.Token
		if attempt == 0 {
			created := parseReceipt(request("POST", "/api/v1/collections", `{"name":"Live collection","remark":"synthetic"}`, 1, 201))
			var result struct {
				Collection tasks.Collection `json:"collection"`
			}
			if err := json.Unmarshal(created.Result, &result); err != nil || result.Collection.Revision != 1 {
				t.Fatal(created, err)
			}
			collection = result.Collection
			created = parseReceipt(request("POST", "/api/v1/tasks", `{"name":"Live task","command":"sleep 30","env":{"TOKEN":"synthetic-collection-secret"}}`, 2, 201))
			var taskResult struct {
				Task tasks.Task `json:"task"`
			}
			if err := json.Unmarshal(created.Result, &taskResult); err != nil || taskResult.Task.Revision != 1 {
				t.Fatal(created, err)
			}
			task = taskResult.Task
			membershipBody = fmt.Sprintf(`{"revision":1,"task_ids":[%q],"task_revisions":{%q:1}}`, task.ID, task.ID)
			deletionBody = `{"revision":2}`
			original = parseReceipt(request("POST", "/api/v1/collections/"+collection.ID+"/members", membershipBody, 3, 200))
			var submission struct {
				Data runner.Submission `json:"data"`
			}
			if err := json.Unmarshal(request("POST", "/api/v1/tasks/"+task.ID+"/runs", `{"revision":2}`, 4, 202), &submission); err != nil || submission.Data.Run.ID == "" {
				t.Fatal("missing live Run", err)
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
			if run := readRun(); run.Status != "running" || run.StartedAt == nil || run.SlotReleased {
				t.Fatal("task never acquired its live process", run)
			}
			deleted := parseReceipt(request("DELETE", "/api/v1/collections/"+collection.ID, deletionBody, 5, 200))
			if !bytes.Contains(deleted.Result, []byte(`"detached":1`)) {
				t.Fatal("delete did not detach its only member", deleted)
			}
			if run := readRun(); run.Status != "running" || run.StopRequested || run.SlotReleased || run.TaskID == nil || *run.TaskID != task.ID {
				t.Fatal("collection deletion stopped or erased running task", run)
			}
			request("POST", runPath+"/stop", `{}`, 6, 202)
			deadline = time.Now().Add(5 * time.Second)
			for !readRun().SlotReleased && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if run := readRun(); run.Status != "stopped" || !run.SlotReleased {
				t.Fatal("explicit stop did not release process", run)
			}
		}
		request("GET", "/api/v1/collections/"+collection.ID, "", 0, 404)
		replay := parseReceipt(request("POST", "/api/v1/collections/"+collection.ID+"/members", membershipBody, 3, 200))
		if replay.ID != original.ID || !bytes.Equal(replay.Result, original.Result) {
			t.Fatal("restart replaced historical membership receipt", replay, original)
		}
		request("DELETE", "/api/v1/collections/"+collection.ID, deletionBody, 5, 200)
		var retained struct {
			Data tasks.Task `json:"data"`
		}
		if err := json.Unmarshal(request("GET", "/api/v1/tasks/"+task.ID, "", 0, 200), &retained); err != nil || retained.Data.Revision != 3 || retained.Data.CollectionID != nil || retained.Data.Command != task.Command || retained.Data.Enabled != task.Enabled || !retained.Data.EnvSet["TOKEN"] {
			t.Fatal("delete/restart damaged task", retained, err)
		}
		stop()
		db, err := store.Open(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		var currentCipher []byte
		err = db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", task.ID).Scan(&currentCipher)
		if err != nil || attempt == 1 && !bytes.Equal(cipher, currentCipher) {
			db.Close()
			t.Fatal("restart changed encrypted environment", err)
		}
		cipher = currentCipher
		for table, want := range map[string]int{"collections": 0, "tasks": 1, "operations": 6, "jobs": 0, "runs": 1} {
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
				db.Close()
				t.Fatal("restart created or erased business work", table, count, want, err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
