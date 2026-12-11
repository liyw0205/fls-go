package manager

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"runtime"
	"strings"

	"fls-go/internal/platform"
)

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
