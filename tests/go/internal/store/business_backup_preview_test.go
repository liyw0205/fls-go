package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"fls-go/internal/schema"
)

func TestPreviewZIPPreflightCountsActualDirectoryRecords(t *testing.T) {
	for _, test := range []struct {
		name     string
		actual   int
		reported int
		limit    int
		valid    bool
	}{
		{name: "two-at-cap-two", actual: 2, reported: 2, limit: 2, valid: true},
		{name: "three-at-cap-three", actual: 3, reported: 3, limit: 3, valid: true},
		{name: "three-exceed-cap-two", actual: 3, reported: 3, limit: 2},
		{name: "three-hidden-by-count-two", actual: 3, reported: 2, limit: 2},
		{name: "three-hidden-by-count-zero", actual: 3, reported: 0, limit: 3},
		{name: "two-overreported-as-three", actual: 2, reported: 3, limit: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			archive := previewTestZIP(t, test.actual)
			end := archive[len(archive)-22:]
			binary.LittleEndian.PutUint16(end[8:10], uint16(test.reported))
			binary.LittleEndian.PutUint16(end[10:12], uint16(test.reported))
			err := preflightPreviewZIP(context.Background(), bytes.NewReader(archive), int64(len(archive)), test.limit)
			if test.valid && err != nil {
				t.Fatalf("valid small ZIP rejected: %v", err)
			}
			if !test.valid && !errors.Is(err, ErrBusinessBackup) {
				t.Fatalf("actual=%d reported=%d cap=%d accepted: %v", test.actual, test.reported, test.limit, err)
			}
		})
	}
}

func TestPreviewZIPPreflightRejectsMalformedZIP64AndComments(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{name: "too-short", mutate: func(b []byte) []byte { return b[:21] }},
		{name: "bad-end-signature", mutate: func(b []byte) []byte { b[len(b)-22] ^= 1; return b }},
		{name: "multi-disk", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[len(b)-18:], 1)
			return b
		}},
		{name: "directory-on-other-disk", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[len(b)-16:], 1)
			return b
		}},
		{name: "different-disk-count", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[len(b)-14:], 0)
			return b
		}},
		{name: "zip64-count", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[len(b)-14:], 0xffff)
			binary.LittleEndian.PutUint16(b[len(b)-12:], 0xffff)
			return b
		}},
		{name: "zip64-directory-size", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[len(b)-10:], 0xffffffff)
			return b
		}},
		{name: "zip64-directory-offset", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[len(b)-6:], 0xffffffff)
			return b
		}},
		{name: "directory-length-mismatch", mutate: func(b []byte) []byte {
			end := b[len(b)-22:]
			binary.LittleEndian.PutUint32(end[12:16], binary.LittleEndian.Uint32(end[12:16])-1)
			return b
		}},
		{name: "bad-directory-signature", mutate: func(b []byte) []byte { b[previewTestDirectoryOffset(b)] ^= 1; return b }},
		{name: "directory-record-other-disk", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[previewTestDirectoryOffset(b)+34:], 1)
			return b
		}},
		{name: "record-extends-past-directory", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[previewTestDirectoryOffset(b)+28:], 0xffff)
			return b
		}},
		{name: "zip64-uncompressed-size", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[previewTestDirectoryOffset(b)+24:], 0xffffffff)
			return b
		}},
		{name: "zip64-compressed-size", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[previewTestDirectoryOffset(b)+20:], 0xffffffff)
			return b
		}},
		{name: "zip64-local-offset", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[previewTestDirectoryOffset(b)+42:], 0xffffffff)
			return b
		}},
		{name: "zip64-extra", mutate: func(b []byte) []byte {
			// Add a ZIP64 extended-information extra field to the central record,
			// keeping the directory length and final EOCD otherwise consistent.
			endOffset := len(b) - 22
			position := previewTestDirectoryOffset(b)
			binary.LittleEndian.PutUint16(b[position+30:], 12)
			extra := make([]byte, 12)
			binary.LittleEndian.PutUint16(extra, 0x0001)
			binary.LittleEndian.PutUint16(extra[2:], 8)
			b = append(b[:endOffset], append(extra, b[endOffset:]...)...)
			end := b[len(b)-22:]
			binary.LittleEndian.PutUint32(end[12:], binary.LittleEndian.Uint32(end[12:])+12)
			return b
		}},
		{name: "declared-comment-without-bytes", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[len(b)-2:], 1)
			return b
		}},
		{name: "trailing-archive-comment", mutate: func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[len(b)-2:], 7)
			return append(b, "comment"...)
		}},
		{name: "trailing-garbage", mutate: func(b []byte) []byte { return append(b, 0) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			archive := test.mutate(previewTestZIP(t, 1))
			if err := preflightPreviewZIP(context.Background(), bytes.NewReader(archive), int64(len(archive)), 2); !errors.Is(err, ErrBusinessBackup) {
				t.Fatalf("noncanonical ZIP accepted: %v", err)
			}
		})
	}
}

func TestPreviewZIPPreflightCancellation(t *testing.T) {
	for _, count := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("records-%d", count), func(t *testing.T) {
			archive := previewTestZIP(t, count)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := preflightPreviewZIP(ctx, bytes.NewReader(archive), int64(len(archive)), 3); !errors.Is(err, context.Canceled) {
				t.Fatalf("preflight ignored cancellation: %v", err)
			}
		})
	}
}

func TestPreviewBusinessBackupUploadUsesRuntimeScratchNotTMPDIR(t *testing.T) {
	archive, manifest := previewTestBackupArchive(t)
	root := t.TempDir()
	marker := filepath.Join(root, "keep-runtime-file")
	if err := os.WriteFile(marker, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	missingTemp := filepath.Join(t.TempDir(), "must-not-be-created")
	t.Setenv("TMPDIR", missingTemp)
	// A real, independently assembled DB/key archive reaches payload validation,
	// not just the ZIP/manifest path. No offline export or global temp is needed.
	preview, err := PreviewBusinessBackupUpload(context.Background(), root, bytes.NewReader(archive), 64<<20)
	if err != nil {
		t.Fatalf("upload verifier depended on TMPDIR: %v", err)
	}
	if !reflect.DeepEqual(preview, manifest) {
		t.Fatalf("uploaded manifest differs from fixture: got=%+v want=%+v", preview, manifest)
	}
	previewTestAssertEmptyScratch(t, root)
	if _, err := os.Lstat(missingTemp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("upload created its forbidden global temporary directory: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 2 {
		t.Fatalf("preview extracted payloads into runtime: %v (%v)", entries, err)
	}
	if content, err := os.ReadFile(marker); err != nil || string(content) != "unchanged" {
		t.Fatalf("preview changed runtime content: %q (%v)", content, err)
	}
}

func TestPreviewBusinessBackupUploadSizeFailureCleansArtifacts(t *testing.T) {
	archive, manifest := previewTestBackupArchive(t)
	if int64(len(archive)) >= manifest.TotalBytes {
		t.Fatalf("fixture must exercise expanded size cap: archive=%d expanded=%d", len(archive), manifest.TotalBytes)
	}
	for _, test := range []struct {
		name    string
		archive []byte
		limit   int64
	}{
		{name: "uploaded-byte-limit", archive: bytes.Repeat([]byte{'x'}, 65), limit: 64},
		{name: "expanded-payload-limit", archive: archive, limit: int64(len(archive))},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			result, err := PreviewBusinessBackupUpload(context.Background(), root, bytes.NewReader(test.archive), test.limit)
			if !errors.Is(err, ErrBusinessBackupTooLarge) || !reflect.DeepEqual(result, BusinessBackup{}) {
				t.Fatalf("size failure returned data or wrong error: %+v (%v)", result, err)
			}
			previewTestAssertEmptyScratch(t, root)
		})
	}
}

func TestPreviewBusinessBackupUploadCanceledCopyCleansArtifacts(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := PreviewBusinessBackupUpload(ctx, root, bytes.NewReader(previewTestZIP(t, 1)), 4096)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(result, BusinessBackup{}) {
		t.Fatalf("canceled upload returned data or wrong error: %+v (%v)", result, err)
	}
	previewTestAssertEmptyScratch(t, root)
}

func TestPreviewScratchStartupCleanupRecognizedPrivateSQLiteFiles(t *testing.T) {
	root, scratch := previewTestScratch(t)
	directory, err := os.OpenRoot(scratch)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		if err := writePrivateFile(directory, "panel.sqlite"+suffix, []byte("interrupted sqlite image")); err != nil {
			directory.Close()
			t.Fatal(err)
		}
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CleanupBusinessBackupPreviews(root); err != nil {
		t.Fatalf("startup cleanup rejected recognized private scratch: %v", err)
	}
	if _, err := os.Lstat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup retained its recognized scratch directory: %v", err)
	}
	previewTestAssertEmptyScratch(t, root)
}

func TestPreviewScratchStartupCleanupPreservesUnknownFile(t *testing.T) {
	root, scratch := previewTestScratch(t)
	for _, name := range []string{"panel.sqlite", "unknown-file"} {
		if err := os.WriteFile(filepath.Join(scratch, name), []byte("keep "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CleanupBusinessBackupPreviews(root); !errors.Is(err, ErrBusinessBackup) {
		t.Fatalf("startup accepted unknown scratch content: %v", err)
	}
	for _, name := range []string{"panel.sqlite", "unknown-file"} {
		if content, err := os.ReadFile(filepath.Join(scratch, name)); err != nil || string(content) != "keep "+name {
			t.Fatalf("startup removed or changed %s on rejected scratch: %q (%v)", name, content, err)
		}
	}
}

func TestPreviewScratchStartupCleanupPreservesSymlinkAndTarget(t *testing.T) {
	root, scratch := previewTestScratch(t)
	target := filepath.Join(t.TempDir(), "outside-scratch")
	if err := os.WriteFile(target, []byte("outside stays"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(scratch, "panel.sqlite-journal")
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "panel.sqlite"), []byte("recognized stays"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CleanupBusinessBackupPreviews(root); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("startup followed a scratch symlink: %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("startup removed the rejected symlink: %v (%v)", info, err)
	}
	for name, want := range map[string]string{target: "outside stays", filepath.Join(scratch, "panel.sqlite"): "recognized stays"} {
		if content, err := os.ReadFile(name); err != nil || string(content) != want {
			t.Fatalf("startup changed a file in or outside rejected scratch: %q (%v)", content, err)
		}
	}
}

func previewTestZIP(t *testing.T, count int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for i := 0; i < count; i++ {
		if _, err := writer.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("entry-%d", i), Method: zip.Store}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func previewTestDirectoryOffset(archive []byte) int {
	return int(binary.LittleEndian.Uint32(archive[len(archive)-6:]))
}

func previewTestBackupArchive(t *testing.T) ([]byte, BusinessBackup) {
	t.Helper()
	ctx := context.Background()
	source := t.TempDir()
	database, err := Open(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := database.SealSecret("bots", "telegram", "token", []byte("preview-fixture-secret"))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	if _, err := database.DB.ExecContext(ctx, "UPDATE bots SET token_cipher=? WHERE kind='telegram'", cipher); err != nil {
		database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	payloads := make(map[string][]byte)
	for _, name := range []string{"data/panel.sqlite", "secrets/instance.key"} {
		payloads[name], err = os.ReadFile(filepath.Join(source, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
	}
	payloads["scripts/task.py"] = []byte(strings.Repeat("print('preview')\n", 1024))
	keyHash := sha256.Sum256(payloads["secrets/instance.key"])
	manifest := BusinessBackup{
		FormatVersion: BusinessBackupFormat,
		CreatedAt:     "2026-01-01T00:00:00Z",
		SchemaVersion: schema.Current().Max,
		KeySHA256:     hex.EncodeToString(keyHash[:]),
		Entries:       make([]BusinessBackupEntry, 0, 7),
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, name := range []string{"data", "data/panel.sqlite", "log", "secrets", "secrets/instance.key", "scripts", "scripts/task.py"} {
		payload, regular := payloads[name]
		entry := BusinessBackupEntry{Path: name, Mode: 0700, Directory: !regular}
		header := &zip.FileHeader{Name: name + "/", Method: zip.Store}
		header.SetMode(os.ModeDir | 0700)
		if regular {
			digest := sha256.Sum256(payload)
			entry.Mode, entry.Size, entry.SHA256 = 0600, int64(len(payload)), hex.EncodeToString(digest[:])
			manifest.TotalBytes += entry.Size
			header.Name, header.Method = name, zip.Deflate
			header.SetMode(0600)
		}
		manifest.Entries = append(manifest.Entries, entry)
		target, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := target.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	header := &zip.FileHeader{Name: "manifest.json", Method: zip.Deflate}
	header.SetMode(0600)
	target, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Write(encoded); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes(), manifest
}

func previewTestScratch(t *testing.T) (string, string) {
	t.Helper()
	rootPath := t.TempDir()
	root, err := openRuntimeRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	preview, err := privateDirectory(root, ".backup-preview", true)
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Close()
	name := "scratch-" + strings.Repeat("a", 32)
	scratch, err := privateDirectory(preview, name, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := scratch.Close(); err != nil {
		t.Fatal(err)
	}
	return rootPath, filepath.Join(rootPath, ".backup-preview", name)
}

func previewTestAssertEmptyScratch(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, ".backup-preview"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("preview retained upload or SQLite scratch artifacts: %v (%v)", entries, err)
	}
	info, err := os.Stat(filepath.Join(root, ".backup-preview"))
	if err != nil || !info.IsDir() || !private(info) {
		t.Fatalf("preview directory is not private: %v (%v)", info, err)
	}
}
