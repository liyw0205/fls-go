//go:build linux || android

package app

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// checkPrivateKeyFile enforces the server-side secret boundary: the key must
// be a regular file owned by the running user with no group/other access
// bits, so 0600/0400 pass while anything world-readable is rejected.
func checkPrivateKeyFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("tls-key %s does not exist", path)
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("tls-key %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("tls-key %s must be readable only by its owner (chmod 0600 or 0400)", path)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if ok && int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("tls-key %s is owned by uid %d, but fls-go runs as uid %d", path, stat.Uid, os.Getuid())
	}
	return nil
}
