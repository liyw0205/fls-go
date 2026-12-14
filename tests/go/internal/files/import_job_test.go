package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

func TestImportArchivePathRejectsTraversalAndUnsafeNames(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "a\\b", "CON.txt", "dir/../file", "dir/file "} {
		if _, err := importArchivePath("target", name); !errors.Is(err, ErrImportInvalid) {
			t.Fatalf("archive path %q accepted: %v", name, err)
		}
	}
	path, err := importArchivePath("target", "dir/file.txt")
	if err != nil || path != "target/dir/file.txt" {
		t.Fatalf("valid archive path rejected: %q %v", path, err)
	}
}

func TestImportArchivesRejectLinksAndTraversal(t *testing.T) {
	service := &ImportService{dataDir: t.TempDir()}
	input := importInput{Token: "0123456789abcdef0123456789abcdef", Path: "", Filename: "archive.tar", Size: 1, SHA256: ""}
	if err := os.MkdirAll(service.tokenDir(input.Token), 0700); err != nil {
		t.Fatal(err)
	}
	var tarBytes bytes.Buffer
	tw := tar.NewWriter(&tarBytes)
	if err := tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "target"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.extractTar(input, tar.NewReader(bytes.NewReader(tarBytes.Bytes()))); !errors.Is(err, ErrImportInvalid) {
		t.Fatalf("tar symlink accepted: %v", err)
	}

	zipBytes := new(bytes.Buffer)
	zw := zip.NewWriter(zipBytes)
	entry, err := zw.Create("../escape")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(entry, "x"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(t.TempDir(), "archive-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(zipBytes.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	zipInput := input
	zipInput.Token = "fedcba9876543210fedcba9876543210"
	if err := os.MkdirAll(service.tokenDir(zipInput.Token), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.extractZip(zipInput, &archive.Reader); !errors.Is(err, ErrImportInvalid) {
		t.Fatalf("zip traversal accepted: %v", err)
	}
}
