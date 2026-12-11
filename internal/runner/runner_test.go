package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testBuilder(t *testing.T, options Config) (*Builder, string) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"hello.py", "jobs/hello world.mjs", "types/demo.cts", "file'name.lua", "demo.jar", "demo.unknown"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	options.ScriptRoot = root
	if options.LookPath == nil {
		options.LookPath = func(name string) (string, error) {
			if filepath.IsAbs(name) {
				return name, nil
			}
			return "/tools/" + name, nil
		}
	}
	builder, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	return builder, root
}

func errorCode(t *testing.T, err error) string {
	t.Helper()
	var buildErr *BuildError
	if !errors.As(err, &buildErr) {
		t.Fatalf("expected BuildError, got %v", err)
	}
	return buildErr.Code
}

func TestBuildDirectTaskPreservesQuotedArgumentsAndWorkingDirectory(t *testing.T) {
	builder, root := testBuilder(t, Config{})
	command, err := builder.Build(`task "jobs/hello world.mjs" "two words" plain`)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(root, "jobs", "hello world.mjs")
	want := []string{"/tools/node", wantPath, "two words", "plain"}
	if command.Mode != "task" || command.Shell || command.WorkingDir != filepath.Dir(wantPath) || strings.Join(command.Args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("unexpected direct task command: %#v", command)
	}
	if command.Display != "/tools/node "+quotePOSIX(wantPath)+" 'two words' plain" {
		t.Fatalf("arguments were not shell-quoted for display: %q", command.Display)
	}
}

func TestBuildMixedCommandExpandsTaskAndKeepsShellLines(t *testing.T) {
	builder, root := testBuilder(t, Config{})
	command, err := builder.Build("echo start\r\ntask jobs/hello world.mjs 'two words'\r\necho done")
	if err == nil {
		t.Fatal("unquoted script path with spaces should not be split into a valid task")
	}
	if errorCode(t, err) != "script_not_found" {
		t.Fatalf("unexpected malformed task error: %v", err)
	}

	command, err = builder.Build("echo start\n task 'jobs/hello world.mjs' 'two words'\necho done")
	if err != nil {
		t.Fatal(err)
	}
	want := "echo start\n/tools/node " + quotePOSIX(filepath.Join(root, "jobs", "hello world.mjs")) + " 'two words'\necho done"
	if command.Mode != "mixed" || !command.Shell || command.WorkingDir != root || command.Args[0] != "/tools/sh" || command.Args[1] != "-c" || command.Args[2] != want || command.Display != want {
		t.Fatalf("unexpected mixed command: %#v", command)
	}
}

func TestBuildRejectsMalformedOrUnsupportedTaskInputs(t *testing.T) {
	builder, _ := testBuilder(t, Config{})
	tests := []struct {
		name string
		line string
		code string
	}{
		{name: "missing path", line: "task", code: "task_path_required"},
		{name: "unclosed quote", line: `task "hello.py`, code: "command_parse"},
		{name: "unknown suffix", line: "task demo.unknown", code: "unsupported_script_type"},
		{name: "disabled type", line: "task hello.py", code: "script_type_disabled"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := Config{}
			if test.code == "script_type_disabled" {
				config.EnabledTypes = map[string]bool{"py": false}
			}
			target, _ := testBuilder(t, config)
			_, err := target.Build(test.line)
			if got := errorCode(t, err); got != test.code {
				t.Fatalf("error code = %q; want %q (%v)", got, test.code, err)
			}
		})
	}
	_, err := builder.Build("task hello.py")
	if err != nil {
		t.Fatal("fixture Python task should resolve", err)
	}
	_, err = builder.Build(`task "file'name.lua"`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(builderDisplay(t, builder, `task "file'name.lua"`), `file'\''name.lua`) {
		t.Fatal("single quote in a path was not escaped for POSIX shell display")
	}
}

func TestBuildReportsAbsolutePathMigrationAndRejectsRootEscape(t *testing.T) {
	builder, root := testBuilder(t, Config{})
	inside := filepath.Join(root, "hello.py")
	command, err := builder.Build("task " + inside)
	if err != nil {
		t.Fatal(err)
	}
	if len(command.Diagnostics) != 1 || command.Diagnostics[0].Code != "legacy_absolute_path" {
		t.Fatalf("absolute path migration diagnostic missing: %#v", command.Diagnostics)
	}
	outside := filepath.Join(t.TempDir(), "outside.py")
	if err := os.WriteFile(outside, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = builder.Build("task " + outside)
	if got := errorCode(t, err); got != "absolute_path_requires_migration" {
		t.Fatalf("external absolute path error = %q (%v)", got, err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.py")); err != nil {
		t.Fatal(err)
	}
	_, err = builder.Build("task escape.py")
	if got := errorCode(t, err); got != "script_path_outside_root" {
		t.Fatalf("symlink escape error = %q (%v)", got, err)
	}
}

func TestBuildMapsScriptTypeAliasesAndRunnerOverrides(t *testing.T) {
	builder, root := testBuilder(t, Config{Runners: map[string]string{"ts": "/custom/tsx", "jar": "/custom/java"}})
	command, err := builder.Build("task types/demo.cts arg")
	if err != nil {
		t.Fatal(err)
	}
	if command.Args[0] != "/custom/tsx" || command.Args[1] != filepath.Join(root, "types", "demo.cts") || command.Args[2] != "arg" {
		t.Fatalf("TypeScript alias/override was not applied: %#v", command.Args)
	}
	command, err = builder.Build("task demo.jar")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(command.Args, "\x00") != strings.Join([]string{"/custom/java", "-jar", filepath.Join(root, "demo.jar")}, "\x00") {
		t.Fatalf("Jar runner mapping was not applied: %#v", command.Args)
	}
	missing, _ := testBuilder(t, Config{LookPath: func(string) (string, error) { return "", errors.New("missing") }})
	_, err = missing.Build("task hello.py")
	if got := errorCode(t, err); got != "missing_runner" {
		t.Fatalf("missing runner error = %q (%v)", got, err)
	}
}

func TestFLSKillCompatibilityIsExplicitAndCoversLegacyFlags(t *testing.T) {
	builder, _ := testBuilder(t, Config{})
	_, err := builder.Build("fls_kill -d 1234")
	if got := errorCode(t, err); got != "fls_kill_compatibility_disabled" {
		t.Fatalf("disabled compatibility error = %q (%v)", got, err)
	}
	builder, _ = testBuilder(t, Config{FLSKillCompatibility: true})
	command, err := builder.Build("fls_kill -p 3000 -f app.js -n apiService -d 1234")
	if err != nil {
		t.Fatal(err)
	}
	if !command.Shell || !strings.Contains(command.Args[2], "-p|--port") || !strings.Contains(command.Args[2], "-f|--file") || !strings.Contains(command.Args[2], "-n|--name") || !strings.Contains(command.Args[2], "-d|--pid") {
		t.Fatalf("legacy kill arguments were not included in compatibility shell: %#v", command)
	}
	windows, _ := testBuilder(t, Config{GOOS: "windows", FLSKillCompatibility: true})
	_, err = windows.Build("fls_kill -d 1234")
	if got := errorCode(t, err); got != "fls_kill_unsupported_platform" {
		t.Fatalf("Windows compatibility error = %q (%v)", got, err)
	}
	darwin, _ := testBuilder(t, Config{GOOS: "darwin", FLSKillCompatibility: true})
	_, err = darwin.Build("fls_kill -d invalid")
	if got := errorCode(t, err); got != "fls_kill_unsupported_platform" {
		t.Fatalf("macOS compatibility error = %q (%v)", got, err)
	}
	android, _ := testBuilder(t, Config{GOOS: "android", FLSKillCompatibility: true})
	if _, err = android.Build("fls_kill -d invalid"); err != nil {
		t.Fatalf("Termux compatibility should be available on Android: %v", err)
	}
}

func TestFLSKillFlagsAreParsedWithoutTouchingHostProcesses(t *testing.T) {
	builder, _ := testBuilder(t, Config{FLSKillCompatibility: true})
	command, err := builder.Build("fls_kill -p 3000 -f /tmp/fixture -n fixture-process -d invalid")
	if err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	for _, name := range []string{"fuser", "lsof", "pgrep", "ss", "netstat", "sort", "grep", "sed", "awk", "cut"} {
		path := filepath.Join(fakeBin, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is unavailable")
	}
	process := exec.Command(shell, "-c", command.Args[len(command.Args)-1])
	process.Env = append(os.Environ(), "PATH="+fakeBin)
	output, err := process.CombinedOutput()
	if err != nil {
		t.Fatalf("controlled fls_kill invocation failed: %v: %s", err, output)
	}
	if !strings.Contains(string(output), "no matching process") {
		t.Fatalf("controlled fls_kill did not complete without a process match: %s", output)
	}
}

func TestCommandQuoting(t *testing.T) {
	if got, want := quotePOSIX("a'b"), `'a'\''b'`; got != want {
		t.Fatalf("POSIX quote = %q; want %q", got, want)
	}
	if got, want := quoteWindows(`two words\`), `"two words\\"`; got != want {
		t.Fatalf("Windows quote = %q; want %q", got, want)
	}
}

func builderDisplay(t *testing.T, builder *Builder, input string) string {
	t.Helper()
	command, err := builder.Build(input)
	if err != nil {
		t.Fatal(err)
	}
	return command.Display
}
