package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubEnvironment struct {
	paths map[string]string
}

func (s *stubEnvironment) Active() bool { return true }

func (s *stubEnvironment) LookPathIn(name string) (string, error) {
	if path, ok := s.paths[name]; ok {
		return path, nil
	}
	return "", errors.New("missing in chroot")
}

func (s *stubEnvironment) WrapCommand(cwd string, args ...string) ([]string, error) {
	return append([]string{"CHROOT", "/data/adb/fls-go-native/rootfs", "CWD=" + cwd}, args...), nil
}

func newChrootBuilder(t *testing.T, env *stubEnvironment) *Builder {
	t.Helper()
	root := t.TempDir()
	script := filepath.Join(root, "job.py")
	if err := os.WriteFile(script, []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	builder, err := New(Config{ScriptRoot: root, GOOS: "linux", Chroot: func() ChrootEnvironment { return env }})
	if err != nil {
		t.Fatal(err)
	}
	return builder
}

func TestTaskRunsInterpreterInsideChroot(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "job.py")
	if err := os.WriteFile(script, []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	builder, err := New(Config{ScriptRoot: root, GOOS: "linux", Chroot: func() ChrootEnvironment {
		return &stubEnvironment{paths: map[string]string{"python3": "/usr/bin/python3"}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	command, err := builder.Build("task " + script)
	if err != nil {
		t.Fatal(err)
	}
	if command.Args[0] != "CHROOT" || !strings.Contains(strings.Join(command.Args, " "), "/usr/bin/python3 "+script) {
		t.Fatalf("task argv must run through chroot: %v", command.Args)
	}
	if strings.Contains(command.Display, "CHROOT") {
		t.Fatalf("display should stay readable: %s", command.Display)
	}
	if !strings.Contains(strings.Join(command.Args, " "), "CWD="+root) {
		t.Fatalf("wrapped command must carry the working directory: %v", command.Args)
	}
}

func TestChrootResolverDoesNotFallBackToHost(t *testing.T) {
	builder := newChrootBuilder(t, &stubEnvironment{paths: map[string]string{}})
	if _, err := builder.Build("task " + filepath.Join(builder.root, "job.py")); err == nil {
		t.Fatal("missing in-chroot interpreter must not silently use the host PATH")
	} else if !strings.Contains(err.Error(), "Linux 运行环境") {
		t.Fatalf("error should point at the runtime page: %v", err)
	}
}

func TestMixedCommandWrapsOnceAndNestsTaskLinesUnwrapped(t *testing.T) {
	builder := newChrootBuilder(t, &stubEnvironment{paths: map[string]string{"sh": "/bin/sh", "python3": "/usr/bin/python3"}})
	command, err := builder.Build("echo start\ntask " + filepath.Join(builder.root, "job.py") + " --flag")
	if err != nil {
		t.Fatal(err)
	}
	if command.Args[0] != "CHROOT" {
		t.Fatalf("mixed shell must run inside chroot: %v", command.Args)
	}
	joined := strings.Join(command.Args, " ")
	if strings.Count(joined, "CHROOT") != 1 {
		t.Fatalf("nested task line must not double-wrap: %v", command.Args)
	}
	if !strings.Contains(joined, "/usr/bin/python3") || !strings.Contains(joined, "/bin/sh -c") {
		t.Fatalf("inner task must keep in-chroot interpreter paths: %s", joined)
	}
}

func TestHostBehaviourUnchangedWithoutChroot(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "job.sh")
	if err := os.WriteFile(script, []byte("echo ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := map[string]string{"bash": "/bin/bash"}
	builder, err := New(Config{ScriptRoot: root, GOOS: "linux",
		LookPath: func(name string) (string, error) {
			if path, ok := host[name]; ok {
				return path, nil
			}
			return "", errors.New("not found")
		}})
	if err != nil {
		t.Fatal(err)
	}
	command, err := builder.Build("task " + script)
	if err != nil {
		t.Fatal(err)
	}
	if command.Args[0] != "/bin/bash" {
		t.Fatalf("host lookups must stay untouched without a chroot: %v", command.Args)
	}
}

type envStubEnvironment struct {
	stubEnvironment
	cwd string
	env []string
}

func (s *envStubEnvironment) WrapCommandEnv(cwd string, env []string, args ...string) ([]string, error) {
	s.cwd, s.env = cwd, append([]string(nil), env...)
	return append([]string{"CHROOT-ENV", "CWD=" + cwd}, args...), nil
}

func TestChrootReceivesTaskEnvironmentWhenSupported(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "job.py")
	if err := os.WriteFile(script, []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &envStubEnvironment{stubEnvironment: stubEnvironment{paths: map[string]string{"python3": "/usr/bin/python3"}}}
	builder, err := New(Config{ScriptRoot: root, GOOS: "linux", Chroot: func() ChrootEnvironment { return env }})
	if err != nil {
		t.Fatal(err)
	}
	command, err := builder.BuildWithEnvironment("task "+script, nil, []string{"MY_TASK_VAR=value", "FLS_NOTIFY_TOKEN=token-value", "FLS_NOTIFY_URL=http://127.0.0.1/run-notify"})
	if err != nil {
		t.Fatal(err)
	}
	if command.Args[0] != "CHROOT-ENV" {
		t.Fatalf("environment-aware wrapper not used: %v", command.Args)
	}
	if env.cwd != root || len(env.env) != 3 || env.env[0] != "MY_TASK_VAR=value" {
		t.Fatal("chroot did not receive the run environment", env.cwd, env.env)
	}
	// The non-extension stub still works unchanged.
	plain := &stubEnvironment{paths: map[string]string{"python3": "/usr/bin/python3"}}
	builder, err = New(Config{ScriptRoot: root, GOOS: "linux", Chroot: func() ChrootEnvironment { return plain }})
	if err != nil {
		t.Fatal(err)
	}
	if command, err := builder.BuildWithEnvironment("task "+script, nil, []string{"MY_TASK_VAR=value"}); err != nil || command.Args[0] != "CHROOT" {
		t.Fatalf("legacy chroot wrapper broken: %v %v", command, err)
	}
}
