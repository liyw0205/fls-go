//go:build linux || android

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuiltTaskAndMixedShellExecuteQuotedArguments(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "jobs"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "jobs", "quoted job.sh")
	if err := os.WriteFile(path, []byte("pwd\nprintf '<%s>\\n' \"$@\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	builder, err := New(Config{ScriptRoot: root, Runners: map[string]string{"sh": shell}})
	if err != nil {
		t.Fatal(err)
	}
	for _, mixed := range []bool{false, true} {
		name := "direct"
		if mixed {
			name = "mixed"
		}
		t.Run(name, func(t *testing.T) {
			input := `task 'jobs/quoted job.sh' 'two words' '' 'a"b' 'a\q' '$(echo not-executed)'`
			cwd := filepath.Dir(path)
			if mixed {
				input = "echo before\n" + input + "\necho after"
				cwd = root
			}
			command, err := builder.Build(input)
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.CreateTemp(t.TempDir(), "output")
			if err != nil {
				t.Fatal(err)
			}
			e := StartExecution(command, nil, file)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			t.Cleanup(func() { e.Terminate(); e.Wait(ctx) })
			result, err := e.Wait(ctx)
			if err != nil || result.Status != "success" || !result.TreeReleased || !result.LogReleased {
				t.Fatalf("execution: %#v / %v", result, err)
			}
			data, err := os.ReadFile(file.Name())
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{cwd, "<two words>", "<>", `<a"b>`, `<a\q>`, "<$(echo not-executed)>"} {
				if !strings.Contains(string(data), value) {
					t.Fatalf("missing literal %q: %s", value, data)
				}
			}
			if mixed && (!strings.HasPrefix(string(data), "before\n") || !strings.HasSuffix(string(data), "after\n")) {
				t.Fatalf("shell lines changed: %s", data)
			}
		})
	}
}
