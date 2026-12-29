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

var ErrUnsupported = errors.New("此脚本只能在 Windows 上运行；仍可查看和编辑已有脚本")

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
	case "docker", "proot":
		return os.Getenv("FLS_GO_RUNTIME")
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "docker"
	}
	return "linux"
}

func CheckType(kind, goos string) error {
	switch strings.ToLower(strings.TrimPrefix(kind, ".")) {
	case "ps1", "powershell", "bat", "cmd":
		if goos != "windows" {
			return ErrUnsupported
		}
	}
	return nil
}

func CheckPath(path string) error { return CheckType(filepath.Ext(path), runtime.GOOS) }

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
		if goos == "windows" {
			return []string{"python", "python3"}
		}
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
	case "powershell":
		return []string{"pwsh", "powershell"}
	case "cmd":
		return []string{"cmd.exe"}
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
