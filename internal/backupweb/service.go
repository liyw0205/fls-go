package backupweb

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

const MaxUploadBytes = int64(64 << 20)

var ErrCapacity = errors.New("backup preview capacity occupied")
var ErrInvalid = errors.New("invalid backup restore request")
var ErrRestorePending = errors.New("another restore is pending restart")

type Service struct {
	runtimeRoot string
	now         func() time.Time
	previewSlot chan struct{}
	ops         *operations.Service
	onRestart   func()
	mu          sync.Mutex
	closing     bool
	wg          sync.WaitGroup
	webdavMu    sync.Mutex
	webdav      *WebDAVService
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

type Preview struct {
	FormatVersion int      `json:"format_version"`
	CreatedAt     string   `json:"created_at"`
	SchemaVersion int      `json:"schema_version"`
	TotalBytes    int64    `json:"total_bytes"`
	EntryCount    int      `json:"entry_count"`
	Contents      []string `json:"contents"`
}

func previewOf(value store.BackupPreviewSummary) Preview {
	return Preview{FormatVersion: value.FormatVersion, CreatedAt: value.CreatedAt, SchemaVersion: value.SchemaVersion,
		TotalBytes: value.TotalBytes, EntryCount: value.EntryCount, Contents: value.Contents}
}

// New runs during startup under the instance lock, before serving requests.
func New(runtimeRoot string, receipts ...*operations.Service) (*Service, error) {
	return NewWithRestart(runtimeRoot, nil, receipts...)
}

// NewWithRestart attaches the restart trigger used after a restore is staged.
func NewWithRestart(runtimeRoot string, onRestart func(), receipts ...*operations.Service) (*Service, error) {
	if err := store.CleanupBusinessBackupPreviews(runtimeRoot); err != nil {
		return nil, err
	}
	service := &Service{runtimeRoot: runtimeRoot, now: time.Now, previewSlot: make(chan struct{}, 1), onRestart: onRestart}
	if len(receipts) == 1 {
		service.ops = receipts[0]
	}
	return service, nil
}

// FinalizeRestore completes a restore operation receipt after the restarted
// instance has opened (and automatically migrated) the restored database.
func FinalizeRestore(ctx context.Context, runtimeRoot string, ops *operations.Service, applied *store.AppliedBusinessRestore) error {
	if applied == nil {
		_ = store.ClearPendingBusinessRestore(runtimeRoot)
		return nil
	}
	pending := applied.Pending
	_ = store.ClearPendingBusinessRestore(runtimeRoot)
	_ = store.RemoveRestoreStage(runtimeRoot, pending.StageName)
	if ops == nil {
		return errors.New("operations service unavailable")
	}
	durable, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	intent := operations.Intent{
		Kind: "backups.restore", ResourceType: "backup_restore", ResourceID: pending.RestoreID,
		Options: restoreOptions(pending.RestoreID, pending.Contents),
	}
	result := map[string]any{"restore_id": pending.RestoreID, "activated": applied.ApplyErr == ""}
	change := operations.Change{Phase: "reconcile", ResourceID: &pending.RestoreID}
	if applied.ApplyErr != "" {
		result["preview"] = previewOf(*pending.PreviewSummary())
		encoded, _ := json.Marshal(result)
		change.State, change.Code, change.Message, change.Result = "failed", "backup_restore_failed", "Restore activation failed; previous data was kept", encoded
	} else {
		summary := pending.PreviewSummary()
		summary.Contents = pending.Contents
		result["preview"] = previewOf(*summary)
		encoded, _ := json.Marshal(result)
		change.State, change.Message, change.Result = "succeeded", "Backup restored and activated after restart", encoded
	}
	_, err := ops.CompleteRestore(durable, pending.Principal, pending.OperationID, pending.RequestID, "", intent, change)
	return err
}

func restoreOptions(restoreID string, contents []string) json.RawMessage {
	// Match the identity bound at claim time for archive restore requests:
	// callers verify operation intent by request/key or by stored receipt.
	encoded, _ := json.Marshal(map[string]any{"restore_id": restoreID, "contents": contents})
	return encoded
}

// Restore validates an uploaded archive into a staging root and schedules activation.
func (s *Service) Restore(ctx context.Context, request operations.Request, digest string, source io.Reader, contents ...string) (operations.Receipt, error) {
	return s.restore(ctx, request, digest, source, nil, contents...)
}

func (s *Service) restore(ctx context.Context, request operations.Request, digest string, source io.Reader, stored *os.File, contents ...string) (operations.Receipt, error) {
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != 32 || strings.ToLower(digest) != digest || s.ops == nil {
		return operations.Receipt{}, ErrInvalid
	}
	identity := map[string]any{"archive_sha256": digest}
	var selected []string
	if len(contents) > 0 || stored != nil {
		selected, err = store.BackupSelection(contents)
		if err != nil {
			return operations.Receipt{}, err
		}
		identity["contents"] = selected
	}
	options, _ := json.Marshal(identity)
	request.Intent = operations.Intent{Kind: "backups.restore", ResourceType: "backup_restore", Options: options}
	claim, err := s.ops.Claim(ctx, request)
	if err != nil {
		return operations.Receipt{}, err
	}
	if !claim.Owner {
		return claim.Receipt, nil
	}
	if pending, pendErr := store.LoadPendingBusinessRestore(ctx, s.runtimeRoot); pendErr != nil || pending != nil {
		_, _ = s.ops.Advance(context.Background(), request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "rejected", Phase: "complete", Code: "restore_in_progress", Message: "已有一次恢复在等待重启生效"})
		return operations.Receipt{}, ErrRestorePending
	}
	current, err := s.ops.Advance(ctx, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "running", Phase: "restore"})
	if err != nil {
		return claim.Receipt, nil
	}
	name := "restore-" + current.ID
	stageName := store.RestoreStageName(name)
	var backup store.BusinessBackup
	var restoreErr error
	if stored != nil {
		backup, restoreErr = store.StageStoredBackupArchive(ctx, s.runtimeRoot, stageName, stored, selected)
	} else {
		backup, restoreErr = store.StageBackupArchiveUpload(ctx, s.runtimeRoot, stageName, source, MaxUploadBytes, digest, selected)
	}
	state, code, message := "running", "restore_restart", "Backup staged and restarting to activate"
	if restoreErr != nil {
		_ = store.RemoveRestoreStage(s.runtimeRoot, stageName)
		state, code, message = "failed", "backup_restore_failed", "Restore validation failed; current service data was not changed"
		if errors.Is(restoreErr, store.ErrBusinessBackupRestoreUnknown) || errors.Is(restoreErr, store.ErrBusinessBackupPublished) {
			state, code, message = "unknown", "backup_restore_unknown", "Restore preparation interrupted; inspect operation evidence"
		}
	}
	resultMap := map[string]any{"restore_id": name, "activated": false}
	if state == "running" && restoreErr == nil {
		chosen := store.BackupContents(backup)
		if len(selected) > 0 {
			chosen = selected
		}
		resultMap["preview"] = Preview{FormatVersion: backup.FormatVersion, CreatedAt: backup.CreatedAt, SchemaVersion: backup.SchemaVersion,
			TotalBytes: backup.TotalBytes, EntryCount: len(backup.Entries), Contents: chosen}
		pending := store.PendingBusinessRestore{
			FormatVersion: store.PendingRestoreFormat, RestoreID: name, Principal: request.Principal,
			OperationID: current.ID, RequestID: request.RequestID, OperationVer: current.Version, StageName: stageName,
			Contents: chosen, SchemaVersion: backup.SchemaVersion, BackupCreated: backup.CreatedAt,
			PreviewFormat: backup.FormatVersion, PreviewBytes: backup.TotalBytes, PreviewCount: len(backup.Entries),
			RequestedAt: s.currentTime().UTC().Format(time.RFC3339Nano),
		}
		if err := store.WritePendingBusinessRestore(ctx, s.runtimeRoot, pending); err != nil {
			_ = store.RemoveRestoreStage(s.runtimeRoot, stageName)
			state, code, message = "failed", "backup_restore_failed", "Unable to persist pending restore marker"
			resultMap = map[string]any{"restore_id": name, "activated": false}
		}
	}
	encoded, _ := json.Marshal(resultMap)
	durable, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := s.ops.Advance(durable, request.Principal, current.ID, current.Version, operations.Change{State: state, Phase: "apply_restart", Code: code, Message: message, ResourceID: &name, Result: encoded})
	if err != nil {
		return current, nil
	}
	if state == "running" && restoreErr == nil && receipt.State == "running" && s.onRestart != nil {
		go func() {
			time.Sleep(300 * time.Millisecond)
			s.onRestart()
		}()
	}
	return receipt, nil
}

// Acquire covers the entire HTTP body read and archive verification. Requests
// are rejected rather than queued with an unbounded number of upload streams.
func (s *Service) Acquire() (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil, ErrCapacity
	}
	select {
	case s.previewSlot <- struct{}{}:
		s.wg.Add(1)
		return func() { <-s.previewSlot; s.wg.Done() }, nil
	default:
		return nil, ErrCapacity
	}
}

// Close joins all upload handlers before the app closes its database or releases
// instance.lock. HTTP is shut down/closed first to cancel blocked body readers.
func (s *Service) Close() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) PreviewUpload(ctx context.Context, source io.Reader, maxBytes int64) (Preview, error) {
	backup, err := store.PreviewBusinessBackupUpload(ctx, s.runtimeRoot, source, maxBytes)
	if err != nil {
		return Preview{}, err
	}
	return Preview{FormatVersion: backup.FormatVersion, CreatedAt: backup.CreatedAt, SchemaVersion: backup.SchemaVersion,
		TotalBytes: backup.TotalBytes, EntryCount: len(backup.Entries), Contents: store.BackupContents(backup)}, nil
}

// List returns the stored backups under the runtime backups directory.
func (s *Service) List(ctx context.Context) ([]store.BusinessBackupFile, error) {
	return store.ListStoredBusinessBackups(ctx, s.runtimeRoot)
}

// Create makes an online backup while the service is running.
func (s *Service) Create(ctx context.Context, contents []string) (store.BusinessBackupFile, error) {
	return store.CreateStoredBusinessBackup(ctx, s.runtimeRoot, contents)
}

// Delete removes one stored backup by validated name.
func (s *Service) Delete(ctx context.Context, name string) error {
	return store.DeleteStoredBusinessBackup(ctx, s.runtimeRoot, name)
}

// OpenDownload opens a stored archive for HTTP download.
func (s *Service) OpenDownload(name string) (*os.File, os.FileInfo, error) {
	return store.OpenStoredBusinessBackup(s.runtimeRoot, name)
}

// RestoreStored restores a stored backup, optionally selecting contents.
func (s *Service) RestoreStored(ctx context.Context, request operations.Request, name string, contents []string) (operations.Receipt, error) {
	file, _, err := store.OpenStoredBusinessBackup(s.runtimeRoot, name)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer file.Close()
	digest, err := store.StoredBusinessBackupDigest(ctx, file)
	if err != nil {
		return operations.Receipt{}, err
	}
	return s.restore(ctx, request, digest, nil, file, contents...)
}
