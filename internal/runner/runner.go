package runner

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type Config struct {
	ScriptRoot           string
	EnabledTypes         map[string]bool
	Runners              map[string]string
	FLSKillCompatibility bool
	GOOS                 string
	LookPath             func(string) (string, error)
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
		killCompat: config.FLSKillCompatibility, goos: config.GOOS,
		lookPath: config.LookPath,
	}, nil
}

func (b *Builder) Build(raw string) (Command, error) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) {
		return Command{}, &BuildError{Code: "empty_command", Message: "Task command is empty or invalid"}
	}
	normalized := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"))
	if !strings.Contains(normalized, "\n") && isTaskLine(normalized) {
		return b.buildTask(normalized)
	}
	return b.buildMixed(normalized)
}

func (b *Builder) buildTask(line string) (Command, error) {
	parts, err := splitWords(strings.TrimSpace(line))
	if err != nil {
		return Command{}, &BuildError{Code: "command_parse", Message: "Task command quoting is invalid"}
	}
	if len(parts) < 2 || parts[0] != "task" {
		return Command{}, &BuildError{Code: "task_path_required", Message: "task requires a script path"}
	}
	path, diagnostics, err := b.scriptPath(parts[1])
	if err != nil {
		return Command{}, err
	}
	suffix := normalizeType(filepath.Ext(path))
	if enabled, configured := b.enabled[suffix]; configured && !enabled || b.enabled != nil && !configured {
		return Command{}, &BuildError{Code: "script_type_disabled", Message: "Script type is disabled: ." + suffix}
	}
	args, err := b.taskArgs(suffix, path, parts[2:])
	if err != nil {
		return Command{}, err
	}
	return Command{
		Args: args, Display: joinCommand(args, b.goos), WorkingDir: filepath.Dir(path),
		Mode: "task", Diagnostics: diagnostics,
	}, nil
}

func (b *Builder) buildMixed(raw string) (Command, error) {
	lines := strings.Split(raw, "\n")
	diagnostics := make([]Diagnostic, 0)
	for index, line := range lines {
		if !isTaskLine(line) {
			continue
		}
		command, err := b.buildTask(line)
		if err != nil {
			return Command{}, err
		}
		lines[index] = joinCommand(command.Args, b.goos)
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
	if b.goos == "windows" {
		shellName = "cmd.exe"
	}
	shell, err := b.findRunner("shell", []string{shellName})
	if err != nil {
		return Command{}, err
	}
	args := []string{shell}
	if b.goos == "windows" {
		args = append(args, "/d", "/s", "/c", expanded)
	} else {
		args = append(args, "-c", expanded)
	}
	return Command{
		Args: args, Display: strings.Join(lines, "\n"), WorkingDir: b.root,
		Mode: "mixed", Shell: true, Diagnostics: diagnostics,
	}, nil
}

func (b *Builder) taskArgs(suffix, path string, extra []string) ([]string, error) {
	if suffix == "bat" {
		if b.goos != "windows" {
			return nil, &BuildError{Code: "unsupported_platform", Message: "BAT/CMD scripts are supported on Windows only"}
		}
		cmd, err := b.findRunner(suffix, []string{"cmd.exe"})
		if err != nil {
			return nil, err
		}
		return append([]string{cmd, "/c", path}, extra...), nil
	}
	defaults := map[string][]string{
		"py":  {pythonRunner(b.goos)},
		"sh":  {envOr("FLS_BASH", "bash")},
		"js":  {envOr("FLS_NODE", "node")},
		"ts":  {"tsx", "ts-node"},
		"ps1": {"pwsh", "powershell"},
		"php": {"php"},
		"rb":  {"ruby"},
		"pl":  {"perl"},
		"lua": {"lua"},
		"jar": {"java"},
	}
	candidates, ok := defaults[suffix]
	if !ok {
		return nil, &BuildError{Code: "unsupported_script_type", Message: "Unsupported script type: ." + suffix}
	}
	if configured := b.runners[suffix]; configured != "" {
		candidates = []string{configured}
	}
	runner, err := b.findRunner(suffix, candidates)
	if err != nil {
		return nil, err
	}
	args := []string{runner}
	switch suffix {
	case "ps1":
		args = append(args, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", path)
	case "jar":
		args = append(args, "-jar", path)
	default:
		args = append(args, path)
	}
	return append(args, extra...), nil
}

func (b *Builder) findRunner(kind string, candidates []string) (string, error) {
	for _, candidate := range candidates {
		if configured := b.runners[kind]; configured != "" {
			candidate = configured
		}
		path, err := b.lookPath(candidate)
		if err == nil && path != "" {
			return path, nil
		}
	}
	message := "No supported runner is available for " + kind
	if kind == "ts" {
		message = "No TypeScript runner is available; install tsx or ts-node"
	}
	return "", &BuildError{Code: "missing_runner", Message: message}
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

func isTaskLine(line string) bool {
	line = strings.TrimSpace(line)
	return line == "task" || strings.HasPrefix(line, "task ") || strings.HasPrefix(line, "task\t")
}

func splitWords(value string) ([]string, error) {
	words := make([]string, 0)
	var word strings.Builder
	var quote rune
	started, escaped := false, false
	for _, character := range value {
		if escaped {
			// Match legacy shlex: in double quotes only a quote or backslash
			// consumes the escape. Other backslashes remain literal.
			if quote == '"' && character != '"' && character != '\\' {
				word.WriteRune('\\')
			}
			word.WriteRune(character)
			started, escaped = true, false
			continue
		}
		if quote == '\'' {
			if character == '\'' {
				quote = 0
			} else {
				word.WriteRune(character)
			}
			started = true
			continue
		}
		if quote == '"' {
			switch character {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				word.WriteRune(character)
			}
			started = true
			continue
		}
		switch {
		case character == '\'' || character == '"':
			quote, started = character, true
		case character == '\\':
			escaped, started = true, true
		case character == ' ' || character == '\t':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(character)
			started = true
		}
	}
	if escaped || quote != 0 {
		return nil, errors.New("unterminated escape or quote")
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}

func joinCommand(args []string, goos string) string {
	quoted := make([]string, len(args))
	for index, argument := range args {
		if goos == "windows" {
			quoted[index] = quoteWindows(argument)
		} else {
			quoted[index] = quotePOSIX(argument)
		}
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

func quoteWindows(value string) string {
	if value != "" && !strings.ContainsAny(value, " \t\n\v\"") {
		return value
	}
	var result strings.Builder
	result.WriteByte('"')
	backslashes := 0
	for _, character := range value {
		if character == '\\' {
			backslashes++
			continue
		}
		if character == '"' {
			result.WriteString(strings.Repeat("\\", backslashes*2+1))
			result.WriteRune(character)
			backslashes = 0
			continue
		}
		result.WriteString(strings.Repeat("\\", backslashes))
		backslashes = 0
		result.WriteRune(character)
	}
	result.WriteString(strings.Repeat("\\", backslashes*2))
	result.WriteByte('"')
	return result.String()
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

func pythonRunner(goos string) string {
	if value := os.Getenv("FLS_PYTHON"); value != "" {
		return value
	}
	if goos == "windows" {
		return "python"
	}
	return "python3"
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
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
    [ -n "$_fls_unique" ] || { echo "[fls_kill] no matching process"; return 0; }
    for _fls_pid in $_fls_unique; do
        if kill -0 "$_fls_pid" >/dev/null 2>&1; then
            echo "[fls_kill] TERM $_fls_pid"
            kill -TERM "$_fls_pid" >/dev/null 2>&1 || true
        fi
    done
    sleep 1
    for _fls_pid in $_fls_unique; do
        if kill -0 "$_fls_pid" >/dev/null 2>&1; then
            echo "[fls_kill] KILL $_fls_pid"
            kill -KILL "$_fls_pid" >/dev/null 2>&1 || true
        fi
    done
    echo "[fls_kill] cleanup complete"
}`
