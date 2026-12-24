package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/legacyimport"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

type addressLog struct{ ready chan string }

func TestSetupUsesActualListenerNotConnectedSocket(t *testing.T) {
	for _, bind := range []string{"127.0.0.1:0", "0.0.0.0:0"} {
		t.Run(bind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			ready := make(chan string, 1)
			done := make(chan error, 1)
			dir := t.TempDir()
			go func() {
				done <- Run(ctx, Config{ManualSetup: true, Listen: bind, DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
			}()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			var address string
			select {
			case address = <-ready:
			case <-time.After(10 * time.Second):
				t.Fatal("startup timeout")
			}
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				t.Fatal(err)
			}
			origin := "http://127.0.0.1:" + port
			r, err := http.NewRequest("POST", origin+"/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"12345678"}`))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", origin)
			client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
			defer client.CloseIdleConnections()
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			want := http.StatusCreated
			if bind == "0.0.0.0:0" {
				want = http.StatusForbidden
			}
			if response.StatusCode != want {
				t.Fatalf("setup on %s: got %d want %d", bind, response.StatusCode, want)
			}
		})
	}
}

func (log addressLog) Write(data []byte) (int, error) {
	var record struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return 0, err
	}
	if record.Address != "" {
		select {
		case log.ready <- record.Address:
		default:
		}
	}
	return len(data), nil
}

func TestServerLifecycleAndSharedLock(t *testing.T) {
	dir := t.TempDir()
	start := func() (string, context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		ready := make(chan string, 1)
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
		}()
		t.Cleanup(cancel)
		select {
		case address := <-ready:
			return address, cancel, done
		case err := <-done:
			t.Fatalf("startup failed: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("startup timeout")
		}
		return "", cancel, done
	}
	readIdentity := func(address string) string {
		client := &http.Client{Timeout: time.Second}
		response, err := client.Get("http://" + address + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var payload struct {
			Data struct {
				ID string `json:"instance_id"`
			} `json:"data"`
		}
		if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		return payload.Data.ID
	}
	address, cancel, done := start()
	id := readIdentity(address)
	if id == "" {
		t.Fatal("missing instance identity")
	}
	if _, err := platform.AcquireLock(filepath.Join(dir, "instance.lock")); !errors.Is(err, platform.ErrBusy) {
		t.Fatalf("management can lock running service: %v", err)
	}
	if err := Run(context.Background(), Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewTextHandler(io.Discard, nil))); !errors.Is(err, platform.ErrBusy) {
		t.Fatalf("duplicate service: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("shutdown timeout")
	}
	address, cancel, done = start()
	if readIdentity(address) == id {
		t.Fatal("restart retained old process identity")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestFailedListenReleasesLock(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dir := t.TempDir()
	if err := Run(context.Background(), Config{ManualSetup: true, Listen: listener.Addr().String(), DataDir: dir}, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("bound occupied port")
	}
	lock, err := platform.AcquireLock(filepath.Join(dir, "instance.lock"))
	if err != nil {
		t.Fatal("startup failure leaked lock", err)
	}
	lock.Close()
}

func TestFailedRuntimeDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: path}, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("accepted file as data-dir")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "untouched" {
		t.Fatal("changed existing file")
	}
}

func TestDatabaseFailureDoesNotStartServiceAndReleasesLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "data", "panel.sqlite")
	if err := os.WriteFile(path, []byte("synthetic corrupt database"), 0600); err != nil {
		t.Fatal(err)
	}
	ready := make(chan string, 1)
	err := Run(context.Background(), Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
	if err == nil || len(ready) != 0 {
		t.Fatal("database failure exposed a healthy service", err)
	}
	lock, err := platform.AcquireLock(filepath.Join(dir, "instance.lock"))
	if err != nil {
		t.Fatal("database startup failure leaked instance lock", err)
	}
	lock.Close()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "synthetic corrupt database" {
		t.Fatal("startup overwrote bad database", err)
	}
}

func TestPendingLegacyFileImportDoesNotListenAndReleasesLock(t *testing.T) {
	for _, phase := range []struct {
		name    string
		pending error
	}{{"scripts", legacyimport.ErrScriptsPending}, {"logs", legacyimport.ErrLogsPending}} {
		t.Run(phase.name, func(t *testing.T) {
			dir := t.TempDir()
			database, err := store.Open(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			_, err = database.DB.Exec(`INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,phase,version,created_at,updated_at)
VALUES('pending-files',?,(SELECT max(version) FROM schema_migrations),?,?,'2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`, strings.Repeat("a", 64), phase.name+"_pending", strings.Repeat("b", 64))
			database.Close()
			if err != nil {
				t.Fatal(err)
			}
			ready := make(chan string, 1)
			err = Run(context.Background(), Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
			if !errors.Is(err, phase.pending) || len(ready) != 0 {
				t.Fatal("pending file import exposed a service", err)
			}
			lock, err := platform.AcquireLock(filepath.Join(dir, "instance.lock"))
			if err != nil {
				t.Fatal("pending file import leaked instance lock", err)
			}
			lock.Close()
		})
	}
}

func TestMissingSecretKeyDoesNotListenAndReleasesLock(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	path := filepath.Join(dir, "secrets/instance.key")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	ready := make(chan string, 1)
	err = Run(context.Background(), Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: dir}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
	if !errors.Is(err, store.ErrSecretKey) || len(ready) != 0 {
		t.Fatal("unrecoverable secrets exposed a healthy service", err)
	}
	lock, err := platform.AcquireLock(filepath.Join(dir, "instance.lock"))
	if err != nil {
		t.Fatal("secret failure leaked instance lock", err)
	}
	lock.Close()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("startup replaced the missing key", err)
	}
}
