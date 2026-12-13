package runner

import (
	"encoding/json"
	"os"

	"golang.org/x/sys/windows"
)

func privateDirectory(info os.FileInfo) bool { return info.IsDir() }

// LogIdentity describes a single-link log, shared by execution and import.
func LogIdentity(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrLog
	}
	var attributes windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &attributes); err != nil {
		return "", err
	}
	if attributes.NumberOfLinks != 1 || attributes.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", ErrLog
	}
	value, _ := json.Marshal(struct{ Volume, IndexHigh, IndexLow uint32 }{attributes.VolumeSerialNumber, attributes.FileIndexHigh, attributes.FileIndexLow})
	return string(value), nil
}
