package legacyimport

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

var errSourceTooLarge = errors.New("legacy source exceeds the read limit")
var errSourceChanged = errors.New("legacy source changed during read")
var errSourceMissing = errors.New("legacy source file is absent")

func openSourceData(sourceRoot string) (*os.Root, string, error) {
	absolute, err := filepath.Abs(sourceRoot)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Lstat(absolute)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, "", errors.Join(ErrSource, err)
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, "", errors.Join(ErrSource, err)
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, "", errors.Join(ErrSource, err)
	}
	info, err = root.Lstat("data")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, "", errors.Join(ErrSource, err)
	}
	data, err := root.OpenRoot("data")
	if err != nil {
		return nil, "", errors.Join(ErrSource, err)
	}
	opened, err = data.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		data.Close()
		return nil, "", errors.Join(ErrSource, err)
	}
	return data, absolute, nil
}

func readSourceFile(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(errSourceMissing, err)
		}
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrSource
	}
	if info.Size() > maxSourceFile {
		return nil, errSourceTooLarge
	}
	file, err := root.Open(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(errSourceChanged, err)
		}
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		file.Close()
		return nil, errors.Join(ErrSource, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxSourceFile+1))
	after, statErr := file.Stat()
	closeErr := file.Close()
	current, currentErr := root.Lstat(name)
	if readErr != nil || statErr != nil || closeErr != nil || currentErr != nil {
		if errors.Is(currentErr, os.ErrNotExist) {
			return nil, errors.Join(errSourceChanged, currentErr)
		}
		return nil, errors.Join(ErrSource, readErr, statErr, closeErr, currentErr)
	}
	if !os.SameFile(info, after) || !os.SameFile(info, current) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) || int64(len(data)) != info.Size() || len(data) > maxSourceFile {
		return nil, errSourceChanged
	}
	return data, nil
}
