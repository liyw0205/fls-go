//go:build linux || android

package files

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestReplaceWriterRestartUsesOriginalBindingAndThreeSideEvidence(t *testing.T) {
	for _, phase := range []string{"prepared", "backup-only", "replaced", "terminal", "cleanup"} {
		t.Run(phase, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			r := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
			boundTask(t, w, "task-config", "content")
			r.Path, r.TaskID, r.TaskRevision = "", "task-config", 1
			claim, row, err := w.reserve(t.Context(), r)
			if err != nil || !claim.Owner {
				t.Fatal(err)
			}
			u, err := s.PrepareReservedUpdate(t.Context(), row.Path, r.Content, r.ExpectedVersion, row.Temporary)
			if err != nil {
				t.Fatal(err)
			}
			row.Record = u.Record()
			row.Record.Protocol = replaceProtocol
			claim.Receipt, err = w.prepared(t.Context(), row, claim.Receipt)
			if err != nil {
				t.Fatal(err)
			}
			row.Phase = "prepared"
			if phase != "prepared" {
				if err := u.parent.Rename("content", filepath.Join(updateDirectory, replaceBackup(row.Record))); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "replaced" || phase == "terminal" || phase == "cleanup" {
				if err := u.parent.Rename(filepath.Join(updateDirectory, row.Temporary), "content"); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "terminal" || phase == "cleanup" {
				claim.Receipt, err = w.finish(t.Context(), row, claim.Receipt, UpdateApplied, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			if phase == "cleanup" {
				if err := u.stage.Remove(replaceBackup(row.Record)); err != nil {
					t.Fatal(err)
				}
			}
			if err := u.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := db.DB.Exec("DELETE FROM tasks WHERE id=?", r.TaskID); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(w.Close(), s.Close(), db.Close()); err != nil {
				t.Fatal(err)
			}
			db, err = store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s, err = Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ops := operations.New(db)
			if err := ops.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			w = NewWriter(db, ops, s)
			defer w.Close()
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			original, err := ops.ByRequest(t.Context(), r.Principal, r.RequestID)
			want := "succeeded"
			if phase == "prepared" {
				want = "failed"
			}
			if phase == "backup-only" {
				want = "unknown"
			}
			if err != nil || original.ID != claim.Receipt.ID || original.State != want {
				t.Fatal(original, err)
			}
			replay, err := w.Write(t.Context(), r)
			if err != nil || replay.ID != original.ID || replay.Version != original.Version {
				t.Fatal("restart reread deleted task", replay, err)
			}
			if phase == "backup-only" {
				if _, err := os.Stat(filepath.Join(root, "scripts/content")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recovery republished original", err)
				}
				for name, text := range map[string]string{row.Temporary: r.Content, replaceBackup(row.Record): "original"} {
					if data, err := os.ReadFile(filepath.Join(root, "scripts", updateDirectory, name)); err != nil || string(data) != text {
						t.Fatal("unknown evidence removed", err)
					}
				}
				r.Key, r.RequestID = strings.Repeat("b", 32), strings.Repeat("b", 32)
				if _, err := w.Write(t.Context(), r); !errors.Is(err, operations.ErrNotFound) {
					t.Fatal("new binding ignored deleted task", err)
				}
				plain := r
				plain.Path, plain.TaskID, plain.TaskRevision = "content", "", 0
				if _, err := w.Write(t.Context(), plain); !errors.Is(err, ErrBusy) {
					t.Fatal("unknown path was freed", err)
				}
			} else {
				var result WriteResult
				if json.Unmarshal(original.Result, &result) != nil || result.TaskID != "task-config" || result.TaskRevision != 1 {
					t.Fatal(result)
				}
				text := r.Content
				if phase == "prepared" {
					text = "original"
				}
				if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != text {
					t.Fatal("recovery changed file", err)
				}
			}
		})
	}
}
