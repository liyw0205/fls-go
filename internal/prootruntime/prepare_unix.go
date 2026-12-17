//go:build linux || android

package prootruntime

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
	"fls-go/internal/releasearchive"
	"golang.org/x/sys/unix"
)

func acquireInactiveRuntime(path string) (*os.Root, *platform.Lock, error) {
	control := filepath.Join(path, "control")
	if err := privateDirectory(control); err != nil {
		return nil, nil, err
	}
	state, err := os.OpenRoot(control)
	if err != nil {
		return nil, nil, err
	}
	lock, err := platform.AcquireLock(filepath.Join(control, "supervisor.lock"))
	if err != nil {
		state.Close()
		return nil, nil, err
	}
	fail := func(err error) (*os.Root, *platform.Lock, error) {
		return nil, nil, errors.Join(err, lock.Close(), state.Close())
	}
	if err := lock.Verify(state, "supervisor.lock"); err != nil {
		return fail(err)
	}
	previous, stateErr := readState(state)
	if stateErr != nil && !errors.Is(stateErr, os.ErrNotExist) {
		return fail(stateErr)
	}
	if stateErr == nil && !previous.TreeReleased {
		return fail(platform.ErrBusy)
	}
	info, socketErr := state.Lstat("control.sock")
	if socketErr == nil {
		if stateErr != nil || previous.InstanceID == "" || !previous.TreeReleased || info.Mode()&os.ModeSocket == 0 {
			return fail(errors.New("unowned runtime control socket"))
		}
	} else if !errors.Is(socketErr, os.ErrNotExist) {
		return fail(socketErr)
	}
	return state, lock, nil
}

func preparePackage(path string, pkg manager.Package) (Prepared, error) {
	if err := privateDirectory(path); err != nil {
		return Prepared{}, err
	}
	state, lock, err := acquireInactiveRuntime(path)
	if err != nil {
		return Prepared{}, err
	}
	defer state.Close()
	defer lock.Close()
	return preparePackageLocked(path, pkg)
}

func preparePackageLocked(path string, pkg manager.Package) (Prepared, error) {
	programs := filepath.Join(path, "programs")
	if err := privateDirectory(programs); err != nil {
		return Prepared{}, err
	}
	root, err := os.OpenRoot(programs)
	if err != nil {
		return Prepared{}, err
	}
	defer root.Close()
	if _, err := root.Lstat(pkg.Archive.Root); !errors.Is(err, os.ErrNotExist) {
		return Prepared{}, errors.New("program destination already exists or is inaccessible; no files were replaced")
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return Prepared{}, err
	}
	stage := ".prepare-" + hex.EncodeToString(id)
	if err := root.Mkdir(stage, 0700); err != nil {
		return Prepared{}, err
	}
	// A failed preparation retains its private stage, never promotes partial files.
	if err := releasearchive.Extract(pkg.Archive, filepath.Join(programs, stage)); err != nil {
		return Prepared{}, err
	}
	staged, err := root.OpenRoot(filepath.Join(stage, pkg.Archive.Root))
	if err != nil {
		return Prepared{}, err
	}
	err = errors.Join(platform.SyncDirectory(staged), staged.Close())
	if err != nil {
		return Prepared{}, err
	}
	directory, err := root.Open(".")
	if err != nil {
		return Prepared{}, err
	}
	defer directory.Close()
	if err := unix.Renameat2(int(directory.Fd()), filepath.Join(stage, pkg.Archive.Root), int(directory.Fd()), pkg.Archive.Root, unix.RENAME_NOREPLACE); err != nil {
		return Prepared{}, err
	}
	result := Prepared{State: "prepared", Version: pkg.Manifest.Version, ProgramDir: filepath.Join(programs, pkg.Archive.Root)}
	if err := errors.Join(root.Remove(stage), platform.SyncDirectory(root)); err != nil {
		result.State, result.Error = "unknown", errorMessage(err)
		return result, err
	}
	return result, nil
}
