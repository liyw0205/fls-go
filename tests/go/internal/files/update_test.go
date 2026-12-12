package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFileUpdateValidationAndPlatformBoundary(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	snapshot, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, content, version string }{
		{"../outside", "text", snapshot.Version},
		{"content", "text", ""},
		{"content", "text", "bad"},
		{"content", string([]byte{0xff}), snapshot.Version},
		{"content", "control\x00", snapshot.Version},
		{".fls-write/private", "text", snapshot.Version},
	} {
		if u, err := s.PrepareUpdate(t.Context(), test.name, test.content, test.version); u != nil || !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid update accepted", test.name, err)
		}
	}
	if u, err := s.PrepareUpdate(t.Context(), "content", strings.Repeat("x", MaxContent+1), snapshot.Version); u != nil || !errors.Is(err, ErrTooLarge) {
		t.Fatal("large update accepted", err)
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "android" && runtime.GOOS != "windows" {
		if u, err := s.PrepareUpdate(t.Context(), "content", "replacement", snapshot.Version); u != nil || !errors.Is(err, ErrUnsupported) {
			t.Fatal("unvalidated platform claimed atomic update", err)
		}
	} else {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if u, err := s.PrepareUpdate(ctx, "content", "replacement", snapshot.Version); u != nil || !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled update prepared", err)
		}
	}
	if _, _, err := s.InspectUpdate(t.Context(), UpdateRecord{}); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid recovery record accepted", err)
	}
	for _, name := range []string{".fls-write", ".FLS-WRITE/private", "nested/.fls-write/private"} {
		if _, err := s.Read(t.Context(), name, ""); !errors.Is(err, ErrInvalid) {
			t.Fatal("private update path readable", name, err)
		}
		if _, err := s.List(t.Context(), name, "", 1, 20); !errors.Is(err, ErrInvalid) {
			t.Fatal("private update directory listable", name, err)
		}
	}
}

func TestFileUpdatePrivateNamesAreHiddenWithBoundedDirectoryScans(t *testing.T) {
	for _, name := range []string{".fls-write/private", ".FLS-WRITE", ".Fls-Write/private"} {
		t.Run(name, func(t *testing.T) {
			s, root := fileTest(t)
			putFile(t, root, "visible", []byte("text"))
			putFile(t, root, name, []byte("private"))
			tree, err := s.List(t.Context(), "", "", 1, 20)
			if err != nil || tree.Total != 1 || len(tree.Items) != 1 || tree.Items[0].Path != "visible" {
				t.Fatal("private namespace visible", tree, err)
			}
		})
	}
	s, root := fileTest(t)
	putFile(t, root, "visible", []byte("text"))
	names, count := []string{".fls-write/private", ".FLS-WRITE", ".Fls-Write/private"}, MaxEntries-1
	if runtime.GOOS == "windows" {
		// Case variants are the same physical name on Windows filesystems.
		names, count = names[:1], MaxEntries
	}
	for _, name := range names {
		putFile(t, root, name, []byte("private"))
	}
	tree, err := s.List(t.Context(), "", "", 1, 20)
	if err != nil || tree.Total != 1 || len(tree.Items) != 1 || tree.Items[0].Path != "visible" {
		t.Fatal("private namespace visible", tree, err)
	}
	for i := 0; i < count; i++ {
		if err := os.WriteFile(filepath.Join(root, "scripts", fmt.Sprintf("item-%05d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if tree, err := s.List(t.Context(), "", "", 1, 20); !errors.Is(err, ErrTooLarge) || len(tree.Items) != 0 {
		t.Fatal("reserved names bypassed scan limit", err)
	}
}
