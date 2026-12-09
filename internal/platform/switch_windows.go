package platform

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
)

func ExchangeDirectories(_ *os.Root, _, _ string) error {
	return errors.New("directory exchange is unavailable on Windows")
}

// Windows stopped-instance swaps are journaled by the external manager.
// An installed manager may not replace its own active executable.
func SyncDirectory(_ *os.Root) error { return nil }

func AvailableBytes(root *os.Root) (uint64, error) {
	path, err := windows.UTF16PtrFromString(root.Name())
	if err != nil {
		return 0, err
	}
	var available uint64
	err = windows.GetDiskFreeSpaceEx(path, &available, nil, nil)
	return available, err
}
