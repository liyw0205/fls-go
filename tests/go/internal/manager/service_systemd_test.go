//go:build linux

package manager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func systemdFixture(t *testing.T) (*Installation, string) {
	t.Helper()
	root := t.TempDir()
	programRoot := filepath.Join(root, "opt", "fls-go")
	dataDir := filepath.Join(root, "var", "lib", "fls-go")
	unitDir := filepath.Join(root, "etc", "systemd", "system")
	if err := os.MkdirAll(filepath.Dir(programRoot), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		t.Fatal(err)
	}
	return &Installation{ID: strings.Repeat("a", 32), Root: programRoot, Data: dataDir, ServiceUID: 1001, ServiceGID: 1002, ServiceUser: "flsuser"}, unitDir
}

type fakeSystemd struct {
	loaded, enabled, active bool
}

func systemdFixtureRunner(t *testing.T, installation *Installation, unitDir string) (systemctlRunner, *[]string, *fakeSystemd) {
	t.Helper()
	var calls []string
	state := &fakeSystemd{}
	runner := func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) == 0 {
			t.Fatal("empty systemctl invocation")
		}
		calls = append(calls, args[0])
		switch args[0] {
		case "daemon-reload":
			_, err := os.Lstat(filepath.Join(unitDir, systemdUnit))
			state.loaded = err == nil
		case "show":
			if !state.loaded {
				return []byte("LoadState=not-found\nActiveState=inactive\nUnitFileState=disabled\n"), nil
			}
			serviceState := "inactive"
			if state.active {
				serviceState = "active"
			}
			unitState := "disabled"
			if state.enabled {
				unitState = "enabled"
			}
			executable := filepath.Join(installation.Root, "current", "fls-go")
			return []byte("LoadState=loaded\nActiveState=" + serviceState + "\nUnitFileState=" + unitState +
				"\nFragmentPath=" + filepath.Join(unitDir, systemdUnit) + "\nDropInPaths=\nUser=" + installation.ServiceUser +
				"\nGroup=" + fmt.Sprint(installation.ServiceGID) + "\nWorkingDirectory=" + installation.Data +
				"\nExecStart={ path=" + executable + " ; argv[]=" + executable + " serve --data-dir " + installation.Data + " ; ignore_errors=no }\n"), nil
		case "enable":
			state.enabled = true
		case "disable":
			state.enabled = false
		case "start":
			state.active = true
		case "stop":
			state.active = false
		default:
			t.Fatalf("unexpected systemctl action %q", args[0])
		}
		return nil, nil
	}
	return runner, &calls, state
}

func TestSystemdServiceInstallAndUninstallAreBoundToTheInstallation(t *testing.T) {
	installation, unitDir := systemdFixture(t)
	runner, calls, state := systemdFixtureRunner(t, installation, unitDir)
	ownerUID := uint32(os.Getuid())
	result, code := installSystemdService(ServiceResult{Action: "install"}, runner, unitDir, installation, ownerUID)
	if code != 0 || !result.Installed || !result.Enabled || result.State != "inactive" {
		t.Fatal(result, code)
	}
	unit, err := os.ReadFile(filepath.Join(unitDir, systemdUnit))
	if err != nil || string(unit) != systemdUnitContents(installation) {
		t.Fatal("registered unit did not preserve the installation identity", err)
	}
	if mode := fileMode(t, filepath.Join(unitDir, systemdUnit)); mode != 0644 {
		t.Fatalf("unit mode=%o", mode)
	}
	if !reflect.DeepEqual(*calls, []string{"daemon-reload", "show", "enable", "show"}) {
		t.Fatal(*calls)
	}
	*calls = nil
	state.active = true
	result, code = uninstallSystemdService(ServiceResult{Action: "uninstall"}, runner, unitDir, installation, ownerUID)
	if code != 0 || result.Installed || result.Enabled || result.State != "not_installed" {
		t.Fatal(result, code)
	}
	if _, err := os.Lstat(filepath.Join(unitDir, systemdUnit)); !os.IsNotExist(err) {
		t.Fatal("verified unit was not removed", err)
	}
	if !reflect.DeepEqual(*calls, []string{"show", "show", "stop", "show", "disable", "daemon-reload", "show"}) {
		t.Fatal(*calls)
	}
}

func TestSystemdServiceRegistrationRefusesAnUnownedUnit(t *testing.T) {
	installation, unitDir := systemdFixture(t)
	path := filepath.Join(unitDir, systemdUnit)
	if err := os.WriteFile(path, []byte("[Service]\nExecStart=/usr/bin/other\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runner, calls, _ := systemdFixtureRunner(t, installation, unitDir)
	result, code := installSystemdService(ServiceResult{Action: "install"}, runner, unitDir, installation, uint32(os.Getuid()))
	if code != 4 || result.State != "not_managed" || result.Error == "" || len(*calls) != 0 {
		t.Fatal(result, code, *calls)
	}
	unit, err := os.ReadFile(path)
	if err != nil || string(unit) != "[Service]\nExecStart=/usr/bin/other\n" {
		t.Fatal("unowned unit was changed", err)
	}
}

func TestSystemdIdentityRejectsDropInsAndPrivilegeChanges(t *testing.T) {
	installation, unitDir := systemdFixture(t)
	executable := filepath.Join(installation.Root, "current", "fls-go")
	state := map[string]string{
		"FragmentPath":     filepath.Join(unitDir, systemdUnit),
		"DropInPaths":      "",
		"User":             installation.ServiceUser,
		"Group":            fmt.Sprint(installation.ServiceGID),
		"WorkingDirectory": installation.Data,
		"ExecStart":        "{ path=" + executable + " ; argv[]=" + executable + " serve --data-dir " + installation.Data + " ; ignore_errors=no }",
	}
	if !matchesSystemdIdentity(state, unitDir, installation) {
		t.Fatal("valid systemd registration was rejected")
	}
	for key, value := range map[string]string{"DropInPaths": "/etc/systemd/system/fls-go.service.d/override.conf", "User": "root", "Group": "0", "WorkingDirectory": "/"} {
		original := state[key]
		state[key] = value
		if matchesSystemdIdentity(state, unitDir, installation) {
			t.Fatalf("accepted systemd identity override %s=%q", key, value)
		}
		state[key] = original
	}
}

func TestSystemdServiceUninstallFinishesRemovalAfterUnitFileWasDeleted(t *testing.T) {
	installation, unitDir := systemdFixture(t)
	runner, calls, state := systemdFixtureRunner(t, installation, unitDir)
	ownerUID := uint32(os.Getuid())
	if result, code := installSystemdService(ServiceResult{Action: "install"}, runner, unitDir, installation, ownerUID); code != 0 || !result.Enabled {
		t.Fatal(result, code)
	}
	state.active = true
	if err := os.Remove(filepath.Join(unitDir, systemdUnit)); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	result, code := uninstallSystemdService(ServiceResult{Action: "uninstall"}, runner, unitDir, installation, ownerUID)
	if code != 0 || result.Installed || result.Enabled || result.State != "not_installed" {
		t.Fatal(result, code)
	}
	if !reflect.DeepEqual(*calls, []string{"show", "show", "stop", "show", "disable", "daemon-reload", "show"}) {
		t.Fatal(*calls)
	}
}

func TestSystemdUnitDirectoryMustHaveExpectedOwner(t *testing.T) {
	installation, unitDir := systemdFixture(t)
	runner, calls, _ := systemdFixtureRunner(t, installation, unitDir)
	result, code := installSystemdService(ServiceResult{Action: "install"}, runner, unitDir, installation, ^uint32(0))
	if code != 5 || result.Error == "" || len(*calls) != 0 {
		t.Fatal(result, code, *calls)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}
