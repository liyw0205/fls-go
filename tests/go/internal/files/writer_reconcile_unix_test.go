//go:build linux || android

package files

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"fls-go/internal/operations"
)

func TestFileWriterReconcileScopesEvidenceAndNeverForcesUnknown(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	if _, err := db.DB.Exec("CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='terminal' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	original, err := w.Write(t.Context(), request)
	if !errors.Is(err, ErrUpdateUnknown) || original.State != "unknown" {
		t.Fatal(original, err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
		t.Fatal(err)
	}
	other := request
	other.Principal, other.RequestID, other.Key, other.Path = "other", strings.Repeat("b", 32), strings.Repeat("b", 32), "other"
	claim, _, err := w.reserve(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	// Corruption outside the selected durable original must not trigger global recovery.
	if _, err := db.DB.Exec("UPDATE file_updates SET phase='prepared',record_json='{}' WHERE operation_id=?", claim.Receipt.ID); err != nil {
		t.Fatal(err)
	}
	auditRequest := operations.Request{Principal: "other", RequestID: strings.Repeat("c", 32), Key: strings.Repeat("c", 32)}
	if _, err := w.Reconcile(t.Context(), auditRequest, original.ID, original.Version, "verify"); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross-principal reconciliation", err)
	}
	auditRequest.Principal = "admin"
	if _, err := w.Reconcile(t.Context(), auditRequest, original.ID, strings.Repeat("a", 64), "verify"); !errors.Is(err, operations.ErrStale) {
		t.Fatal("stale version accepted", err)
	}
	if _, err := w.Reconcile(t.Context(), auditRequest, original.ID, original.Version, "confirm_applied"); !errors.Is(err, operations.ErrInvalid) {
		t.Fatal("forced outcome accepted", err)
	}
	audit, err := w.Reconcile(t.Context(), auditRequest, original.ID, original.Version, "verify")
	var result ReconcileResult
	if err != nil || audit.State != "succeeded" || json.Unmarshal(audit.Result, &result) != nil || result.Operation.ID != original.ID || result.Operation.State != "succeeded" {
		t.Fatal(audit, err)
	}
	if _, err := w.ops.Get(t.Context(), "other", claim.Receipt.ID); err != nil {
		t.Fatal("unrelated receipt touched", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 3 {
		t.Fatal("rejected reconcile claimed audit", count, err)
	}
	if err := db.DB.QueryRow("SELECT count(*) FROM file_updates WHERE operation_id=?", claim.Receipt.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("other evidence modified", count, err)
	}
	replay, err := w.Reconcile(t.Context(), auditRequest, original.ID, original.Version, "verify")
	if err != nil || replay.ID != audit.ID || replay.Version != audit.Version {
		t.Fatal("audit replay reread changed original", err)
	}
}

func TestFileWriterReconcileUnprovenEvidenceRemainsUnknown(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	if _, err := db.DB.Exec("CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='terminal' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	original, err := w.Write(t.Context(), request)
	if !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
		t.Fatal(err)
	}
	putFile(t, root, "content", []byte("external replacement"))
	audit, err := w.Reconcile(t.Context(), operations.Request{Principal: "admin", RequestID: strings.Repeat("b", 32), Key: strings.Repeat("b", 32)}, original.ID, original.Version, "verify")
	var result ReconcileResult
	if err != nil || audit.State != "failed" || audit.Code != "file_update_unknown" || json.Unmarshal(audit.Result, &result) != nil || result.Operation.State != "unknown" || result.CleanupPending {
		t.Fatal(audit, err)
	}
	if current, err := s.Read(t.Context(), "content", ""); err != nil || string(current.Data) != "external replacement" {
		t.Fatal("verify overwrote external evidence", err)
	}
	request.RequestID, request.Key = strings.Repeat("c", 32), strings.Repeat("c", 32)
	if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
		t.Fatal("unknown path was released", err)
	}
}
