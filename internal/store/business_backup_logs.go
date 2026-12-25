package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// rebindBusinessBackupLogs runs only in the verified, unpublished restore root.
// Copying changes file identities; content hashes (including legacy hashes),
// timestamps, operations and records for files absent from the backup stay intact.
func rebindBusinessBackupLogs(ctx context.Context, stage *os.Root, manifest BusinessBackup) (resultErr error) {
	// This database can come from an untrusted upload. Bound work even when the
	// caller has no deadline, and never let rebinding execute uploaded programs.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(ErrBusinessBackup, resultErr)
		}
	}()
	entries := make(map[string]BusinessBackupEntry)
	for _, entry := range manifest.Entries {
		if strings.HasPrefix(entry.Path, "log/") && !entry.Directory {
			if !validBusinessBackupPath(entry.Path) || !hexValue(entry.SHA256, 32) || entry.Size < 0 {
				return ErrBusinessBackup
			}
			entries[entry.Path] = entry
		}
	}
	data, err := privateDirectory(stage, "data", false)
	if err != nil {
		return err
	}
	defer data.Close()
	image, err := privateFile(data, "panel.sqlite", os.O_RDWR, MaxCheckpointSize)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, image.Sync(), image.Close()) }()
	database, err := sql.Open("sqlite", databaseURI(filepath.Join(data.Name(), "panel.sqlite"), "rw"))
	if err != nil {
		return err
	}
	database.SetMaxOpenConns(1)
	defer func() { resultErr = errors.Join(resultErr, database.Close()) }()
	conn, err := database.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := boundBusinessBackupLogDatabase(ctx, conn); err != nil {
		return errors.Join(ErrBusinessBackup, err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	guard, hasLegacyTrigger, err := validateBusinessBackupLogSchema(ctx, tx)
	if err != nil {
		return errors.Join(ErrBusinessBackup, err)
	}
	// Bound both scanned rows and retained bindings; uploaded log IDs are not
	// constrained in length by the schema. The canonical table's primary key
	// bounds each subsequent UPDATE to one row.
	type binding = logBinding
	var bindings []binding
	identities := make(map[string]string)
	bindingBytes := 0
	rows, err := tx.QueryContext(ctx, "SELECT id,relative_path FROM logs LIMIT ?", maxBackupEntries+1)
	if err != nil {
		return err
	}
	count := 0
	for rows.Next() {
		count++
		if count > maxBackupEntries {
			rows.Close()
			return ErrBusinessBackup
		}
		var id, relative string
		if err := rows.Scan(&id, &relative); err != nil {
			rows.Close()
			return err
		}
		if len(id) > 1024 || len(relative) > 4096 {
			rows.Close()
			return ErrBusinessBackup
		}
		// Do not clean, case-fold or infer a path: only an exact manifest
		// member proves that this log was copied into this restore.
		entry, copied := entries["log/"+relative]
		if !copied {
			continue
		}
		identity, known := identities[relative]
		if !known {
			identity, err = restoredBusinessLogIdentity(ctx, stage, entry)
			if err != nil {
				rows.Close()
				return errors.Join(ErrBusinessBackup, err)
			}
			identities[relative] = identity
		}
		bindingBytes += len(id) + len(identity)
		if bindingBytes > maxBackupManifestBytes {
			rows.Close()
			return ErrBusinessBackup
		}
		bindings = append(bindings, binding{id, identity})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if len(bindings) == 0 {
		return tx.Commit()
	}
	if hasLegacyTrigger {
		if _, err := tx.ExecContext(ctx, "DROP TRIGGER legacy_logs_immutable_update"); err != nil {
			return err
		}
		for _, binding := range bindings {
			if _, err := tx.ExecContext(ctx, "UPDATE logs SET file_identity_json=? WHERE id=?", binding.identity, binding.id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, guard); err != nil {
			return err
		}
		return tx.Commit()
	}
	// Pre-021 backups predate the immutable trigger; update under our own
	// trusted schema after validating the logs table itself.
	if err := updateRestoredLogBindings(ctx, tx, bindings); err != nil {
		return err
	}
	return tx.Commit()
}

type logBinding struct{ id, identity string }

func updateRestoredLogBindings(ctx context.Context, tx *sql.Tx, bindings []logBinding) error {
	for _, item := range bindings {
		if _, err := tx.ExecContext(ctx, "UPDATE logs SET file_identity_json=? WHERE id=?", item.identity, item.id); err != nil {
			return err
		}
	}
	return nil
}

func boundBusinessBackupLogDatabase(ctx context.Context, conn *sql.Conn) error {
	// Limits apply only to this dedicated connection. A single SQL value/row or
	// schema statement must not allocate SQLite's default gigabyte-sized buffer.
	for _, limit := range []struct{ id, value int }{
		{sqlite3.SQLITE_LIMIT_LENGTH, 1 << 20},
		{sqlite3.SQLITE_LIMIT_SQL_LENGTH, 1 << 20},
		{sqlite3.SQLITE_LIMIT_TRIGGER_DEPTH, 1},
	} {
		if _, err := sqlite.Limit(conn, limit.id, limit.value); err != nil {
			return err
		}
	}
	// The uploaded database may declare foreign keys on file_identity_json in
	// other tables with ON UPDATE CASCADE and triggers of their own. These writes
	// are metadata-only, so disable FK actions *before* opening the transaction.
	// Neither setting is persisted in the database or shared with normal opens.
	for _, pragma := range []string{"PRAGMA foreign_keys=OFF", "PRAGMA trusted_schema=OFF", "PRAGMA cache_size=-4096"} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return err
		}
	}
	var foreignKeys, pages, pageSize int64
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil || foreignKeys != 0 {
		return errors.Join(ErrBusinessBackup, err)
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return err
	}
	if pages <= 0 || pageSize < 512 || pageSize > 65536 || pages > MaxCheckpointSize/pageSize {
		return ErrBusinessBackup
	}
	// Rebinding small identity JSON may need some new pages, not unbounded disk.
	maximum := min(pages+(16<<20)/pageSize, MaxCheckpointSize/pageSize)
	var applied int64
	if err := conn.QueryRowContext(ctx, fmt.Sprintf("PRAGMA max_page_count=%d", maximum)).Scan(&applied); err != nil {
		return err
	}
	if applied != maximum {
		return ErrBusinessBackup
	}
	return nil
}

func validateBusinessBackupLogSchema(ctx context.Context, tx *sql.Tx) (string, bool, error) {
	var hasTrigger int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND name='legacy_logs_immutable_update'").Scan(&hasTrigger); err != nil {
		return "", false, err
	}
	type schemaObject struct{ kind, sql string }
	expected := map[string]schemaObject{
		"sqlite_autoindex_logs_1": {kind: "index"},
	}
	objects := []struct{ file, kind, name, end string }{
		{"002_business.sql", "table", "logs", ";"},
		{"002_business.sql", "index", "logs_resource", ";"},
	}
	if hasTrigger == 1 {
		objects = append(objects,
			struct{ file, kind, name, end string }{"021_legacy_run_logs.sql", "trigger", "legacy_logs_immutable_update", "END;"},
			struct{ file, kind, name, end string }{"021_legacy_run_logs.sql", "trigger", "legacy_logs_immutable_delete", "END;"},
		)
	}
	for _, object := range objects {
		migration, err := scripts.ReadFile("migrations/" + object.file)
		if err != nil {
			return "", false, err
		}
		prefix := "CREATE " + strings.ToUpper(object.kind) + " " + object.name + " "
		_, statement, found := strings.Cut(string(migration), prefix)
		body, _, ended := strings.Cut(statement, object.end)
		if !found || !ended {
			return "", false, ErrBusinessBackup
		}
		expected[object.name] = schemaObject{object.kind, prefix + body + strings.TrimSuffix(object.end, ";")}
	}
	guard := expected["legacy_logs_immutable_update"].sql
	// tbl_name catches every attached trigger/index, whatever its name. name
	// also catches a replacement logs view. Do this even if no files match.
	rows, err := tx.QueryContext(ctx, "SELECT type,name,coalesce(sql,'') FROM sqlite_schema WHERE tbl_name='logs' COLLATE NOCASE OR name='logs' COLLATE NOCASE")
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name, statement string
		if err := rows.Scan(&kind, &name, &statement); err != nil {
			return "", false, err
		}
		object, ok := expected[name]
		if !ok || object.kind != kind || object.sql != strings.TrimSpace(strings.TrimSuffix(statement, ";")) {
			return "", false, ErrBusinessBackup
		}
		delete(expected, name)
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	if len(expected) != 0 {
		return "", false, ErrBusinessBackup
	}
	return guard, hasTrigger == 1, nil
}

func restoredBusinessLogIdentity(ctx context.Context, stage *os.Root, entry BusinessBackupEntry) (string, error) {
	if entry.Directory || !strings.HasPrefix(entry.Path, "log/") || !validBusinessBackupPath(entry.Path) || !hexValue(entry.SHA256, 32) || entry.Size < 0 {
		return "", ErrBusinessBackup
	}
	// Validate every directory without following symlinks, not merely the leaf.
	root := stage
	var roots []*os.Root
	defer func() { closeBackupRoots(roots) }()
	for _, component := range strings.Split(path.Dir(entry.Path), "/") {
		next, err := privateDirectory(root, component, false)
		if err != nil {
			return "", err
		}
		roots = append(roots, next)
		root = next
	}
	name := path.Base(entry.Path)
	file, err := privateFile(root, name, os.O_RDONLY, entry.Size)
	if err != nil {
		return "", err
	}
	before, statErr := file.Stat()
	if statErr != nil {
		file.Close()
		return "", statErr
	}
	identity, identityErr := backupLogIdentity(file)
	digest, size, digestErr := fileDigest(ctx, file)
	after, afterErr := file.Stat()
	current, pathErr := root.Lstat(name)
	finalIdentity, finalErr := backupLogIdentity(file)
	closeErr := file.Close()
	if err := errors.Join(identityErr, digestErr, afterErr, pathErr, finalErr, closeErr); err != nil {
		return "", err
	}
	if size != entry.Size || digest != entry.SHA256 || !current.Mode().IsRegular() || !os.SameFile(before, after) || !os.SameFile(after, current) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || identity != finalIdentity {
		return "", ErrBusinessBackup
	}
	return identity, nil
}
