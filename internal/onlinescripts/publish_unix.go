//go:build linux || android

package onlinescripts

import (
	"os"
	"path"

	"golang.org/x/sys/unix"
)

func publishInstall(parent *os.Root, temporary, target string) error {
	directory, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return unix.Renameat2(int(directory.Fd()), temporary, int(directory.Fd()), path.Base(target), unix.RENAME_NOREPLACE)
}
