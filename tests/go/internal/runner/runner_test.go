package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
	if options.GOOS == "" {
		options.GOOS = "linux"
	}
	if options.LookPath == nil {
		options.LookPath = func(name string) (string, error) {
			if filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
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

func TestTaskWrapperOptionsNeverReachInterpreter(t *testing.T) {
	builder, root := testBuilder(t, Config{})
	for _, line := range []string{`task -l -m 20 hello.py now -- now desi "a b"`, `task hello.py conc TEST 2 1 -- now desi "a b"`, `task hello.py desi TEST 1 -- now desi "a b"`, `task hello.py -- now desi "a b"`} {
		command, err := builder.Build(line)
		if err != nil || strings.Join(command.Args, "|") != "/tools/python3|"+filepath.Join(root, "hello.py")+"|now|desi|a b" {
			t.Fatal(line, command.Args, err)
		}
	}
	for _, line := range []string{`task -m nope hello.py`, `task hello.py desi`, `task hello.py conc X $(bad)`, "echo before\ntask hello.py conc TEST 1"} {
		if _, err := builder.Build(line); err == nil {
			t.Fatalf("unexpectedly accepted %q", line)
		}
	}
}

func TestWindowsTaskPolicyEvenWithExplicitRunnerAndRestoredSettings(t *testing.T) {
	// Windows panels are retired: .ps1/.bat/.cmd stay viewable and editable but
	// the runner rejects them on every host, even with explicit runner
	// overrides and script types restored from old settings.
	for _, goos := range []string{"linux", "android", "windows"} {
		builder, root := testBuilder(t, Config{GOOS: goos, EnabledTypes: map[string]bool{"ps1": true, "bat": true}, Runners: map[string]string{"ps1": "pwsh", "bat": "cmd.exe"}})
		for _, name := range []string{"demo.PS1", "demo.bat", "demo.cmd"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := builder.Build("task " + name); err == nil || errorCode(t, err) != "unsupported_platform" {
				t.Fatalf("%s on %s: %v", name, goos, err)
			}
		}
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
	command, err := builder.Build("task " + quotePOSIX(inside))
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
	_, err = builder.Build("task " + quotePOSIX(outside))
	if got := errorCode(t, err); got != "absolute_path_requires_migration" {
		t.Fatalf("external absolute path error = %q (%v)", got, err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.py")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires a suitable Windows privilege")
		}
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

func TestFLSKillCompatibilityDefaultsOnSupportedPlatformsAndCoversLegacyFlags(t *testing.T) {
	builder, _ := testBuilder(t, Config{GOOS: "linux"})
	if _, err := builder.Build("fls_kill -d 1234"); err != nil {
		t.Fatalf("Linux compatibility should be available by default: %v", err)
	}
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
	android, _ := testBuilder(t, Config{GOOS: "android"})
	if _, err = android.Build("fls_kill -d invalid"); err != nil {
		t.Fatalf("Termux compatibility should be available on Android: %v", err)
	}
}

func TestFLSKillFlagsAreParsedWithoutTouchingHostProcesses(t *testing.T) {
	builder, _ := testBuilder(t, Config{GOOS: "linux", FLSKillCompatibility: true})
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, shell, "-c", "kill() { exit 99; }\n"+command.Args[len(command.Args)-1])
	process.Env = append(os.Environ(), "PATH="+fakeBin)
	output, err := process.CombinedOutput()
	if err != nil {
		t.Fatalf("controlled fls_kill invocation failed: %v: %s", err, output)
	}
	if !strings.Contains(string(output), "no matching process") {
		t.Fatalf("controlled fls_kill did not complete without a process match: %s", output)
	}
}

func TestFLSKillTargetsAndGuardsWithMockedSignals(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is unavailable")
	}
	// All lookups and signals are shell functions, so no host PID is touched.
	setup := `fuser() { echo 2000000001; }
lsof() { echo 2000000002; }
pgrep() { echo 2000000003; }
ss() { :; }
netstat() { :; }
kill() { echo "signal $*" >> "$TRACE"; }
sleep() { :; }
`
	for _, input := range []string{"-p 3000", "-f fixture", "-n fixture", "-d 2000000004", "-d 0 -d 000 -d 1 -d 01 -d 00$$ -d 00${PPID:-1} -d 999999999999999999999"} {
		t.Run(input, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "trace")
			if err := os.WriteFile(trace, nil, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, shell, "-c", setup+flsKillFunction+"\nfls_kill "+input)
			cmd.Env = append(os.Environ(), "TRACE="+trace)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("controlled invocation failed: %v: %s", err, output)
			}
			signals, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(input, "-d 0") {
				if len(signals) != 0 {
					t.Fatalf("protected PID reached kill: %s", signals)
				}
			} else if !strings.Contains(string(signals), "signal -TERM 200000000") || !strings.Contains(string(signals), "signal -KILL 200000000") {
				t.Fatalf("both cleanup phases must target the fixture: %s / %s", output, signals)
			}
		})
	}
	for _, input := range []string{"", "--help", "-h", "-p 0", "-p 65536", "-p invalid", "-f"} {
		t.Run(input, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, shell, "-c", "kill() { exit 99; }\n"+flsKillFunction+"\nfls_kill "+input)
			output, err := cmd.CombinedOutput()
			if input == "" || input == "--help" || input == "-h" {
				if err != nil || !strings.Contains(string(output), "PORT") {
					t.Fatalf("help failed: %v: %s", err, output)
				}
			} else if err == nil {
				t.Fatalf("invalid flags succeeded: %s", output)
			}
		})
	}
}

func TestLegacyQuotedArgumentsAndTrailingNewline(t *testing.T) {
	builder, _ := testBuilder(t, Config{})
	command, err := builder.Build("task hello.py \"a\\q\" \"\\$VAR\" \"\\\\\" '' ab\"cd\"\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`a\q`, `\$VAR`, `\`, "", "abcd"}
	if command.Shell || strings.Join(command.Args[2:], "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("legacy argument mismatch: %#v", command)
	}
}

func TestFLSKillPortFallbackParsesExactPortAndAllPIDs(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is unavailable")
	}
	trace := filepath.Join(t.TempDir(), "trace")
	if err := os.WriteFile(trace, nil, 0600); err != nil {
		t.Fatal(err)
	}
	setup := `fuser() { :; }
lsof() { :; }
ss() {
    echo 'LISTEN 0 128 [::]:3000 [::]:* users:(("fixture",pid=2000000001,fd=1),("fixture",pid=2000000002,fd=2))'
    echo 'LISTEN 0 128 0.0.0.0:13000 0.0.0.0:* users:(("other",pid=2000000099,fd=1))'
}
netstat() {
    echo 'tcp 0 0 0.0.0.0:3000 0.0.0.0:* LISTEN 2000000003/fixture'
    echo 'tcp 0 0 0.0.0.0:30001 0.0.0.0:* LISTEN 2000000098/other'
}
kill() { echo "$*" >> "$TRACE"; }
sleep() { :; }
`
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-c", setup+flsKillFunction+"\nfls_kill -p 3000")
	cmd.Env = append(os.Environ(), "TRACE="+trace)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("port lookup failed: %v: %s", err, output)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{"2000000001", "2000000002", "2000000003"} {
		if !strings.Contains(string(data), "-TERM "+pid) || !strings.Contains(string(data), "-KILL "+pid) {
			t.Fatalf("fixture PID %s was not cleaned: %s", pid, data)
		}
	}
	if strings.Contains(string(data), "200000009") {
		t.Fatalf("unrelated port matched: %s", data)
	}
}

func TestBuilderOwnsConfigMaps(t *testing.T) {
	config := Config{EnabledTypes: map[string]bool{"py": true}, Runners: map[string]string{"py": "/custom/python"}}
	builder, _ := testBuilder(t, config)
	config.EnabledTypes["py"] = false
	config.Runners["py"] = "/changed/python"
	command, err := builder.Build("task hello.py")
	if err != nil || command.Args[0] != "/custom/python" {
		t.Fatalf("external config mutation affected builder: %#v / %v", command, err)
	}
}

func TestBuildWithEnabledTypesUsesImmutableAliasAwarePolicy(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.mjs"), []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	builder, err := New(Config{ScriptRoot: root, GOOS: "linux", LookPath: func(string) (string, error) { return "/bin/runner", nil }})
	if err != nil {
		t.Fatal(err)
	}
	policy := map[string]bool{"js": false}
	if _, err := builder.BuildWithEnabledTypes("task hello.mjs", policy); err == nil {
		t.Fatal("disabled alias type was accepted")
	}
	policy["js"] = true
	if _, err := builder.BuildWithEnabledTypes("task hello.mjs", policy); err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Build("task hello.mjs"); err != nil {
		t.Fatal("snapshot mutated shared builder", err)
	}
}

func TestPOSIXCommandQuoting(t *testing.T) {
	if got, want := quotePOSIX("a'b"), `'a'\''b'`; got != want {
		t.Fatalf("POSIX quote = %q; want %q", got, want)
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
