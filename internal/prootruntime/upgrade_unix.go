//go:build linux || android

package prootruntime

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"fls-go/internal/platform"
	"golang.org/x/sys/unix"
)

type runtimeUpdateJournal struct {
	FormatVersion int    `json:"format_version"`
	Stage         string `json:"stage"`
	PreviousSHA   string `json:"previous_sha256"`
	CandidateSHA  string `json:"candidate_sha256"`
}

func UpgradeRuntime(rootPath, sourceDir string) (RuntimeInstallation, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return RuntimeInstallation{}, ErrUnsupported
	}
	if err := runtimeRoot(rootPath); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := checkedPath(sourceDir); err != nil {
		return RuntimeInstallation{}, err
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return RuntimeInstallation{}, ErrUnsupported
	}
	return upgradeRuntime(rootPath, sourceDir, architecture)
}

func RestoreRuntime(rootPath string) (RuntimeInstallation, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return RuntimeInstallation{}, ErrUnsupported
	}
	if err := runtimeRoot(rootPath); err != nil {
		return RuntimeInstallation{}, err
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return RuntimeInstallation{}, ErrUnsupported
	}
	return restoreRuntime(rootPath, architecture)
}

func DiscardPreviousRuntime(rootPath string) (RuntimeInstallation, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return RuntimeInstallation{}, ErrUnsupported
	}
	if err := runtimeRoot(rootPath); err != nil {
		return RuntimeInstallation{}, err
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return RuntimeInstallation{}, ErrUnsupported
	}
	return discardPreviousRuntime(rootPath, architecture)
}

func upgradeRuntime(rootPath, sourceDir, architecture string) (result RuntimeInstallation, resultErr error) {
	if err := verifyPrivateDirectory(sourceDir); err != nil {
		return RuntimeInstallation{}, err
	}
	if within(rootPath, sourceDir) || within(sourceDir, rootPath) {
		return RuntimeInstallation{}, errors.New("runtime source and install root must not overlap")
	}
	if err := validateRuntimeManifest(sourceDir, architecture); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := validateRuntimeFiles(sourceDir); err != nil {
		return RuntimeInstallation{}, err
	}
	state, lock, err := acquireInactiveRuntime(rootPath)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer state.Close()
	defer lock.Close()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer root.Close()
	if err := recoverRuntimeUpdate(rootPath, root, architecture); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := cleanUnjournaledRuntimeStages(root); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := verifyPrivateDirectory(filepath.Join(rootPath, "programs")); err != nil {
		return RuntimeInstallation{}, err
	}
	currentSHA, err := verifiedRuntimeDigest(rootPath, "runtime", architecture)
	if err != nil {
		return RuntimeInstallation{}, fmt.Errorf("current runtime: %w", err)
	}
	if _, err := root.Lstat("runtime.previous"); !errors.Is(err, os.ErrNotExist) {
		return RuntimeInstallation{}, errors.New("a previous runtime is retained; restore it or explicitly discard it before another upgrade")
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return RuntimeInstallation{}, err
	}
	stage := ".runtime-upgrade-" + hex.EncodeToString(id)
	if err := root.Mkdir(stage, 0700); err != nil {
		return RuntimeInstallation{}, err
	}
	stagePublished := false
	defer func() {
		if !stagePublished {
			if err := root.RemoveAll(stage); err != nil {
				resultErr = errors.Join(resultErr, err)
			} else if err := platform.SyncDirectory(root); err != nil {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	if err := copyRuntimeTree(sourceDir, filepath.Join(rootPath, stage)); err != nil {
		return RuntimeInstallation{}, err
	}
	candidateSHA, err := verifiedRuntimeDigest(rootPath, stage, architecture)
	if err != nil {
		return RuntimeInstallation{}, fmt.Errorf("candidate runtime: %w", err)
	}
	if candidateSHA == currentSHA {
		return RuntimeInstallation{}, errors.New("candidate runtime is identical to the active runtime")
	}
	journal := runtimeUpdateJournal{FormatVersion: 1, Stage: stage, PreviousSHA: currentSHA, CandidateSHA: candidateSHA}
	stagePublished = true
	if err := writeRuntimeUpdateJournal(root, journal); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := platform.ExchangeDirectories(root, "runtime", stage); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := platform.SyncDirectory(root); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous"), Error: errorMessage(err)}, err
	}
	if err := renameRuntimeNoReplace(root, stage, "runtime.previous"); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous"), Error: errorMessage(err)}, err
	}
	if err := platform.SyncDirectory(root); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous"), Error: errorMessage(err)}, err
	}
	if err := root.Remove(".runtime-update.json"); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous"), Error: errorMessage(err)}, err
	}
	if err := platform.SyncDirectory(root); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous"), Error: errorMessage(err)}, err
	}
	return RuntimeInstallation{State: "upgraded", Architecture: architecture, RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous")}, nil
}

func restoreRuntime(rootPath, architecture string) (RuntimeInstallation, error) {
	state, lock, err := acquireInactiveRuntime(rootPath)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer state.Close()
	defer lock.Close()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer root.Close()
	if err := recoverRuntimeUpdate(rootPath, root, architecture); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := cleanUnjournaledRuntimeStages(root); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := verifyPrivateDirectory(filepath.Join(rootPath, "programs")); err != nil {
		return RuntimeInstallation{}, err
	}
	if _, err := verifiedRuntimeDigest(rootPath, "runtime", architecture); err != nil {
		return RuntimeInstallation{}, fmt.Errorf("current runtime: %w", err)
	}
	if _, err := verifiedRuntimeDigest(rootPath, "runtime.previous", architecture); err != nil {
		return RuntimeInstallation{}, fmt.Errorf("previous runtime: %w", err)
	}
	if err := platform.ExchangeDirectories(root, "runtime", "runtime.previous"); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := platform.SyncDirectory(root); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous"), Error: errorMessage(err)}, err
	}
	return RuntimeInstallation{State: "restored", Architecture: architecture, RuntimeDir: filepath.Join(rootPath, "runtime"), PreviousRuntimeDir: filepath.Join(rootPath, "runtime.previous")}, nil
}

func discardPreviousRuntime(rootPath, architecture string) (RuntimeInstallation, error) {
	state, lock, err := acquireInactiveRuntime(rootPath)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer state.Close()
	defer lock.Close()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer root.Close()
	if err := recoverRuntimeUpdate(rootPath, root, architecture); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := cleanUnjournaledRuntimeStages(root); err != nil {
		return RuntimeInstallation{}, err
	}
	if _, err := verifiedRuntimeDigest(rootPath, "runtime", architecture); err != nil {
		return RuntimeInstallation{}, fmt.Errorf("current runtime: %w", err)
	}
	if _, err := verifiedRuntimeDigest(rootPath, "runtime.previous", architecture); err != nil {
		return RuntimeInstallation{}, fmt.Errorf("previous runtime: %w", err)
	}
	if err := root.RemoveAll("runtime.previous"); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := platform.SyncDirectory(root); err != nil {
		return RuntimeInstallation{State: "unknown", RuntimeDir: filepath.Join(rootPath, "runtime"), Error: errorMessage(err)}, err
	}
	return RuntimeInstallation{State: "previous_discarded", Architecture: architecture, RuntimeDir: filepath.Join(rootPath, "runtime")}, nil
}

func verifiedRuntimeDigest(rootPath, name, architecture string) (string, error) {
	directory := filepath.Join(rootPath, name)
	info, err := os.Lstat(directory)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("runtime directory must be private and unlinked")
	}
	if err := validateRuntimeManifest(directory, architecture); err != nil {
		return "", err
	}
	if err := validateRuntimeFiles(directory); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(directory, "manifest.json"))
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func writeRuntimeUpdateJournal(root *os.Root, journal runtimeUpdateJournal) error {
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	temporary := runtimeJournalTemporary(journal.Stage)
	file, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		return errors.Join(err, root.Remove(temporary))
	}
	if err := renameRuntimeNoReplace(root, temporary, ".runtime-update.json"); err != nil {
		return errors.Join(err, root.Remove(temporary))
	}
	return platform.SyncDirectory(root)
}

func readRuntimeUpdateJournal(root *os.Root) (runtimeUpdateJournal, error) {
	info, err := root.Lstat(".runtime-update.json")
	if err != nil {
		return runtimeUpdateJournal{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || info.Size() > 4096 {
		return runtimeUpdateJournal{}, errors.New("invalid runtime update journal")
	}
	file, err := root.Open(".runtime-update.json")
	if err != nil {
		return runtimeUpdateJournal{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return runtimeUpdateJournal{}, errors.New("runtime update journal changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || int64(len(data)) != info.Size() {
		return runtimeUpdateJournal{}, errors.New("runtime update journal changed while reading")
	}
	var journal runtimeUpdateJournal
	if err := decodeJSON(data, &journal); err != nil {
		return runtimeUpdateJournal{}, err
	}
	if journal.FormatVersion != 1 || !validRuntimeStage(journal.Stage) || !validSHA256(journal.PreviousSHA) || !validSHA256(journal.CandidateSHA) || journal.PreviousSHA == journal.CandidateSHA {
		return runtimeUpdateJournal{}, errors.New("invalid runtime update journal identity")
	}
	return journal, nil
}

func recoverRuntimeUpdate(rootPath string, root *os.Root, architecture string) error {
	journal, err := readRuntimeUpdateJournal(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	active, activeErr := verifiedRuntimeDigest(rootPath, "runtime", architecture)
	stage, stageErr := verifiedRuntimeDigest(rootPath, journal.Stage, architecture)
	previous, previousErr := verifiedRuntimeDigest(rootPath, "runtime.previous", architecture)
	activeIsNew := activeErr == nil && active == journal.CandidateSHA
	activeIsOld := activeErr == nil && active == journal.PreviousSHA
	stageIsNew := stageErr == nil && stage == journal.CandidateSHA
	stageIsOld := stageErr == nil && stage == journal.PreviousSHA
	previousIsOld := previousErr == nil && previous == journal.PreviousSHA
	switch {
	case activeIsOld && stageIsNew && errors.Is(previousErr, os.ErrNotExist):
		if err := root.RemoveAll(journal.Stage); err != nil {
			return err
		}
	case activeIsNew && stageIsOld && errors.Is(previousErr, os.ErrNotExist):
		if err := renameRuntimeNoReplace(root, journal.Stage, "runtime.previous"); err != nil {
			return err
		}
	case activeIsNew && errors.Is(stageErr, os.ErrNotExist) && previousIsOld:
	default:
		return errors.New("runtime update state is ambiguous; no files were changed")
	}
	if err := platform.SyncDirectory(root); err != nil {
		return err
	}
	if err := root.Remove(".runtime-update.json"); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}

func cleanUnjournaledRuntimeStages(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, readErr := directory.ReadDir(-1)
	closeErr := directory.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".runtime-update-") && validRuntimeJournalTemporary(name) {
			if err := root.Remove(name); err != nil {
				return err
			}
			continue
		}
		if !strings.HasPrefix(name, ".runtime-upgrade-") {
			continue
		}
		if !validRuntimeStage(name) {
			return errors.New("invalid runtime upgrade staging path")
		}
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	}
	return platform.SyncDirectory(root)
}

func renameRuntimeNoReplace(root *os.Root, source, destination string) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return unix.Renameat2(int(directory.Fd()), source, int(directory.Fd()), destination, unix.RENAME_NOREPLACE)
}

func validRuntimeStage(value string) bool {
	if !strings.HasPrefix(value, ".runtime-upgrade-") || len(value) != len(".runtime-upgrade-")+32 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, ".runtime-upgrade-"))
	return err == nil
}

func runtimeJournalTemporary(stage string) string {
	return ".runtime-update-" + strings.TrimPrefix(stage, ".runtime-upgrade-") + ".tmp"
}

func validRuntimeJournalTemporary(value string) bool {
	const prefix, suffix = ".runtime-update-", ".tmp"
	if !strings.HasPrefix(value, prefix) || !strings.HasSuffix(value, suffix) || len(value) != len(prefix)+32+len(suffix) {
		return false
	}
	_, err := hex.DecodeString(value[len(prefix) : len(value)-len(suffix)])
	return err == nil
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && strings.ToLower(value) == value
}
