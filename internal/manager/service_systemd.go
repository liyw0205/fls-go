//go:build linux

package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"fls-go/internal/platform"
	"golang.org/x/sys/unix"
)

const systemdUnitDirectory = "/etc/systemd/system"

func nativeServiceAvailable() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

func runSystemctl(ctx context.Context, args ...string) ([]byte, error) {
	const systemctl = "/usr/bin/systemctl"
	info, err := os.Stat(systemctl)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return nil, exec.ErrNotFound
	}
	return exec.CommandContext(ctx, systemctl, append([]string{"--system"}, args...)...).CombinedOutput()
}

func controlNativeService(result ServiceResult) (ServiceResult, int) {
	result.Service = "systemd:" + systemdUnit
	if !nativeServiceAvailable() {
		result.State = "unsupported"
		result.Error = "systemd is not available"
		return result, 4
	}
	paths, err := SystemPaths()
	if err != nil {
		result.State = "unsupported"
		result.Error = err.Error()
		return result, 4
	}
	if _, err := os.Lstat(paths.Root); errors.Is(err, os.ErrNotExist) {
		result.State = "not_installed"
		if result.Action == "status" || result.Action == "uninstall" {
			return result, 0
		}
		result.Error = "no verified Linux system installation is available"
		return result, 4
	} else if err != nil {
		result.State = "failed"
		result.Error = "could not inspect the Linux system installation"
		return result, 3
	}
	paths, err = installedPaths(paths, runtime.GOOS+"_"+runtime.GOARCH, true)
	if err != nil {
		result.State = "failed"
		result.Error = "Linux system installation identity is invalid"
		return result, 3
	}
	installation, err := readInstallation(paths.Root, runtime.GOOS+"_"+runtime.GOARCH, paths.Bin)
	if err != nil || installation == nil || installation.Current == nil || !installation.System || validateSystemServiceIdentity(installation.ServiceUser, installation.ServiceUID, installation.ServiceGID) != nil {
		result.State = "failed"
		result.Error = "Linux system installation identity is invalid"
		return result, 3
	}
	if result.Action != "status" && !systemAdministrator() {
		result.State = "failed"
		result.Error = "system service changes require root privileges"
		return result, 5
	}
	runner := systemctlRunner(runSystemctl)
	if result.Action == "install" {
		return installSystemdService(result, runner, systemdUnitDirectory, installation, 0)
	}
	if result.Action == "uninstall" {
		return uninstallSystemdService(result, runner, systemdUnitDirectory, installation, 0)
	}
	executable := filepath.Join(paths.Root, "current", "fls-go")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, err := readSystemdState(runner, ctx)
	if err != nil {
		result.State = "unknown"
		result.Error = "could not verify the effective systemd unit"
		return result, 6
	}
	unitMatches, unitErr := systemdUnitFileMatches(systemdUnitDirectory, installation, 0)
	if state["LoadState"] != "loaded" {
		if errors.Is(unitErr, os.ErrNotExist) {
			result.State = "not_installed"
			if result.Action == "status" {
				return result, 0
			}
			result.Error = "fls-go system service is not installed"
			return result, 4
		}
		result.State = "unknown"
		result.Error = "systemd unit file exists but is not loaded"
		return result, 6
	}
	if unitErr != nil || !unitMatches || !matchesSystemdIdentity(state, systemdUnitDirectory, installation) {
		result.State = "not_managed"
		result.Error = "effective systemd unit does not match this installation identity"
		if result.Action == "status" {
			return result, 0
		}
		return result, 4
	}
	return controlSystemd(result, runner, executable, installation.Data)
}

func systemdUnitFileMatches(directory string, installation *Installation, ownerUID uint32) (bool, error) {
	root, err := openSystemdUnitRoot(directory, ownerUID)
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Lstat(systemdUnit)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 || !ownedBy(info, ownerUID) {
		return false, nil
	}
	data, err := readRootFile(root, systemdUnit, 32<<10)
	return err == nil && string(data) == systemdUnitContents(installation), err
}

func matchesSystemdIdentity(state map[string]string, directory string, installation *Installation) bool {
	return state["FragmentPath"] == filepath.Join(directory, systemdUnit) &&
		state["DropInPaths"] == "" && state["User"] == installation.ServiceUser &&
		state["Group"] == fmt.Sprint(installation.ServiceGID) &&
		state["WorkingDirectory"] == installation.Data &&
		matchesSystemdCommand(state["ExecStart"], filepath.Join(installation.Root, "current", "fls-go"), installation.Data)
}

func systemdUnitContents(installation *Installation) string {
	return fmt.Sprintf(`# Managed by fls-go instance %s; do not edit.
[Unit]
Description=FLS Go
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%d
WorkingDirectory=%s
Environment=HOME=%s
Environment=FLS_GO_SERVICE_MODE=systemd
ExecStart=%s serve --data-dir %s
Restart=on-failure
RestartSec=5
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ReadWritePaths=%s

[Install]
WantedBy=multi-user.target
	`, installation.ID, installation.ServiceUser, installation.ServiceGID,
		installation.Data, installation.Data,
		filepath.Join(installation.Root, "current", "fls-go"), installation.Data, installation.Data)
}

func installSystemdService(result ServiceResult, run systemctlRunner, directory string, installation *Installation, ownerUID uint32) (ServiceResult, int) {
	result.Service = "systemd:" + systemdUnit
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := platform.AcquireLock(filepath.Join(filepath.Dir(installation.Root), ".fls-go-install.lock"))
	if err != nil {
		result.State = "failed"
		result.Error = "could not acquire the installation lock"
		return result, 6
	}
	defer lock.Close()
	root, err := openSystemdUnitRoot(directory, ownerUID)
	if err != nil {
		result.State = "failed"
		result.Error = "could not open the systemd unit directory"
		return result, 5
	}
	defer root.Close()
	want := systemdUnitContents(installation)
	info, err := root.Lstat(systemdUnit)
	if errors.Is(err, os.ErrNotExist) {
		id, idErr := randomID()
		if idErr != nil {
			result.Error = "could not allocate a temporary unit file"
			return result, 3
		}
		temporary := ".fls-go.service-" + id
		if err := writeExclusive(root, temporary, []byte(want), 0644); err != nil {
			result.State = "failed"
			result.Error = "could not write the systemd unit file"
			return result, 5
		}
		if err := publishSystemdUnit(root, directory, temporary); err != nil {
			_ = root.Remove(temporary)
			result.State = "not_managed"
			result.Error = "systemd unit appeared before registration could be published"
			return result, 5
		}
		if err := platform.SyncDirectory(root); err != nil {
			result.State = "unknown"
			result.Error = "systemd unit file durability could not be confirmed"
			return result, 6
		}
	} else if err != nil {
		result.State = "failed"
		result.Error = "could not inspect the existing systemd unit"
		return result, 5
	} else {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 || !ownedBy(info, ownerUID) {
			result.State = "not_managed"
			result.Error = "existing systemd unit is not a regular file"
			return result, 4
		}
		current, err := readRootFile(root, systemdUnit, 32<<10)
		if err != nil || string(current) != want {
			result.State = "not_managed"
			result.Error = "existing systemd unit does not match this installation"
			return result, 4
		}
	}
	if _, err := run(ctx, "daemon-reload"); err != nil {
		result.State = "unknown"
		result.Error = "systemd did not confirm a unit reload"
		return result, 6
	}
	state, err := readSystemdState(run, ctx)
	if err != nil || state["LoadState"] != "loaded" || !matchesSystemdIdentity(state, directory, installation) {
		result.State = "not_managed"
		result.Error = "effective systemd unit does not match this installation"
		return result, 4
	}
	if _, err := run(ctx, "enable", systemdUnit); err != nil {
		result.State = "unknown"
		result.Error = "systemd did not confirm automatic startup"
		return result, 6
	}
	state, err = readSystemdState(run, ctx)
	if err != nil || state["LoadState"] != "loaded" || !matchesSystemdIdentity(state, directory, installation) || state["UnitFileState"] != "enabled" && state["UnitFileState"] != "enabled-runtime" {
		result.State = "unknown"
		result.Error = "automatic startup state could not be confirmed"
		return result, 6
	}
	result.Installed = true
	result.Enabled = true
	result.State = state["ActiveState"]
	if result.State == "" {
		result.State = "inactive"
	}
	return result, 0
}

func publishSystemdUnit(root *os.Root, directory, temporary string) error {
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	rootInfo, rootErr := root.Stat(".")
	dirInfo, dirErr := dir.Stat()
	if rootErr != nil || dirErr != nil || !os.SameFile(rootInfo, dirInfo) {
		return errors.New("systemd unit directory changed")
	}
	return unix.Renameat2(int(dir.Fd()), temporary, int(dir.Fd()), systemdUnit, unix.RENAME_NOREPLACE)
}

func uninstallSystemdService(result ServiceResult, run systemctlRunner, directory string, installation *Installation, ownerUID uint32) (ServiceResult, int) {
	result.Service = "systemd:" + systemdUnit
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lock, err := platform.AcquireLock(filepath.Join(filepath.Dir(installation.Root), ".fls-go-install.lock"))
	if err != nil {
		result.State = "failed"
		result.Error = "could not acquire the installation lock"
		return result, 6
	}
	defer lock.Close()
	root, err := openSystemdUnitRoot(directory, ownerUID)
	if err != nil {
		result.State = "failed"
		result.Error = "could not open the systemd unit directory"
		return result, 5
	}
	defer root.Close()
	info, err := root.Lstat(systemdUnit)
	if errors.Is(err, os.ErrNotExist) {
		state, stateErr := readSystemdState(run, ctx)
		if stateErr != nil {
			result.State = "unknown"
			result.Error = "could not inspect the stale systemd unit state"
			return result, 6
		}
		if state["LoadState"] == "loaded" {
			if !matchesSystemdIdentity(state, directory, installation) {
				result.State = "not_managed"
				result.Error = "loaded systemd unit does not match this installation"
				return result, 4
			}
			result.Installed = true
			result.Enabled = state["UnitFileState"] == "enabled" || state["UnitFileState"] == "enabled-runtime"
			result.State = state["ActiveState"]
			if result.State == "active" {
				stop := result
				stop.Action = "stop"
				stopped, code := controlSystemd(stop, run, filepath.Join(installation.Root, "current", "fls-go"), installation.Data)
				if code != 0 {
					stopped.Action = "uninstall"
					return stopped, code
				}
				result = stopped
				result.Action = "uninstall"
			}
		}
		if state["UnitFileState"] == "enabled" || state["UnitFileState"] == "enabled-runtime" {
			if _, err := run(ctx, "disable", systemdUnit); err != nil {
				result.State = "unknown"
				result.Error = "systemd did not confirm stale automatic startup removal"
				return result, 6
			}
		}
		if _, err := run(ctx, "daemon-reload"); err != nil {
			result.State = "unknown"
			result.Error = "systemd did not confirm stale unit removal"
			return result, 6
		}
		state, stateErr = readSystemdState(run, ctx)
		if stateErr != nil || state["LoadState"] == "loaded" || state["UnitFileState"] == "enabled" || state["UnitFileState"] == "enabled-runtime" {
			result.State = "unknown"
			result.Error = "systemd still reports the stale unit"
			return result, 6
		}
		result.State = "not_installed"
		result.Installed = false
		result.Enabled = false
		return result, 0
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 || !ownedBy(info, ownerUID) {
		result.State = "not_managed"
		result.Error = "existing systemd unit is not a regular file"
		return result, 4
	}
	current, err := readRootFile(root, systemdUnit, 32<<10)
	if err != nil || string(current) != systemdUnitContents(installation) {
		result.State = "not_managed"
		result.Error = "existing systemd unit does not match this installation"
		return result, 4
	}
	state, err := readSystemdState(run, ctx)
	if err != nil || state["LoadState"] != "loaded" || !matchesSystemdIdentity(state, directory, installation) {
		result.State = "not_managed"
		result.Error = "effective systemd unit does not match this installation"
		return result, 4
	}
	result.Installed = true
	result.Enabled = state["UnitFileState"] == "enabled" || state["UnitFileState"] == "enabled-runtime"
	result.State = state["ActiveState"]
	if result.State == "active" {
		stop := result
		stop.Action = "stop"
		stopped, code := controlSystemd(stop, run, filepath.Join(installation.Root, "current", "fls-go"), installation.Data)
		if code != 0 || stopped.State != "inactive" && stopped.State != "failed" {
			stopped.Action = "uninstall"
			return stopped, code
		}
		result = stopped
		result.Action = "uninstall"
	}
	if _, err := run(ctx, "disable", systemdUnit); err != nil {
		result.State = "unknown"
		result.Error = "systemd did not confirm automatic startup removal"
		return result, 6
	}
	if err := root.Remove(systemdUnit); err != nil {
		result.State = "unknown"
		result.Error = "could not remove the verified systemd unit"
		return result, 6
	}
	if err := platform.SyncDirectory(root); err != nil {
		result.State = "unknown"
		result.Error = "systemd unit removal durability could not be confirmed"
		return result, 6
	}
	if _, err := run(ctx, "daemon-reload"); err != nil {
		result.State = "unknown"
		result.Error = "systemd did not confirm unit removal"
		return result, 6
	}
	state, err = readSystemdState(run, ctx)
	if err != nil || state["LoadState"] == "loaded" {
		result.State = "unknown"
		result.Error = "systemd still reports the removed unit"
		return result, 6
	}
	result.State = "not_installed"
	result.Installed = false
	result.Enabled = false
	return result, 0
}

func openSystemdUnitRoot(directory string, ownerUID uint32) (*os.Root, error) {
	path, err := safePath(directory)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || !ownedBy(info, ownerUID) {
		root.Close()
		return nil, errors.New("systemd unit directory ownership or permissions are unsafe")
	}
	return root, nil
}

func ownedBy(info os.FileInfo, uid uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uid
}
