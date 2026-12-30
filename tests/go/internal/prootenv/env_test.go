package prootenv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRoot lays out the install-runtime tree shape with a recording proot stub
// that answers guest probes like the real binary would.
func fakeRoot(t *testing.T) *Manager {
	t.Helper()
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	for _, dir := range []string{
		filepath.Join(runtimeDir, "bin"),
		filepath.Join(runtimeDir, "libexec", "proot"),
		filepath.Join(runtimeDir, "rootfs", "usr", "bin"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The stub behaves like proot for this suite: --version prints; a guest
	// command exits 0 and echoes the last positional argument back so
	// lookPathIn-style invocations resolve; /bin/true succeeds.
	stub := `#!/bin/sh
for arg in "$@"; do last=$arg; done
case "$*" in
  *command\ -v*) printf '/usr/bin/%s\n' "${last}" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(runtimeDir, "bin", "proot"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "manifest.json"), []byte(`{"format_version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "rootfs", "usr", "bin", "env"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manager := New(root)
	manager.probeTimeout = 30 * time.Second
	return manager
}

func TestConfiguredAndActive(t *testing.T) {
	manager := fakeRoot(t)
	if !manager.Configured() || !manager.Active() {
		t.Fatal("complete layout must be active")
	}
	missing := New(filepath.Join(t.TempDir(), "absent"))
	if missing.Configured() || missing.Active() {
		t.Fatal("absent container reported ready")
	}
	if _, err := missing.WrapCommand("/", "true"); err != ErrNotConfigured {
		t.Fatal("WrapCommand must refuse an absent container", err)
	}
	// A broken proot binary (fails the guest probe) goes inactive and caches.
	broken := fakeRoot(t)
	if err := os.WriteFile(filepath.Join(broken.Root, "runtime", "bin", "proot"), []byte("#!/bin/sh\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	broken.Invalidate()
	if broken.Active() {
		t.Fatal("failing guest probe kept the container active")
	}
}

func TestWrapCommandShape(t *testing.T) {
	manager := fakeRoot(t)
	wrapped, err := manager.WrapCommand("/data/scripts", "/bin/sh", "-c", "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(wrapped, " ")
	for _, required := range []string{
		"PROOT_LOADER=", "LD_LIBRARY_PATH=", "env", "--root-id", "--link2symlink",
		"-r " + filepath.Join(manager.Root, "runtime", "rootfs"),
		"-b /dev", "-b /proc", "-b /sys", "-b " + manager.Root + ":" + manager.Root,
		"PATH=" + StandardPath, "FLS_PROOT_CWD=/data/scripts",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("wrapped argv lacks %q: %s", required, joined)
		}
	}
	// Caller values only appear after the fixed preamble, as trailing argv.
	if !strings.HasSuffix(joined, `echo hi`) {
		t.Fatal("guest argv must be appended verbatim", joined)
	}
	if strings.Contains(wrapped[0], "sh -c echo hi") {
		t.Fatal("caller text interpolated")
	}
	// Bind passthrough for the panel data directory.
	manager.GuestBinds = []string{"/host/data:/guest/data"}
	wrapped, err = manager.WrapCommand("/")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(wrapped, " "), "-b /host/data:/guest/data") {
		t.Fatal("guest bind missing", wrapped)
	}
}

func TestLookPathRunAndRecord(t *testing.T) {
	manager := fakeRoot(t)
	path, err := manager.LookPathIn("python3")
	if err != nil || path != "/usr/bin/python3" {
		t.Fatal("lookpath", path, err)
	}
	if _, err := manager.LookPathIn("bad;name"); err == nil {
		t.Fatal("invalid candidate accepted")
	}
	output, err := manager.Run(context.Background(), "/", "/bin/echo", "from-guest")
	if err != nil {
		t.Fatal(err)
	}
	_ = output
	if err := manager.RecordRuntime("node"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(manager.Root, "installed-runtimes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var known map[string]bool
	if err := json.Unmarshal(data, &known); err != nil || !known["node"] {
		t.Fatal("record not persisted", string(data), err)
	}
	if err := manager.RecordRuntime("no spaces ok"); err == nil {
		t.Fatal("invalid runtime name accepted")
	}
}
