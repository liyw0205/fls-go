//go:build linux && !android

package manager

import (
	"errors"
	"os"
	"os/user"
	"regexp"
	"strconv"
)

var systemUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}\$?$`)

func resolveSystemServiceIdentity() (uint32, uint32, string, error) {
	if !systemAdministrator() {
		return 0, 0, "", errors.New("Linux system installation requires root privileges")
	}
	uid, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	if err != nil || uid == 0 {
		return 0, 0, "", errors.New("run system installation through sudo so the unprivileged service account can be identified")
	}
	userID := strconv.FormatUint(uid, 10)
	serviceUser, err := user.LookupId(userID)
	if err != nil || !systemUserName.MatchString(serviceUser.Username) || serviceUser.Username != os.Getenv("SUDO_USER") {
		return 0, 0, "", errors.New("sudo user account could not be verified")
	}
	gid, err := strconv.ParseUint(os.Getenv("SUDO_GID"), 10, 32)
	if err != nil || gid == 0 {
		return 0, 0, "", errors.New("sudo primary group could not be identified")
	}
	if _, err := user.LookupGroupId(strconv.FormatUint(gid, 10)); err != nil {
		return 0, 0, "", errors.New("sudo primary group was not found")
	}
	return uint32(uid), uint32(gid), serviceUser.Username, nil
}

func validateSystemServiceIdentity(name string, uid, gid uint32) error {
	if !systemUserName.MatchString(name) || uid == 0 || gid == 0 {
		return errors.New("system service identity is invalid")
	}
	serviceUser, err := user.Lookup(name)
	if err != nil || serviceUser.Uid != strconv.FormatUint(uint64(uid), 10) {
		return errors.New("system service account no longer matches the installation")
	}
	if _, err := user.LookupGroupId(strconv.FormatUint(uint64(gid), 10)); err != nil {
		return errors.New("system service group no longer exists")
	}
	return nil
}

func systemAdministrator() bool { return os.Geteuid() == 0 }

func setSystemOwner(path string, uid, gid uint32) error {
	return os.Chown(path, int(uid), int(gid))
}
