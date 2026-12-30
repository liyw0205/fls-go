package dependencies

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fls-go/internal/chrootenv"
	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/prootenv"
	"fls-go/internal/runtimecap"
	"fls-go/internal/store"
)

const packageListLimit = 8 << 20

var (
	ErrInvalid                   = errors.New("invalid dependency request")
	ErrUnavailable               = errors.New("configured Python runtime is unavailable")
	ErrInstallActive             = errors.New("an operation for this dependency or runtime is unresolved")
	ErrRuntimeInstallUnavailable = errors.New("需要手动安装或配置")
)

type Service struct {
	db      *store.Store
	root    *os.Root
	logRoot *os.Root
	dataDir string
	mu      sync.Mutex
	pending map[string]*platform.ManagedProcess
	// chroot optionally routes runtime detection and installation through
	// the locked Linux environment shipped by the native Android module.
	chroot ChrootRuntime
}

// ChrootRuntime is the narrow view of internal/chrootenv.Manager that the
// dependency service needs; the concrete manager satisfies it.
type ChrootRuntime interface {
	Configured() bool
	Active() bool
	LookPathIn(name string) (string, error)
	WrapCommand(cwd string, args ...string) ([]string, error)
	Run(ctx context.Context, cwd string, args ...string) ([]byte, error)
	RecordRuntime(name string) error
}

// SetChroot wires the chroot runtime environment; nil keeps host behavior.
func (s *Service) SetChroot(manager *chrootenv.Manager) {
	if manager != nil {
		s.chroot = manager
	}
}

// SetProot routes dependency and interpreter work through an installed proot
// container instead (Termux without the Magisk module). The provider satisfies
// the same narrow interface; wiring a proot container never coexists with the
// module chroot because callers only reach this when no chroot exists.
func (s *Service) SetProot(manager prootProvider) {
	if manager != nil {
		s.chroot = manager
	}
}

type prootProvider interface {
	ChrootRuntime
}

// Environment names where interpreter detection, installation and task
// commands currently land: the module chroot, an active proot container, or
// the host. Only one provider is wired per instance.
func (s *Service) Environment() string {
	if s.chroot == nil {
		return "host"
	}
	if !s.chroot.Active() {
		return "host"
	}
	if _, ok := s.chroot.(*prootenv.Manager); ok {
		return "proot"
	}
	return "chroot"
}

// chrootActive reports whether runtime work should go into the rootfs.
func (s *Service) chrootActive() bool { return s.chroot != nil && s.chroot.Active() }

type Runtime struct {
	Name             string `json:"name"`
	Label            string `json:"label"`
	Status           string `json:"status"`
	Command          string `json:"command"`
	Version          string `json:"version"`
	Error            string `json:"error"`
	InstallSupported bool   `json:"install_supported"`
	ManualURL        string `json:"manual_url"`
	Reason           string `json:"reason"`
}

type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type PackagePage struct {
	Items    []Package `json:"items"`
	Query    string    `json:"query"`
	Page     int       `json:"page"`
	PageSize int       `json:"page_size"`
	Total    int       `json:"total"`
}

type InstallLog struct {
	JobID     string `json:"job_id"`
	Status    string `json:"status"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

type runnerSpec struct {
	name, label string
	versionArgs []string
	manualURL   string
	installKey  string
}

func New(database *store.Store, receipts *operations.Service, dataDir string) (*Service, error) {
	if database == nil || database.DB == nil || receipts == nil || strings.TrimSpace(dataDir) == "" {
		return nil, ErrInvalid
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, err
	}
	info, err := root.Lstat("log")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		root.Close()
		return nil, errors.Join(os.ErrInvalid, err)
	}
	logRoot, err := root.OpenRoot("log")
	if err != nil {
		root.Close()
		return nil, err
	}
	opened, err := logRoot.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		logRoot.Close()
		root.Close()
		return nil, errors.Join(os.ErrInvalid, err)
	}
	return &Service{db: database, root: root, logRoot: logRoot, dataDir: absolute, pending: make(map[string]*platform.ManagedProcess)}, nil
}

func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	// Retain the instance lock and roots until the original owned handles release.
	for {
		s.mu.Lock()
		var ids []string
		for id := range s.pending {
			ids = append(ids, id)
		}
		s.mu.Unlock()
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = s.releasePending(ctx, id)
			cancel()
		}
		time.Sleep(time.Second)
	}
	var errs []error
	if s.logRoot != nil {
		errs = append(errs, s.logRoot.Close())
	}
	if s.root != nil {
		errs = append(errs, s.root.Close())
	}
	return errors.Join(errs...)
}

func (s *Service) Runtimes(ctx context.Context) ([]Runtime, error) {
	specs := runtimeSpecs()
	results := make([]Runtime, len(specs))
	limit := make(chan struct{}, 4)
	var wait sync.WaitGroup
	for index, spec := range specs {
		wait.Add(1)
		go func(index int, spec runnerSpec) {
			defer wait.Done()
			select {
			case limit <- struct{}{}:
			case <-ctx.Done():
				results[index] = Runtime{Name: spec.name, Label: spec.label, Status: "error", Error: "检测已取消"}
				return
			}
			defer func() { <-limit }()
			results[index] = s.detectRuntime(ctx, spec)
		}(index, spec)
	}
	wait.Wait()
	return results, nil
}

func (s *Service) Packages(ctx context.Context, page, pageSize int, query string) (PackagePage, error) {
	if page < 1 || page > 1000000 || pageSize < 1 || pageSize > 100 || len(query) > 200 || hasControl(query) {
		return PackagePage{}, ErrInvalid
	}
	packages, err := s.installedPackages(ctx)
	if err != nil {
		return PackagePage{}, err
	}
	filtered := make([]Package, 0, len(packages))
	folded := strings.ToLower(query)
	for _, item := range packages {
		if folded == "" || strings.Contains(strings.ToLower(item.Name), folded) {
			filtered = append(filtered, item)
		}
	}
	total := len(filtered)
	pages := (total + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	return PackagePage{Items: filtered[start:end], Query: query, Page: page, PageSize: pageSize, Total: total}, nil
}

func (s *Service) installedPackages(ctx context.Context) ([]Package, error) {
	python, viaChroot, err := s.findPython()
	if err != nil {
		return nil, err
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := []string{python, "-m", "pip", "list", "--format=json", "--disable-pip-version-check"}
	var output []byte
	if viaChroot {
		output, err = s.chroot.Run(probe, "/", args...)
	} else {
		output, err = commandOutput(probe, packageListLimit, false, args...)
	}
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	var rows []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(output, &rows) != nil || rows == nil {
		return nil, ErrUnavailable
	}
	packages := make([]Package, 0, len(rows))
	for _, row := range rows {
		if !validPackageName(row.Name) || len(row.Version) > 200 || hasControl(row.Version) {
			continue
		}
		packages = append(packages, Package{Name: row.Name, Version: row.Version})
	}
	sort.Slice(packages, func(i, j int) bool { return strings.ToLower(packages[i].Name) < strings.ToLower(packages[j].Name) })
	return packages, nil
}

func findPython() (string, error) {
	path, err := runtimecap.LookPath("python")
	if err != nil {
		return "", ErrUnavailable
	}
	return path, nil
}

// findPython prefers the chroot interpreter once the Linux runtime is ready,
// so pip listing and package installs act on the same Python the tasks use.
func (s *Service) findPython() (string, bool, error) {
	if s.chrootActive() {
		for _, candidate := range []string{"python3", "python"} {
			if path, err := s.chroot.LookPathIn(candidate); err == nil && path != "" {
				return path, true, nil
			}
		}
		return "", false, ErrUnavailable
	}
	path, err := findPython()
	return path, false, err
}

func runtimeSpecs() []runnerSpec {
	specs := []runnerSpec{
		{name: "python", label: "Python", versionArgs: []string{"--version"}, manualURL: "https://www.python.org/downloads/", installKey: "python"},
		{name: "bash", label: "Bash", versionArgs: []string{"--version"}, manualURL: "https://www.gnu.org/software/bash/", installKey: "bash"},
		{name: "node", label: "Node.js", versionArgs: []string{"--version"}, manualURL: "https://nodejs.org/", installKey: "node"},
		{name: "typescript", label: "TypeScript", versionArgs: []string{"--version"}, manualURL: "https://www.npmjs.com/package/tsx", installKey: "typescript"},
		{name: "php", label: "PHP", versionArgs: []string{"--version"}, manualURL: "https://www.php.net/downloads.php", installKey: "php"},
		{name: "ruby", label: "Ruby", versionArgs: []string{"--version"}, manualURL: "https://www.ruby-lang.org/en/downloads/", installKey: "ruby"},
		{name: "perl", label: "Perl", versionArgs: []string{"-v"}, manualURL: "https://www.perl.org/get.html", installKey: "perl"},
		{name: "lua", label: "Lua", versionArgs: []string{"-v"}, manualURL: "https://www.lua.org/download.html", installKey: "lua"},
		{name: "java", label: "Java", versionArgs: []string{"-version"}, manualURL: "https://adoptium.net/temurin/releases/", installKey: "java"},
	}
	return specs
}

// lookupRuntime resolves an interpreter candidate, preferring the chroot
// Linux runtime when it is provisioned. The bool reports chroot resolution.
func (s *Service) lookupRuntime(name string) (string, bool, error) {
	if s.chrootActive() {
		for _, candidate := range runtimecap.Candidates(name, runtime.GOOS) {
			if path, err := s.chroot.LookPathIn(candidate); err == nil && path != "" {
				return path, true, nil
			}
		}
		return "", true, exec.ErrNotFound
	}
	path, err := runtimecap.LookPath(name)
	return path, false, err
}

func (s *Service) detectRuntime(ctx context.Context, spec runnerSpec) Runtime {
	result := Runtime{Name: spec.name, Label: spec.label, Status: "missing", ManualURL: spec.manualURL}
	if err := runtimecap.CheckType(spec.name); err != nil {
		result.Status, result.Reason = "unsupported", err.Error()
		return result
	}
	command, viaChroot, err := s.lookupRuntime(spec.name)
	if err != nil {
		_, _, installErr := s.runtimeInstallCommand(spec.installKey)
		result.InstallSupported = installErr == nil
		if installErr != nil {
			result.Reason = installErr.Error()
			if viaChroot {
				result.Reason = "Linux 运行环境内尚未安装，可直接安装"
				result.InstallSupported = true
			}
		} else {
			if viaChroot {
				result.Reason = "Linux 运行环境内尚未安装，可直接安装"
			} else {
				result.Reason = "尚未安装，可以在面板安装"
			}
		}
		return result
	}
	result.Command = command
	if viaChroot {
		result.Reason = "运行于 chroot Linux 运行环境"
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	versionArgs := spec.versionArgs
	if !viaChroot && command == "/system/bin/sh" {
		versionArgs = []string{"-c", "exit 0"}
		result.Reason = "使用 Android 系统 sh；仅支持 POSIX shell 脚本，不支持 Bash 专用语法"
	}
	var output []byte
	if viaChroot {
		output, err = s.chroot.Run(probe, "/", append([]string{command}, versionArgs...)...)
	} else {
		output, err = commandOutput(probe, 4096, true, append([]string{command}, versionArgs...)...)
	}
	if err != nil {
		result.Status = "error"
		result.Error = "版本检测失败或超时"
		result.Reason = result.Error
		return result
	}
	result.Status = "available"
	result.Version = firstLine(strings.TrimSpace(string(output)))
	if result.Version == "" {
		result.Version = "可执行"
	}
	return result
}

func commandOutput(ctx context.Context, limit int, mergeStderr bool, args ...string) ([]byte, error) {
	if len(args) == 0 || limit < 1 {
		return nil, ErrInvalid
	}
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.WaitDelay = time.Second
	output := &boundedBuffer{limit: limit}
	command.Stdout = output
	if mergeStderr {
		command.Stderr = output
	} else {
		command.Stderr = &boundedBuffer{limit: 4096}
	}
	if err := command.Run(); err != nil {
		return nil, err
	}
	if output.truncated {
		return nil, errors.New("command output exceeded the limit")
	}
	return append([]byte(nil), output.Bytes()...), nil
}

type boundedBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(value []byte) (int, error) {
	written := len(value)
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		b.truncated = b.truncated || len(value) > 0
		return written, nil
	}
	if len(value) > remaining {
		b.truncated = true
		value = value[:remaining]
	}
	_, _ = b.Buffer.Write(value)
	return written, nil
}

func firstLine(value string) string {
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, strings.ToValidUTF8(line, "")))
		if line == "" {
			continue
		}
		if len(line) > 200 {
			line = line[:200]
			for !utf8.ValidString(line) {
				line = line[:len(line)-1]
			}
		}
		return line
	}
	return ""
}

func hasControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
