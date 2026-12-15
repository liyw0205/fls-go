package manager

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const systemdUnit = "fls-go.service"

type systemctlRunner func(context.Context, ...string) ([]byte, error)

type ServiceResult struct {
	Action    string `json:"action"`
	State     string `json:"state"`
	Platform  string `json:"platform"`
	Service   string `json:"service"`
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Error     string `json:"error,omitempty"`
}

func ControlService(action string) (ServiceResult, int) {
	result := ServiceResult{Action: action, Platform: runtime.GOOS + "_" + runtime.GOARCH, State: "failed"}
	if action != "install" && action != "uninstall" && action != "status" && action != "start" && action != "stop" && action != "restart" {
		result.Error = "service action must be install, uninstall, status, start, stop or restart"
		return result, 2
	}
	return controlNativeService(result)
}

func controlSystemd(result ServiceResult, run systemctlRunner, executable, dataDir string) (ServiceResult, int) {
	result.Service = "systemd:" + systemdUnit
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, err := readSystemdState(run, ctx)
	if errors.Is(err, exec.ErrNotFound) {
		result.State = "unsupported"
		result.Error = "systemctl is not available"
		return result, 4
	}
	if err != nil {
		result.State = "unknown"
		result.Error = "could not read systemd service state"
		return result, 6
	}
	if state["LoadState"] != "loaded" {
		result.State = "not_installed"
		if result.Action == "status" {
			return result, 0
		}
		result.Error = "fls-go system service is not installed"
		return result, 4
	}
	if !matchesSystemdCommand(state["ExecStart"], executable, dataDir) {
		result.State = "not_managed"
		if result.Action == "status" {
			return result, 0
		}
		result.Error = "fls-go systemd unit does not match this installation"
		return result, 4
	}
	result.Installed = true
	result.State = state["ActiveState"]
	result.Enabled = state["UnitFileState"] == "enabled" || state["UnitFileState"] == "enabled-runtime"
	if result.Action == "status" {
		return result, 0
	}
	if _, err := run(ctx, result.Action, systemdUnit); err != nil {
		result.State = "unknown"
		result.Error = "systemd did not confirm the requested service action"
		return result, 6
	}
	state, err = readSystemdState(run, ctx)
	if err != nil || state["LoadState"] != "loaded" {
		result.State = "unknown"
		result.Error = "service action returned but its resulting state could not be confirmed"
		return result, 6
	}
	result.State = state["ActiveState"]
	result.Enabled = state["UnitFileState"] == "enabled" || state["UnitFileState"] == "enabled-runtime"
	expectedState := "inactive"
	if result.Action == "start" || result.Action == "restart" {
		expectedState = "active"
	}
	if result.State != expectedState {
		result.State = "unknown"
		result.Error = "systemd returned without confirming the requested service state"
		return result, 6
	}
	return result, 0
}

func matchesSystemdCommand(command, executable, dataDir string) bool {
	executable = escapeSystemdShowValue(executable)
	dataDir = escapeSystemdShowValue(dataDir)
	if !strings.HasPrefix(command, "{ ") || !strings.HasSuffix(command, " }") {
		return false
	}
	fields := make(map[string]string)
	for _, field := range strings.Split(command[2:len(command)-2], " ; ") {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			return false
		}
		if _, exists := fields[key]; exists {
			return false
		}
		fields[key] = value
	}
	return fields["path"] == executable &&
		fields["argv[]"] == executable+" serve --data-dir "+dataDir
}

func readSystemdState(run systemctlRunner, ctx context.Context) (map[string]string, error) {
	output, err := run(ctx, "show", "--no-pager",
		"--property=LoadState", "--property=ActiveState", "--property=UnitFileState", "--property=ExecStart",
		"--property=FragmentPath", "--property=DropInPaths", "--property=User", "--property=Group", "--property=WorkingDirectory",
		systemdUnit)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, 4)
	for _, line := range strings.Split(string(output), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			if _, exists := values[key]; exists {
				return nil, errors.New("systemd returned duplicate service properties")
			}
			values[key] = value
		}
	}
	return values, nil
}

func escapeSystemdShowValue(value string) string {
	var escaped strings.Builder
	for _, character := range value {
		switch character {
		case ' ', '\\', '\t', '\n', '\r', ';', '{', '}', '"':
			escaped.WriteString(`\x`)
			escaped.WriteByte("0123456789abcdef"[character>>4])
			escaped.WriteByte("0123456789abcdef"[character&0xf])
		default:
			escaped.WriteRune(character)
		}
	}
	return escaped.String()
}
