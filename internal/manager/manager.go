package manager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Format  int       `json:"format_version"`
	ID      string    `json:"instance_id"`
	Root    string    `json:"program_root"`
	Data    string    `json:"data_dir"`
	Bin     string    `json:"bin_dir"`
	Host    string    `json:"platform"`
	Current *Snapshot `json:"current"`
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
	Paths      Paths
	Host       string
	checkpoint func(string) error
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

func (m *Manager) Run(options Options) (result Result, code int) {
	result = Result{Action: options.Action, State: "failed", Platform: m.Host, Service: "none", RetainedData: true, DryRun: options.DryRun}
	if options.Action != "install" && options.Action != "update" && options.Action != "uninstall" {
		result.Error = "unknown management action"
		return result, 2
	}
	if options.System || !options.NoStart {
		result.State = "unsupported"
		result.Error = "only offline user/no-start management is available"
		return result, 4
	}
	if options.Action != "install" && !options.Yes && !options.DryRun {
		result.Error = "update and uninstall require --yes"
		return result, 2
	}
	err := m.execute(options, &result)
	if err != nil {
		if errors.Is(err, platform.ErrBusy) {
			err = fail(6, "failed", err.Error())
		}
		value := failure(err)
		result.State = value.State
		result.Error = value.Message
		return result, value.Code
	}
	result.State = "success"
	return result, 0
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
	if options.DataDir != "" {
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
	if err := os.MkdirAll(filepath.Dir(paths.Root), 0700); err != nil {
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
		if err := os.Mkdir(paths.Root, 0700); err != nil {
			return err
		}
		state = &Installation{Format: 1, ID: id, Root: paths.Root, Data: paths.Data, Bin: paths.Bin, Host: m.Host}
		root, err := os.OpenRoot(paths.Root)
		if err != nil {
			return err
		}
		err = writeJSON(root, "installation.json", state)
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
	instance, err := platform.AcquireLock(filepath.Join(paths.Data, "instance.lock"))
	if err != nil {
		return err
	}
	defer instance.Close()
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
			return fail(4, "unsupported", "Windows offline replacement requires an external fls-goctl, not the installed active executable")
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
	id, err := randomID()
	if err != nil {
		return err
	}
	journal := Journal{Format: 1, Action: options.Action, Stage: ".txn-" + id, Previous: state.Current}
	if options.Action != "uninstall" {
		files := make(map[string]File)
		for name, entry := range pkg.Archive.Files {
			files[name] = File{int64(len(entry.Data)), digest(entry.Data), uint32(entry.Mode)}
		}
		binding, err := json.Marshal(platform.RuntimeBinding{ID: state.ID, Root: state.Root, DataDir: state.Data})
		if err != nil {
			return err
		}
		files[platform.BindingName] = File{int64(len(binding)), digest(binding), 0600}
		journal.Next = &Snapshot{Version: pkg.Manifest.Version, Commit: pkg.Manifest.Commit, Files: files}
		if err := writeJSON(root, "journal.json", journal); err != nil {
			return err
		}
		if err := root.Mkdir(journal.Stage, 0700); err != nil {
			return transactionError(err)
		}
		if err := m.point("preparing"); err != nil {
			return transactionError(err)
		}
		stage, err := root.OpenRoot(journal.Stage)
		if err != nil {
			return transactionError(err)
		}
		for name, entry := range pkg.Archive.Files {
			if err = writeExclusive(stage, name, entry.Data, entry.Mode); err != nil {
				break
			}
		}
		if err == nil {
			err = writeExclusive(stage, platform.BindingName, binding, 0600)
		}
		if err == nil {
			err = platform.SyncDirectory(stage)
		}
		stage.Close()
		if err != nil {
			return transactionError(err)
		}
		if err := m.point("prepared"); err != nil {
			return transactionError(err)
		}
		if err := verifySnapshot(root, journal.Stage, journal.Next); err != nil {
			return transactionError(err)
		}
	} else if err := writeJSON(root, "journal.json", journal); err != nil {
		return err
	}
	if err := m.point("before-switch"); err != nil {
		return transactionError(err)
	}
	if err := instance.Verify(data, "instance.lock"); err != nil {
		return fail(6, "unknown", err.Error())
	}
	if options.Action == "uninstall" {
		err = root.Rename("current", journal.Stage)
	} else if state.Current == nil {
		err = root.Rename(journal.Stage, "current")
	} else {
		err = switchDirectories(root, journal.Stage, m.Host)
	}
	if err != nil {
		return transactionError(err)
	}
	if err := platform.SyncDirectory(root); err != nil {
		return transactionError(err)
	}
	if err := m.point("switched"); err != nil {
		return transactionError(err)
	}
	if err := verifySnapshot(root, "current", journal.Next); err != nil {
		return transactionError(err)
	}
	if err := syncEntries(paths, state, options.Action != "uninstall"); err != nil {
		return transactionError(err)
	}
	state.Current = journal.Next
	if err := writeJSON(root, "installation.json", state); err != nil {
		return transactionError(err)
	}
	if err := m.point("committed"); err != nil {
		return transactionError(err)
	}
	if err := finishJournal(root, journal, m.Host); err != nil {
		return transactionError(err)
	}
	return nil
}
func transactionError(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return err
	}
	return fail(7, "failed", "offline transaction requires recovery; retained journal: "+err.Error())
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
func verifySnapshot(root *os.Root, path string, snapshot *Snapshot) error {
	return verifySnapshotFiles(root, path, snapshot, false)
}
func verifySnapshotFiles(root *os.Root, path string, snapshot *Snapshot, partial bool) error {
	info, err := root.Lstat(path)
	if snapshot == nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("unexpected current program directory")
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("program directory is linked or invalid")
	}
	dir, err := root.OpenRoot(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	entries, err := file.ReadDir(34)
	file.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) > 33 || len(snapshot.Files) > 33 {
		return errors.New("installed file count exceeded")
	}
	if !partial && len(entries) != len(snapshot.Files) {
		return errors.New("program directory contains unowned or missing members")
	}
	allowed := map[string]bool{platform.BindingName: true, "manifest.json": true, "THIRD_PARTY_NOTICES": true, "RUNNING.md": true, "LICENSE": true, "fls-go": true, "fls-goctl": true, "fls-go.exe": true, "fls-goctl.exe": true}
	for _, entry := range entries {
		expected, ok := snapshot.Files[entry.Name()]
		if !ok || !allowed[entry.Name()] {
			return errors.New("unowned program member")
		}
		info, err := dir.Lstat(entry.Name())
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() != expected.Size || info.Size() > 128<<20 {
			return errors.New("installed file changed or linked")
		}
		if runtime.GOOS != "windows" && uint32(info.Mode().Perm()) != expected.Mode {
			return errors.New("installed file permissions changed")
		}
		data, err := readRootFile(dir, entry.Name(), 128<<20)
		if err != nil {
			return err
		}
		if digest(data) != expected.SHA256 {
			return errors.New("installed file hash changed")
		}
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
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	temporary := ".write-" + id
	if err := writeExclusive(root, temporary, data, 0600); err != nil {
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}

func readJournal(root *os.Root) (*Journal, error) {
	info, err := root.Lstat("journal.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fail(6, "unknown", "unsafe installation journal")
	}
	data, err := readRootFile(root, "journal.json", 1<<20)
	if err != nil {
		return nil, err
	}
	var journal Journal
	if err := json.Unmarshal(data, &journal); err != nil {
		return nil, fail(6, "unknown", "invalid installation journal")
	}
	if journal.Format != 1 || len(journal.Stage) != 37 || !strings.HasPrefix(journal.Stage, ".txn-") || !commitPattern.MatchString(journal.Stage[5:]+"00000000") || (journal.Action != "install" && journal.Action != "update" && journal.Action != "uninstall") {
		return nil, fail(6, "unknown", "invalid journal ownership")
	}
	if journal.Action == "install" && (journal.Previous != nil || journal.Next == nil) || journal.Action == "update" && (journal.Previous == nil || journal.Next == nil) || journal.Action == "uninstall" && (journal.Previous == nil || journal.Next != nil) {
		return nil, fail(6, "unknown", "invalid journal action/snapshots")
	}
	for _, snapshot := range []*Snapshot{journal.Previous, journal.Next} {
		if snapshot != nil && (!versionPattern.MatchString(snapshot.Version) || !commitPattern.MatchString(snapshot.Commit) || len(snapshot.Files) < 6 || len(snapshot.Files) > 33) {
			return nil, fail(6, "unknown", "invalid journal snapshot identity")
		}
	}
	if journal.Action == "update" && !newerVersion(journal.Next.Version, journal.Previous.Version) {
		return nil, fail(6, "unknown", "journal update must be strictly newer")
	}
	return &journal, nil
}
func matchesPackage(pkg Package, snapshot *Snapshot) bool {
	if snapshot == nil || snapshot.Version != pkg.Manifest.Version || snapshot.Commit != pkg.Manifest.Commit || len(snapshot.Files) != len(pkg.Archive.Files)+1 {
		return false
	}
	for name, entry := range pkg.Archive.Files {
		if snapshot.Files[name] != (File{int64(len(entry.Data)), digest(entry.Data), uint32(entry.Mode)}) {
			return false
		}
	}
	return true
}
func (m *Manager) recover(root *os.Root, state *Installation, paths Paths) error {
	pending, err := readJournal(root)
	if err != nil {
		return err
	}
	if pending == nil {
		return nil
	}
	journal := *pending
	if reflect.DeepEqual(state.Current, journal.Next) && verifySnapshot(root, "current", journal.Next) == nil {
		return finishJournal(root, journal, m.Host)
	}
	if !reflect.DeepEqual(state.Current, journal.Previous) {
		return fail(6, "unknown", "journal does not match installed ownership")
	}
	if verifySnapshot(root, "current", journal.Previous) != nil {
		if journal.Next != nil && verifySnapshot(root, "current", journal.Next) == nil {
			if journal.Previous == nil {
				if err := root.Rename("current", journal.Stage); err != nil {
					return transactionError(err)
				}
			} else {
				old := journal.Stage
				if strings.HasPrefix(m.Host, "windows_") {
					old += "-old"
				}
				if err := verifySnapshot(root, old, journal.Previous); err != nil {
					return fail(6, "unknown", "previous programs cannot be verified for recovery")
				}
				if strings.HasPrefix(m.Host, "windows_") {
					if err := root.Rename("current", journal.Stage); err != nil {
						return transactionError(err)
					}
					if err := root.Rename(old, "current"); err != nil {
						return transactionError(err)
					}
				} else if err := platform.ExchangeDirectories(root, journal.Stage, "current"); err != nil {
					return transactionError(err)
				}
			}
		} else if _, err := root.Lstat("current"); errors.Is(err, os.ErrNotExist) && journal.Previous != nil {
			old := journal.Stage
			if journal.Action == "update" && strings.HasPrefix(m.Host, "windows_") {
				old += "-old"
			}
			if err := verifySnapshot(root, old, journal.Previous); err != nil {
				return fail(6, "unknown", "missing current programs and no verified previous programs")
			}
			if err := root.Rename(old, "current"); err != nil {
				return transactionError(err)
			}
		} else {
			return fail(6, "unknown", "current programs cannot be verified for recovery")
		}
	}
	if err := verifySnapshot(root, "current", journal.Previous); err != nil {
		return fail(6, "unknown", err.Error())
	}
	if err := syncEntries(paths, state, journal.Previous != nil); err != nil {
		return transactionError(err)
	}
	if err := platform.SyncDirectory(root); err != nil {
		return transactionError(err)
	}
	// Failed preparation is retained under its random transaction name. It is
	// never used as the current program or deleted as an unverified backup.
	if err := root.Remove("journal.json"); err != nil {
		return transactionError(err)
	}
	return platform.SyncDirectory(root)
}
func finishJournal(root *os.Root, journal Journal, host string) error {
	old := journal.Stage
	if journal.Action == "update" && strings.HasPrefix(host, "windows_") {
		old += "-old"
	}
	if _, err := root.Lstat(old); err == nil {
		if err := verifySnapshotFiles(root, old, journal.Previous, journal.Cleanup); err != nil {
			return fail(6, "unknown", "committed transaction has an unverified previous directory")
		}
		if !journal.Cleanup {
			journal.Cleanup = true
			if err := writeJSON(root, "journal.json", journal); err != nil {
				return err
			}
		}
		if err := root.RemoveAll(old); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := root.Remove("journal.json"); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}
