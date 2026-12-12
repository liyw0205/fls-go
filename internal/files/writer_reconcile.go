package files

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

type ReconcileResult struct {
	Operation      operations.Receipt `json:"operation"`
	CleanupPending bool               `json:"cleanup_pending"`
}

// CleanupPending is a SQL-only status read; it never touches file evidence.
func (w *Writer) CleanupPending(ctx context.Context, principal, id string) (bool, error) {
	var pending bool
	err := w.database.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM file_updates WHERE principal=? AND operation_id=? AND phase='terminal')", principal, id).Scan(&pending)
	return pending, err
}

// Reconcile checks only this principal's durable original, never republishes,
// and stores a separate replayable audit without rewriting terminal results.
func (w *Writer) Reconcile(ctx context.Context, request operations.Request, id, version, action string) (operations.Receipt, error) {
	if action != "verify" || !validVersion(version) {
		return operations.Receipt{}, operations.ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"action": action})
	request.Intent = operations.Intent{Kind: "operations.reconcile", ResourceType: "operation", ResourceID: id, Versions: map[string]string{"operation": version}, Options: options}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || !w.ready {
		return operations.Receipt{}, ErrClosed
	}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	claim, err := w.ops.ClaimTx(ctx, tx, request)
	if err != nil {
		return operations.Receipt{}, err
	}
	if !claim.Owner {
		return claim.Receipt, tx.Commit()
	}
	original, err := w.ops.GetTx(ctx, tx, request.Principal, id)
	if err != nil {
		return operations.Receipt{}, err
	}
	if original.Kind != "scripts.update" && original.Kind != "tasks.config.update" || original.Kind == "scripts.update" && (original.ResourceType != "file" || original.ResourceID != nil) || original.Kind == "tasks.config.update" && (original.ResourceType != "task" || original.ResourceID == nil) {
		return operations.Receipt{}, operations.ErrUnsupported
	}
	if original.Version != version {
		return operations.Receipt{}, operations.ErrStale
	}
	rows, err := readUpdates(ctx, tx, "WHERE f.operation_id=? AND f.principal=?", id, request.Principal, 2)
	if err != nil {
		return operations.Receipt{}, err
	}
	if len(rows) == 0 && original.State != "succeeded" && original.State != "failed" || len(rows) > 1 {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	if len(rows) == 1 && (!rows[0].matches(original) || rows[0].Phase == "terminal" && !rows[0].matchesResult(original) || rows[0].Phase != "terminal" && original.State != "running" && original.State != "unknown") {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	claim.Receipt, err = w.ops.AdvanceTx(ctx, tx, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "running", Phase: "file_verify"})
	if err != nil {
		return operations.Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return operations.Receipt{}, err
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var verifyErr error
	if len(rows) == 1 {
		original, verifyErr = w.verifyRow(durable, rows[0], original)
	}
	state, code := "succeeded", ""
	if original.State != "succeeded" && original.State != "failed" {
		state, code = "failed", "file_update_unknown"
	}
	result, _ := json.Marshal(ReconcileResult{Operation: original, CleanupPending: verifyErr != nil && (original.State == "succeeded" || original.State == "failed")})
	audit, err := w.ops.Advance(durable, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: state, Phase: "file_verified", Code: code, Result: result})
	if err != nil {
		audit, readErr := w.ops.Get(durable, request.Principal, claim.Receipt.ID)
		return audit, errors.Join(ErrUpdateUnknown, err, readErr)
	}
	return audit, nil
}

func (w *Writer) verifyRow(ctx context.Context, row updateRow, original operations.Receipt) (operations.Receipt, error) {
	if row.Phase == "terminal" {
		return original, w.cleanup(ctx, row, row.Outcome)
	}
	if original.State != "running" && original.State != "unknown" {
		return original, operations.ErrCorrupt
	}
	outcome := UpdateNotApplied
	if row.Phase == "prepared" {
		var err error
		outcome, _, err = w.files.InspectUpdate(ctx, row.Record)
		if err == nil {
			err = w.files.SyncUpdate(ctx, row.Record, outcome)
		}
		if err != nil {
			return w.unknown(ctx, row, err)
		}
	}
	receipt, err := w.finish(ctx, row, original, outcome, "interrupted_update")
	if err != nil {
		return w.unknown(ctx, row, err)
	}
	return receipt, w.cleanup(ctx, row, outcome)
}
