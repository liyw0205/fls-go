//go:build linux || android

package runner

import (
	"encoding/json"
	"os"
	"syscall"
)

func privateDirectory(info os.FileInfo) bool { return info.Mode().Perm()&0077 == 0 }

// LogIdentity describes a private single-link log, shared by execution and import.
func LogIdentity(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Nlink != 1 {
		return "", ErrLog
	}
	value, _ := json.Marshal(struct{ Device, Inode uint64 }{uint64(stat.Dev), uint64(stat.Ino)})
	return string(value), nil
}
