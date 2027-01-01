package chrootenv

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

// buildLayer creates a minimal runnable-looking Debian tree archive plus the
// module-side rootfs.json manifest and returns their paths inside the module.
func buildLayer(t *testing.T, moduleDir, release string) (digest string, size int64) {
	t.Helper()
	archive := moduleDir + "/rootfs.tar.gz"
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	writer := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(writer)
	entries := []struct {
		name string
		mode int64
		dir  bool
		body string
	}{
		{name: "./usr", dir: true, mode: 0o755},
		{name: "./usr/bin", dir: true, mode: 0o755},
		{name: "./usr/bin/env", mode: 0o755, body: "#!/bin/sh\nexit 0\n"},
		{name: "./usr/bin/apt-get", mode: 0o755, body: "#!/bin/sh\necho apt-fixture\n"},
		{name: "./bin", dir: true, mode: 0o755},
		{name: "./bin/sh", mode: 0o755, body: "#!/bin/sh\nexit 0\n"},
		{name: "./etc", dir: true, mode: 0o755},
		{name: "./etc/debian_version", mode: 0o644, body: "13.0 " + release + "\n"},
	}
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: entry.mode, Size: int64(len(entry.body)), Format: tar.FormatGNU}
		if entry.dir {
			header.Typeflag = tar.TypeDir
			header.Size = 0
		} else {
			header.Typeflag = tar.TypeReg
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := tarWriter.Write([]byte(entry.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	digest = hex.EncodeToString(sum[:])
	size = int64(len(data))
	manifest, err := json.Marshal(map[string]any{"format_version": 1, "kind": "fls-go-module-rootfs", "archive": "rootfs.tar.gz",
		"architecture": "aarch64", "release": release, "sha256": digest, "size": size})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moduleDir+"/"+ModuleManifest, append(manifest, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	return digest, size
}

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dataDir := t.TempDir()
	rootfs := filepath.Join(dataDir, "rootfs")
	module := filepath.Join(dataDir, "module")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{RootfsDir: rootfs, ModuleDir: module, StateDir: dataDir, probeTimeout: 5e9, readyTTL: -1}
	// Never touch the live mount table or PATH binaries in unit tests.
	manager.lookPath = func(name string) (string, error) { return "", os.ErrNotExist }
	manager.mountInfoFile = filepath.Join(dataDir, "mounts")
	if err := os.WriteFile(manager.mountInfoFile, []byte("proc "+rootfs+"/proc proc rw 0 0\nsysfs "+rootfs+"/sys sysfs rw 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return manager, rootfs
}

func TestPrepareInstallProvisionsVerifiedRootfs(t *testing.T) {
	ctx := context.Background()
	manager, rootfs := newTestManager(t)
	digest, size := buildLayer(t, manager.ModuleDir, "trixie-slim")
	var log []string
	if err := manager.Prepare(ctx, "install", func(line string) { log = append(log, line) }); err != nil {
		t.Fatalf("prepare install: %v (%v)", err, log)
	}
	status := manager.Status()
	if status.State != StateReady || !status.Ready || status.SHA256 != digest {
		t.Fatalf("provisioned status drifted: %#v", status)
	}
	if status.NeedsRebuild {
		t.Fatal("fresh provisioning must not request a rebuild")
	}
	if _, err := os.Stat(filepath.Join(rootfs, "usr", "bin", "apt-get")); err != nil {
		t.Fatal("extracted tree missing apt-get", err)
	}
	if _, err := os.Stat(filepath.Join(rootfs, "dev", "null")); err != nil {
		t.Fatal("provisioning must create /dev/null", err)
	}
	resolv, err := os.ReadFile(filepath.Join(rootfs, "etc", "resolv.conf"))
	if err != nil || !strings.Contains(string(resolv), "nameserver") {
		t.Fatalf("resolv.conf unusable: %q %v", resolv, err)
	}
	// A second install with the same locked layer must not unpack again.
	first := status.PreparedAt
	if err := manager.Prepare(ctx, "install", func(line string) { log = append(log, line) }); err != nil {
		t.Fatal(err)
	}
	if again := manager.Status(); again.PreparedAt != first {
		t.Fatal("no-op install re-provisioned the rootfs")
	}
	// Recorded runtimes survive next to the rootfs, outside it.
	if err := manager.RecordRuntime("python"); err != nil || manager.RecordRuntime("python") != nil {
		t.Fatal(err)
	}
	if err := manager.RecordRuntime("node"); err != nil {
		t.Fatal(err)
	}
	if got := manager.RecordedRuntimes(); len(got) != 2 || got[0] != "python" || got[1] != "node" {
		t.Fatalf("recorded runtimes drifted: %v", got)
	}
	if size <= 0 {
		t.Fatal("fixture layer is empty")
	}
}

func TestPrepareRejectsUnverifiableArchives(t *testing.T) {
	ctx := context.Background()
	manager, rootfs := newTestManager(t)
	buildLayer(t, manager.ModuleDir, "trixie-slim")
	metadataPath := filepath.Join(manager.ModuleDir, ModuleManifest)
	raw, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if json.Unmarshal(raw, &manifest) != nil {
		t.Fatal("fixture manifest invalid")
	}
	manifest["sha256"] = strings.Repeat("0", 64)
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadataPath, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	var log []string
	if err := manager.Prepare(ctx, "install", func(line string) { log = append(log, line) }); err == nil {
		t.Fatal("prepare accepted a rootfs archive that fails the pinned digest")
	}
	if _, err := os.Stat(rootfs); !os.IsNotExist(err) {
		t.Fatal("failed preparation left a partial rootfs directory")
	}
}

func TestPrepareRebuildOnLockChangeAndKeepsOldTreeUntilSwap(t *testing.T) {
	ctx := context.Background()
	manager, rootfs := newTestManager(t)
	buildLayer(t, manager.ModuleDir, "trixie-slim")
	if err := manager.Prepare(ctx, "install", nil); err != nil {
		t.Fatal(err)
	}
	// An installed interpreter must remain visible to a rebuild plan.
	if err := manager.RecordRuntime("python"); err != nil {
		t.Fatal(err)
	}
	// Simulate a module update carrying a different locked layer.
	if err := os.Remove(filepath.Join(manager.ModuleDir, "rootfs.tar.gz")); err != nil {
		t.Fatal(err)
	}
	digest, _ := buildLayer(t, manager.ModuleDir, "trixie-slim-2")
	status := manager.Status()
	if !status.Ready || !status.NeedsRebuild || status.ModuleSHA256 != digest {
		t.Fatalf("stale rootfs must advertise a rebuild: %#v", status)
	}
	var log []string
	if err := manager.Prepare(ctx, "rebuild", func(line string) { log = append(log, line) }); err != nil {
		t.Fatalf("rebuild: %v (%v)", err, log)
	}
	rebuilt := manager.Status()
	if !rebuilt.Ready || rebuilt.SHA256 != digest || rebuilt.NeedsRebuild {
		t.Fatalf("rebuild did not adopt the new locked layer: %#v", rebuilt)
	}
	if _, err := os.Stat(filepath.Join(rootfs, "etc", "debian_version")); err != nil {
		t.Fatal("rebuilt tree is incomplete", err)
	}
	if got := manager.RecordedRuntimes(); len(got) != 1 || got[0] != "python" {
		t.Fatalf("rebuild lost the recorded runtime set: %v", got)
	}
}

func TestStatusBreaksOnTamperedMarkers(t *testing.T) {
	manager, rootfs := newTestManager(t)
	buildLayer(t, manager.ModuleDir, "trixie-slim")
	if err := manager.Prepare(context.Background(), "install", nil); err != nil {
		t.Fatal(err)
	}
	// A module update must never flash an archive that fails the pinned
	// digest: rebuild re-verifies and refuses, keeping the live tree intact.
	if err := os.WriteFile(filepath.Join(manager.ModuleDir, ModuleArchive), []byte("tampered payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.Prepare(context.Background(), "rebuild", nil); err == nil {
		t.Fatal("rebuild accepted a tampered module archive")
	}
	if _, err := os.Stat(filepath.Join(rootfs, "etc", "debian_version")); err != nil {
		t.Fatal("failed rebuild must not destroy the provisioned tree", err)
	}
	if status := manager.Status(); !status.Ready {
		t.Fatalf("environment must stay usable after a rejected rebuild: %#v", status)
	}
}

func TestStatusBreaksOnMissingMarkers(t *testing.T) {
	manager, rootfs := newTestManager(t)
	if err := os.MkdirAll(filepath.Join(rootfs, "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manager.writeState(State{State: StateReady, SHA256: strings.Repeat("a", 64), Release: "x"}); err != nil {
		t.Fatal(err)
	}
	if status := manager.Status(); status.State != StateBroken || status.Ready {
		t.Fatalf("ready marker without tree content must not pass: %#v", status)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "fls-chroot-state.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status := manager.Status(); status.State != StateBroken {
		t.Fatalf("corrupt marker must report broken: %#v", status)
	}
}

func TestWrapCommandShape(t *testing.T) {
	manager, rootfs := newTestManager(t)
	buildLayer(t, manager.ModuleDir, "trixie-slim")
	if err := manager.Prepare(context.Background(), "install", nil); err != nil {
		t.Fatal(err)
	}
	manager.lookPath = func(name string) (string, error) {
		if name == "chroot" {
			return "/system/bin/chroot", nil
		}
		return "", os.ErrNotExist
	}
	wrapped, err := manager.WrapCommand("/opt/scripts", "/usr/bin/python3", "task.py", "--x=1")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(wrapped, " ")
	for _, want := range []string{"/system/bin/chroot " + rootfs, "exec \"$@\"", "FLS_CHROOT_CWD=/opt/scripts", "/usr/bin/python3 task.py --x=1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("wrapped argv lost %q: %v", want, wrapped)
		}
	}
	if wrapped[len(wrapped)-1] != "--x=1" || wrapped[len(wrapped)-2] != "task.py" {
		t.Fatalf("wrapped argv must keep caller order: %v", wrapped)
	}
}

func TestPrepareHandlerAndReconcile(t *testing.T) {
	manager, _ := newTestManager(t)
	buildLayer(t, manager.ModuleDir, "trixie-slim")
	var seen []map[string]any
	progress := func(raw json.RawMessage) error {
		var value map[string]any
		if json.Unmarshal(raw, &value) != nil {
			t.Fatal("progress payload must be an object")
		}
		seen = append(seen, value)
		return nil
	}
	change, err := manager.PrepareHandler(context.Background(), jobs.Job{Kind: PrepareKind, Input: json.RawMessage(`{"action":"install"}`)}, progress)
	if err != nil || change.State != "succeeded" {
		t.Fatalf("prepare handler failed: %#v %v", change, err)
	}
	if !manager.Status().Ready {
		t.Fatal("handler success must leave a ready environment")
	}
	if len(seen) == 0 || seen[len(seen)-1]["phase"] != "complete" {
		t.Fatalf("progress stream incomplete: %v", seen)
	}
	change, _ = manager.PrepareHandler(context.Background(), jobs.Job{Kind: PrepareKind, Input: json.RawMessage(`{"action":"erase"}`)}, progress)
	if change.State != "failed" || change.Code != "invalid_input" {
		t.Fatalf("invalid action must fail closed: %#v", change)
	}
	// Reconcile an unknown job against the persisted marker.
	if _, err := manager.Reconcile(context.Background(), nil, jobs.Job{Kind: PrepareKind}, "confirm_not_applied"); err != nil {
		t.Fatal(err)
	}
	applied, err := manager.Reconcile(context.Background(), nil, jobs.Job{Kind: PrepareKind}, "confirm_applied")
	if err != nil || applied.State != "succeeded" {
		t.Fatalf("ready marker must confirm an applied provisioning: %#v %v", applied, err)
	}
	if _, err := manager.Reconcile(context.Background(), nil, jobs.Job{Kind: PrepareKind}, "confirm_applied"); err != nil {
		t.Fatal(err)
	}
	fresh, _ := newTestManager(t)
	if _, err := fresh.Reconcile(context.Background(), nil, jobs.Job{Kind: PrepareKind}, "confirm_applied"); !errors.Is(err, operations.ErrTransition) {
		t.Fatalf("reconcile must refuse when the environment is not ready: %v", err)
	}
}

func TestWrapCommandEnvForwardsOnlySafeGuestVariables(t *testing.T) {
	manager, rootfs := newTestManager(t)
	buildLayer(t, manager.ModuleDir, "trixie-slim")
	if err := manager.Prepare(context.Background(), "install", nil); err != nil {
		t.Fatal(err)
	}
	manager.lookPath = func(name string) (string, error) {
		if name == "chroot" {
			return "/system/bin/chroot", nil
		}
		return "", os.ErrNotExist
	}
	wrapped, err := manager.WrapCommandEnv("/opt/scripts", []string{
		"FLS_NOTIFY_URL=http://127.0.0.1:1/run-notify",
		"FLS_NOTIFY_TOKEN=super-secret-token",
		"MY_TASK_VAR=value with spaces",
		"PATH=/host/bin",
		"HOME=/host/home",
		"LD_PRELOAD=/host/lib.so",
		"FLS_GO_CHROOT=/host/rootfs",
		"BAD-NAME=skip",
		"=\x00skip",
	}, "/usr/bin/python3", "task.py")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(wrapped, " ")
	// Forwarded variable values never appear on the command line; only their
	// names are expanded by the wrapper shell from the inherited environment.
	for _, secret := range []string{"super-secret-token", "value with spaces", "/host/bin", "/host/home", "/host/lib.so", "/host/rootfs"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("forwarded value %q leaked into argv: %v", secret, wrapped)
		}
	}
	for _, name := range []string{"FLS_NOTIFY_URL", "FLS_NOTIFY_TOKEN", "MY_TASK_VAR"} {
		if !strings.Contains(joined, ` `+name+`="$`+name+`"`) {
			t.Fatalf("variable %s was not forwarded by name: %s", name, joined)
		}
	}
	for _, denied := range []string{` PATH="$PATH"`, ` HOME="$HOME"`, ` LD_PRELOAD="$LD_PRELOAD"`, ` FLS_GO_CHROOT="$FLS_GO_CHROOT"`, ` BAD-NAME=`} {
		if strings.Contains(joined, denied) {
			t.Fatalf("host or invalid variable was forwarded: %s", denied)
		}
	}
	if wrapped[len(wrapped)-2] != "/usr/bin/python3" || wrapped[len(wrapped)-1] != "task.py" {
		t.Fatalf("caller argv order changed: %v", wrapped)
	}
	if wrapped[0] != "/system/bin/chroot" || wrapped[1] != rootfs {
		t.Fatalf("chroot prefix changed: %v", wrapped)
	}
	// Without forwarded variables the wrapper keeps the fixed base environment.
	plain, err := manager.WrapCommandEnv("/opt/scripts", nil, "/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	plainJoined := strings.Join(plain, " ")
	if !strings.Contains(plainJoined, "PATH="+StandardPath) || !strings.Contains(plainJoined, "FLS_CHROOT_CWD=/opt/scripts") || strings.Contains(plainJoined, `PATH="$PATH"`) {
		t.Fatalf("base environment changed: %s", plainJoined)
	}
}
