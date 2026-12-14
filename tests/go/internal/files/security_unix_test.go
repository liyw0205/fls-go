//go:build linux || android

package files

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestScriptLinksAndSpecialFilesCannotBeRead(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "real/content", []byte("inside"))
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "content"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"external": outside, "internal": "real", "file-link": "real/content"} {
		if err := os.Symlink(target, filepath.Join(runtime, "scripts", name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"external/content", "internal/content", "file-link"} {
		if read, err := s.Read(context.Background(), name, ""); !errors.Is(err, ErrUnsafe) || len(read.Data) != 0 {
			t.Fatal("symlink read exposed contents", name, read, err)
		}
		if snapshot, err := s.InspectChange(t.Context(), name); !errors.Is(err, ErrUnsafe) || snapshot.Version != "" {
			t.Fatal("change scan followed symlink", name, snapshot, err)
		}
	}
	for _, name := range []string{"external", "internal", "file-link"} {
		if _, err := s.List(context.Background(), name, "", 1, 20); !errors.Is(err, ErrUnsafe) {
			t.Fatal("symlink directory traversed", name, err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(runtime, "scripts/pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(context.Background(), "pipe", ""); !errors.Is(err, ErrUnsafe) {
		t.Fatal("FIFO read accepted", err)
	}
	if _, err := s.InspectChange(t.Context(), "pipe"); !errors.Is(err, ErrUnsafe) {
		t.Fatal("change scan accepted a special file", err)
	}
	if _, err := s.InspectDestination(t.Context(), "file-link"); !errors.Is(err, ErrTargetExists) {
		t.Fatal("symlink destination was considered absent", err)
	}
	started := time.Now()
	file, err := openRead(s.scripts, "pipe")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	if time.Since(started) > time.Second {
		t.Fatal("read open blocked on FIFO")
	}
	tree, err := s.List(context.Background(), "", "", 1, 20)
	if err != nil || tree.Total != 5 {
		t.Fatal("non-traversable entries were concealed", tree, err)
	}
	for _, item := range tree.Items {
		if item.Name == "external" && item.Kind != "symlink" || item.Name == "pipe" && item.Kind != "other" {
			t.Fatal("unsafe entry classification drift", item)
		}
	}
}

func TestScriptOutsideHardLinkIsRejected(t *testing.T) {
	s, runtime := fileTest(t)
	outside := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(runtime, "scripts/hard-link")); err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EOPNOTSUPP) {
			t.Skipf("host does not permit hard-link fixtures: %v", err)
		}
		t.Fatal(err)
	}
	if read, err := s.Read(context.Background(), "hard-link", ""); !errors.Is(err, ErrUnsafe) || len(read.Data) != 0 {
		t.Fatal("outside hard link was read", read, err)
	}
	if snapshot, err := s.InspectChange(t.Context(), "hard-link"); !errors.Is(err, ErrUnsafe) || snapshot.Version != "" {
		t.Fatal("change scan accepted an outside hard link", snapshot, err)
	}
}

type fileInfoWithStat struct {
	os.FileInfo
	stat *syscall.Stat_t
}

func (info fileInfoWithStat) Sys() any { return info.stat }

func TestScriptSingleLinkCheckRejectsMultipleLinksWithoutHostFixture(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "content", []byte("inside"))
	info, err := s.scripts.Lstat("content")
	if err != nil {
		t.Fatal(err)
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Nlink = 2
	if err := singleLink(nil, fileInfoWithStat{info, &stat}); !errors.Is(err, ErrUnsafe) {
		t.Fatal("multiple link identity accepted", err)
	}
	stat.Nlink = 1
	if err := singleLink(nil, fileInfoWithStat{info, &stat}); err != nil {
		t.Fatal("single regular file rejected", err)
	}
}

func TestScriptRootSymlinkIsRejected(t *testing.T) {
	runtime := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(runtime, "scripts")); err != nil {
		t.Fatal(err)
	}
	if service, err := Open(runtime); service != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("symlink root opened", service, err)
	}
}

func TestScriptLinkSwapNeverReturnsOutsideContents(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "real/content", []byte("inside"))
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "content"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(runtime, "scripts/racing")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Symlink(outside, link)
			_ = os.Remove(link)
			_ = os.Symlink("real", link)
			_ = os.Remove(link)
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	for i := 0; i < 200; i++ {
		read, err := s.Read(context.Background(), "racing/content", "")
		if err == nil || len(read.Data) != 0 {
			t.Fatal("racing symlink returned a snapshot", read, err)
		}
	}
	if read, err := s.Read(context.Background(), "real/content", ""); err != nil || string(read.Data) != "inside" {
		t.Fatal("failed symlink reads damaged the real file", read, err)
	}
}

func TestFileSnapshotDirectoryAndRecoveryDoNotFollowLinks(t *testing.T) {
	s, root := fileTest(t)
	outside := t.TempDir()
	putFile(t, root, "content", []byte("original"))
	info, err := s.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, snapshotDirectory)); err != nil {
		t.Fatal(err)
	}
	if d, err := s.OpenDownload(t.Context(), "content", info.Version); d != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("spool directory link accepted", err)
	}
	if err := s.RecoverReadSnapshots(t.Context()); !errors.Is(err, ErrUnsafe) {
		t.Fatal("linked spool directory recovered", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal("spool wrote outside directory", err)
	}
	if err := os.Remove(filepath.Join(root, snapshotDirectory)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, snapshotDirectory), 0700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	name := "read_" + strings.Repeat("a", 64) + ".tmp"
	if err := os.Symlink(outsideFile, filepath.Join(root, snapshotDirectory, name)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverReadSnapshots(t.Context()); !errors.Is(err, ErrUnsafe) {
		t.Fatal("linked snapshot recovered", err)
	}
	if data, err := os.ReadFile(outsideFile); err != nil || string(data) != "outside" {
		t.Fatal("recovery changed outside file", err)
	}
}
