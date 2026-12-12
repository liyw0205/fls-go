package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"fls-go/internal/platform"
)

type Result struct {
	Status          string     `json:"status"`
	ReturnCode      *int       `json:"return_code"`
	StartedAt       *time.Time `json:"start_at"`
	EndedAt         *time.Time `json:"end_at"`
	DurationSeconds *float64   `json:"duration_seconds"`
	TreeReleased    bool       `json:"tree_released"`
	LogReleased     bool       `json:"log_released"`
	Code            string     `json:"code"`
}

type managedProcess interface {
	PID() int
	Wait(context.Context) (platform.ProcessExit, error)
	RetryRelease(context.Context) (platform.ProcessExit, error)
	Terminate() error
	Interrupt(time.Duration) error
	StopRetryAvailable() bool
	ReleasePending() bool
}

type Execution struct {
	mu        sync.Mutex
	process   managedProcess
	started   time.Time
	startedAt *time.Time
	output    *os.File
	done      chan struct{}
	result    Result
	err       error
}

// StartExecution takes ownership of output, including on start failure. Its
// lifetime covers every managed descendant, log sync and descriptor close.
// The caller must persist its execution claim before invoking this function.
func StartExecution(command Command, env []string, output *os.File) *Execution {
	execution := &Execution{done: make(chan struct{})}
	started := time.Now()
	spec := platform.ProcessSpec{Args: command.Args, WorkingDir: command.WorkingDir, Env: env, Output: output}
	if runtime.GOOS == "windows" && command.Shell && len(command.Args) >= 5 && strings.EqualFold(filepath.Base(command.Args[0]), "cmd.exe") {
		// cmd's /s /c string is not a CRT argv argument. Preserve it verbatim
		// instead of wrapping it again with backslash-based argv quoting.
		spec.WindowsCommandLine = quoteWindows(command.Args[0]) + " /d /s /c \"" + command.Args[len(command.Args)-1] + "\""
	}
	process, err := platform.StartManagedProcess(spec)
	if err != nil {
		logErr := closeOutput(output)
		ended := time.Now().UTC()
		execution.result = Result{Status: "start_failed", EndedAt: &ended, TreeReleased: true, LogReleased: logErr == nil, Code: "process_start_failed"}
		execution.err = errors.Join(err, logErr)
		close(execution.done)
		return execution
	}
	return trackExecution(process, started, output)
}

func trackExecution(process managedProcess, started time.Time, output *os.File) *Execution {
	execution := &Execution{process: process, started: started, output: output, done: make(chan struct{})}
	stamp := started.UTC()
	execution.startedAt = &stamp
	go func() {
		exit, waitErr := process.Wait(context.Background())
		ended := time.Now()
		var logErr error
		if exit.TreeReleased {
			logErr = closeOutput(output)
		}
		stamp := started.UTC()
		result := Result{Status: "unknown", StartedAt: &stamp, ReturnCode: exit.ReturnCode, TreeReleased: exit.TreeReleased, LogReleased: exit.TreeReleased && logErr == nil}
		if exit.TreeReleased {
			endStamp, duration := ended.UTC(), ended.Sub(started).Seconds()
			result.EndedAt, result.DurationSeconds = &endStamp, &duration
		}
		switch {
		case !exit.TreeReleased:
			result.Code = "process_tree_pending"
		case waitErr != nil || logErr != nil:
			result.Code = "execution_evidence_failed"
		case exit.ReturnCode == nil:
			result.Code = "exit_code_unknown"
		case *exit.ReturnCode == 0:
			result.Status = "success"
		default:
			result.Status, result.Code = "failed", "nonzero_exit"
		}
		execution.mu.Lock()
		execution.result, execution.err = result, errors.Join(waitErr, logErr)
		execution.mu.Unlock()
		close(execution.done)
	}()
	return execution
}

func closeOutput(output *os.File) error {
	if output == nil {
		return nil
	}
	return errors.Join(output.Sync(), output.Close())
}

func (e *Execution) PID() int {
	if e.process == nil {
		return 0
	}
	return e.process.PID()
}

func (e *Execution) completed() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

func (e *Execution) StartedAt() *time.Time {
	if e.startedAt == nil {
		return nil
	}
	value := *e.startedAt
	return &value
}

func (e *Execution) Terminate() error {
	if e.process == nil {
		return nil
	}
	return e.process.Terminate()
}

func (e *Execution) Interrupt(grace time.Duration) error {
	if e.process == nil {
		return nil
	}
	return e.process.Interrupt(grace)
}

func (e *Execution) StopRetryAvailable() bool {
	return e.process != nil && e.process.StopRetryAvailable()
}

func (e *Execution) releasePending() bool {
	return e.process != nil && e.process.ReleasePending()
}

func (e *Execution) Wait(ctx context.Context) (Result, error) {
	select {
	case <-e.done:
		e.mu.Lock()
		defer e.mu.Unlock()
		result := e.result
		if result.ReturnCode != nil {
			value := *result.ReturnCode
			result.ReturnCode = &value
		}
		if result.StartedAt != nil {
			value := *result.StartedAt
			result.StartedAt = &value
		}
		if result.EndedAt != nil {
			value := *result.EndedAt
			result.EndedAt = &value
		}
		if result.DurationSeconds != nil {
			value := *result.DurationSeconds
			result.DurationSeconds = &value
		}
		return result, e.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

// RecheckRelease closes a retained log only after the original process handle
// proves that its group/Job Object has drained. New exit/log evidence may
// resolve an unknown outcome, but this never starts another task execution.
func (e *Execution) RecheckRelease(ctx context.Context) (Result, error) {
	select {
	case <-e.done:
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	e.mu.Lock()
	if e.result.TreeReleased || e.process == nil {
		e.mu.Unlock()
		return e.Wait(ctx)
	}
	exit, err := e.process.RetryRelease(ctx)
	if !exit.TreeReleased {
		e.mu.Unlock()
		result, _ := e.Wait(ctx)
		return result, err
	}
	logErr := closeOutput(e.output)
	ended := time.Now().UTC()
	e.result.TreeReleased, e.result.LogReleased = true, logErr == nil
	e.result.ReturnCode, e.result.EndedAt = exit.ReturnCode, &ended
	duration := time.Since(e.started).Seconds()
	e.result.DurationSeconds = &duration
	e.result.Status, e.result.Code = "unknown", "execution_evidence_failed"
	if err == nil && logErr == nil {
		switch {
		case exit.ReturnCode == nil:
			e.result.Code = "exit_code_unknown"
		case *exit.ReturnCode == 0:
			e.result.Status, e.result.Code = "success", ""
		default:
			e.result.Status, e.result.Code = "failed", "nonzero_exit"
		}
	}
	e.err = errors.Join(err, logErr)
	e.mu.Unlock()
	return e.Wait(ctx)
}
