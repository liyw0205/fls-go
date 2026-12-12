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
)

func boundTask(t *testing.T, w *Writer, id, name string) {
	t.Helper()
	if _, err := w.database.DB.Exec(`INSERT INTO tasks(id,name,command,config_path,created_at,updated_at) VALUES(?,?,?,?,'2026-12-13T00:00:00Z','2026-12-13T00:00:00Z')`, id, "Config task", "private command", name); err != nil {
		t.Fatal(err)
	}
}

func TestConfigWriterPersistsBindingAndReplaysAfterTaskAndFileRemoval(t *testing.T) {
	w, s, db, root := fileWriter(t)
	r := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	boundTask(t, w, "task-config", "content")
	r.Path, r.TaskID, r.TaskRevision = "", "task-config", 1
	receipt, err := w.Write(t.Context(), r)
	if err != nil || receipt.State != "succeeded" || receipt.Kind != "tasks.config.update" || receipt.ResourceID == nil || *receipt.ResourceID != r.TaskID {
		t.Fatal(receipt, err)
	}
	var result WriteResult
	if json.Unmarshal(receipt.Result, &result) != nil || result.Path != "content" || result.TaskID != r.TaskID || result.TaskRevision != 1 {
		t.Fatal(result)
	}
	if _, err := db.DB.Exec("DELETE FROM tasks WHERE id=?", r.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "scripts/content")); err != nil {
		t.Fatal(err)
	}
	r.RequestID = strings.Repeat("b", 32)
	replay, err := w.Write(t.Context(), r)
	if err != nil || replay.ID != receipt.ID || replay.Version != receipt.Version {
		t.Fatal("bound replay read deleted task/file", replay, err)
	}
	for _, change := range []struct {
		id, content string
		revision    int64
	}{
		{r.TaskID, r.Content, 2},
		{"deleted-other-task", r.Content, 1},
		{r.TaskID, "different", 1},
	} {
		changed := r
		changed.TaskID, changed.TaskRevision, changed.Content = change.id, change.revision, change.content
		if _, err := w.Write(t.Context(), changed); !errors.Is(err, operations.ErrConflict) {
			t.Fatal("changed binding reused key", err)
		}
	}
	r.Key = strings.Repeat("c", 32)
	if _, err := w.Write(t.Context(), r); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("request alias reread deleted task", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM file_update_bindings").Scan(&count); err != nil || count != 1 {
		t.Fatal("binding was cleaned with evidence", count, err)
	}
}

func TestConfigWriterReservationFailureRollsBackBindingAndConfirmation(t *testing.T) {
	for _, trigger := range []string{
		"CREATE TRIGGER synthetic_failure BEFORE INSERT ON file_update_bindings BEGIN SELECT RAISE(ABORT,'synthetic failure'); END",
		"CREATE TRIGGER synthetic_failure BEFORE INSERT ON operation_events WHEN NEW.seq=3 BEGIN SELECT RAISE(ABORT,'synthetic failure'); END",
	} {
		t.Run(trigger, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			r := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
			boundTask(t, w, "task-config", "content")
			r.Path, r.TaskID, r.TaskRevision = "", "task-config", 1
			if err := w.RegisterPreview(); err != nil {
				t.Fatal(err)
			}
			options, _ := json.Marshal(map[string]string{"content_sha256": writeHash(r.Content)})
			preview, err := w.ops.Preview(t.Context(), r.Principal, operations.PreviewRequest{Kind: "tasks.config.update", Targets: []string{r.TaskID}, Revisions: map[string]int64{r.TaskID: 1}, Versions: map[string]string{"file": r.ExpectedVersion}, Options: options})
			if err != nil {
				t.Fatal(err)
			}
			r.Confirmation = preview.ConfirmationToken
			if _, err := db.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(t.Context(), r); err == nil || errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("reservation failure was not rolled back", err)
			}
			for _, table := range []string{"operations", "operation_requests", "operation_events", "file_updates", "file_update_bindings"} {
				var count int
				if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
					t.Fatal("partial reservation retained", table, count, err)
				}
			}
			if before, err := s.Inspect(t.Context(), "content", ""); err != nil || before.Version != r.ExpectedVersion {
				t.Fatal("reservation failure changed original file", err)
			}
			if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
				t.Fatal(err)
			}
			receipt, err := w.Write(t.Context(), r)
			if err != nil || receipt.State != "succeeded" || receipt.IntentHash != preview.IntentHash {
				t.Fatal("rolled-back confirmation could not be reused", receipt, err)
			}
		})
	}
}

func TestConfigWriterCannotBypassPlainUpdateOccupancy(t *testing.T) {
	w, s, db, root := fileWriter(t)
	r := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	boundTask(t, w, "task-config", "content")
	if _, err := db.DB.Exec("CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='terminal' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(t.Context(), r); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal(err)
	}
	r.Path, r.TaskID, r.TaskRevision, r.RequestID, r.Key = "", "task-config", 1, strings.Repeat("b", 32), strings.Repeat("b", 32)
	if _, err := w.Write(t.Context(), r); !errors.Is(err, ErrBusy) {
		t.Fatal("configuration write bypassed plain update occupancy", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM file_update_bindings").Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected reservation persisted binding", count, err)
	}
}

func TestConfigWriterExplicitReconcileAfterTaskRemoval(t *testing.T) {
	w, s, db, root := fileWriter(t)
	r := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	boundTask(t, w, "task-config", "content")
	r.Path, r.TaskID, r.TaskRevision = "", "task-config", 1
	if _, err := db.DB.Exec("CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='terminal' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	original, err := w.Write(t.Context(), r)
	if !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("DELETE FROM tasks WHERE id=?", r.TaskID); err != nil {
		t.Fatal(err)
	}
	audit, err := w.Reconcile(t.Context(), operations.Request{Principal: r.Principal, RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32)}, original.ID, original.Version, "verify")
	var result ReconcileResult
	if err != nil || audit.State != "succeeded" || json.Unmarshal(audit.Result, &result) != nil || result.Operation.ID != original.ID || result.Operation.State != "succeeded" {
		t.Fatal(audit, err)
	}
	replay, err := w.Write(t.Context(), r)
	if err != nil || replay.Version != result.Operation.Version {
		t.Fatal("reconciled bound replay changed", err)
	}
}

func TestConfigWriterStaleBindingAndSharedPathOccupancy(t *testing.T) {
	w, s, db, root := fileWriter(t)
	r := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	boundTask(t, w, "task-config", "content")
	r.Path, r.TaskID, r.TaskRevision = "", "task-config", 2
	if _, err := w.Write(t.Context(), r); !errors.Is(err, ErrTaskStale) {
		t.Fatal("stale task wrote file", err)
	}
	r.TaskRevision = 1
	if _, err := db.DB.Exec("CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='terminal' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	original, err := w.Write(t.Context(), r)
	if !errors.Is(err, ErrUpdateUnknown) || original.State != "unknown" {
		t.Fatal(original, err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
		t.Fatal(err)
	}
	plain := r
	plain.TaskID, plain.TaskRevision, plain.Path, plain.Key, plain.RequestID = "", 0, "content", strings.Repeat("c", 32), strings.Repeat("c", 32)
	if _, err := w.Write(t.Context(), plain); !errors.Is(err, ErrBusy) {
		t.Fatal("plain update bypassed bound occupancy", err)
	}
	if _, err := db.DB.Exec("UPDATE tasks SET revision=revision+1,config_path=NULL WHERE id=?", r.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	replay, err := w.Write(t.Context(), r)
	if err != nil || replay.ID != original.ID || replay.State != "succeeded" {
		t.Fatal("recovery reread changed binding", replay, err)
	}
}
