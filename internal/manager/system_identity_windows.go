//go:build windows

package manager

import (
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const windowsServiceIdentity = `NT SERVICE\FLSGo`

func windowsServiceSID() string {
	// Windows derives service SIDs from the uppercase service name in UTF-16LE.
	name := utf16.Encode([]rune(strings.ToUpper(windowsServiceName)))
	encoded := make([]byte, len(name)*2)
	for i, unit := range name {
		binary.LittleEndian.PutUint16(encoded[i*2:], unit)
	}
	digest := sha1.Sum(encoded)
	subAuthorities := make([]string, 5)
	for i := range subAuthorities {
		subAuthorities[i] = fmt.Sprint(binary.LittleEndian.Uint32(digest[i*4 : i*4+4]))
	}
	return "S-1-5-80-" + strings.Join(subAuthorities, "-")
}

func resolveSystemServiceIdentity() (uint32, uint32, string, error) {
	if !systemAdministrator() {
		return 0, 0, "", errors.New("Windows system installation requires an elevated administrator token")
	}
	return 0, 0, windowsServiceIdentity, nil
}

func validateSystemServiceIdentity(name string, _, _ uint32) error {
	if name != windowsServiceIdentity {
		return errors.New("Windows service identity is invalid")
	}
	return nil
}

func systemAdministrator() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func setSystemOwner(path string, _, _ uint32) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	inheritance := ""
	if info.IsDir() {
		inheritance = "OICI"
	}
	sddl := "O:SYG:SYD:P(A;" + inheritance + ";FA;;;" + windowsServiceSID() + ")(A;" + inheritance + ";FA;;;BA)(A;" + inheritance + ";FA;;;SY)"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return errors.New("could not build Windows service data ACL")
	}
	owner, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, owner, dacl, nil); err != nil {
		return err
	}
	return verifySystemACL(path)
}

func verifySystemACL(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	inheritance := ""
	if info.IsDir() {
		inheritance = "OICI"
	}
	sddl := "O:SYG:SYD:P(A;" + inheritance + ";FA;;;" + windowsServiceSID() + ")(A;" + inheritance + ";FA;;;BA)(A;" + inheritance + ";FA;;;SY)"
	expected, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil || dacl.AceCount != 3 || sd.String() != expected.String() {
		return errors.New("Windows service data ACL could not be verified")
	}
	return nil
}
