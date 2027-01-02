package subscriptions

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/proxies"
	"fls-go/internal/taskcommand"
)

type discoveredTask struct {
	Name       string
	Command    string
	Cron       string
	Remark     string
	ConfigPath string
	SourceFile string
	Enabled    *bool
}

type pullOutput struct {
	head        string
	found       []discoveredTask
	source      string
	entries     int
	sameVersion bool
}

func gitBinary() (string, error) {
	return exec.LookPath("git")
}

func (s *Service) gitEnv(ctx context.Context, item Subscription) ([]string, error) {
	env := os.Environ()
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GCM_INTERACTIVE=Never", "LC_ALL=C")
	if item.ProxyID == nil || *item.ProxyID == "" {
		return env, nil
	}
	values := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key != "" {
			values[key] = value
		}
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := proxies.Inject(ctx, tx, s.db, *item.ProxyID, values); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	merged := make([]string, 0, len(values))
	for key, value := range values {
		merged = append(merged, key+"="+value)
	}
	sort.Strings(merged)
	return merged, nil
}

func (s *Service) runGit(ctx context.Context, item Subscription, dir string, args ...string) (string, error) {
	bin, err := gitBinary()
	if err != nil {
		return "", fmt.Errorf("git is not installed")
	}
	callCtx, cancel := context.WithTimeout(ctx, maxPullTimeout)
	defer cancel()
	env, err := s.gitEnv(ctx, item)
	if err != nil {
		cancel()
		return "", err
	}
	cmd := exec.CommandContext(callCtx, bin, args...)
	cmd.WaitDelay = 2 * time.Second
	configureGitCancellation(cmd)
	cmd.Dir = dir
	cmd.Env = env
	// Keep git from reading stdin for credentials.
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if callCtx.Err() != nil {
		return "", callCtx.Err()
	}
	if err != nil {
		// Git can echo repository credentials, local paths and arbitrary remote
		// output. Summarize it without persisting raw stderr in receipts.
		text := strings.ToLower(stderr.String())
		reason := "请检查仓库地址、分支及访问权限"
		switch {
		case strings.Contains(text, "authentication failed"), strings.Contains(text, "could not read username"):
			reason = "仓库认证失败，请检查访问权限"
		case strings.Contains(text, "remote branch"), strings.Contains(text, "couldn't find remote ref"):
			reason = "找不到指定分支或引用"
		case strings.Contains(text, "does not appear to be a git repository"), strings.Contains(text, "repository not found"):
			reason = "仓库不存在或无权访问"
		case strings.Contains(text, "could not resolve"), strings.Contains(text, "failed to connect"):
			reason = "无法连接仓库，请检查网络和代理"
		}
		return "", fmt.Errorf("git %s 失败：%s", args[0], reason)
	}
	return strings.TrimSpace(stdout.String()), nil
}

const subscriptionMarker = ".fls-subscription-id"

func writeSubscriptionMarker(dir, id string) error {
	tmp, err := os.CreateTemp(dir, ".fls-marker-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.WriteString(id + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(dir, subscriptionMarker))
}

func readSubscriptionMarker(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, subscriptionMarker))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// pullRepository ensures <scriptsRoot>/<targetDir> is a clone owned by this
// subscription. New clones stage privately then publish atomically; later syncs
// fetch and reset tracked files only, preserving untracked user config files.
func (s *Service) pullRepository(ctx context.Context, item Subscription, scriptsRoot string) (repoRoot, scanDir, scanBase, head string, err error) {
	target := filepath.Join(scriptsRoot, filepath.FromSlash(item.TargetDir))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", "", "", "", err
	}
	if info, statErr := os.Lstat(target); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || readSubscriptionMarker(target) != item.ID {
			return "", "", "", "", ErrTarget
		}
		refArgs := []string{"fetch", "--depth", "1", "origin"}
		if item.Ref != "" {
			refArgs = append(refArgs, item.Ref)
		}
		if _, err = s.runGit(ctx, item, target, refArgs...); err != nil {
			return "", "", "", "", err
		}
		if _, err = s.runGit(ctx, item, target, "reset", "--hard", "FETCH_HEAD"); err != nil {
			return "", "", "", "", err
		}
		head, err = s.runGit(ctx, item, target, "rev-parse", "HEAD")
		if err != nil {
			return "", "", "", "", err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", "", "", statErr
	} else {
		stage, mkErr := os.MkdirTemp(filepath.Dir(target), ".fls-sub-*.tmp")
		if mkErr != nil {
			return "", "", "", "", mkErr
		}
		cleanupStage := func() { _ = os.RemoveAll(stage) }
		cloneTarget := filepath.Join(stage, "repo")
		args := []string{"clone", "--depth", "1"}
		if item.Ref != "" {
			args = append(args, "--branch", item.Ref)
		}
		args = append(args, "--", item.RepositoryURL, cloneTarget)
		if _, err = s.runGit(ctx, item, filepath.Dir(target), args...); err != nil {
			cleanupStage()
			return "", "", "", "", err
		}
		if err = writeSubscriptionMarker(cloneTarget, item.ID); err != nil {
			cleanupStage()
			return "", "", "", "", err
		}
		head, err = s.runGit(ctx, item, cloneTarget, "rev-parse", "HEAD")
		if err != nil {
			cleanupStage()
			return "", "", "", "", err
		}
		if err = os.Rename(cloneTarget, target); err != nil {
			cleanupStage()
			return "", "", "", "", err
		}
		cleanupStage()
	}
	inner := filepath.Join(target, "scripts")
	baseRel := strings.Trim(item.TargetDir, "/")
	if info, statErr := os.Lstat(inner); statErr == nil && info.IsDir() {
		return target, inner, baseRel + "/scripts", head, nil
	}
	return target, target, baseRel, head, nil
}

func findTasksJSON(repoRoot string) (string, []byte, error) {
	candidates := []string{filepath.Join(repoRoot, "tasks.json")}
	scripts := filepath.Join(repoRoot, "scripts")
	if info, err := os.Lstat(scripts); err == nil && info.IsDir() {
		candidates = append(candidates, filepath.Join(scripts, "tasks.json"))
		entries, _ := os.ReadDir(scripts)
		for _, entry := range entries {
			if entry.IsDir() {
				candidates = append(candidates, filepath.Join(scripts, entry.Name(), "tasks.json"))
			}
		}
	}
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
			continue
		}
		data, err := os.ReadFile(candidate)
		if err == nil {
			return candidate, data, nil
		}
	}
	return "", nil, nil
}

func parseTasksJSON(data []byte, baseRel, scriptsAbs string) ([]discoveredTask, error) {
	// Accepts: [ ... ] | { "tasks": [...] } | { "task_cron": [...] } | { "task_cron": "..." }
	var rawList []json.RawMessage
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawList); err != nil {
			return nil, err
		}
	} else if trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, err
		}
		var listRaw json.RawMessage
		listKey := ""
		for _, key := range []string{"tasks", "task_cron", "taskCron", "items"} {
			if v, ok := obj[key]; ok && len(v) > 0 {
				listRaw = v
				listKey = key
				break
			}
		}
		if len(listRaw) == 0 {
			return nil, nil
		}
		if listRaw[0] == '[' {
			if err := json.Unmarshal(listRaw, &rawList); err != nil {
				return nil, err
			}
		} else if listRaw[0] == '"' {
			if listKey != "task_cron" && listKey != "taskCron" {
				return nil, ErrInvalid
			}
			var script string
			if err := json.Unmarshal(listRaw, &script); err != nil || strings.TrimSpace(script) == "" {
				return nil, ErrInvalid
			}
			return []discoveredTask{{Name: "订阅任务", Command: script, SourceFile: "tasks.json"}}, nil
		} else if listRaw[0] == '{' {
			var named map[string]json.RawMessage
			if err := json.Unmarshal(listRaw, &named); err != nil {
				return nil, err
			}
			keys := make([]string, 0, len(named))
			for key := range named {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				var cronOrCmd string
				_ = json.Unmarshal(named[key], &cronOrCmd)
				rawList = append(rawList, json.RawMessage(fmt.Sprintf(`{"name":%q,"command":%q,"cron":%q}`, key, key, cronOrCmd)))
			}
		}
	} else {
		return nil, ErrInvalid
	}
	if len(rawList) > 500 {
		return nil, operations.ErrCapacity
	}
	out := make([]discoveredTask, 0, len(rawList))
	for index, raw := range rawList {
		var wire struct {
			Name       string `json:"name"`
			Command    string `json:"command"`
			Cron       string `json:"cron"`
			Schedule   string `json:"schedule"`
			Remark     string `json:"remark"`
			ConfigPath string `json:"config_path"`
			Script     string `json:"script"`
			Path       string `json:"path"`
			Enabled    *bool  `json:"enabled"`
		}
		_ = raw
		if err := json.Unmarshal(raw, &wire); err != nil {
			return nil, err
		}
		wire.Name = strings.TrimSpace(wire.Name)
		wire.Command = strings.TrimSpace(wire.Command)
		if wire.Command == "" {
			wire.Command = strings.TrimSpace(wire.Script)
		}
		cron := strings.TrimSpace(wire.Cron)
		if cron == "" {
			cron = strings.TrimSpace(wire.Schedule)
		}
		cron = normalizeRepositoryCron(cron)
		if wire.Name == "" || wire.Command == "" || len(wire.Name) > 200 || len(wire.Command) > 65536 {
			continue
		}
		configPath := strings.Trim(strings.TrimSpace(wire.ConfigPath), "/")
		// Prefix relative script paths in task lines with the repo's scripts/<dir>
		// prefix so `task foo/bar.py` resolves inside <DataDir>/scripts.
		command := prefixTaskPaths(wire.Command, baseRel)
		// Relative shell commands in tasks.json assume the repository's scripts/
		// root; anchor the working directory at our scripts target directory.
		command = "cd " + shellQuotePath(filepath.Join(scriptsAbs, filepath.FromSlash(baseRel))) + " || exit 1\n" + command
		config := configPath
		if config != "" && baseRel != "" && !strings.HasPrefix(config, baseRel+"/") {
			config = baseRel + "/" + config
		}
		source := "tasks.json"
		if baseRel != "" {
			source = baseRel + "/" + source
		}
		out = append(out, discoveredTask{Name: wire.Name, Command: command, Cron: cron, Remark: strings.TrimSpace(wire.Remark), ConfigPath: config, SourceFile: source, Enabled: wire.Enabled})
		_ = index
	}
	return out, nil
}

// prefixTaskPaths rewrites `task a/b.py` to `task <baseRel>/a/b.py` when baseRel
// is a non-empty subdirectory of scripts. Paths already rooted under baseRel
// are left alone.
func prefixTaskPaths(command, baseRel string) string {
	if baseRel == "" {
		return command
	}
	lines := strings.Split(command, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !taskcommand.IsTaskLine(trimmed) {
			continue
		}
		task, err := taskcommand.Parse(trimmed)
		if err != nil {
			continue
		}
		target := strings.TrimPrefix(task.Path, "./")
		if target == baseRel || strings.HasPrefix(target, baseRel+"/") {
			continue
		}
		newPath := baseRel + "/" + target
		lines[i] = strings.Replace(line, task.Path, newPath, 1)
	}
	return strings.Join(lines, "\n")
}

var scanScriptExts = map[string]bool{"py": true, "sh": true, "js": true}

func extensionSet(extensions string) map[string]bool {
	extSet := map[string]bool{}
	for _, part := range strings.Split(extensions, ",") {
		if part = strings.TrimSpace(part); part != "" {
			extSet[strings.ToLower(part)] = true
		}
	}
	return extSet
}

// Discover declarations and ordinary scripts in a single walk. A declaration
// can refer to an earlier file, so defer de-duplication until every file is seen.
func scanRepository(ctx context.Context, scanRoot, baseRel, scriptsAbs string, extSet map[string]bool) ([]discoveredTask, string, error) {
	var declared, scanned []discoveredTask
	handled := map[string]bool{}
	skipDirs := map[string]bool{".git": true, "node_modules": true, "__pycache__": true, ".venv": true, "venv": true, "docs": true, "tests": true}
	err := filepath.WalkDir(scanRoot, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(scanRoot, current)
		if err != nil || rel == "." {
			return nil
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || strings.HasPrefix(entry.Name(), ".fls") {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(entry.Name())), ".")
		relSlash := filepath.ToSlash(rel)
		// Declaration discovery historically includes sample files in e.g.
		// docs/, while the ordinary script fallback excludes these directories.
		scan := extSet[ext] && !handled[relSlash]
		for dir := filepath.Dir(rel); scan && dir != "."; dir = filepath.Dir(dir) {
			scan = !skipDirs[filepath.Base(dir)]
		}
		declare := len(declared) < 200 && declarationExtensions[ext]
		if !scan && !declare {
			return nil
		}
		head, tasks := readScript(current, relSlash, declare)
		if len(tasks) > 0 {
			handled[relSlash] = true
			for _, task := range tasks {
				task.Command = declaredCommand(task.Command, baseRel, scriptsAbs)
				if task.Command == "" {
					continue
				}
				task.Cron = normalizeRepositoryCron(task.Cron)
				declared = append(declared, task)
				if target := declaredScriptRel(task.Command, baseRel); target != "" {
					handled[target] = true
				}
			}
			return nil
		}
		if !scan {
			return nil
		}
		scriptRel := relSlash
		if baseRel != "" {
			scriptRel = strings.Trim(baseRel, "/") + "/" + relSlash
		}
		task := discoveredTask{
			Name:       strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())),
			Command:    "task " + scriptRel,
			SourceFile: scriptRel,
		}
		// Qinglong reads name/cron from the leading comment block of each script.
		if len(head) > 0 {
			declaredName, declaredCron := parseScriptHeader(head)
			if declaredName != "" && len(declaredName) <= 200 {
				task.Name = declaredName
			}
			if cron := normalizeRepositoryCron(declaredCron); cron != "" {
				task.Cron = cron
			}
		}
		scanned = append(scanned, task)
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	source := "scan"
	if len(declared) > 0 {
		source = "qinglong"
	}
	sort.Slice(declared, func(i, j int) bool {
		if declared[i].Name == declared[j].Name {
			return declared[i].Command < declared[j].Command
		}
		return declared[i].Name < declared[j].Name
	})
	sort.Slice(scanned, func(i, j int) bool { return scanned[i].SourceFile < scanned[j].SourceFile })
	out := declared
	for _, task := range scanned {
		if !handled[strings.TrimPrefix(task.SourceFile, baseRel+"/")] {
			out = append(out, task)
		}
	}
	if len(out)-len(declared) > 500 {
		return nil, "", operations.ErrCapacity
	}
	return out, source, nil
}

func openRootSafe(root, rel string) (string, error) {
	rel = filepath.Clean(rel)
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", ErrTarget
	}
	full := filepath.Join(root, rel)
	info, err := os.Lstat(full)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", ErrTarget
	}
	return full, nil
}

func shellQuotePath(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

var (
	declarationMarker     = regexp.MustCompile(`(?i)task[_-]?(cron|name|command)\s*(=|:)`)
	declarationExtensions = map[string]bool{"py": true, "js": true, "mjs": true, "cjs": true, "ts": true, "sh": true}
)

// Only declaration candidates need more than the 8 KiB header. Continue on
// the same descriptor, so small ordinary scripts cost just one open and read.
func readScript(path, rel string, declare bool) ([]byte, []discoveredTask) {
	const declarationReadMax = 128 << 10
	file, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512<<10 {
		return nil, nil
	}
	head := make([]byte, min(info.Size(), 8192))
	if _, err := io.ReadFull(file, head); err != nil {
		return nil, nil
	}
	if !declare || info.Size() > declarationReadMax || !(declarationFile.MatchString(filepath.Base(path)) || declarationMarker.Match(head)) {
		return head, nil
	}
	data := head
	if info.Size() > int64(len(head)) {
		data = make([]byte, info.Size())
		copy(data, head)
		if _, err := io.ReadFull(file, data[len(head):]); err != nil {
			return head, nil
		}
	}
	return head, parseQinglongDeclarations(data, rel)
}

// declaredCommand turns a Qinglong command line into a panel command. A bare
// script name becomes "task <target>/<name>"; anything with arguments keeps the
// original line but is anchored in the subscription target directory.
func declaredCommand(raw, baseRel, scriptsAbs string) string {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if raw == "" {
		return ""
	}
	if !strings.ContainsAny(raw, " \t") {
		path := strings.TrimPrefix(strings.TrimPrefix(raw, "./"), "/")
		if baseRel != "" {
			path = strings.Trim(baseRel, "/") + "/" + path
		}
		return "task " + path
	}
	command := prefixTaskPaths(raw, baseRel)
	return "cd " + shellQuotePath(filepath.Join(scriptsAbs, filepath.FromSlash(baseRel))) + " || exit 1\n" + command
}

// declaredScriptRel resolves the script a Qinglong command runs back to a path
// relative to the scanned directory so the scan can skip it.
func declaredScriptRel(command, baseRel string) string {
	paths := taskcommand.InspectTaskPaths(command).Paths
	if len(paths) == 0 {
		return ""
	}
	return strings.TrimPrefix(paths[0], strings.Trim(baseRel, "/")+"/")
}
