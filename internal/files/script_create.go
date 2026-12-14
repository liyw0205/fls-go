package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
)

var ErrTargetExists = errors.New("script target already exists")

type CreateFileRequest struct {
	Principal, RequestID, Key, Confirmation string
	Path, Content                           string
}

type CreateFileResult struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	Version string `json:"version,omitempty"`
}

type createRow struct {
	OperationID, Principal, Path, ContentSHA256 string
	Size                                        int64
	Phase, Outcome                              string
	Record                                      ImportRecord
}

func (row createRow) matches(receipt operations.Receipt) bool {
	intent := createIntent(row.Path, row.ContentSHA256, row.Size)
	hash, err := operations.Digest(row.Principal, intent)
	return err == nil && receipt.ID == row.OperationID && receipt.Kind == intent.Kind && receipt.ResourceType == intent.ResourceType && receipt.ResourceID == nil && receipt.IntentHash == hash
}

type createQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func validateCreateRow(row *createRow, record string) error {
	if !ValidPath(row.Path) || !validVersion(row.ContentSHA256) || row.Size < 0 || row.Size > MaxContent || row.Phase != "reserved" && row.Phase != "staging" && row.Phase != "prepared" && row.Phase != "terminal" || row.Phase == "terminal" && row.Outcome != UpdateApplied && row.Outcome != UpdateNotApplied || row.Phase != "terminal" && row.Outcome != "" {
		return operations.ErrCorrupt
	}
	if record != "" {
		decoder := json.NewDecoder(bytes.NewBufferString(record))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&row.Record) != nil || decoder.Decode(new(any)) != io.EOF || !validImportFile(row.Record.ImportFile) || row.Record.Path != row.Path || row.Record.Version != row.ContentSHA256 || row.Record.ContentSHA256 != row.ContentSHA256 || row.Record.Size != row.Size || row.Record.Mode != 0600 {
			return operations.ErrCorrupt
		}
		canonical, _ := json.Marshal(row.Record)
		if string(canonical) != record {
			return operations.ErrCorrupt
		}
	} else if row.Phase == "staging" || row.Phase == "prepared" || row.Phase == "terminal" && row.Outcome == UpdateApplied {
		return operations.ErrCorrupt
	}
	if row.Record.Temporary != "" && (!validTemporary(row.Record.Temporary) || !validVersion(row.Record.ParentIdentity) || !validVersion(row.Record.StageIdentity)) || (row.Phase == "staging" || row.Phase == "prepared" || row.Phase == "terminal" && row.Outcome == UpdateApplied) && !validVersion(row.Record.Identity) || row.Phase == "reserved" && row.Record.Identity != "" {
		return operations.ErrCorrupt
	}
	return nil
}

func loadCreateRow(ctx context.Context, query createQuerier, principal, id string) (createRow, error) {
	var row createRow
	var record string
	err := query.QueryRowContext(ctx, `SELECT operation_id,principal,path,content_sha256,size,phase,record_json,outcome
FROM script_creates WHERE operation_id=? AND principal=?`, id, principal).Scan(&row.OperationID, &row.Principal, &row.Path, &row.ContentSHA256, &row.Size, &row.Phase, &record, &row.Outcome)
	if err != nil {
		return createRow{}, err
	}
	if err := validateCreateRow(&row, record); err != nil {
		return createRow{}, err
	}
	return row, nil
}

func createHash(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])
}

func createIntent(name, hash string, size int64) operations.Intent {
	options, _ := json.Marshal(struct {
		Path          string `json:"path"`
		ContentSHA256 string `json:"content_sha256"`
		Size          int64  `json:"size"`
	}{name, hash, size})
	return operations.Intent{Kind: "scripts.create", ResourceType: "file", Options: options}
}

func (w *Writer) CreateFile(ctx context.Context, request CreateFileRequest) (operations.Receipt, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || !w.ready {
		return operations.Receipt{}, ErrClosed
	}
	if !ValidPath(request.Path) || len(request.Content) > MaxContent || !textContent(request.Content) {
		if len(request.Content) > MaxContent {
			return operations.Receipt{}, ErrTooLarge
		}
		return operations.Receipt{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return operations.Receipt{}, err
	}
	claim, row, err := w.reserveCreate(ctx, request)
	if err != nil || !claim.Owner {
		return claim.Receipt, err
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	item := ImportFile{Path: row.Path, Version: row.ContentSHA256, ContentSHA256: row.ContentSHA256, Size: row.Size, Mode: 0600}
	disposition, err := w.files.ImportDisposition(ctx, item)
	if err == nil && disposition != "new" {
		err = ErrTargetExists
	}
	if err != nil {
		receipt, finishErr := w.finishCreate(durable, row, claim.Receipt, UpdateNotApplied, createCode(err), "")
		if finishErr != nil {
			return w.unknownCreate(durable, row, finishErr)
		}
		return receipt, nil
	}
	record, err := w.files.reserveCreate(item)
	if err == nil {
		row.Record = record
		row.Phase = "reserved"
		err = w.saveCreateRecord(durable, row)
	}
	if err != nil {
		receipt, finishErr := w.finishCreate(durable, row, claim.Receipt, UpdateNotApplied, createCode(err), "")
		if finishErr != nil {
			return w.unknownCreate(durable, row, finishErr)
		}
		return receipt, nil
	}
	record, err = w.files.prepareCreate(ctx, record, request.Content, func(record ImportRecord, phase string) error {
		if err := w.saveCreateRecord(durable, createRow{OperationID: row.OperationID, Principal: row.Principal, Path: row.Path, ContentSHA256: row.ContentSHA256, Size: row.Size, Phase: phase, Record: record}); err != nil {
			return err
		}
		row.Record, row.Phase = record, phase
		return nil
	})
	row.Record = record
	if err != nil {
		receipt, finishErr := w.finishCreate(durable, row, claim.Receipt, UpdateNotApplied, createCode(err), "")
		if finishErr != nil {
			return w.unknownCreate(durable, row, finishErr)
		}
		return receipt, nil
	}
	row.Record, row.Phase = record, "prepared"
	outcome, err := w.files.PublishCreate(ctx, record)
	if err != nil {
		return w.unknownCreate(durable, row, err)
	}
	if outcome == UpdateApplied {
		if err := w.files.SyncImport(ctx, record); err != nil {
			return w.unknownCreate(durable, row, err)
		}
	}
	if outcome != UpdateApplied {
		code := createCode(ErrTargetExists)
		if outcome != "conflict" {
			code = "file_create_not_applied"
		}
		receipt, finishErr := w.finishCreate(durable, row, claim.Receipt, UpdateNotApplied, code, "")
		if finishErr != nil {
			return w.unknownCreate(durable, row, finishErr)
		}
		return receipt, nil
	}
	version, err := w.createdVersion(ctx, row.Record)
	if err != nil {
		return w.unknownCreate(durable, row, err)
	}
	receipt, err := w.finishCreate(durable, row, claim.Receipt, UpdateApplied, "", version)
	if err != nil {
		return w.unknownCreate(durable, row, err)
	}
	return receipt, nil
}

func (w *Writer) reserveCreate(ctx context.Context, request CreateFileRequest) (operations.Claim, createRow, error) {
	hash := createHash(request.Content)
	row := createRow{Principal: request.Principal, Path: request.Path, ContentSHA256: hash, Size: int64(len(request.Content)), Phase: "reserved"}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Claim{}, row, err
	}
	defer tx.Rollback()
	claim, err := w.ops.ClaimTx(ctx, tx, operations.Request{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: request.Confirmation, Intent: createIntent(row.Path, hash, row.Size)})
	if err != nil {
		return operations.Claim{}, row, err
	}
	if !claim.Owner {
		return claim, row, tx.Commit()
	}
	var count, occupied int
	if err := tx.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM file_updates)+(SELECT count(*) FROM script_creates),
(SELECT count(*) FROM file_updates WHERE path=?)+(SELECT count(*) FROM script_creates WHERE path=?)`, row.Path, row.Path).Scan(&count, &occupied); err != nil {
		return operations.Claim{}, row, err
	}
	if occupied != 0 || count >= MaxUpdates {
		return operations.Claim{}, row, ErrBusy
	}
	row.OperationID = claim.Receipt.ID
	if _, err := tx.ExecContext(ctx, `INSERT INTO script_creates(operation_id,principal,path,content_sha256,size,phase)
VALUES(?,?,?,?,?,'reserved')`, row.OperationID, row.Principal, row.Path, row.ContentSHA256, row.Size); err != nil {
		return operations.Claim{}, row, err
	}
	claim.Receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, row.OperationID, claim.Receipt.Version, operations.Change{State: "running", Phase: "file_create_reserved"})
	if err != nil {
		return operations.Claim{}, row, err
	}
	return claim, row, tx.Commit()
}

func (w *Writer) saveCreateRecord(ctx context.Context, row createRow) error {
	record, err := json.Marshal(row.Record)
	if err != nil {
		return err
	}
	return affected(w.database.DB.ExecContext(ctx, `UPDATE script_creates SET phase=?,record_json=?
WHERE operation_id=? AND principal=? AND path=? AND phase IN ('reserved','staging')`, row.Phase, string(record), row.OperationID, row.Principal, row.Path))
}

func createResult(row createRow, outcome, version string) []byte {
	value, _ := json.Marshal(CreateFileResult{Path: row.Path, Kind: "file", Outcome: outcome, Version: version})
	return value
}

func (w *Writer) finishCreate(ctx context.Context, row createRow, receipt operations.Receipt, outcome, code, version string) (operations.Receipt, error) {
	if !row.matches(receipt) || outcome != UpdateApplied && outcome != UpdateNotApplied || outcome == UpdateApplied && !validVersion(version) || outcome == UpdateNotApplied && version != "" {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	row.Outcome = outcome
	state := "failed"
	if outcome == UpdateApplied {
		state, code = "succeeded", ""
	}
	change := operations.Change{State: state, Phase: "file_create_complete", Code: code, Result: createResult(row, outcome, version)}
	if receipt.State == "unknown" {
		change.Phase = "reconcile"
	}
	recordJSON := ""
	if row.Record.Temporary != "" {
		encoded, _ := json.Marshal(row.Record)
		recordJSON = string(encoded)
	}
	tx, err := w.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer tx.Rollback()
	if err := affected(tx.ExecContext(ctx, `UPDATE script_creates SET phase='terminal',outcome=?,record_json=?
WHERE operation_id=? AND principal=? AND phase IN ('reserved','staging','prepared')`, outcome, recordJSON, row.OperationID, row.Principal)); err != nil {
		return operations.Receipt{}, err
	}
	if receipt.State == "unknown" {
		receipt, err = w.ops.ReconcileTx(ctx, tx, row.Principal, receipt.ID, receipt.Version, change)
	} else {
		receipt, err = w.ops.AdvanceTx(ctx, tx, row.Principal, receipt.ID, receipt.Version, change)
	}
	if err != nil {
		return operations.Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return operations.Receipt{}, err
	}
	if err := w.cleanupCreate(ctx, row); err != nil {
		return receipt, errors.Join(ErrUpdateUnknown, err)
	}
	return receipt, nil
}

func (w *Writer) cleanupCreate(ctx context.Context, row createRow) error {
	if row.Record.Temporary != "" {
		if err := w.files.discardStagedCreate(ctx, row.Record); err != nil {
			return err
		}
	}
	return affected(w.database.DB.ExecContext(ctx, `DELETE FROM script_creates
WHERE operation_id=? AND principal=? AND phase='terminal' AND outcome=?`, row.OperationID, row.Principal, row.Outcome))
}

func createCode(err error) string {
	switch {
	case errors.Is(err, ErrTargetExists):
		return "target_exists"
	case errors.Is(err, os.ErrNotExist):
		return "parent_not_found"
	case errors.Is(err, ErrUnsafe):
		return "unsafe_path"
	case errors.Is(err, ErrTooLarge):
		return "write_too_large"
	default:
		return "file_create_failed"
	}
}

func (w *Writer) unknownCreate(ctx context.Context, row createRow, cause error) (operations.Receipt, error) {
	receipt, err := w.ops.Get(ctx, row.Principal, row.OperationID)
	if err == nil && (receipt.State == "running" || receipt.State == "accepted") {
		receipt, err = w.ops.Advance(ctx, row.Principal, receipt.ID, receipt.Version, operations.Change{State: "unknown", Phase: "file_create_unknown", Code: "file_create_unknown", Message: "File creation requires original evidence reconciliation"})
	}
	return receipt, errors.Join(ErrUpdateUnknown, cause, err)
}

func (s *Service) reserveCreate(item ImportFile) (ImportRecord, error) {
	if !validImportFile(item) {
		return ImportRecord{}, ErrInvalid
	}
	parent, err := s.importParent(item.Path, false)
	if err != nil {
		return ImportRecord{}, err
	}
	defer parent.Close()
	stage, err := privateUpdateRoot(parent, true)
	if err != nil {
		return ImportRecord{}, err
	}
	defer stage.Close()
	parentID, err := rootIdentity(parent)
	if err != nil {
		return ImportRecord{}, err
	}
	stageID, err := rootIdentity(stage)
	if err != nil {
		return ImportRecord{}, err
	}
	temporary, err := newTemporary()
	return ImportRecord{ImportFile: item, Temporary: temporary, ParentIdentity: parentID, StageIdentity: stageID}, err
}

func (s *Service) prepareCreate(ctx context.Context, record ImportRecord, content string, save func(ImportRecord, string) error) (ImportRecord, error) {
	if !validImportFile(record.ImportFile) || !validTemporary(record.Temporary) || !validVersion(record.ParentIdentity) || !validVersion(record.StageIdentity) || record.Identity != "" || createHash(content) != record.ContentSHA256 || int64(len(content)) != record.Size {
		return record, ErrInvalid
	}
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return record, err
	}
	defer parent.Close()
	defer stage.Close()
	file, err := stage.OpenFile(record.Temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return record, err
	}
	info, err := file.Stat()
	if err == nil {
		record.Identity, err = fileIdentity(file, info)
	}
	if err == nil {
		err = save(record, "staging")
	}
	if err == nil {
		_, err = io.WriteString(file, content)
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		var id, hash string
		var size int64
		id, hash, size, err = importEvidence(ctx, stage, record.Temporary)
		if err == nil && (id != record.Identity || hash != record.ContentSHA256 || size != record.Size) {
			err = ErrUpdateUnknown
		}
	}
	if err == nil {
		err = platform.SyncDirectory(stage)
	}
	if err == nil {
		err = save(record, "prepared")
	}
	return record, err
}

func (s *Service) discardStagedCreate(ctx context.Context, record ImportRecord) error {
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return err
	}
	defer parent.Close()
	defer stage.Close()
	id, _, _, err := importEvidence(ctx, stage, record.Temporary)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || id != record.Identity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if err := stage.Remove(record.Temporary); err != nil {
		return err
	}
	return platform.SyncDirectory(stage)
}

func (w *Writer) createdVersion(ctx context.Context, record ImportRecord) (string, error) {
	end, err := w.files.begin(ctx)
	if err != nil {
		return "", err
	}
	defer end()
	file, before, err := w.files.open(record.Path, false)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info := before[len(before)-1].info
	hash := sha256.New()
	snapshot, err := readHandle(ctx, file, info, record.Path, MaxContent, hash)
	if err != nil {
		return "", err
	}
	id, err := fileIdentity(file, info)
	if err != nil || id != record.Identity || snapshot.Size != record.Size || hex.EncodeToString(hash.Sum(nil)) != record.ContentSHA256 || !importModeMatches(info, record.Mode) {
		return "", errors.Join(ErrUpdateUnknown, err)
	}
	if err := w.files.verify(before); err != nil {
		return "", err
	}
	return snapshot.Version, nil
}

func (w *Writer) verifyCreate(ctx context.Context, row createRow, receipt operations.Receipt) (operations.Receipt, error) {
	if !row.matches(receipt) {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	if row.Phase == "terminal" {
		if !createMatchesResult(row, receipt) {
			return operations.Receipt{}, operations.ErrCorrupt
		}
		return receipt, w.cleanupCreate(ctx, row)
	}
	if receipt.State != "running" && receipt.State != "unknown" {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	outcome, code, version := UpdateNotApplied, "interrupted_create", ""
	if row.Phase == "prepared" {
		var err error
		outcome, err = w.files.VerifyImport(ctx, row.Record)
		if err != nil {
			unknown, markErr := w.unknownCreate(ctx, row, err)
			return unknown, errors.Join(err, markErr)
		}
		if outcome == "conflict" {
			outcome, code = UpdateNotApplied, "target_exists"
		}
		if outcome == UpdateApplied {
			if err := w.files.SyncImport(ctx, row.Record); err != nil {
				unknown, markErr := w.unknownCreate(ctx, row, err)
				return unknown, errors.Join(err, markErr)
			}
		}
	} else if row.Phase != "reserved" && row.Phase != "staging" {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	if outcome == UpdateApplied {
		var err error
		version, err = w.createdVersion(ctx, row.Record)
		if err != nil {
			unknown, markErr := w.unknownCreate(ctx, row, err)
			return unknown, errors.Join(err, markErr)
		}
	}
	return w.finishCreate(ctx, row, receipt, outcome, code, version)
}

func (w *Writer) recoverCreates(ctx context.Context) error {
	rows, err := w.database.DB.QueryContext(ctx, `SELECT operation_id,principal,path,content_sha256,size,phase,record_json,outcome
FROM script_creates ORDER BY operation_id LIMIT ?`, MaxUpdates+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pending []createRow
	for rows.Next() {
		var row createRow
		var record string
		if err := rows.Scan(&row.OperationID, &row.Principal, &row.Path, &row.ContentSHA256, &row.Size, &row.Phase, &record, &row.Outcome); err != nil {
			return err
		}
		if err := validateCreateRow(&row, record); err != nil {
			return err
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(pending) > MaxUpdates {
		return operations.ErrCapacity
	}
	for _, row := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		receipt, err := w.ops.Get(ctx, row.Principal, row.OperationID)
		if err != nil || !row.matches(receipt) {
			return errors.Join(operations.ErrCorrupt, err)
		}
		if row.Phase == "terminal" {
			if !createMatchesResult(row, receipt) {
				return operations.ErrCorrupt
			}
			if err := w.cleanupCreate(ctx, row); err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				return err
			}
			continue
		}
		if receipt.State != "running" && receipt.State != "unknown" {
			return operations.ErrCorrupt
		}
		if _, err := w.verifyCreate(ctx, row, receipt); err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
	}
	return nil
}

func createMatchesResult(row createRow, receipt operations.Receipt) bool {
	var result CreateFileResult
	if json.Unmarshal(receipt.Result, &result) != nil || !bytes.Equal(receipt.Result, createResult(row, row.Outcome, result.Version)) {
		return false
	}
	return row.Outcome == UpdateNotApplied && receipt.State == "failed" && result.Version == "" || row.Outcome == UpdateApplied && receipt.State == "succeeded" && validVersion(result.Version)
}

func (w *Writer) registerCreatePreview() error {
	return w.ops.RegisterPreview("scripts.create", func(_ context.Context, _ *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
		if len(request.Targets) != 0 || len(request.Revisions) != 0 || len(request.Versions) != 0 || operations.ValidateObject(request.Options) != nil {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		var options struct {
			Path          *string `json:"path"`
			ContentSHA256 *string `json:"content_sha256"`
			Size          *int64  `json:"size"`
		}
		decoder := json.NewDecoder(bytes.NewReader(request.Options))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&options) != nil || decoder.Decode(new(any)) != io.EOF || options.Path == nil || options.ContentSHA256 == nil || options.Size == nil || !ValidPath(*options.Path) || !validVersion(*options.ContentSHA256) || *options.Size < 0 || *options.Size > MaxContent {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		return operations.PreviewDetails{Intent: createIntent(*options.Path, *options.ContentSHA256, *options.Size), Items: []operations.PreviewItem{}, Effects: map[string]any{"path": *options.Path, "content_sha256": *options.ContentSHA256, "size": *options.Size, "evidence_checked": false}}, nil
	})
}
