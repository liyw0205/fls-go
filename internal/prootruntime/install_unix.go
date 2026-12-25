//go:build linux || android

package prootruntime

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"fls-go/internal/platform"
	"golang.org/x/sys/unix"
)

type runtimeManifest struct {
	FormatVersion int             `json:"format_version"`
	Architecture  string          `json:"architecture"`
	Sources       json.RawMessage `json:"sources"`
	Layout        struct {
		Rootfs    string   `json:"rootfs"`
		Proot     string   `json:"proot"`
		Loader    string   `json:"loader"`
		Libraries []string `json:"libraries"`
		CABundle  string   `json:"ca_bundle"`
	} `json:"layout"`
}

const maxRuntimeManifestSize = 128 * 1024

func validateRuntimeManifest(directory, architecture string) error {
	path := filepath.Join(directory, "manifest.json")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > maxRuntimeManifestSize || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return errors.New("invalid runtime manifest file")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	opened, statErr := file.Stat()
	if statErr != nil || !os.SameFile(info, opened) {
		file.Close()
		return errors.New("runtime manifest changed while opening")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxRuntimeManifestSize+1))
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil || int64(len(data)) != info.Size() {
		return errors.New("runtime manifest changed while reading")
	}
	var manifest runtimeManifest
	if err := decodeJSON(data, &manifest); err != nil {
		return err
	}
	if manifest.FormatVersion != 2 || manifest.Architecture != architecture || len(manifest.Sources) == 0 {
		return errors.New("runtime manifest identity mismatch")
	}
	if string(manifest.Sources) == "null" || string(manifest.Sources) == "{}" || string(manifest.Sources) == "[]" {
		return errors.New("runtime source evidence is missing")
	}
	wantLibraries := []string{"lib/libandroid-shmem.so", "lib/libtalloc.so", "lib/libtalloc.so.2", "lib/libtalloc.so.2.6.0"}
	if manifest.Layout.Rootfs != "rootfs" || manifest.Layout.Proot != "bin/proot" || manifest.Layout.Loader != "libexec/proot/loader" || manifest.Layout.CABundle != "rootfs/etc/ssl/certs/ca-certificates.crt" || len(manifest.Layout.Libraries) != len(wantLibraries) {
		return errors.New("runtime manifest layout mismatch")
	}
	for index, name := range wantLibraries {
		if manifest.Layout.Libraries[index] != name {
			return errors.New("runtime manifest library layout mismatch")
		}
	}
	return nil
}

func validateRuntimeLink(name, target string) error {
	if strings.ContainsRune(target, 0) {
		return errors.New("runtime contains an invalid symbolic link")
	}
	if name == "lib/libtalloc.so" || name == "lib/libtalloc.so.2" {
		if target == "libtalloc.so.2.6.0" {
			return nil
		}
		return errors.New("runtime libtalloc alias target changed")
	}
	if !strings.HasPrefix(name, "rootfs/") {
		return errors.New("runtime contains an unexpected symbolic link")
	}
	if strings.HasPrefix(target, "/") {
		return nil
	}
	resolved := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(name), target)))
	if resolved == ".." || strings.HasPrefix(resolved, "../") || !strings.HasPrefix(resolved, "rootfs/") {
		return errors.New("runtime rootfs symbolic link escapes its root")
	}
	return nil
}

func copyRuntimeTree(source, destination string) error {
	destinationRoot, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer destinationRoot.Close()
	directories := []string{"."}
	err = filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return errors.New("runtime source path escapes its root")
		}
		if relative == "." {
			return nil
		}
		name := filepath.ToSlash(relative)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode.IsDir():
			if err := destinationRoot.MkdirAll(relative, 0700); err != nil {
				return err
			}
			directory, err := destinationRoot.Open(relative)
			if err != nil {
				return err
			}
			modeErr := unix.Fchmod(int(directory.Fd()), uint32(mode.Perm()|mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)))
			if err := errors.Join(modeErr, directory.Close()); err != nil {
				return err
			}
			directories = append(directories, relative)
			return nil
		case mode&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := validateRuntimeLink(name, target); err != nil {
				return err
			}
			return os.Symlink(target, filepath.Join(destination, relative))
		case mode.IsRegular():
			return copyRuntimeFile(path, relative, destinationRoot, mode)
		default:
			return errors.New("runtime contains an unsupported filesystem entry")
		}
	})
	if err != nil {
		return err
	}
	for index := len(directories) - 1; index >= 0; index-- {
		directory, err := destinationRoot.OpenRoot(directories[index])
		if err != nil {
			return err
		}
		syncErr := platform.SyncDirectory(directory)
		closeErr := directory.Close()
		if err := errors.Join(syncErr, closeErr); err != nil {
			return err
		}
	}
	return nil
}

func copyRuntimeFile(source, relative string, destination *os.Root, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	before, err := os.Lstat(source)
	if err != nil {
		return err
	}
	opened, err := input.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() {
		return errors.New("runtime source changed while opening")
	}
	output, err := destination.OpenFile(relative, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	chmodErr := output.Chmod(mode.Perm() | mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky))
	timeErr := destination.Chtimes(relative, opened.ModTime(), opened.ModTime())
	syncErr := output.Sync()
	closeErr := output.Close()
	if err := errors.Join(copyErr, chmodErr, timeErr, syncErr, closeErr); err != nil {
		return err
	}
	return nil
}

func installRuntime(path, source, architecture string) (RuntimeInstallation, error) {
	if err := verifyPrivateDirectory(source); err != nil {
		return RuntimeInstallation{}, err
	}
	if within(path, source) || within(source, path) {
		return RuntimeInstallation{}, errors.New("runtime source and install root must not overlap")
	}
	if err := privateDirectory(path); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := validateRuntimeManifest(source, architecture); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := validateRuntimeFiles(source); err != nil {
		return RuntimeInstallation{}, err
	}
	root, closeRoot, err := openInactiveRuntimeRoot(path)
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer closeRoot()
	return installRuntimeLocked(path, source, architecture, root)
}

func installRuntimeLocked(path, source, architecture string, root *os.Root) (result RuntimeInstallation, resultErr error) {
	if err := privateDirectory(filepath.Join(path, "programs")); err != nil {
		return RuntimeInstallation{}, err
	}
	if _, err := root.Lstat(".runtime-update.json"); err == nil {
		return RuntimeInstallation{}, errors.New("runtime update is incomplete; run proot recover-runtime before installing")
	} else if !errors.Is(err, os.ErrNotExist) {
		return RuntimeInstallation{}, err
	}
	if _, err := root.Lstat("runtime"); !errors.Is(err, os.ErrNotExist) {
		return RuntimeInstallation{}, errors.New("runtime destination already exists or is inaccessible; no files were replaced")
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return RuntimeInstallation{}, err
	}
	stage := ".runtime-" + hex.EncodeToString(id)
	if err := root.Mkdir(stage, 0700); err != nil {
		return RuntimeInstallation{}, err
	}
	published := false
	defer func() {
		if !published {
			if err := root.RemoveAll(stage); err != nil {
				resultErr = errors.Join(resultErr, err)
			} else if err := platform.SyncDirectory(root); err != nil {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	if err := copyRuntimeTree(source, filepath.Join(path, stage)); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := validateRuntimeManifest(filepath.Join(path, stage), architecture); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := validateRuntimeFiles(filepath.Join(path, stage)); err != nil {
		return RuntimeInstallation{}, err
	}
	directory, err := root.Open(".")
	if err != nil {
		return RuntimeInstallation{}, err
	}
	defer directory.Close()
	if err := unix.Renameat2(int(directory.Fd()), stage, int(directory.Fd()), "runtime", unix.RENAME_NOREPLACE); err != nil {
		return RuntimeInstallation{}, err
	}
	published = true
	result = RuntimeInstallation{State: "installed", Architecture: architecture, RuntimeDir: filepath.Join(path, "runtime")}
	if err := platform.SyncDirectory(root); err != nil {
		result.State, result.Error = "unknown", errorMessage(err)
		return result, err
	}
	return result, nil
}
