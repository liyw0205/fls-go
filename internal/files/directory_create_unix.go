//go:build linux || android

package files

import (
	"os"
	"path"

	"golang.org/x/sys/unix"
)

func publishDirectory(parent, stage *os.Root, record directoryRecord) error {
	parentFile, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer parentFile.Close()
	stageFile, err := stage.Open(".")
	if err != nil {
		return err
	}
	defer stageFile.Close()
	return unix.Renameat2(int(stageFile.Fd()), record.Temporary, int(parentFile.Fd()), path.Base(record.Path), unix.RENAME_NOREPLACE)
}
