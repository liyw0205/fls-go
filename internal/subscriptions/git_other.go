//go:build !linux

package subscriptions

import "os/exec"

func configureGitCancellation(*exec.Cmd) {}
