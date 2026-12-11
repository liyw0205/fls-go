//go:build linux || android

package platform

import (
	"context"
	"errors"
	"os"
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
