package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/tasks"
)

// TestServerInjectsScriptNotificationEndpoint starts the real server, runs a
// script through the HTTP API and verifies it can send a notification through
// the panel's own channel using the injected capability.
func TestServerInjectsScriptNotificationEndpoint(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is unavailable")
	}
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
	}()
	var origin string
	select {
	case address := <-ready:
		origin = "http://" + address
	case err := <-done:
		cancel()
		t.Fatalf("startup failed: %v", err)
	case <-time.After(15 * time.Second):
		cancel()
		t.Fatal("startup timeout")
	}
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
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("service did not release execution ownership")
		}
	}
	t.Cleanup(stop)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	token := ""
	request := func(method, path, body string, key, status int) []byte {
		t.Helper()
		request, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", origin)
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if key > 0 {
			id := fmt.Sprintf("%032x", key)
			request.Header.Set("X-Request-ID", id)
			request.Header.Set("Idempotency-Key", id)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %s: %d / %v / %s", method, path, response.StatusCode, err, data)
		}
		return data
	}
	request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, 0, 201)
	login := request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, 0, 200)
	var session struct {
		Data struct {
			Token string `json:"session_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(login, &session); err != nil || session.Data.Token == "" {
		t.Fatal("missing bearer session", err)
	}
	token = session.Data.Token
	// The startup must have generated the private compatibility directory.
	compat := filepath.Join(dir, "notify-compat")
	for _, name := range []string{"notify.py", "sendNotify.js", "notify-bootstrap.cjs"} {
		info, err := os.Lstat(filepath.Join(compat, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("compat shim %s missing or public: %v %v", name, info, err)
		}
	}
	// A webhook channel captures what the script's notification delivers.
	var delivered = make(chan string, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		delivered <- string(body)
		w.Write([]byte(`{}`))
	}))
	defer receiver.Close()
	channel := map[string]any{"name": "Script receiver", "channel": "webhook", "enabled": true, "log_mode": "full",
		"fields": map[string]any{"WEBHOOK_URL": map[string]any{"mode": "replace", "value": receiver.URL}, "WEBHOOK_BODY": map[string]any{"mode": "replace", "value": `{"title":"$title","content":"$content"}`}}}
	body, _ := json.Marshal(channel)
	request("POST", "/api/v1/notifications", string(body), 1, 201)
	scriptPath := filepath.Join(dir, "scripts", "notify-app.sh")
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	_, pythonErr := exec.LookPath("python3")
	scriptBody := "#!/bin/sh\nprintf 'url=%s\\n' \"$FLS_NOTIFY_URL\"\nprintf 'token-len=%s\\n' \"${#FLS_NOTIFY_TOKEN}\"\n"
	if pythonErr == nil {
		// The real Python compatibility shim, exactly as a Qinglong script
		// would use it, sends through the panel's notification queue.
		if err := os.WriteFile(filepath.Join(dir, "scripts", "notify_send.py"), []byte("from notify import send\nsend('App title', 'App body')\nprint('app-sent')\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		scriptBody += "/usr/bin/env python3 notify_send.py\n"
	}
	if err := os.WriteFile(scriptPath, []byte(scriptBody), 0o600); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"name": "Notify task", "command": "task notify-app.sh"}
	body, _ = json.Marshal(input)
	created := request("POST", "/api/v1/tasks", string(body), 2, 201)
	var task struct {
		Data struct {
			Result struct {
				Task tasks.Task `json:"task"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(created, &task); err != nil || task.Data.Result.Task.ID == "" {
		t.Fatal("missing task", err, string(created))
	}
	submitted := request("POST", "/api/v1/tasks/"+task.Data.Result.Task.ID+"/runs", `{"revision":1}`, 3, 202)
	var submission struct {
		Data struct {
			Run struct {
				ID string `json:"id"`
			} `json:"run"`
		} `json:"data"`
	}
	if err := json.Unmarshal(submitted, &submission); err != nil || submission.Data.Run.ID == "" {
		t.Fatal("missing run", err, string(submitted))
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		data := request("GET", "/api/v1/runs/"+submission.Data.Run.ID, "", 0, 200)
		var run struct {
			Data struct {
				Status       string  `json:"status"`
				SlotReleased bool    `json:"slot_released"`
				LogID        *string `json:"log_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(data, &run); err != nil {
			t.Fatal(err)
		}
		if run.Data.SlotReleased {
			if run.Data.Status != "success" || run.Data.LogID == nil {
				t.Fatal("notify task did not succeed", string(data))
			}
			log := request("GET", "/api/v1/logs/"+*run.Data.LogID+"/download", "", 0, 200)
			if !strings.Contains(string(log), "url=http://127.0.0.1:") || !strings.Contains(string(log), "token-len=10") {
				t.Fatalf("run did not receive the notification capability: %s", log)
			}
			if pythonErr == nil && !strings.Contains(string(log), "app-sent") {
				t.Fatalf("python shim task failed: %s", log)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish", string(data))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pythonErr == nil {
		// The panel actually enqueued and delivered the script notification:
		// shown in the delivery API and received by the webhook channel.
		deadline := time.Now().Add(15 * time.Second)
		for {
			data := request("GET", "/api/v1/notification-deliveries", "", 0, 200)
			var page struct {
				Data struct {
					Items []struct {
						Job struct {
							Kind   string `json:"kind"`
							Status string `json:"status"`
						} `json:"job"`
						Script *struct {
							RunID string `json:"run_id"`
						} `json:"script"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(data, &page); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range page.Data.Items {
				if item.Job.Kind == "notifications.script" && item.Job.Status == "succeeded" && item.Script != nil {
					found = true
				}
			}
			if found {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("script notification was not recorded by the panel: %s", data)
			}
			time.Sleep(20 * time.Millisecond)
		}
		select {
		case body := <-delivered:
			if !strings.Contains(body, "App title") || !strings.Contains(body, "App body") {
				t.Fatal("webhook body mismatch", body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("script notification never reached the configured channel")
		}
	}
	// Shutdown while the server is running must complete cleanly.
	stop()
}
