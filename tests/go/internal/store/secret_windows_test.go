package store

import (
	"context"
	"database/sql"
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

func TestCheckpointWindowsSourceDataACL(t *testing.T) {
	for _, access := range []string{"FR", "FA"} {
		t.Run(access, func(t *testing.T) {
			root := t.TempDir()
			db := versionOneTest(t, root)
			sid, err := currentSecretSID()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "data")
			sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + sid + ")(A;OICI;" + access + ";;;WD)")
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := sd.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			readACL := func() string {
				file, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
				if err != nil {
					t.Fatal(err)
				}
				return sd.String()
			}
			before := readACL()
			var checkpoint MigrationCheckpoint
			err = migrateWithCheckpoint(context.Background(), db, migrations(), func(conn *sql.Conn, from int) error {
				var err error
				checkpoint, err = createMigrationCheckpoint(context.Background(), root, conn, from, 2, nil)
				return err
			})
			if (access == "FR") != (err == nil) {
				t.Fatal("source data ACL policy incorrect", access, err)
			}
			if before != readACL() {
				t.Fatal("migration rewrote source directory ACL")
			}
			if access == "FR" {
				if _, err := VerifyMigrationCheckpoint(context.Background(), root, checkpoint.ID); err != nil {
					t.Fatal(err)
				}
				if before != readACL() {
					t.Fatal("verification rewrote source directory ACL")
				}
			} else if !errors.Is(err, ErrUnsafePath) {
				t.Fatal("unsafe source ACL not diagnosed", err)
			}
		})
	}
}
