//go:build linux || android

package files

import (
	"os"
	"path"

	"golang.org/x/sys/unix"
)

func stageChange(source, stage *os.Root, record changeRecord) error {
	from, err := source.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := stage.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	return unix.Renameat2(int(from.Fd()), path.Base(record.SourcePath), int(to.Fd()), record.Temporary, unix.RENAME_NOREPLACE)
}

func publishChange(stage, destination *os.Root, record changeRecord) error {
	from, err := stage.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := destination.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	return unix.Renameat2(int(from.Fd()), record.Temporary, int(to.Fd()), path.Base(record.DestinationPath), unix.RENAME_NOREPLACE)
}

func restoreChange(stage, source *os.Root, record changeRecord) error {
	from, err := stage.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := source.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	return unix.Renameat2(int(from.Fd()), record.Temporary, int(to.Fd()), path.Base(record.SourcePath), unix.RENAME_NOREPLACE)
}
