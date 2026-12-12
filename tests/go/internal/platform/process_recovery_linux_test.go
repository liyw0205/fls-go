//go:build linux || android

package platform

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type failingProcess struct {
	ownedProcess
	drainFailures, terminateFailures atomic.Int32
	drains, signals, terminations    atomic.Int32
}

var errControlledProcess = errors.New("controlled owned-process failure")

func (p *failingProcess) drain(until time.Time) error {
	p.drains.Add(1)
	if p.drainFailures.Add(-1) >= 0 {
		return errControlledProcess
	}
	return p.ownedProcess.drain(until)
}

func (p *failingProcess) interrupt() error {
	p.signals.Add(1)
	return p.ownedProcess.interrupt()
}

func (p *failingProcess) terminate() error {
	p.terminations.Add(1)
	if p.terminateFailures.Add(-1) >= 0 {
		return errControlledProcess
	}
	return p.ownedProcess.terminate()
}

func recoveryProcessFixture(t *testing.T, script string, drainFailures, terminateFailures int32) (*ManagedProcess, *failingProcess, string) {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("owned-process recovery needs sh")
	}
	dir := t.TempDir()
	output, err := os.CreateTemp(dir, "output")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { output.Close() })
	ready := filepath.Join(dir, "ready")
	impl, err := startProcess(ProcessSpec{Args: []string{shell, "-c", script}, WorkingDir: dir, Env: append(os.Environ(), "READY_MARKER="+ready), Output: output})
	if err != nil {
		t.Fatal(err)
	}
	probe := &failingProcess{ownedProcess: impl}
	probe.drainFailures.Store(drainFailures)
	probe.terminateFailures.Store(terminateFailures)
	p := &ManagedProcess{impl: probe, done: make(chan struct{})}
	go p.observe()
	t.Cleanup(func() {
		_ = impl.terminate()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = p.Wait(ctx)
		if result, err := p.RetryRelease(ctx); err != nil || !result.TreeReleased {
			t.Error("original handle was not released", result, err)
		}
	})
	waitForFixture(t, ready, "ready")
	return p, probe, dir
}

func TestManagedProcessRecoveryRetriesFailedDrainWithOriginalIdentity(t *testing.T) {
	p, probe, _ := recoveryProcessFixture(t, `sh -c 'trap "" TERM; printf ready > "$READY_MARKER"; while :; do sleep 1; done' &
while [ ! -f "$READY_MARKER" ]; do sleep 0.01; done
exit 7`, 1, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := p.Wait(ctx)
	if !errors.Is(err, errControlledProcess) || result.TreeReleased || !p.StopRetryAvailable() || !p.ReleasePending() {
		t.Fatal("failed drain lost its owned identity", result, err)
	}
	if err := p.Interrupt(40 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	result, err = p.RetryRelease(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != 7 || p.StopRetryAvailable() || probe.drains.Load() != 2 || probe.signals.Load() != 1 {
		t.Fatal("recovery did not preserve real leader evidence", result, err)
	}
	if err := p.Interrupt(time.Second); !errors.Is(err, ErrProcessGone) || probe.signals.Load() != 1 {
		t.Fatal("released identity was signalled", err)
	}
}

func TestManagedProcessRecoveryRearmsFailedEscalation(t *testing.T) {
	p, probe, _ := recoveryProcessFixture(t, `trap '' TERM; printf ready > "$READY_MARKER"; while :; do sleep 1; done`, 0, 1)
	const grace = 40 * time.Millisecond
	if err := p.Interrupt(grace); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !p.StopRetryAvailable() {
		if time.Now().After(deadline) {
			t.Fatal("failed escalation was not retryable")
		}
		time.Sleep(time.Millisecond)
	}
	if probe.terminations.Load() != 1 || p.ReleasePending() {
		t.Fatal("failure did not occur at escalation")
	}
	if err := p.Interrupt(grace); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := p.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != -9 || probe.signals.Load() != 2 || probe.terminations.Load() != 2 {
		t.Fatal("second stop did not rearm original handle", result, err)
	}
}

type lostIdentityProcess struct{ failingProcess }

func (*lostIdentityProcess) waitLeader() error { return errControlledProcess }

func TestManagedProcessRecoveryRefusesLostIdentity(t *testing.T) {
	impl := &lostIdentityProcess{}
	p := &ManagedProcess{impl: impl, done: make(chan struct{})}
	go p.observe()
	_, _ = p.Wait(context.Background())
	if p.StopRetryAvailable() || p.ReleasePending() || !errors.Is(p.Interrupt(0), errControlledProcess) || !errors.Is(p.Terminate(), errControlledProcess) {
		t.Fatal("lost identity retained signal authority")
	}
	if _, err := p.RetryRelease(context.Background()); !errors.Is(err, errControlledProcess) || impl.signals.Load() != 0 || impl.terminations.Load() != 0 || impl.drains.Load() != 0 {
		t.Fatal("recovery used an unverified process identity", err)
	}
}
