package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/chrootenv"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func chrootRouterFixture(t *testing.T) (http.Handler, *jobs.Service, *chrootenv.Manager, string, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	authentication, err := auth.New(ctx, db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	queue, err := jobs.New(db, receipts, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	rootfs := filepath.Join(root, "rootfs")
	module := filepath.Join(root, "module")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	manager := &chrootenv.Manager{RootfsDir: rootfs, ModuleDir: module, StateDir: root}
	// The route test exercises admission and receipts; the provisioning itself
	// is unit tested inside chrootenv. This handler parks until shutdown so
	// the queued-job conflict path stays observable.
	if err = queue.Register(chrootenv.PrepareKind, func(ctx context.Context, _ jobs.Job, _ jobs.Progress) (operations.Change, error) {
		<-ctx.Done()
		return operations.Change{State: "cancelled", Code: "test_stopped", Message: "test handler stopped"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queue.Stop(context.Background()) })
	return NewRouter("chroot-test", time.Now(), authentication, receipts, Services{Jobs: queue, Chroot: manager}), queue, manager, rootfs, module
}

func TestChrootEnvEndpointsReportStatusAndGuardPrepare(t *testing.T) {
	handler, _, _, rootfs, module := chrootRouterFixture(t)
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/chroot-env", "", nil)
	assertAuthCode(t, response, 401, "")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/chroot-env", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var envelope struct {
		OK   bool             `json:"ok"`
		Data chrootenv.Status `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		t.Fatalf("status payload invalid: %s", response.Body.String())
	}
	if !envelope.Data.Configured || envelope.Data.Ready || envelope.Data.ModuleAvailable {
		t.Fatalf("unexpected initial status: %#v", envelope.Data)
	}
	// Preparing without the module archive must be rejected honestly.
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/chroot-env/prepare", `{"action":"install"}`, writeHeaders(token, 911))
	assertAuthCode(t, response, 422, "module_rootfs_missing")

	// A module payload lets the job queue; admission still validates action.
	if err := os.WriteFile(filepath.Join(module, "rootfs.tar.gz"), []byte("locked layer fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(map[string]any{"format_version": 1, "kind": "fls-go-module-rootfs", "architecture": "aarch64",
		"release": "trixie-slim", "sha256": "0000000000000000000000000000000000000000000000000000000000000000", "size": 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "rootfs.json"), append(manifest, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/chroot-env/prepare", `{"action":"upgrade"}`, writeHeaders(token, 912))
	assertAuthCode(t, response, 400, "")
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/chroot-env/prepare", `{"action":"install"}`, writeHeaders(token, 913))
	assertAuthCode(t, response, 202, "")
	var submission struct {
		OK   bool `json:"ok"`
		Data struct {
			Job struct {
				Kind         string `json:"kind"`
				ResourceType string `json:"resource_type"`
			} `json:"job"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil || !submission.OK ||
		submission.Data.Job.Kind != chrootenv.PrepareKind || submission.Data.Job.ResourceType != "chroot_env" {
		t.Fatalf("prepare submission drift: %s", response.Body.String())
	}
	// A second unresolved job is refused with a conflict, not queued twice.
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/chroot-env/prepare", `{"action":"install"}`, writeHeaders(token, 914))
	assertAuthCode(t, response, 409, "prepare_active")
	_ = rootfs
}
