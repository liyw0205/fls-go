package store

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLocalBootstrapIsPrivateAndStable(t *testing.T) {
	root := t.TempDir()
	openTest(t, root)
	digest, err := BootstrapDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	value, err := os.ReadFile(filepath.Join(root, BootstrapFile))
	if err != nil || len(value) != 65 || digest != sha256.Sum256(value[:64]) {
		t.Fatal("invalid bootstrap digest", err)
	}
	again, err := BootstrapDigest(root)
	if err != nil || again != digest {
		t.Fatal("bootstrap rotated on restart", err)
	}
	info, err := os.Stat(filepath.Join(root, BootstrapFile))
	if err != nil || !private(info) {
		t.Fatal("bootstrap is not private", err)
	}
}

func TestLocalBootstrapRejectsTampering(t *testing.T) {
	for _, mutation := range []string{"short", "uppercase", "newline", "directory", "link", "hardlink", "permission"} {
		t.Run(mutation, func(t *testing.T) {
			if runtime.GOOS == "windows" && (mutation == "link" || mutation == "hardlink" || mutation == "permission") {
				t.Skip("POSIX filesystem case")
			}
			root := t.TempDir()
			openTest(t, root)
			if _, err := BootstrapDigest(root); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, BootstrapFile)
			var err error
			switch mutation {
			case "short":
				err = os.WriteFile(path, []byte("short"), 0600)
			case "uppercase":
				value := make([]byte, 65)
				for i := 0; i < 64; i++ {
					value[i] = 'A'
				}
				value[64] = '\n'
				err = os.WriteFile(path, value, 0600)
			case "newline":
				value := make([]byte, 65)
				err = os.WriteFile(path, value, 0600)
			case "directory":
				if err = os.Remove(path); err == nil {
					err = os.Mkdir(path, 0700)
				}
			case "link":
				if err = os.Rename(path, filepath.Join(root, "copy")); err == nil {
					err = os.Symlink(filepath.Join(root, "copy"), path)
				}
			case "hardlink":
				err = os.Link(path, filepath.Join(root, "copy"))
				if runtime.GOOS == "android" && errors.Is(err, os.ErrPermission) {
					t.Skip("Android denies creating hard links; native Linux regression remains required")
				}
			case "permission":
				err = os.Chmod(path, 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := BootstrapDigest(root); !errors.Is(err, ErrUnsafePath) {
				t.Fatal("unsafe bootstrap accepted", err)
			}
		})
	}
}
