package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutionHelper(t *testing.T) {
	if os.Getenv("FLS_GO_EXECUTION_FIXTURE") != "1" {
		return
	}
	fmt.Println("runner stdout")
	fmt.Fprintln(os.Stderr, "runner stderr")
	if len(os.Args) < 4 || os.Args[3] != "two words" {
		os.Exit(98)
	}
	os.Exit(7)
}

func TestExecutionReturnsRealEvidenceAndReleasesLog(t *testing.T) {
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "output.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	e := StartExecution(Command{Args: []string{executable, "-test.run=^TestExecutionHelper$", "--", "two words"}, WorkingDir: dir}, append(os.Environ(), "FLS_GO_EXECUTION_FIXTURE=1"), file)
	t.Cleanup(func() {
		e.Terminate()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		e.Wait(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.Wait(ctx)
	if err != nil || result.Status != "failed" || result.ReturnCode == nil || *result.ReturnCode != 7 || !result.TreeReleased || !result.LogReleased || result.StartedAt == nil || result.EndedAt == nil || result.EndedAt.Before(*result.StartedAt) || result.DurationSeconds == nil || *result.DurationSeconds < 0 {
		t.Fatalf("execution evidence: %#v / %v", result, err)
	}
	if e.PID() < 1 {
		t.Fatal("started process identity missing")
	}
	if _, err = file.WriteString("after close"); err == nil {
		t.Fatal("execution left its log descriptor open")
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "runner stdout") || !strings.Contains(string(data), "runner stderr") {
		t.Fatalf("log evidence: %s / %v", data, err)
	}
	*result.ReturnCode = 99
	again, err := e.Wait(ctx)
	if err != nil || *again.ReturnCode != 7 {
		t.Fatal("caller changed execution result", again, err)
	}
}

func TestExecutionStartFailureDoesNotInventExitCode(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	e := StartExecution(Command{Args: []string{filepath.Join(t.TempDir(), "missing")}, WorkingDir: t.TempDir()}, nil, file)
	result, err := e.Wait(context.Background())
	if err == nil || result.Status != "start_failed" || result.ReturnCode != nil || result.StartedAt != nil || !result.TreeReleased || !result.LogReleased || e.PID() != 0 {
		t.Fatalf("start failure evidence: %#v / %v", result, err)
	}
	if _, err := file.WriteString("after close"); err == nil {
		t.Fatal("start failure leaked log")
	}
}

func TestExecutionLogFailureIsNotSuccess(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	e := StartExecution(Command{}, nil, file)
	result, err := e.Wait(context.Background())
	if err == nil || result.LogReleased || result.Status == "success" {
		t.Fatalf("failed evidence accepted: %#v / %v", result, err)
	}
}
