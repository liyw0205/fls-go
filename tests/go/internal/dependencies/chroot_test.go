package dependencies

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type stubChroot struct {
	active   bool
	commands map[string]string
	outputs  map[string]string
	recorded []string
}

func (s *stubChroot) Configured() bool { return true }
func (s *stubChroot) Active() bool     { return s.active }
func (s *stubChroot) LookPathIn(name string) (string, error) {
	if path, ok := s.commands[name]; ok {
		return path, nil
	}
	return "", errors.New("not found in chroot")
}
func (s *stubChroot) WrapCommand(cwd string, args ...string) ([]string, error) {
	return append([]string{"chroot", "/data/adb/fls-go-native/rootfs", cwd}, args...), nil
}
func (s *stubChroot) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if out, ok := s.outputs[strings.Join(args, " ")]; ok {
		return []byte(out), nil
	}
	return nil, errors.New("unexpected chroot run: " + strings.Join(args, " "))
}
func (s *stubChroot) RecordRuntime(name string) error {
	s.recorded = append(s.recorded, name)
	return nil
}

func TestDetectRuntimeUsesChrootEnvironmentWhenActive(t *testing.T) {
	spec := runtimeSpecs()[0]
	if spec.name != "python" {
		t.Fatalf("fixture expects Python first, got %s", spec.name)
	}
	service := &Service{chroot: &stubChroot{active: true,
		commands: map[string]string{"python3": "/usr/bin/python3"},
		outputs:  map[string]string{"/usr/bin/python3 --version": "Python 3.13.5"}}}
	got := service.detectRuntime(context.Background(), spec)
	if got.Status != "available" || got.Command != "/usr/bin/python3" || !strings.Contains(got.Version, "3.13.5") {
		t.Fatalf("chroot Python detection failed: %#v", got)
	}
	if !strings.Contains(got.Reason, "chroot") {
		t.Fatalf("detection must disclose the chroot source: %#v", got)
	}
}

func TestRuntimeInstallRoutesThroughChrootPackageManager(t *testing.T) {
	service := &Service{chroot: &stubChroot{active: true, commands: map[string]string{
		"python3": "/usr/bin/python3", "apt-get": "/usr/bin/apt-get"}}}
	args, display, err := service.runtimeInstallCommand("python")
	if err != nil {
		t.Fatal(err)
	}
	if args[0] != "chroot" || !strings.Contains(strings.Join(args, " "), "apt-get") || !strings.Contains(display, "chroot") {
		t.Fatalf("Python install must execute apt inside the chroot: %v (%s)", args, display)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "python3 python3-pip python3-venv") {
		t.Fatalf("locked Debian package set missing: %s", joined)
	}
	// A runtime without an in-chroot package manager cannot silently fall
	// back to the Android host; it must ask for the runtime environment.
	withoutManager := &Service{chroot: &stubChroot{active: true, commands: map[string]string{"python3": "/usr/bin/python3"}}}
	if _, _, err := withoutManager.runtimeInstallCommand("python"); err == nil {
		t.Fatal("install claimed success without a package manager inside the rootfs")
	}
}

func TestTypeScriptInstallsViaChrootNpm(t *testing.T) {
	service := &Service{chroot: &stubChroot{active: true, commands: map[string]string{"npm": "/usr/bin/npm", "apt-get": "/usr/bin/apt-get"}}}
	args, display, err := service.runtimeInstallCommand("typescript")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "npm install -g tsx ts-node typescript") || !strings.Contains(display, "chroot") {
		t.Fatalf("TypeScript must install through chroot npm: %v (%s)", args, display)
	}
}

func TestPackageInventoryReadsChrootPython(t *testing.T) {
	service := &Service{chroot: &stubChroot{active: true, commands: map[string]string{"python3": "/usr/bin/python3"},
		outputs: map[string]string{`/usr/bin/python3 -m pip list --format=json --disable-pip-version-check`: `[{"name":"requests","version":"2.32.3"}]`}}}
	python, viaChroot, err := service.findPython()
	if err != nil || python != "/usr/bin/python3" || !viaChroot {
		t.Fatalf("findPython must prefer the chroot interpreter: %v %v %v", python, viaChroot, err)
	}
	page, err := service.Packages(context.Background(), 1, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Items[0].Name != "requests" {
		t.Fatalf("chroot pip inventory lost rows: %#v", page)
	}
}

func TestInactiveChrootKeepsHostBehaviour(t *testing.T) {
	service := &Service{chroot: &stubChroot{active: false, commands: map[string]string{"apt-get": "/usr/bin/apt-get"}}}
	if service.chrootActive() {
		t.Fatal("inactive chroot must not route runtime work")
	}
	python, viaChroot, _ := service.findPython()
	if viaChroot {
		t.Fatal("host Python resolution must not report chroot")
	}
	_ = python
}
