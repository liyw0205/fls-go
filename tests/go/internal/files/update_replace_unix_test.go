//go:build linux || android

package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The two renames are fixture construction, not the Windows publication API.
func replaceEvidenceFixture(t *testing.T, applied bool) (*Service, string, UpdateRecord) {
	t.Helper()
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	before, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.PrepareUpdate(t.Context(), "content", "replacement", before.Version)
	if err != nil {
		t.Fatal(err)
	}
	r := u.Record()
	r.Protocol = replaceProtocol
	if applied {
		if err := u.parent.Rename("content", filepath.Join(updateDirectory, replaceBackup(r))); err != nil {
			t.Fatal(err)
		}
		if err := u.parent.Rename(filepath.Join(updateDirectory, r.Temporary), "content"); err != nil {
			t.Fatal(err)
		}
	}
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	return s, root, r
}

func TestReplaceEvidenceInspectionAndCleanupUseRecordedNames(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(map[bool]string{false: "prepared", true: "replaced"}[applied], func(t *testing.T) {
			s, root, record := replaceEvidenceFixture(t, applied)
			want, text := UpdateNotApplied, "original"
			if applied {
				want, text = UpdateApplied, "replacement"
			}
			state, _, err := s.InspectUpdate(t.Context(), record)
			if err != nil || state != want {
				t.Fatal(state, err)
			}
			if err := s.SyncUpdate(t.Context(), record, state); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.CleanupUpdate(t.Context(), record, state); err != nil {
					t.Fatal(err)
				}
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != text {
				t.Fatal("cleanup changed original target", err)
			}
			if _, _, err := s.InspectUpdate(t.Context(), record); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("inspection guessed from missing cleaned evidence", err)
			}
		})
	}
}

func TestReplaceEvidenceRejectsCopiedBackupAndPreservesUnownedFile(t *testing.T) {
	s, root, record := replaceEvidenceFixture(t, true)
	backup := filepath.Join(root, "scripts", updateDirectory, replaceBackup(record))
	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.InspectUpdate(t.Context(), record); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("same bytes proved unrelated backup", err)
	}
	if err := s.CleanupUpdate(t.Context(), record, UpdateApplied); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("unowned backup was cleaned", err)
	}
	if data, err := os.ReadFile(backup); err != nil || string(data) != "original" {
		t.Fatal("unowned backup removed", err)
	}
}

func TestReservedUpdateRetainsUnprovenReplacementBackup(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "content", []byte("original"))
	stage, err := privateUpdateRoot(s.scripts, true)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	name := strings.Repeat("a", 64) + ".tmp"
	if err := stage.WriteFile(name+".bak", []byte("unproven"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.ReservationEmpty(t.Context(), "content", name); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("reservation ignored backup", err)
	}
	if data, err := stage.ReadFile(name + ".bak"); err != nil || string(data) != "unproven" {
		t.Fatal("reservation removed backup", err)
	}
}
