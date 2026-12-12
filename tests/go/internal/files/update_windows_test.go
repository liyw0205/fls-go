package files

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

func windowsPreparedUpdate(t *testing.T) (*Service, string, *Update) {
	t.Helper()
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	before, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.PrepareUpdate(t.Context(), "content", "replacement", before.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	if u.Record().Protocol != replaceProtocol {
		t.Fatal("Windows lacks its physical protocol")
	}
	return s, root, u
}

func TestWindowsDirectoryReopenUsesThePinnedObject(t *testing.T) {
	s, root := fileTest(t)
	source, err := s.scripts.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	file, err := reopenUpdateDirectory(source, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	before, err := source.Stat()
	if err != nil {
		t.Fatal(err)
	}
	after, err := file.Stat()
	if err != nil || !after.IsDir() || !os.SameFile(before, after) {
		t.Fatal("reopened directory changed identity", err)
	}
	if err := os.Rename(filepath.Join(root, "scripts"), filepath.Join(root, "moved")); err == nil {
		t.Fatal("directory reopen shared DELETE")
	}
}

func TestWindowsFileReplacementPreservesOriginalBackupAndKnownCleanup(t *testing.T) {
	s, root, u := windowsPreparedUpdate(t)
	if _, err := u.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := u.Record()
	state, _, err := s.InspectUpdate(t.Context(), r)
	if err != nil || state != UpdateApplied {
		t.Fatal(state, err)
	}
	if data, err := u.stage.ReadFile(replaceBackup(r)); err != nil || string(data) != "original" {
		t.Fatal("old file was not retained", err)
	}
	if _, err := u.stage.Stat(r.Temporary); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replacement was not consumed", err)
	}
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.CleanupUpdate(t.Context(), r, UpdateApplied); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.InspectUpdate(t.Context(), r); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("missing backup alone proved publication", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "replacement" {
		t.Fatal(err)
	}
}

func TestWindowsReplacementRejectsBackupCollisionAndSharedTarget(t *testing.T) {
	for _, fault := range []string{"backup", "sharing"} {
		t.Run(fault, func(t *testing.T) {
			s, root, u := windowsPreparedUpdate(t)
			if fault == "backup" {
				if err := u.stage.WriteFile(replaceBackup(u.Record()), []byte("unowned"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				name, err := windows.UTF16PtrFromString(filepath.Join(root, "scripts/content"))
				if err != nil {
					t.Fatal(err)
				}
				h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(h)
			}
			if _, err := u.Publish(t.Context()); err == nil {
				t.Fatal("unsafe replacement succeeded")
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
				t.Fatal("failed replacement lost original", err)
			}
			if fault == "backup" {
				if data, err := u.stage.ReadFile(replaceBackup(u.Record())); err != nil || string(data) != "unowned" {
					t.Fatal("backup collision overwritten", err)
				}
				if _, _, err := s.InspectUpdate(t.Context(), u.Record()); !errors.Is(err, ErrUpdateUnknown) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestWindowsReplacementLocksAncestorNamesAndPrivateDACL(t *testing.T) {
	_, root, u := windowsPreparedUpdate(t)
	locks := &updatePathLocks{}
	defer locks.close()
	parent, err := locks.pin(u.parent, u.Record().ParentIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if err := locks.ancestors(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "scripts"), filepath.Join(root, "moved")); err == nil {
		t.Fatal("pinned ancestor can be renamed")
	}
	if err := os.Rename(root, root+"-moved"); err == nil {
		t.Fatal("ancestor above the pinned parent can be renamed")
	}
	if err := secureUpdateDirectory(u.stage, false); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsReplacementPreservesTargetDACL(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	want, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;GR;;;SY)")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.KeepAlive(want)
	acl, _, err := want.DACL()
	if err != nil {
		t.Fatal(err)
	}
	source, err := s.scripts.Open("content")
	if err != nil {
		t.Fatal(err)
	}
	file, err := reopenUpdateFile(source, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	beforeACL, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	before := beforeACL.String()
	file.Close()
	source.Close()
	snapshot, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.PrepareUpdate(t.Context(), "content", "replacement", snapshot.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	if _, err := u.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	source, err = s.scripts.Open("content")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	after, err := windows.GetSecurityInfo(windows.Handle(source.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || after.String() != before {
		t.Fatal("original DACL changed", before, after, err)
	}
}

func TestWindowsReplacementRejectsUnprotectedStagingDirectory(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	if err := s.scripts.Mkdir(updateDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	before, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := s.PrepareUpdate(t.Context(), "content", "replacement", before.Version); u != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("existing staging ACL silently replaced", err)
	}
}

func TestWindowsReplacementRetainsAmbiguousEvidenceWithoutCleanup(t *testing.T) {
	for _, fault := range []string{"changed backup", "changed target", "extra temporary"} {
		t.Run(fault, func(t *testing.T) {
			s, _, u := windowsPreparedUpdate(t)
			if _, err := u.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			r := u.Record()
			var err error
			switch fault {
			case "changed backup":
				err = u.stage.WriteFile(replaceBackup(r), []byte("unowned"), 0600)
			case "changed target":
				err = u.parent.WriteFile("content", []byte("external"), 0600)
			case "extra temporary":
				err = u.stage.WriteFile(r.Temporary, []byte("unowned"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := u.Close(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.InspectUpdate(t.Context(), r); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("ambiguous replacement evidence was accepted", err)
			}
			if err := s.CleanupUpdate(t.Context(), r, UpdateApplied); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("ambiguous replacement evidence was cleaned", err)
			}
			want := "replacement"
			if fault == "changed target" {
				want = "external"
			}
			if snapshot, err := s.Read(t.Context(), "content", ""); err != nil || string(snapshot.Data) != want {
				t.Fatal("unknown recovery rewrote the target", err)
			}
		})
	}
}
