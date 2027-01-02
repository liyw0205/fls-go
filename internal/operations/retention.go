package operations

import (
	"context"
	"database/sql"
	"time"
)

type Capacity struct {
	Operations    int64 `json:"operations"`
	Requests      int64 `json:"requests"`
	MaxOperations int64 `json:"max_operations"`
	MaxRequests   int64 `json:"max_requests"`
	Archived      int64 `json:"archived"`
}

// Each archived receipt has exactly one immutable original request. Any new
// aliases added on replay still consume request slots. Count whole tables and
// the bounded active index instead of joining a growing archive on every claim.
func ReadCapacity(ctx context.Context, db reader) (Capacity, error) {
	c := Capacity{MaxOperations: MaxOperations, MaxRequests: MaxRequests}
	var total int64
	err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM operations),
 (SELECT count(*) FROM operations WHERE archived_at IS NULL),
 (SELECT count(*) FROM operation_requests)`).Scan(&total, &c.Operations, &c.Requests)
	if err != nil {
		return Capacity{}, err
	}
	c.Archived = total - c.Operations
	c.Requests -= c.Archived
	return c, nil
}

// ArchiveExpired releases active quota without deleting or rewriting request
// identities, results, versions or the append-only event stream. Keep the
// eligibility check and archive marker in the same atomic write as a new alias
// or a reference could otherwise race the sweep.
func ArchiveExpired(ctx context.Context, db *sql.DB, cutoff, now time.Time) (int64, error) {
	result, err := db.ExecContext(ctx, `UPDATE operations AS o SET archived_at=?
WHERE o.archived_at IS NULL AND o.state='succeeded' AND julianday(o.updated_at)<julianday(?)
 AND EXISTS (SELECT 1 FROM operation_requests WHERE operation_id=o.id AND original=1)
 AND NOT EXISTS (SELECT 1 FROM operation_requests WHERE operation_id=o.id AND original=0)
 AND (SELECT state FROM operation_events WHERE operation_id=o.id ORDER BY seq DESC LIMIT 1)='succeeded'
 AND NOT EXISTS (SELECT 1 FROM operation_events WHERE operation_id=o.id AND state='unknown')
 AND NOT EXISTS (SELECT 1 FROM operation_confirmations WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM run_submissions WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM job_submissions WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM jobs WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM runs WHERE o.resource_type='run' AND id=o.resource_id)
 AND NOT EXISTS (SELECT 1 FROM jobs WHERE o.resource_type='job' AND id=o.resource_id)
 AND NOT EXISTS (SELECT 1 FROM file_updates WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM file_update_bindings WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM script_creates WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM script_directories WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM script_changes WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM script_import_items WHERE operation_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM script_repo_pulls WHERE operation_id=o.id)`, now.UTC().Format(time.RFC3339Nano), cutoff.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
