//go:build linux || android

package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestServerFileWriterRecoveryCompletesBeforeAuthenticatedHTTP(t *testing.T) {
	for _, fault := range []string{"prepared", "terminal", "cleanup"} {
		t.Run(fault, func(t *testing.T) {
			root := t.TempDir()
			db, err := store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "scripts/content"), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			s, err := files.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			ops := operations.New(db)
			writer := files.NewWriter(db, ops, s)
			if err := writer.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			original, err := s.Read(t.Context(), "content", "")
			if err != nil {
				t.Fatal(err)
			}
			trigger := "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='prepared' BEGIN SELECT RAISE(ABORT,'synthetic prepared failure'); END"
			if fault == "terminal" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE INSERT ON operation_events WHEN NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic terminal failure'); END"
			} else if fault == "cleanup" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE DELETE ON file_updates BEGIN SELECT RAISE(ABORT,'synthetic cleanup failure'); END"
			}
			if _, err := db.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			key := strings.Repeat("a", 32)
			receipt, err := writer.Write(t.Context(), files.WriteRequest{Principal: "admin", RequestID: key, Key: key, Path: "content", Content: "replacement", ExpectedVersion: original.Version})
			if !errors.Is(err, files.ErrUpdateUnknown) || receipt.ID == "" {
				t.Fatal("production Writer fault did not retain original request", receipt, err)
			}
			if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(writer.Close(), s.Close(), db.Close()); err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
			defer client.CloseIdleConnections()
			for attempt := range 2 {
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
						t.Error("writer recovery did not release instance ownership")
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
					t.Fatal("writer recovery startup failed", err)
				case <-time.After(15 * time.Second):
					t.Fatal("writer recovery startup timed out")
				}
				token := ""
				request := func(method, path, body string, result any) {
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
					response, err := client.Do(r)
					if err != nil {
						t.Fatal(err)
					}
					defer response.Body.Close()
					data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
					if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 || result != nil && json.Unmarshal(data, result) != nil {
						t.Fatalf("%s %s: status=%d err=%v body=%s", method, path, response.StatusCode, err, data)
					}
				}
				if attempt == 0 {
					request("POST", "/api/v1/auth/setup", `{"username":"admin","password":"12345678"}`, nil)
				}
				var login struct {
					Data struct {
						Token string `json:"session_token"`
					} `json:"data"`
				}
				request("POST", "/api/v1/auth/login", `{"username":"admin","password":"12345678","mode":"bearer"}`, &login)
				token = login.Data.Token
				if token == "" {
					t.Fatal("missing bearer session")
				}
				var payload struct {
					Data operations.Receipt `json:"data"`
				}
				request("GET", "/api/v1/operations/by-request/"+key, "", &payload)
				wantState, wantContent := "succeeded", "replacement"
				if fault == "prepared" {
					wantState, wantContent = "failed", "original"
				}
				if payload.Data.ID != receipt.ID || payload.Data.State != wantState {
					t.Fatal("HTTP returned replacement/current outcome", payload.Data)
				}
				if fault == "cleanup" && payload.Data.Version != receipt.Version {
					t.Fatal("startup cleanup rewrote committed receipt")
				}
				var content struct {
					Data struct {
						Content string `json:"content"`
					} `json:"data"`
				}
				request("GET", "/api/v1/scripts/file?path=content", "", &content)
				if content.Data.Content != wantContent {
					t.Fatal("startup recovery republished", content)
				}
				stop()
			}
		})
	}
}
