//go:build windows

package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const windowsServiceName = "FLSGo"

func nativeServiceAvailable() bool { return true }

func controlNativeService(result ServiceResult) (ServiceResult, int) {
	result.Service = "windows:" + windowsServiceName
	paths, err := SystemPaths()
	if err != nil {
		result.State, result.Error = "unsupported", err.Error()
		return result, 4
	}
	if _, err := os.Lstat(paths.Root); errors.Is(err, os.ErrNotExist) {
		result.State = "not_installed"
		if result.Action == "status" || result.Action == "uninstall" {
			return result, 0
		}
		result.Error = "no verified Windows system installation is available"
		return result, 4
	} else if err != nil {
		result.State, result.Error = "failed", "could not inspect the Windows system installation"
		return result, 3
	}
	host := runtime.GOOS + "_" + runtime.GOARCH
	paths, err = installedPaths(paths, host, true)
	if err != nil {
		result.State, result.Error = "failed", "Windows system installation identity is invalid"
		return result, 3
	}
	installation, err := readInstallation(paths.Root, host, paths.Bin)
	if err != nil || installation == nil || installation.Current == nil || !installation.System || validateSystemServiceIdentity(installation.ServiceUser, installation.ServiceUID, installation.ServiceGID) != nil {
		result.State, result.Error = "failed", "Windows system installation identity is invalid"
		return result, 3
	}
	if result.Action != "status" && !systemAdministrator() {
		result.State, result.Error = "failed", "Windows service changes require an elevated administrator token"
		return result, 5
	}
	if result.Action == "install" {
		return installWindowsService(result, installation)
	}
	if result.Action == "uninstall" {
		return uninstallWindowsService(result, installation)
	}
	return controlWindowsService(result, installation)
}

func windowsServiceConfig(installation *Installation) (mgr.Config, string) {
	executable := filepath.Join(installation.Root, "current", "fls-go.exe")
	return mgr.Config{
		ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal, ServiceStartName: windowsServiceIdentity,
		DisplayName: "FLS Go", Description: "FLS Go panel service",
		SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED,
	}, executable
}

func expectedWindowsServiceCommand(executable, dataDir string) string {
	return syscall.EscapeArg(executable) + " serve --data-dir " + syscall.EscapeArg(dataDir)
}

func openWindowsService(installation *Installation, action string) (*mgr.Mgr, *mgr.Service, error) {
	managerHandle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, nil, err
	}
	manager := &mgr.Mgr{Handle: managerHandle}
	access := uint32(windows.SERVICE_QUERY_CONFIG | windows.SERVICE_QUERY_STATUS)
	switch action {
	case "start":
		access |= windows.SERVICE_START
	case "stop":
		access |= windows.SERVICE_STOP
	case "restart", "uninstall":
		access |= windows.SERVICE_STOP
		if action == "restart" {
			access |= windows.SERVICE_START
		} else {
			access |= windows.DELETE
		}
	}
	name, err := syscall.UTF16PtrFromString(windowsServiceName)
	if err != nil {
		manager.Disconnect()
		return nil, nil, err
	}
	serviceHandle, err := windows.OpenService(manager.Handle, name, access)
	if err != nil {
		manager.Disconnect()
		return nil, nil, err
	}
	service := &mgr.Service{Name: windowsServiceName, Handle: serviceHandle}
	if err := verifyWindowsService(service, installation); err != nil {
		service.Close()
		manager.Disconnect()
		return nil, nil, err
	}
	return manager, service, nil
}

func controlWindowsService(result ServiceResult, installation *Installation) (ServiceResult, int) {
	manager, service, err := openWindowsService(installation, result.Action)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		if result.Action == "status" {
			result.State = "not_installed"
			return result, 0
		}
		result.Error = "FLS Go Windows service is not installed"
		return result, 4
	}
	if err != nil {
		result.State, result.Error = "not_managed", "Windows service does not match this installation"
		if result.Action == "status" {
			return result, 0
		}
		return result, 4
	}
	defer manager.Disconnect()
	defer service.Close()
	if result.Action == "status" {
		return serviceStatusResult(result, service)
	}
	if result.Action == "start" {
		if err := service.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			result.State, result.Error = "unknown", "Windows service start was not accepted"
			return result, 6
		}
		if err := waitWindowsService(service, svc.Running); err != nil {
			result.State, result.Error = "unknown", "Windows service start could not be confirmed"
			return result, 6
		}
	} else if result.Action == "stop" || result.Action == "restart" {
		if err := transitionWindowsService(service, svc.Stop, svc.Stopped); err != nil {
			result.State, result.Error = "unknown", "Windows service stop could not be confirmed"
			return result, 6
		}
		if result.Action == "restart" {
			if err := service.Start(); err != nil {
				result.State, result.Error = "unknown", "Windows service restart was not accepted"
				return result, 6
			}
			if err := waitWindowsService(service, svc.Running); err != nil {
				result.State, result.Error = "unknown", "Windows service restart could not be confirmed"
				return result, 6
			}
		}
	}
	return serviceStatusResult(result, service)
}

func installWindowsService(result ServiceResult, installation *Installation) (ServiceResult, int) {
	manager, err := mgr.Connect()
	if err != nil {
		result.State, result.Error = "failed", "could not connect to the Windows service manager"
		return result, 5
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(windowsServiceName)
	if err == nil {
		defer service.Close()
		if err := verifyWindowsService(service, installation); err != nil {
			result.State, result.Error = "not_managed", "existing Windows service does not match this installation"
			return result, 4
		}
		if err := configureWindowsRecovery(service); err != nil {
			result.State, result.Error = "unknown", "Windows service recovery could not be configured"
			return result, 6
		}
		return serviceStatusResult(result, service)
	}
	if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		result.State, result.Error = "unknown", "could not inspect the existing Windows service"
		return result, 6
	}
	config, executable := windowsServiceConfig(installation)
	service, err = manager.CreateService(windowsServiceName, executable, config, "serve", "--data-dir", installation.Data)
	if err != nil {
		result.State, result.Error = "failed", "could not register the Windows service"
		return result, 5
	}
	defer service.Close()
	if err := verifyWindowsService(service, installation); err != nil {
		_ = service.Delete()
		result.State, result.Error = "unknown", "registered Windows service identity could not be verified"
		return result, 6
	}
	if err := configureWindowsRecovery(service); err != nil {
		_ = service.Delete()
		result.State, result.Error = "unknown", "Windows service recovery could not be configured"
		return result, 6
	}
	return serviceStatusResult(result, service)
}

func configureWindowsRecovery(service *mgr.Service) error {
	if err := service.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}}, 24*60*60); err != nil {
		return err
	}
	return service.SetRecoveryActionsOnNonCrashFailures(true)
}

func uninstallWindowsService(result ServiceResult, installation *Installation) (ServiceResult, int) {
	manager, service, err := openWindowsService(installation, "uninstall")
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		result.State = "not_installed"
		return result, 0
	}
	if err != nil {
		result.State, result.Error = "not_managed", "Windows service does not match this installation"
		return result, 4
	}
	defer manager.Disconnect()
	defer service.Close()
	status, err := service.Query()
	if err != nil {
		result.State, result.Error = "unknown", "could not query the Windows service"
		return result, 6
	}
	if status.State != svc.Stopped {
		if err := transitionWindowsService(service, svc.Stop, svc.Stopped); err != nil {
			result.State, result.Error = "unknown", "Windows service stop could not be confirmed"
			return result, 6
		}
	}
	if err := service.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		result.State, result.Error = "unknown", "Windows service removal was not accepted"
		return result, 6
	}
	result.State, result.Installed, result.Enabled = "not_installed", false, false
	return result, 0
}

func verifyWindowsService(service *mgr.Service, installation *Installation) error {
	config, executable := windowsServiceConfig(installation)
	actual, err := service.Config()
	if err != nil {
		return err
	}
	if actual.ServiceType != config.ServiceType || actual.StartType != config.StartType || actual.ErrorControl != config.ErrorControl || actual.BinaryPathName != expectedWindowsServiceCommand(executable, installation.Data) || actual.ServiceStartName != config.ServiceStartName || actual.DisplayName != config.DisplayName || actual.Description != config.Description || actual.SidType != config.SidType || len(actual.Dependencies) != 0 || actual.DelayedAutoStart {
		return errors.New("Windows service configuration mismatch")
	}
	return nil
}

func serviceStatusResult(result ServiceResult, service *mgr.Service) (ServiceResult, int) {
	status, err := service.Query()
	if err != nil {
		result.State, result.Error = "unknown", "could not query the Windows service"
		return result, 6
	}
	result.Installed, result.Enabled = true, true
	result.State = windowsServiceState(status.State)
	return result, 0
}

func transitionWindowsService(service *mgr.Service, command svc.Cmd, want svc.State) error {
	_, err := service.Control(command)
	if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) && want == svc.Stopped {
		return nil
	}
	if err != nil {
		return err
	}
	return waitWindowsService(service, want)
}

func waitWindowsService(service *mgr.Service, want svc.State) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		status, err := service.Query()
		if err != nil {
			return err
		}
		if status.State == want {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return context.DeadlineExceeded
}

func windowsServiceState(state svc.State) string {
	switch state {
	case svc.Stopped:
		return "inactive"
	case svc.Running:
		return "active"
	case svc.StartPending:
		return "activating"
	case svc.StopPending:
		return "deactivating"
	default:
		return fmt.Sprintf("state_%d", state)
	}
}
