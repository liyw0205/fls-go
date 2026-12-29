package runner

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"fls-go/internal/runtimecap"
	"fls-go/internal/taskcommand"
)

type Config struct {
	ScriptRoot           string
	EnabledTypes         map[string]bool
	Runners              map[string]string
	FLSKillCompatibility bool
	GOOS                 string
	LookPath             func(string) (string, error)
	// Chroot is an optional late-bound view of the locked Linux runtime
	// environment (the native Android module's bundled rootfs). When active,
	// interpreters resolve and execute inside it instead of the host.
	Chroot func() ChrootEnvironment
}

// ChrootEnvironment resolves and wraps commands inside the provisioned
// rootfs. internal/chrootenv.Manager satisfies it structurally.
type ChrootEnvironment interface {
	Active() bool
	LookPathIn(name string) (string, error)
	WrapCommand(cwd string, args ...string) ([]string, error)
}

type Diagnostic struct {
	Code    string
	Message string
}

type Command struct {
	Args        []string
	Display     string
	WorkingDir  string
	Mode        string
	Shell       bool
	Diagnostics []Diagnostic
}

type BuildError struct {
	Code    string
	Message string
}

func (e *BuildError) Error() string { return e.Message }

type Builder struct {
	root       string
	enabled    map[string]bool
	runners    map[string]string
	killCompat bool
	goos       string
	lookPath   func(string) (string, error)
	chroot     func() ChrootEnvironment
}

// activeChroot returns the environment only while it is provisioned and ready.
func (b *Builder) activeChroot() ChrootEnvironment {
	if b.chroot == nil {
		return nil
	}
	env := b.chroot()
	if env == nil || !env.Active() {
		return nil
	}
	return env
}

func New(config Config) (*Builder, error) {
	if strings.TrimSpace(config.ScriptRoot) == "" {
		return nil, &BuildError{Code: "script_root_required", Message: "Script root is required"}
	}
	root, err := filepath.Abs(config.ScriptRoot)
	if err != nil {
		return nil, &BuildError{Code: "invalid_script_root", Message: "Script root is invalid"}
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, &BuildError{Code: "script_root_unavailable", Message: "Script root is unavailable"}
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, &BuildError{Code: "script_root_unavailable", Message: "Script root is not a directory"}
	}
	if config.GOOS == "" {
		config.GOOS = runtime.GOOS
	}
	if config.LookPath == nil {
		config.LookPath = exec.LookPath
	}
	return &Builder{
		root: root, enabled: maps.Clone(config.EnabledTypes), runners: maps.Clone(config.Runners),
		// fls_kill 兼容在 Linux/Android 默认开启，与旧版任务脚本行为保持一致；
		// FLSKillCompatibility 仅为兼容旧的显式配置保留。
		killCompat: config.FLSKillCompatibility || config.GOOS == "linux" || config.GOOS == "android", goos: config.GOOS,
		lookPath: config.LookPath,
		chroot:   config.Chroot,
	}, nil
}

func (b *Builder) Build(raw string) (Command, error) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) {
		return Command{}, &BuildError{Code: "empty_command", Message: "Task command is empty or invalid"}
	}
	normalized := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"))
	if !strings.Contains(normalized, "\n") && taskcommand.IsTaskLine(normalized) {
		return b.buildTask(normalized, true)
	}
	return b.buildMixed(normalized)
}

// BuildWithEnabledTypes applies an immutable policy snapshot without mutating
// the shared Builder. The worker uses the policy captured at Run admission.
func (b *Builder) BuildWithEnabledTypes(raw string, enabled map[string]bool) (Command, error) {
	copyBuilder := &Builder{root: b.root, enabled: maps.Clone(enabled), runners: b.runners, killCompat: b.killCompat, goos: b.goos, lookPath: b.lookPath, chroot: b.chroot}
	return copyBuilder.Build(raw)
}

// buildTask resolves one task line. topLevel wraps the command for chroot
// execution; nested calls from buildMixed stay unwrapped because the outer
// shell already runs inside the environment.
func (b *Builder) buildTask(line string, topLevel bool) (Command, error) {
	parts, err := taskcommand.SplitWords(strings.TrimSpace(line))
	if err != nil {
		return Command{}, &BuildError{Code: "command_parse", Message: "Task command quoting is invalid"}
	}
	if len(parts) < 2 || parts[0] != "task" {
		return Command{}, &BuildError{Code: "task_path_required", Message: "task requires a script path"}
	}
	if err := runtimecap.CheckType(filepath.Ext(parts[1])); err != nil {
		return Command{}, &BuildError{Code: "unsupported_platform", Message: err.Error()}
	}
	path, diagnostics, err := b.scriptPath(parts[1])
	if err != nil {
		return Command{}, err
	}
	suffix := normalizeType(filepath.Ext(path))
	if err := runtimecap.CheckType(suffix); err != nil {
		return Command{}, &BuildError{Code: "unsupported_platform", Message: err.Error()}
	}
	if enabled, configured := b.enabled[suffix]; configured && !enabled || b.enabled != nil && !configured {
		return Command{}, &BuildError{Code: "script_type_disabled", Message: "Script type is disabled: ." + suffix}
	}
	args, viaChroot, err := b.taskArgs(suffix, path, parts[2:])
	if err != nil {
		return Command{}, err
	}
	workingDir := filepath.Dir(path)
	display := joinCommand(args)
	if viaChroot && topLevel {
		env := b.activeChroot()
		if env == nil {
			return Command{}, &BuildError{Code: "runner_environment_changed", Message: "Linux 运行环境状态刚刚变化，请重试本次执行"}
		}
		wrapped, wrapErr := env.WrapCommand(workingDir, args...)
		if wrapErr != nil {
			return Command{}, &BuildError{Code: "runner_environment_changed", Message: "无法在 Linux 运行环境内启动解释器：" + wrapErr.Error()}
		}
		args = wrapped
	}
	return Command{
		Args: args, Display: display, WorkingDir: workingDir,
		Mode: "task", Diagnostics: diagnostics,
	}, nil
}

func (b *Builder) buildMixed(raw string) (Command, error) {
	lines := strings.Split(raw, "\n")
	diagnostics := make([]Diagnostic, 0)
	for index, line := range lines {
		if !taskcommand.IsTaskLine(line) {
			continue
		}
		command, err := b.buildTask(line, false)
		if err != nil {
			return Command{}, err
		}
		lines[index] = joinCommand(command.Args)
		diagnostics = append(diagnostics, command.Diagnostics...)
	}
	expanded := strings.Join(lines, "\n")
	if usesFLSKill(expanded) {
		if !b.killCompat {
			return Command{}, &BuildError{Code: "fls_kill_compatibility_disabled", Message: "fls_kill requires the compatibility option"}
		}
		if b.goos != "linux" && b.goos != "android" {
			return Command{}, &BuildError{Code: "fls_kill_unsupported_platform", Message: "fls_kill compatibility is supported on Linux and Termux only"}
		}
		expanded = flsKillFunction + "\n\n" + expanded
	}
	shellName := "sh"
	env := b.activeChroot()
	if env == nil && b.goos == "android" && runtimecap.Platform() == "android" {
		shellName = "/system/bin/sh"
	}
	shell, viaChroot, err := b.findRunner("shell", []string{shellName})
	if err != nil {
		return Command{}, err
	}
	args := []string{shell, "-c", expanded}
	if viaChroot {
		if env == nil {
			env = b.activeChroot()
		}
		if env == nil {
			return Command{}, &BuildError{Code: "runner_environment_changed", Message: "Linux 运行环境状态刚刚变化，请重试本次执行"}
		}
		wrapped, wrapErr := env.WrapCommand(b.root, args...)
		if wrapErr != nil {
			return Command{}, &BuildError{Code: "runner_environment_changed", Message: "无法在 Linux 运行环境内启动 shell：" + wrapErr.Error()}
		}
		args = wrapped
	}
	return Command{
		Args: args, Display: strings.Join(lines, "\n"), WorkingDir: b.root,
		Mode: "mixed", Shell: true, Diagnostics: diagnostics,
	}, nil
}

func (b *Builder) taskArgs(suffix, path string, extra []string) ([]string, bool, error) {
	names := map[string]string{
		"py": "python", "sh": "bash", "js": "node", "ts": "typescript",
		"php": "php", "rb": "ruby", "pl": "perl", "lua": "lua", "jar": "java",
	}
	name, ok := names[suffix]
	if !ok {
		return nil, false, &BuildError{Code: "unsupported_script_type", Message: "Unsupported script type: ." + suffix}
	}
	candidates := runtimecap.Candidates(name, b.goos)
	if b.activeChroot() != nil && name == "bash" {
		// Every Linux rootfs ships /bin/sh; POSIX scripts should run even
		// before the optional bash package is installed inside the chroot.
		candidates = append([]string{"bash", "sh"}, candidates...)
	}
	runner, viaChroot, err := b.findRunner(suffix, candidates)
	if err != nil {
		return nil, false, err
	}
	args := []string{runner}
	switch suffix {
	case "jar":
		args = append(args, "-jar", path)
	default:
		args = append(args, path)
	}
	return append(args, extra...), viaChroot, nil
}

func (b *Builder) findRunner(kind string, candidates []string) (string, bool, error) {
	if configured := b.runners[kind]; configured != "" {
		candidates = []string{configured}
	}
	if env := b.activeChroot(); env != nil {
		for _, candidate := range candidates {
			if path, err := env.LookPathIn(candidate); err == nil && path != "" {
				return path, true, nil
			}
		}
		// The provisioned environment is authoritative: never silently fall
		// back to host interpreters and mix two Linuxes in one task.
		message := "Linux 运行环境中未找到 ." + kind + " 解释器；请到运行环境页安装"
		if kind == "ts" {
			message = "No TypeScript runner inside the Linux runtime; install it on the Dependencies page"
		}
		return "", false, &BuildError{Code: "missing_runner", Message: message}
	}
	for _, candidate := range candidates {
		path, err := b.lookPath(candidate)
		if err == nil && path != "" {
			return path, false, nil
		}
	}
	message := "此设备找不到 ." + kind + " 脚本的解释器；请到运行环境安装或手动配置"
	if kind == "ts" {
		message = "No TypeScript runner is available; install tsx or ts-node"
	}
	return "", false, &BuildError{Code: "missing_runner", Message: message}
}

func (b *Builder) scriptPath(value string) (string, []Diagnostic, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil, &BuildError{Code: "task_path_required", Message: "task requires a script path"}
	}
	absolute := filepath.IsAbs(value)
	if value == "~" || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "~\\") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", nil, &BuildError{Code: "invalid_task_path", Message: "Cannot expand the task path"}
		}
		value = filepath.Join(home, strings.TrimLeft(value[1:], "/\\"))
		absolute = true
	}
	path := value
	if !absolute {
		path = filepath.Join(b.root, filepath.FromSlash(value))
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, &BuildError{Code: "script_not_found", Message: "Task script does not exist"}
	}
	relative, err := filepath.Rel(b.root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		code := "script_path_outside_root"
		message := "Task script must be inside the script root"
		if absolute {
			code = "absolute_path_requires_migration"
			message = "Absolute script path is outside the current script root and requires migration"
		}
		return "", nil, &BuildError{Code: code, Message: message}
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, &BuildError{Code: "script_not_regular", Message: "Task script is not a regular file"}
	}
	var diagnostics []Diagnostic
	if absolute {
		diagnostics = append(diagnostics, Diagnostic{Code: "legacy_absolute_path", Message: "Absolute script path is retained; store a relative path for portable migration"})
	}
	return resolved, diagnostics, nil
}

func normalizeType(ext string) string {
	suffix := strings.ToLower(strings.TrimPrefix(ext, "."))
	switch suffix {
	case "pyw":
		return "py"
	case "bash":
		return "sh"
	case "mjs", "cjs":
		return "js"
	case "mts", "cts":
		return "ts"
	case "cmd":
		return "bat"
	case "pm":
		return "pl"
	default:
		return suffix
	}
}

func joinCommand(args []string) string {
	quoted := make([]string, len(args))
	for index, argument := range args {
		quoted[index] = quotePOSIX(argument)
	}
	return strings.Join(quoted, " ")
}

func quotePOSIX(value string) string {
	if value != "" && strings.IndexFunc(value, func(character rune) bool {
		return !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("_@%+=:,./-", character))
	}) == -1 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func usesFLSKill(command string) bool {
	for _, line := range strings.Split(command, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for _, piece := range strings.FieldsFunc(line, func(character rune) bool { return character == ';' || character == '|' || character == '&' }) {
			piece = strings.TrimSpace(piece)
			if piece == "fls_kill" || strings.HasPrefix(piece, "fls_kill ") || strings.HasPrefix(piece, "fls_kill\t") {
				return true
			}
		}
	}
	return false
}

const flsKillFunction = `fls_kill() {
    _fls_pids=""
    _fls_add_pid() {
        case "$1" in ''|*[!0-9]*) return 0 ;; esac
        _fls_candidate="$1"
        while [ "${_fls_candidate#0}" != "$_fls_candidate" ]; do _fls_candidate="${_fls_candidate#0}"; done
        [ -n "$_fls_candidate" ] && [ "${#_fls_candidate}" -le 10 ] || return 0
        [ "$_fls_candidate" -gt 1 ] && [ "$_fls_candidate" -le 2147483647 ] || return 0
        [ "$_fls_candidate" = "$$" ] && return 0
        [ -n "${PPID:-}" ] && [ "$_fls_candidate" = "$PPID" ] && return 0
        _fls_pids="$_fls_pids $_fls_candidate"
    }
    _fls_usage() {
        echo "fls_kill -p PORT | -f PATH | -n NAME | -d PID"
    }
    if [ "$#" -eq 0 ]; then _fls_usage; return 0; fi
    while [ "$#" -gt 0 ]; do
        _fls_option="$1"
        shift
        case "$_fls_option" in -h|--help) _fls_usage; return 0 ;; esac
        [ "$#" -gt 0 ] || { echo "[fls_kill] missing argument"; return 2; }
        _fls_value="$1"
        shift
        case "$_fls_option" in
            -p|--port)
                case "$_fls_value" in ''|*[!0-9]*) echo "[fls_kill] invalid port"; return 2 ;; esac
                [ "${#_fls_value}" -le 5 ] && [ "$_fls_value" -gt 0 ] && [ "$_fls_value" -le 65535 ] || { echo "[fls_kill] invalid port"; return 2; }
                if command -v fuser >/dev/null 2>&1; then
                    for _fls_pid in $(fuser "${_fls_value}/tcp" 2>/dev/null); do _fls_add_pid "$_fls_pid"; done
                fi
                if command -v lsof >/dev/null 2>&1; then
                    for _fls_pid in $(lsof -ti "tcp:${_fls_value}" 2>/dev/null); do _fls_add_pid "$_fls_pid"; done
                fi
                if command -v ss >/dev/null 2>&1; then
                    for _fls_pid in $(ss -ltnp 2>/dev/null | awk -v port="$_fls_value" '$4 ~ (":" port "$") { while (match($0, /pid=[0-9]+/)) { print substr($0, RSTART+4, RLENGTH-4); $0=substr($0, RSTART+RLENGTH) } }'); do _fls_add_pid "$_fls_pid"; done
                fi
                if command -v netstat >/dev/null 2>&1; then
                    for _fls_pid in $(netstat -ltnp 2>/dev/null | awk -v port="$_fls_value" '$4 ~ (":" port "$") { split($7, process, "/"); print process[1] }'); do _fls_add_pid "$_fls_pid"; done
                fi
                ;;
            -f|--file)
                if command -v fuser >/dev/null 2>&1; then
                    for _fls_pid in $(fuser "$_fls_value" 2>/dev/null); do _fls_add_pid "$_fls_pid"; done
                fi
                if command -v lsof >/dev/null 2>&1; then
                    for _fls_pid in $(lsof -t -- "$_fls_value" 2>/dev/null); do _fls_add_pid "$_fls_pid"; done
                fi
                if command -v pgrep >/dev/null 2>&1; then
                    for _fls_pid in $(pgrep -f -- "$_fls_value" 2>/dev/null); do _fls_add_pid "$_fls_pid"; done
                else
                    for _fls_pid in $(ps -ef 2>/dev/null | grep "$_fls_value" | grep -v grep | awk '{print $2}'); do _fls_add_pid "$_fls_pid"; done
                fi
                ;;
            -n|--name)
                if command -v pgrep >/dev/null 2>&1; then
                    for _fls_pid in $(pgrep -f -- "$_fls_value" 2>/dev/null); do _fls_add_pid "$_fls_pid"; done
                else
                    for _fls_pid in $(ps -ef 2>/dev/null | grep "$_fls_value" | grep -v grep | awk '{print $2}'); do _fls_add_pid "$_fls_pid"; done
                fi
                ;;
            -d|--pid)
                _fls_add_pid "$_fls_value"
                ;;
            -h|--help)
                _fls_usage
                return 0
                ;;
            *) echo "[fls_kill] unknown option: $_fls_option"; return 2 ;;
        esac
    done
    _fls_unique=$(printf '%s\n' $_fls_pids | sort -u)
    [ -n "$_fls_unique" ] || { echo "fls_kill: no matching process"; return 0; }
    for _fls_pid in $_fls_unique; do
        if kill -0 "$_fls_pid" >/dev/null 2>&1; then
            kill -TERM "$_fls_pid" 2>/dev/null || true
        fi
    done
    sleep 1
    for _fls_pid in $_fls_unique; do
        if kill -0 "$_fls_pid" >/dev/null 2>&1; then
            kill -KILL "$_fls_pid" 2>/dev/null || true
        fi
    done
    return 0
}`
