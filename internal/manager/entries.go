package manager

import (
	"errors"
	"os"
	"path/filepath"

	"fls-go/internal/platform"
)

func checkEntries(paths Paths, state *Installation) error {
	if paths.Bin == "" {
		return nil
	}
	if _, err := safePath(paths.Bin); err != nil {
		return err
	}
	root, err := os.OpenRoot(paths.Bin)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{"fls-go", "fls-goctl"} {
		if err := checkEntry(root, paths, state, name); err != nil {
			return err
		}
	}
	return nil
}
func checkEntry(root *os.Root, paths Paths, state *Installation, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == nil || info.Mode()&os.ModeSymlink == 0 {
		return errors.New("user entry is not owned by this installation")
	}
	target, err := root.Readlink(name)
	if err != nil {
		return err
	}
	if target != filepath.Join(paths.Root, "current", name) {
		return errors.New("user entry target was changed")
	}
	return nil
}
func syncEntries(paths Paths, state *Installation, want bool) error {
	if err := checkEntries(paths, state); err != nil {
		return err
	}
	if paths.Bin == "" {
		return nil
	}
	if want {
		mode := os.FileMode(0700)
		if paths.System {
			mode = 0755
		}
		if _, err := os.Lstat(paths.Bin); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(paths.Bin, mode); err != nil {
				return err
			}
			if paths.System {
				if err := os.Chmod(paths.Bin, mode); err != nil {
					return err
				}
			}
		} else if err != nil {
			return err
		}
	}
	if _, err := safePath(paths.Bin); err != nil {
		return err
	}
	root, err := os.OpenRoot(paths.Bin)
	if !want && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{"fls-go", "fls-goctl"} {
		if err := checkEntry(root, paths, state, name); err != nil {
			return err
		}
		_, err := root.Lstat(name)
		if want && errors.Is(err, os.ErrNotExist) {
			if err := root.Symlink(filepath.Join(paths.Root, "current", name), name); err != nil {
				return err
			}
		} else if !want && err == nil {
			if err := root.Remove(name); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return platform.SyncDirectory(root)
}
