package files

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
)

type DirectoryCreateRequest struct {
	Principal, RequestID, Key, Confirmation string
	Path                                    string
}

type DirectoryCreateResult struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
}

type directoryRecord struct {
	Path              string `json:"path"`
	Temporary         string `json:"temporary"`
	ParentIdentity    string `json:"parent_identity"`
	StageIdentity     string `json:"stage_identity"`
	DirectoryIdentity string `json:"directory_identity"`
}

type directoryRow struct {
	OperationID, Principal, Path string
	Phase, Outcome               string
	Record                       directoryRecord
}

func directoryCreateIntent(name string) operations.Intent {
	options, _ := json.Marshal(struct {
		Path string `json:"path"`
	}{name})
	return operations.Intent{Kind: "scripts.directory.create", ResourceType: "directory", Options: options}
}

func (row directoryRow) matches(receipt operations.Receipt) bool {
	intent := directoryCreateIntent(row.Path)
	hash, err := operations.Digest(row.Principal, intent)
	return err == nil && receipt.ID == row.OperationID && receipt.Kind == intent.Kind && receipt.ResourceType == intent.ResourceType && receipt.ResourceID == nil && receipt.IntentHash == hash
}

func validateDirectoryRow(row *directoryRow, encoded string) error {
	if !ValidPath(row.Path) || row.Phase != "reserved" && row.Phase != "staged" && row.Phase != "terminal" || row.Phase == "terminal" && row.Outcome != UpdateApplied && row.Outcome != UpdateNotApplied || row.Phase != "terminal" && row.Outcome != "" {
		return operations.ErrCorrupt
	}
	if encoded == "" {
		if row.Phase == "staged" || row.Phase == "terminal" && row.Outcome == UpdateApplied {
			return operations.ErrCorrupt
		}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewBufferString(encoded))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&row.Record) != nil || decoder.Decode(new(any)) != io.EOF || row.Record.Path != row.Path || !validTemporary(row.Record.Temporary) || !validVersion(row.Record.ParentIdentity) || !validVersion(row.Record.StageIdentity) || row.Record.DirectoryIdentity != "" && !validVersion(row.Record.DirectoryIdentity) || row.Phase == "staged" && !validVersion(row.Record.DirectoryIdentity) {
		return operations.ErrCorrupt
	}
	canonical, _ := json.Marshal(row.Record)
	if string(canonical) != encoded {
		return operations.ErrCorrupt
	}
	return nil
}

func loadDirectoryRow(ctx context.Context, query createQuerier, principal, id string) (directoryRow, error) {
	var row directoryRow
	var encoded string
	err := query.QueryRowContext(ctx, `SELECT operation_id,principal,path,phase,record_json,outcome
FROM script_directories WHERE operation_id=? AND principal=?`, id, principal).Scan(&row.OperationID, &row.Principal, &row.Path, &row.Phase, &encoded, &row.Outcome)
	if err != nil {
		return directoryRow{}, err
	}
	if err := validateDirectoryRow(&row, encoded); err != nil {
		return directoryRow{}, err
	}
	return row, nil
}

func (s *Service) directoryRoots(record directoryRecord) (*os.Root, *os.Root, error) {
	if !ValidPath(record.Path) || !validTemporary(record.Temporary) || !validVersion(record.ParentIdentity) || !validVersion(record.StageIdentity) || record.DirectoryIdentity != "" && !validVersion(record.DirectoryIdentity) {
		return nil, nil, ErrInvalid
	}
	parent, err := s.importParent(record.Path, false)
	if err != nil {
		return nil, nil, err
	}
	stage, err := privateUpdateRoot(parent, false)
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	parentID, err := rootIdentity(parent)
	stageID, stageErr := rootIdentity(stage)
	if err != nil || stageErr != nil || parentID != record.ParentIdentity || stageID != record.StageIdentity {
		parent.Close()
		stage.Close()
		return nil, nil, errors.Join(ErrUpdateUnknown, err, stageErr, directoryIdentityMismatch("parent", parentID, record.ParentIdentity), directoryIdentityMismatch("stage", stageID, record.StageIdentity))
	}
	return parent, stage, nil
}

func (s *Service) reserveDirectory(ctx context.Context, name string) (directoryRecord, error) {
	if !ValidPath(name) {
		return directoryRecord{}, ErrInvalid
	}
	parent, err := s.importParent(name, false)
	if err != nil {
		return directoryRecord{}, err
	}
	defer parent.Close()
	stage, err := privateUpdateRoot(parent, true)
	if err != nil {
		return directoryRecord{}, err
	}
	defer stage.Close()
	parentID, err := rootIdentity(parent)
	if err != nil {
		return directoryRecord{}, err
	}
	stageID, err := rootIdentity(stage)
	if err != nil {
		return directoryRecord{}, err
	}
	temporary, err := newTemporary()
	return directoryRecord{Path: name, Temporary: temporary, ParentIdentity: parentID, StageIdentity: stageID}, err
}

func (s *Service) prepareDirectory(ctx context.Context, record directoryRecord) (directoryRecord, error) {
	parent, stage, err := s.directoryRoots(record)
	if err != nil {
		return record, err
	}
	defer parent.Close()
	defer stage.Close()
	if _, err := parent.Lstat(path.Base(record.Path)); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = ErrTargetExists
		}
		return record, err
	}
	if err := stage.Mkdir(record.Temporary, 0700); err != nil {
		return record, err
	}
	directory, err := stage.OpenRoot(record.Temporary)
	if err != nil {
		return record, errors.Join(ErrUpdateUnknown, err)
	}
	defer directory.Close()
	info, err := directory.Stat(".")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return record, errors.Join(ErrUnsafe, err)
	}
	record.DirectoryIdentity, err = rootIdentity(directory)
	if err != nil {
		return record, err
	}
	if err := secureUpdateDirectory(directory, true); err != nil {
		return record, err
	}
	return record, nil
}

func directoryIdentity(root *os.Root, name string) (string, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", ErrUnsafe
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return "", err
	}
	defer child.Close()
	actual, err := child.Stat(".")
	if err != nil || !actual.IsDir() || !os.SameFile(info, actual) {
		return "", errors.Join(ErrStale, err)
	}
	if err := secureUpdateDirectory(child, false); err != nil {
		return "", err
	}
	return rootIdentity(child)
}

func (s *Service) inspectDirectory(ctx context.Context, record directoryRecord) (string, error) {
	if record.DirectoryIdentity == "" {
		return "", ErrUpdateUnknown
	}
	parent, stage, err := s.directoryRoots(record)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	defer stage.Close()
	targetID, targetErr := directoryIdentity(parent, path.Base(record.Path))
	stageID, stageErr := directoryIdentity(stage, record.Temporary)
	if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) || stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
		return "", errors.Join(ErrUpdateUnknown, fmt.Errorf("inspect directory target: %w", targetErr), fmt.Errorf("inspect staged directory: %w", stageErr))
	}
	targetMissing, stageMissing := errors.Is(targetErr, os.ErrNotExist), errors.Is(stageErr, os.ErrNotExist)
	if targetMissing && !stageMissing && stageID == record.DirectoryIdentity {
		return UpdateNotApplied, nil
	}
	if !targetMissing && stageMissing && targetID == record.DirectoryIdentity {
		return UpdateApplied, nil
	}
	return "", fmt.Errorf("%w: target=%q staged=%q", ErrUpdateUnknown, targetID, stageID)
}

func directoryIdentityMismatch(name, actual, expected string) error {
	if actual == expected {
		return nil
	}
	return fmt.Errorf("%s identity mismatch", name)
}

func (s *Service) publishDirectory(ctx context.Context, record directoryRecord) error {
	state, err := s.inspectDirectory(ctx, record)
	if err != nil || state != UpdateNotApplied {
		return errors.Join(ErrUpdateUnknown, fmt.Errorf("directory pre-publish state: %s: %w", state, err))
	}
	parent, stage, err := s.directoryRoots(record)
	if err != nil {
		return fmt.Errorf("open directory publication roots: %w", err)
	}
	defer parent.Close()
	defer stage.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := publishDirectory(parent, stage, record); err != nil {
		return fmt.Errorf("atomic directory publish: %w", err)
	}
	if err := errors.Join(platform.SyncDirectory(stage), platform.SyncDirectory(parent)); err != nil {
		return err
	}
	state, err = s.inspectDirectory(ctx, record)
	if err != nil || state != UpdateApplied {
		return errors.Join(ErrUpdateUnknown, fmt.Errorf("directory post-publish state: %s: %w", state, err))
	}
	return nil
}

func (s *Service) cleanupDirectory(ctx context.Context, record directoryRecord, outcome string) error {
	if outcome != UpdateApplied && outcome != UpdateNotApplied {
		return ErrInvalid
	}
	parent, err := s.importParent(record.Path, false)
	if err != nil {
		return err
	}
	defer parent.Close()
	parentID, err := rootIdentity(parent)
	if err != nil || parentID != record.ParentIdentity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if outcome == UpdateApplied {
		targetID, targetErr := directoryIdentity(parent, path.Base(record.Path))
		if targetErr != nil || targetID != record.DirectoryIdentity {
			return errors.Join(ErrUpdateUnknown, targetErr)
		}
	}
	stage, err := privateUpdateRoot(parent, false)
	if errors.Is(err, os.ErrNotExist) {
		if outcome == UpdateApplied || record.DirectoryIdentity == "" {
			return platform.SyncDirectory(parent)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if stage != nil {
		stageID, err := rootIdentity(stage)
		if err != nil || stageID != record.StageIdentity {
			stage.Close()
			return errors.Join(ErrUpdateUnknown, err)
		}
		stagedID, stageErr := directoryIdentity(stage, record.Temporary)
		if stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
			stage.Close()
			return errors.Join(ErrUpdateUnknown, stageErr)
		}
		if stageErr == nil {
			if outcome != UpdateNotApplied || record.DirectoryIdentity == "" || stagedID != record.DirectoryIdentity {
				stage.Close()
				return ErrUpdateUnknown
			}
			if err := stage.Remove(record.Temporary); err != nil {
				stage.Close()
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			stage.Close()
			return err
		}
		stageDir, openErr := stage.Open(".")
		if openErr != nil {
			stage.Close()
			return openErr
		}
		entries, readErr := stageDir.ReadDir(1)
		readCloseErr := stageDir.Close()
		closeErr := stage.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) || readCloseErr != nil || closeErr != nil {
			return errors.Join(readErr, readCloseErr, closeErr)
		}
		if len(entries) == 0 {
			if removeErr := parent.Remove(updateDirectory); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return removeErr
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return platform.SyncDirectory(parent)
}

func directoryCreateResult(row directoryRow, outcome string) []byte {
	value, _ := json.Marshal(DirectoryCreateResult{Path: row.Path, Kind: "directory", Outcome: outcome})
	return value
}

func directoryCreateCode(err error) string {
	switch {
	case errors.Is(err, ErrTargetExists):
		return "target_exists"
	case errors.Is(err, os.ErrNotExist):
		return "parent_not_found"
	case errors.Is(err, ErrUnsafe):
		return "unsafe_path"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "directory_create_cancelled"
	default:
		return "directory_create_failed"
	}
}

func (w *Writer) reserveDirectoryCreate(ctx context.Context, request DirectoryCreateRequest) (operations.Claim, directoryRow, error) {
	row := directoryRow{Principal: request.Principal, Path: request.Path, Phase: "reserved"}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Claim{}, row, err
	}
	defer tx.Rollback()
	claim, err := w.ops.ClaimTx(ctx, tx, operations.Request{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: request.Confirmation, Intent: directoryCreateIntent(request.Path)})
	if err != nil {
		return operations.Claim{}, row, err
	}
	if !claim.Owner {
		return claim, row, tx.Commit()
	}
	if err := w.pathCapacityTx(ctx, tx, row.Path); err != nil {
		return operations.Claim{}, row, err
	}
	row.OperationID = claim.Receipt.ID
	if _, err := tx.ExecContext(ctx, `INSERT INTO script_directories(operation_id,principal,path,phase)
VALUES(?,?,?,'reserved')`, row.OperationID, row.Principal, row.Path); err != nil {
		return operations.Claim{}, row, err
	}
	claim.Receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, claim.Receipt.Version, operations.Change{State: "running", Phase: "directory_reserved"})
	if err != nil {
		return operations.Claim{}, row, err
	}
	return claim, row, tx.Commit()
}

func (w *Writer) saveDirectoryRecord(ctx context.Context, row directoryRow, phase string) error {
	encoded, err := json.Marshal(row.Record)
	if err != nil {
		return err
	}
	if phase != "reserved" && phase != "staged" || validateDirectoryRow(&row, string(encoded)) != nil {
		return operations.ErrCorrupt
	}
	return affected(w.database.DB.ExecContext(ctx, `UPDATE script_directories SET phase=?,record_json=?
WHERE operation_id=? AND principal=? AND path=? AND phase IN ('reserved','staged')`, phase, string(encoded), row.OperationID, row.Principal, row.Path))
}

func (w *Writer) finishDirectory(ctx context.Context, row directoryRow, receipt operations.Receipt, outcome, code string) (operations.Receipt, error) {
	if !row.matches(receipt) || outcome != UpdateApplied && outcome != UpdateNotApplied || outcome == UpdateApplied && row.Record.DirectoryIdentity == "" {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	state := "failed"
	if outcome == UpdateApplied {
		state, code = "succeeded", ""
	}
	change := operations.Change{State: state, Phase: "directory_complete", Code: code, Result: directoryCreateResult(row, outcome)}
	if receipt.State == "unknown" {
		change.Phase = "reconcile"
	}
	encoded, _ := json.Marshal(row.Record)
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	if err := affected(tx.ExecContext(ctx, `UPDATE script_directories SET phase='terminal',outcome=?,record_json=?
WHERE operation_id=? AND principal=? AND path=? AND phase IN ('reserved','staged')`, outcome, string(encoded), row.OperationID, row.Principal, row.Path)); err != nil {
		return operations.Receipt{}, err
	}
	if receipt.State == "unknown" {
		receipt, err = w.ops.ReconcileTx(ctx, tx, row.Principal, row.OperationID, receipt.Version, change)
	} else {
		receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, receipt.Version, change)
	}
	if err != nil {
		return operations.Receipt{}, err
	}
	return receipt, tx.Commit()
}

func (w *Writer) unknownDirectory(ctx context.Context, row directoryRow, cause error) (operations.Receipt, error) {
	receipt, err := w.ops.Get(ctx, row.Principal, row.OperationID)
	if err == nil && (receipt.State == "running" || receipt.State == "accepted") {
		receipt, err = w.ops.Advance(ctx, row.Principal, receipt.ID, receipt.Version, operations.Change{State: "unknown", Phase: "directory_unknown", Code: "directory_create_unknown", Message: "Directory creation requires original evidence reconciliation"})
	}
	return receipt, errors.Join(ErrUpdateUnknown, cause, err)
}

func (w *Writer) cleanupDirectoryRow(ctx context.Context, row directoryRow) error {
	if row.Record.Temporary != "" {
		if err := w.files.cleanupDirectory(ctx, row.Record, row.Outcome); err != nil {
			return err
		}
	}
	return affected(w.database.DB.ExecContext(ctx, `DELETE FROM script_directories
WHERE operation_id=? AND principal=? AND phase='terminal' AND outcome=?`, row.OperationID, row.Principal, row.Outcome))
}

func (w *Writer) CreateDirectory(ctx context.Context, request DirectoryCreateRequest) (operations.Receipt, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || !w.ready {
		return operations.Receipt{}, ErrClosed
	}
	if !ValidPath(request.Path) {
		return operations.Receipt{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return operations.Receipt{}, err
	}
	claim, row, err := w.reserveDirectoryCreate(ctx, request)
	if err != nil || !claim.Owner {
		return claim.Receipt, err
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	record, err := w.files.reserveDirectory(ctx, row.Path)
	if err != nil {
		receipt, finishErr := w.finishDirectory(durable, row, claim.Receipt, UpdateNotApplied, directoryCreateCode(err))
		if finishErr != nil {
			return w.unknownDirectory(durable, row, finishErr)
		}
		return receipt, nil
	}
	row.Record = record
	if err := w.saveDirectoryRecord(durable, row, "reserved"); err != nil {
		return w.unknownDirectory(durable, row, err)
	}
	prepared, err := w.files.prepareDirectory(ctx, record)
	row.Record = prepared
	if prepared.DirectoryIdentity != "" {
		if saveErr := w.saveDirectoryRecord(durable, row, "staged"); saveErr != nil {
			return w.unknownDirectory(durable, row, errors.Join(err, saveErr))
		}
		row.Phase = "staged"
	}
	if err != nil {
		if row.Record.DirectoryIdentity == "" {
			if !errors.Is(err, ErrTargetExists) {
				return w.unknownDirectory(durable, row, fmt.Errorf("prepare staged directory: %w", err))
			}
		}
		receipt, finishErr := w.finishDirectory(durable, row, claim.Receipt, UpdateNotApplied, directoryCreateCode(err))
		if finishErr != nil {
			return w.unknownDirectory(durable, row, errors.Join(err, finishErr))
		}
		row.Phase, row.Outcome = "terminal", UpdateNotApplied
		if cleanupErr := w.cleanupDirectoryRow(durable, row); cleanupErr != nil {
			return receipt, errors.Join(ErrUpdateUnknown, cleanupErr)
		}
		return receipt, nil
	}
	if err := w.files.publishDirectory(ctx, row.Record); err != nil {
		return w.unknownDirectory(durable, row, fmt.Errorf("publish staged directory: %w", err))
	}
	receipt, err := w.finishDirectory(durable, row, claim.Receipt, UpdateApplied, "")
	if err != nil {
		return w.unknownDirectory(durable, row, fmt.Errorf("finish published directory: %w", err))
	}
	row.Phase, row.Outcome = "terminal", UpdateApplied
	return receipt, w.cleanupDirectoryRow(durable, row)
}

func (w *Writer) pendingDirectories(ctx context.Context) ([]directoryRow, error) {
	rows, err := w.database.DB.QueryContext(ctx, `SELECT operation_id,principal,path,phase,record_json,outcome
FROM script_directories ORDER BY operation_id LIMIT ?`, MaxUpdates+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]directoryRow, 0)
	for rows.Next() {
		var row directoryRow
		var encoded string
		if err := rows.Scan(&row.OperationID, &row.Principal, &row.Path, &row.Phase, &encoded, &row.Outcome); err != nil {
			return nil, err
		}
		if err := validateDirectoryRow(&row, encoded); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (w *Writer) recoverDirectories(ctx context.Context) error {
	rows, err := w.pendingDirectories(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		receipt, err := w.ops.Get(ctx, row.Principal, row.OperationID)
		if err != nil || !row.matches(receipt) {
			return errors.Join(operations.ErrCorrupt, err)
		}
		if row.Phase == "terminal" {
			if !directoryMatchesResult(row, receipt) {
				return operations.ErrCorrupt
			}
			if err := w.cleanupDirectoryRow(ctx, row); err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				return err
			}
			continue
		}
		if receipt.State != "running" && receipt.State != "unknown" {
			return operations.ErrCorrupt
		}
		if row.Phase != "staged" || row.Record.DirectoryIdentity == "" {
			_, _ = w.unknownDirectory(ctx, row, ErrUpdateUnknown)
			continue
		}
		outcome, verifyErr := w.files.inspectDirectory(ctx, row.Record)
		if verifyErr != nil {
			_, _ = w.unknownDirectory(ctx, row, verifyErr)
			continue
		}
		if _, err := w.finishDirectory(ctx, row, receipt, outcome, "interrupted_directory_create"); err != nil {
			return err
		}
		row.Phase, row.Outcome = "terminal", outcome
		if err := w.cleanupDirectoryRow(ctx, row); err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
	}
	return nil
}

func (w *Writer) verifyDirectory(ctx context.Context, row directoryRow, original operations.Receipt) (operations.Receipt, error) {
	if row.Phase == "terminal" {
		return original, w.cleanupDirectoryRow(ctx, row)
	}
	if original.State != "running" && original.State != "unknown" || row.Phase != "staged" {
		return w.unknownDirectory(ctx, row, ErrUpdateUnknown)
	}
	outcome, err := w.files.inspectDirectory(ctx, row.Record)
	if err != nil {
		return w.unknownDirectory(ctx, row, err)
	}
	receipt, err := w.finishDirectory(ctx, row, original, outcome, "interrupted_directory_create")
	if err != nil {
		return w.unknownDirectory(ctx, row, err)
	}
	row.Phase, row.Outcome = "terminal", outcome
	return receipt, w.cleanupDirectoryRow(ctx, row)
}

func directoryMatchesResult(row directoryRow, receipt operations.Receipt) bool {
	var result DirectoryCreateResult
	if json.Unmarshal(receipt.Result, &result) != nil || !bytes.Equal(receipt.Result, directoryCreateResult(row, row.Outcome)) {
		return false
	}
	return row.Outcome == UpdateNotApplied && receipt.State == "failed" || row.Outcome == UpdateApplied && receipt.State == "succeeded"
}

func (w *Writer) registerDirectoryCreatePreview() error {
	return w.ops.RegisterPreview("scripts.directory.create", func(_ context.Context, _ *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
		if len(request.Targets) != 0 || len(request.Revisions) != 0 || len(request.Versions) != 0 || operations.ValidateObject(request.Options) != nil {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		var options struct {
			Path *string `json:"path"`
		}
		decoder := json.NewDecoder(bytes.NewReader(request.Options))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&options) != nil || decoder.Decode(new(any)) != io.EOF || options.Path == nil || !ValidPath(*options.Path) {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		return operations.PreviewDetails{Intent: directoryCreateIntent(*options.Path), Items: []operations.PreviewItem{}, Effects: map[string]any{"path": *options.Path, "kind": "directory", "evidence_checked": false}}, nil
	})
}
