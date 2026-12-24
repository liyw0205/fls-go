package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestServerCollectionsHTTPReadAndRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	at := "2026-12-12T00:00:00.123456789Z"
	if _, err := db.DB.Exec(`INSERT INTO collections(id,name,remark,created_at,updated_at) VALUES('legacy-collection','Synthetic','literal_%',?,?)`, at, at); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,collection_id,enabled,created_at,updated_at) VALUES('legacy-task','member','echo','legacy-collection',0,?,?)`, at, at); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(client.CloseIdleConnections)
	var expected tasks.CollectionPage
	for attempt := 0; attempt < 2; attempt++ {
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
			case <-time.After(10 * time.Second):
				t.Error("collection HTTP service did not release ownership")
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
			t.Fatalf("collection HTTP startup failed: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("collection HTTP startup timeout")
		}
		token := ""
		request := func(method, path, body string, status int, value any) {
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
			data, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
			if err != nil || response.StatusCode != status {
				t.Fatalf("%s %s: %d / %v / %s", method, path, response.StatusCode, err, data)
			}
			if value != nil && json.Unmarshal(data, value) != nil {
				t.Fatal("invalid collection HTTP payload", string(data))
			}
			if method == "GET" && token != "" && (response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("X-Request-ID") != "") {
				t.Fatal("collection HTTP read cache/identity drift")
			}
		}
		request("GET", "/api/v1/collections", "", 401, nil)
		if attempt == 0 {
			request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, 201, nil)
		}
		var login struct {
			Data struct {
				Token string `json:"session_token"`
			} `json:"data"`
		}
		request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, 200, &login)
		if login.Data.Token == "" {
			t.Fatal("missing collection bearer session")
		}
		token = login.Data.Token
		var page struct {
			Data tasks.CollectionPage `json:"data"`
		}
		request("GET", "/api/v1/collections?q=literal_%25&page_size=1", "", 200, &page)
		if page.Data.Total != 1 || len(page.Data.Items) != 1 || page.Data.Items[0].TaskCount != 1 || page.Data.Items[0].Revision != 2 {
			t.Fatal("production collection read drift", page)
		}
		var detail struct {
			Data tasks.Collection `json:"data"`
		}
		request("GET", "/api/v1/collections/legacy-collection", "", 200, &detail)
		if detail.Data != page.Data.Items[0] {
			t.Fatal("production collection detail drift", detail)
		}
		request("GET", "/api/v1/collections/missing", "", 404, nil)
		if attempt == 0 {
			expected = page.Data
		} else if !reflect.DeepEqual(page.Data, expected) {
			t.Fatal("restart changed collection metadata or counts", page.Data, expected)
		}
		stop()
	}
	db, err = store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"operations", "operation_events", "jobs", "runs"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("production collection reads created business work", table, count, err)
		}
	}
	var revision int
	var collection string
	if err := db.DB.QueryRow("SELECT revision,collection_id FROM tasks WHERE id='legacy-task'").Scan(&revision, &collection); err != nil || revision != 1 || collection != "legacy-collection" {
		t.Fatal("production reads changed membership", revision, collection, err)
	}
}
