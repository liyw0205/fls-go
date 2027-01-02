package dependencies

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

const ManifestKind = "subscriptions.install"

// ManifestPlan never carries repository scripts, registry options or lockfiles
// into the installer. The worker rebuilds this plan from the approved digest.
type ManifestPlan struct {
	Runtime                    string
	Packages                   []string
	Issue                      string
	modules                    map[string]string
	environment, target, stage string
	keepPrevious               bool
}

var (
	npmName  = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9._-]*/)?[A-Za-z0-9][A-Za-z0-9._-]*$`)
	npmRange = regexp.MustCompile(`^[A-Za-z0-9*~^<>=][A-Za-z0-9.*~^<>=| +_-]*$`)
	pipSpace = regexp.MustCompile(`\s*([<>=!~,])\s*`)
)

func ParseManifest(runtime string, data []byte) ManifestPlan {
	plan := ManifestPlan{Runtime: runtime, Packages: []string{}}
	text := strings.TrimPrefix(string(data), "\ufeff")
	switch runtime {
	case "python":
		for line := range strings.SplitSeq(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if i := strings.Index(line, "#"); i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
				line = strings.TrimSpace(line[:i])
			}
			spec := pipSpace.ReplaceAllString(line, "$1")
			if !validRequirement(spec) {
				plan.Issue = "unsupported"
				break
			}
			plan.Packages = append(plan.Packages, spec)
		}
	case "node":
		var pkg struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if json.Unmarshal([]byte(text), &pkg) != nil || strings.TrimSpace(text) == "null" {
			plan.Issue = "invalid"
			break
		}
		for name, version := range pkg.Dependencies {
			if len(name) > 214 || len(version) > 256 || !npmName.MatchString(name) || !npmRange.MatchString(version) {
				plan.Issue = "unsupported"
				break
			}
			plan.Packages = append(plan.Packages, name+"@"+version)
		}
		plan.modules = pkg.Dependencies
		sort.Strings(plan.Packages)
	default:
		plan.Issue = "invalid"
	}
	if plan.Issue != "" {
		plan.Packages = []string{}
	} else if len(plan.Packages) == 0 {
		plan.Issue = "empty"
	}
	return plan
}

func CheckInstallIdle(ctx context.Context, tx *sql.Tx) error { return rejectActive(ctx, tx) }

func (s *Service) InstallManifest(ctx context.Context, job jobs.Job, progress jobs.Progress, plan ManifestPlan, environment, target, path string) (operations.Change, error) {
	if job.Kind != ManifestKind || plan.Issue != "" || len(plan.Packages) == 0 || !filepath.IsLocal(target) || s.Environment() != environment {
		return operations.Change{State: "failed", Code: "manifest_changed", Message: "清单或目标环境已更改，请重新确认"}, nil
	}
	plan.environment, plan.target = environment, target
	if plan.Runtime == "node" {
		stage, err := os.MkdirTemp(s.dataDir, ".fls-npm-")
		if err != nil {
			return operations.Change{}, err
		}
		plan.stage = stage
		defer func() {
			if !plan.keepPrevious {
				_ = os.RemoveAll(stage)
			}
		}()
		pkg, _ := json.Marshal(map[string]any{"private": true, "dependencies": plan.modules})
		if err := os.WriteFile(filepath.Join(stage, "package.json"), pkg, 0600); err != nil {
			return operations.Change{}, err
		}
	}
	return s.install(ctx, job, installInput{Action: "install", Name: path, Runtime: plan.Runtime, manifest: &plan}, false, progress)
}

func (s *Service) manifestCommand(plan *ManifestPlan) ([]string, string, error) {
	guest := plan.environment != "host"
	var args []string
	var display string
	switch plan.Runtime {
	case "python":
		python, viaGuest, err := s.findPython()
		if err != nil || guest != viaGuest {
			return nil, "", ErrUnavailable
		}
		if guest {
			if u, ok := s.chroot.(interface{ UnmanagePython() }); ok {
				u.UnmanagePython()
			}
		}
		args = append([]string{python, "-m", "pip", "install", "--disable-pip-version-check", "--no-input", "--"}, plan.Packages...)
		display = "python -m pip install " + strings.Join(plan.Packages, " ")
	case "node":
		var npm string
		var err error
		if guest {
			npm, err = s.chroot.LookPathIn("npm")
		} else {
			npm, err = exec.LookPath("npm")
		}
		if err != nil || npm == "" {
			return nil, "", errors.New("当前运行环境未安装 npm")
		}
		args = []string{npm, "--prefix", plan.stage, "install", "--ignore-scripts", "--no-audit", "--no-fund", "--package-lock=false", "--omit=dev"}
		display = "npm install --ignore-scripts " + strings.Join(plan.Packages, " ")
	default:
		return nil, "", ErrInvalid
	}
	if guest {
		wrapped, err := s.chroot.WrapCommand("/", args...)
		return wrapped, display, err
	}
	return args, display, nil
}

// Only replace a tree created by a previous panel install. Never write through
// symlinks or mix an upstream node_modules tree into the new dependency set.
func (s *Service) publishModules(plan *ManifestPlan) error {
	stage := filepath.Base(plan.stage)
	next := filepath.Join(stage, "node_modules")
	target := filepath.Join("scripts", plan.target, "node_modules")
	for dir := filepath.Dir(target); dir != "."; dir = filepath.Dir(dir) {
		if info, err := s.root.Lstat(dir); err != nil || !info.IsDir() {
			return ErrInvalid
		}
	}
	const marker = ".fls-manifest"
	const owned = "managed\n"
	if info, err := s.root.Lstat(next); err != nil || !info.IsDir() {
		return ErrInvalid
	}
	stamp, err := s.root.OpenFile(filepath.Join(next, marker), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = stamp.WriteString(owned)
	if err = errors.Join(err, stamp.Close()); err != nil {
		return err
	}
	old := filepath.Join(stage, "previous")
	info, err := s.root.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return s.root.Rename(next, target)
	}
	if err != nil || !info.IsDir() {
		return ErrInvalid
	}
	previous := filepath.Join(target, marker)
	if info, err := s.root.Lstat(previous); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(owned)) {
		return ErrInvalid
	}
	file, err := s.root.Open(previous)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(owned)+1)))
	_ = file.Close()
	if err != nil || string(data) != owned {
		return ErrInvalid
	}
	if err := s.root.Rename(target, old); err != nil {
		return err
	}
	if err := s.root.Rename(next, target); err != nil {
		restoreErr := s.root.Rename(old, target)
		plan.keepPrevious = restoreErr != nil
		return errors.Join(err, restoreErr)
	}
	return nil
}
