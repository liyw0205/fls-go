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

func TestWindowsWriterOriginalBindingRecoversFromPublicationBoundaries(t *testing.T) {
	for _, fault := range []string{"none", "prepared", "terminal", "cleanup"} {
		t.Run(fault, func(t *testing.T) {
			s, root := fileTest(t)
			putFile(t, root, "content", []byte("original"))
			before, err := s.Read(t.Context(), "content", "")
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ops := operations.New(db)
			w := NewWriter(db, ops, s)
			defer w.Close()
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES('task-config','Config','private command','content','2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			trigger := ""
			if fault == "prepared" || fault == "terminal" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='" + fault + "' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			}
			if fault == "cleanup" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE DELETE ON file_updates BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			}
			if trigger != "" {
				if _, err := db.DB.Exec(trigger); err != nil {
					t.Fatal(err)
				}
			}
			r := WriteRequest{Principal: "admin", RequestID: strings.Repeat("a", 32), Key: strings.Repeat("a", 32), TaskID: "task-config", TaskRevision: 1, Content: "replacement", ExpectedVersion: before.Version}
			original, err := w.Write(t.Context(), r)
			if fault == "none" && (err != nil || original.State != "succeeded") || fault != "none" && !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal(original, err)
			}
			if trigger != "" {
				if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.DB.Exec("DELETE FROM tasks WHERE id='task-config'"); err != nil {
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
			ops = operations.New(db)
			if err := ops.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			w = NewWriter(db, ops, s)
			defer w.Close()
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			recovered, err := w.Write(t.Context(), r)
			want, text := "succeeded", "replacement"
			if fault == "prepared" {
				want, text = "failed", "original"
			}
			if err != nil || recovered.ID != original.ID || recovered.State != want {
				t.Fatal(recovered, err)
			}
			var result WriteResult
			if json.Unmarshal(recovered.Result, &result) != nil || result.TaskID != r.TaskID || result.TaskRevision != 1 {
				t.Fatal(result)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != text {
				t.Fatal("recovery changed target", err)
			}
		})
	}
}
