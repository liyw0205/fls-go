package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Integrity checks can execute CHECK expressions in an uploaded database, even
// on unrelated tables. Install limits on the same pinned connection before the
// first query, not merely before the later log-identity UPDATE transaction.
func validateBusinessBackupDatabase(ctx context.Context, path string, version int, keyDigest string) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(ErrBusinessBackup, resultErr)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// Read-write mode makes SQLite execute integrity CHECK expressions. A
	// read-only connection can skip them; validate a private copy in a bounded
	// writable connection so untrusted CHECKs are evaluated under our limits.
	database, err := sql.Open("sqlite", databaseURI(path, "rw"))
	if err != nil {
		return err
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	conn, err := database.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, limit := range []struct{ id, value int }{
		{sqlite3.SQLITE_LIMIT_LENGTH, 1 << 20},
		{sqlite3.SQLITE_LIMIT_SQL_LENGTH, 1 << 20},
		{sqlite3.SQLITE_LIMIT_TRIGGER_DEPTH, 1},
	} {
		if _, err := sqlite.Limit(conn, limit.id, limit.value); err != nil {
			return err
		}
	}
	for _, pragma := range []string{"PRAGMA trusted_schema=OFF", "PRAGMA cache_size=-4096"} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return err
		}
	}
	if err := validateCheckpointReader(ctx, conn, version, keyDigest); err != nil {
		// Invalid payloads have a different API meaning from unavailable storage.
		// Preserve cancellation evidence for callers, but never mistake a bad
		// database for a transient failure worth resubmitting automatically.
		return errors.Join(ErrBusinessBackup, err)
	}
	return nil
}
