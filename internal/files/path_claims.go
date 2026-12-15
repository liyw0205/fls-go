package files

import (
	"context"
	"database/sql"
	"runtime"
	"strings"

	"fls-go/internal/operations"
)

// PathContains compares namespace components, not arbitrary string prefixes.
func PathContains(parent, name string) bool {
	if runtime.GOOS == "windows" {
		parents, names := strings.Split(parent, "/"), strings.Split(name, "/")
		if len(parents) > len(names) {
			return false
		}
		for i, part := range parents {
			if !strings.EqualFold(part, names[i]) {
				return false
			}
		}
		return true
	}
	return name == parent || strings.HasPrefix(name, parent+"/")
}

func PathsOverlap(a, b string) bool { return PathContains(a, b) || PathContains(b, a) }

// The bounded journals are the authority for occupancy, including unresolved
// terminal cleanup. Check them in the same transaction as the operation claim.
func (w *Writer) pathCapacityTx(ctx context.Context, tx *sql.Tx, name string) error {
	return w.pathCapacityManyTx(ctx, tx, []string{name})
}

func (w *Writer) pathCapacityManyTx(ctx context.Context, tx *sql.Tx, names []string) error {
	return pathCapacityManyTx(ctx, tx, names)
}

func pathCapacityManyTx(ctx context.Context, tx *sql.Tx, names []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT path FROM file_updates UNION ALL SELECT path FROM script_creates UNION ALL SELECT path FROM script_directories
UNION ALL SELECT source_path FROM script_changes UNION ALL SELECT destination_path FROM script_changes WHERE destination_path<>''
UNION ALL SELECT path FROM script_import_items UNION ALL SELECT path FROM script_repo_pulls WHERE phase<>'terminal' LIMIT ?`, MaxImportEntries+MaxUpdates+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	count, occupied := 0, false
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			return err
		}
		if !ValidPath(existing) {
			return operations.ErrCorrupt
		}
		count++
		for _, name := range names {
			occupied = occupied || PathsOverlap(existing, name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if occupied || count+len(names) > MaxUpdates {
		return ErrBusy
	}
	return nil
}
