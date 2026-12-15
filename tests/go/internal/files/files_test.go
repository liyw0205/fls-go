package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func fileTest(t *testing.T) (*Service, string) {
	t.Helper()
	runtime := t.TempDir()
	if err := os.Mkdir(filepath.Join(runtime, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, runtime
}

func putFile(t *testing.T, runtime, name string, data []byte) {
	t.Helper()
	file := filepath.Join(runtime, "scripts", filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestScriptReadSnapshotVersionAndImmutability(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "nested/config.json", []byte("original"))
	ctx := context.Background()
	first, err := s.Read(ctx, "nested/config.json", "")
	if err != nil || !first.Editable || first.Kind != "file" || first.Size != 8 || !validVersion(first.Version) || string(first.Data) != "original" {
		t.Fatal(first, err)
	}
	replay, err := s.Read(ctx, "nested/config.json", first.Version)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal("unchanged read did not retain version", replay, err)
	}
	putFile(t, runtime, "nested/config.json", []byte("modified"))
	filename := filepath.Join(runtime, "scripts/nested/config.json")
	if err := os.Chtimes(filename, first.ModifiedAt, first.ModifiedAt); err != nil {
		t.Fatal(err)
	}
	next, err := s.Read(ctx, "nested/config.json", "")
	if err != nil || first.Version == next.Version || string(next.Data) != "modified" || string(first.Data) != "original" {
		t.Fatal("same-size/same-time content change lost or old bytes mutated", first, next, err)
	}
	if result, err := s.Read(ctx, "nested/config.json", first.Version); !errors.Is(err, ErrStale) || len(result.Data) != 0 {
		t.Fatal("stale request returned replacement contents", result, err)
	}
	if _, err := s.Read(ctx, "missing", ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing file error lost", err)
	}
}

func TestScriptReadBinaryAndLimits(t *testing.T) {
	s, runtime := fileTest(t)
	for _, data := range [][]byte{{0, 1, 2}, {1, 2}, {0xff, 0xfe}, []byte(""), []byte("normal text\n")} {
		putFile(t, runtime, "content", data)
		read, err := s.Read(context.Background(), "content", "")
		wantEditable := len(data) == 0 || bytes.Equal(data, []byte("normal text\n"))
		if err != nil || !bytes.Equal(read.Data, data) || read.Editable != wantEditable {
			t.Fatal("binary/text classification drift", read, err)
		}
	}
	putFile(t, runtime, "content", bytes.Repeat([]byte{'x'}, MaxContent))
	if read, err := s.Read(context.Background(), "content", ""); err != nil || len(read.Data) != MaxContent {
		t.Fatal("exact read limit failed", len(read.Data), err)
	}
	putFile(t, runtime, "content", bytes.Repeat([]byte{'x'}, MaxContent+1))
	if read, err := s.Read(context.Background(), "content", ""); !errors.Is(err, ErrTooLarge) || len(read.Data) != 0 {
		t.Fatal("oversized read was truncated or exposed", len(read.Data), err)
	}
}

func TestScriptPathsQueriesAndVersionsAreStrict(t *testing.T) {
	s, _ := fileTest(t)
	for _, name := range []string{".", "..", "../secret", "/absolute", "a/../b", "a/./b", "a//b", "a/", "a\\b", "C:secret", "a\x00b", "a\nb", "a\tb", "trailing.", "trailing ", "CON", "nul.txt", "COM1.js", "LPT9", "a/PRN", "a*b", "a?b", "a|b", "a<b", "a>b", "a\"b", strings.Repeat("a", 1001), string([]byte{0xff})} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			if _, err := s.Read(context.Background(), name, ""); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid file path accepted", name, err)
			}
			if _, err := s.List(context.Background(), name, "", 1, 20); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid directory path accepted", name, err)
			}
		})
	}
	if _, err := s.Read(context.Background(), "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal("file root accepted", err)
	}
	for _, version := range []string{"bad", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("0", 63)} {
		if _, err := s.Read(context.Background(), "file", version); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid version accepted", err)
		}
	}
	for _, query := range []string{"\x00", "a\n", strings.Repeat("x", 201), string([]byte{0xff})} {
		if _, err := s.List(context.Background(), "", query, 1, 20); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid query accepted", err)
		}
	}
	for _, pair := range [][2]int{{0, 20}, {1000001, 20}, {1, 0}, {1, 101}} {
		if _, err := s.List(context.Background(), "", "", pair[0], pair[1]); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid page accepted", pair, err)
		}
	}
}

func TestScriptTreePaginationBreadcrumbsAndNamespaceVersions(t *testing.T) {
	s, runtime := fileTest(t)
	for i := 0; i < 106; i++ {
		putFile(t, runtime, fmt.Sprintf("file-%03d", i), []byte("small"))
	}
	putFile(t, runtime, "directory/nested/script.py", []byte("print(1)"))
	putFile(t, runtime, "literal%name", nil)
	ctx := context.Background()
	first, err := s.List(ctx, "", "", 1, 20)
	if err != nil || first.Total != 108 || len(first.Items) != 20 || first.Items[0].Kind != "directory" || !validVersion(first.Version) || !reflect.DeepEqual(first.Breadcrumbs, []Breadcrumb{{Path: "", Name: "scripts"}}) {
		t.Fatal(first, err)
	}
	last, err := s.List(ctx, "", "FILE-", 6, 20)
	if err != nil || last.Total != 106 || len(last.Items) != 6 || last.Items[0].Name != "file-100" || last.Version != first.Version {
		t.Fatal("search/page truncates namespace or changes version", last, err)
	}
	empty, err := s.List(ctx, "", "FILE-", 1000000, 20)
	if err != nil || empty.Total != 106 || len(empty.Items) != 0 || empty.Items == nil {
		t.Fatal("out-of-range page lost real total or returned null", empty, err)
	}
	literal, err := s.List(ctx, "", "%", 1, 20)
	if err != nil || literal.Total != 1 || literal.Items[0].Name != "literal%name" {
		t.Fatal("search interpreted wildcard", literal, err)
	}
	nested, err := s.List(ctx, "directory/nested", "", 1, 20)
	want := []Breadcrumb{{Path: "", Name: "scripts"}, {Path: "directory", Name: "directory"}, {Path: "directory/nested", Name: "nested"}}
	if err != nil || !reflect.DeepEqual(nested.Breadcrumbs, want) || nested.Items[0].Path != "directory/nested/script.py" {
		t.Fatal("nested path/breadcrumb drift", nested, err)
	}
	putFile(t, runtime, "new-file", nil)
	next, err := s.List(ctx, "", "", 1, 20)
	if err != nil || next.Total != 109 || next.Version == first.Version {
		t.Fatal("namespace mutation did not change directory version", next, err)
	}
}

func TestScriptTreeDoesNotReturnPartialOversizedDirectory(t *testing.T) {
	s, runtime := fileTest(t)
	for i := 0; i <= MaxEntries; i++ {
		putFile(t, runtime, fmt.Sprintf("item-%05d", i), nil)
	}
	if tree, err := s.List(context.Background(), "", "", 1, 20); !errors.Is(err, ErrTooLarge) || len(tree.Items) != 0 || tree.Total != 0 {
		t.Fatal("oversized tree was presented as complete", tree, err)
	}
}

func TestChangeStagingRejectsContentChangedAfterOriginalSnapshot(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "content.py", []byte("original"))
	expected, err := s.InspectChange(t.Context(), "content.py")
	if err != nil {
		t.Fatal(err)
	}
	record, err := s.prepareChange(t.Context(), ChangeRequest{Action: "rename", SourcePath: "content.py", DestinationPath: "moved.py", SnapshotVersion: expected.Version})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Join(runtime, "scripts", updateDirectory))
	if err := os.WriteFile(filepath.Join(runtime, "scripts", "content.py"), []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.stageAndVerifyChange(t.Context(), record, expected); !errors.Is(err, ErrStale) {
		t.Fatalf("changed source content was staged: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(runtime, "scripts", "content.py")); err != nil || string(data) != "modified" {
		t.Fatal("stale source was moved or changed during rejection", string(data), err)
	}
	if _, err := os.Lstat(filepath.Join(runtime, "scripts", "moved.py")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale source created its destination", err)
	}
}

func TestScriptCloseAndContextCancellation(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "content", []byte("original"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Read(ctx, "content", ""); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled read succeeded", err)
	}
	if _, err := s.List(ctx, "", "", 1, 20); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled list succeeded", err)
	}
	if n, err := (contextReader{ctx, strings.NewReader("secret")}).Read(make([]byte, 10)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal("reader ignored cancellation", n, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal("repeat close failed", err)
	}
	if _, err := s.Read(context.Background(), "content", ""); !errors.Is(err, ErrClosed) {
		t.Fatal("read after close succeeded", err)
	}
	if _, err := s.List(context.Background(), "", "", 1, 20); !errors.Is(err, ErrClosed) {
		t.Fatal("list after close succeeded", err)
	}
}

func TestScriptIdentitiesDetectFileParentAndRootReplacement(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "nested/content", []byte("old"))
	before, err := s.inspect("nested/content", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(runtime, "scripts/nested"), filepath.Join(runtime, "scripts/previous")); err != nil {
		t.Fatal(err)
	}
	putFile(t, runtime, "nested/content", []byte("new"))
	if err := s.verify(before); !errors.Is(err, ErrStale) {
		t.Fatal("parent replacement was not detected", err)
	}
	before, err = s.inspect("nested/content", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(runtime, "scripts/nested/content"), time.Now(), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.verify(before); !errors.Is(err, ErrStale) {
		t.Fatal("file metadata replacement was not detected", err)
	}
	if err := os.Rename(filepath.Join(runtime, "scripts"), filepath.Join(runtime, "old-scripts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(runtime, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, read := range []func() error{
		func() error { _, err := s.Read(context.Background(), "nested/content", ""); return err },
		func() error { _, err := s.List(context.Background(), "", "", 1, 20); return err },
	} {
		if err := read(); !errors.Is(err, ErrStale) {
			t.Fatal("detached old root was read", err)
		}
	}
}

func TestScriptOpenDoesNotCreateOrAcceptMissingRoot(t *testing.T) {
	runtime := t.TempDir()
	if s, err := Open(runtime); s != nil || !errors.Is(err, ErrUnsafe) || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing scripts created or accepted", s, err)
	}
	if _, err := os.Stat(filepath.Join(runtime, "scripts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read core created scripts", err)
	}
	if err := os.WriteFile(filepath.Join(runtime, "scripts"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(runtime); s != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatal("regular file accepted as script root", s, err)
	}
}

func TestScriptVersionSerializationFailureCannotLookValid(t *testing.T) {
	if version, err := digest(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)); version != "" || !errors.Is(err, ErrUnsafe) {
		t.Fatal("invalid timestamp produced a usable version", version, err)
	}
}

func TestScriptTreeVersionIsMetadataNotAChildContentDigest(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "content", []byte("old"))
	ctx := context.Background()
	before, err := s.List(ctx, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	original, err := s.Read(ctx, "content", "")
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, runtime, "content", []byte("new"))
	if err := os.Chtimes(filepath.Join(runtime, "scripts/content"), original.ModifiedAt, original.ModifiedAt); err != nil {
		t.Fatal(err)
	}
	after, err := s.List(ctx, "", "", 1, 20)
	if err != nil || after.Version != before.Version {
		t.Fatal("directory version unexpectedly claims a child content digest", after, err)
	}
	if _, err := s.Read(ctx, "content", original.Version); !errors.Is(err, ErrStale) {
		t.Fatal("file version did not detect changed child content", err)
	}
}

func TestScriptConcurrentCloseWaitsForReaders(t *testing.T) {
	s, runtime := fileTest(t)
	putFile(t, runtime, "content", bytes.Repeat([]byte{'x'}, 100000))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			read, err := s.Read(context.Background(), "content", "")
			if err != nil && !errors.Is(err, ErrClosed) && !errors.Is(err, ErrBusy) || err == nil && len(read.Data) != 100000 {
				t.Errorf("close interrupted a reader or exposed partial data: size=%d error=%v", len(read.Data), err)
			}
		}()
	}
	close(start)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

func TestChangeSnapshotCoversNestedContentIdentityAndReservedEvidence(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "jobs/nested/a.py", []byte("original"))
	putFile(t, root, "jobs/empty", nil)
	if err := os.Mkdir(filepath.Join(root, "scripts/jobs/empty-dir"), 0700); err != nil {
		t.Fatal(err)
	}
	first, err := s.InspectChange(t.Context(), "jobs")
	if err != nil || first.Kind != "directory" || first.Files != 2 || first.Directories != 3 || first.Bytes != 8 || !validVersion(first.Version) {
		t.Fatal("incomplete tree snapshot", first, err)
	}
	again, err := s.InspectChange(t.Context(), "jobs")
	if err != nil || again != first {
		t.Fatal("unchanged tree version drift", again, err)
	}
	encoded, _ := json.Marshal(first)
	if bytes.Contains(encoded, []byte("original")) || bytes.Contains(encoded, []byte("identity")) {
		t.Fatal("snapshot exposed raw contents or private identity")
	}
	file := filepath.Join(root, "scripts/jobs/nested/a.py")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, root, "jobs/nested/a.py", []byte("modified"))
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed, err := s.InspectChange(t.Context(), "jobs")
	if err != nil || changed.Version == first.Version || changed.Bytes != first.Bytes {
		t.Fatal("same-size/time descendant content was ignored", changed, err)
	}
	beforeIdentity, err := s.InspectChange(t.Context(), "jobs/nested/a.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	putFile(t, root, "jobs/nested/a.py", []byte("modified"))
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	afterIdentity, err := s.InspectChange(t.Context(), "jobs/nested/a.py")
	if err != nil || afterIdentity.Version == beforeIdentity.Version {
		t.Fatal("replacement identity was ignored", afterIdentity, err)
	}
	stage := filepath.Join(root, "scripts/jobs", updateDirectory)
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	emptyStage, err := s.InspectChange(t.Context(), "jobs")
	if err != nil || emptyStage.Files != 2 || emptyStage.Directories != 3 {
		t.Fatal("empty private namespace broke a normal tree", emptyStage, err)
	}
	if err := os.WriteFile(filepath.Join(stage, "foreign-evidence"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if result, err := s.InspectChange(t.Context(), "jobs"); !errors.Is(err, ErrBusy) || result.Version != "" {
		t.Fatal("nonempty evidence namespace returned a usable snapshot", result, err)
	}
	if data, err := os.ReadFile(filepath.Join(stage, "foreign-evidence")); err != nil || string(data) != "private" {
		t.Fatal("read-only scan touched foreign evidence", err)
	}
	for _, name := range []string{"", "../jobs", "jobs/../other", "jobs/.fls-write", ".fls-repo-0123456789abcdef0123456789abcdef.tmp", "jobs/.FLS-REPO-private"} {
		if _, err := s.InspectChange(t.Context(), name); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid change root accepted", name, err)
		}
	}
	if _, err := s.InspectDestination(t.Context(), "jobs/empty"); !errors.Is(err, ErrTargetExists) {
		t.Fatal("existing destination accepted", err)
	}
	if version, err := s.InspectDestination(t.Context(), "jobs/new.py"); err != nil || !validVersion(version) {
		t.Fatal("safe absent destination rejected", version, err)
	}
	if _, err := s.InspectDestination(t.Context(), "missing/new.py"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing parent was created or accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.InspectChange(ctx, "jobs"); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled scan proceeded", err)
	}
}

func TestOnlineInstallTemporaryFilesStayOutOfScriptTree(t *testing.T) {
	s, root := fileTest(t)
	for _, name := range []string{
		".online-install-job_0123456789abcdef0123456789abcdef.part",
		".ONLINE-INSTALL-job_0123456789abcdef0123456789abcdef.part",
	} {
		putFile(t, root, name, []byte("partial download"))
		if _, err := s.InspectChange(t.Context(), name); !errors.Is(err, ErrInvalid) {
			t.Fatalf("install staging path was accessible as a script: %q (%v)", name, err)
		}
	}
	tree, err := s.List(t.Context(), "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range tree.Items {
		if strings.HasPrefix(strings.ToLower(item.Name), ".online-install-") {
			t.Fatalf("private install artifact leaked into script listing: %+v", item)
		}
	}
}
