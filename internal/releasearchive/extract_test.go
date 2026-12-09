package releasearchive

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtractIntoEmptyStaging(t *testing.T) {
	for _, windows := range []bool{false, true} {
		archive := fixture(windows)
		destination := t.TempDir()
		if err := Extract(archive, destination); err != nil {
			t.Fatal(err)
		}
		for name, entry := range archive.Files {
			data, err := os.ReadFile(filepath.Join(destination, archive.Root, name))
			if err != nil || string(data) != string(entry.Data) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if err := Extract(archive, destination); err == nil {
			t.Fatal("replaced existing extraction")
		}
	}
}

func TestExtractRejectsInvalidAndOccupiedDestination(t *testing.T) {
	destination := t.TempDir()
	archive := fixture(false)
	archive.Root = "../escaped"
	if err := Extract(archive, destination); err == nil {
		t.Fatal("accepted invalid archive")
	}
	entries, err := os.ReadDir(destination)
	if err != nil || len(entries) != 0 {
		t.Fatal("invalid archive wrote files")
	}
	archive = fixture(false)
	sentinel := filepath.Join(destination, "user-file")
	if err := os.WriteFile(sentinel, []byte("retain"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Extract(archive, destination); err == nil {
		t.Fatal("accepted occupied destination")
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "retain" {
		t.Fatal("modified user file")
	}
	linked := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(destination, linked); err == nil {
		if err := Extract(archive, linked); err == nil {
			t.Fatal("accepted linked destination")
		}
	}
}
