//go:build linux || android

package prootruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"fls-go/internal/platform"
)

func runtimeSourceFixture(t *testing.T) string {
	t.Helper()
	architecture, ok := runtimeArchitecture()
	if !ok {
		t.Skip("unsupported host architecture")
	}
	source := filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{
		"bin", "libexec/proot", "lib", "rootfs/usr/bin", "rootfs/etc/ssl/certs", "rootfs/usr/lib/ssl",
	} {
		if err := os.MkdirAll(filepath.Join(source, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bin/proot", "libexec/proot/loader", "rootfs/usr/bin/env"} {
		if err := os.WriteFile(filepath.Join(source, name), binary, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"lib/libandroid-shmem.so", "lib/libtalloc.so.2.5.0"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("fixture library"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"libtalloc.so", "libtalloc.so.2"} {
		if err := os.Symlink("libtalloc.so.2.5.0", filepath.Join(source, "lib", name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "rootfs/etc/ssl/certs/ca-certificates.crt"), bytes.Repeat([]byte("certificate fixture\n"), 128), 0644); err != nil {
		t.Fatal(err)
	}
	for path, target := range map[string]string{
		"rootfs/etc/ssl/cert.pem":     "certs/ca-certificates.crt",
		"rootfs/usr/lib/ssl/cert.pem": "/etc/ssl/certs/ca-certificates.crt",
		"rootfs/usr/lib/ssl/certs":    "/etc/ssl/certs",
	} {
		if err := os.Symlink(target, filepath.Join(source, path)); err != nil {
			t.Fatal(err)
		}
	}
	manifest := runtimeManifest{FormatVersion: 2, Architecture: architecture, Sources: json.RawMessage(`{"fixture":{"sha256":"locked-input"}}`)}
	manifest.Layout.Rootfs = "rootfs"
	manifest.Layout.Proot = "bin/proot"
	manifest.Layout.Loader = "libexec/proot/loader"
	manifest.Layout.Libraries = []string{"lib/libandroid-shmem.so", "lib/libtalloc.so", "lib/libtalloc.so.2", "lib/libtalloc.so.2.5.0"}
	manifest.Layout.CABundle = "rootfs/etc/ssl/certs/ca-certificates.crt"
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return source
}

func runtimeRootFixture(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "rt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	return root
}

func TestInstallRuntimePreservesDataAndRefusesReplacement(t *testing.T) {
	root := runtimeRootFixture(t)
	dataDir := filepath.Join(root, "data-root")
	if err := privateDirectory(dataDir); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dataDir, "retain")
	if err := os.WriteFile(sentinel, []byte("existing data"), 0600); err != nil {
		t.Fatal(err)
	}

	result, err := InstallRuntime(root, runtimeSourceFixture(t))
	if err != nil || result.State != "installed" || result.RuntimeDir != filepath.Join(root, "runtime") {
		t.Fatal(result, err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "existing data" {
		t.Fatal("runtime installation changed retained data", string(data), err)
	}
	program := filepath.Join(result.RuntimeDir, "bin", "proot")
	if err := os.WriteFile(program, []byte("existing edit"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallRuntime(root, runtimeSourceFixture(t)); err == nil {
		t.Fatal("runtime installation replaced an existing runtime")
	}
	if data, err := os.ReadFile(program); err != nil || string(data) != "existing edit" {
		t.Fatal("existing runtime was overwritten", string(data), err)
	}
}

func TestInstallRuntimeRejectsActiveSupervisor(t *testing.T) {
	root := runtimeRootFixture(t)
	control := filepath.Join(root, "control")
	if err := privateDirectory(control); err != nil {
		t.Fatal(err)
	}
	lock, err := platform.AcquireLock(filepath.Join(control, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := InstallRuntime(root, runtimeSourceFixture(t)); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("runtime installation ignored active supervisor ownership", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy installation published a runtime", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "programs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy installation changed the program directory", err)
	}
}

func TestInstallRuntimeRejectsEscapingRootfsLinkAndCleansStage(t *testing.T) {
	root := runtimeRootFixture(t)
	source := runtimeSourceFixture(t)
	if err := os.Symlink("../../../../outside", filepath.Join(source, "rootfs", "usr", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallRuntime(root, source); err == nil {
		t.Fatal("runtime installation accepted a rootfs symlink escape")
	}
	if stages, err := filepath.Glob(filepath.Join(root, ".runtime-*")); err != nil || len(stages) != 0 {
		t.Fatal("failed installation left a staging tree", stages, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed installation published a runtime", err)
	}
}
