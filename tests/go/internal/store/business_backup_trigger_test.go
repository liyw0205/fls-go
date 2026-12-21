package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func businessBackupTriggerFixture(t *testing.T, schema string) (string, BusinessBackup) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := os.Mkdir(filepath.Join(dir, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("restored log\n")
	if err := os.WriteFile(filepath.Join(dir, "log", "run.log"), content, 0600); err != nil {
		t.Fatal(err)
	}
	execTest(t, db.DB, "INSERT INTO logs(id,relative_path,source,resource_type,file_identity_json,created_at,updated_at) VALUES('run','run.log','run','run','{}',?,?)", testTime, testTime)
	execTest(t, db.DB, "CREATE TABLE rebind_canary(value TEXT)")
	if schema != "" {
		execTest(t, db.DB, schema)
	}
	digest := sha256.Sum256(content)
	return dir, BusinessBackup{Entries: []BusinessBackupEntry{{Path: "log/run.log", Size: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}}}
}

func TestBusinessBackupRejectsUploadedLogPrograms(t *testing.T) {
	for _, attack := range []struct{ name, schema string }{
		{"extra-update-trigger", "CREATE TRIGGER uploaded_log_update AFTER UPDATE ON logs BEGIN INSERT INTO rebind_canary VALUES(hex(zeroblob(1048576))); END"},
		{"spoofed-trigger-table", "CREATE TRIGGER uploaded_log_update AFTER UPDATE ON logs BEGIN INSERT INTO rebind_canary VALUES('hidden'); END; PRAGMA writable_schema=ON; UPDATE sqlite_schema SET tbl_name='rebind_canary' WHERE name='uploaded_log_update'; PRAGMA writable_schema=OFF"},
		{"extra-delete-trigger", "CREATE TRIGGER uploaded_log_delete AFTER DELETE ON logs BEGIN INSERT INTO rebind_canary VALUES('deleted'); END"},
		{"changed-known-guard", "DROP TRIGGER legacy_logs_immutable_update; CREATE TRIGGER legacy_logs_immutable_update BEFORE UPDATE ON logs BEGIN INSERT INTO rebind_canary VALUES('changed'); END"},
		{"missing-known-guard", "DROP TRIGGER legacy_logs_immutable_update"},
		{"expression-index", "CREATE INDEX uploaded_log_expression ON logs(hex(file_identity_json))"},
		{"partial-index", "CREATE INDEX uploaded_log_partial ON logs(id) WHERE length(file_identity_json)>0"},
		{"view", "DROP TABLE logs; CREATE VIEW logs AS SELECT 'run' AS id,'run.log' AS relative_path; CREATE TRIGGER uploaded_log_view INSTEAD OF UPDATE ON logs BEGIN INSERT INTO rebind_canary VALUES('view'); END"},
		{"changed-table-check", "PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,'length(id) > 0','length(id) > 0 AND length(hex(zeroblob(1048576))) > 0') WHERE type='table' AND name='logs'; PRAGMA writable_schema=OFF"},
	} {
		t.Run(attack.name, func(t *testing.T) {
			dir, manifest := businessBackupTriggerFixture(t, attack.schema)
			before, err := os.ReadFile(filepath.Join(dir, "data", "panel.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := rebindBusinessBackupLogs(context.Background(), root, manifest); !errors.Is(err, ErrBusinessBackup) {
				t.Fatalf("uploaded schema accepted or wrong error: %v", err)
			}
			if attack.name == "spoofed-trigger-table" {
				// SQLite rejects inconsistent trigger metadata before queries can
				// inspect the canary. Prove rejection did not write the image.
				after, err := os.ReadFile(filepath.Join(dir, "data", "panel.sqlite"))
				if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
					t.Fatalf("malformed uploaded database changed: %v", err)
				}
				return
			}
			db, err := sql.Open("sqlite", databaseURI(filepath.Join(dir, "data", "panel.sqlite"), "ro"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var count int
			if err := db.QueryRow("SELECT count(*) FROM rebind_canary").Scan(&count); err != nil || count != 0 {
				t.Fatalf("uploaded SQL executed: count=%d err=%v", count, err)
			}
		})
	}
}

func TestBusinessBackupRejectsUploadedLogTriggerWithoutBindings(t *testing.T) {
	dir, _ := businessBackupTriggerFixture(t, "CREATE TRIGGER uploaded_no_binding AFTER UPDATE ON logs BEGIN SELECT 1; END")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := rebindBusinessBackupLogs(context.Background(), root, BusinessBackup{}); !errors.Is(err, ErrBusinessBackup) {
		t.Fatalf("schema validation skipped without copied logs: %v", err)
	}
}

func TestBusinessBackupLogRebindDoesNotCascadeUploadedForeignKeys(t *testing.T) {
	dir, manifest := businessBackupTriggerFixture(t, `
CREATE TABLE uploaded_child(identity TEXT REFERENCES logs(file_identity_json) ON UPDATE CASCADE);
PRAGMA foreign_keys=OFF;
INSERT INTO uploaded_child VALUES('{}');
CREATE TRIGGER uploaded_cascade AFTER UPDATE ON uploaded_child BEGIN
    INSERT INTO rebind_canary VALUES(hex(zeroblob(1048576)));
END;`)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := rebindBusinessBackupLogs(context.Background(), root, manifest); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", databaseURI(filepath.Join(dir, "data", "panel.sqlite"), "ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var child, identity string
	var count int
	if err := db.QueryRow("SELECT identity FROM uploaded_child").Scan(&child); err != nil || child != "{}" {
		t.Fatalf("uploaded FK child changed: %q %v", child, err)
	}
	if err := db.QueryRow("SELECT file_identity_json FROM logs WHERE id='run'").Scan(&identity); err != nil || identity == "{}" {
		t.Fatalf("log was not rebound: %q %v", identity, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM rebind_canary").Scan(&count); err != nil || count != 0 {
		t.Fatalf("cascade executed uploaded trigger: %d %v", count, err)
	}
}

func TestBusinessBackupLogRebindBoundsUploadedValues(t *testing.T) {
	for _, column := range []string{"id", "relative_path"} {
		t.Run(column, func(t *testing.T) {
			dir, manifest := businessBackupTriggerFixture(t, "UPDATE logs SET "+column+"='"+strings.Repeat("x", 8192)+"'")
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := rebindBusinessBackupLogs(context.Background(), root, manifest); !errors.Is(err, ErrBusinessBackup) {
				t.Fatalf("oversized log value accepted: %v", err)
			}
		})
	}
}

func TestBusinessBackupLogRebindBoundsSQLiteResources(t *testing.T) {
	dir, _ := businessBackupTriggerFixture(t, "")
	db, err := sql.Open("sqlite", databaseURI(filepath.Join(dir, "data", "panel.sqlite"), "rw"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := boundBusinessBackupLogDatabase(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []struct{ id, want int }{
		{sqlite3.SQLITE_LIMIT_LENGTH, 1 << 20},
		{sqlite3.SQLITE_LIMIT_SQL_LENGTH, 1 << 20},
		{sqlite3.SQLITE_LIMIT_TRIGGER_DEPTH, 1},
	} {
		if got, err := sqlite.Limit(conn, limit.id, -1); err != nil || got != limit.want {
			t.Fatalf("SQLite limit %d: got %d want %d err=%v", limit.id, got, limit.want, err)
		}
	}
	var pages, size, maximum int64
	for _, query := range []struct {
		sql string
		out *int64
	}{{"PRAGMA page_count", &pages}, {"PRAGMA page_size", &size}, {"PRAGMA max_page_count", &maximum}} {
		if err := conn.QueryRowContext(context.Background(), query.sql).Scan(query.out); err != nil {
			t.Fatal(err)
		}
	}
	if maximum != min(pages+(16<<20)/size, MaxCheckpointSize/size) {
		t.Fatalf("unbounded SQLite growth: pages=%d size=%d maximum=%d", pages, size, maximum)
	}
	if _, err := conn.ExecContext(context.Background(), "SELECT hex(zeroblob(1048576))"); err == nil {
		t.Fatal("SQLite accepted an oversized allocation")
	}
}

func TestBusinessBackupLogRebindBoundsUploadedRowCount(t *testing.T) {
	dir, manifest := businessBackupTriggerFixture(t, `
WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<50000)
INSERT INTO logs(id,relative_path,source,resource_type,created_at,updated_at)
SELECT 'missing-'||i,'missing-'||i||'.log','run','run','now','now' FROM n;`)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := rebindBusinessBackupLogs(context.Background(), root, manifest); !errors.Is(err, ErrBusinessBackup) {
		t.Fatalf("oversized log table accepted: %v", err)
	}
}

func TestBusinessBackupRestoreRejectsUploadedLogTriggerBeforePublication(t *testing.T) {
	dir, _ := businessBackupTriggerFixture(t, "CREATE TRIGGER uploaded_log_update AFTER UPDATE ON logs BEGIN INSERT INTO rebind_canary VALUES(hex(zeroblob(1048576))); END")
	if err := os.Mkdir(filepath.Join(dir, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "uploaded.zip")
	if _, err := CreateBusinessBackup(context.Background(), dir, archive); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored")
	if _, err := RestoreBusinessBackup(context.Background(), archive, target); !errors.Is(err, ErrBusinessBackup) {
		t.Fatalf("uploaded trigger restore accepted: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(target)); err != nil || len(entries) != 0 {
		t.Fatalf("unsafe restore published or retained staging: %v %v", entries, err)
	}
}
