package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

type WriteRequest struct {
	Principal, RequestID, Key, Confirmation string
	Path, Content, ExpectedVersion          string
	TaskID                                  string
	TaskRevision                            int64
}

type WriteResult struct {
	Path          string `json:"path"`
	BeforeVersion string `json:"before_version"`
	AfterVersion  string `json:"after_version,omitempty"`
	Outcome       string `json:"outcome"`
	TaskID        string `json:"task_id,omitempty"`
	TaskRevision  int64  `json:"task_revision,omitempty"`
}

type Writer struct {
	mu                sync.RWMutex
	database          *store.Store
	ops               *operations.Service
	files             *Service
	referenceCheck    ChangeReferenceInspector
	changeCoordinator func(func() error) error
	ready, closed     bool
}

func NewWriter(database *store.Store, ops *operations.Service, files *Service) *Writer {
	return &Writer{database: database, ops: ops, files: files}
}

func (w *Writer) SetChangeCoordinator(coordinator func(func() error) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changeCoordinator = coordinator
}

func updateIntent(name, version, contentHash string) operations.Intent {
	options, _ := json.Marshal(struct {
		Path   string `json:"path"`
		SHA256 string `json:"content_sha256"`
	}{name, contentHash})
	return operations.Intent{Kind: "scripts.update", ResourceType: "file", Versions: map[string]string{"file": version}, Options: options}
}

func writeHash(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])
}

func (w *Writer) Write(ctx context.Context, request WriteRequest) (operations.Receipt, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || !w.ready {
		return operations.Receipt{}, ErrClosed
	}
	if err := validateWriteRequest(request); err != nil {
		return operations.Receipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return operations.Receipt{}, err
	}
	claim, row, err := w.reserve(ctx, request)
	if err != nil || !claim.Owner {
		return claim.Receipt, err
	}
	u, prepareErr := w.files.PrepareReservedUpdate(ctx, row.Path, request.Content, request.ExpectedVersion, row.Temporary)
	// Once claimed, disconnects cannot erase the original request or its evidence.
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if prepareErr != nil {
		receipt, err := w.finish(durable, row, claim.Receipt, UpdateNotApplied, writeCode(prepareErr))
		if err != nil {
			return w.unknown(durable, row, err)
		}
		return receipt, w.cleanup(durable, row, UpdateNotApplied)
	}
	defer u.Close()
	row.Record = u.Record()
	receipt, err := w.prepared(durable, row, claim.Receipt)
	if err != nil {
		return w.unknown(durable, row, err)
	}
	row.Phase = "prepared"
	// Publication follows the request context. Walking a deep path can take
	// longer than the preparation receipt's deadline. Give the post-publish
	// evidence its own bounded window, even if the client has disconnected.
	cancel()
	_, publishErr := u.Publish(ctx)
	finalize, cancelFinalize := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelFinalize()
	if publishErr != nil {
		return w.unknown(finalize, row, publishErr)
	}
	receipt, err = w.finish(finalize, row, receipt, UpdateApplied, "")
	if err != nil {
		return w.unknown(finalize, row, err)
	}
	if err := u.Close(); err != nil {
		return receipt, errors.Join(ErrUpdateUnknown, err)
	}
	return receipt, w.cleanup(finalize, row, UpdateApplied)
}

func writeCode(err error) string {
	switch {
	case errors.Is(err, ErrStale):
		return "stale_file"
	case errors.Is(err, ErrUnsafe):
		return "unsafe_path"
	case errors.Is(err, ErrTooLarge):
		return "write_too_large"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "write_cancelled"
	default:
		return "file_update_failed"
	}
}

func (w *Writer) unknown(ctx context.Context, row updateRow, cause error) (operations.Receipt, error) {
	receipt, err := w.ops.Get(ctx, row.Principal, row.OperationID)
	if err == nil && (receipt.State == "running" || receipt.State == "accepted") {
		receipt, err = w.ops.Advance(ctx, row.Principal, receipt.ID, receipt.Version, operations.Change{State: "unknown", Phase: "file_unknown", Code: "file_update_unknown", Message: "File update requires original evidence reconciliation"})
	}
	return receipt, errors.Join(ErrUpdateUnknown, cause, err)
}

func (w *Writer) cleanup(ctx context.Context, row updateRow, outcome string) error {
	var err error
	if row.Record.Path == "" {
		err = w.files.ReservationEmpty(ctx, row.Path, row.Temporary)
	} else {
		err = w.files.CleanupUpdate(ctx, row.Record, outcome)
	}
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	result, err := w.database.DB.ExecContext(ctx, "DELETE FROM file_updates WHERE operation_id=? AND principal=? AND phase='terminal' AND outcome=?", row.OperationID, row.Principal, outcome)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return errors.Join(ErrUpdateUnknown, err)
	}
	return nil
}

// Recover runs under the instance lock, before workers or HTTP can write.
// It never republishes and leaves unprovable evidence occupying its original path.
func (w *Writer) Recover(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrClosed
	}
	w.ready = false
	rows, err := w.pending(ctx)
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
			if !row.matchesResult(receipt) {
				return operations.ErrCorrupt
			}
			if err := w.cleanup(ctx, row, row.Outcome); errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			continue
		}
		if receipt.State != "running" && receipt.State != "unknown" {
			return operations.ErrCorrupt
		}
		outcome, err := w.verifiedOutcome(ctx, row)
		if err != nil {
			if _, err := w.unknown(ctx, row, err); errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			continue
		}
		// A reserved record was never eligible for publication in this protocol.
		if _, err := w.finish(ctx, row, receipt, outcome, "interrupted_update"); err != nil {
			return err
		}
		if err := w.cleanup(ctx, row, outcome); errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
	if err := w.recoverCreates(ctx); err != nil {
		return err
	}
	if err := w.recoverDirectories(ctx); err != nil {
		return err
	}
	if err := w.recoverChanges(ctx); err != nil {
		return err
	}
	w.ready = true
	return nil
}

// verifiedOutcome is the only path that turns filesystem evidence into a
// recoverable result. Reserved updates were never eligible for publication.
func (w *Writer) verifiedOutcome(ctx context.Context, row updateRow) (string, error) {
	if row.Phase == "reserved" {
		return UpdateNotApplied, nil
	}
	if row.Phase != "prepared" || !validRecord(row) {
		return "", operations.ErrCorrupt
	}
	outcome, _, err := w.files.InspectUpdate(ctx, row.Record)
	if err != nil {
		return "", err
	}
	if err := w.files.SyncUpdate(ctx, row.Record, outcome); err != nil {
		return "", err
	}
	return outcome, nil
}

func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return nil
}
