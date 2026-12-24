package manager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"

	"fls-go/internal/platform"
)

const dataOwnerName = ".fls-go-data.json"

type Snapshot struct {
	Version string          `json:"version"`
	Commit  string          `json:"commit"`
	Files   map[string]File `json:"files"`
}
type Installation struct {
	Format      int       `json:"format_version"`
	ID          string    `json:"instance_id"`
	Root        string    `json:"program_root"`
	Data        string    `json:"data_dir"`
	Bin         string    `json:"bin_dir"`
	Host        string    `json:"platform"`
	System      bool      `json:"system_install"`
	ServiceUID  uint32    `json:"service_uid,omitempty"`
	ServiceGID  uint32    `json:"service_gid,omitempty"`
	ServiceUser string    `json:"service_user,omitempty"`
	Current     *Snapshot `json:"current"`
}
type Journal struct {
	Format   int       `json:"format_version"`
	Action   string    `json:"action"`
	Stage    string    `json:"stage"`
	Previous *Snapshot `json:"previous"`
	Next     *Snapshot `json:"next"`
	Cleanup  bool      `json:"cleanup"`
}
type Manager struct {
	Paths                Paths
	Host                 string
	checkpoint           func(string) error
	serviceControl       func(string) (ServiceResult, int)
	systemIdentity       func() (uint32, uint32, string, error)
	systemOwner          func(string, uint32, uint32) error
	expectedInstallation *Installation
}

func New() (*Manager, error) {
	paths, err := DefaultPaths()
	if err != nil {
		return nil, err
	}
	host := runtime.GOOS + "_" + runtime.GOARCH
	paths, err = installedPaths(paths, host, os.Getenv("FLS_GO_BIN_DIR") != "")
	if err != nil {
		return nil, err
	}
	return &Manager{Paths: paths, Host: host}, nil
}

func NewSystem() (*Manager, error) {
	paths, err := SystemPaths()
	if err != nil {
		return nil, err
	}
	host := runtime.GOOS + "_" + runtime.GOARCH
	paths, err = installedPaths(paths, host, true)
	if err != nil {
		return nil, err
	}
	return &Manager{Paths: paths, Host: host}, nil
}

// Existing entry paths are an installation binding, not a new default.
func installedPaths(paths Paths, host string, explicitBin bool) (Paths, error) {
	if _, err := safePath(paths.Root); err != nil {
		return Paths{}, err
	}
	if _, err := os.Lstat(paths.Root); errors.Is(err, os.ErrNotExist) {
		return paths, nil
	} else if err != nil {
		return Paths{}, err
	}
	data, err := readFile(filepath.Join(paths.Root, "installation.json"), 1<<20)
	if err != nil {
		return Paths{}, err
	}
	var saved Installation
	if err := json.Unmarshal(data, &saved); err != nil {
		return Paths{}, err
	}
	if !explicitBin {
		paths.Bin = saved.Bin
	}
	if paths.Bin != "" {
		if !filepath.IsAbs(paths.Bin) {
			return Paths{}, errors.New("installed bin_dir must be absolute")
		}
		if _, err := safePath(paths.Bin); err != nil {
			return Paths{}, err
		}
	} else if !strings.HasPrefix(host, "windows_") {
		return Paths{}, errors.New("installed bin_dir is missing")
	}
	if _, err := readInstallation(paths.Root, host, paths.Bin); err != nil {
		return Paths{}, err
	}
	return paths, nil
}
func randomID() (string, error) {
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}
func (m *Manager) point(name string) error {
	if m.checkpoint != nil {
		return m.checkpoint(name)
	}
	return nil
}

func (m *Manager) controlService(action string) (ServiceResult, int) {
	if m.serviceControl != nil {
		return m.serviceControl(action)
	}
	return ControlService(action)
}

func (m *Manager) Run(options Options) (result Result, code int) {
	result = Result{Action: options.Action, State: "failed", Platform: m.Host, Service: "none", RetainedData: true, DryRun: options.DryRun}
	if options.Action != "install" && options.Action != "update" && options.Action != "uninstall" {
		result.Error = "unknown management action"
		return result, 2
	}
	if options.System != m.Paths.System {
		result.Error = "management mode does not match the selected installation paths"
		return result, 2
	}
	if options.System && !systemAdministrator() {
		result.State = "failed"
		result.Error = "system installation requires administrator privileges"
		return result, 5
	}
	if options.System && !options.DryRun && !nativeServiceAvailable() {
		result.State = "unsupported"
		result.Error = "system installation requires the native service manager"
		return result, 4
	}
	if !options.NoStart {
		result.State = "unsupported"
		result.Error = "offline management keeps the service stopped"
		return result, 4
	}
	if options.Action != "install" && !options.Yes && !options.DryRun {
		result.Error = "update and uninstall require --yes"
		return result, 2
	}
	if options.Repo != "" {
		resolved, cleanup, err := prepareOnlineOptions(options, m.Host)
		if err != nil {
			value := failure(err)
			result.State, result.Error = value.State, value.Message
			return result, value.Code
		}
		defer cleanup()
		options = resolved
	}
	if scheduled, handled, scheduleErr := m.scheduleReplacement(options); handled {
		if scheduleErr != nil {
			if scheduled.OperationID != "" {
				result = scheduled
			}
			value := failure(scheduleErr)
			result.State, result.Error = value.State, value.Message
			return result, value.Code
		}
		return scheduled, 0
	}
	if options.System && options.Action == "uninstall" && !options.DryRun {
		validation := result
		preflight := options
		preflight.DryRun = true
		if err := m.execute(preflight, &validation); err != nil {
			value := failure(err)
			result.State, result.Error = value.State, value.Message
			return result, value.Code
		}
		service, serviceCode := m.controlService("uninstall")
		if serviceCode != 0 {
			result.State, result.Error = service.State, service.Error
			return result, serviceCode
		}
	}
	var err error
	if options.System && options.Action == "update" && !options.DryRun {
		err = m.runSystemUpdate(options, &result)
	} else {
		err = m.execute(options, &result)
	}
	if err != nil {
		if errors.Is(err, platform.ErrBusy) {
			err = fail(6, "failed", err.Error())
		}
		value := failure(err)
		result.State = value.State
		result.Error = value.Message
		return result, value.Code
	}
	if options.System && options.Action == "install" && !options.DryRun {
		service, serviceCode := m.controlService("install")
		if serviceCode != 0 {
			result.State = service.State
			result.Error = "program operation completed but system service registration did not complete: " + service.Error
			return result, serviceCode
		}
		result.Service = service.Service
	}
	result.State = "success"
	return result, 0
}

func (m *Manager) runSystemUpdate(options Options, result *Result) error {
	preflight := options
	preflight.DryRun = true
	if err := m.execute(preflight, &Result{}); err != nil {
		value := failure(err)
		if value.State != "unknown" || value.Message != "pending journal requires a non-dry-run recovery" {
			return err
		}
	}

	previous, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
	if err != nil {
		return err
	}
	if previous == nil || previous.Current == nil || !previous.System {
		return errors.New("system update requires a verified system installation")
	}

	registered, err := coordinateSystemUpdate(m.controlService, func() error {
		return m.execute(options, result)
	}, m.systemSnapshotCanStart)
	if registered.Service != "" {
		result.Service = registered.Service
	}
	if err != nil {
		return err
	}
	return nil
}

func coordinateSystemUpdate(control func(string) (ServiceResult, int), apply func() error, canRestart func() bool) (ServiceResult, error) {
	service, code := control("status")
	if code != 0 {
		return ServiceResult{}, fail(code, service.State, service.Error)
	}
	if service.State == "not_installed" && !service.Installed {
		service = ServiceResult{State: "not_installed"}
	} else if !service.Installed {
		return ServiceResult{}, fail(4, "not_managed", "system service does not match this installation")
	}
	wasActive := service.State == "active"
	if !wasActive && service.State != "inactive" && service.State != "failed" && service.State != "not_installed" {
		return ServiceResult{}, fail(6, "unknown", "system service is not in a stable state for update")
	}
	if wasActive {
		stopped, stopCode := control("stop")
		if stopCode != 0 || stopped.State != "inactive" {
			message := "system service stop was not confirmed; update was not applied"
			if stopped.Error != "" {
				message += ": " + stopped.Error
			}
			status, statusCode := control("status")
			if statusCode == 0 && (status.State == "inactive" || status.State == "failed") {
				if err := restoreSystemService(control); err != nil {
					return ServiceResult{}, fail(6, "unknown", message+"; the previously active service could not be restored: "+err.Error())
				}
			}
			return ServiceResult{}, fail(6, "unknown", message)
		}
	}

	if err := apply(); err != nil {
		if wasActive && canRestart() {
			if restoreErr := restoreSystemService(control); restoreErr != nil {
				value := failure(err)
				return ServiceResult{}, fail(6, "unknown", value.Message+"; the previous service state could not be restored: "+restoreErr.Error())
			}
		}
		return ServiceResult{}, err
	}

	registered, registerCode := control("install")
	if registerCode != 0 {
		return registered, fail(registerCode, registered.State, "program update completed but system service registration could not be confirmed: "+registered.Error)
	}
	if wasActive {
		started, startCode := control("start")
		if startCode != 0 || started.State != "active" {
			message := "program update completed but the previously active system service could not be restarted"
			if started.Error != "" {
				message += ": " + started.Error
			}
			return registered, fail(6, "unknown", message)
		}
	}
	return registered, nil
}

func restoreSystemService(control func(string) (ServiceResult, int)) error {
	started, code := control("start")
	if code != 0 {
		if started.Error != "" {
			return errors.New(started.Error)
		}
		return errors.New("service start was not confirmed")
	}
	if started.State != "active" {
		return errors.New("service start was not confirmed")
	}
	return nil
}

func (m *Manager) systemSnapshotCanStart() bool {
	state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
	if err != nil || state == nil || !state.System || !samePath(state.Data, m.Paths.Data) || state.Current == nil {
		return false
	}
	if err := checkDataOwner(m.Paths, state); err != nil {
		return false
	}
	instance, err := platform.AcquireLock(filepath.Join(state.Data, "instance.lock"))
	if err != nil {
		return false
	}
	defer instance.Close()
	data, err := os.OpenRoot(state.Data)
	if err != nil {
		return false
	}
	defer data.Close()
	if err := instance.Verify(data, "instance.lock"); err != nil {
		return false
	}
	root, err := os.OpenRoot(m.Paths.Root)
	if err != nil {
		return false
	}
	defer root.Close()
	if _, err := root.Lstat("journal.json"); err == nil || !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return verifySnapshot(root, "current", state.Current) == nil
}

func (m *Manager) execute(options Options, result *Result) error {
	paths := m.Paths
	var err error
	paths.Root, err = safePath(paths.Root)
	if err != nil {
		return err
	}
	if paths.Bin != "" {
		paths.Bin, err = safePath(paths.Bin)
		if err != nil {
			return err
		}
	}
	state, err := readInstallation(paths.Root, m.Host, paths.Bin)
	if err != nil {
		return err
	}
	if m.expectedInstallation != nil && !reflect.DeepEqual(state, m.expectedInstallation) {
		return errors.New("installation changed after the update helper was scheduled")
	}
	if state != nil && state.System != paths.System {
		return errors.New("installation mode does not match the selected paths")
	}
	if paths.System {
		if state == nil {
			resolve := m.systemIdentity
			if resolve == nil {
				resolve = resolveSystemServiceIdentity
			}
			paths.ServiceUID, paths.ServiceGID, paths.ServiceUser, err = resolve()
		} else {
			paths.ServiceUID, paths.ServiceGID, paths.ServiceUser = state.ServiceUID, state.ServiceGID, state.ServiceUser
			if err := validateSystemServiceIdentity(state.ServiceUser, state.ServiceUID, state.ServiceGID); err != nil {
				return err
			}
		}
		if err != nil {
			return err
		}
	}
	if options.DataDir != "" {
		if paths.System && !samePath(options.DataDir, paths.Data) {
			return errors.New("system mode uses its fixed platform data directory")
		}
		paths.Data = options.DataDir
	} else if state != nil {
		paths.Data = state.Data
	}
	paths.Data, err = safePath(paths.Data)
	if err != nil {
		return err
	}
	if state != nil && !samePath(state.Data, paths.Data) {
		return errors.New("data-dir does not belong to this installation")
	}
	if filepath.Dir(paths.Data) == paths.Data || samePath(paths.Data, paths.Home) || overlaps(paths.Data, paths.Root) || paths.Bin != "" && overlaps(paths.Data, paths.Bin) || samePath(paths.Data, os.Getenv("PREFIX")) {
		return errors.New("unsafe or overlapping data-dir")
	}
	result.ProgramDir = filepath.Join(paths.Root, "current")
	result.DataDir = paths.Data
	if state != nil && state.Current != nil {
		result.PreviousVersion = state.Current.Version
		result.Version = state.Current.Version
	}
	var pkg Package
	if options.Action != "uninstall" {
		pkg, err = loadPackage(options, m.Host)
		if err != nil {
			return err
		}
		result.Version = pkg.Manifest.Version
	}
	if state == nil && options.Action != "install" {
		return errors.New("installation does not exist")
	}
	if err := preflightData(paths, state); err != nil {
		return err
	}
	if options.DryRun {
		if options.Action != "uninstall" {
			if err := checkDatabaseSchema(paths.Data, pkg.Manifest.Schema); err != nil {
				return err
			}
		}
		if state != nil {
			root, err := os.OpenRoot(paths.Root)
			if err != nil {
				return err
			}
			defer root.Close()
			if _, err := root.Lstat("journal.json"); err == nil {
				return fail(6, "unknown", "pending journal requires a non-dry-run recovery")
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := verifySnapshot(root, "current", state.Current); err != nil {
				return err
			}
		}
		if err := checkAction(options.Action, state, pkg.Manifest.Version); err != nil {
			return err
		}
		if err := checkEntries(paths, state); err != nil {
			return err
		}
		result.State = "success"
		return nil
	}
	parent := filepath.Dir(paths.Root)
	if paths.System {
		if _, err := os.Lstat(parent); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(parent, 0755); err != nil {
				return err
			}
			if err := os.Chmod(parent, 0755); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	} else if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	if _, err := safePath(filepath.Dir(paths.Root)); err != nil {
		return err
	}
	lock, err := platform.AcquireLock(filepath.Join(filepath.Dir(paths.Root), ".fls-go-install.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err = readInstallation(paths.Root, m.Host, paths.Bin)
	if err != nil {
		return err
	}
	if m.expectedInstallation != nil && !reflect.DeepEqual(state, m.expectedInstallation) {
		return errors.New("installation changed after the update helper was scheduled")
	}
	if state != nil && !samePath(state.Data, paths.Data) {
		return errors.New("installation data-dir changed during operation")
	}
	if err := preflightData(paths, state); err != nil {
		return err
	}
	if err := checkEntries(paths, state); err != nil {
		return err
	}
	if state == nil {
		if options.Action != "install" {
			return errors.New("installation does not exist")
		}
		id, err := randomID()
		if err != nil {
			return err
		}
		if err := os.Mkdir(paths.Root, installationRootMode(paths)); err != nil {
			return err
		}
		if paths.System {
			if err := os.Chmod(paths.Root, installationRootMode(paths)); err != nil {
				return err
			}
		}
		state = &Installation{
			Format: 1, ID: id, Root: paths.Root, Data: paths.Data, Bin: paths.Bin, Host: m.Host,
			System: paths.System, ServiceUID: paths.ServiceUID, ServiceGID: paths.ServiceGID, ServiceUser: paths.ServiceUser,
		}
		root, err := os.OpenRoot(paths.Root)
		if err != nil {
			return err
		}
		err = writeInstallationJSON(root, state, paths.System)
		root.Close()
		if err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(paths.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := os.MkdirAll(paths.Data, 0700); err != nil {
		return err
	}
	if _, err := safePath(paths.Data); err != nil {
		return err
	}
	if paths.System {
		setOwner := m.systemOwner
		if setOwner == nil {
			setOwner = setSystemOwner
		}
		if err := os.Chmod(paths.Data, 0700); err != nil {
			return err
		}
		if err := setOwner(paths.Data, paths.ServiceUID, paths.ServiceGID); err != nil {
			return err
		}
	}
	instance, err := platform.AcquireLock(filepath.Join(paths.Data, "instance.lock"))
	if err != nil {
		return err
	}
	defer instance.Close()
	if paths.System {
		setOwner := m.systemOwner
		if setOwner == nil {
			setOwner = setSystemOwner
		}
		if err := setOwner(filepath.Join(paths.Data, "instance.lock"), paths.ServiceUID, paths.ServiceGID); err != nil {
			return err
		}
	}
	data, err := os.OpenRoot(paths.Data)
	if err != nil {
		return err
	}
	defer data.Close()
	if err := instance.Verify(data, "instance.lock"); err != nil {
		return fail(6, "unknown", err.Error())
	}
	if _, err := data.Lstat(dataOwnerName); errors.Is(err, os.ErrNotExist) {
		if err := writeJSON(data, dataOwnerName, platform.RuntimeBinding{ID: state.ID, Root: state.Root, DataDir: state.Data}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := checkDataOwner(paths, state); err != nil {
		return err
	}
	if strings.HasPrefix(m.Host, "windows_") {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		if containsPath(filepath.Join(paths.Root, "current"), executable) {
			return fail(4, "unsupported", "Windows offline replacement requires an external fls-go binary, not the installed active executable")
		}
	}
	if options.Action != "uninstall" {
		if err := checkDatabaseSchema(paths.Data, pkg.Manifest.Schema); err != nil {
			return err
		}
	}
	pending, err := readJournal(root)
	if err != nil {
		return err
	}
	if err := m.recover(root, state, paths); err != nil {
		return err
	}
	if pending != nil && pending.Action == options.Action && reflect.DeepEqual(state.Current, pending.Next) && (options.Action == "uninstall" || matchesPackage(pkg, state.Current)) {
		if pending.Previous != nil {
			result.PreviousVersion = pending.Previous.Version
			if options.Action == "uninstall" {
				result.Version = pending.Previous.Version
			}
		} else {
			result.PreviousVersion = ""
		}
		return nil
	}
	if err := verifySnapshot(root, "current", state.Current); err != nil {
		return err
	}
	if err := checkAction(options.Action, state, pkg.Manifest.Version); err != nil {
		return err
	}
	if state.Current != nil {
		result.PreviousVersion = state.Current.Version
	}
	if options.Action != "uninstall" {
		available, err := platform.AvailableBytes(root)
		if err != nil {
			return err
		}
		required := uint64(4096)
		for _, entry := range pkg.Archive.Files {
			required += uint64(len(entry.Data)) + 4096
		}
		if required > available {
			return fail(7, "failed", "insufficient space to prepare the complete package")
		}
	}
	return m.applyTransaction(options, state, pkg, paths, root, instance, data)
}

func installationRootMode(paths Paths) os.FileMode {
	if paths.System {
		return 0755
	}
	return 0700
}

func checkAction(action string, state *Installation, next string) error {
	installed := state != nil && state.Current != nil
	if action == "install" && installed {
		return errors.New("installation already exists; use update")
	}
	if action != "install" && !installed {
		return errors.New("no installed version")
	}
	if action == "update" && !newerVersion(next, state.Current.Version) {
		return errors.New("update must use a strictly newer version; same-version replacement and downgrade are refused")
	}
	return nil
}
func readInstallation(path, host, bin string) (*Installation, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("installation root is not a real directory")
	}
	data, err := readFile(filepath.Join(path, "installation.json"), 1<<20)
	if err != nil {
		return nil, fmt.Errorf("unowned or invalid installation root: %w", err)
	}
	var state Installation
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	if state.Format != 1 || len(state.ID) != 32 || !commitPattern.MatchString(state.ID+"00000000") || !samePath(state.Root, path) || state.Host != host || !samePath(state.Bin, bin) || !filepath.IsAbs(state.Data) {
		return nil, errors.New("installation ownership mismatch")
	}
	if state.Current != nil && (!versionPattern.MatchString(state.Current.Version) || !commitPattern.MatchString(state.Current.Commit)) {
		return nil, errors.New("invalid installed snapshot")
	}
	return &state, nil
}
func preflightData(paths Paths, state *Installation) error {
	if state != nil && checkDataOwner(paths, state) == nil {
		return nil
	}
	entries, err := boundedDirectory(paths.Data, 1)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	if state == nil {
		return errors.New("nonempty data-dir has no installation ownership")
	}
	// A crash between claiming the installation and writing its data marker may
	// leave only the lock. No business data is accepted through this recovery.
	if len(entries) == 1 && entries[0].Name() == "instance.lock" {
		return nil
	}
	return errors.New("data-dir ownership mismatch")
}
func checkDataOwner(paths Paths, state *Installation) error {
	data, err := readFile(filepath.Join(paths.Data, dataOwnerName), 4096)
	if err != nil {
		return err
	}
	var owner platform.RuntimeBinding
	if err := json.Unmarshal(data, &owner); err != nil {
		return err
	}
	if owner.ID != state.ID || !samePath(owner.Root, paths.Root) || !samePath(owner.DataDir, paths.Data) {
		return errors.New("data-dir ownership mismatch")
	}
	return nil
}
func writeExclusive(root *os.Root, name string, data []byte, mode os.FileMode) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	modeErr := file.Chmod(mode)
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(writeErr, modeErr, syncErr, closeErr)
}
func writeJSON(root *os.Root, name string, value any) error {
	return writeJSONMode(root, name, value, 0600)
}

func writeInstallationJSON(root *os.Root, state *Installation, system bool) error {
	mode := os.FileMode(0600)
	if system {
		mode = 0644
	}
	return writeJSONMode(root, "installation.json", state, mode)
}

func writeJSONMode(root *os.Root, name string, value any, mode os.FileMode) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	temporary := ".write-" + id
	if err := writeExclusive(root, temporary, data, mode); err != nil {
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}
