//go:build windows

package store

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func backupRegularFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.Join(ErrBusinessBackup, err)
	}
	var details windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &details); err != nil || details.NumberOfLinks != 1 {
		return errors.Join(ErrBusinessBackup, err)
	}
	return nil
}
