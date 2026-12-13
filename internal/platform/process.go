package platform

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

var ErrProcessSpec = errors.New("invalid managed process specification")
var ErrProcessTree = errors.New("managed process tree has not been released")
var ErrProcessGone = errors.New("managed process tree exited before stop signal")

type ProcessSpec struct {
	Args               []string
	WindowsCommandLine string
	WorkingDir         string
	Env                []string
	Output             *os.File
	Input              *os.File
	ErrorOutput        *os.File
}

type ProcessExit struct {
	ReturnCode   *int
	TreeReleased bool
}

type ownedProcess interface {
	pid() int
	waitLeader() error
	interrupt() error
	terminate() error
	drain(time.Time) error
	release() (ProcessExit, error)
}

// ManagedProcess owns its process identity until the entire managed group or
// Job Object is drained. Wait cancellation only cancels observation.
type ManagedProcess struct {
	mu        sync.Mutex
	impl      ownedProcess
	done      chan struct{}
	exit      ProcessExit
	err       error
	released  bool
	signalErr error
	stopUntil time.Time
	interrupt bool
	stopErr   error
}

func StartManagedProcess(spec ProcessSpec) (*ManagedProcess, error) {
	if len(spec.Args) == 0 || spec.Args[0] == "" || spec.WorkingDir == "" || spec.Output == nil {
		return nil, ErrProcessSpec
	}
	for _, arg := range spec.Args {
		if strings.ContainsRune(arg, 0) {
			return nil, ErrProcessSpec
		}
	}
	if strings.ContainsRune(spec.WindowsCommandLine, 0) {
		return nil, ErrProcessSpec
	}
	for _, entry := range spec.Env {
		key, _, found := strings.Cut(entry, "=")
		if !found || key == "" || strings.ContainsRune(entry, 0) {
			return nil, ErrProcessSpec
		}
	}
	impl, err := startProcess(spec)
	if err != nil {
		return nil, err
	}
	p := &ManagedProcess{impl: impl, done: make(chan struct{})}
	go p.observe()
	return p, nil
}

func (p *ManagedProcess) PID() int { return p.impl.pid() }

func (p *ManagedProcess) Wait(ctx context.Context) (ProcessExit, error) {
	select {
	case <-p.done:
		p.mu.Lock()
		defer p.mu.Unlock()
		result := p.exit
		if result.ReturnCode != nil {
			value := *result.ReturnCode
			result.ReturnCode = &value
		}
		return result, p.err
	case <-ctx.Done():
		return ProcessExit{}, ctx.Err()
	}
}

// RetryRelease rechecks a failed drain using the same still-owned handle. It
// cannot adopt an old PID or proceed after losing the leader's identity.
func (p *ManagedProcess) RetryRelease(ctx context.Context) (ProcessExit, error) {
	select {
	case <-p.done:
	case <-ctx.Done():
		return ProcessExit{}, ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.released {
		if p.signalErr != nil {
			return ProcessExit{}, p.signalErr
		}
		if err := ctx.Err(); err != nil {
			return ProcessExit{}, err
		}
		if err := p.impl.drain(p.stopUntil); err != nil {
			return ProcessExit{}, err
		}
		p.exit, p.err = p.impl.release()
		p.released = p.exit.TreeReleased
		if !p.released {
			p.signalErr = ErrProcessTree
		}
	}
	result := p.exit
	if result.ReturnCode != nil {
		value := *result.ReturnCode
		result.ReturnCode = &value
	}
	return result, p.err
}

// Terminate addresses the owned group or kernel Job Object, never a persisted
// bare PID. A completed handle cannot signal a later process with a reused ID.
func (p *ManagedProcess) Terminate() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.released {
		return nil
	}
	if p.signalErr != nil {
		return p.signalErr
	}
	p.stopErr = p.impl.terminate()
	return p.stopErr
}

// StopRetryAvailable never grants authority after the leader identity is lost.
// An accepted signal can be retried only after failed escalation/observation.
func (p *ManagedProcess) StopRetryAvailable() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.released || p.signalErr != nil {
		return false
	}
	select {
	case <-p.done:
		return true
	default:
		return p.stopErr != nil
	}
}

// ReleasePending distinguishes failed observation from failed escalation of
// a still-running leader, so callers do not block further signal retries.
func (p *ManagedProcess) ReleasePending() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.released || p.signalErr != nil {
		return false
	}
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// Interrupt requests a graceful stop, then escalates through the same owned
// process handle if the process tree has not released before grace expires.
func (p *ManagedProcess) Interrupt(grace time.Duration) error {
	p.mu.Lock()
	if p.released {
		p.mu.Unlock()
		return ErrProcessGone
	}
	if p.signalErr != nil {
		err := p.signalErr
		p.mu.Unlock()
		return err
	}
	observed := false
	select {
	case <-p.done:
		observed = true
	default:
	}
	if p.interrupt && p.stopErr == nil && !observed {
		p.mu.Unlock()
		return nil
	}
	p.stopUntil = time.Now().Add(grace)
	if err := p.impl.interrupt(); err != nil {
		p.stopUntil = time.Time{}
		p.mu.Unlock()
		return err
	}
	p.interrupt = true
	p.stopErr = nil
	p.mu.Unlock()

	go func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-p.done:
		case <-timer.C:
			_ = p.Terminate()
		}
	}()
	return nil
}

func (p *ManagedProcess) observe() {
	err := p.impl.waitLeader()
	if err != nil {
		p.mu.Lock()
		// Without a reserved leader identity, a Unix group number is no
		// longer sufficient authority to send another signal.
		p.signalErr = err
		p.mu.Unlock()
	} else {
		p.mu.Lock()
		stopUntil := p.stopUntil
		p.mu.Unlock()
		err = p.impl.drain(stopUntil)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.exit, err = p.impl.release()
		p.released = p.exit.TreeReleased
		if !p.released {
			p.signalErr = ErrProcessTree
		}
	}
	p.err = err
	close(p.done)
}
