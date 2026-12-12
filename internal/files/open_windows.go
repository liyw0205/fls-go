package files

import (
	"os"

	"golang.org/x/sys/windows"
)

func openRead(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func singleLink(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return ErrUnsafe
	}
	var attributes windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &attributes); err != nil {
		return err
	}
	if attributes.NumberOfLinks != 1 || attributes.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrUnsafe
	}
	return nil
}
