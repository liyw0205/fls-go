//go:build !linux && !android

package app

import "os"

// checkPrivateKeyFile keeps TLS usable on platforms without POSIX mode bits;
// the certificate pair and validity checks still apply.
func checkPrivateKeyFile(path string) error {
	_, err := os.Stat(path)
	return err
}
