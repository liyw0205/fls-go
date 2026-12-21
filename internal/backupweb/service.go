package backupweb

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

const MaxUploadBytes = int64(64 << 20)

var ErrCapacity = errors.New("backup preview capacity occupied")
var ErrInvalid = errors.New("invalid backup restore request")

type Service struct {
	runtimeRoot string
	previewSlot chan struct{}
	ops         *operations.Service
	mu          sync.Mutex
	closing     bool
	wg          sync.WaitGroup
}

type Preview struct {
	FormatVersion int    `json:"format_version"`
	CreatedAt     string `json:"created_at"`
	SchemaVersion int    `json:"schema_version"`
	TotalBytes    int64  `json:"total_bytes"`
	EntryCount    int    `json:"entry_count"`
}

// New runs during startup under the instance lock, before serving requests.
func New(runtimeRoot string, receipts ...*operations.Service) (*Service, error) {
	if err := store.CleanupBusinessBackupPreviews(runtimeRoot); err != nil {
		return nil, err
	}
	service := &Service{runtimeRoot: runtimeRoot, previewSlot: make(chan struct{}, 1)}
	if len(receipts) == 1 {
		service.ops = receipts[0]
	}
	return service, nil
}

// Restore binds explicit archive identity before receiving bytes or publishing
// a root. Original-key replays never read the body or repeat filesystem effects.
func (s *Service) Restore(ctx context.Context, request operations.Request, digest string, source io.Reader) (operations.Receipt, error) {
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != 32 || strings.ToLower(digest) != digest || s.ops == nil {
		return operations.Receipt{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"archive_sha256": digest})
	request.Intent = operations.Intent{Kind: "backups.restore", ResourceType: "backup_restore", Options: options}
	claim, err := s.ops.Claim(ctx, request)
	if err != nil {
		return operations.Receipt{}, err
	}
	if !claim.Owner {
		return claim.Receipt, nil
	}
	current, err := s.ops.Advance(ctx, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "running", Phase: "restore"})
	if err != nil {
		return claim.Receipt, nil
	} // Durable claim exists: query it, never create a new key.
	name := "restore-" + current.ID
	backup, restoreErr := store.RestoreBusinessBackupUpload(ctx, s.runtimeRoot, source, MaxUploadBytes, digest, name)
	state, code, message := "succeeded", "", "Backup restored to an isolated root; not activated"
	if restoreErr != nil {
		state, code, message = "failed", "backup_restore_failed", "Restore validation failed before a known publication"
		if errors.Is(restoreErr, store.ErrBusinessBackupRestoreUnknown) || errors.Is(restoreErr, store.ErrBusinessBackupPublished) {
			state, code, message = "unknown", "backup_restore_unknown", "Inspect the isolated restore root before any further action"
		}
	}
	result := map[string]any{"restore_id": name, "activated": false}
	if state == "succeeded" {
		result["preview"] = Preview{FormatVersion: backup.FormatVersion, CreatedAt: backup.CreatedAt, SchemaVersion: backup.SchemaVersion, TotalBytes: backup.TotalBytes, EntryCount: len(backup.Entries)}
	}
	encoded, _ := json.Marshal(result)
	durable, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := s.ops.Advance(durable, request.Principal, current.ID, current.Version, operations.Change{State: state, Phase: "complete", Code: code, Message: message, ResourceID: &name, Result: encoded})
	if err != nil {
		return current, nil
	} // Caller must recover the original receipt after uncertainty.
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
		TotalBytes: backup.TotalBytes, EntryCount: len(backup.Entries)}, nil
}
