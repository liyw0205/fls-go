package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSecretWindowsACLFailClosed(t *testing.T) {
	for _, name := range []string{".", "secrets", "secrets/instance.key"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			s := openTest(t, root)
			s.Close()
			sid, err := currentSecretSID()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, name)
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			original, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
			file.Close()
			if err != nil {
				t.Fatal(err)
			}
			originalACL, _, err := original.DACL()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, originalACL, nil); err != nil {
					t.Error(err)
				}
			})
			unsafeSD, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + sid + ")(A;;FA;;;WD)")
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := unsafeSD.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrUnsafePath) {
				t.Fatal("accepted public Windows secret ACL", err)
			}
		})
	}
}
