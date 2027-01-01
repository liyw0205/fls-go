//go:build linux || android

package chrootenv

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

// Manager owns one chroot runtime environment for this panel process.
type Manager struct {
	RootfsDir string
	ModuleDir string
	// StateDir holds the recorded-runtime list beside the rootfs (module
	// service.sh uses /data/linux for the rootfs at /data/linux/fls-go).
	StateDir string
	// BindDir is the panel data directory re-bound into the rootfs so task
	// scripts keep identical absolute paths inside the chroot.
	BindDir string

	// Test seams; zero values resolve through the live environment.
	lookPath      func(string) (string, error)
	mountInfoFile string
	probeTimeout  time.Duration
	readyTTL      time.Duration

	mu          sync.Mutex
	readyAt     time.Time
	readyOK     bool
	provisionMu sync.Mutex
}

// New builds a Manager from the environment exported by the module's
// service.sh plus the panel's own data directory. It returns nil when
// FLS_GO_CHROOT is not configured (every host other than the native module).
func New(dataDir string) *Manager {
	rootfs := cleanDir(os.Getenv(EnvRootfs))
	if rootfs == "" {
		return nil
	}
	module := cleanDir(os.Getenv(EnvModuleDir))
	// The bind is always requested so scripts keep identical absolute paths
	// inside the chroot; hosts without mount permissions degrade to a warning.
	return &Manager{RootfsDir: rootfs, ModuleDir: module, StateDir: filepath.Dir(rootfs), BindDir: cleanDir(dataDir), probeTimeout: 20 * time.Second, readyTTL: 15 * time.Second}
}

func (m *Manager) Configured() bool { return m != nil && m.RootfsDir != "" }

func (m *Manager) look(name string) (string, error) {
	if m.lookPath != nil {
		return m.lookPath(name)
	}
	return exec.LookPath(name)
}

func (m *Manager) mountInfo() string {
	if m.mountInfoFile != "" {
		return m.mountInfoFile
	}
	return "/proc/mounts"
}

func (m *Manager) chrootBinary() (string, error) { return m.look("chroot") }

func (m *Manager) moduleInfo() (ModuleInfo, bool) {
	if m.ModuleDir == "" {
		return ModuleInfo{}, false
	}
	data, err := os.ReadFile(filepath.Join(m.ModuleDir, ModuleManifest))
	if err != nil || len(data) > 64<<10 {
		return ModuleInfo{}, false
	}
	var raw struct {
		SHA256       string `json:"sha256"`
		Size         int64  `json:"size"`
		Release      string `json:"release"`
		Architecture string `json:"architecture"`
	}
	if json.Unmarshal(data, &raw) != nil || !validSHA(raw.SHA256) || raw.Size <= 0 {
		return ModuleInfo{}, false
	}
	if raw.Architecture != "" && raw.Architecture != "aarch64" {
		return ModuleInfo{}, false
	}
	return ModuleInfo{SHA256: raw.SHA256, Size: raw.Size, Release: raw.Release, Architecture: "aarch64"}, true
}

func (m *Manager) readState() (State, bool) {
	data, err := os.ReadFile(filepath.Join(m.RootfsDir, StateFileName))
	if err != nil || len(data) > 64<<10 {
		return State{}, false
	}
	var state State
	if json.Unmarshal(data, &state) != nil {
		return State{}, false
	}
	return state, true
}

// sanity verifies the minimum files required to run commands inside the tree.
func (m *Manager) sanity() error {
	for _, name := range []string{"usr/bin/env", "bin/sh", "usr/bin/apt-get"} {
		if _, err := os.Stat(filepath.Join(m.RootfsDir, name)); err != nil {
			return fmt.Errorf("rootfs 缺少 %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(m.RootfsDir, "dev", "null")); err != nil {
		return errors.New("rootfs 缺少 /dev/null")
	}
	return nil
}

func (m *Manager) Status() Status {
	if !m.Configured() {
		return Status{Configured: false, State: StateAbsent}
	}
	status := Status{Configured: true, State: StateAbsent}
	info, moduleOK := m.moduleInfo()
	status.ModuleAvailable = moduleOK && m.hasModuleArchive()
	if moduleOK {
		status.ModuleSHA256, status.ModuleRelease = info.SHA256, info.Release
	}
	state, stateOK := m.readState()
	if !stateOK {
		if dirExists(m.RootfsDir) {
			// A tree without a marker is treated as broken until it is rebuilt.
			status.State = StateBroken
			status.Error = "rootfs 目录存在但缺少校验标记，无法确认摘要，需在面板中重建"
		}
		return status
	}
	status.Release, status.SHA256, status.PreparedAt = state.Release, state.SHA256, state.PreparedAt
	switch state.State {
	case StateReady:
		if err := m.sanity(); err != nil {
			status.State, status.Error = StateBroken, err.Error()
			return status
		}
		status.Ready = true
		status.State = StateReady
		if moduleOK && info.SHA256 != state.SHA256 {
			status.NeedsRebuild = true
		}
	case StateStale, StateBroken:
		status.State = state.State
		status.Error = state.Error
	default:
		status.State = StateBroken
	}
	return status
}

func (m *Manager) hasModuleArchive() bool {
	if m.ModuleDir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(m.ModuleDir, ModuleArchive))
	return err == nil && info.Mode().IsRegular()
}

func (m *Manager) moduleAvailable() bool {
	_, ok := m.moduleInfo()
	return ok && m.hasModuleArchive()
}

// Active reports whether commands should currently be routed through chroot.
// The result is cached briefly because the runner queries it per build.
func (m *Manager) Active() bool {
	if !m.Configured() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Since(m.readyAt) < m.readyTTL && m.readyOK {
		return true
	}
	status := m.Status()
	m.readyAt, m.readyOK = time.Now(), status.Ready
	return status.Ready
}

func (m *Manager) Invalidate() {
	m.mu.Lock()
	m.readyAt = time.Time{}
	m.readyOK = false
	m.mu.Unlock()
}

// WrapCommand prefixes args with chroot execution inside the rootfs. The
// fixed shell preamble only consumes positional values; no caller text is
// interpolated into the script body.
func (m *Manager) WrapCommand(cwd string, args ...string) ([]string, error) {
	return m.WrapCommandEnv(cwd, nil, args...)
}

// chrootForwardName keeps ordinary task variables while excluding the
// wrapper-owned base variables and the host toolchain (Termux/Android dynamic
// loader and panel-only configuration) that must not decide how guest
// binaries start.
var chrootForwardName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func chrootForwardAllowed(name string) bool {
	switch name {
	case "PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "DEBIAN_FRONTEND", "FLS_CHROOT_CWD":
		return false
	}
	for _, prefix := range []string{"LD_", "PROOT_", "FLS_GO_"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// WrapCommandEnv wraps a command inside the rootfs and forwards caller
// environment entries into the otherwise fixed minimal guest environment.
// The wrapper-owned base variables always keep their fixed values so host
// paths never leak into the guest; dynamic-loader and panel-only variables are
// dropped because they belong to the host process, not to the guest.
//
// Forwarded values are expanded by the wrapper shell from the inherited
// environment rather than placed on the process command line, so secrets never
// appear in argv.
func (m *Manager) WrapCommandEnv(cwd string, env []string, args ...string) ([]string, error) {
	if !m.Active() {
		return nil, ErrNotConfigured
	}
	bin, err := m.chrootBinary()
	if err != nil {
		return nil, fmt.Errorf("当前 Android 系统没有提供 chroot 命令: %w", err)
	}
	if len(args) == 0 {
		return nil, errors.New("包裹命令缺少可执行参数")
	}
	cwd = cleanDir(cwd)
	script := `exec /usr/bin/env -i PATH=` + StandardPath + ` HOME=/root TMPDIR=/tmp LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive FLS_CHROOT_CWD="$FLS_CHROOT_CWD"`
	seen := map[string]bool{}
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || !chrootForwardName.MatchString(name) || !chrootForwardAllowed(name) || strings.ContainsAny(value, "\x00") || seen[name] {
			continue
		}
		seen[name] = true
		script += ` ` + name + `="$` + name + `"`
	}
	script += ` /bin/sh -c 'cd "${FLS_CHROOT_CWD:-/}" 2>/dev/null || true; exec "$@"' fls-go-chroot "$@"`
	wrapped := []string{bin, m.RootfsDir, "/usr/bin/env", "FLS_CHROOT_CWD=" + cwd, "/bin/sh", "-c", script, "fls-go-chroot"}
	return append(wrapped, args...), nil
}

// lookPathIn resolves a command inside the chroot and returns the absolute
// in-rootfs path so callers can wrap it again for execution.
func (m *Manager) lookPathIn(ctx context.Context, name string) (string, error) {
	if !namePattern.MatchString(name) && !(strings.HasPrefix(name, "/") && !strings.ContainsAny(name, "\x00\r\n:")) {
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

// LookPathIn resolves an interpreter candidate inside the chroot environment.
func (m *Manager) LookPathIn(name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return m.lookPathIn(ctx, name)
}

// Run executes argv inside the chroot and returns combined output.
func (m *Manager) Run(ctx context.Context, cwd string, args ...string) ([]byte, error) {
	wrapped, err := m.WrapCommand(cwd, args...)
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, wrapped[0], wrapped[1:]...).CombinedOutput()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (m *Manager) writeState(state State) error {
	state.FormatVersion = 1
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	target := filepath.Join(m.RootfsDir, StateFileName)
	temporary := target + ".tmp"
	if err := os.WriteFile(temporary, data, 0600); err != nil {
		return err
	}
	return os.Rename(temporary, target)
}

func (m *Manager) runtimesFile() string { return filepath.Join(m.StateDir, RuntimesFileName) }

// RecordRuntime remembers an interpreter installed inside the chroot so a
// rebuild after a module upgrade can offer to reinstall the same set.
func (m *Manager) RecordRuntime(name string) error {
	if !namePattern.MatchString(name) {
		return errors.New("无效的运行环境程序名")
	}
	names := m.RecordedRuntimes()
	for _, existing := range names {
		if existing == name {
			return nil
		}
	}
	names = append(names, name)
	data, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return os.WriteFile(m.runtimesFile(), data, 0600)
}

func (m *Manager) RecordedRuntimes() []string {
	data, err := os.ReadFile(m.runtimesFile())
	if err != nil || len(data) > 64<<10 {
		return nil
	}
	var names []string
	if json.Unmarshal(data, &names) != nil {
		return nil
	}
	filtered := names[:0]
	for _, name := range names {
		if namePattern.MatchString(name) {
			filtered = append(filtered, name)
		}
	}
	return filtered
}

// EnsureMounts re-attaches the bind entries the module's service.sh creates
// after boot. Failures are returned as warnings: basic interpreters still run
// without /proc; the panel simply reports what could not be mounted.
func (m *Manager) EnsureMounts() []string {
	if !m.Active() {
		return nil
	}
	mountBin, err := m.look("mount")
	if err != nil {
		return []string{"找不到 mount 命令，未能补挂载"}
	}
	procMounts, err := os.ReadFile(m.mountInfo())
	if err != nil {
		procMounts = nil
	}
	mounted := func(target string) bool {
		for _, line := range strings.Split(string(procMounts), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[1] == target {
				return true
			}
		}
		return false
	}
	var warnings []string
	attempt := func(args ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, mountBin, args...).CombinedOutput(); err != nil {
			warnings = append(warnings, fmt.Sprintf("mount %s 失败: %s", strings.Join(args, " "), firstLine(string(output))))
		}
	}
	if m.BindDir != "" {
		dataTarget := filepath.Join(m.RootfsDir, m.BindDir)
		if err := os.MkdirAll(dataTarget, 0700); err != nil {
			warnings = append(warnings, "无法在 rootfs 内创建数据挂载点")
		} else if !mounted(dataTarget) {
			attempt("--bind", m.BindDir, dataTarget)
		}
	}
	for _, entry := range [][2]string{{"proc", "proc"}, {"sysfs", "sys"}} {
		target := filepath.Join(m.RootfsDir, entry[1])
		if err := os.MkdirAll(target, 0755); err != nil {
			continue
		}
		if !mounted(target) {
			attempt("-t", entry[0], entry[0], target)
		}
	}
	return warnings
}

func firstLine(value string) string {
	for _, line := range strings.Split(value, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if len(line) > 200 {
				line = line[:200]
			}
			return line
		}
	}
	return "无输出"
}

// Prepare provisions the rootfs from the module-bundled locked archive.
// action install provisions when absent; rebuild replaces a ready tree that
// is stale or whose integrity is in doubt.
// UnmanagePython clears the Debian PEP 668 marker whenever it appears, so
// panel pip jobs keep working after python3 (re)installation inside the rootfs.
func (m *Manager) UnmanagePython() {
	if !m.Configured() {
		return
	}
	entries, err := os.ReadDir(filepath.Join(m.RootfsDir, "usr", "lib"))
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "python3.") {
			continue
		}
		marker := filepath.Join(m.RootfsDir, "usr", "lib", entry.Name(), "EXTERNALLY-MANAGED")
		if _, err := os.Stat(marker); err == nil {
			_ = os.Remove(marker)
		}
	}
}

func (m *Manager) Prepare(ctx context.Context, action string, logf func(string)) error {
	if logf == nil {
		logf = func(string) {}
	}
	if !m.Configured() {
		return ErrNotConfigured
	}
	if action != "install" && action != "rebuild" {
		return errors.New("运行环境操作只支持 install 或 rebuild")
	}
	if !m.provisionMu.TryLock() {
		return ErrBusy
	}
	defer m.provisionMu.Unlock()
	info, ok := m.moduleInfo()
	if !ok || !m.hasModuleArchive() {
		return ErrModuleMissing
	}
	status := m.Status()
	if status.Ready && status.SHA256 == info.SHA256 && action == "install" {
		logf("运行环境已是当前锁定版本，跳过解包；将补全挂载。")
		for _, warning := range m.EnsureMounts() {
			logf(warning)
		}
		m.Invalidate()
		return nil
	}
	// "rebuild" always re-verifies and re-extracts the module archive: it is
	// the repair path for a damaged tree, so a tampered payload must fail the
	// digest check here rather than being skipped as already-current.
	recorded := m.RecordedRuntimes()
	logf("校验随包 rootfs（目标 sha256 " + info.SHA256[:12] + "…）…")
	archive := filepath.Join(m.ModuleDir, ModuleArchive)
	if err := verifyArchiveDigest(ctx, archive, info); err != nil {
		return err
	}
	logf("摘要一致，开始解包（约 120 MB，耗时一到三分钟）…")
	staging := m.RootfsDir + ".provision"
	_ = os.RemoveAll(staging)
	if err := m.extract(ctx, archive, staging, logf); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	if err := m.fixup(staging); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	if err := m.verifyStaged(staging); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	backup := m.RootfsDir + ".old"
	_ = os.RemoveAll(backup)
	if dirExists(m.RootfsDir) {
		if err := os.Rename(m.RootfsDir, backup); err != nil {
			_ = os.RemoveAll(staging)
			return fmt.Errorf("无法移出旧 rootfs: %w", err)
		}
	}
	if err := os.Rename(staging, m.RootfsDir); err != nil {
		if dirExists(backup) && !dirExists(m.RootfsDir) {
			_ = os.Rename(backup, m.RootfsDir)
		}
		_ = os.RemoveAll(staging)
		return fmt.Errorf("无法启用新 rootfs: %w", err)
	}
	state := State{State: StateReady, SHA256: info.SHA256, Release: info.Release, Size: info.Size, PreparedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := m.writeState(state); err != nil {
		return fmt.Errorf("rootfs 已解包但状态写入失败: %w", err)
	}
	_ = os.RemoveAll(backup)
	m.Invalidate()
	logf("rootfs 就绪，检查挂载…")
	for _, warning := range m.EnsureMounts() {
		logf(warning)
	}
	if action == "rebuild" && len(recorded) > 0 {
		m.reinstallRecorded(ctx, recorded, logf)
	}
	return nil
}

func verifyArchiveDigest(ctx context.Context, path string, info ModuleInfo) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if actual, err := file.Stat(); err == nil && actual.Size() != info.Size {
		return fmt.Errorf("rootfs 归档大小 %d 与锁定的 %d 不一致", actual.Size(), info.Size)
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, io.LimitReader(&interruptReader{ctx, file}, info.Size+1)); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != info.SHA256 {
		return errors.New("rootfs 归档 sha256 与发布锁不一致，拒绝解包")
	}
	return nil
}

type interruptReader struct {
	ctx context.Context
	io.Reader
}

func (r *interruptReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(data)
}

const (
	maxExpandedRootfs = int64(1) << 30
	maxRootfsEntries  = 1 << 20
)

// extract unpacks the verified layer with strict path checks.
func (m *Manager) extract(ctx context.Context, archive, staging string, logf func(string)) error {
	if err := os.MkdirAll(staging, 0700); err != nil {
		return err
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	reader, err := gzip.NewReader(&interruptReader{ctx, file})
	if err != nil {
		return err
	}
	defer reader.Close()
	tarReader := tar.NewReader(reader)
	var expanded int64
	entries := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("rootfs 归档损坏: %w", err)
		}
		entries++
		if entries > maxRootfsEntries {
			return errors.New("rootfs 归档条目数超限")
		}
		name := filepath.Clean("/" + header.Name)
		if name == "/" {
			continue
		}
		target := filepath.Join(staging, strings.TrimPrefix(name, "/"))
		mode := os.FileMode(header.Mode & 0o777)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, mode.Perm()|0o200); err != nil {
				return err
			}
		case tar.TypeReg:
			if header.Size < 0 || expanded+header.Size > maxExpandedRootfs {
				return errors.New("rootfs 展开超过大小上限")
			}
			expanded += header.Size
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
			if err != nil {
				return err
			}
			written, copyErr := io.Copy(output, &interruptReader{ctx, io.LimitReader(tarReader, header.Size+1)})
			closeErr := output.Close()
			if copyErr != nil {
				return copyErr
			}
			if written != header.Size || closeErr != nil {
				return errors.New("rootfs 文件写入不完整: " + header.Name)
			}
		case tar.TypeSymlink:
			// Links only ever resolve inside the chroot, so both the Debian
			// relative style and absolute targets stay contained by chroot(2).
			link := header.Linkname
			if link == "" || len(link) > 4095 || strings.ContainsAny(link, "\x00\r\n") {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil && !errors.Is(err, os.ErrExist) {
				// Android filesystems reject some symlink kinds; skipping keeps
				// provisioning resilient because apt repairs alternatives.
				continue
			}
		case tar.TypeLink:
			source := filepath.Join(staging, strings.TrimPrefix(filepath.Clean("/"+header.Linkname), "/"))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Link(source, target); err != nil && !errors.Is(err, os.ErrExist) {
				continue
			}
		default:
			// Device, fifo and character entries are recreated by fixup.
		}
	}
}

// fixup creates the device nodes and directories a Debian chroot needs and
// ensures a usable resolv.conf.
func (m *Manager) fixup(root string) error {
	dev := filepath.Join(root, "dev")
	if err := os.MkdirAll(dev, 0755); err != nil {
		return err
	}
	for _, node := range []struct {
		name         string
		major, minor uint32
	}{
		{"null", 1, 3}, {"zero", 1, 5}, {"random", 1, 8}, {"urandom", 1, 9},
	} {
		path := filepath.Join(dev, node.name)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		if err := syscall.Mknod(path, syscall.S_IFCHR|0o666, int(node.major<<8|node.minor)); err != nil {
			// Fall back to a plain file: apt tolerates non-fatal /dev/null.
			if file, createErr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o666); createErr != nil {
				return fmt.Errorf("无法创建 rootfs 设备节点 %s: %w", node.name, err)
			} else {
				file.Close()
				// umask must not shrink the world-readable device stand-in.
				_ = os.Chmod(path, 0o666)
			}
		}
	}
	for _, directory := range []string{"proc", "sys", "run", "tmp", "var/tmp", "root", "home/root"} {
		mode := os.FileMode(0755)
		if directory == "tmp" || directory == "var/tmp" {
			mode = 0o1777
		}
		if err := os.MkdirAll(filepath.Join(root, directory), mode); err != nil {
			return err
		}
	}
	main := filepath.Join(root, "etc", "resolv.conf")
	if data, err := os.ReadFile(main); err != nil || !strings.Contains(string(data), "nameserver") {
		fallback := "# FLS Go chroot defaults\nnameserver 1.1.1.1\nnameserver 1.0.0.1\n"
		if err := os.WriteFile(main, []byte(fallback), 0644); err != nil {
			return err
		}
	}
	// Debian marks its system Python externally managed (PEP 668), which
	// makes the panel's pip jobs fail. The rootfs is a private container
	// owned by this feature, so lift the marker and keep pip usable.
	managed := filepath.Join(root, "usr", "lib")
	if entries, err := os.ReadDir(managed); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "python3.") {
				_ = os.Remove(filepath.Join(managed, entry.Name(), "EXTERNALLY-MANAGED"))
			}
		}
	}
	return nil
}

// verifyStaged checks the tree is runnable before it is swapped into place.
func (m *Manager) verifyStaged(staging string) error {
	for _, name := range []string{"usr/bin/env", "bin/sh", "usr/bin/apt-get", "etc/debian_version"} {
		if _, err := os.Stat(filepath.Join(staging, name)); err != nil {
			return fmt.Errorf("解包后的 rootfs 缺少 %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(staging, "dev", "null")); err != nil {
		return errors.New("解包后的 rootfs 缺少 /dev/null")
	}
	return nil
}

// reinstallRecorded restores interpreters the panel previously installed.
func (m *Manager) reinstallRecorded(ctx context.Context, names []string, logf func(string)) {
	for _, name := range names {
		if err := m.InstallRuntime(ctx, name, logf); err != nil {
			logf(fmt.Sprintf("重装解释器 %s 未完成：%s（可在运行环境页再次点击安装）", name, firstLine(err.Error())))
		}
	}
}

// InstallRuntime runs the locked apt route inside the chroot for one runtime.
func (m *Manager) InstallRuntime(ctx context.Context, name string, logf func(string)) error {
	if logf == nil {
		logf = func(string) {}
	}
	if !m.Active() {
		return ErrNotConfigured
	}
	if name == "typescript" {
		output, err := m.Run(ctx, "/", "/usr/bin/env", "npm", "install", "-g", "tsx", "ts-node", "typescript")
		if err != nil {
			return fmt.Errorf("%w: %s", err, firstLine(string(output)))
		}
		return nil
	}
	packages, ok := packagesForRuntime(name)
	if !ok {
		return fmt.Errorf("没有内置 %s 的 chroot 安装包映射", name)
	}
	argv := append([]string{"/usr/bin/apt-get", "install", "-y"}, strings.Fields(packages)...)
	inner := append([]string{"/usr/bin/sh", "-c", `apt=$1; shift; "$apt" update >/dev/null 2>&1; exec "$apt" "$@"`, "fls"}, argv...)
	output, err := m.Run(ctx, "/", inner...)
	if err != nil {
		return fmt.Errorf("%w: %s", err, firstLine(string(output)))
	}
	return m.RecordRuntime(name)
}

// PrepareHandler runs as a panel job so long provisioning stays observable.
func (m *Manager) PrepareHandler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	var input struct {
		Action string `json:"action"`
	}
	if job.Kind != PrepareKind || json.Unmarshal(job.Input, &input) != nil {
		return failedChange("invalid_input", "运行环境作业参数无效"), nil
	}
	if input.Action != "install" && input.Action != "rebuild" {
		return failedChange("invalid_input", "运行环境作业动作必须是 install 或 rebuild"), nil
	}
	report := func(payload map[string]any) {
		if data, err := json.Marshal(payload); err == nil {
			_ = progress(data)
		}
	}
	var lines []string
	logf := func(line string) {
		lines = append(lines, line)
		if len(lines) > 50 {
			lines = lines[len(lines)-50:]
		}
		report(map[string]any{"phase": "provisioning", "message": lines[len(lines)-1]})
	}
	report(map[string]any{"phase": "preparing"})
	if err := m.Prepare(ctx, input.Action, logf); err != nil {
		code := "prepare_failed"
		switch {
		case errors.Is(err, ErrModuleMissing):
			code = "module_rootfs_missing"
		case errors.Is(err, ErrNotConfigured):
			code = "not_configured"
		case errors.Is(err, ErrBusy):
			code = "prepare_busy"
		}
		return failedChange(code, err.Error()), nil
	}
	m.Invalidate()
	report(map[string]any{"phase": "complete"})
	status := m.Status()
	result, _ := json.Marshal(status)
	return operations.Change{State: "succeeded", Message: "Linux 运行环境已就绪", Result: result}, nil
}

func failedChange(code, message string) operations.Change {
	return operations.Change{State: "failed", Code: code, Message: message}
}

// SubmitPrepare enqueues a provisioning job. Admission rejects a missing
// module payload early so the panel never queues an impossible install.
func (m *Manager) SubmitPrepare(ctx context.Context, queue *jobs.Service, request operations.Request, action string) (jobs.Submission, error) {
	if !m.Configured() {
		return jobs.Submission{}, ErrNotConfigured
	}
	if action != "install" && action != "rebuild" {
		return jobs.Submission{}, fmt.Errorf("运行环境操作只支持 install 或 rebuild: %w", operations.ErrInvalid)
	}
	options, err := json.Marshal(map[string]string{"action": action})
	if err != nil {
		return jobs.Submission{}, err
	}
	resourceID := "linux-runtime"
	request.Intent = operations.Intent{Kind: PrepareKind, ResourceType: "chroot_env", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		if !m.moduleAvailable() {
			return nil, nil, ErrModuleMissing
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE kind=? AND status IN ('queued','running','unknown'))`, PrepareKind).Scan(&active); err != nil {
			return nil, nil, err
		}
		if active {
			return nil, nil, ErrBusy
		}
		return options, &resourceID, nil
	})
}

// Reconcile resolves an unknown prepare job after a panel restart using the
// persisted marker: a ready environment means the provisioning landed.
func (m *Manager) Reconcile(ctx context.Context, _ *sql.Tx, job jobs.Job, action string) (operations.Change, error) {
	if action != "confirm_applied" && action != "confirm_not_applied" {
		return operations.Change{}, operations.ErrInvalid
	}
	status := m.Status()
	if action == "confirm_applied" {
		if !status.Ready {
			return operations.Change{}, operations.ErrTransition
		}
		result, _ := json.Marshal(status)
		return operations.Change{State: "succeeded", Code: "prepare_confirmed_applied", Message: "Linux 运行环境已确认就绪", Result: result}, nil
	}
	return operations.Change{State: "failed", Code: "prepare_confirmed_not_applied", Message: "已确认该次运行环境变更未生效"}, nil
}
