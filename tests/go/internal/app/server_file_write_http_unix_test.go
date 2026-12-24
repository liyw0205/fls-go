//go:build linux || android

package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func startFileWriteHTTP(t *testing.T, root string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: root}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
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
			t.Error("HTTP writer did not release instance")
		}
	}
	t.Cleanup(stop)
	select {
	case address := <-ready:
		return "http://" + address, stop
	case err := <-done:
		stopped = true
		cancel()
		t.Fatal("file write startup failed", err)
	case <-time.After(15 * time.Second):
		t.Fatal("file write startup timed out")
	}
	return "", stop
}

func TestServerFileWriteHTTPOriginalReceiptDownloadAndRestart(t *testing.T) {
	for _, name := range []string{"none", "prepared", "terminal", "cleanup", "bound-none", "bound-prepared", "bound-terminal", "bound-cleanup"} {
		t.Run(name, func(t *testing.T) {
			bound := strings.HasPrefix(name, "bound-")
			fault := strings.TrimPrefix(name, "bound-")
			root := t.TempDir()
			db, err := store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			if bound {
				if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('task-config','Config','private command','content','2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`); err != nil {
					t.Fatal(err)
				}
			}
			trigger := ""
			if fault == "prepared" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='prepared' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			}
			if fault == "terminal" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='terminal' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			}
			if fault == "cleanup" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE DELETE ON file_updates BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			}
			if trigger != "" {
				if _, err := db.DB.Exec(trigger); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "scripts/content"), []byte("original"), 0640); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(root, "scripts/content"), 0640); err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
			defer client.CloseIdleConnections()
			var original operations.Receipt
			writeBody := ""
			writePath := "/api/v1/scripts/file"
			if bound {
				writePath = "/api/v1/tasks/task-config/config-file"
			}
			key := strings.Repeat("a", 32)
			for attempt := range 2 {
				origin, stop := startFileWriteHTTP(t, root)
				token := ""
				request := func(method, path, body string, status int, result any) []byte {
					t.Helper()
					r, err := http.NewRequest(method, origin+path, strings.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					r.Header.Set("Origin", origin)
					r.Header.Set("Content-Type", "application/json")
					if token != "" {
						r.Header.Set("Authorization", "Bearer "+token)
					}
					if method == "PUT" {
						r.Header.Set("X-Request-ID", key)
						r.Header.Set("Idempotency-Key", key)
					}
					response, err := client.Do(r)
					if err != nil {
						t.Fatal(err)
					}
					defer response.Body.Close()
					data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
					if err != nil || response.StatusCode != status || result != nil && json.Unmarshal(data, result) != nil {
						t.Fatalf("%s %s: status=%d error=%v body=%s", method, path, response.StatusCode, err, data)
					}
					if token != "" && response.Header.Get("Cache-Control") != "no-store" {
						t.Fatal("HTTP write/read cache drift")
					}
					return data
				}
				if attempt == 0 {
					request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, 201, nil)
				}
				var login struct {
					Data struct {
						Token string `json:"session_token"`
					} `json:"data"`
				}
				request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, 200, &login)
				token = login.Data.Token
				if token == "" {
					t.Fatal("missing session")
				}
				var file struct {
					Data struct {
						Content string `json:"content"`
						Version string `json:"version"`
					} `json:"data"`
				}
				request("GET", "/api/v1/scripts/file?path=content", "", 200, &file)
				if attempt == 0 {
					input := map[string]any{"path": "content", "content": "replacement", "expected_version": file.Data.Version}
					if bound {
						delete(input, "path")
						input["task_revision"] = 1
					}
					body, _ := json.Marshal(input)
					writeBody = string(body)
					var payload struct {
						Data           operations.Receipt `json:"data"`
						CleanupPending bool               `json:"cleanup_pending"`
					}
					status := 200
					if fault == "prepared" || fault == "terminal" {
						status = 202
					}
					request("PUT", writePath, writeBody, status, &payload)
					original = payload.Data
					if original.ID == "" || fault == "cleanup" && (!payload.CleanupPending || original.State != "succeeded") {
						t.Fatal(payload)
					}
					if bound && original.Kind != "tasks.config.update" {
						t.Fatal("bound route used ordinary file intent", original)
					}
					request("GET", "/api/v1/operations/by-request/"+key, "", 200, &payload)
					if payload.Data.Version != original.Version {
						t.Fatal("receipt GET recovered file")
					}
					request("GET", "/api/v1/scripts/file?path=content", "", 200, &file)
				} else {
					var payload struct {
						Data operations.Receipt `json:"data"`
					}
					request("GET", "/api/v1/operations/by-request/"+key, "", 200, &payload)
					want := "succeeded"
					if fault == "prepared" {
						want = "failed"
					}
					if payload.Data.ID != original.ID || payload.Data.State != want || (fault == "none" || fault == "cleanup") && payload.Data.Version != original.Version {
						t.Fatal("restart original receipt drift", payload.Data)
					}
					if bound {
						current := payload.Data
						request("PUT", writePath, writeBody, 200, &payload)
						if payload.Data.ID != current.ID || payload.Data.Version != current.Version {
							t.Fatal("bound replay reread deleted task", payload.Data)
						}
					}
				}
				wantContent := "replacement"
				if fault == "prepared" {
					wantContent = "original"
				}
				if file.Data.Content != wantContent {
					t.Fatal("actual HTTP write/restart content drift", file.Data)
				}
				if data := request("GET", "/api/v1/scripts/file/download?path=content&expected_version="+file.Data.Version, "", 200, nil); string(data) != wantContent {
					t.Fatal("authenticated download drift")
				}
				if info, err := os.Stat(filepath.Join(root, "scripts/content")); err != nil || info.Mode().Perm() != 0640 {
					t.Fatal("write lost permissions", err)
				}
				stop()
				if attempt == 0 && (trigger != "" || bound) {
					db, err := store.Open(t.Context(), root)
					if err != nil {
						t.Fatal(err)
					}
					if trigger != "" {
						if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
							t.Fatal(err)
						}
					}
					if bound {
						if _, err := db.DB.Exec("DELETE FROM tasks WHERE id='task-config'"); err != nil {
							t.Fatal(err)
						}
					}
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
