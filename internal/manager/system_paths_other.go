//go:build !windows

package manager

import "errors"

func windowsSystemPaths() (Paths, error) {
	return Paths{}, errors.New("Windows system paths are unavailable on this platform")
}
