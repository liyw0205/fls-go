//go:build linux || android

package prootruntime

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"fls-go/internal/platform"
)

const (
	maxRuntimeArchiveSize = int64(1 << 30)
	maxRuntimeTarSize     = int64(2 << 30)
	maxRuntimeFileSize    = int64(512 << 20)
	maxRuntimeEntries     = 100000
)

type runtimeArchiveWriter struct {
	ctx       context.Context
	output    io.Writer
	remaining int64
}

type runtimeArchiveReader struct {
	ctx   context.Context
	input io.Reader
}

func (r runtimeArchiveReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.input.Read(data)
}

func (w *runtimeArchiveWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(data)) > w.remaining {
		return 0, errors.New("runtime archive size limit exceeded")
	}
	n, err := w.output.Write(data)
	w.remaining -= int64(n)
	return n, err
}

func runtimeArchiveName(name string) error {
	if name == "." || !fs.ValidPath(name) || len(name) > 4096 || strings.ContainsAny(name, "\\\x00\r\n") {
		return errors.New("invalid runtime archive path")
	}
	if name != "manifest.json" && name != "bin" && name != "lib" && name != "libexec" && name != "rootfs" &&
		!strings.HasPrefix(name, "bin/") && !strings.HasPrefix(name, "lib/") && !strings.HasPrefix(name, "libexec/") && !strings.HasPrefix(name, "rootfs/") {
		return errors.New("unexpected runtime archive layout")
	}
	return nil
}

// PackRuntime creates a transport archive, not a signature or a release package.
// setuid/setgid and ownership are deliberately not transported to the host.
func PackRuntime(ctx context.Context, source, archive, architecture string) (RuntimeArchiveResult, error) {
	result := RuntimeArchiveResult{State: "failed", Architecture: architecture, Archive: archive, RuntimeDir: source}
	if _, _, ok := runtimeELFPlatform(architecture); !ok {
		return result, ErrUnsupported
	}
	if err := verifyPrivateDirectory(source); err != nil {
		return result, err
	}
	if err := validateRuntimeManifest(source, architecture); err != nil {
		return result, err
	}
	if err := validateRuntimeFilesForArchitecture(source, architecture); err != nil {
		return result, err
	}
	if err := checkedPath(archive); err != nil {
		return result, err
	}
	if within(source, archive) {
		return result, errors.New("runtime archive must be outside its source")
	}
	parent, err := openRuntimeArchiveParent(archive)
	if err != nil {
		return result, err
	}
	defer parent.Close()
	stage, err := os.CreateTemp(filepath.Dir(archive), ".runtime-archive-")
	if err != nil {
		return result, err
	}
	name := filepath.Base(stage.Name())
	defer parent.Remove(name)
	digest := sha256.New()
	compressed := &runtimeArchiveWriter{ctx, io.MultiWriter(stage, digest), maxRuntimeArchiveSize}
	zipped := gzip.NewWriter(compressed)
	expanded := &runtimeArchiveWriter{ctx, zipped, maxRuntimeTarSize}
	writer := tar.NewWriter(expanded)
	packErr := writeRuntimeArchive(ctx, source, writer)
	closeTarErr := writer.Close()
	closeZipErr := zipped.Close()
	syncErr := stage.Sync()
	closeErr := stage.Close()
	if err := errors.Join(packErr, closeTarErr, closeZipErr, syncErr, closeErr); err != nil {
		return result, err
	}
	result.SHA256 = hex.EncodeToString(digest.Sum(nil))
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := renameRuntimeNoReplace(parent, name, filepath.Base(archive)); err != nil {
		return result, err
	}
	result.State = "unknown"
	if err := platform.SyncDirectory(parent); err != nil {
		return result, err
	}
	result.State = "packed"
	return result, nil
}

func writeRuntimeArchive(ctx context.Context, source string, writer *tar.Writer) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	count := 0
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		count++
		if count > maxRuntimeEntries {
			return errors.New("too many runtime archive entries")
		}
		if err := runtimeArchiveName(name); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		target := ""
		if info.Mode()&os.ModeSymlink != 0 {
			target, err = root.Readlink(name)
			if err != nil {
				return err
			}
			if err := runtimeArchiveLink(name, target); err != nil {
				return err
			}
		} else if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("unsupported runtime archive entry")
		}
		if info.IsDir() && info.Mode().Perm()&0700 != 0700 {
			return errors.New("invalid runtime archive directory")
		}
		if info.Mode().IsRegular() && info.Size() > maxRuntimeFileSize {
			return errors.New("runtime archive file size limit exceeded")
		}
		header, err := tar.FileInfoHeader(info, target)
		if err != nil {
			return err
		}
		header.Name, header.Uid, header.Gid, header.Uname, header.Gname = name, 0, 0, "", ""
		header.Mode &= 01777
		header.ModTime = time.Unix(info.ModTime().Unix(), 0)
		header.AccessTime, header.ChangeTime = time.Time{}, time.Time{}
		// PAX is only needed for long paths/link targets; no sparse or xattr data.
		header.Format = tar.FormatPAX
		if err := writer.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		input, err := root.Open(name)
		if err != nil {
			return err
		}
		opened, statErr := input.Stat()
		if statErr != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() != info.Size() {
			input.Close()
			return errors.New("runtime archive source changed while opening")
		}
		n, copyErr := io.Copy(writer, input)
		after, statErr := input.Stat()
		closeErr := input.Close()
		if err := errors.Join(copyErr, statErr, closeErr); err != nil {
			return err
		}
		if n != info.Size() || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			return errors.New("runtime archive source changed while reading")
		}
		return nil
	})
}

func runtimeArchiveLink(name, target string) error {
	if target == "" || len(target) > 4096 || strings.ContainsAny(target, "\\\x00\r\n") {
		return errors.New("invalid runtime archive symbolic link")
	}
	return validateRuntimeLink(name, target)
}

func openRuntimeArchiveParent(destination string) (*os.Root, error) {
	if err := checkedPath(destination); err != nil {
		return nil, err
	}
	if err := verifyPrivateDirectory(filepath.Dir(destination)); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("runtime archive destination already exists or is inaccessible")
	}
	return os.OpenRoot(filepath.Dir(destination))
}

// UnpackRuntime verifies the entire compressed stream before publishing a new
// private source directory. It never installs or selects a live runtime.
func UnpackRuntime(ctx context.Context, archive, destination, architecture, expectedSHA256 string) (RuntimeArchiveResult, error) {
	result := RuntimeArchiveResult{State: "failed", Architecture: architecture, Archive: archive, RuntimeDir: destination}
	if _, _, ok := runtimeELFPlatform(architecture); !ok {
		return result, ErrUnsupported
	}
	if !validSHA256(expectedSHA256) {
		return result, errors.New("provide the original lowercase runtime archive SHA-256")
	}
	if err := checkedPath(archive); err != nil {
		return result, err
	}
	info, err := os.Lstat(archive)
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxRuntimeArchiveSize {
		return result, errors.New("invalid runtime archive file or size")
	}
	input, err := os.Open(archive)
	if err != nil {
		return result, err
	}
	defer input.Close()
	opened, err := input.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return result, errors.New("runtime archive changed while opening")
	}
	parent, err := openRuntimeArchiveParent(destination)
	if err != nil {
		return result, err
	}
	defer parent.Close()
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".runtime-unpack-")
	if err != nil {
		return result, err
	}
	name := filepath.Base(stage)
	defer parent.RemoveAll(name)
	root, err := parent.OpenRoot(name)
	if err != nil {
		return result, err
	}
	defer root.Close()
	digest := sha256.New()
	compressed := &io.LimitedReader{R: io.TeeReader(runtimeArchiveReader{ctx, input}, digest), N: info.Size() + 1}
	buffered := bufio.NewReader(compressed)
	zipped, err := gzip.NewReader(buffered)
	if err != nil {
		return result, err
	}
	defer zipped.Close()
	zipped.Multistream(false)
	expanded := &io.LimitedReader{R: zipped, N: maxRuntimeTarSize + 1}
	if err := extractRuntimeArchive(ctx, root, tar.NewReader(expanded)); err != nil {
		return result, err
	}
	// Force CRC/length validation and reject hidden payloads after tar EOF,
	// concatenated gzip members, and bytes after the one compressed stream.
	var extra [1]byte
	n, tailErr := expanded.Read(extra[:])
	if n != 0 || tailErr != io.EOF || expanded.N <= 0 {
		return result, errors.New("invalid runtime tar trailer or gzip checksum")
	}
	if _, err := buffered.ReadByte(); err != io.EOF || compressed.N != 1 {
		return result, errors.New("runtime archive contains trailing or changed data")
	}
	result.SHA256 = hex.EncodeToString(digest.Sum(nil))
	if result.SHA256 != expectedSHA256 {
		return result, errors.New("runtime archive SHA-256 mismatch")
	}
	if err := validateRuntimeManifest(stage, architecture); err != nil {
		return result, err
	}
	if err := validateRuntimeFilesForArchitecture(stage, architecture); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := renameRuntimeNoReplace(parent, name, filepath.Base(destination)); err != nil {
		return result, err
	}
	result.State = "unknown"
	if err := platform.SyncDirectory(parent); err != nil {
		return result, err
	}
	result.State = "unpacked"
	return result, nil
}

func extractRuntimeArchive(ctx context.Context, root *os.Root, reader *tar.Reader) error {
	directories := map[string]bool{".": true}
	seen := make(map[string]bool)
	type directoryMode struct {
		name    string
		mode    os.FileMode
		modTime time.Time
	}
	modes := []directoryMode{{name: ".", mode: 0700}}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err := runtimeArchiveName(header.Name); err != nil {
			return err
		}
		if len(seen) >= maxRuntimeEntries || seen[header.Name] || !directories[path.Dir(header.Name)] {
			return errors.New("duplicate runtime entry, missing directory, or linked parent")
		}
		if header.Format != tar.FormatUSTAR && header.Format != tar.FormatPAX || header.Mode < 0 || header.Mode & ^int64(07777) != 0 || header.Size < 0 || header.Size > maxRuntimeFileSize {
			return errors.New("unsupported runtime tar format or metadata")
		}
		for key := range header.PAXRecords {
			if key != "path" && key != "linkpath" {
				return fmt.Errorf("unsupported runtime PAX record: %s", key)
			}
		}
		seen[header.Name] = true
		mode := os.FileMode(header.Mode & 0777)
		if header.Mode&01000 != 0 {
			mode |= os.ModeSticky
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if header.Size != 0 || header.Linkname != "" || mode.Perm()&0700 != 0700 {
				return errors.New("invalid runtime archive directory")
			}
			if err := root.Mkdir(header.Name, 0700); err != nil {
				return err
			}
			directories[header.Name] = true
			modes = append(modes, directoryMode{header.Name, mode, header.ModTime})
		case tar.TypeSymlink:
			if header.Size != 0 {
				return errors.New("runtime symbolic link has content")
			}
			if err := runtimeArchiveLink(header.Name, header.Linkname); err != nil {
				return err
			}
			if err := root.Symlink(header.Linkname, header.Name); err != nil {
				return err
			}
		case tar.TypeReg:
			if header.Linkname != "" {
				return errors.New("runtime regular file has a link target")
			}
			output, err := root.OpenFile(header.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			bounded := &runtimeArchiveWriter{ctx, output, maxRuntimeFileSize}
			n, copyErr := io.Copy(bounded, reader)
			timeErr := root.Chtimes(header.Name, header.ModTime, header.ModTime)
			chmodErr := output.Chmod(mode)
			syncErr := output.Sync()
			closeErr := output.Close()
			if err := errors.Join(copyErr, timeErr, chmodErr, syncErr, closeErr); err != nil {
				return err
			}
			if n != header.Size {
				return errors.New("truncated runtime archive file")
			}
		default:
			return errors.New("unsupported runtime tar entry type")
		}
	}
	for index := len(modes) - 1; index >= 0; index-- {
		directory, err := root.Open(modes[index].name)
		if err != nil {
			return err
		}
		var timeErr error
		if modes[index].name != "." {
			timeErr = root.Chtimes(modes[index].name, modes[index].modTime, modes[index].modTime)
		}
		modeErr := directory.Chmod(modes[index].mode)
		syncErr := directory.Sync()
		closeErr := directory.Close()
		if err := errors.Join(timeErr, modeErr, syncErr, closeErr); err != nil {
			return err
		}
	}
	return nil
}
