package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/store"
)

func TestServerFileHTTPReadsDownloadsAndRestartCleanup(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('task-config','Config task','private command','config.txt','2026-12-12T00:00:00Z','2026-12-12T00:00:00Z')`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts/config.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	version := ""
	for attempt := 0; attempt < 2; attempt++ {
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
				t.Error("file service did not release ownership")
			}
		}
		t.Cleanup(stop)
		origin := ""
		select {
		case address := <-ready:
			origin = "http://" + address
		case err := <-done:
			stopped = true
			cancel()
			t.Fatalf("file startup failed: %v", err)
		case <-time.After(15 * time.Second):
			t.Fatal("file startup timeout")
		}
		token := ""
		request := func(method, path, body string, status int, result any) []byte {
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
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
			if err != nil || response.StatusCode != status {
				t.Fatalf("%s %s: status=%d error=%v body=%s", method, path, response.StatusCode, err, data)
			}
			if result != nil {
				if err := json.Unmarshal(data, result); err != nil {
					t.Fatal(err)
				}
			}
			if method == "GET" && token != "" && (response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("X-Request-ID") != "") {
				t.Fatal("file read cache/identity drift")
			}
			return data
		}
		request("GET", "/api/v1/scripts/tree", "", 401, nil)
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
			t.Fatal("missing file bearer token")
		}
		var payload struct {
			Data struct {
				Content    *string `json:"content"`
				Version    string  `json:"version"`
				References struct {
					ConfigTasks int64 `json:"config_tasks"`
				} `json:"references"`
				TaskID       string `json:"task_id"`
				TaskRevision int64  `json:"task_revision"`
			} `json:"data"`
		}
		request("GET", "/api/v1/tasks/task-config/config-file", "", 200, &payload)
		if payload.Data.Content == nil || *payload.Data.Content != "original" || payload.Data.References.ConfigTasks != 1 || payload.Data.TaskID != "task-config" || payload.Data.TaskRevision != 1 {
			t.Fatal("production config read drift", payload)
		}
		if attempt == 0 {
			version = payload.Data.Version
		} else if version != payload.Data.Version {
			t.Fatal("restart changed unchanged file version")
		}
		download := "/api/v1/scripts/file/download?" + url.Values{"path": {"config.txt"}, "expected_version": {version}}.Encode()
		if data := request("GET", download, "", 200, nil); !bytes.Equal(data, []byte("original")) {
			t.Fatal("production download drift")
		}
		request("GET", "/api/v1/scripts/tree?page_size=1", "", 200, nil)
		stop()
		entries, err := os.ReadDir(filepath.Join(root, ".file-read"))
		if err != nil || len(entries) != 0 {
			t.Fatal("production download leaked", err)
		}
		if attempt == 0 {
			if err := os.WriteFile(filepath.Join(root, ".file-read", "read_"+strings.Repeat("a", 64)+".tmp"), []byte("interrupted synthetic read"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	db, err = store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"operations", "operation_events", "jobs", "runs"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("file read created business work", table, count, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/config.txt")); err != nil || string(data) != "original" {
		t.Fatal("read changed original script", err)
	}
}
