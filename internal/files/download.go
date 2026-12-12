package files

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
)

const snapshotDirectory = ".file-read"

type Download struct {
	Snapshot Snapshot
	file     *os.File
	root     *os.Root
	name     string
	end      func()
	once     sync.Once
	err      error
}

func (d *Download) Read(data []byte) (int, error)                { return d.file.Read(data) }
func (d *Download) Seek(offset int64, whence int) (int64, error) { return d.file.Seek(offset, whence) }

func (d *Download) Close() error {
	d.once.Do(func() {
		d.err = errors.Join(d.file.Close(), d.root.Remove(d.name), d.root.Close())
		d.end()
	})
	return d.err
}

func (s *Service) snapshotRoot(create bool) (*os.Root, error) {
	if create {
		if err := s.runtime.Mkdir(snapshotDirectory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	before, err := s.runtime.Lstat(snapshotDirectory)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 || runtime.GOOS != "windows" && before.Mode().Perm()&0077 != 0 {
		return nil, ErrUnsafe
	}
	root, err := s.runtime.OpenRoot(snapshotDirectory)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	current, currentErr := s.runtime.Lstat(snapshotDirectory)
	if err != nil || currentErr != nil || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, actual) || !os.SameFile(actual, current) {
		root.Close()
		return nil, errors.Join(ErrStale, err, currentErr)
	}
	return root, nil
}

func snapshotName(name string) bool {
	return strings.HasPrefix(name, "read_") && strings.HasSuffix(name, ".tmp") && validVersion(strings.TrimSuffix(strings.TrimPrefix(name, "read_"), ".tmp"))
}

// RecoverReadSnapshots runs under the instance lock, before HTTP starts.
func (s *Service) RecoverReadSnapshots(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := s.snapshotRoot(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(MaxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) > MaxEntries {
		return ErrTooLarge
	}
	for _, item := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !snapshotName(item.Name()) {
			continue
		}
		before, err := root.Lstat(item.Name())
		if err != nil || !before.Mode().IsRegular() || runtime.GOOS != "windows" && before.Mode().Perm()&0077 != 0 {
			return errors.Join(ErrUnsafe, err)
		}
		file, err := openRead(root, item.Name())
		if err != nil {
			return err
		}
		actual, err := file.Stat()
		if err == nil {
			err = singleLink(file, actual)
		}
		current, pathErr := root.Lstat(item.Name())
		closeErr := file.Close()
		if err != nil || pathErr != nil || closeErr != nil || !sameMetadata(before, actual) || !sameMetadata(actual, current) {
			return errors.Join(ErrUnsafe, err, pathErr, closeErr)
		}
		if err := root.Remove(item.Name()); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Service) OpenDownload(ctx context.Context, name, expectedVersion string) (*Download, error) {
	if !validPath(name, false) || !validVersion(expectedVersion) {
		return nil, ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	root, err := s.snapshotRoot(true)
	if err != nil {
		end()
		return nil, err
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		root.Close()
		end()
		return nil, err
	}
	filename := "read_" + hex.EncodeToString(random[:]) + ".tmp"
	file, err := root.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		root.Close()
		end()
		return nil, err
	}
	download := &Download{file: file, root: root, name: filename, end: end}
	fail := func(err error) (*Download, error) { return nil, errors.Join(err, download.Close()) }
	info, err := file.Stat()
	if err == nil {
		err = singleLink(file, info)
	}
	if err != nil {
		return fail(err)
	}
	if info.Mode().Perm()&0077 != 0 && runtime.GOOS != "windows" {
		return fail(ErrUnsafe)
	}
	snapshot, err := s.readInto(ctx, name, expectedVersion, MaxSnapshot, file)
	if err != nil {
		return fail(err)
	}
	actual, err := file.Stat()
	current, pathErr := root.Lstat(filename)
	if err == nil {
		err = singleLink(file, actual)
	}
	if err != nil || pathErr != nil || actual.Size() != snapshot.Size || !sameMetadata(actual, current) || runtime.GOOS != "windows" && actual.Mode().Perm()&0077 != 0 {
		return fail(errors.Join(ErrUnsafe, err, pathErr))
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	snapshot.Data = nil
	download.Snapshot = snapshot
	return download, nil
}
