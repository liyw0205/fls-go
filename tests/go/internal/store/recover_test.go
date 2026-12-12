package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"fls-go/internal/platform"
	"fls-go/internal/schema"
)

func versionStoreTest(t *testing.T, root string, version int) *Store {
	t.Helper()
	path, err := databasePath(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", databaseURI(path, "rw"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := migrate(context.Background(), db, migrations()[:version]); err != nil {
		t.Fatal(err)
	}
	secrets, err := loadSecrets(context.Background(), root, db)
	if err != nil {
		t.Fatal(err)
	}
	return &Store{DB: db, secrets: secrets}
}

func checkpointTest(t *testing.T, root string, version int) MigrationCheckpoint {
	t.Helper()
	var db *sql.DB
	if version == 1 {
		db = versionOneTest(t, root)
	} else {
		db = versionStoreTest(t, root, version).DB
	}
	var checkpoint MigrationCheckpoint
	err := migrateWithCheckpoint(context.Background(), db, append(migrations()[:version], migration{version: version + 1, checksum: "fixture", sql: "invalid fixture SQL"}), func(conn *sql.Conn, from int) error {
		var err error
		checkpoint, err = createMigrationCheckpoint(context.Background(), root, conn, from, from+1, nil)
		return err
	})
	if err == nil || checkpoint.ID == "" {
		t.Fatal("failed migration did not retain a checkpoint", err)
	}
	db.Close()
	if _, err := VerifyMigrationCheckpoint(context.Background(), root, checkpoint.ID); err != nil {
		t.Fatal(err)
	}
	return checkpoint
}

func TestRecoverCheckpointToNewRoot(t *testing.T) {
	for _, version := range []int{1, 2, 3, 4, 5, 6, 7, schema.Current().Max} {
		t.Run(string(rune('0'+version)), func(t *testing.T) {
			root := t.TempDir()
			var plain []byte
			if version >= 2 {
				s := versionStoreTest(t, root, version)
				plain, _ = secretRow(t, s)
				s.Close()
			}
			checkpoint := checkpointTest(t, root, version)
			before, err := os.ReadFile(filepath.Join(root, "data/panel.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "recovered")
			if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, target); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(filepath.Join(root, "data/panel.sqlite"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("recovery changed original database", err)
			}
			db, err := sql.Open("sqlite", databaseURI(filepath.Join(target, "data/panel.sqlite"), "ro"))
			if err != nil {
				t.Fatal(err)
			}
			var restored int
			if err := db.QueryRow("PRAGMA user_version").Scan(&restored); err != nil || restored != version {
				t.Fatal("recovery upgraded the checkpoint", restored, err)
			}
			db.Close()
			if version >= 2 {
				s := openTest(t, target)
				var cipher []byte
				if err := s.DB.QueryRow("SELECT value_cipher FROM environment WHERE key='TEST_SECRET'").Scan(&cipher); err != nil {
					t.Fatal(err)
				}
				decoded, err := s.OpenSecret("environment", "TEST_SECRET", "value", cipher)
				if err != nil || !bytes.Equal(decoded, plain) {
					t.Fatal("restored secret cannot be decrypted", err)
				}
			}
			if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, target); err == nil {
				t.Fatal("recovery overwrote existing target")
			}
		})
	}
}

func TestCheckpointRefusesBusySource(t *testing.T) {
	root := t.TempDir()
	checkpoint := checkpointTest(t, root, 1)
	lock, err := platform.AcquireLock(filepath.Join(root, "instance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := VerifyMigrationCheckpoint(context.Background(), root, checkpoint.ID); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("verified active instance", err)
	}
	target := filepath.Join(t.TempDir(), "uncreated")
	if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, target); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("recovered active instance", err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy recovery created target", err)
	}
}

func TestRecoveryFaultsLeaveUnstartableRoot(t *testing.T) {
	for _, stage := range []string{"prepared", "copied", "verified", "cancel"} {
		t.Run(stage, func(t *testing.T) {
			root := t.TempDir()
			checkpoint := checkpointTest(t, root, 2)
			target := filepath.Join(t.TempDir(), "failed")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := recoverMigrationCheckpoint(ctx, root, checkpoint.ID, target, func(point string) error {
				if stage == "cancel" && point == "prepared" {
					cancel()
				}
				if point == stage {
					return errors.New("injected recovery fault")
				}
				return nil
			})
			if err == nil {
				t.Fatal("recovery fault reported success")
			}
			if stage == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("ignored cancellation", err)
			}
			if _, err := os.Stat(filepath.Join(target, recoveryPending)); err != nil {
				t.Fatal("failure marker lost", err)
			}
			if _, err := Open(context.Background(), target); !errors.Is(err, ErrRecoveryIncomplete) {
				t.Fatal("started incomplete recovery", err)
			}
			if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, target); err == nil {
				t.Fatal("adopted failed recovery root")
			}
		})
	}
}

func TestRecoveryRejectsUnsafeTargetAndIdentifiers(t *testing.T) {
	root := t.TempDir()
	checkpoint := checkpointTest(t, root, 1)
	for _, target := range []string{"", root, filepath.Join(root, "new"), t.TempDir()} {
		if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, target); err == nil {
			t.Fatal("accepted unsafe target", target)
		}
	}
	for _, id := range []string{"", "../panel.sqlite", "0", "F0123456789012345678901234567890"} {
		if _, err := VerifyMigrationCheckpoint(context.Background(), root, id); !errors.Is(err, ErrCheckpoint) {
			t.Fatal("accepted invalid checkpoint identifier", id, err)
		}
	}
	if runtime.GOOS != "windows" {
		parent := t.TempDir()
		linked := filepath.Join(t.TempDir(), "linked")
		if err := os.Symlink(parent, linked); err != nil {
			t.Fatal(err)
		}
		if _, err := RecoverMigrationCheckpoint(context.Background(), root, checkpoint.ID, filepath.Join(linked, "new")); err == nil {
			t.Fatal("accepted linked target parent")
		}
		if _, err := os.Stat(filepath.Join(parent, "new")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unsafe parent was written", err)
		}
	}
}
