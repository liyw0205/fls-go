package files

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func publishDirectory(parentRoot, stageRoot *os.Root, record directoryRecord) error {
	locks := &updatePathLocks{}
	defer locks.close()
	parent, err := locks.pin(parentRoot, record.ParentIdentity)
	if err != nil {
		return err
	}
	if err := locks.ancestors(parent); err != nil {
		return err
	}
	stage, err := locks.pin(stageRoot, record.StageIdentity)
	if err != nil || !strings.EqualFold(stage, filepath.Join(parent, updateDirectory)) {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if err := locks.ancestors(stage); err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(filepath.Join(stage, record.Temporary))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(parent, path.Base(record.Path)))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}
