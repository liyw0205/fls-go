//go:build windows

package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"fls-go/internal/platform"
	"fls-go/internal/releasearchive"
	"golang.org/x/sys/windows"
)

func (m *Manager) scheduleReplacement(options Options) (Result, bool, error) {
	if options.Action != "update" || options.DryRun {
		return Result{}, false, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return Result{}, true, err
	}
	if !containsPath(filepath.Join(m.Paths.Root, "current"), executable) {
		return Result{}, false, nil
	}
	if !samePath(executable, filepath.Join(m.Paths.Root, "current", "fls-goctl.exe")) {
		return Result{}, true, errors.New("only the installed manager can delegate replacement")
	}
	preflight := options
	preflight.DryRun = true
	result := Result{Action: "update", Platform: m.Host, Service: "none", RetainedData: true}
	if err := m.execute(preflight, &result); err != nil {
		return Result{}, true, err
	}
	state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
	if err != nil || state == nil || state.Current == nil {
		return Result{}, true, errors.New("update helper requires a verified installation")
	}
	pkg, err := loadPackage(options, m.Host)
	if err != nil {
		return Result{}, true, err
	}
	managerBytes, err := readFile(executable, releasearchive.MaxMember)
	expected, ok := state.Current.Files["fls-goctl.exe"]
	if err != nil || !ok || int64(len(managerBytes)) != expected.Size || digest(managerBytes) != expected.SHA256 {
		return Result{}, true, errors.New("active manager does not match the installed snapshot")
	}
	id, err := randomID()
	if err != nil {
		return Result{}, true, err
	}
	directory := filepath.Join(filepath.Dir(m.Paths.Root), ".fls-go-update-"+id)
	if _, err := safePath(directory); err != nil {
		return Result{}, true, err
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		return Result{}, true, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(directory)
		}
	}()
	if err := secureReplacementDirectory(directory, true); err != nil {
		return Result{}, true, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Result{}, true, err
	}
	defer root.Close()
	if err := writeExclusive(root, "helper.exe", managerBytes, 0700); err != nil {
		return Result{}, true, err
	}
	if err := root.Mkdir(pkg.Archive.Root, 0700); err != nil {
		return Result{}, true, err
	}
	candidate, err := root.OpenRoot(pkg.Archive.Root)
	if err != nil {
		return Result{}, true, err
	}
	for name, entry := range pkg.Archive.Files {
		if err = writeExclusive(candidate, name, entry.Data, entry.Mode); err != nil {
			break
		}
	}
	candidate.Close()
	if err != nil {
		return Result{}, true, err
	}
	options.PackageDir = filepath.Join(directory, pkg.Archive.Root)
	options.Archive, options.Checksums, options.Repo, options.Version, options.Channel = "", "", "", "", ""
	options.DataDir = ""
	plan := replacementPlan{Format: 1, OperationID: id, ParentPID: uint32(os.Getpid()), Installation: *state, Options: options}
	if err := writeJSON(root, "request.json", plan); err != nil {
		return Result{}, true, err
	}
	result.State, result.OperationID, result.ExitCode = "scheduled", id, 6
	if err := writeUpdateStatus(state, "scheduled", result); err != nil {
		return Result{}, true, err
	}
	command := exec.Command(filepath.Join(directory, "helper.exe"), "__update-helper", filepath.Join(directory, "request.json"))
	command.Dir = directory
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := command.Start(); err != nil {
		value := failure(err)
		result.State, result.Error, result.ExitCode = value.State, "could not start update helper: "+value.Message, value.Code
		_ = writeUpdateStatus(state, "result", result)
		return result, true, fail(result.ExitCode, result.State, result.Error)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-poll.C:
			ready, err := readRootFile(root, "ready", 1024)
			if err == nil && string(ready) == id {
				keep = true
				return result, true, nil
			}
		case <-done:
			result.State, result.Error, result.ExitCode = "failed", "update helper exited before accepting the operation", 3
			_ = writeUpdateStatus(state, "result", result)
			return result, true, errors.New(result.Error)
		case <-deadline.C:
			_ = command.Process.Kill()
			<-done
			result.State, result.Error, result.ExitCode = "unknown", "update helper acceptance timed out", 6
			_ = writeUpdateStatus(state, "result", result)
			return result, true, fail(6, "unknown", result.Error)
		}
	}
}

func secureReplacementDirectory(path string, created bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	expected, err := windows.SecurityDescriptorFromString("O:" + user.User.Sid.String() + "D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(expected)
	dacl, _, err := expected.DACL()
	if err != nil || dacl == nil {
		return errors.New("could not create update helper ACL")
	}
	if created {
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
			user.User.Sid, nil, dacl, nil); err != nil {
			return err
		}
	}
	actual, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || actual.String() != expected.String() {
		return errors.New("could not verify update helper ACL")
	}
	return nil
}

func RunUpdateHelper(planPath string) int {
	executable, err := os.Executable()
	if err != nil {
		return 3
	}
	directory := filepath.Dir(executable)
	if !samePath(planPath, filepath.Join(directory, "request.json")) || filepath.Base(executable) != "helper.exe" {
		return 2
	}
	if _, err := safePath(directory); err != nil {
		return 3
	}
	if err := secureReplacementDirectory(directory, false); err != nil {
		return 3
	}
	data, err := readFile(planPath, 1<<20)
	if err != nil {
		return 3
	}
	var plan replacementPlan
	if json.Unmarshal(data, &plan) != nil || !updateOperationPattern.MatchString(plan.OperationID) ||
		!samePath(directory, filepath.Join(filepath.Dir(plan.Installation.Root), ".fls-go-update-"+plan.OperationID)) ||
		!containsPath(directory, plan.Options.PackageDir) || samePath(directory, plan.Options.PackageDir) {
		return 3
	}
	var controller *Manager
	if plan.Installation.System {
		controller, err = NewSystem()
	} else {
		controller, err = New()
	}
	if err != nil || !samePath(controller.Paths.Root, plan.Installation.Root) {
		return 3
	}
	controller.Paths.Data = plan.Installation.Data
	// A second delegated update must fail before it can stop a service.
	lock, err := platform.AcquireLock(filepath.Join(filepath.Dir(plan.Installation.Root), ".fls-go-update-helper.lock"))
	if err != nil {
		return 6
	}
	defer lock.Close()
	result, code := controller.performReplacement(plan, func() error {
		parent, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, plan.ParentPID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(parent)
		buffer := make([]uint16, 32768)
		length := uint32(len(buffer))
		if err := windows.QueryFullProcessImageName(parent, 0, &buffer[0], &length); err != nil {
			return err
		}
		want := filepath.Join(plan.Installation.Root, "current", "fls-goctl.exe")
		if !samePath(windows.UTF16ToString(buffer[:length]), want) {
			return errors.New("update parent identity mismatch")
		}
		ownBytes, err := readFile(executable, releasearchive.MaxMember)
		expected, ok := plan.Installation.Current.Files["fls-goctl.exe"]
		if err != nil || !ok || digest(ownBytes) != expected.SHA256 {
			return errors.New("update helper executable differs from its installed snapshot")
		}
		root, err := os.OpenRoot(directory)
		if err != nil {
			return err
		}
		err = writeExclusive(root, "ready", []byte(plan.OperationID), 0600)
		root.Close()
		if err != nil {
			return err
		}
		event, err := windows.WaitForSingleObject(parent, 120000)
		if err != nil {
			return err
		}
		if event != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("parent exit was not confirmed (wait=%d)", event)
		}
		return nil
	})
	if err := writeUpdateStatus(&plan.Installation, "result", result); err != nil {
		return 6
	}
	// Windows retains the running helper image; keep its private directory as evidence.
	_ = os.RemoveAll(plan.Options.PackageDir)
	return code
}

func (m *Manager) cleanupReplacement(installation *Installation, operationID string) {
	directory := filepath.Join(filepath.Dir(installation.Root), ".fls-go-update-"+operationID)
	if _, err := safePath(directory); err != nil {
		return
	}
	if err := secureReplacementDirectory(directory, false); err != nil {
		return
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return
	}
	defer root.Close()
	data, err := readRootFile(root, "request.json", 1<<20)
	var plan replacementPlan
	if err != nil || json.Unmarshal(data, &plan) != nil || plan.Installation.ID != installation.ID ||
		plan.OperationID != operationID || plan.Installation.Current == nil {
		return
	}
	entries, err := boundedDirectory(directory, 4)
	if err != nil || len(entries) != 3 {
		return
	}
	for _, entry := range entries {
		if entry.Name() != "helper.exe" && entry.Name() != "request.json" && entry.Name() != "ready" {
			return
		}
	}
	image, err := readRootFile(root, "helper.exe", releasearchive.MaxMember)
	if err != nil || digest(image) != plan.Installation.Current.Files["fls-goctl.exe"].SHA256 {
		return
	}
	if err := root.Remove("helper.exe"); err != nil {
		return
	}
	_ = root.Remove("ready")
	_ = root.Remove("request.json")
	root.Close()
	_ = os.Remove(directory)
}
