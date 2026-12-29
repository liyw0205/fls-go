// Package runtimecap describes the script capabilities of the panel process.
package runtimecap

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrUnsupported rejects Windows script types on every panel host. The panel no
// longer ships a Windows target, so .ps1/.bat/.cmd stay viewable and editable.
var ErrUnsupported = errors.New("面板不再支持运行 Windows 脚本；仍可查看和编辑已有脚本")

func Platform() string {
	switch runtime.GOOS {
	case "linux", "android":
	default:
		return runtime.GOOS
	}
	if runtime.GOOS == "android" {
		if os.Geteuid() != 0 && strings.HasSuffix(strings.TrimSuffix(os.Getenv("PREFIX"), "/"), "/com.termux/files/usr") {
			return "termux"
		}
		return "android"
	}
	switch os.Getenv("FLS_GO_RUNTIME") {
	case "proot":
		return os.Getenv("FLS_GO_RUNTIME")
	}
	return "linux"
}

func CheckType(kind string) error {
	switch strings.ToLower(strings.TrimPrefix(kind, ".")) {
	case "ps1", "powershell", "bat", "cmd":
		return ErrUnsupported
	}
	return nil
}

func CheckPath(path string) error { return CheckType(filepath.Ext(path)) }

func Override(name string) string {
	switch name {
	case "python":
		return strings.TrimSpace(os.Getenv("FLS_PYTHON"))
	case "bash":
		return strings.TrimSpace(os.Getenv("FLS_BASH"))
	case "node":
		return strings.TrimSpace(os.Getenv("FLS_NODE"))
	}
	return ""
}

func Candidates(name, goos string) []string {
	if configured := Override(name); configured != "" {
		return []string{configured}
	}
	switch name {
	case "python":
		return []string{"python3"}
	case "bash":
		if goos == "android" && Platform() == "android" {
			return []string{"bash", "/system/bin/sh"}
		}
		return []string{"bash"}
	case "typescript":
		return []string{"tsx", "ts-node"}
	case "lua":
		return []string{"lua", "lua5.4", "lua5.3"}
	case "php":
		return []string{"php", "php84", "php83"}
	default:
		return []string{name}
	}
}

func LookPath(name string) (string, error) {
	for _, candidate := range Candidates(name, runtime.GOOS) {
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", exec.ErrNotFound
}
