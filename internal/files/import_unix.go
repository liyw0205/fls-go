//go:build linux || android

package files

import (
	"os"
	"path"

	"golang.org/x/sys/unix"
)

func publishImport(parent, _ *os.Root, record ImportRecord) error {
	file, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	return unix.Renameat2(int(file.Fd()), path.Join(updateDirectory, record.Temporary), int(file.Fd()), path.Base(record.Path), unix.RENAME_NOREPLACE)
}

func importModeMatches(info os.FileInfo, mode uint32) bool {
	return uint32(info.Mode().Perm()) == mode
}
