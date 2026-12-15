//go:build !windows && !linux && !android

package store

import (
	"errors"
	"os"
)

func publishBusinessFile(parent *os.Root, temporary, target string) error {
	return errors.New("business backup requires atomic no-replace rename support on Linux, Android, or Windows")
}
