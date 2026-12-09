package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"fls-go/internal/schema"
)

func versionOneTest(t *testing.T, root string) *sql.DB {
	t.Helper()
	path, err := databasePath(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := migrate(context.Background(), db, migrations()[:1]); err != nil {
		t.Fatal(err)
	}
	execTest(t, db, "UPDATE settings SET revision=7,value_json=?", `{"checkpoint_setting":true}`)
	return db
}

func TestVersionUpgradeCreatesVerifiedCheckpoint(t *testing.T) {
	root := t.TempDir()
	db := versionOneTest(t, root)
	db.Close()
	s := openTest(t, root)
	s.Close()
	base := filepath.Join(root, "data/migration-checkpoints")
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 1 {
		t.Fatal("upgrade did not create one private checkpoint", len(entries), err)
	}
	data, err := os.ReadFile(filepath.Join(base, entries[0].Name(), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil || manifest["from_schema"] != float64(1) || manifest["to_schema"] != float64(schema.Current().Max) || manifest["source_root"] != root {
		t.Fatal("invalid checkpoint metadata", manifest, err)
	}
	backup, err := sql.Open("sqlite", filepath.Join(base, entries[0].Name(), "panel.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	var version, revision int
	var value string
	if err := backup.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatal("checkpoint is not the pre-migration database", version, err)
	}
	if err := backup.QueryRow("SELECT revision,value_json FROM settings").Scan(&revision, &value); err != nil || revision != 7 || value != `{"checkpoint_setting":true}` {
		t.Fatal("checkpoint lost committed settings", revision, value, err)
	}
	s = openTest(t, root)
	s.Close()
	more, err := os.ReadDir(base)
	if err != nil || len(more) != 1 {
		t.Fatal("ordinary restart creates redundant checkpoints", err)
	}
}

func TestCheckpointFaultsRollbackAndRetry(t *testing.T) {
	for _, stage := range []string{"created", "copying", "verified", "durable", "sql"} {
		t.Run(stage, func(t *testing.T) {
			root := t.TempDir()
			db := versionOneTest(t, root)
			before, err := os.ReadFile(filepath.Join(root, "data/panel.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			steps := append([]migration(nil), migrations()...)
			if stage == "sql" {
				steps[1].sql += "; invalid fault SQL"
			}
			err = migrateWithCheckpoint(context.Background(), db, steps, func(conn *sql.Conn, from int) error {
				_, err := createMigrationCheckpoint(context.Background(), root, conn, from, 2, func(point string) error {
					if point == stage {
						return errors.New("injected checkpoint fault")
					}
					return nil
				})
				return err
			})
			if err == nil {
				t.Fatal("injected fault reported success")
			}
			after, err := os.ReadFile(filepath.Join(root, "data/panel.sqlite"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("failed migration changed source bytes", err)
			}
			entries, err := os.ReadDir(filepath.Join(root, "data/migration-checkpoints"))
			if err != nil || len(entries) != 1 {
				t.Fatal("failure evidence discarded", err)
			}
			_, verifyErr := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
			if (stage == "durable" || stage == "sql") != (verifyErr == nil) {
				t.Fatal("incorrect checkpoint completeness", verifyErr)
			}
			db.Close()
			s := openTest(t, root)
			s.Close()
			entries, err = os.ReadDir(filepath.Join(root, "data/migration-checkpoints"))
			if err != nil || len(entries) != 2 {
				t.Fatal("retry reused or discarded failed evidence", err)
			}
		})
	}
}

func TestCheckpointCancellationAndCapacity(t *testing.T) {
	root := t.TempDir()
	db := versionOneTest(t, root)
	ctx, cancel := context.WithCancel(context.Background())
	err := migrateWithCheckpoint(ctx, db, migrations(), func(conn *sql.Conn, from int) error {
		_, err := createMigrationCheckpoint(ctx, root, conn, from, 2, func(stage string) error {
			if stage == "copying" {
				cancel()
			}
			return nil
		})
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("migration ignored cancellation", err)
	}
	base := filepath.Join(root, "data/migration-checkpoints")
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 1 {
		t.Fatal("cancelled checkpoint was discarded", err)
	}
	for i := 1; i < MaxMigrationCheckpoints; i++ {
		if err := os.Mkdir(filepath.Join(base, fmt.Sprintf("%032x", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if _, err := Open(context.Background(), root); err == nil {
		t.Fatal("ignored checkpoint capacity")
	}
	entries, err = os.ReadDir(base)
	if err != nil || len(entries) != MaxMigrationCheckpoints {
		t.Fatal("capacity failure discarded evidence", err)
	}
}

func TestCheckpointWriterBoundAndConsistentView(t *testing.T) {
	root := t.TempDir()
	db := versionOneTest(t, root)
	path := filepath.Join(root, "data/panel.sqlite")
	writer, err := sql.Open("sqlite", databaseURI(path, "rw"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	execTest(t, writer, "BEGIN IMMEDIATE")
	execTest(t, writer, "UPDATE settings SET revision=99")
	defer writer.Exec("ROLLBACK")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var checkpoint MigrationCheckpoint
	err = migrateWithCheckpoint(context.Background(), db, migrations(), func(conn *sql.Conn, from int) error {
		var err error
		checkpoint, err = createMigrationCheckpoint(context.Background(), root, conn, from, 2, nil)
		return err
	})
	if err == nil || time.Since(start) > 4*time.Second || checkpoint.ID == "" {
		t.Fatal("writer contention not bounded or no consistent snapshot", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("contended migration changed source", err)
	}
	backup, err := sql.Open("sqlite", databaseURI(filepath.Join(root, "data/migration-checkpoints", checkpoint.ID, "panel.sqlite"), "ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	var revision int
	if err := backup.QueryRow("SELECT revision FROM settings").Scan(&revision); err != nil || revision != 7 {
		t.Fatal("backup included uncommitted writer view", revision, err)
	}
}

func TestCheckpointRejectsTampering(t *testing.T) {
	for _, mutation := range []string{"id", "root", "schema", "time", "size", "hash", "unknown", "extra", "database", "oversized", "ledger", "foreign_key", "key", "permission", "link", "hardlink"} {
		t.Run(mutation, func(t *testing.T) {
			if runtime.GOOS == "windows" && (mutation == "permission" || mutation == "link" || mutation == "hardlink") {
				t.Skip("POSIX filesystem cases")
			}
			root := t.TempDir()
			checkpoint := checkpointTest(t, root, 2)
			directory := filepath.Join(root, "data/migration-checkpoints", checkpoint.ID)
			manifestPath := filepath.Join(directory, "manifest.json")
			database := filepath.Join(directory, "panel.sqlite")
			manifest, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if err := json.Unmarshal(manifest, &value); err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "id":
				value["id"] = "../invalid"
			case "root":
				value["source_root"] = t.TempDir()
			case "schema":
				value["from_schema"] = 1
			case "time":
				value["created_at"] = "invalid"
			case "size":
				value["database_size"] = float64(MaxCheckpointSize + 1)
			case "hash":
				value["database_sha256"] = fmt.Sprintf("%064x", 0)
			case "unknown":
				value["unknown"] = true
			case "extra":
				err = os.WriteFile(filepath.Join(directory, "unexpected"), nil, 0600)
			case "database":
				err = os.WriteFile(database, []byte("not SQLite"), 0600)
			case "oversized":
				file, openErr := os.OpenFile(database, os.O_RDWR, 0600)
				if openErr != nil {
					t.Fatal(openErr)
				}
				err = errors.Join(file.Truncate(MaxCheckpointSize+1), file.Close())
			case "ledger", "foreign_key":
				db, openErr := sql.Open("sqlite", databaseURI(database, "rw"))
				if openErr != nil {
					t.Fatal(openErr)
				}
				if mutation == "ledger" {
					execTest(t, db, "UPDATE schema_migrations SET checksum='invalid' WHERE version=1")
				} else {
					execTest(t, db, "PRAGMA foreign_keys=OFF")
					execTest(t, db, "INSERT INTO notification_defaults(channel_id) VALUES('missing')")
				}
				db.Close()
				content, readErr := os.ReadFile(database)
				if readErr != nil {
					t.Fatal(readErr)
				}
				value["database_sha256"] = fmt.Sprintf("%x", sha256.Sum256(content))
			case "key":
				err = os.WriteFile(filepath.Join(root, "secrets/instance.key"), make([]byte, 32), 0600)
			case "permission":
				err = os.Chmod(database, 0644)
			case "link":
				err = os.Rename(database, filepath.Join(root, "linked-copy"))
				if err == nil {
					err = os.Symlink(filepath.Join(root, "linked-copy"), database)
				}
			case "hardlink":
				err = os.Link(database, filepath.Join(root, "hard-copy"))
				if runtime.GOOS == "android" && errors.Is(err, os.ErrPermission) {
					t.Skipf("Android denies hard-link creation: %v; exercised on native Linux", err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			content, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manifestPath, content, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyMigrationCheckpoint(context.Background(), root, checkpoint.ID); err == nil {
				t.Fatal("accepted tampered checkpoint")
			}
			target := filepath.Join(t.TempDir(), "not-created")
			if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, target); err == nil {
				t.Fatal("recovered tampered checkpoint")
			}
			if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid checkpoint created target", err)
			}
		})
	}
}
