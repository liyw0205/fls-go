package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"strings"
	"testing"
)

func writeOnlineBackupFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestOnlineBackupCreatesListsRestoresSelectionAndDeletesWhileRunning(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	database, err := Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	writeOnlineBackupFile(t, root, "scripts/task.py", "print('online')\n")
	writeOnlineBackupFile(t, root, "log/run.log", "online log\n")

	backup, err := CreateStoredBusinessBackup(ctx, root, []string{"database", "scripts"})
	if err != nil {
		t.Fatalf("online backup failed: %v", err)
	}
	if strings.Join(backup.Contents, ",") != "database,scripts" {
		t.Fatalf("unexpected backup contents: %v", backup.Contents)
	}
	list, err := ListStoredBusinessBackups(ctx, root)
	if err != nil || len(list) != 1 || list[0].Name != backup.Name || list[0].Size == 0 {
		t.Fatalf("unexpected stored backups: %v (%v)", list, err)
	}

	file, _, err := OpenStoredBusinessBackup(root, backup.Name)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := StoredBusinessBackupDigest(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	restoreID := "restore-op_" + strings.Repeat("a", 32)
	if _, err := RestoreBusinessBackupUpload(ctx, root, file, MaxBusinessBackupBytes, digest, restoreID, "scripts"); err != nil {
		t.Fatalf("selective restore failed: %v", err)
	}
	file.Close()
	restoredRoot := filepath.Join(filepath.Dir(root), filepath.Base(root)+".restores", restoreID)
	if content, err := os.ReadFile(filepath.Join(restoredRoot, "scripts", "task.py")); err != nil || string(content) != "print('online')\n" {
		t.Fatalf("selected script was not restored: %q (%v)", content, err)
	}
	if _, err := os.Stat(filepath.Join(restoredRoot, "data", "panel.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected database should not be restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(restoredRoot, "log", "run.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected log should not be restored: %v", err)
	}

	// A backup without the database must still verify and restore.
	partial, err := CreateStoredBusinessBackup(ctx, root, []string{"scripts"})
	if err != nil || strings.Join(partial.Contents, ",") != "scripts" {
		t.Fatalf("partial backup failed: %v (%v)", partial, err)
	}
	if len(partial.Contents) != 1 || partial.Contents[0] != "scripts" {
		t.Fatalf("partial backup contents: %v", partial.Contents)
	}
	if err := DeleteStoredBusinessBackup(ctx, root, backup.Name); err != nil {
		t.Fatal(err)
	}
	if err := DeleteStoredBusinessBackup(ctx, root, backup.Name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleting a missing backup should report not found: %v", err)
	}
	list, err = ListStoredBusinessBackups(ctx, root)
	if err != nil || len(list) != 1 || list[0].Name != partial.Name {
		t.Fatalf("unexpected backups after delete: %v (%v)", list, err)
	}

	kept := []string{partial.Name}
	for index := len(list); index < MaxStoredBusinessBackups; index++ {
		item, err := CreateStoredBusinessBackup(ctx, root, []string{"scripts"})
		if err != nil {
			t.Fatalf("backup %d failed: %v", index, err)
		}
		kept = append(kept, item.Name)
	}
	// Creating one more backup rotates out the oldest instead of failing with a limit error.
	newest, err := CreateStoredBusinessBackup(ctx, root, []string{"scripts"})
	if err != nil {
		t.Fatalf("backup beyond the retention window must succeed, got %v", err)
	}
	list, err = ListStoredBusinessBackups(ctx, root)
	if err != nil || len(list) != MaxStoredBusinessBackups {
		t.Fatalf("expected %d rotated backups, got %d (%v)", MaxStoredBusinessBackups, len(list), err)
	}
	if _, _, err := OpenStoredBusinessBackup(root, kept[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oldest backup should have been evicted by rotation: %v", err)
	}
	file, _, openErr := OpenStoredBusinessBackup(root, newest.Name)
	if openErr != nil {
		t.Fatalf("newest backup missing after rotation: %v", openErr)
	}
	file.Close()
}

func TestOnlineBackupRejectsUnknownContentsAndRecoveryRoot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if _, err := CreateStoredBusinessBackup(ctx, root, []string{"database", "invented"}); !errors.Is(err, ErrBusinessBackupContents) {
		t.Fatalf("expected invalid contents, got %v", err)
	}
	if _, err := CreateStoredBusinessBackup(ctx, root, nil); !errors.Is(err, ErrBusinessBackupContents) {
		t.Fatalf("expected empty contents rejection, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, recoveryPending), []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateStoredBusinessBackup(ctx, root, []string{"scripts"}); !errors.Is(err, ErrRecoveryIncomplete) {
		t.Fatalf("expected recovery rejection, got %v", err)
	}
}
