//go:build !windows

package store

import (
	"encoding/json"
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

// Keep the JSON representation identical to runner.LogIdentity.
func backupLogIdentity(file *os.File) (string, error) {
	if err := backupRegularFile(file); err != nil {
		return "", err
	}
	info, err := file.Stat()
	if err != nil || info.Mode().Perm()&0077 != 0 {
		return "", errors.Join(ErrBusinessBackup, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ErrBusinessBackup
	}
	value, err := json.Marshal(struct{ Device, Inode uint64 }{uint64(stat.Dev), uint64(stat.Ino)})
	return string(value), err
}
