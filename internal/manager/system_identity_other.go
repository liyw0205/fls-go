//go:build (!linux && !windows) || android

package manager

import "errors"

func resolveSystemServiceIdentity() (uint32, uint32, string, error) {
	return 0, 0, "", errors.New("system installation is currently supported on Linux only")
}

func validateSystemServiceIdentity(string, uint32, uint32) error {
	return errors.New("system installation is currently supported on Linux only")
}

func systemAdministrator() bool { return false }

func setSystemOwner(string, uint32, uint32) error {
	return errors.New("system installation is currently supported on Linux only")
}
