package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBusinessBackupRebindsOnlyCopiedLogs(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	db, err := Open(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	root, err := openRuntimeRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"scripts", "log"} {
		dir, err := privateDirectory(root, name, true)
		if err != nil {
			t.Fatal(err)
		}
		dir.Close()
	}
	root.Close()
	content := []byte("authenticated backup log\n")
	digest := sha256.Sum256(content)
	hash := hex.EncodeToString(digest[:])
	original := make(map[string]string)
	for _, id := range []string{"native", "legacy"} {
		name := filepath.Join(source, "log", id+".log")
		file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := protectSecret(name, file, true, false); err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(content); err != nil {
			t.Fatal(err)
		}
		identity, err := backupLogIdentity(file)
		if err != nil {
			t.Fatal(err)
		}
		file.Close()
		original[id] = identity
		kind, resource := "run", "run"
		if id == "legacy" {
			kind, resource = "legacy", "legacy_run"
		}
		execTest(t, db.DB, "INSERT INTO logs(id,relative_path,source,resource_type,file_identity_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?)", id, id+".log", kind, resource, identity, testTime, testTime)
	}
	execTest(t, db.DB, "INSERT INTO logs(id,relative_path,source,resource_type,file_identity_json,created_at,updated_at) VALUES('missing','missing.log','run','run','{\"Inode\":123}',?,?)", testTime, testTime)
	execTest(t, db.DB, "INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,phase,version,created_at,updated_at) VALUES('import',?,21,'logs_pending',?,?,?)", hash, hash, testTime, testTime)
	execTest(t, db.DB, "INSERT INTO legacy_log_files(log_id,migration_id,source_path,content_sha256,size) VALUES('legacy','import','old.log',?,?)", hash, len(content))
	operationTest(t, db.DB, "original", "admin", strings.Repeat("c", 32))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "business.zip")
	if _, err := CreateBusinessBackup(ctx, source, archive); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored")
	if _, err := RestoreBusinessBackup(ctx, archive, target); err != nil {
		t.Fatal(err)
	}
	for _, runtimeRoot := range []string{source, target} {
		db, err := Open(ctx, runtimeRoot)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"native", "legacy"} {
			var identity, updated string
			if err := db.DB.QueryRow("SELECT file_identity_json,updated_at FROM logs WHERE id=?", id).Scan(&identity, &updated); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(filepath.Join(runtimeRoot, "log", id+".log"))
			if err != nil {
				t.Fatal(err)
			}
			actual, err := backupLogIdentity(file)
			file.Close()
			if err != nil || actual != identity || updated != testTime {
				t.Fatalf("%s %s identity mismatch: actual=%s db=%s updated=%s err=%v", runtimeRoot, id, actual, identity, updated, err)
			}
			if runtimeRoot == target && identity == original[id] {
				t.Fatal("restore retained original inode identity")
			}
		}
		var missing, legacyHash string
		var size, operations int
		if err := db.DB.QueryRow("SELECT file_identity_json FROM logs WHERE id='missing'").Scan(&missing); err != nil || missing != "{\"Inode\":123}" {
			t.Fatalf("unbacked log was changed: %s %v", missing, err)
		}
		if err := db.DB.QueryRow("SELECT content_sha256,size FROM legacy_log_files WHERE log_id='legacy'").Scan(&legacyHash, &size); err != nil || legacyHash != hash || size != len(content) {
			t.Fatalf("legacy evidence changed: %s %d %v", legacyHash, size, err)
		}
		if err := db.DB.QueryRow("SELECT count(*) FROM operations WHERE id='original' AND state='prepared'").Scan(&operations); err != nil || operations != 1 {
			t.Fatalf("operation changed: %d %v", operations, err)
		}
		if _, err := db.DB.Exec("UPDATE logs SET file_identity_json='{}' WHERE id='legacy'"); err == nil {
			t.Fatal("restored legacy immutability guard missing")
		}
		db.Close()
	}
	injected := errors.New("fail after log identities rebound")
	failed := filepath.Join(t.TempDir(), "failed")
	if _, err := restoreBusinessBackup(ctx, archive, failed, func(string) error { return injected }); !errors.Is(err, injected) {
		t.Fatal(err)
	}
	if remaining, err := os.ReadDir(filepath.Dir(failed)); err != nil || len(remaining) != 0 {
		t.Fatalf("failed restore published or retained stage: %v %v", remaining, err)
	}
}

func TestRestoredBusinessLogIdentityRejectsUnsafeFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix filesystem attack fixtures")
	}
	for _, attack := range []string{"digest", "symlink", "hardlink", "public", "parent-symlink", "traversal"} {
		t.Run(attack, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "log"), 0700); err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(dir, "log", "run.log")
			if err := os.WriteFile(name, []byte("log"), 0600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256([]byte("log"))
			entry := BusinessBackupEntry{Path: "log/run.log", Size: 3, SHA256: hex.EncodeToString(digest[:])}
			switch attack {
			case "digest":
				entry.SHA256 = strings.Repeat("0", 64)
			case "symlink":
				if err := os.Rename(name, name+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("run.log.real", name); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(name, name+".link"); err != nil {
					t.Fatal(err)
				}
			case "public":
				if err := os.Chmod(name, 0644); err != nil {
					t.Fatal(err)
				}
			case "parent-symlink":
				if err := os.Symlink(".", filepath.Join(dir, "log", "alias")); err != nil {
					t.Fatal(err)
				}
				entry.Path = "log/alias/run.log"
			case "traversal":
				entry.Path = "log/../log/run.log"
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if identity, err := restoredBusinessLogIdentity(context.Background(), root, entry); err == nil || identity != "" {
				t.Fatalf("accepted %s: identity=%s err=%v", attack, identity, err)
			}
		})
	}
}
