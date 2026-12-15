//go:build windows

package onlinescripts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func publishInstallDirectory(parent, stage *os.Root, stageName, targetName string) error {
	parentPath, stagePath := parent.Name(), stage.Name()
	actualParent, err := os.Stat(parentPath)
	if err != nil {
		return err
	}
	expectedParent, err := parent.Stat(".")
	if err != nil || !os.SameFile(actualParent, expectedParent) {
		return errors.Join(os.ErrInvalid, err)
	}
	actualStage, err := os.Stat(stagePath)
	if err != nil {
		return err
	}
	expectedStage, err := stage.Stat(".")
	if err != nil || !os.SameFile(actualStage, expectedStage) || !strings.EqualFold(filepath.Dir(stagePath), parentPath) || !strings.EqualFold(filepath.Base(stagePath), stageName) {
		return errors.Join(os.ErrInvalid, err)
	}
	from, err := windows.UTF16PtrFromString(stagePath)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(parentPath, targetName))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}
