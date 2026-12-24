//go:build windows

package panelupdate

import (
	"os"
	"os/exec"
)

func detachProcess(cmd *exec.Cmd) {}

func terminateSelf() {
	os.Exit(0)
}
