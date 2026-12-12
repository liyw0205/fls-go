//go:build linux || android

package platform

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func assertFixtureExited(t *testing.T, pid int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	end := strings.LastIndexByte(string(data), ')')
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) == 0 || fields[0] != "Z" && fields[0] != "X" {
		t.Fatalf("fixture child remains live: %s", data)
	}
}

func TestManagedProcessInterruptAllowsGracefulExit(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("graceful signal fixture needs sh")
	}
	dir := t.TempDir()
	output, err := os.CreateTemp(dir, "output")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	ready, stopped := filepath.Join(dir, "ready"), filepath.Join(dir, "stopped")
	script := `trap 'printf stopped > "$STOP_MARKER"; exit 0' TERM; printf ready > "$READY_MARKER"; while :; do sleep 1; done`
	process, err := StartManagedProcess(ProcessSpec{
		Args: []string{shell, "-c", script}, WorkingDir: dir,
		Env: append(os.Environ(), "READY_MARKER="+ready, "STOP_MARKER="+stopped), Output: output,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = process.Terminate()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = process.Wait(ctx)
	}()
	waitForFixture(t, ready, "ready")
	if err := process.Interrupt(2 * time.Second); err != nil {
		t.Fatal("graceful interrupt:", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := process.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != 0 {
		t.Fatalf("graceful completion evidence: %#v / %v", result, err)
	}
	if data, err := os.ReadFile(stopped); err != nil || string(data) != "stopped" {
		t.Fatalf("TERM handler did not complete: %q / %v", data, err)
	}
}

func TestManagedProcessInterruptEscalatesAfterGrace(t *testing.T) {
	process, _, _ := managedShellFixture(t, `trap '' TERM; printf ready > "$READY_MARKER"; while :; do sleep 1; done`)
	const grace = 250 * time.Millisecond
	started := time.Now()
	if err := process.Interrupt(grace); err != nil {
		t.Fatal("graceful interrupt:", err)
	}
	early, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	result, err := process.Wait(early)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || result.TreeReleased {
		t.Fatalf("ignored TERM ended before escalation: %#v / %v", result, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err = process.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != -9 || time.Since(started) < grace {
		t.Fatalf("forced release evidence: %#v / %v", result, err)
	}
}

func managedShellFixture(t *testing.T, script string) (*ManagedProcess, string, string) {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("signal fixture needs sh")
	}
	dir := t.TempDir()
	output, err := os.CreateTemp(dir, "output")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	ready, stopped := filepath.Join(dir, "ready"), filepath.Join(dir, "stopped")
	process, err := StartManagedProcess(ProcessSpec{
		Args: []string{shell, "-c", script}, WorkingDir: dir,
		Env: append(os.Environ(), "READY_MARKER="+ready, "STOP_MARKER="+stopped, "CHILD_MARKER="+filepath.Join(dir, "child")), Output: output,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.Terminate()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := process.Wait(ctx); err != nil {
			t.Error("signal fixture cleanup:", err)
		}
	})
	waitForFixture(t, ready, "ready")
	return process, dir, stopped
}

func TestManagedProcessGraceWaitIncludesDescendantCleanup(t *testing.T) {
	script := `trap 'exit 0' TERM
sh -c 'trap '\''sleep 0.2; printf stopped > "$STOP_MARKER"; exit 0'\'' TERM; printf ready > "$CHILD_MARKER"; while :; do sleep 1; done' &
while [ ! -f "$CHILD_MARKER" ]; do sleep 0.01; done
printf ready > "$READY_MARKER"
while :; do sleep 1; done`
	process, _, stopped := managedShellFixture(t, script)
	if err := process.Interrupt(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := process.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != 0 {
		t.Fatalf("descendant cleanup evidence: %#v / %v", result, err)
	}
	waitForFixture(t, stopped, "stopped")
}

func TestManagedProcessesDoNotLeakDescriptors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func() {
		file, err := os.CreateTemp(dir, "log")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		p, err := StartManagedProcess(ProcessSpec{Args: []string{path, "-test.run=^TestManagedProcessHelper$"}, WorkingDir: dir, Env: fixtureEnvironment("output"), Output: file})
		if err != nil {
			t.Fatal(err)
		}
		result, err := p.Wait(ctx)
		if err != nil || !result.TreeReleased {
			p.Terminate()
			t.Fatalf("process did not release: %#v / %v", result, err)
		}
	}
	run()
	before, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		run()
	}
	after, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("descriptor count grew from %d to %d", len(before), len(after))
	}
}
