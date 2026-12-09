package store

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func currentSecretSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

func checkSecretRoot(file *os.File) error {
	sid, err := currentSecretSID()
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(sd)
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !trustedSecretOwner(owner.String(), sid) {
		return ErrUnsafePath
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return ErrUnsafePath
	}
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil {
			return err
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return ErrUnsafePath
		}
		owner := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		const deleteChild = 0x40
		if !trustedSecretOwner(owner, sid) && ace.Mask&(windows.FILE_WRITE_DATA|windows.FILE_APPEND_DATA|windows.FILE_WRITE_EA|windows.FILE_WRITE_ATTRIBUTES|deleteChild|windows.DELETE|windows.WRITE_DAC|windows.WRITE_OWNER|windows.GENERIC_WRITE|windows.GENERIC_ALL) != 0 {
			return ErrUnsafePath
		}
	}
	return nil
}

func trustedSecretOwner(owner, current string) bool {
	return owner == current || owner == "S-1-5-18" || owner == "S-1-5-32-544"
}

func protectSecret(path string, file *os.File, created, directory bool) error {
	if !directory {
		var details windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &details); err != nil || details.NumberOfLinks != 1 {
			return ErrUnsafePath
		}
	}
	sid, err := currentSecretSID()
	if err != nil {
		return err
	}
	inheritance := ""
	if directory {
		inheritance = "OICI"
	}
	expected, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;" + inheritance + ";FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(expected)
	want, _, err := expected.DACL()
	if err != nil || want == nil {
		return ErrUnsafePath
	}
	if created {
		owner, _, err := expected.Owner()
		if err != nil || owner == nil {
			return ErrUnsafePath
		}
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, want, nil); err != nil {
			return err
		}
	}
	actual, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(actual)
	control, _, err := actual.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return ErrUnsafePath
	}
	owner, _, err := actual.Owner()
	if err != nil || owner == nil || owner.String() != sid {
		return ErrUnsafePath
	}
	got, _, err := actual.DACL()
	if err != nil || got == nil || got.AceCount != 1 || want.AceCount != 1 {
		return ErrUnsafePath
	}
	var actualACE, expectedACE *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(got, 0, &actualACE); err != nil {
		return err
	}
	if err := windows.GetAce(want, 0, &expectedACE); err != nil {
		return err
	}
	if actualACE.Header != expectedACE.Header || actualACE.Mask != expectedACE.Mask || !(*windows.SID)(unsafe.Pointer(&actualACE.SidStart)).Equals((*windows.SID)(unsafe.Pointer(&expectedACE.SidStart))) {
		return ErrUnsafePath
	}
	return nil
}

// FlushFileBuffers synchronizes the key file; Windows does not support fsync on
// an ordinary directory handle. Missing keys still fail closed on restart.
func syncSecretDirectory(_ *os.File) error { return nil }
