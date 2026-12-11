package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
	"fls-go/internal/tasks"
)

func TestServerRunHTTPExecutionAndRestart(t *testing.T) {
	dir := t.TempDir()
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
	data := request("POST", "/api/v1/tasks", `{"name":"Production run","command":"echo production-fixture"}`, 1, 201)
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
	if run.Status != "success" || run.ReturnCode == nil || *run.ReturnCode != 0 || run.LogID == nil {
		t.Fatal("missing real terminal evidence", run)
	}
	data = request("GET", "/api/v1/logs/"+*run.LogID+"/download", "", 0, 200)
	if !strings.Contains(string(data), "production-fixture") {
		t.Fatal("production log did not contain stdout", string(data))
	}
	data = request("GET", "/api/v1/operations/"+submitted.Data.Operation.ID, "", 0, 200)
	var receipt struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(data, &receipt); err != nil || receipt.Data.State != "succeeded" {
		t.Fatal("run and receipt did not commit together", err, string(data))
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
	if err := json.Unmarshal(data, &replay); err != nil || replay.Data.Run.ID != run.ID || replay.Data.Run.Status != "success" || replay.Data.Operation.ID != submitted.Data.Operation.ID {
		t.Fatal("restart replayed a completed execution", err, string(data))
	}
	request("GET", "/api/v1/logs/"+*run.LogID+"/download", "", 0, 200)
}
