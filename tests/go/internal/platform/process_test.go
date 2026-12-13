package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestManagedProcessHelper(t *testing.T) {
	mode := os.Getenv("FLS_GO_PROCESS_FIXTURE")
	if mode == "" {
		return
	}
	switch mode {
	case "input":
		io.Copy(os.Stderr, os.Stdin)
		fmt.Print("separate stdout")
		os.Exit(0)
	case "output":
		fmt.Println("fixture stdout")
		fmt.Fprintln(os.Stderr, "fixture stderr")
		fmt.Println("cwd=" + mustWorkingDir())
		os.Exit(7)
	case "child":
		fmt.Println("fixture child ready")
		if err := os.WriteFile(os.Getenv("FIXTURE_READY"), []byte("ready"), 0600); err != nil {
			os.Exit(98)
		}
		for {
			time.Sleep(time.Hour)
		}
	case "descendant", "waiting":
		path, err := os.Executable()
		if err != nil {
			os.Exit(98)
		}
		child := exec.Command(path, "-test.run=^TestManagedProcessHelper$")
		child.Env = fixtureEnvironment("child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(98)
		}
		if err := os.WriteFile(os.Getenv("FIXTURE_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0600); err != nil {
			os.Exit(98)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(os.Getenv("FIXTURE_READY")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				os.Exit(98)
			}
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Println("fixture parent ready")
		if mode == "descendant" {
			os.Exit(0)
		}
		for {
			time.Sleep(time.Hour)
		}
	default:
		os.Exit(98)
	}
}

func TestManagedProcessPrivateInputAndSeparateErrorOutput(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stdin, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer writer.Close()
	reader, stderr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer stderr.Close()
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	process, err := StartManagedProcess(ProcessSpec{Args: []string{executable, "-test.run=^TestManagedProcessHelper$"}, WorkingDir: t.TempDir(), Env: fixtureEnvironment("input"), Input: stdin, Output: stdout, ErrorOutput: stderr})
	if err != nil {
		t.Fatal(err)
	}
	stdin.Close()
	stderr.Close()
	io.WriteString(writer, "private input")
	writer.Close()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "private input" {
		t.Fatal("stdin/stderr", string(data), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := process.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != 0 {
		t.Fatal(result, err)
	}
	stdout.Seek(0, 0)
	data, err = io.ReadAll(stdout)
	if err != nil || string(data) != "separate stdout" {
		t.Fatal("merged output", string(data), err)
	}
}

func mustWorkingDir() string {
	dir, err := os.Getwd()
	if err != nil {
		os.Exit(98)
	}
	return dir
}

func fixtureEnvironment(mode string) []string {
	values := make([]string, 0)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "FLS_GO_PROCESS_FIXTURE=") {
			values = append(values, entry)
		}
	}
	return append(values, "FLS_GO_PROCESS_FIXTURE="+mode)
}

func managedFixture(t *testing.T, mode string) (*ManagedProcess, string, string) {
	t.Helper()
	dir := t.TempDir()
	output := filepath.Join(dir, "output.log")
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(fixtureEnvironment(mode), "FIXTURE_PID="+filepath.Join(dir, "child.pid"), "FIXTURE_READY="+filepath.Join(dir, "child.ready"))
	process, err := StartManagedProcess(ProcessSpec{Args: []string{executable, "-test.run=^TestManagedProcessHelper$"}, WorkingDir: dir, Env: env, Output: file})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := process.Terminate(); err != nil {
			t.Error("fixture cleanup:", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := process.Wait(ctx); err != nil {
			t.Error("fixture release:", err)
		}
	})
	return process, dir, output
}

func TestManagedProcessReportsOutputWorkingDirectoryAndExit(t *testing.T) {
	process, dir, output := managedFixture(t, "output")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := process.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != 7 {
		t.Fatalf("exit evidence: %#v / %v", result, err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"fixture stdout", "fixture stderr", "cwd=" + dir} {
		if !strings.Contains(string(data), value) {
			t.Fatalf("missing output %q: %s", value, data)
		}
	}
	if err = process.Terminate(); err != nil {
		t.Fatal("completed handle must not signal:", err)
	}
	if err = process.Interrupt(time.Second); !errors.Is(err, ErrProcessGone) {
		t.Fatal("completed handle accepted a graceful signal:", err)
	}
}

func waitForFixture(t *testing.T, path, marker string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), marker) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture did not reach %q: %s", marker, data)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestManagedProcessDrainsDescendantAfterLeaderExit(t *testing.T) {
	process, dir, output := managedFixture(t, "descendant")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := process.Wait(ctx)
	if err != nil || !result.TreeReleased || result.ReturnCode == nil || *result.ReturnCode != 0 {
		t.Fatalf("descendant exit: %#v / %v", result, err)
	}
	waitForFixture(t, output, "fixture child ready")
	data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	assertFixtureExited(t, pid)
}

func TestManagedProcessWaitCancellationDoesNotAbandonTree(t *testing.T) {
	process, dir, output := managedFixture(t, "waiting")
	waitForFixture(t, output, "fixture parent ready")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result, err := process.Wait(ctx); err != context.Canceled || result.TreeReleased {
		t.Fatalf("cancelled observation: %#v / %v", result, err)
	}
	if err := process.Terminate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := process.Wait(ctx)
	if err != nil || !result.TreeReleased {
		t.Fatalf("tree release after cancellation: %#v / %v", result, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	assertFixtureExited(t, pid)
}

func TestManagedProcessStartFailureAndValidation(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	spec := ProcessSpec{Args: []string{filepath.Join(t.TempDir(), "missing")}, WorkingDir: t.TempDir(), Output: file}
	if p, err := StartManagedProcess(spec); err == nil || p != nil {
		t.Fatalf("missing program accepted: %#v / %v", p, err)
	}
	for _, spec := range []ProcessSpec{{}, {Args: []string{"fixture\x00"}, WorkingDir: ".", Output: file}, {Args: []string{"fixture"}, WorkingDir: ".", Output: file, Env: []string{"INVALID"}}} {
		if _, err := StartManagedProcess(spec); err != ErrProcessSpec {
			t.Fatalf("invalid spec: %v", err)
		}
	}
}
