//go:build !windows

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSecretPermissionsFailClosed(t *testing.T) {
	for _, name := range []string{".", "secrets", "secrets/instance.key"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			s := openTest(t, root)
			s.Close()
			path := filepath.Join(root, name)
			info, err := os.Stat(path)
			if err != nil || name != "." && !private(info) || name == "." && info.Mode().Perm()&0022 != 0 {
				t.Fatal("secret not initially private", err)
			}
			defer os.Chmod(path, info.Mode().Perm())
			if err := os.Chmod(path, info.Mode().Perm()|0022); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrUnsafePath) {
				t.Fatal("accepted writable secret path", err)
			}
		})
	}
}
