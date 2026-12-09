package releasearchive

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Extract writes only a validated package into an empty, caller-owned staging
// directory. Partial output is retained on failure and must not be promoted.
func Extract(archive Archive, destination string) error {
	format := "tar.gz"
	if strings.Contains(archive.Root, "_windows_") {
		format = "zip"
	}
	if err := validate(archive, format); err != nil {
		return err
	}
	info, err := os.Lstat(destination)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("extraction destination must be a real directory")
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, readErr := directory.ReadDir(-1)
	closeErr := directory.Close()
	if readErr != nil || closeErr != nil {
		return errors.Join(readErr, closeErr)
	}
	if len(entries) != 0 {
		return errors.New("extraction destination must be empty")
	}
	if err := root.Mkdir(archive.Root, 0755); err != nil {
		return err
	}
	names := make([]string, 0, len(archive.Files))
	for name := range archive.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := archive.Files[name]
		file, err := root.OpenFile(filepath.Join(archive.Root, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, entry.Mode)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(entry.Data)
		syncErr := file.Sync()
		closeErr := file.Close()
		if writeErr != nil || syncErr != nil || closeErr != nil {
			return errors.Join(writeErr, syncErr, closeErr)
		}
	}
	return nil
}
