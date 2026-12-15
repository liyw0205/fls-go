//go:build windows

package store

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func publishBusinessFile(parent *os.Root, temporary, target string) error {
	name, err := businessBackupParentPath(parent)
	if err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(filepath.Join(name, temporary))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(name, target))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}

func businessBackupParentPath(parent *os.Root) (string, error) {
	name := parent.Name()
	actual, err := os.Stat(name)
	if err != nil {
		return "", err
	}
	expected, err := parent.Stat(".")
	if err != nil || !os.SameFile(actual, expected) {
		return "", errors.Join(ErrUnsafePath, err)
	}
	return name, nil
}
