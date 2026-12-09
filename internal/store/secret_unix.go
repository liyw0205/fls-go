//go:build !windows

package store

import (
	"os"
	"syscall"
)

func checkSecretRoot(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0022 != 0 {
		return ErrUnsafePath
	}
	return nil
}

func protectSecret(_ string, file *os.File, _ bool, directory bool) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !private(info) {
		return ErrUnsafePath
	}
	if !directory {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 {
			return ErrUnsafePath
		}
	}
	return nil
}

func syncSecretDirectory(file *os.File) error { return file.Sync() }
