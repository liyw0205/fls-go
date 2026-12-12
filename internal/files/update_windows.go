package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	updateKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	updateReopen   = updateKernel32.NewProc("ReOpenFile")
	updateReplace  = updateKernel32.NewProc("ReplaceFileW")
)

func updateProtocol() string { return replaceProtocol }

func reopenUpdateFile(file *os.File, access, share uint32) (*os.File, error) {
	h, _, err := updateReopen.Call(file.Fd(), uintptr(access), uintptr(share), windows.FILE_FLAG_BACKUP_SEMANTICS)
	runtime.KeepAlive(file)
	if windows.Handle(h) == windows.InvalidHandle {
		if err == syscall.Errno(0) {
			err = windows.ERROR_GEN_FAILURE
		}
		return nil, err
	}
	return os.NewFile(h, file.Name()), nil
}

func reopenUpdateDirectory(source *os.File, access, share uint32) (*os.File, error) {
	// Empty ObjectName reopens the directory object itself, without a path walk.
	// ReOpenFile cannot provide the required directory access on native Windows.
	name, err := windows.NewNTUnicodeString("")
	if err != nil {
		return nil, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		RootDirectory: windows.Handle(source.Fd()), ObjectName: name,
		Attributes: windows.OBJ_DONT_REPARSE,
	}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var handle windows.Handle
	err = windows.NtCreateFile(&handle, access|windows.SYNCHRONIZE, &attributes, &windows.IO_STATUS_BLOCK{}, nil, 0, share, windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_FOR_BACKUP_INTENT|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	runtime.KeepAlive(source)
	runtime.KeepAlive(name)
	if err != nil {
		if status, ok := err.(windows.NTStatus); ok {
			err = status.Errno()
		}
		return nil, fmt.Errorf("open update directory handle: %w", err)
	}
	return os.NewFile(uintptr(handle), source.Name()), nil
}

func secureUpdateDirectory(root *os.Root, created bool) error {
	source, err := root.Open(".")
	if err != nil {
		return err
	}
	defer source.Close()
	access := uint32(windows.READ_CONTROL)
	if created {
		access |= windows.WRITE_DAC | windows.WRITE_OWNER
	}
	file, err := reopenUpdateDirectory(source, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		return err
	}
	defer file.Close()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	expected, err := windows.SecurityDescriptorFromString("O:" + user.User.Sid.String() + "D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(expected)
	want, _, err := expected.DACL()
	if err != nil || want == nil {
		return errors.Join(ErrUnsafe, err)
	}
	if created {
		if err := windows.SetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, user.User.Sid, nil, want, nil); err != nil {
			return err
		}
	}
	actual, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(actual)
	owner, _, ownerErr := actual.Owner()
	control, _, controlErr := actual.Control()
	acl, _, aclErr := actual.DACL()
	if ownerErr != nil || controlErr != nil || aclErr != nil || owner == nil || !owner.Equals(user.User.Sid) || control&windows.SE_DACL_PROTECTED == 0 || acl == nil || acl.AceCount != 1 {
		return ErrUnsafe
	}
	var gotACE, wantACE *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &gotACE); err != nil {
		return err
	}
	if err := windows.GetAce(want, 0, &wantACE); err != nil {
		return err
	}
	if gotACE.Header != wantACE.Header || gotACE.Mask != wantACE.Mask || !(*windows.SID)(unsafe.Pointer(&gotACE.SidStart)).Equals((*windows.SID)(unsafe.Pointer(&wantACE.SidStart))) {
		return ErrUnsafe
	}
	return nil
}

// ReplaceFileW preserves the replaced DACL/streams and retains the actual old
// file at the backup path, unlike a copy followed by an unrelated rename.
func callUpdateReplace(target, replacement, backup string) error {
	old, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	next, err := windows.UTF16PtrFromString(replacement)
	if err != nil {
		return err
	}
	saved, err := windows.UTF16PtrFromString(backup)
	if err != nil {
		return err
	}
	ok, _, callErr := updateReplace.Call(uintptr(unsafe.Pointer(old)), uintptr(unsafe.Pointer(next)), uintptr(unsafe.Pointer(saved)), 0, 0, 0)
	runtime.KeepAlive(old)
	runtime.KeepAlive(next)
	runtime.KeepAlive(saved)
	if ok == 0 {
		if callErr == syscall.Errno(0) {
			callErr = windows.ERROR_GEN_FAILURE
		}
		return callErr
	}
	return nil
}

func finalUpdatePath(file *os.File) (string, error) {
	buffer := make([]uint16, 260)
	for {
		// A local volume GUID avoids drive-letter remapping and rejects UNC roots.
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(file.Fd()), &buffer[0], uint32(len(buffer)), 1)
		if err != nil {
			return "", err
		}
		if n >= 32768 {
			return "", ErrUnsupported
		}
		if int(n) < len(buffer) {
			name := windows.UTF16ToString(buffer[:n])
			if !strings.HasPrefix(filepath.VolumeName(name), `\\?\Volume{`) {
				return "", ErrUnsupported
			}
			return name, nil
		}
		buffer = make([]uint16, n+1)
	}
}

type updatePathLocks struct{ files []*os.File }

func (locks *updatePathLocks) close() {
	for i := len(locks.files) - 1; i >= 0; i-- {
		locks.files[i].Close()
	}
}

func (locks *updatePathLocks) pin(root *os.Root, expected string) (string, error) {
	source, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer source.Close()
	file, err := reopenUpdateDirectory(source, windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return "", err
	}
	locks.files = append(locks.files, file)
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	key, err := fileIdentity(file, info)
	if err != nil || key != expected {
		return "", errors.Join(ErrUpdateUnknown, err)
	}
	return finalUpdatePath(file)
}

func (locks *updatePathLocks) ancestors(name string) error {
	volume := filepath.VolumeName(name)
	for directory := filepath.Dir(name); ; directory = filepath.Dir(directory) {
		p, err := windows.UTF16PtrFromString(directory)
		if err != nil {
			return err
		}
		h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		file := os.NewFile(uintptr(h), directory)
		locks.files = append(locks.files, file)
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			return err
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return ErrUnsafe
		}
		if directory == volume+`\` {
			return nil
		}
		if filepath.Dir(directory) == directory {
			return ErrUnsafe
		}
	}
}

func publishUpdate(ctx context.Context, u *Update) error {
	if u.record.Protocol != replaceProtocol {
		return ErrUnsupported
	}
	locks := &updatePathLocks{}
	defer locks.close()
	parent, err := locks.pin(u.parent, u.record.ParentIdentity)
	if err != nil {
		return err
	}
	if err := locks.ancestors(parent); err != nil {
		return err
	}
	stage, err := locks.pin(u.stage, u.record.StageIdentity)
	if err != nil || !strings.EqualFold(stage, filepath.Join(parent, updateDirectory)) {
		return errors.Join(ErrUpdateUnknown, err)
	}
	// All names are derived from the pinned directories, never root.Name().
	// Holding every ancestor without FILE_SHARE_DELETE keeps those names stable.
	if err := secureUpdateDirectory(u.stage, false); err != nil {
		return err
	}
	state, _, err := u.service.inspectUpdate(ctx, u.record)
	if err != nil || state != UpdateNotApplied {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if err := u.service.verify(u.before); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return callUpdateReplace(filepath.Join(parent, path.Base(u.record.Path)), filepath.Join(stage, u.record.Temporary), filepath.Join(stage, replaceBackup(u.record)))
}

// File.Sync calls FlushFileBuffers. Windows has no equivalent directory fsync;
// these checks do not claim physical power-loss durability of the namespace.
func syncPreparedUpdate(_, _ *os.Root) error { return nil }

func syncPinnedUpdate(ctx context.Context, root *os.Root, name, logical, identity, version string) (err error) {
	source, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	file, err := reopenUpdateFile(source, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	value, err := readHandle(ctx, file, info, logical, MaxContent, nil)
	if err != nil || value.identity != identity || value.Version != version {
		return errors.Join(ErrUpdateUnknown, err)
	}
	return file.Sync()
}

func syncUpdateEvidence(ctx context.Context, parent, stage *os.Root, record UpdateRecord, outcome string) error {
	if record.Protocol != replaceProtocol {
		return ErrUnsupported
	}
	if outcome == UpdateApplied {
		return errors.Join(syncPinnedUpdate(ctx, parent, path.Base(record.Path), record.Path, record.AfterIdentity, record.AfterVersion), syncPinnedUpdate(ctx, stage, replaceBackup(record), record.Path, record.BeforeIdentity, record.BeforeVersion))
	}
	return errors.Join(syncPinnedUpdate(ctx, parent, path.Base(record.Path), record.Path, record.BeforeIdentity, record.BeforeVersion), syncPinnedUpdate(ctx, stage, record.Temporary, record.Path, record.AfterIdentity, record.AfterVersion))
}

func syncUpdateCleanup(ctx context.Context, parent, _ *os.Root, record UpdateRecord, outcome string) error {
	identity, version := record.BeforeIdentity, record.BeforeVersion
	if outcome == UpdateApplied {
		identity, version = record.AfterIdentity, record.AfterVersion
	}
	return syncPinnedUpdate(ctx, parent, path.Base(record.Path), record.Path, identity, version)
}

func removeUpdateFile(ctx context.Context, root *os.Root, name, logical string, expected Snapshot) (err error) {
	source, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	file, err := reopenUpdateFile(source, windows.GENERIC_READ|windows.DELETE, windows.FILE_SHARE_READ)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	value, err := readHandle(ctx, file, info, logical, MaxContent, nil)
	if err != nil || value.identity != expected.identity || value.Version != expected.Version {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Delete the verified handle, not a name that can be swapped before Remove.
	disposition := byte(1)
	return windows.SetFileInformationByHandle(windows.Handle(file.Fd()), windows.FileDispositionInfo, &disposition, 1)
}
