package files

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"

	"fls-go/internal/operations"
)

type updateRow struct {
	OperationID, Principal, Path, Temporary string
	ExpectedVersion, ContentSHA256          string
	Phase, Outcome                          string
	Record                                  UpdateRecord
	TaskID                                  string
	TaskRevision                            int64
}

func (row updateRow) matches(receipt operations.Receipt) bool {
	if row.TaskID == "" && row.TaskRevision != 0 || row.TaskID != "" && (!validConfigTaskID(row.TaskID) || row.TaskRevision < 1) {
		return false
	}
	intent := row.intent()
	hash, err := operations.Digest(row.Principal, intent)
	resource := receipt.ResourceID == nil && intent.ResourceID == "" || receipt.ResourceID != nil && *receipt.ResourceID == intent.ResourceID
	return err == nil && receipt.ID == row.OperationID && receipt.Kind == intent.Kind && receipt.ResourceType == intent.ResourceType && resource && receipt.IntentHash == hash
}

func (row updateRow) result(outcome string) WriteResult {
	return WriteResult{Path: row.Path, BeforeVersion: row.ExpectedVersion, AfterVersion: row.Record.AfterVersion, Outcome: outcome, TaskID: row.TaskID, TaskRevision: row.TaskRevision}
}

func (row updateRow) matchesResult(receipt operations.Receipt) bool {
	state := "failed"
	if row.Outcome == UpdateApplied {
		state = "succeeded"
	}
	encoded, _ := json.Marshal(row.result(row.Outcome))
	return receipt.State == state && bytes.Equal(encoded, receipt.Result)
}

func validRecord(row updateRow) bool {
	return validUpdate(row.Record) && row.Record.Path == row.Path && row.Record.Temporary == row.Temporary && row.Record.BeforeVersion == row.ExpectedVersion && row.Record.ContentSHA256 == row.ContentSHA256
}

func (w *Writer) reserve(ctx context.Context, request WriteRequest) (operations.Claim, updateRow, error) {
	row := updateRow{Principal: request.Principal, Path: request.Path, ExpectedVersion: request.ExpectedVersion, ContentSHA256: writeHash(request.Content), Phase: "reserved"}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Claim{}, row, err
	}
	defer tx.Rollback()
	if err := w.resolveConfigTx(ctx, tx, request, &row); err != nil {
		return operations.Claim{}, row, err
	}
	claim, err := w.ops.ClaimTx(ctx, tx, operations.Request{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: request.Confirmation, Intent: row.intent()})
	if err != nil {
		return operations.Claim{}, row, err
	}
	if !claim.Owner {
		return claim, row, tx.Commit()
	}
	var occupied, count int
	if err := tx.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM file_updates)+(SELECT count(*) FROM script_creates),
(SELECT count(*) FROM file_updates WHERE path=?)+(SELECT count(*) FROM script_creates WHERE path=?)`, row.Path, row.Path).Scan(&count, &occupied); err != nil {
		return operations.Claim{}, row, err
	}
	if occupied != 0 || count >= MaxUpdates {
		return operations.Claim{}, row, ErrBusy
	}
	row.OperationID = claim.Receipt.ID
	row.Temporary, err = newTemporary()
	if err != nil {
		return operations.Claim{}, row, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO file_updates(operation_id,principal,path,temporary,expected_version,content_sha256,phase) VALUES(?,?,?,?,?,?,'reserved')`, row.OperationID, row.Principal, row.Path, row.Temporary, row.ExpectedVersion, row.ContentSHA256); err != nil {
		return operations.Claim{}, row, err
	}
	if row.TaskID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO file_update_bindings(operation_id,principal,idempotency_key,task_id,task_revision,path,expected_version,content_sha256) VALUES(?,?,?,?,?,?,?,?)`, row.OperationID, row.Principal, request.Key, row.TaskID, row.TaskRevision, row.Path, row.ExpectedVersion, row.ContentSHA256); err != nil {
			return operations.Claim{}, row, err
		}
	}
	claim.Receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, claim.Receipt.Version, operations.Change{State: "running", Phase: "file_reserved"})
	if err != nil {
		return operations.Claim{}, row, err
	}
	return claim, row, tx.Commit()
}

func affected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return operations.ErrCorrupt
	}
	return nil
}

func (w *Writer) prepared(ctx context.Context, row updateRow, receipt operations.Receipt) (operations.Receipt, error) {
	if !validRecord(row) || !row.matches(receipt) {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	encoded, _ := json.Marshal(row.Record)
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	if err := affected(tx.ExecContext(ctx, "UPDATE file_updates SET phase='prepared',record_json=? WHERE operation_id=? AND principal=? AND phase='reserved' AND path=? AND temporary=? AND expected_version=? AND content_sha256=?", string(encoded), row.OperationID, row.Principal, row.Path, row.Temporary, row.ExpectedVersion, row.ContentSHA256)); err != nil {
		return operations.Receipt{}, err
	}
	receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, receipt.Version, operations.Change{State: "running", Phase: "file_prepared"})
	if err != nil {
		return operations.Receipt{}, err
	}
	return receipt, tx.Commit()
}

func (w *Writer) finish(ctx context.Context, row updateRow, receipt operations.Receipt, outcome, code string) (operations.Receipt, error) {
	if !row.matches(receipt) || outcome != UpdateApplied && outcome != UpdateNotApplied || row.Record.Path != "" && !validRecord(row) || outcome == UpdateApplied && row.Record.Path == "" {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	state := "failed"
	if outcome == UpdateApplied {
		state, code = "succeeded", ""
	}
	encoded, _ := json.Marshal(row.result(outcome))
	change := operations.Change{State: state, Phase: "file_complete", Code: code, Result: encoded}
	record := ""
	if row.Record.Path != "" {
		encoded, _ := json.Marshal(row.Record)
		record = string(encoded)
	}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	if err := affected(tx.ExecContext(ctx, "UPDATE file_updates SET phase='terminal',outcome=?,record_json=? WHERE operation_id=? AND principal=? AND phase=? AND path=? AND temporary=? AND expected_version=? AND content_sha256=?", outcome, record, row.OperationID, row.Principal, row.Phase, row.Path, row.Temporary, row.ExpectedVersion, row.ContentSHA256)); err != nil {
		return operations.Receipt{}, err
	}
	if receipt.State == "unknown" {
		change.Phase = "reconcile"
		receipt, err = w.ops.ReconcileTx(ctx, tx, row.Principal, row.OperationID, receipt.Version, change)
	} else {
		receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, receipt.Version, change)
	}
	if err != nil {
		return operations.Receipt{}, err
	}
	return receipt, tx.Commit()
}

func (w *Writer) pending(ctx context.Context) ([]updateRow, error) {
	return readUpdates(ctx, w.database.DB, "", MaxUpdates+1)
}

type updateReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readUpdates(ctx context.Context, db updateReader, filter string, args ...any) ([]updateRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT f.operation_id,f.principal,f.path,f.temporary,f.expected_version,f.content_sha256,f.phase,f.outcome,
CASE WHEN length(CAST(f.record_json AS BLOB))<=8192 THEN f.record_json ELSE NULL END,
coalesce(b.task_id,''),coalesce(b.task_revision,0),coalesce(b.path,''),coalesce(b.expected_version,''),coalesce(b.content_sha256,'')
FROM file_updates f LEFT JOIN file_update_bindings b ON b.operation_id=f.operation_id AND b.principal=f.principal `+filter+` ORDER BY f.operation_id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]updateRow, 0)
	for rows.Next() {
		var row updateRow
		var record sql.NullString
		var bindingPath, bindingVersion, bindingHash string
		if err := rows.Scan(&row.OperationID, &row.Principal, &row.Path, &row.Temporary, &row.ExpectedVersion, &row.ContentSHA256, &row.Phase, &row.Outcome, &record, &row.TaskID, &row.TaskRevision, &bindingPath, &bindingVersion, &bindingHash); err != nil {
			return nil, err
		}
		if row.TaskID != "" && (bindingPath != row.Path || bindingVersion != row.ExpectedVersion || bindingHash != row.ContentSHA256) {
			return nil, operations.ErrCorrupt
		}
		if !record.Valid || !validPath(row.Path, false) || !validTemporary(row.Temporary) || !validVersion(row.ExpectedVersion) || !validVersion(row.ContentSHA256) {
			return nil, operations.ErrCorrupt
		}
		if record.String != "" {
			decoder := json.NewDecoder(bytes.NewBufferString(record.String))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&row.Record) != nil || decoder.Decode(new(any)) != io.EOF || !validRecord(row) {
				return nil, operations.ErrCorrupt
			}
			canonical, _ := json.Marshal(row.Record)
			if string(canonical) != record.String {
				return nil, operations.ErrCorrupt
			}
		}
		if row.Phase == "reserved" && (record.String != "" || row.Outcome != "") || row.Phase == "prepared" && (record.String == "" || row.Outcome != "") || row.Phase == "terminal" && (row.Outcome != UpdateApplied && row.Outcome != UpdateNotApplied || row.Outcome == UpdateApplied && record.String == "") || row.Phase != "reserved" && row.Phase != "prepared" && row.Phase != "terminal" {
			return nil, operations.ErrCorrupt
		}
		result = append(result, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(result) > MaxUpdates {
		return nil, operations.ErrCapacity
	}
	return result, nil
}
