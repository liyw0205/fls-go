//go:build linux || android

package onlinescripts

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishInstallDirectory(parent, stage *os.Root, stageName, targetName string) error {
	parentInfo, err := parent.Lstat(stageName)
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
		return errors.Join(os.ErrInvalid, err)
	}
	stageInfo, err := stage.Stat(".")
	if err != nil || !os.SameFile(parentInfo, stageInfo) {
		return errors.Join(os.ErrInvalid, err)
	}
	directory, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return unix.Renameat2(int(directory.Fd()), stageName, int(directory.Fd()), targetName, unix.RENAME_NOREPLACE)
}
