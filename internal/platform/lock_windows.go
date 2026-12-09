package platform

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockFile(file *os.File) error {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}

func singleLink(file *os.File, info os.FileInfo) bool {
	var details windows.ByHandleFileInformation
	return info.Mode().IsRegular() && windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &details) == nil && details.NumberOfLinks == 1
}
