//go:build windows

package files

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func publishRepoDirectory(parent, stage *os.Root, parentPath, stagePath, target string) error {
	if err := verifyRepoRootPath(parent, parentPath); err != nil {
		return err
	}
	if err := verifyRepoRootPath(stage, stagePath); err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(filepath.Join(stagePath, "repo"))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(parentPath, filepath.Base(target)))
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return err
	}
	return nil
}

func verifyRepoRootPath(root *os.Root, name string) error {
	actual, err := os.Stat(name)
	if err != nil {
		return err
	}
	expected, err := root.Stat(".")
	if err != nil || !os.SameFile(actual, expected) {
		return ErrRepoUnknown
	}
	return nil
}
