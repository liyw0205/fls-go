package manager

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"fls-go/internal/platform"
)

const updateStatusDirectory = ".fls-go-update-status"

var updateOperationPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type updateStatusRecord struct {
	Format     int
	InstanceID string
	Result     Result
}

func updateStatusPath(dataDir, operationID, phase string) (string, error) {
	if !updateOperationPattern.MatchString(operationID) || phase != "scheduled" && phase != "result" {
		return "", errors.New("invalid update operation identity")
	}
	directory := filepath.Join(dataDir, updateStatusDirectory)
	if _, err := safePath(directory); err != nil {
		return "", err
	}
	return filepath.Join(directory, operationID+"."+phase+".json"), nil
}

func writeUpdateStatus(installation *Installation, phase string, result Result) error {
	path, err := updateStatusPath(installation.Data, result.OperationID, phase)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if _, err := safePath(filepath.Dir(path)); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	// Serialize publishers so the atomic JSON rename cannot replace a receipt.
	lockName := result.OperationID + ".lock"
	lock, err := platform.AcquireLock(filepath.Join(filepath.Dir(path), lockName))
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lock.Verify(root, lockName); err != nil {
		return err
	}
	if _, err := root.Lstat(filepath.Base(path)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("update operation receipt already exists or is inaccessible")
	}
	return writeJSON(root, filepath.Base(path), updateStatusRecord{Format: 1, InstanceID: installation.ID, Result: result})
}

func (m *Manager) UpdateStatus(operationID string) (Result, int) {
	result := Result{Action: "update", State: "failed", Platform: m.Host, Service: "none", RetainedData: true}
	if !updateOperationPattern.MatchString(operationID) {
		result.Error = "invalid update operation ID"
		return result, 2
	}
	state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
	if err != nil || state == nil || state.Current == nil || state.System != m.Paths.System {
		result.Error = "could not verify the installed update operation owner"
		return result, 3
	}
	paths := m.Paths
	paths.Data = state.Data
	if err := checkDataOwner(paths, state); err != nil {
		result.Error = "could not verify the installed update operation owner"
		return result, 3
	}
	path, err := updateStatusPath(state.Data, operationID, "result")
	if err != nil {
		result.Error = "update operation status is unavailable"
		return result, 3
	}
	terminal := true
	data, err := readFile(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		terminal = false
		path, err = updateStatusPath(state.Data, operationID, "scheduled")
		if err == nil {
			data, err = readFile(path, 1<<20)
		}
	}
	if err != nil {
		result.Error = "update operation status is unavailable"
		return result, 3
	}
	var record updateStatusRecord
	err = json.Unmarshal(data, &record)
	stored := record.Result
	validState := stored.State == "success" && stored.ExitCode == 0 ||
		(stored.State == "failed" || stored.State == "unknown" || stored.State == "unsupported" || stored.State == "not_managed") && stored.ExitCode >= 2 && stored.ExitCode <= 7
	if !terminal {
		validState = stored.State == "scheduled" && stored.ExitCode == 6
	}
	if err != nil || record.Format != 1 || record.InstanceID != state.ID || !validState ||
		stored.OperationID != operationID || stored.Action != "update" || stored.Platform != m.Host ||
		!samePath(stored.DataDir, state.Data) || !samePath(stored.ProgramDir, filepath.Join(state.Root, "current")) || !stored.RetainedData || stored.DryRun {
		result.Error = "update operation status is invalid"
		return result, 3
	}
	if terminal {
		m.cleanupReplacement(state, stored.OperationID)
	} else {
		stored.Error = "update helper outcome is unconfirmed; query the original operation before retrying"
	}
	return stored, stored.ExitCode
}
