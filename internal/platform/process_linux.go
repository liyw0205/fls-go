//go:build linux || android

package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type processImpl struct{ process *os.Process }

func startProcess(spec ProcessSpec) (*processImpl, error) {
	if _, err := os.ReadDir("/proc"); err != nil {
		return nil, err
	}
	stdin := spec.Input
	if stdin == nil {
		var err error
		stdin, err = os.Open(os.DevNull)
		if err != nil {
			return nil, err
		}
		defer stdin.Close()
	}
	stderr := spec.ErrorOutput
	if stderr == nil {
		stderr = spec.Output
	}
	env := spec.Env
	if env == nil {
		env = os.Environ()
	}
	process, err := os.StartProcess(spec.Args[0], spec.Args, &os.ProcAttr{
		Dir: spec.WorkingDir, Env: env, Files: []*os.File{stdin, spec.Output, stderr},
		Sys: &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return nil, err
	}
	return &processImpl{process: process}, nil
}

func (p *processImpl) pid() int { return p.process.Pid }

func (p *processImpl) waitLeader() error {
	var info unix.Siginfo
	for {
		// Keep the exited leader unreaped until its descendants drain. Its
		// reserved PID prevents group-ID reuse while cleanup is in progress.
		err := unix.Waitid(unix.P_PID, p.pid(), &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func (p *processImpl) terminate() error {
	err := unix.Kill(-p.pid(), unix.SIGKILL)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}

func (p *processImpl) interrupt() error {
	err := unix.Kill(-p.pid(), unix.SIGTERM)
	if errors.Is(err, unix.ESRCH) {
		return ErrProcessGone
	}
	return err
}

func (p *processImpl) drain(gracefulUntil time.Time) error {
	for time.Now().Before(gracefulUntil) {
		live, err := liveGroup(p.pid())
		if err != nil {
			return err
		}
		if !live {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := p.terminate(); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		live, err := liveGroup(p.pid())
		if err != nil {
			return err
		}
		if !live {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrProcessTree
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func liveGroup(group int) (bool, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == group {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			return false, err
		}
		// comm is parenthesized and may itself contain spaces or ')'.
		end := strings.LastIndexByte(string(data), ')')
		if end == -1 {
			return false, ErrProcessTree
		}
		fields := strings.Fields(string(data[end+1:]))
		if len(fields) < 3 {
			return false, ErrProcessTree
		}
		pgrp, err := strconv.Atoi(fields[2])
		if err != nil {
			return false, ErrProcessTree
		}
		if pgrp == group && fields[0] != "Z" && fields[0] != "X" {
			return true, nil
		}
	}
	return false, nil
}

func (p *processImpl) release() (ProcessExit, error) {
	state, err := p.process.Wait()
	if err != nil {
		return ProcessExit{}, err
	}
	code := state.ExitCode()
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = -int(status.Signal())
	}
	return ProcessExit{ReturnCode: &code, TreeReleased: true}, nil
}
