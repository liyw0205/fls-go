package manager

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"fls-go/internal/platform"
)

func (m *Manager) applyTransaction(options Options, state *Installation, pkg Package, paths Paths, root *os.Root, instance *platform.Lock, data *os.Root) error {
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
		bindingMode := os.FileMode(0600)
		if options.System {
			bindingMode = 0644
		}
		files[platform.BindingName] = File{int64(len(binding)), digest(binding), uint32(bindingMode)}
		journal.Next = &Snapshot{Version: pkg.Manifest.Version, Commit: pkg.Manifest.Commit, Files: files}
		if err := writeJSON(root, "journal.json", journal); err != nil {
			return err
		}
		if err := root.Mkdir(journal.Stage, installationRootMode(paths)); err != nil {
			return transactionError(err)
		}
		if paths.System {
			if err := os.Chmod(filepath.Join(paths.Root, journal.Stage), installationRootMode(paths)); err != nil {
				return transactionError(err)
			}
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
			err = writeExclusive(stage, platform.BindingName, binding, bindingMode)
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
	if err := writeInstallationJSON(root, state, paths.System); err != nil {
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
