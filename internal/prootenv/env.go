// Package prootenv routes interpreter detection, installation and task
// commands through an installed proot container (the runtime-vN archives),
// mirroring how internal/chrootenv serves the Magisk module. It satisfies the
// narrow interfaces internal/dependencies and internal/runner expect from a
// chroot-like provider.
package prootenv

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var ErrNotConfigured = errors.New("proot container is not configured")

// StandardPath is the guest PATH; keep it aligned with the panel's proot launch.
const StandardPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

type Manager struct {
	Root string
	// GuestBinds are extra host:guest bind pairs, e.g. the panel scripts
	// directory so task commands can read their files inside the container.
	GuestBinds []string

	mu           sync.Mutex
	readyAt      time.Time
	readyOK      bool
	probeTimeout time.Duration
}

// New builds a manager for a proot root laid out by fls-go proot
// install-runtime (runtime/bin/proot, runtime/rootfs, ...).
func New(root string) *Manager {
	return &Manager{Root: filepath.Clean(root), probeTimeout: 20 * time.Second}
}

func (m *Manager) runtimeDir() string { return filepath.Join(m.Root, "runtime") }

func (m *Manager) binary() string { return filepath.Join(m.runtimeDir(), "bin", "proot") }

// Configured only checks the on-disk layout; Active verifies execution.
func (m *Manager) Configured() bool {
	if m == nil || m.Root == "" {
		return false
	}
	info, err := os.Lstat(m.binary())
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return false
	}
	rootfs := filepath.Join(m.runtimeDir(), "rootfs")
	if info, err := os.Lstat(filepath.Join(rootfs, "usr", "bin", "env")); err != nil || !info.Mode().IsRegular() {
		return false
	}
	if _, err := os.Lstat(filepath.Join(m.runtimeDir(), "manifest.json")); err != nil {
		return false
	}
	return true
}

// Active caches a cheap guest probe (true exit) for one minute.
func (m *Manager) Active() bool {
	if !m.Configured() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Since(m.readyAt) < time.Minute && m.readyOK {
		return true
	}
	wrapped, err := m.wrapCommand("/")
	if err != nil {
		m.readyAt, m.readyOK = time.Time{}, false
		return false
	}
	wrapped = append(wrapped, "/bin/true")
	ctx, cancel := context.WithTimeout(context.Background(), m.probeTimeout)
	defer cancel()
	err = exec.CommandContext(ctx, wrapped[0], wrapped[1:]...).Run()
	m.readyAt, m.readyOK = time.Now(), err == nil
	return m.readyOK
}

func (m *Manager) Invalidate() {
	m.mu.Lock()
	m.readyAt, m.readyOK = time.Time{}, false
	m.mu.Unlock()
}

func cleanDir(value string) string {
	if value == "" {
		return "/"
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	return filepath.Clean(value)
}

// WrapCommand prefixes args with a proot guest execution. The fixed shell
// preamble only consumes positional values; no caller text is interpolated.
// Guest env is injected through `env` because the proot binary needs loader
// and library paths in the host environment of its own process.
func (m *Manager) WrapCommand(cwd string, args ...string) ([]string, error) {
	if !m.Active() {
		return nil, ErrNotConfigured
	}
	return m.wrapCommand(cwd, args...)
}

func (m *Manager) wrapCommand(cwd string, args ...string) ([]string, error) {
	if len(args) == 0 && cwd != "/" {
		return nil, errors.New("包裹命令缺少可执行参数")
	}
	runtimeDir := m.runtimeDir()
	rootfs := filepath.Join(runtimeDir, "rootfs")
	binds := []string{"-b", "/dev", "-b", "/proc", "-b", "/sys", "-b", m.Root + ":" + m.Root}
	for _, pair := range m.GuestBinds {
		binds = append(binds, "-b", pair)
	}
	wrapped := []string{
		"env",
		"PROOT_LOADER=" + filepath.Join(runtimeDir, "libexec", "proot", "loader"),
		"PROOT_TMP_DIR=" + filepath.Join(m.Root, "tmp"),
		"LD_LIBRARY_PATH=" + filepath.Join(runtimeDir, "lib"),
		"PATH=/system/bin:/system/xbin:/usr/bin:/bin",
		m.binary(), "--root-id", "--link2symlink", "-r", rootfs,
	}
	wrapped = append(wrapped, binds...)
	wrapped = append(wrapped, "-w", "/", "/usr/bin/env", "-i",
		"PATH="+StandardPath, "HOME=/root", "TMPDIR=/tmp", "LANG=C.UTF-8", "DEBIAN_FRONTEND=noninteractive",
		"FLS_PROOT_CWD="+cleanDir(cwd), "/bin/sh", "-c",
		`cd "${FLS_PROOT_CWD:-/}" 2>/dev/null || true; exec "$@"`, "fls-go-proot")
	return append(wrapped, args...), nil
}

// lookPathIn resolves a command inside the guest and returns its in-container
// absolute path so callers can wrap it again for execution.
func (m *Manager) lookPathIn(ctx context.Context, name string) (string, error) {
	if !validCandidate(name) {
		return "", errors.New("无效的运行环境命令名")
	}
	wrapped, err := m.WrapCommand("/", "/bin/sh", "-c", `command -v "$1"`, "fls", name)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()
	output, err := exec.CommandContext(runCtx, wrapped[0], wrapped[1:]...).Output()
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(output))
	if value == "" || !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "\x00\r\n") {
		return "", exec.ErrNotFound
	}
	return value, nil
}

func validCandidate(name string) bool {
	if strings.HasPrefix(name, "/") {
		return !strings.ContainsAny(name, "\x00\r\n:")
	}
	if name == "" || len(name) > 64 {
		return false
	}
	for _, character := range name {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '_' || character == '-' || character == '.') {
			return false
		}
	}
	return true
}

func (m *Manager) LookPathIn(name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return m.lookPathIn(ctx, name)
}

// Run executes argv inside the guest and returns combined output.
func (m *Manager) Run(ctx context.Context, cwd string, args ...string) ([]byte, error) {
	wrapped, err := m.WrapCommand(cwd, args...)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, wrapped[0], wrapped[1:]...)
	output, err := command.CombinedOutput()
	if err != nil {
		return output, err
	}
	return output, nil
}

// RecordRuntime remembers interpreter names installed into the container so
// the panel can show what the container itself provides.
func (m *Manager) RecordRuntime(name string) error {
	if !validCandidate(name) {
		return errors.New("无效的运行环境命令名")
	}
	path := filepath.Join(m.Root, "installed-runtimes.json")
	known := map[string]bool{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &known)
	}
	known[name] = true
	data, err := json.Marshal(known)
	if err != nil {
		return err
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}
