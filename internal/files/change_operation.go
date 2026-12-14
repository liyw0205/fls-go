package files

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
)

var (
	ErrReferenced       = errors.New("script path is referenced by a task or active run")
	ErrReviewRequired   = errors.New("opaque task commands require explicit review")
	ErrReferenceChanged = errors.New("script references changed after preview")
)

type ChangeRequest struct {
	Principal, RequestID, Key, Confirmation string
	Action, SourcePath, DestinationPath     string
	SnapshotVersion, DestinationVersion     string
	ReferencesVersion                       string
	ManualReviewed                          bool
}

type ChangeResult struct {
	Action            string `json:"action"`
	Path              string `json:"path"`
	Destination       string `json:"destination,omitempty"`
	ReferencesVersion string `json:"references_version,omitempty"`
	Outcome           string `json:"outcome"`
	Version           string `json:"version,omitempty"`
}

type changeRecord struct {
	Action                    string `json:"action"`
	SourcePath                string `json:"source_path"`
	DestinationPath           string `json:"destination_path"`
	Temporary                 string `json:"temporary"`
	SnapshotVersion           string `json:"snapshot_version"`
	SourceIdentity            string `json:"source_identity"`
	SourceParentIdentity      string `json:"source_parent_identity"`
	StageIdentity             string `json:"stage_identity"`
	DestinationParentIdentity string `json:"destination_parent_identity"`
}

type changeRow struct {
	OperationID, Principal, Action, SourcePath, DestinationPath string
	SnapshotVersion, DestinationVersion, ReferencesVersion      string
	ManualReviewed                                              bool
	Phase, Outcome                                              string
	Record                                                      changeRecord
}

type ChangeReferenceInspector func(context.Context, string, string) (version string, referenced, reviewRequired bool, err error)

func (w *Writer) SetChangeReferenceInspector(inspector ChangeReferenceInspector) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.referenceCheck = inspector
}

func changeIntent(request ChangeRequest) operations.Intent {
	options, _ := json.Marshal(struct {
		Action             string `json:"action"`
		Path               string `json:"path"`
		Destination        string `json:"destination,omitempty"`
		SnapshotVersion    string `json:"snapshot_version"`
		DestinationVersion string `json:"destination_version,omitempty"`
		ReferencesVersion  string `json:"references_version"`
		ManualReviewed     bool   `json:"manual_reviewed"`
	}{request.Action, request.SourcePath, request.DestinationPath, request.SnapshotVersion, request.DestinationVersion, request.ReferencesVersion, request.ManualReviewed})
	return operations.Intent{Kind: "scripts.change", ResourceType: "file_tree", Options: options}
}

func (row changeRow) matches(receipt operations.Receipt) bool {
	request := ChangeRequest{Action: row.Action, SourcePath: row.SourcePath, DestinationPath: row.DestinationPath,
		SnapshotVersion: row.SnapshotVersion, DestinationVersion: row.DestinationVersion, ReferencesVersion: row.ReferencesVersion, ManualReviewed: row.ManualReviewed}
	intent := changeIntent(request)
	hash, err := operations.Digest(row.Principal, intent)
	return err == nil && receipt.ID == row.OperationID && receipt.Kind == intent.Kind && receipt.ResourceType == intent.ResourceType && receipt.ResourceID == nil && receipt.IntentHash == hash
}

func validateChangeRecord(row *changeRow, encoded string) error {
	if row.Action != "rename" && row.Action != "delete" || !ValidPath(row.SourcePath) || row.Action == "rename" && (!ValidPath(row.DestinationPath) || PathsOverlap(row.SourcePath, row.DestinationPath) || !validVersion(row.DestinationVersion)) || row.Action == "delete" && (row.DestinationPath != "" || row.DestinationVersion != "") || !validVersion(row.SnapshotVersion) || !validVersion(row.ReferencesVersion) || row.Phase != "reserved" && row.Phase != "staged" && row.Phase != "published" && row.Phase != "terminal" || row.Phase == "published" && row.Action != "rename" || row.Phase == "terminal" && row.Outcome != UpdateApplied && row.Outcome != UpdateNotApplied || row.Phase != "terminal" && row.Outcome != "" {
		return operations.ErrCorrupt
	}
	if encoded == "" {
		if row.Phase == "staged" || row.Phase == "published" || row.Phase == "terminal" && row.Outcome == UpdateApplied {
			return operations.ErrCorrupt
		}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewBufferString(encoded))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&row.Record) != nil || decoder.Decode(new(any)) != io.EOF || row.Record.Action != row.Action || row.Record.SourcePath != row.SourcePath || row.Record.DestinationPath != row.DestinationPath || !validTemporary(row.Record.Temporary) || !validVersion(row.Record.SnapshotVersion) || !validVersion(row.Record.SourceIdentity) || !validVersion(row.Record.SourceParentIdentity) || !validVersion(row.Record.StageIdentity) || row.Action == "rename" && !validVersion(row.Record.DestinationParentIdentity) || row.Action == "delete" && row.Record.DestinationParentIdentity != "" {
		return operations.ErrCorrupt
	}
	canonical, _ := json.Marshal(row.Record)
	if string(canonical) != encoded {
		return operations.ErrCorrupt
	}
	return nil
}

func loadChangeRow(ctx context.Context, query createQuerier, principal, id string) (changeRow, error) {
	var row changeRow
	var encoded string
	err := query.QueryRowContext(ctx, `SELECT operation_id,principal,action,source_path,destination_path,snapshot_version,destination_version,references_version,manual_reviewed,phase,record_json,outcome
FROM script_changes WHERE operation_id=? AND principal=?`, id, principal).Scan(&row.OperationID, &row.Principal, &row.Action, &row.SourcePath, &row.DestinationPath, &row.SnapshotVersion, &row.DestinationVersion, &row.ReferencesVersion, &row.ManualReviewed, &row.Phase, &encoded, &row.Outcome)
	if err != nil {
		return changeRow{}, err
	}
	if err := validateChangeRecord(&row, encoded); err != nil {
		return changeRow{}, err
	}
	return row, nil
}

func (s *Service) changeRoots(record changeRecord) (*os.Root, *os.Root, *os.Root, error) {
	source, err := s.importParent(record.SourcePath, false)
	if err != nil {
		return nil, nil, nil, err
	}
	stage, err := privateUpdateRoot(source, false)
	if err != nil {
		source.Close()
		return nil, nil, nil, err
	}
	sourceID, err := rootIdentity(source)
	stageID, stageErr := rootIdentity(stage)
	if err != nil || stageErr != nil || sourceID != record.SourceParentIdentity || stageID != record.StageIdentity {
		source.Close()
		stage.Close()
		return nil, nil, nil, errors.Join(ErrUpdateUnknown, err, stageErr, directoryIdentityMismatch("source parent", sourceID, record.SourceParentIdentity), directoryIdentityMismatch("stage", stageID, record.StageIdentity))
	}
	if record.Action == "delete" {
		return source, stage, nil, nil
	}
	destination, err := s.importParent(record.DestinationPath, false)
	if err != nil {
		source.Close()
		stage.Close()
		return nil, nil, nil, err
	}
	destinationID, err := rootIdentity(destination)
	if err != nil || destinationID != record.DestinationParentIdentity {
		source.Close()
		stage.Close()
		destination.Close()
		return nil, nil, nil, errors.Join(ErrUpdateUnknown, err, directoryIdentityMismatch("destination parent", destinationID, record.DestinationParentIdentity))
	}
	return source, stage, destination, nil
}

func (s *Service) prepareChange(ctx context.Context, request ChangeRequest) (changeRecord, error) {
	if _, err := s.InspectChange(ctx, request.SourcePath); err != nil {
		return changeRecord{}, err
	}
	source, err := s.importParent(request.SourcePath, false)
	if err != nil {
		return changeRecord{}, err
	}
	defer source.Close()
	stage, err := privateUpdateRoot(source, true)
	if err != nil {
		return changeRecord{}, err
	}
	defer stage.Close()
	sourceID, err := rootIdentity(source)
	if err != nil {
		return changeRecord{}, err
	}
	stageID, err := rootIdentity(stage)
	if err != nil {
		return changeRecord{}, err
	}
	info, err := s.scripts.Lstat(request.SourcePath)
	if err != nil {
		return changeRecord{}, err
	}
	sourceIdentity := ""
	if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		root, openErr := s.scripts.OpenRoot(request.SourcePath)
		if openErr != nil {
			return changeRecord{}, openErr
		}
		sourceIdentity, err = rootIdentity(root)
		closeErr := root.Close()
		err = errors.Join(err, closeErr)
	} else if info.Mode().IsRegular() {
		file, openErr := openRead(s.scripts, request.SourcePath)
		if openErr != nil {
			return changeRecord{}, openErr
		}
		sourceIdentity, err = fileIdentity(file, info)
		err = errors.Join(err, singleLink(file, info), file.Close())
	} else {
		return changeRecord{}, ErrUnsafe
	}
	if err != nil {
		return changeRecord{}, err
	}
	record := changeRecord{Action: request.Action, SourcePath: request.SourcePath, DestinationPath: request.DestinationPath, SnapshotVersion: request.SnapshotVersion, SourceIdentity: sourceIdentity, SourceParentIdentity: sourceID, StageIdentity: stageID}
	record.Temporary, err = newTemporary()
	if err != nil {
		return changeRecord{}, err
	}
	if request.Action == "rename" {
		if _, err := s.InspectDestination(ctx, request.DestinationPath); err != nil {
			return changeRecord{}, err
		}
		destination, err := s.importParent(request.DestinationPath, false)
		if err != nil {
			return changeRecord{}, err
		}
		record.DestinationParentIdentity, err = rootIdentity(destination)
		closeErr := destination.Close()
		if err != nil || closeErr != nil {
			return changeRecord{}, errors.Join(err, closeErr)
		}
	}
	return record, nil
}

func (s *Service) stagedChangeSnapshot(ctx context.Context, record changeRecord) (snapshot ChangeSnapshot, resultErr error) {
	source, stage, destination, err := s.changeRoots(record)
	if err != nil {
		return ChangeSnapshot{}, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, source.Close(), stage.Close())
		if destination != nil {
			resultErr = errors.Join(resultErr, destination.Close())
		}
	}()

	snapshot, resultErr = s.inspectChangeRoot(ctx, stage, record.Temporary, record.SourcePath, false)
	if resultErr != nil {
		return ChangeSnapshot{}, resultErr
	}
	sourceID, sourceErr := rootIdentity(source)
	stageID, stageErr := rootIdentity(stage)
	if sourceErr != nil || stageErr != nil || sourceID != record.SourceParentIdentity || stageID != record.StageIdentity {
		return ChangeSnapshot{}, errors.Join(ErrStale, sourceErr, stageErr, directoryIdentityMismatch("source parent", sourceID, record.SourceParentIdentity), directoryIdentityMismatch("stage", stageID, record.StageIdentity))
	}
	return snapshot, nil
}

func (s *Service) stageAndVerifyChange(ctx context.Context, record changeRecord, expected ChangeSnapshot) error {
	source, stage, destination, err := s.changeRoots(record)
	if err != nil {
		return err
	}
	defer source.Close()
	defer stage.Close()
	if destination != nil {
		defer destination.Close()
		if _, err := s.InspectDestination(ctx, record.DestinationPath); err != nil {
			return err
		}
	}
	current, err := s.InspectChange(ctx, record.SourcePath)
	if err != nil || !sameChangeContent(expected, current) || current.identity != record.SourceIdentity {
		return errors.Join(ErrStale, err)
	}
	if err := stageChange(source, stage, record); err != nil {
		return err
	}
	moved, err := s.stagedChangeSnapshot(ctx, record)
	if err != nil || !sameChangeContent(expected, moved) {
		return errors.Join(ErrUpdateUnknown, err)
	}
	return nil
}

func (w *Writer) reserveChange(ctx context.Context, request ChangeRequest) (operations.Claim, changeRow, error) {
	row := changeRow{Principal: request.Principal, Action: request.Action, SourcePath: request.SourcePath, DestinationPath: request.DestinationPath, SnapshotVersion: request.SnapshotVersion, DestinationVersion: request.DestinationVersion, ReferencesVersion: request.ReferencesVersion, ManualReviewed: request.ManualReviewed, Phase: "reserved"}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Claim{}, row, err
	}
	defer tx.Rollback()
	claim, err := w.ops.ClaimTx(ctx, tx, operations.Request{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: request.Confirmation, Intent: changeIntent(request)})
	if err != nil {
		return operations.Claim{}, row, err
	}
	if !claim.Owner {
		return claim, row, tx.Commit()
	}
	paths := []string{row.SourcePath}
	if row.DestinationPath != "" {
		paths = append(paths, row.DestinationPath)
	}
	if err := w.pathCapacityManyTx(ctx, tx, paths); err != nil {
		return operations.Claim{}, row, err
	}
	row.OperationID = claim.Receipt.ID
	if _, err := tx.ExecContext(ctx, `INSERT INTO script_changes(operation_id,principal,action,source_path,destination_path,snapshot_version,destination_version,references_version,manual_reviewed,phase)
VALUES(?,?,?,?,?,?,?,?,?,'reserved')`, row.OperationID, row.Principal, row.Action, row.SourcePath, row.DestinationPath, row.SnapshotVersion, row.DestinationVersion, row.ReferencesVersion, row.ManualReviewed); err != nil {
		return operations.Claim{}, row, err
	}
	claim.Receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, claim.Receipt.Version, operations.Change{State: "running", Phase: "change_reserved"})
	if err != nil {
		return operations.Claim{}, row, err
	}
	return claim, row, tx.Commit()
}

func (w *Writer) saveChangeRecord(ctx context.Context, row changeRow, phase string) error {
	encoded, err := json.Marshal(row.Record)
	if err != nil {
		return err
	}
	if phase != "reserved" && phase != "staged" || validateChangeRecord(&row, string(encoded)) != nil {
		return operations.ErrCorrupt
	}
	return affected(w.database.DB.ExecContext(ctx, `UPDATE script_changes SET phase=?,record_json=?
WHERE operation_id=? AND principal=? AND source_path=? AND phase IN ('reserved','staged')`, phase, string(encoded), row.OperationID, row.Principal, row.SourcePath))
}

func changeResult(row changeRow, outcome string) []byte {
	value := ChangeResult{Action: row.Action, Path: row.SourcePath, Destination: row.DestinationPath, ReferencesVersion: row.ReferencesVersion, Outcome: outcome}
	if outcome == UpdateApplied {
		value.Version = row.Record.SnapshotVersion
	}
	encoded, _ := json.Marshal(value)
	return encoded
}

func (w *Writer) finishChange(ctx context.Context, row changeRow, receipt operations.Receipt, outcome, code string) (operations.Receipt, error) {
	if !row.matches(receipt) || outcome != UpdateApplied && outcome != UpdateNotApplied {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	state := "failed"
	if outcome == UpdateApplied {
		state, code = "succeeded", ""
	}
	change := operations.Change{State: state, Phase: "change_complete", Code: code, Result: changeResult(row, outcome)}
	if receipt.State == "unknown" {
		change.Phase = "reconcile"
	}
	encoded := ""
	if row.Record.Temporary != "" {
		value, _ := json.Marshal(row.Record)
		encoded = string(value)
	}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	if err := affected(tx.ExecContext(ctx, `UPDATE script_changes SET phase='terminal',outcome=?,record_json=?
WHERE operation_id=? AND principal=? AND source_path=? AND phase IN ('reserved','staged','published')`, outcome, string(encoded), row.OperationID, row.Principal, row.SourcePath)); err != nil {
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

// finishAndCleanupChange closes the durable operation before releasing its
// path claim. A failed preflight still owns the claim until this runs; leaving
// that terminal row behind would make the path permanently busy.
func (w *Writer) finishAndCleanupChange(ctx context.Context, row changeRow, receipt operations.Receipt, outcome, code string) (operations.Receipt, error) {
	receipt, err := w.finishChange(ctx, row, receipt, outcome, code)
	if err != nil {
		return w.unknownChange(ctx, row, err)
	}
	row.Phase, row.Outcome = "terminal", outcome
	return receipt, w.cleanupChange(ctx, row)
}

func (w *Writer) unknownChange(ctx context.Context, row changeRow, cause error) (operations.Receipt, error) {
	receipt, err := w.ops.Get(ctx, row.Principal, row.OperationID)
	if err == nil && (receipt.State == "running" || receipt.State == "accepted") {
		receipt, err = w.ops.Advance(ctx, row.Principal, receipt.ID, receipt.Version, operations.Change{State: "unknown", Phase: "change_unknown", Code: "script_change_unknown", Message: "Script change requires original evidence reconciliation"})
	}
	return receipt, errors.Join(ErrUpdateUnknown, cause, err)
}

func (w *Writer) cleanupChange(ctx context.Context, row changeRow) error {
	if row.Record.Temporary == "" {
		return affected(w.database.DB.ExecContext(ctx, `DELETE FROM script_changes WHERE operation_id=? AND principal=? AND phase='terminal' AND outcome=?`, row.OperationID, row.Principal, row.Outcome))
	}
	source, err := w.files.importParent(row.Record.SourcePath, false)
	if err != nil {
		return err
	}
	defer source.Close()
	sourceID, sourceErr := rootIdentity(source)
	if sourceErr != nil || sourceID != row.Record.SourceParentIdentity {
		return errors.Join(ErrUpdateUnknown, sourceErr, directoryIdentityMismatch("source parent", sourceID, row.Record.SourceParentIdentity))
	}
	stage, stageErr := privateUpdateRoot(source, false)
	if errors.Is(stageErr, os.ErrNotExist) {
		stage = nil
	} else if stageErr != nil {
		return stageErr
	}
	if stage != nil {
		stageID, err := rootIdentity(stage)
		if err != nil || stageID != row.Record.StageIdentity {
			stage.Close()
			return errors.Join(ErrUpdateUnknown, err, directoryIdentityMismatch("stage", stageID, row.Record.StageIdentity))
		}
		defer stage.Close()
	}
	var destination *os.Root
	if row.Action == "rename" {
		destination, err = w.files.importParent(row.Record.DestinationPath, false)
		if err != nil {
			return err
		}
		defer destination.Close()
		destinationID, err := rootIdentity(destination)
		if err != nil || destinationID != row.Record.DestinationParentIdentity {
			return errors.Join(ErrUpdateUnknown, err, directoryIdentityMismatch("destination parent", destinationID, row.Record.DestinationParentIdentity))
		}
	}
	if stage != nil {
		tempID, tempErr := pathIdentity(stage, row.Record.Temporary)
		if tempErr != nil && !errors.Is(tempErr, os.ErrNotExist) {
			return tempErr
		}
		if tempErr == nil {
			if tempID != row.Record.SourceIdentity || row.Action != "delete" || row.Outcome != UpdateApplied {
				return ErrUpdateUnknown
			}
			staged, err := w.files.stagedChangeSnapshot(ctx, row.Record)
			if err != nil || staged.Version != row.Record.SnapshotVersion {
				return errors.Join(ErrUpdateUnknown, err)
			}
			if err := stage.RemoveAll(row.Record.Temporary); err != nil {
				return err
			}
		}
	}
	if row.Outcome == UpdateApplied && row.Action == "rename" {
		id, err := pathIdentity(destination, path.Base(row.DestinationPath))
		if err != nil || id != row.Record.SourceIdentity {
			return errors.Join(ErrUpdateUnknown, err)
		}
	}
	if stage != nil {
		stage.Close()
		if err := source.Remove(updateDirectory); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if err := platform.SyncDirectory(source); err != nil {
		return err
	}
	if destination != nil {
		if err := platform.SyncDirectory(destination); err != nil {
			return err
		}
	}
	return affected(w.database.DB.ExecContext(ctx, `DELETE FROM script_changes WHERE operation_id=? AND principal=? AND phase='terminal' AND outcome=?`, row.OperationID, row.Principal, row.Outcome))
}

func pathIdentity(root *os.Root, name string) (string, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", ErrUnsafe
	}
	if info.IsDir() {
		child, err := root.OpenRoot(name)
		if err != nil {
			return "", err
		}
		defer child.Close()
		actual, err := child.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			return "", errors.Join(ErrStale, err)
		}
		return rootIdentity(child)
	}
	file, err := openRead(root, name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if err := singleLink(file, info); err != nil {
		return "", err
	}
	return fileIdentity(file, info)
}

func (w *Writer) Change(ctx context.Context, request ChangeRequest) (operations.Receipt, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || !w.ready {
		return operations.Receipt{}, ErrClosed
	}
	if w.changeCoordinator != nil {
		var receipt operations.Receipt
		err := w.changeCoordinator(func() error {
			var err error
			receipt, err = w.change(ctx, request)
			return err
		})
		return receipt, err
	}
	return w.change(ctx, request)
}

func (w *Writer) change(ctx context.Context, request ChangeRequest) (operations.Receipt, error) {
	if request.Action != "rename" && request.Action != "delete" || !ValidPath(request.SourcePath) || request.Action == "rename" && (!ValidPath(request.DestinationPath) || PathsOverlap(request.SourcePath, request.DestinationPath)) || request.Action == "delete" && request.DestinationPath != "" || !validVersion(request.SnapshotVersion) || !validVersion(request.ReferencesVersion) || request.Action == "rename" && !validVersion(request.DestinationVersion) {
		return operations.Receipt{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return operations.Receipt{}, err
	}
	claim, row, err := w.reserveChange(ctx, request)
	if err != nil || !claim.Owner {
		return claim.Receipt, err
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if w.referenceCheck == nil {
		return w.unknownChange(durable, row, operations.ErrUnsupported)
	}
	referenceVersion, referenced, reviewRequired, err := w.referenceCheck(ctx, request.SourcePath, request.DestinationPath)
	if err != nil {
		return w.unknownChange(durable, row, err)
	}
	if referenceVersion != request.ReferencesVersion {
		return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateNotApplied, "stale_references")
	}
	if referenced {
		return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateNotApplied, "referenced_path")
	}
	if reviewRequired && !request.ManualReviewed {
		return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateNotApplied, "manual_review_required")
	}
	snapshot, err := w.files.InspectChange(ctx, request.SourcePath)
	if err != nil || snapshot.Version != request.SnapshotVersion {
		return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateNotApplied, "stale_file")
	}
	if request.Action == "rename" {
		destinationVersion, destinationErr := w.files.InspectDestination(ctx, request.DestinationPath)
		if destinationErr != nil || destinationVersion != request.DestinationVersion {
			return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateNotApplied, "stale_destination")
		}
	}
	row.Record, err = w.files.prepareChange(ctx, request)
	if err != nil {
		code := "script_change_failed"
		if errors.Is(err, ErrStale) {
			code = "stale_file"
		} else if errors.Is(err, ErrTargetExists) {
			code = "target_exists"
		}
		return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateNotApplied, code)
	}
	if err := w.saveChangeRecord(durable, row, "reserved"); err != nil {
		return w.unknownChange(durable, row, err)
	}
	if err := w.files.stageAndVerifyChange(ctx, row.Record, snapshot); err != nil {
		// A failed stage may have moved the target before evidence was saved.
		return w.unknownChange(durable, row, err)
	}
	row.Phase = "staged"
	if err := w.saveChangeRecord(durable, row, "staged"); err != nil {
		return w.unknownChange(durable, row, err)
	}
	if request.Action == "rename" {
		source, stage, destination, err := w.files.changeRoots(row.Record)
		if err != nil {
			return w.unknownChange(durable, row, err)
		}
		publishErr := publishChange(stage, destination, row.Record)
		closeErr := errors.Join(source.Close(), stage.Close(), destination.Close())
		if publishErr != nil || closeErr != nil {
			return w.unknownChange(durable, row, errors.Join(publishErr, closeErr))
		}
		row.Phase = "published"
		if err := affected(w.database.DB.ExecContext(durable, `UPDATE script_changes SET phase='published' WHERE operation_id=? AND principal=? AND phase='staged'`, row.OperationID, row.Principal)); err != nil {
			return w.unknownChange(durable, row, err)
		}
		moved, err := w.files.InspectChange(ctx, request.DestinationPath)
		if err != nil || !sameChangeContent(snapshot, moved) {
			return w.unknownChange(durable, row, errors.Join(ErrUpdateUnknown, err))
		}
	}
	return w.finishAndCleanupChange(durable, row, claim.Receipt, UpdateApplied, "")
}

func (w *Writer) registerChangePreview() error {
	return w.ops.RegisterPreview("scripts.change", func(_ context.Context, _ *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
		if len(request.Targets) != 0 || len(request.Revisions) != 0 || len(request.Versions) != 0 || operations.ValidateObject(request.Options) != nil {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		var input struct {
			Action             *string `json:"action"`
			Path               *string `json:"path"`
			Destination        *string `json:"destination"`
			SnapshotVersion    *string `json:"snapshot_version"`
			DestinationVersion *string `json:"destination_version"`
			ReferencesVersion  *string `json:"references_version"`
			ManualReviewed     *bool   `json:"manual_reviewed"`
		}
		decoder := json.NewDecoder(bytes.NewReader(request.Options))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Action == nil || input.Path == nil || input.SnapshotVersion == nil || input.ReferencesVersion == nil || input.ManualReviewed == nil {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		change := ChangeRequest{Action: *input.Action, SourcePath: *input.Path, SnapshotVersion: *input.SnapshotVersion, ReferencesVersion: *input.ReferencesVersion, ManualReviewed: *input.ManualReviewed}
		if input.Destination != nil {
			change.DestinationPath = *input.Destination
		}
		if input.DestinationVersion != nil {
			change.DestinationVersion = *input.DestinationVersion
		}
		if change.Action != "rename" && change.Action != "delete" || !ValidPath(change.SourcePath) || change.Action == "rename" && (!ValidPath(change.DestinationPath) || PathsOverlap(change.SourcePath, change.DestinationPath) || !validVersion(change.DestinationVersion)) || change.Action == "delete" && (change.DestinationPath != "" || change.DestinationVersion != "") || !validVersion(change.SnapshotVersion) || !validVersion(change.ReferencesVersion) {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		intent := changeIntent(change)
		effects := map[string]any{"action": change.Action, "path": change.SourcePath, "snapshot_version": change.SnapshotVersion, "references_version": change.ReferencesVersion, "manual_reviewed": change.ManualReviewed, "evidence_checked": false}
		if change.Action == "rename" {
			effects["destination"], effects["destination_version"] = change.DestinationPath, change.DestinationVersion
		}
		return operations.PreviewDetails{Intent: intent, Items: []operations.PreviewItem{}, Effects: effects}, nil
	})
}

func (w *Writer) pendingChanges(ctx context.Context) ([]changeRow, error) {
	rows, err := w.database.DB.QueryContext(ctx, `SELECT operation_id,principal,action,source_path,destination_path,snapshot_version,destination_version,references_version,manual_reviewed,phase,record_json,outcome
FROM script_changes ORDER BY operation_id LIMIT ?`, MaxUpdates+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]changeRow, 0)
	for rows.Next() {
		var row changeRow
		var encoded string
		if err := rows.Scan(&row.OperationID, &row.Principal, &row.Action, &row.SourcePath, &row.DestinationPath, &row.SnapshotVersion, &row.DestinationVersion, &row.ReferencesVersion, &row.ManualReviewed, &row.Phase, &encoded, &row.Outcome); err != nil {
			return nil, err
		}
		if err := validateChangeRecord(&row, encoded); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (w *Writer) recoverChanges(ctx context.Context) error {
	rows, err := w.pendingChanges(ctx)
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
			if !changeMatchesResult(row, receipt) {
				return operations.ErrCorrupt
			}
			if err := w.cleanupChange(ctx, row); err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				return err
			}
			continue
		}
		if receipt.State != "running" && receipt.State != "unknown" {
			return operations.ErrCorrupt
		}
		outcome, verifyErr := w.inspectChangeOutcome(ctx, row)
		if verifyErr != nil {
			_, _ = w.unknownChange(ctx, row, verifyErr)
			continue
		}
		if _, err := w.finishChange(ctx, row, receipt, outcome, "interrupted_change"); err != nil {
			return err
		}
		row.Phase, row.Outcome = "terminal", outcome
		if err := w.cleanupChange(ctx, row); err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
	}
	return nil
}

func (w *Writer) inspectChangeOutcome(ctx context.Context, row changeRow) (string, error) {
	if row.Phase == "reserved" && row.Record.Temporary == "" {
		return UpdateNotApplied, nil
	}
	_, sourceErr := pathIdentity(w.files.scripts, row.SourcePath)
	tempID := ""
	var tempErr error
	if row.Record.Temporary != "" {
		parent, err := w.files.importParent(row.SourcePath, false)
		if err != nil {
			return "", err
		}
		stage, stageErr := privateUpdateRoot(parent, false)
		parent.Close()
		if stageErr == nil {
			tempID, tempErr = pathIdentity(stage, row.Record.Temporary)
			stage.Close()
		} else {
			tempErr = stageErr
		}
	}
	destinationID, destinationErr := "", error(nil)
	if row.Action == "rename" {
		destinationID, destinationErr = pathIdentity(w.files.scripts, row.DestinationPath)
	}
	if tempErr != nil && !errors.Is(tempErr, os.ErrNotExist) || sourceErr != nil && !errors.Is(sourceErr, os.ErrNotExist) || destinationErr != nil && !errors.Is(destinationErr, os.ErrNotExist) {
		return "", errors.Join(ErrUpdateUnknown, tempErr, sourceErr, destinationErr)
	}
	if errors.Is(sourceErr, os.ErrNotExist) && errors.Is(tempErr, os.ErrNotExist) && row.Action == "rename" && destinationID == row.Record.SourceIdentity {
		return UpdateApplied, nil
	}
	if tempErr == nil && tempID == row.Record.SourceIdentity {
		if sourceErr == nil || row.Phase == "published" {
			return "", ErrUpdateUnknown
		}
		source, stage, destination, err := w.files.changeRoots(row.Record)
		if err != nil {
			return "", err
		}
		if row.Action == "rename" {
			if err := w.files.InspectDestinationAbsence(ctx, row.DestinationPath); err != nil {
				source.Close()
				stage.Close()
				destination.Close()
				return "", err
			}
		}
		err = restoreChange(stage, source, row.Record)
		closeErr := errors.Join(source.Close(), stage.Close())
		if destination != nil {
			closeErr = errors.Join(closeErr, destination.Close())
		}
		if err != nil || closeErr != nil {
			return "", errors.Join(ErrUpdateUnknown, err, closeErr)
		}
		return UpdateNotApplied, nil
	}
	if sourceErr == nil && tempErr != nil && errors.Is(tempErr, os.ErrNotExist) && (row.Action == "delete" || errors.Is(destinationErr, os.ErrNotExist)) {
		return UpdateNotApplied, nil
	}
	return "", ErrUpdateUnknown
}

func (s *Service) InspectDestinationAbsence(ctx context.Context, name string) error {
	_, err := s.InspectDestination(ctx, name)
	return err
}

func changeMatchesResult(row changeRow, receipt operations.Receipt) bool {
	if receipt.State != "succeeded" && receipt.State != "failed" || (receipt.State == "succeeded") != (row.Outcome == UpdateApplied) {
		return false
	}
	if bytes.Equal(receipt.Result, changeResult(row, row.Outcome)) {
		return true
	}
	// Schema33 receipts created before references_version was added are
	// immutable. Accept their original shape so pending cleanup can recover.
	return bytes.Equal(receipt.Result, legacyChangeResult(row, row.Outcome))
}

func legacyChangeResult(row changeRow, outcome string) []byte {
	value := struct {
		Action      string `json:"action"`
		Path        string `json:"path"`
		Destination string `json:"destination,omitempty"`
		Outcome     string `json:"outcome"`
		Version     string `json:"version,omitempty"`
	}{Action: row.Action, Path: row.SourcePath, Destination: row.DestinationPath, Outcome: outcome}
	if outcome == UpdateApplied {
		value.Version = row.Record.SnapshotVersion
	}
	encoded, _ := json.Marshal(value)
	return encoded
}

func (w *Writer) verifyChange(ctx context.Context, row changeRow, original operations.Receipt) (operations.Receipt, error) {
	if row.Phase == "terminal" {
		return original, w.cleanupChange(ctx, row)
	}
	if original.State != "running" && original.State != "unknown" {
		return original, operations.ErrCorrupt
	}
	outcome, err := w.inspectChangeOutcome(ctx, row)
	if err != nil {
		return w.unknownChange(ctx, row, err)
	}
	receipt, err := w.finishChange(ctx, row, original, outcome, "verified_change")
	if err != nil {
		return w.unknownChange(ctx, row, err)
	}
	row.Phase, row.Outcome = "terminal", outcome
	return receipt, w.cleanupChange(ctx, row)
}
