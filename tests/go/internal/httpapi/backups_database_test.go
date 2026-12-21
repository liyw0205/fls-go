package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fls-go/internal/store"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Repack an otherwise valid archive instead of calling CreateBusinessBackup:
// backup creation would reject the database before the HTTP validator sees it.
// Preserve every entry's mode and refresh the manifest so rejection cannot be
// explained by an invalid ZIP, stale payload hash, size, or missing script/log.
func backupWithDatabasePayload(t *testing.T, archive, database []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	payloads := make(map[string][]byte, len(reader.File))
	var manifest store.BusinessBackup
	for _, file := range reader.File {
		stream, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, readErr := io.ReadAll(stream)
		closeErr := stream.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("read fixture ZIP entry: %v (%v)", readErr, closeErr)
		}
		payloads[file.Name] = content
		if file.Name == "manifest.json" {
			if err := json.Unmarshal(content, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	payloads["data/panel.sqlite"] = database
	foundDatabase := false
	manifest.TotalBytes = 0
	for i := range manifest.Entries {
		entry := &manifest.Entries[i]
		if entry.Path == "data/panel.sqlite" {
			digest := sha256.Sum256(database)
			entry.Size = int64(len(database))
			entry.SHA256 = hex.EncodeToString(digest[:])
			foundDatabase = true
		}
		manifest.TotalBytes += entry.Size
		if entry.Directory {
			continue
		}
		content, ok := payloads[entry.Path]
		digest := sha256.Sum256(content)
		if !ok || entry.Size != int64(len(content)) || entry.SHA256 != hex.EncodeToString(digest[:]) {
			t.Fatalf("fixture payload does not match manifest: %s", entry.Path)
		}
	}
	if !foundDatabase || len(database) < 100 || manifest.FormatVersion != store.BusinessBackupFormat {
		t.Fatal("fixture must retain a valid manifest and database entry of at least 100 bytes")
	}
	payloads["manifest.json"], err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for _, file := range reader.File {
		header := file.FileHeader
		stream, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Write(payloads[file.Name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func backupDatabasePayload(t *testing.T, archive []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := reader.Open("data/panel.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	content, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func mutateBackupDatabase(t *testing.T, original []byte, statements ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "panel.sqlite")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw"}
	database, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, statement := range append([]string{"PRAGMA journal_mode=DELETE"}, statements...) {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			t.Fatalf("mutate fixture database: %v", err)
		}
	}
	// These semantic-invalid or allocation-bound fixtures remain real, intact
	// SQLite databases. The bounded CHECK materializes 2 MiB here, never
	// an enormous value, and must pass integrity_check at the driver defaults.
	var integrity string
	if err := database.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("fixture database is not structurally valid: %q (%v)", integrity, err)
	}
	if len(statements) > 1 {
		conn, err := database.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_LENGTH, 1<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF"); err != nil {
			t.Fatal(err)
		}
		err = conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity)
		conn.Close()
		if err == nil {
			t.Fatal("bounded CHECK fixture unexpectedly passes limited direct integrity_check")
		}
		t.Logf("direct limited integrity_check: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func TestBackupPreviewDatabaseValidationReturns422AndCleansUp(t *testing.T) {
	f := newBackupHTTPFixture(t)
	original := backupDatabasePayload(t, f.archive)
	cookie, _, session := apiLoginTest(t, f.handler, "cookie")
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	for _, test := range []struct {
		name       string
		raw        []byte
		statements []string
	}{
		{name: "corrupt-header-with-valid-manifest", raw: bytes.Repeat([]byte("not a SQLite database!"), 8)},
		{name: "missing-migration-ledger", statements: []string{"DROP TABLE schema_migrations"}},
		{name: "migration-checksum-mismatch", statements: []string{"UPDATE schema_migrations SET checksum='invalid' WHERE version=1"}},
		{name: "schema-version-mismatch", statements: []string{fmt.Sprintf("PRAGMA user_version=%d", f.manifest.SchemaVersion-1)}},
		{name: "database-key-digest-mismatch", statements: []string{"UPDATE encryption_metadata SET key_digest=zeroblob(32) WHERE singleton=1"}},
		{name: "integrity-check-allocation-exceeds-one-MiB", statements: []string{
			"CREATE TABLE backup_allocation_guard (id INTEGER CHECK(length(hex(zeroblob(1048576)))>0))",
			"PRAGMA ignore_check_constraints=ON",
			"INSERT INTO backup_allocation_guard VALUES (1)",
			"PRAGMA ignore_check_constraints=OFF",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := test.raw
			if database == nil {
				database = mutateBackupDatabase(t, original, test.statements...)
			}
			archive := backupWithDatabasePayload(t, f.archive, database)
			body, contentType := backupMultipart(t, backupUploadPart{"archive", "backup.zip", archive})
			for _, auth := range []struct {
				name    string
				headers map[string]string
			}{
				{"cookie", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}},
				{"bearer", map[string]string{"Authorization": "Bearer " + token, "Origin": ""}},
			} {
				t.Run(auth.name, func(t *testing.T) {
					response := f.upload(t, backupPreviewURL, body, contentType, auth.headers)
					assertAuthCode(t, response, http.StatusUnprocessableEntity, "invalid_backup")
					entries, err := os.ReadDir(filepath.Join(f.root, ".backup-preview"))
					if err != nil || len(entries) != 0 {
						t.Fatalf("invalid database left upload or validation scratch: %v (%v)", entries, err)
					}
				})
			}
		})
	}
	// Repacking itself is valid, and all rejected databases release capacity.
	body, contentType := backupMultipart(t, backupUploadPart{"archive", "backup.zip", backupWithDatabasePayload(t, f.archive, original)})
	f.assertSanitized(t, f.upload(t, backupPreviewURL, body, contentType, map[string]string{"Authorization": "Bearer " + token}))
}
