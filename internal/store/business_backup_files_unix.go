//go:build !windows

package store

import (
	"errors"
	"os"
	"syscall"
)

func backupRegularFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.Join(ErrBusinessBackup, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return ErrBusinessBackup
	}
	return nil
}
