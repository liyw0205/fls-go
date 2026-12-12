package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLockExclusiveAndReusable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instance.lock")
	first, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("second owner: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLockDetectsReplacedPath(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "instance.lock")
	lock, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := lock.Verify(root, "instance.lock"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Skipf("host cannot rename a held lock: %v", err)
	}
	if err := os.WriteFile(path, []byte("new inode"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := lock.Verify(root, "instance.lock"); err == nil {
		t.Fatal("accepted replaced coordination path")
	}
}

func TestLockRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "instance.lock")
	target := filepath.Join(root, "other")
	if err := os.WriteFile(target, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if lock, err := AcquireLock(path); err == nil {
		lock.Close()
		t.Fatal("accepted symlink")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "unchanged" {
		t.Fatal("changed target")
	}
}
