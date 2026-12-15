//go:build linux || android

package store

import (
	"os"

	"golang.org/x/sys/unix"
)

func publishBusinessFile(parent *os.Root, temporary, target string) error {
	directory, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return unix.Renameat2(int(directory.Fd()), temporary, int(directory.Fd()), target, unix.RENAME_NOREPLACE)
}
