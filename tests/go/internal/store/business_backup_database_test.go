package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBusinessBackupDatabaseLimitsApplyBeforeIntegrityCheck(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var key []byte
	if err := store.DB.QueryRow("SELECT key_digest FROM encryption_metadata WHERE singleton=1").Scan(&key); err != nil {
		t.Fatal(err)
	}
	// The small stored row is valid, but evaluating its CHECK during integrity
	// validation would allocate a two-MiB value under SQLite's default limit.
	for _, statement := range []string{
		"CREATE TABLE uploaded_check(x INTEGER CHECK(length(hex(zeroblob(1048576)))>0))",
		"PRAGMA ignore_check_constraints=ON",
		"INSERT INTO uploaded_check VALUES(1)",
		"PRAGMA ignore_check_constraints=OFF",
	} {
		if _, err := store.DB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "data", "panel.sqlite")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) > 1<<20 {
		t.Fatal("fixture was unexpectedly large")
	}
	// Establish execution using the project's actual modernc driver, with only
	// a small safe allocation. It passes without our validation limits.
	db, err := sql.Open("sqlite", databaseURI(path, "ro"))
	if err != nil {
		t.Fatal(err)
	}
	var integrity string
	err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity)
	db.Close()
	if err != nil || integrity != "ok" {
		t.Fatalf("modernc witness: %s (%v)", integrity, err)
	}
	err = validateBusinessBackupDatabase(ctx, path, len(migrations()), hex.EncodeToString(key))
	if !errors.Is(err, ErrBusinessBackup) || !strings.Contains(err.Error(), "too big") {
		t.Fatalf("integrity expression was not limited: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("read-only validation changed database", err)
	}
}

func TestBusinessBackupDatabaseRejectsInvalidPayloadAndCanceledContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.sqlite")
	if err := os.WriteFile(path, []byte(strings.Repeat("invalid database", 20)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateBusinessBackupDatabase(context.Background(), path, len(migrations()), strings.Repeat("0", 64)); !errors.Is(err, ErrBusinessBackup) {
		t.Fatal("invalid database was not classified as invalid backup", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := validateBusinessBackupDatabase(ctx, path, len(migrations()), strings.Repeat("0", 64)); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation was lost", err)
	}
}
