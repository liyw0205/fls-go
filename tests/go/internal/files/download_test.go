package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func snapshotCount(t *testing.T, runtime string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(runtime, snapshotDirectory))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestFileInspectAndDownloadKeepIdenticalVersionsAndOriginalBytes(t *testing.T) {
	s, root := fileTest(t)
	for _, data := range [][]byte{[]byte("small"), {0, 0xff, 1}, bytes.Repeat([]byte{'x'}, MaxContent+10000)} {
		putFile(t, root, "content", data)
		info, err := s.Inspect(t.Context(), "content", "")
		if err != nil || info.Size != int64(len(data)) || !validVersion(info.Version) {
			t.Fatal(info.Size, err)
		}
		if len(data) > MaxContent && (info.Data != nil || info.Editable) {
			t.Fatal("large file collected or editable")
		}
		if len(data) <= MaxContent {
			original, err := s.Read(t.Context(), "content", "")
			if err != nil || info.Version != original.Version {
				t.Fatal("inspect/read version drift", err)
			}
		}
		download, err := s.OpenDownload(t.Context(), "content", info.Version)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { download.Close() })
		if download.Snapshot.Version != info.Version || snapshotCount(t, root) != 1 {
			t.Fatal("download snapshot drift")
		}
		putFile(t, root, "content", []byte("replacement"))
		actual, err := io.ReadAll(download)
		if err != nil || !bytes.Equal(actual, data) {
			t.Fatal("download reopened changed script", len(actual), err)
		}
		if err := download.Close(); err != nil {
			t.Fatal(err)
		}
		if err := download.Close(); err != nil || snapshotCount(t, root) != 0 {
			t.Fatal("download close leaked snapshot", err)
		}
		if result, err := s.OpenDownload(t.Context(), "content", info.Version); result != nil || !errors.Is(err, ErrStale) || snapshotCount(t, root) != 0 {
			t.Fatal("stale download succeeded or leaked", err)
		}
	}
}

func TestFileDownloadLimitsValidationCapacityAndCleanup(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("small"))
	info, err := s.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"", "bad", strings.Repeat("A", 64)} {
		if d, err := s.OpenDownload(t.Context(), "content", version); d != nil || !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid version accepted", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d, err := s.OpenDownload(ctx, "content", info.Version); d != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled download accepted", err)
	}
	var downloads []*Download
	for i := 0; i < MaxReads; i++ {
		d, err := s.OpenDownload(t.Context(), "content", info.Version)
		if err != nil {
			t.Fatal(err)
		}
		downloads = append(downloads, d)
		t.Cleanup(func() { d.Close() })
	}
	if d, err := s.OpenDownload(t.Context(), "content", info.Version); d != nil || !errors.Is(err, ErrBusy) {
		t.Fatal("read capacity not enforced", err)
	}
	if _, err := s.Inspect(t.Context(), "content", ""); !errors.Is(err, ErrBusy) {
		t.Fatal("metadata bypassed download capacity", err)
	}
	if _, err := s.List(t.Context(), "", "", 1, 20); !errors.Is(err, ErrBusy) {
		t.Fatal("listing bypassed read capacity", err)
	}
	for _, d := range downloads {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.OpenFile(filepath.Join(root, "scripts/content"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = file.Truncate(MaxSnapshot + 1)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Inspect(t.Context(), "content", ""); !errors.Is(err, ErrTooLarge) {
		t.Fatal("oversized metadata succeeded", err)
	}
	if d, err := s.OpenDownload(t.Context(), "content", info.Version); d != nil || !errors.Is(err, ErrTooLarge) || snapshotCount(t, root) != 0 {
		t.Fatal("oversized download leaked or succeeded", err)
	}
}

type failingSnapshotWriter struct{}

func (failingSnapshotWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestFileSnapshotWriteFailureNeverReturnsPartialSuccess(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	if result, err := s.readInto(t.Context(), "content", "", MaxSnapshot, failingSnapshotWriter{}); len(result.Data) != 0 || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("failed spool returned a successful snapshot", err)
	}
	if err := os.WriteFile(filepath.Join(root, snapshotDirectory), nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := s.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := s.OpenDownload(t.Context(), "content", info.Version); d != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("non-directory spool path accepted", err)
	}
	if read, err := s.Read(t.Context(), "content", ""); err != nil || string(read.Data) != "original" {
		t.Fatal("failed spool damaged original", err)
	}
}

func TestFileSnapshotRecoveryOnlyRemovesPrivateOwnedNames(t *testing.T) {
	s, root := fileTest(t)
	if err := s.RecoverReadSnapshots(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, snapshotDirectory), 0700); err != nil {
		t.Fatal(err)
	}
	name := "read_" + strings.Repeat("a", 64) + ".tmp"
	for _, item := range []string{name, "unrelated.txt"} {
		if err := os.WriteFile(filepath.Join(root, snapshotDirectory, item), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err := next.RecoverReadSnapshots(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, snapshotDirectory, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old spool retained", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, snapshotDirectory, "unrelated.txt")); err != nil || string(data) != "synthetic" {
		t.Fatal("recovery removed unrelated data", err)
	}
}

func TestFileContentCollectorCannotGrowPastEditableLimit(t *testing.T) {
	var contents boundedContent
	if n, err := contents.Write(bytes.Repeat([]byte{'x'}, MaxContent)); n != MaxContent || err != nil {
		t.Fatal(n, err)
	}
	if n, err := contents.Write([]byte("growth")); n != 0 || !errors.Is(err, ErrStale) || contents.Len() != MaxContent {
		t.Fatal("growing file bypassed collection bound", n, err)
	}
}
