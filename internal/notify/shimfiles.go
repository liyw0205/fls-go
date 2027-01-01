package notify

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ShimDirName is the private directory under the panel data directory that
// holds the generated Qinglong compatibility files. It is injected into task
// environments through PYTHONPATH and NODE_OPTIONS/NODE_PATH, never written
// into the user's script repository.
const ShimDirName = "notify-compat"

// EnsureShimFiles writes or refreshes the compatibility shims and returns the
// absolute compatibility directory. The directory and files are private and
// created through a traversal-safe root so a script cannot replace them with
// symbolic links.
func EnsureShimFiles(dataDir string) (string, error) {
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(ShimDirName)
	if errors.Is(err, os.ErrNotExist) {
		err = root.Mkdir(ShimDirName, 0o700)
		if err == nil {
			info, err = root.Lstat(ShimDirName)
		}
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		if err == nil {
			err = errors.New("notify shim directory is not a directory")
		}
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		// A directory widened by an earlier version or a manual chmod is
		// tightened instead of blocking panel startup.
		if err := root.Chmod(ShimDirName, 0o700); err != nil {
			return "", err
		}
	}
	directory, err := root.OpenRoot(ShimDirName)
	if err != nil {
		return "", err
	}
	defer directory.Close()
	files := ShimFiles()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		content := files[name]
		existing, readErr := directory.ReadFile(name)
		if readErr == nil && string(existing) == content {
			current, statErr := directory.Lstat(name)
			if statErr == nil && current.Mode().IsRegular() {
				if current.Mode().Perm()&0o077 != 0 {
					if err := directory.Chmod(name, 0o600); err != nil {
						return "", err
					}
				}
				continue
			}
		}
		temporary := name + "." + randomSuffix() + ".tmp"
		file, err := directory.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return "", err
		}
		_, writeErr := file.WriteString(content)
		closeErr := file.Close()
		if writeErr == nil {
			writeErr = closeErr
		}
		if writeErr != nil {
			_ = directory.Remove(temporary)
			return "", writeErr
		}
		if err := directory.Rename(temporary, name); err != nil {
			_ = directory.Remove(temporary)
			return "", err
		}
	}
	return filepath.Join(absolute, ShimDirName), nil
}

func randomSuffix() string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return strings.Repeat("x", 8)
	}
	var builder strings.Builder
	for _, b := range value {
		builder.WriteByte(letters[int(b)%len(letters)])
	}
	return builder.String()
}
