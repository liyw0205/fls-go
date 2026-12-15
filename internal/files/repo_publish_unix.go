//go:build linux || android

package files

import (
	"os"
	"path"

	"golang.org/x/sys/unix"
)

func publishRepoDirectory(parent, stage *os.Root, _, _, target string) error {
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
	return unix.Renameat2(int(stageFile.Fd()), "repo", int(parentFile.Fd()), path.Base(target), unix.RENAME_NOREPLACE)
}
