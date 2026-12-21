//go:build windows

package store

import (
	"encoding/json"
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

// Keep the JSON representation identical to runner.LogIdentity.
func backupLogIdentity(file *os.File) (string, error) {
	if err := backupRegularFile(file); err != nil {
		return "", err
	}
	var details windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &details); err != nil || details.NumberOfLinks != 1 || details.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", errors.Join(ErrBusinessBackup, err)
	}
	value, err := json.Marshal(struct{ Volume, IndexHigh, IndexLow uint32 }{details.VolumeSerialNumber, details.FileIndexHigh, details.FileIndexLow})
	return string(value), err
}
