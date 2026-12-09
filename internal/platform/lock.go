package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var ErrBusy = errors.New("instance or installation is busy")

type Lock struct {
	file *os.File
	once sync.Once
	err  error
}

func AcquireLock(path string) (*Lock, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	if info, err := root.Lstat(name); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("lock must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	current, pathErr := root.Lstat(name)
	if statErr != nil || pathErr != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) || !singleLink(file, info) {
		file.Close()
		return nil, fmt.Errorf("unsafe lock file")
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, err
	}
	return &Lock{file: file}, nil
}

func (lock *Lock) Close() error {
	lock.once.Do(func() { lock.err = lock.file.Close() })
	return lock.err
}

func (lock *Lock) Verify(root *os.Root, name string) error {
	info, err := lock.file.Stat()
	if err != nil {
		return err
	}
	current, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() || !os.SameFile(info, current) || !singleLink(lock.file, info) {
		return fmt.Errorf("coordination lock path changed")
	}
	return nil
}
