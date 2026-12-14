//go:build linux || android

package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

func fileWriter(t *testing.T) (*Writer, *Service, *store.Store, string) {
	t.Helper()
	s, root := fileTest(t)
	db, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := NewWriter(db, operations.New(db), s)
	t.Cleanup(func() { w.Close() })
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	return w, s, db, root
}

func fileWriteRequest(t *testing.T, s *Service, root, key string) WriteRequest {
	t.Helper()
	putFile(t, root, "content", []byte("original"))
	original, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	return WriteRequest{Principal: "admin", RequestID: key, Key: key, Path: "content", Content: "replacement", ExpectedVersion: original.Version}
}

func scriptCreateRequest(t *testing.T, w *Writer, path, content, key string) CreateFileRequest {
	t.Helper()
	hash := createHash(content)
	options, _ := json.Marshal(map[string]any{"path": path, "content_sha256": hash, "size": len(content)})
	preview, err := w.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "scripts.create", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	return CreateFileRequest{Principal: "admin", RequestID: key, Key: key, Confirmation: preview.ConfirmationToken, Path: path, Content: content}
}

func scriptDirectoryCreateRequest(t *testing.T, w *Writer, name, key string) DirectoryCreateRequest {
	t.Helper()
	options, _ := json.Marshal(map[string]any{"path": name})
	preview, err := w.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "scripts.directory.create", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	return DirectoryCreateRequest{Principal: "admin", RequestID: key, Key: key, Confirmation: preview.ConfirmationToken, Path: name}
}

func scriptChangeRequest(t *testing.T, w *Writer, s *Service, action, source, destination, key string) ChangeRequest {
	t.Helper()
	snapshot, err := s.InspectChange(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	refs := strings.Repeat("a", 64)
	request := ChangeRequest{Principal: "admin", RequestID: key, Key: key, Action: action, SourcePath: source, SnapshotVersion: snapshot.Version, ReferencesVersion: refs, ManualReviewed: true}
	if action == "rename" {
		request.DestinationPath = destination
		request.DestinationVersion, err = s.InspectDestination(t.Context(), destination)
		if err != nil {
			t.Fatal(err)
		}
	}
	options, _ := json.Marshal(map[string]any{"action": action, "path": source, "destination": destination, "snapshot_version": request.SnapshotVersion, "destination_version": request.DestinationVersion, "references_version": refs, "manual_reviewed": true})
	preview, err := w.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "scripts.change", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	request.Confirmation = preview.ConfirmationToken
	return request
}

func TestScriptChangeRenameDeleteAndPathReservation(t *testing.T) {
	w, files, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	const refs = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	w.SetChangeReferenceInspector(func(context.Context, string, string) (string, bool, bool, error) {
		return refs, false, false, nil
	})
	putFile(t, root, "referenced.py", []byte("print('referenced')\n"))
	referenced := scriptChangeRequest(t, w, files, "delete", "referenced.py", "", strings.Repeat("0", 32))
	w.SetChangeReferenceInspector(func(context.Context, string, string) (string, bool, bool, error) {
		return refs, true, false, nil
	})
	failed, err := w.Change(t.Context(), referenced)
	if err != nil || failed.State != "failed" || failed.Code != "referenced_path" {
		t.Fatal("referenced change did not fail cleanly", failed, err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("failed preflight retained path claim", count)
	}
	w.SetChangeReferenceInspector(func(context.Context, string, string) (string, bool, bool, error) {
		return refs, false, false, nil
	})
	putFile(t, root, "stale.py", []byte("print('stale')\n"))
	staleDestination := scriptChangeRequest(t, w, files, "rename", "stale.py", "occupied.py", strings.Repeat("3", 32))
	putFile(t, root, "occupied.py", []byte("external\n"))
	failed, err = w.Change(t.Context(), staleDestination)
	if err != nil || failed.State != "failed" || failed.Code != "stale_destination" {
		t.Fatal("stale destination did not fail cleanly", failed, err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("stale destination retained path claim", count)
	}
	putFile(t, root, "old.py", []byte("print('old')\n"))
	rename := scriptChangeRequest(t, w, files, "rename", "old.py", "new.py", strings.Repeat("1", 32))
	receipt, err := w.Change(t.Context(), rename)
	if err != nil || receipt.State != "succeeded" {
		var phase, record, outcome string
		_ = db.DB.QueryRow("SELECT phase,record_json,outcome FROM script_changes WHERE operation_id=?", receipt.ID).Scan(&phase, &record, &outcome)
		t.Fatal("rename did not publish", receipt, err, phase, record, outcome)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "old.py")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rename retained source", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts", "new.py")); err != nil || string(data) != "print('old')\n" {
		t.Fatal("rename lost content", err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("rename retained terminal path claim", count)
	}
	remove := scriptChangeRequest(t, w, files, "delete", "new.py", "", strings.Repeat("2", 32))
	deleted, err := w.Change(t.Context(), remove)
	if err != nil || deleted.State != "succeeded" {
		t.Fatal("delete did not publish", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "new.py")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("delete retained source", err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("delete retained terminal path claim", count)
	}
}

func TestScriptChangeRecoveryRestoresUnpublishedStage(t *testing.T) {
	w, service, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	const refs = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	w.SetChangeReferenceInspector(func(context.Context, string, string) (string, bool, bool, error) {
		return refs, false, false, nil
	})
	putFile(t, root, "interrupted.py", []byte("original\n"))
	request := scriptChangeRequest(t, w, service, "rename", "interrupted.py", "published.py", strings.Repeat("4", 32))
	snapshot, err := service.InspectChange(t.Context(), request.SourcePath)
	if err != nil {
		t.Fatal(err)
	}
	claim, row, err := w.reserveChange(t.Context(), request)
	if err != nil || !claim.Owner {
		t.Fatal("could not reserve interruption fixture", claim, err)
	}
	row.Record, err = service.prepareChange(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.saveChangeRecord(t.Context(), row, "reserved"); err != nil {
		t.Fatal(err)
	}
	if err := service.stageAndVerifyChange(t.Context(), row.Record, snapshot); err != nil {
		t.Fatal(err)
	}
	row.Phase = "staged"
	if err := w.saveChangeRecord(t.Context(), row, "staged"); err != nil {
		t.Fatal(err)
	}
	if err := w.ops.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	original, err := w.ops.ByRequest(t.Context(), request.Principal, request.RequestID)
	if err != nil || original.ID != claim.Receipt.ID || original.State != "failed" || original.Code != "interrupted_change" {
		t.Fatal("unpublished stage did not recover as not applied", original, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts", request.SourcePath)); err != nil || string(data) != "original\n" {
		t.Fatal("recovery did not restore the source", string(data), err)
	}
	if _, err := os.Lstat(filepath.Join(root, "scripts", request.DestinationPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recovery published an uncommitted rename", err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("recovered path claim was not released", count)
	}
	replay, err := w.Change(t.Context(), request)
	if err != nil || replay.ID != original.ID || replay.Version != original.Version || replay.State != "failed" {
		t.Fatal("replay changed the recovered original result", replay, err)
	}
}

func TestScriptChangeExplicitVerifyRecoversPublishedUnknown(t *testing.T) {
	w, service, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	const refs = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	w.SetChangeReferenceInspector(func(context.Context, string, string) (string, bool, bool, error) {
		return refs, false, false, nil
	})
	putFile(t, root, "before.py", []byte("preserve me\n"))
	request := scriptChangeRequest(t, w, service, "rename", "before.py", "after.py", strings.Repeat("5", 32))
	if _, err := db.DB.Exec(`CREATE TRIGGER reject_change_success BEFORE UPDATE ON operations
WHEN NEW.kind='scripts.change' AND NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	unknown, err := w.Change(t.Context(), request)
	if !errors.Is(err, ErrUpdateUnknown) || unknown.State != "unknown" {
		t.Fatal("failed terminal commit did not preserve unknown", unknown, err)
	}
	row, err := loadChangeRow(t.Context(), db.DB, request.Principal, unknown.ID)
	if err != nil || row.Phase != "published" {
		t.Fatal("published evidence was not retained", row, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts", request.DestinationPath)); err != nil || string(data) != "preserve me\n" {
		t.Fatal("published source was lost", string(data), err)
	}
	replay, err := w.Change(t.Context(), request)
	if err != nil || replay.ID != unknown.ID || replay.Version != unknown.Version || replay.State != "unknown" {
		t.Fatal("unknown replay attempted to change the filesystem", replay, err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_change_success"); err != nil {
		t.Fatal(err)
	}
	auditRequest := operations.Request{Principal: request.Principal, RequestID: strings.Repeat("6", 32), Key: strings.Repeat("6", 32)}
	audit, err := w.Reconcile(t.Context(), auditRequest, unknown.ID, unknown.Version, "verify")
	var result ReconcileResult
	if err != nil || audit.State != "succeeded" || json.Unmarshal(audit.Result, &result) != nil || result.Operation.State != "succeeded" || result.CleanupPending {
		t.Fatal("explicit verification did not classify published evidence", audit, result, err)
	}
	original, err := w.ops.ByRequest(t.Context(), request.Principal, request.RequestID)
	if err != nil || original.ID != unknown.ID || original.State != "succeeded" || original.Version != result.Operation.Version || !bytes.Equal(original.Result, result.Operation.Result) {
		t.Fatal("verification did not preserve the original terminal receipt", original, result.Operation, err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("verified path claim was not released", count)
	}
	replay, err = w.Change(t.Context(), request)
	if err != nil || replay.ID != original.ID || replay.Version != original.Version || !bytes.Equal(replay.Result, original.Result) {
		t.Fatal("verified replay changed the original result", replay, err)
	}
}

func TestScriptChangeRecoveryCleansLegacyTerminalReceipt(t *testing.T) {
	w, service, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	const refs = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	w.SetChangeReferenceInspector(func(context.Context, string, string) (string, bool, bool, error) {
		return refs, false, false, nil
	})
	putFile(t, root, "legacy.py", []byte("legacy result\n"))
	request := scriptChangeRequest(t, w, service, "rename", "legacy.py", "legacy-new.py", strings.Repeat("7", 32))
	if _, err := db.DB.Exec("CREATE TRIGGER retain_change_ledger BEFORE DELETE ON script_changes BEGIN SELECT RAISE(ABORT,'synthetic cleanup failure'); END"); err != nil {
		t.Fatal(err)
	}
	receipt, err := w.Change(t.Context(), request)
	if err == nil || receipt.State != "succeeded" {
		t.Fatal("cleanup failure did not retain terminal success", receipt, err)
	}
	row, err := loadChangeRow(t.Context(), db.DB, request.Principal, receipt.ID)
	if err != nil || row.Phase != "terminal" || row.Outcome != UpdateApplied {
		t.Fatal("terminal cleanup evidence was not retained", row, err)
	}
	legacyResult := struct {
		Action      string `json:"action"`
		Path        string `json:"path"`
		Destination string `json:"destination,omitempty"`
		Outcome     string `json:"outcome"`
		Version     string `json:"version,omitempty"`
	}{Action: row.Action, Path: row.SourcePath, Destination: row.DestinationPath, Outcome: row.Outcome, Version: row.Record.SnapshotVersion}
	legacyJSON, err := json.Marshal(legacyResult)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("UPDATE operations SET result_json=? WHERE id=?", string(legacyJSON), receipt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER retain_change_ledger"); err != nil {
		t.Fatal(err)
	}
	if err := w.ops.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal("legacy terminal result prevented startup recovery", err)
	}
	original, err := w.ops.ByRequest(t.Context(), request.Principal, request.RequestID)
	if err != nil || original.State != "succeeded" || original.Version != receipt.Version || !bytes.Equal(original.Result, legacyJSON) {
		t.Fatal("legacy receipt was rewritten during cleanup recovery", original, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts", request.DestinationPath)); err != nil || string(data) != "legacy result\n" {
		t.Fatal("legacy recovery changed the published target", string(data), err)
	}
	if count := changeLedgerCount(t, db); count != 0 {
		t.Fatal("legacy terminal reservation was not released", count)
	}
	replay, err := w.Change(t.Context(), request)
	if err != nil || replay.ID != original.ID || replay.Version != original.Version || !bytes.Equal(replay.Result, original.Result) {
		t.Fatal("legacy receipt replay changed historical result", replay, err)
	}
}

func changeLedgerCount(t *testing.T, db *store.Store) int {
	t.Helper()
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM script_changes").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestScriptDirectoryCreateReceiptAndPublishedRecovery(t *testing.T) {
	w, files, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	request := scriptDirectoryCreateRequest(t, w, "created", strings.Repeat("7", 32))
	receipt, err := w.CreateDirectory(t.Context(), request)
	if err != nil || receipt.State != "succeeded" || receipt.Kind != "scripts.directory.create" {
		row, rowErr := loadDirectoryRow(t.Context(), db.DB, "admin", receipt.ID)
		state, stateErr := files.inspectDirectory(t.Context(), row.Record)
		t.Fatal("directory create did not finish", receipt, err, row, rowErr, state, stateErr)
	}
	info, err := os.Stat(filepath.Join(root, "scripts", request.Path))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("created directory is missing or has unsafe mode", info, err)
	}
	replay, err := w.CreateDirectory(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || replay.Version != receipt.Version {
		t.Fatal("replay changed the original directory result", replay, err)
	}
	conflict := scriptDirectoryCreateRequest(t, w, request.Path, strings.Repeat("8", 32))
	failed, err := w.CreateDirectory(t.Context(), conflict)
	if err != nil || failed.State != "failed" || failed.Code != "target_exists" {
		t.Fatal("existing directory was not rejected", failed, err)
	}

	interrupted := scriptDirectoryCreateRequest(t, w, "interrupted", strings.Repeat("9", 32))
	claim, row, err := w.reserveDirectoryCreate(t.Context(), interrupted)
	if err != nil || !claim.Owner {
		t.Fatal("could not reserve recovery fixture", claim, err)
	}
	record, err := files.reserveDirectory(t.Context(), interrupted.Path)
	if err != nil {
		t.Fatal(err)
	}
	row.Record = record
	if err := w.saveDirectoryRecord(t.Context(), row, "reserved"); err != nil {
		t.Fatal(err)
	}
	row.Record, err = files.prepareDirectory(t.Context(), record)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.saveDirectoryRecord(t.Context(), row, "staged"); err != nil {
		t.Fatal(err)
	}
	if err := files.publishDirectory(t.Context(), row.Record); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	recoveredWriter := NewWriter(db, operations.New(db), reopened)
	if err := recoveredWriter.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { recoveredWriter.Close(); reopened.Close() })
	original, err := recoveredWriter.ops.Get(t.Context(), "admin", claim.Receipt.ID)
	if err != nil || original.State != "succeeded" {
		t.Fatal("restart did not reconcile the published directory", original, err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", interrupted.Path)); err != nil {
		t.Fatal("recovery removed the published directory", err)
	}
	var occupied int
	if err := db.DB.QueryRow("SELECT count(*) FROM script_directories").Scan(&occupied); err != nil || occupied != 0 {
		t.Fatal("terminal directory operation retained its path claim", occupied, err)
	}
}

func TestScriptCreateCommitsOriginalFileWithoutReplacingTargets(t *testing.T) {
	w, _, _, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	request := scriptCreateRequest(t, w, "created/first.py", "print('first')\n", strings.Repeat("1", 32))
	if err := os.Mkdir(filepath.Join(root, "scripts", "created"), 0700); err != nil {
		t.Fatal(err)
	}
	receipt, err := w.CreateFile(t.Context(), request)
	if err != nil || receipt.State != "succeeded" || receipt.Kind != "scripts.create" {
		t.Fatal(receipt, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts", request.Path)); err != nil || string(data) != request.Content {
		t.Fatal("created file content mismatch", err)
	}
	var result CreateFileResult
	if json.Unmarshal(receipt.Result, &result) != nil || result.Path != request.Path || result.Outcome != UpdateApplied || !validVersion(result.Version) {
		t.Fatal("create receipt does not bind the published file", result)
	}
	if err := os.Remove(filepath.Join(root, "scripts", request.Path)); err != nil {
		t.Fatal(err)
	}
	replayed, err := w.CreateFile(t.Context(), request)
	if err != nil || replayed.ID != receipt.ID || replayed.Version != receipt.Version {
		t.Fatal("replay recreated or rewrote the original result", replayed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", request.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replay recreated a removed target", err)
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", request.Path), []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	request = scriptCreateRequest(t, w, "created/first.py", "replacement", strings.Repeat("2", 32))
	conflict, err := w.CreateFile(t.Context(), request)
	if err != nil || conflict.State != "failed" || conflict.Code != "target_exists" {
		t.Fatal("existing target was not rejected with an original failure", conflict, err)
	}
	var active int
	if err := w.database.DB.QueryRow("SELECT count(*) FROM script_creates").Scan(&active); err != nil || active != 0 {
		t.Fatal("terminal create retained a path reservation", active, err)
	}
}

func TestScriptCreatePreparedEvidenceNeverPublishesAfterRestart(t *testing.T) {
	w, s, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	request := scriptCreateRequest(t, w, "created.py", "from staged evidence\n", strings.Repeat("3", 32))
	claim, row, err := w.reserveCreate(t.Context(), request)
	if err != nil || !claim.Owner {
		t.Fatal("create intent was not claimed", err)
	}
	item := ImportFile{Path: row.Path, Version: row.ContentSHA256, ContentSHA256: row.ContentSHA256, Size: row.Size, Mode: 0600}
	record, err := s.reserveCreate(item)
	if err != nil {
		t.Fatal(err)
	}
	row.Record, row.Phase = record, "reserved"
	if err := w.saveCreateRecord(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	record, err = s.prepareCreate(t.Context(), record, request.Content, func(record ImportRecord, phase string) error {
		row.Record, row.Phase = record, phase
		return w.saveCreateRecord(t.Context(), row)
	})
	if err != nil {
		t.Fatal(err)
	}
	row.Record, row.Phase = record, "prepared"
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
	receipt, err := ops.ByRequest(t.Context(), request.Principal, request.RequestID)
	if err != nil || receipt.ID != claim.Receipt.ID || receipt.State != "failed" {
		t.Fatal("unpublished creation did not recover to its original failure", receipt, err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", request.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recovery published a staging file", err)
	}
	replay, err := w.CreateFile(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || replay.Version != receipt.Version {
		t.Fatal("recovery replay changed original result", replay, err)
	}
}

func TestScriptCreatePublicationRollbackAndForeignEvidenceRequireExplicitVerify(t *testing.T) {
	w, s, db, root := fileWriter(t)
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	request := scriptCreateRequest(t, w, "durable.py", "original creation\n", strings.Repeat("4", 32))
	if _, err := db.DB.Exec(`CREATE TRIGGER reject_create_success BEFORE UPDATE ON operations
WHEN NEW.kind='scripts.create' AND NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic commit failure'); END`); err != nil {
		t.Fatal(err)
	}
	receipt, err := w.CreateFile(t.Context(), request)
	if !errors.Is(err, ErrUpdateUnknown) || receipt.State != "unknown" {
		t.Fatal("publication without the terminal transaction was not retained", receipt, err)
	}
	row, err := loadCreateRow(t.Context(), db.DB, request.Principal, receipt.ID)
	if err != nil || row.Phase != "prepared" {
		t.Fatal("terminal transaction did not roll back the ledger", row, err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_create_success"); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(root, "scripts", updateDirectory, row.Record.Temporary)
	if err := os.WriteFile(stage, []byte("foreign evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	auditRequest := operations.Request{Principal: request.Principal, RequestID: strings.Repeat("5", 32), Key: strings.Repeat("5", 32)}
	audit, err := w.Reconcile(t.Context(), auditRequest, receipt.ID, receipt.Version, "verify")
	var result ReconcileResult
	if err != nil || audit.State != "failed" || audit.Code != "file_create_unknown" || json.Unmarshal(audit.Result, &result) != nil || result.Operation.State != "unknown" || !result.CleanupPending {
		t.Fatal("foreign evidence was treated as original publication", audit, result, err)
	}
	if data, err := os.ReadFile(stage); err != nil || string(data) != "foreign evidence" {
		t.Fatal("verification removed unowned staging", err)
	}
	blocked := request
	blocked.RequestID, blocked.Key, blocked.Confirmation = strings.Repeat("6", 32), strings.Repeat("6", 32), ""
	if value, err := w.CreateFile(t.Context(), blocked); !errors.Is(err, ErrBusy) || value.ID != "" {
		t.Fatal("new create bypassed the original path reservation", value, err)
	}
	snapshot, err := s.Inspect(t.Context(), request.Path, "")
	if err != nil {
		t.Fatal(err)
	}
	write := WriteRequest{Principal: "admin", RequestID: strings.Repeat("7", 32), Key: strings.Repeat("7", 32), Path: request.Path, Content: "overwrite", ExpectedVersion: snapshot.Version}
	if value, err := w.Write(t.Context(), write); !errors.Is(err, ErrBusy) || value.ID != "" {
		t.Fatal("text update bypassed a create reservation", value, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_requests WHERE request_id IN (?,?)", blocked.RequestID, write.RequestID).Scan(&count); err != nil || count != 0 {
		t.Fatal("capacity rejection left a claimed request", count, err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	auditRequest.RequestID, auditRequest.Key = strings.Repeat("8", 32), strings.Repeat("8", 32)
	audit, err = w.Reconcile(t.Context(), auditRequest, receipt.ID, result.Operation.Version, "verify")
	if err != nil || audit.State != "succeeded" || json.Unmarshal(audit.Result, &result) != nil || result.Operation.State != "succeeded" || result.CleanupPending {
		t.Fatal("owned publication did not recover through explicit verification", audit, result, err)
	}
	var created CreateFileResult
	if json.Unmarshal(result.Operation.Result, &created) != nil || created.Version != snapshot.Version {
		t.Fatal("create version is not the actual bound file version", created)
	}
	replay, err := w.CreateFile(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || replay.Version != result.Operation.Version {
		t.Fatal("verified creation replayed the publication", replay, err)
	}
	if err := db.DB.QueryRow("SELECT count(*) FROM script_creates").Scan(&count); err != nil || count != 0 {
		t.Fatal("verified create reservation was not released", count, err)
	}
	if _, err := w.Reconcile(t.Context(), operations.Request{Principal: "other", RequestID: strings.Repeat("9", 32), Key: strings.Repeat("9", 32)}, receipt.ID, replay.Version, "verify"); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("another principal could inspect the create", err)
	}
}

func TestFileWriterPersistsOriginalResultAndNeverReplaysContent(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	receipt, err := w.Write(t.Context(), request)
	if err != nil || receipt.State != "succeeded" {
		t.Fatal(receipt, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != request.Content {
		t.Fatal("actual content not published", err)
	}
	var result WriteResult
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Outcome != UpdateApplied || result.BeforeVersion != request.ExpectedVersion || !validVersion(result.AfterVersion) {
		t.Fatal(result, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM file_updates").Scan(&count); err != nil || count != 0 {
		t.Fatal("cleaned update retained path occupancy", count, err)
	}
	if strings.Contains(string(receipt.Result), request.Content) || strings.Contains(string(receipt.Result), ".tmp") {
		t.Fatal("private content/evidence leaked into receipt")
	}
	if err := os.Remove(filepath.Join(root, "scripts/content")); err != nil {
		t.Fatal(err)
	}
	replay, err := w.Write(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || string(replay.Result) != string(receipt.Result) || replay.Version != receipt.Version {
		t.Fatal("replay reads or writes current file", replay, err)
	}
	request.RequestID = strings.Repeat("b", 32)
	alias, err := w.Write(t.Context(), request)
	if err != nil || alias.ID != receipt.ID {
		t.Fatal("same-key alias re-executed", err)
	}
	request.Content = "different"
	if _, err := w.Write(t.Context(), request); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("different content reused key", err)
	}
}

func TestFileWriterReservationAndExchangeRecoveryUseOriginalOperation(t *testing.T) {
	for _, phase := range []string{"reserved-empty", "reserved-file", "prepared", "exchanged", "terminal"} {
		t.Run(phase, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			request := fileWriteRequest(t, s, root, strings.Repeat("c", 32))
			claim, row, err := w.reserve(t.Context(), request)
			if err != nil || !claim.Owner {
				t.Fatal(err)
			}
			var u *Update
			if phase != "reserved-empty" {
				u, err = s.PrepareReservedUpdate(t.Context(), row.Path, request.Content, row.ExpectedVersion, row.Temporary)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { u.Close() })
			}
			if phase == "prepared" || phase == "exchanged" || phase == "terminal" {
				row.Record = u.Record()
				claim.Receipt, err = w.prepared(t.Context(), row, claim.Receipt)
				if err != nil {
					t.Fatal(err)
				}
				row.Phase = "prepared"
			}
			if phase == "exchanged" || phase == "terminal" {
				if err := platform.ExchangeDirectories(u.parent, "content", filepath.Join(updateDirectory, row.Temporary)); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "terminal" {
				claim.Receipt, err = w.finish(t.Context(), row, claim.Receipt, UpdateApplied, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			if u != nil {
				u.Close()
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
			receipt, err := ops.ByRequest(t.Context(), request.Principal, request.RequestID)
			wantState, wantContent := "failed", "original"
			if phase == "exchanged" || phase == "terminal" {
				wantState, wantContent = "succeeded", request.Content
			}
			if err != nil || receipt.State != wantState || receipt.ID != claim.Receipt.ID {
				t.Fatal("original restart result drift", receipt, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != wantContent {
				t.Fatal("recovery republished or rolled back", err)
			}
			replay, err := w.Write(t.Context(), request)
			if err != nil || replay.ID != receipt.ID || replay.Version != receipt.Version {
				t.Fatal("recovery replay drift", err)
			}
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal("repeated recovery failed", err)
			}
			request.Key, request.RequestID = strings.Repeat("d", 32), strings.Repeat("d", 32)
			if phase == "reserved-file" {
				if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
					t.Fatal("unproven staging did not block new key", err)
				}
				if _, err := os.Lstat(filepath.Join(root, "scripts", updateDirectory, row.Temporary)); err != nil {
					t.Fatal("unproven reservation evidence removed", err)
				}
			}
		})
	}
}

func TestFileWriterOriginalVersionFailureAndCancelledRequestDoNotWrite(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("e", 32))
	request.ExpectedVersion = strings.Repeat("a", 64)
	receipt, err := w.Write(t.Context(), request)
	if err != nil || receipt.State != "failed" || receipt.Code != "stale_file" {
		t.Fatal("stale version lacks original failure receipt", receipt, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
		t.Fatal("stale update overwrote original", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request.Key, request.RequestID = strings.Repeat("f", 32), strings.Repeat("f", 32)
	if _, err := w.Write(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled request claimed", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 1 {
		t.Fatal("cancelled request persisted operation", count, err)
	}
}

func TestFileWriterTransactionFailuresKeepEvidenceAndOriginalReceipts(t *testing.T) {
	for _, fault := range []string{"prepared", "terminal", "event", "cleanup"} {
		t.Run(fault, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
			trigger := "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='" + fault + "' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			if fault == "event" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE INSERT ON operation_events WHEN NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic event failure'); END"
			} else if fault == "cleanup" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE DELETE ON file_updates BEGIN SELECT RAISE(ABORT,'synthetic cleanup failure'); END"
			}
			if _, err := db.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			receipt, err := w.Write(t.Context(), request)
			if !errors.Is(err, ErrUpdateUnknown) || receipt.ID == "" {
				t.Fatal("fault lost original operation", receipt, err)
			}
			wantState, wantContent, wantRows := "succeeded", "replacement", 0
			if fault == "prepared" {
				wantState, wantContent, wantRows = "failed", "original", 1
			}
			if fault == "cleanup" && receipt.State != "succeeded" || fault != "cleanup" && receipt.State != "unknown" {
				t.Fatal("fault fabricated known result", receipt.State)
			}
			if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
				t.Fatal(err)
			}
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			original, err := operations.New(db).ByRequest(t.Context(), request.Principal, request.RequestID)
			if err != nil || original.ID != receipt.ID || original.State != wantState {
				t.Fatal("fault recovery drift", original, err)
			}
			if fault == "cleanup" && (original.Version != receipt.Version || string(original.Result) != string(receipt.Result)) {
				t.Fatal("cleanup rewrote committed outcome")
			}
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM file_updates").Scan(&count); err != nil || count != wantRows {
				t.Fatal("wrong retained occupancy", count, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != wantContent {
				t.Fatal("recovery changed unexpected content", err)
			}
			replay, err := w.Write(t.Context(), request)
			if err != nil || replay.ID != receipt.ID || replay.Version != original.Version {
				t.Fatal("faulted request was re-executed", replay, err)
			}
		})
	}
}

func TestFileWriterPersistentCapacityAndUnknownPathsAreBounded(t *testing.T) {
	w, s, db, root := fileWriter(t)
	for i := range MaxUpdates {
		request := fileWriteRequest(t, s, root, fmt.Sprintf("%032x", i+1))
		request.Path = fmt.Sprintf("file-%d", i)
		putFile(t, root, request.Path, []byte("original"))
		original, err := s.Read(t.Context(), request.Path, "")
		if err != nil {
			t.Fatal(err)
		}
		request.ExpectedVersion = original.Version
		if claim, _, err := w.reserve(t.Context(), request); err != nil || !claim.Owner {
			t.Fatal("capacity fixture failed", err)
		}
	}
	request := fileWriteRequest(t, s, root, strings.Repeat("f", 32))
	if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
		t.Fatal("persistent capacity bypassed", err)
	}
	if _, err := s.Read(t.Context(), "content", ""); err != nil {
		t.Fatal("pending writes monopolized readers", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != MaxUpdates {
		t.Fatal("capacity rejection committed extra receipt", count, err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if receipt, err := w.Write(t.Context(), request); err != nil || receipt.State != "succeeded" {
		t.Fatal("empty reservations did not release capacity", receipt, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrClosed) {
		t.Fatal("closed writer accepted replay", err)
	}
}

func TestHierarchicalWriterClaimsShareCapacityAndRollback(t *testing.T) {
	for _, journal := range []string{"update", "create"} {
		t.Run(journal, func(t *testing.T) {
			w, service, db, _ := fileWriter(t)
			if journal == "update" {
				claim, _, err := w.reserve(t.Context(), WriteRequest{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("1", 32), Path: "jobs/entry", Content: "new", ExpectedVersion: strings.Repeat("a", 64)})
				if err != nil || !claim.Owner {
					t.Fatal(claim, err)
				}
			} else {
				claim, _, err := w.reserveCreate(t.Context(), CreateFileRequest{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("1", 32), Path: "jobs/entry", Content: "new"})
				if err != nil || !claim.Owner {
					t.Fatal(claim, err)
				}
			}
			for i, name := range []string{"jobs", "jobs/entry/sub", "jobs/entry"} {
				key := fmt.Sprintf("%032x", i+2)
				if _, _, err := w.reserveCreate(t.Context(), CreateFileRequest{Principal: "other", RequestID: key, Key: key, Path: name}); !errors.Is(err, ErrBusy) {
					t.Fatal("create bypassed occupied component", name, err)
				}
				if _, _, err := w.reserve(t.Context(), WriteRequest{Principal: "other", RequestID: key, Key: key, Path: name, Content: "new", ExpectedVersion: strings.Repeat("a", 64)}); !errors.Is(err, ErrBusy) {
					t.Fatal("update bypassed occupied component", name, err)
				}
			}
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 1 {
				t.Fatal("rejected claims persisted receipts", count, err)
			}
			for i, name := range []string{"jobs/entry-other", "jobs-other/entry"} {
				key := fmt.Sprintf("%032x", i+8)
				if _, _, err := w.reserveCreate(t.Context(), CreateFileRequest{Principal: "admin", RequestID: key, Key: key, Path: name}); err != nil {
					t.Fatal("literal prefix was treated as ancestor", name, err)
				}
			}
			end, err := service.beginUpdate(t.Context(), "jobs")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.beginUpdate(t.Context(), "jobs/nested/file"); !errors.Is(err, ErrBusy) {
				t.Fatal("in-memory child bypassed parent", err)
			}
			end()
			end, err = service.beginUpdate(t.Context(), "jobs/nested/file")
			if err != nil {
				t.Fatal(err)
			}
			defer end()
			if _, err := service.beginUpdate(t.Context(), "jobs"); !errors.Is(err, ErrBusy) {
				t.Fatal("in-memory parent bypassed child", err)
			}
		})
	}
}

func TestFileWriterRecoveryRejectsCorruptIntentAndRetainsUnknownEvidence(t *testing.T) {
	for _, tamper := range []string{"intent", "record", "file"} {
		t.Run(tamper, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
			claim, row, err := w.reserve(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			u, err := s.PrepareReservedUpdate(t.Context(), row.Path, request.Content, row.ExpectedVersion, row.Temporary)
			if err != nil {
				t.Fatal(err)
			}
			row.Record = u.Record()
			if _, err := w.prepared(t.Context(), row, claim.Receipt); err != nil {
				t.Fatal(err)
			}
			u.Close()
			if tamper == "intent" {
				_, err = db.DB.Exec("UPDATE file_updates SET path='different'")
			} else if tamper == "record" {
				row.Record.ContentSHA256 = strings.Repeat("b", 64)
				encoded, _ := json.Marshal(row.Record)
				_, err = db.DB.Exec("UPDATE file_updates SET record_json=?", string(encoded))
			} else {
				err = os.WriteFile(filepath.Join(root, "scripts", updateDirectory, row.Temporary), []byte("tampered"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = w.Recover(t.Context())
			if tamper != "file" && !errors.Is(err, operations.ErrCorrupt) || tamper == "file" && err != nil {
				t.Fatal("corrupt/unknown evidence misclassified", err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
				t.Fatal("corrupt recovery touched original", err)
			}
			if _, err := os.Lstat(filepath.Join(root, "scripts", updateDirectory, row.Temporary)); err != nil {
				t.Fatal("corrupt evidence deleted", err)
			}
			if tamper == "file" {
				receipt, err := operations.New(db).ByRequest(t.Context(), request.Principal, request.RequestID)
				if err != nil || receipt.State != "unknown" {
					t.Fatal("tamper did not retain original unknown", receipt, err)
				}
				request.Key, request.RequestID = strings.Repeat("b", 32), strings.Repeat("b", 32)
				if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
					t.Fatal("tamper released unresolved path", err)
				}
			}
		})
	}
}

func TestFileWriterConcurrentSameKeyAndPostExchangeCancellation(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	start := make(chan struct{})
	var wait sync.WaitGroup
	var receipts [2]operations.Receipt
	var failures [2]error
	for i := range 2 {
		wait.Go(func() { <-start; receipts[i], failures[i] = w.Write(t.Context(), request) })
	}
	close(start)
	wait.Wait()
	if failures[0] != nil || failures[1] != nil || receipts[0].ID == "" || receipts[0].ID != receipts[1].ID {
		t.Fatal("concurrent original key diverged", receipts, failures)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 1 {
		t.Fatal("same key claimed twice", count, err)
	}
	request = fileWriteRequest(t, s, root, strings.Repeat("b", 32))
	file := filepath.Join(root, "scripts/content")
	original, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := cancelAfterExchange{t.Context(), file, original}
	receipt, err := w.Write(ctx, request)
	if !errors.Is(err, ErrUpdateUnknown) || !errors.Is(err, context.Canceled) || receipt.State != "unknown" {
		t.Fatal("lost publication response lacks durable unknown", receipt, err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	replay, err := w.Write(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || replay.State != "succeeded" {
		t.Fatal("cancelled publication was replayed or lost", replay, err)
	}
}

func TestFileWriterLongPortablePathIsBoundWithoutResourceIDTruncation(t *testing.T) {
	w, s, _, root := fileWriter(t)
	name := strings.Repeat("n/", 110) + "content"
	putFile(t, root, name, []byte("original"))
	original, err := s.Read(t.Context(), name, "")
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("c", 32)
	receipt, err := w.Write(t.Context(), WriteRequest{Principal: "admin", RequestID: key, Key: key, Path: name, Content: "replacement", ExpectedVersion: original.Version})
	if err != nil || receipt.State != "succeeded" || receipt.ResourceID != nil {
		t.Fatal("long path violated operation resource limit", receipt, err)
	}
	var result WriteResult
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Path != name {
		t.Fatal("receipt truncated path", result, err)
	}
}
