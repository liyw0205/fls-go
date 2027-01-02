package subscriptions

import (
	"os/exec"
	"syscall"
)

// Git helpers such as git-remote-http may retain the parent's output pipes
// indefinitely. Cancel the entire private process group on Linux and Android.
func configureGitCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
