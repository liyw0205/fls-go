package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/dependencies"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestRuntimePlatformAPI(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux backend fixture")
	}
	ctx := t.Context()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := auth.New(ctx, db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	service, err := dependencies.New(db, receipts, root)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	queue, err := jobs.New(db, receipts, jobs.Options{Workers: 1, Queue: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(dependencies.RuntimeKind, service.RuntimeHandler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = queue.Stop(context.Background()); queue.Wait() }()
	handler := NewRouter("runtime-test", time.Now(), account, receipts, Services{Dependencies: service, Jobs: queue})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	url := "http://example.test/api/v1/runners"
	assertAuthCode(t, authRequest(t, handler, http.MethodGet, url, "", nil), 401, "unauthenticated")
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, url+"/install", `{"name":"powershell"}`, nil), 401, "unauthenticated")
	bin := t.TempDir()
	// Installing pwsh on Linux must not enable Windows scripts.
	if err := os.WriteFile(filepath.Join(bin, "pwsh"), []byte("#!/bin/sh\necho installed\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("FLS_GO_RUNTIME", "proot")
	t.Setenv("FLS_PYTHON", "")
	response := authRequest(t, handler, http.MethodGet, url, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var payload struct {
		Data struct {
			Platform string
			Items    []dependencies.Runtime
		}
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.Platform != "proot" {
		t.Fatalf("runtime host: %s (%v)", response.Body, err)
	}
	items := make(map[string]dependencies.Runtime)
	for _, item := range payload.Data.Items {
		items[item.Name] = item
	}
	if python := items["python"]; python.Status != "missing" || python.InstallSupported || python.Reason == "" {
		t.Fatalf("missing ≠ unsupported: %+v", python)
	}
	// Windows targets are retired: PowerShell/CMD are not offered, and asking to
	// install them remains an explicit unsupported-runtime rejection.
	for i, name := range []string{"cmd", "powershell"} {
		if _, exists := items[name]; exists {
			t.Fatalf("retired runtime still listed: %s", name)
		}
		assertAuthCode(t, authRequest(t, handler, http.MethodPost, url+"/install", `{"name":"`+name+`"}`, writeHeaders(token, 710+i)), 422, "runtime_unsupported")
	}
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, url+"/install", `{"name":"python"}`, writeHeaders(token, 712)), 422, "runtime_install_unavailable")
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, url+"/install", `{"name":"python;id"}`, writeHeaders(token, 713)), 400, "invalid_request")
}

func TestWindowsScriptsCannotBeSavedOrDebuggedOnOtherPlatforms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("non-Windows policy")
	}
	handler, _ := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for i, suffix := range []string{"PS1", "bat", "CMD"} {
		for j, c := range []struct{ path, body string }{
			{"tasks", `{"name":"not supported","command":"echo before\ntask 'job file.` + suffix + `'"}`},
			{"scripts/debug-runs", `{"path":"job file.` + suffix + `"}`},
		} {
			response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/"+c.path, c.body, writeHeaders(token, 730+i*2+j))
			assertAuthCode(t, response, 422, "runtime_unsupported")
		}
	}
}
