package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const BootstrapFile = "secrets/bootstrap.token"

// BootstrapDigest is only called for an uninitialized instance, after Open has
// established the private secrets directory. The token never leaves this file.
func BootstrapDigest(runtimeRoot string) ([32]byte, error) {
	var empty [32]byte
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return empty, err
	}
	defer root.Close()
	info, err := root.Lstat("secrets")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return empty, errors.Join(ErrUnsafePath, err)
	}
	directory, err := root.Open("secrets")
	if err != nil {
		return empty, err
	}
	defer directory.Close()
	opened, err := directory.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return empty, errors.Join(ErrUnsafePath, err)
	}
	if err := protectSecret(filepath.Join(root.Name(), "secrets"), directory, false, true); err != nil {
		return empty, err
	}
	dir, err := root.OpenRoot("secrets")
	if err != nil {
		return empty, err
	}
	defer dir.Close()
	if _, err := dir.Lstat("bootstrap.token"); errors.Is(err, os.ErrNotExist) {
		file, err := dir.OpenFile("bootstrap.token", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return empty, err
		}
		defer file.Close()
		if err := protectSecret(filepath.Join(root.Name(), BootstrapFile), file, true, false); err != nil {
			return empty, err
		}
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return empty, err
		}
		token := hex.EncodeToString(random[:]) + "\n"
		n, writeErr := io.WriteString(file, token)
		if n != len(token) && writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		if err := errors.Join(writeErr, file.Sync(), file.Close(), syncSecretDirectory(directory)); err != nil {
			return empty, err
		}
	} else if err != nil {
		return empty, err
	}
	info, err = dir.Lstat("bootstrap.token")
	if err != nil || !info.Mode().IsRegular() || info.Size() != 65 {
		return empty, errors.Join(ErrUnsafePath, err)
	}
	file, err := dir.Open("bootstrap.token")
	if err != nil {
		return empty, err
	}
	defer file.Close()
	opened, err = file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return empty, errors.Join(ErrUnsafePath, err)
	}
	if err := protectSecret(filepath.Join(root.Name(), BootstrapFile), file, false, false); err != nil {
		return empty, err
	}
	token, err := io.ReadAll(io.LimitReader(file, 66))
	if err != nil || len(token) != 65 || token[64] != '\n' {
		return empty, errors.Join(ErrUnsafePath, err)
	}
	decoded, err := hex.DecodeString(string(token[:64]))
	if err != nil || hex.EncodeToString(decoded) != string(token[:64]) {
		return empty, ErrUnsafePath
	}
	return sha256.Sum256(token[:64]), nil
}
