//go:build windows

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"fls-go/internal/app"
	"golang.org/x/sys/windows/svc"
)

func windowsServiceMode() bool {
	managed, err := svc.IsWindowsService()
	return err == nil && managed
}

func runWindowsService(args []string, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		return 2
	}
	handler := &flsWindowsService{args: append([]string(nil), args[1:]...), stderr: stderr}
	if err := svc.Run("FLSGo", handler); err != nil {
		return 1
	}
	return 0
}

type flsWindowsService struct {
	args   []string
	stderr io.Writer
}

func (s *flsWindowsService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 30000}
	cfg, err := app.ParseConfig(s.args)
	if err != nil {
		return false, 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := os.Setenv("FLS_GO_SERVICE_MODE", "windows"); err != nil {
		return false, 2
	}
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		done <- app.RunWithReady(ctx, cfg, slog.New(slog.NewJSONHandler(s.stderr, nil)), func() { close(ready) })
	}()
	startup := time.NewTicker(5 * time.Second)
	defer startup.Stop()
	checkpoint := uint32(1)
	for {
		select {
		case <-ready:
			status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
			goto running
		case err := <-done:
			status <- svc.Status{State: svc.Stopped}
			if err != nil && !errors.Is(err, context.Canceled) {
				return false, 1
			}
			return false, 0
		case request, ok := <-requests:
			if !ok || request.Cmd == svc.Stop || request.Cmd == svc.Shutdown {
				return stopWindowsService(cancel, done, status)
			}
		case <-startup.C:
			checkpoint++
			status <- svc.Status{State: svc.StartPending, WaitHint: 30000, CheckPoint: checkpoint}
		}
	}

running:
	for {
		select {
		case err := <-done:
			status <- svc.Status{State: svc.Stopped}
			if err != nil && !errors.Is(err, context.Canceled) {
				return false, 1
			}
			return false, 0
		case request, ok := <-requests:
			if !ok {
				return stopWindowsService(cancel, done, status)
			}
			switch request.Cmd {
			case svc.Stop, svc.Shutdown:
				return stopWindowsService(cancel, done, status)
			}
		}
	}
}

func stopWindowsService(cancel context.CancelFunc, done <-chan error, status chan<- svc.Status) (bool, uint32) {
	cancel()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	checkpoint := uint32(1)
	status <- svc.Status{State: svc.StopPending, WaitHint: 30000, CheckPoint: checkpoint}
	for {
		select {
		case err := <-done:
			status <- svc.Status{State: svc.Stopped}
			if err != nil && !errors.Is(err, context.Canceled) {
				return false, 1
			}
			return false, 0
		case <-ticker.C:
			checkpoint++
			status <- svc.Status{State: svc.StopPending, WaitHint: 30000, CheckPoint: checkpoint}
		}
	}
}
