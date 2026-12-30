package app

import (
	"os"
	"path/filepath"
)

// prootContainerRoot mirrors the installer default: $HOME/.fls-go/proot,
// overridable with FLS_GO_PROOT_ROOT (the same variable the one-click script
// and container-install.sh honour).
func prootContainerRoot() string {
	if value := os.Getenv("FLS_GO_PROOT_ROOT"); value != "" {
		return value
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".fls-go/proot"
	}
	return filepath.Join(home, ".fls-go", "proot")
}
