package store

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestBusinessBackupCapturesDatabaseKeyScriptsAndLogs(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	database, err := Open(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := database.SealSecret("bots", "telegram", "token", []byte("backup-secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, database.DB, "UPDATE bots SET token_cipher=? WHERE kind='telegram'", cipher)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, recoveryPending), []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateBusinessBackup(ctx, source, filepath.Join(t.TempDir(), "must-not-exist.zip")); !errors.Is(err, ErrRecoveryIncomplete) {
		t.Fatalf("backup accepted an incomplete recovery root: %v", err)
	}
	if err := os.Remove(filepath.Join(source, recoveryPending)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, recoveryComplete), []byte("recovery receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "data", ".fls-go-data.json"), []byte("installation owner"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"scripts", "log"} {
		root, err := openRuntimeRoot(source)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := privateDirectory(root, directory, true)
		root.Close()
		if err != nil {
			t.Fatal(err)
		}
		dir.Close()
	}
	for name, content := range map[string]string{"scripts/task.py": "print('task')", "log/run.log": "completed"} {
		if err := os.WriteFile(filepath.Join(source, filepath.FromSlash(name)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(t.TempDir(), "business.zip")
	created, err := CreateBusinessBackup(ctx, source, archive)
	if err != nil {
		t.Fatal(err)
	}
	archiveFiles, err := os.ReadDir(filepath.Dir(archive))
	if err != nil || len(archiveFiles) != 1 || archiveFiles[0].Name() != filepath.Base(archive) {
		t.Fatalf("backup left temporary files beside the archive: %v (%v)", archiveFiles, err)
	}
	if created.FormatVersion != BusinessBackupFormat || created.SchemaVersion == 0 || created.TotalBytes <= 100 || len(created.Entries) != 8 {
		t.Fatalf("unexpected backup manifest: %+v", created)
	}
	preview, err := PreviewBusinessBackup(ctx, archive)
	if err != nil {
		t.Fatal(err)
	}
	if preview.KeySHA256 != created.KeySHA256 || preview.TotalBytes != created.TotalBytes || len(preview.Entries) != len(created.Entries) {
		t.Fatalf("backup preview differs from export: created=%+v preview=%+v", created, preview)
	}
	upload, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Close()
	webPreview, err := PreviewBusinessBackupUpload(ctx, source, upload, MaxBusinessBackupBytes+(64<<20))
	if err != nil || webPreview.KeySHA256 != created.KeySHA256 || webPreview.TotalBytes != created.TotalBytes {
		t.Fatalf("uploaded backup preview differs: %+v (%v)", webPreview, err)
	}
	previewRoot, err := os.ReadDir(filepath.Join(source, ".backup-preview"))
	if err != nil || len(previewRoot) != 0 {
		t.Fatalf("preview upload was not removed: %v (%v)", previewRoot, err)
	}
	if _, err := upload.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	// A small compressed archive must not bypass the expanded-payload quota.
	info, err := upload.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < created.TotalBytes {
		if _, err := PreviewBusinessBackupUpload(ctx, source, upload, info.Size()); !errors.Is(err, ErrBusinessBackupTooLarge) {
			t.Fatalf("compressed payload bypassed upload preview quota: %v", err)
		}
	}
	stale := filepath.Join(source, ".backup-preview", "preview-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.zip")
	if err := os.WriteFile(stale, []byte("interrupted upload"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CleanupBusinessBackupPreviews(source); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted preview remains: %v", err)
	}
	restored := filepath.Join(t.TempDir(), "restored-runtime")
	if _, err := RestoreBusinessBackup(ctx, archive, restored); err != nil {
		t.Fatal("backup restore failed", err)
	}
	for name, expected := range map[string]string{"scripts/task.py": "print('task')", "log/run.log": "completed"} {
		actual, err := os.ReadFile(filepath.Join(restored, filepath.FromSlash(name)))
		if err != nil || string(actual) != expected {
			t.Fatalf("restored payload %s mismatch: %q (%v)", name, actual, err)
		}
	}
	restoredDB, err := Open(ctx, restored)
	if err != nil {
		t.Fatal("restored runtime database or key did not open", err)
	}
	var storedCipher []byte
	if err := restoredDB.DB.QueryRow("SELECT token_cipher FROM bots WHERE kind='telegram'").Scan(&storedCipher); err != nil {
		t.Fatal(err)
	}
	secret, err := restoredDB.OpenSecret("bots", "telegram", "token", storedCipher)
	if err != nil || string(secret) != "backup-secret" {
		t.Fatalf("restored database lost its encrypted business value: %q (%v)", secret, err)
	}
	if err := restoredDB.Close(); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(restored, "preserve-existing-target")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreBusinessBackup(ctx, archive, restored); !errors.Is(err, os.ErrExist) {
		t.Fatalf("restore overwrote an existing runtime: %v", err)
	}
	if contents, err := os.ReadFile(marker); err != nil || string(contents) != "keep" {
		t.Fatalf("existing restore target changed: %q (%v)", contents, err)
	}
	corruptArchive := filepath.Join(t.TempDir(), "corrupt.zip")
	corruptBusinessBackup(t, archive, corruptArchive)
	if _, err := PreviewBusinessBackup(ctx, corruptArchive); !errors.Is(err, ErrBusinessBackup) {
		t.Fatalf("preview accepted a changed payload: %v", err)
	}
	failedTarget := filepath.Join(t.TempDir(), "must-not-exist")
	if _, err := RestoreBusinessBackup(ctx, corruptArchive, failedTarget); err == nil {
		t.Fatal("restore accepted a changed payload")
	}
	if _, err := os.Stat(failedTarget); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed restore published a target: %v", err)
	}
	writingTarget := filepath.Join(t.TempDir(), "write-failed")
	injected := errors.New("injected restore failure")
	if _, err := restoreBusinessBackup(ctx, archive, writingTarget, func(string) error { return injected }); !errors.Is(err, injected) {
		t.Fatalf("restore ignored a failure before publication: %v", err)
	}
	remaining, err := os.ReadDir(filepath.Dir(writingTarget))
	if err != nil || len(remaining) != 0 {
		t.Fatalf("failed restore retained its target or stage: %v (%v)", remaining, err)
	}
	if _, err := CreateBusinessBackup(ctx, source, archive); !errors.Is(err, os.ErrExist) {
		t.Fatalf("backup export overwrote an existing archive: %v", err)
	}
}

func corruptBusinessBackup(t *testing.T, source, target string) {
	t.Helper()
	reader, err := zip.OpenReader(source)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	if err := protectSecret(target, output, true, false); err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(output)
	changed := false
	for _, entry := range reader.File {
		input, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		contents, readErr := io.ReadAll(input)
		closeErr := input.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			t.Fatal(err)
		}
		if entry.Name == "scripts/task.py" {
			contents[0] ^= 1
			changed = true
		}
		header := entry.FileHeader
		payload, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := payload.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if !changed {
		t.Fatal("test archive did not contain the expected payload")
	}
	if err := errors.Join(writer.Close(), output.Sync()); err != nil {
		t.Fatal(err)
	}
}
