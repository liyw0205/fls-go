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

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

const packageListLimit = 8 << 20

var (
	ErrInvalid       = errors.New("invalid dependency request")
	ErrUnavailable   = errors.New("configured Python runtime is unavailable")
	ErrInstallActive = errors.New("an operation for this dependency or runtime is unresolved")
)

type Service struct {
	db      *store.Store
	root    *os.Root
	logRoot *os.Root
	dataDir string
	mu      sync.Mutex
	pending map[string]*platform.ManagedProcess
}

type Runtime struct {
	Name             string `json:"name"`
	Label            string `json:"label"`
	Status           string `json:"status"`
	Command          string `json:"command"`
	Version          string `json:"version"`
	Error            string `json:"error"`
	InstallSupported bool   `json:"install_supported"`
	ManualURL        string `json:"manual_url"`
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
	candidates  []string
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
			results[index] = detectRuntime(ctx, spec)
		}(index, spec)
	}
	wait.Wait()
	return results, nil
}

func (s *Service) Packages(ctx context.Context, page, pageSize int, query string) (PackagePage, error) {
	if page < 1 || page > 1000000 || pageSize < 1 || pageSize > 100 || len(query) > 200 || hasControl(query) {
		return PackagePage{}, ErrInvalid
	}
	packages, err := installedPackages(ctx)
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

func installedPackages(ctx context.Context) ([]Package, error) {
	python, err := findPython()
	if err != nil {
		return nil, err
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := commandOutput(probe, packageListLimit, false, python, "-m", "pip", "list", "--format=json", "--disable-pip-version-check")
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
	if configured := strings.TrimSpace(os.Getenv("FLS_PYTHON")); configured != "" {
		path, err := exec.LookPath(configured)
		if err != nil {
			return "", ErrUnavailable
		}
		return path, nil
	}
	name := "python3"
	if runtime.GOOS == "windows" {
		name = "python"
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", ErrUnavailable
	}
	return path, nil
}

func runtimeSpecs() []runnerSpec {
	python := os.Getenv("FLS_PYTHON")
	bash := os.Getenv("FLS_BASH")
	node := os.Getenv("FLS_NODE")
	specs := []runnerSpec{
		{name: "python", label: "Python", candidates: []string{first(python, defaultPython())}, versionArgs: []string{"--version"}, manualURL: "https://www.python.org/downloads/", installKey: "python"},
		{name: "bash", label: "Bash", candidates: []string{first(bash, "bash")}, versionArgs: []string{"--version"}, manualURL: "https://gitforwindows.org/", installKey: "bash"},
		{name: "node", label: "Node.js", candidates: []string{first(node, "node")}, versionArgs: []string{"--version"}, manualURL: "https://nodejs.org/", installKey: "node"},
		{name: "typescript", label: "TypeScript", candidates: []string{"tsx", "ts-node"}, versionArgs: []string{"--version"}, manualURL: "https://www.npmjs.com/package/tsx", installKey: "typescript"},
		{name: "php", label: "PHP", candidates: []string{"php"}, versionArgs: []string{"--version"}, manualURL: "https://www.php.net/downloads.php", installKey: "php"},
		{name: "ruby", label: "Ruby", candidates: []string{"ruby"}, versionArgs: []string{"--version"}, manualURL: "https://www.ruby-lang.org/en/downloads/", installKey: "ruby"},
		{name: "perl", label: "Perl", candidates: []string{"perl"}, versionArgs: []string{"-v"}, manualURL: "https://www.perl.org/get.html", installKey: "perl"},
		{name: "lua", label: "Lua", candidates: []string{"lua"}, versionArgs: []string{"-v"}, manualURL: "https://www.lua.org/download.html", installKey: "lua"},
		{name: "java", label: "Java", candidates: []string{"java"}, versionArgs: []string{"-version"}, manualURL: "https://adoptium.net/temurin/releases/", installKey: "java"},
		{name: "powershell", label: "PowerShell", candidates: []string{"pwsh", "powershell"}, versionArgs: []string{"-NoProfile", "-Command", "$PSVersionTable.PSVersion.ToString()"}, manualURL: "https://github.com/PowerShell/PowerShell/releases", installKey: "powershell"},
	}
	if runtime.GOOS == "windows" {
		specs = append(specs, runnerSpec{name: "cmd", label: "Windows CMD", candidates: []string{"cmd.exe"}, versionArgs: []string{"/c", "ver"}})
	}
	return specs
}

func detectRuntime(ctx context.Context, spec runnerSpec) Runtime {
	result := Runtime{Name: spec.name, Label: spec.label, Status: "missing", ManualURL: spec.manualURL}
	if _, err := exec.LookPath(spec.candidates[0]); err != nil {
		if spec.name == "typescript" {
			for _, candidate := range spec.candidates[1:] {
				if _, lookupErr := exec.LookPath(candidate); lookupErr == nil {
					result.Command = candidate
					break
				}
			}
		}
		if result.Command == "" {
			result.InstallSupported = runtimeInstallerAvailable(spec.installKey)
			return result
		}
	} else {
		result.Command = spec.candidates[0]
	}
	command, err := exec.LookPath(result.Command)
	if err != nil {
		result.Status = "error"
		result.Error = "无法定位检测命令"
		return result
	}
	result.Command = command
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output, err := commandOutput(probe, 4096, true, append([]string{command}, spec.versionArgs...)...)
	if err != nil {
		result.Status = "error"
		result.Error = "版本检测失败或超时"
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

func defaultPython() string {
	if runtime.GOOS == "windows" {
		return "python"
	}
	return "python3"
}

func first(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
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
