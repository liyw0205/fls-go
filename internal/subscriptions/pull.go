package subscriptions

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fls-go/internal/operations"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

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
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, msg)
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
	if info, statErr := os.Stat(inner); statErr == nil && info.IsDir() {
		return target, inner, baseRel + "/scripts", head, nil
	}
	return target, target, baseRel, head, nil
}

func findTasksJSON(repoRoot string) (string, []byte, error) {
	candidates := []string{filepath.Join(repoRoot, "tasks.json"), filepath.Join(repoRoot, "scripts", "tasks.json")}
	entries, err := os.ReadDir(filepath.Join(repoRoot, "scripts"))
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				candidates = append(candidates, filepath.Join(repoRoot, "scripts", entry.Name(), "tasks.json"))
			}
		}
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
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
		words, err := taskcommand.SplitWords(trimmed)
		if err != nil || len(words) < 2 || words[0] != "task" {
			continue
		}
		target := strings.TrimPrefix(words[1], "./")
		if target == baseRel || strings.HasPrefix(target, baseRel+"/") {
			continue
		}
		newPath := baseRel + "/" + target
		lines[i] = strings.Replace(line, words[1], newPath, 1)
	}
	return strings.Join(lines, "\n")
}

var scanScriptExts = map[string]bool{"py": true, "sh": true, "js": true}

func scanRepository(repoScriptsDir, baseRel, extensions string, exclude map[string]bool) ([]discoveredTask, error) {
	extSet := map[string]bool{}
	for _, part := range strings.Split(extensions, ",") {
		extSet[strings.ToLower(strings.TrimSpace(part))] = true
	}
	scanRoot := repoScriptsDir
	out := []discoveredTask{}
	skipDirs := map[string]bool{".git": true, "node_modules": true, "__pycache__": true, ".venv": true, "venv": true, "docs": true, "tests": true}
	err := filepath.WalkDir(scanRoot, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(scanRoot, current)
		if err != nil || rel == "." {
			return nil
		}
		if entry.IsDir() {
			if skipDirs[entry.Name()] || strings.HasPrefix(entry.Name(), ".fls") {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(entry.Name())), ".")
		if !extSet[ext] {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if exclude[relSlash] {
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
		if head, ok := readScriptHead(current); ok {
			declaredName, declaredCron := parseScriptHeader(head)
			if declaredName != "" && len(declaredName) <= 200 {
				task.Name = declaredName
			}
			if cron := normalizeRepositoryCron(declaredCron); cron != "" {
				task.Cron = cron
			}
		}
		out = append(out, task)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceFile < out[j].SourceFile })
	if len(out) > 500 {
		return nil, operations.ErrCapacity
	}
	return out, nil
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

// readScriptHead returns the leading bytes of a script file so declarations can
// be read without loading a large script into memory.
func readScriptHead(path string) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512<<10 {
		return nil, false
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	buffer := make([]byte, 8192)
	size, err := file.Read(buffer)
	if err != nil && size == 0 {
		return nil, false
	}
	return buffer[:size], true
}

var (
	declarationMarker  = regexp.MustCompile(`(?i)task[_-]?(cron|name|command)\s*(=|:)`)
	declarationReadMax = 128 << 10
)

// discoverDeclarations reads the parallel taskname/taskcron/taskcommand lists
// Qinglong repositories ship next to their scripts. The declaring file itself is
// reported so the caller does not also create a task for it.
func discoverDeclarations(repoScriptsDir, baseRel, scriptsAbs string) ([]discoveredTask, map[string]bool, error) {
	declared := []discoveredTask{}
	handled := map[string]bool{}
	err := filepath.WalkDir(repoScriptsDir, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || strings.HasPrefix(entry.Name(), ".fls") {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || len(declared) >= 200 {
			return nil
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(entry.Name()), "."))
		switch ext {
		case "py", "js", "mjs", "cjs", "ts", "sh":
		default:
			return nil
		}
		rel, err := filepath.Rel(repoScriptsDir, current)
		if err != nil || rel == "." {
			return nil
		}
		info, statErr := os.Stat(current)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > int64(declarationReadMax) {
			return nil
		}
		// Only files that look like Qinglong declarations are read in full; the
		// rest are rejected from their first block.
		named := declarationFile.MatchString(entry.Name())
		if !named {
			head, ok := readScriptHead(current)
			if !ok || !declarationMarker.Match(head) {
				return nil
			}
		}
		data, readErr := os.ReadFile(current)
		if readErr != nil {
			return nil
		}
		tasks := parseQinglongDeclarations(data, filepath.ToSlash(rel))
		if len(tasks) == 0 {
			return nil
		}
		handled[filepath.ToSlash(rel)] = true
		for _, task := range tasks {
			command := declaredCommand(task.Command, baseRel, scriptsAbs)
			if command == "" {
				continue
			}
			task.Command = command
			task.Cron = normalizeRepositoryCron(task.Cron)
			declared = append(declared, task)
			// A declared script must not also be turned into a plain scan task.
			if rel := declaredScriptRel(command, baseRel); rel != "" {
				handled[rel] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(declared, func(i, j int) bool {
		if declared[i].Name == declared[j].Name {
			return declared[i].Command < declared[j].Command
		}
		return declared[i].Name < declared[j].Name
	})
	return declared, handled, nil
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
	fields := strings.Fields(command)
	for index, field := range fields {
		if field != "task" || index+1 >= len(fields) {
			continue
		}
		target := fields[index+1]
		prefix := strings.Trim(baseRel, "/") + "/"
		if strings.HasPrefix(target, prefix) {
			return strings.TrimPrefix(target, prefix)
		}
		return target
	}
	return ""
}
