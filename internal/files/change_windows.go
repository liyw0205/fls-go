//go:build windows

package files

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func changeWindowsMove(source *os.Root, sourceIdentity string, destination *os.Root, destinationIdentity, oldName, newName string) error {
	locks := &updatePathLocks{}
	defer locks.close()
	from, err := locks.pin(source, sourceIdentity)
	if err != nil {
		return err
	}
	if err := locks.ancestors(from); err != nil {
		return err
	}
	to, err := locks.pin(destination, destinationIdentity)
	if err != nil {
		return err
	}
	if err := locks.ancestors(to); err != nil {
		return err
	}
	fromPath := filepath.Join(from, oldName)
	toPath := filepath.Join(to, newName)
	if strings.EqualFold(fromPath, toPath) {
		return ErrInvalid
	}
	old, err := windows.UTF16PtrFromString(fromPath)
	if err != nil {
		return err
	}
	next, err := windows.UTF16PtrFromString(toPath)
	if err != nil {
		return err
	}
	return errors.Join(windows.MoveFileEx(old, next, windows.MOVEFILE_WRITE_THROUGH))
}

func stageChange(source, stage *os.Root, record changeRecord) error {
	return changeWindowsMove(source, record.SourceParentIdentity, stage, record.StageIdentity, path.Base(record.SourcePath), record.Temporary)
}

func publishChange(stage, destination *os.Root, record changeRecord) error {
	return changeWindowsMove(stage, record.StageIdentity, destination, record.DestinationParentIdentity, record.Temporary, path.Base(record.DestinationPath))
}

func restoreChange(stage, source *os.Root, record changeRecord) error {
	return changeWindowsMove(stage, record.StageIdentity, source, record.SourceParentIdentity, record.Temporary, path.Base(record.SourcePath))
}
