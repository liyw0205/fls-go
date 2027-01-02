package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"fls-go/internal/platform"
)

const MaxStoredBusinessBackups = 5

var (
	ErrBusinessBackupContents = errors.New("invalid backup contents selection")
	backupNamePattern         = regexp.MustCompile(`^backup-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}\.zip$`)
)

// BusinessBackupFile describes a stored backup archive under the runtime root.
type BusinessBackupFile struct {
	Name      string   `json:"name"`
	Size      int64    `json:"size"`
	CreatedAt string   `json:"created_at"`
	Contents  []string `json:"contents"`
}

func validBackupName(name string) bool {
	return backupNamePattern.MatchString(name)
}

// ValidStoredBackupName reports whether name looks like a stored backup archive.
// WebDAV listings use it to hide unrelated files that happen to live in the
// same directory.
func ValidStoredBackupName(name string) bool { return validBackupName(name) }

func BackupSelection(contents []string) ([]string, error) {
	if len(contents) == 0 {
		return nil, ErrBusinessBackupContents
	}
	selected := map[string]bool{}
	for _, value := range contents {
		valid := false
		for _, category := range BackupContentCategories {
			if value == category {
				valid = true
				break
			}
		}
		if !valid || selected[value] {
			return nil, ErrBusinessBackupContents
		}
		selected[value] = true
	}
	result := make([]string, 0, len(selected))
	for _, category := range BackupContentCategories {
		if selected[category] {
			result = append(result, category)
		}
	}
	return result, nil
}

func backupDirectory(root *os.Root) (*os.Root, error) {
	dir, err := privateDirectory(root, "backups", false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return dir, err
}

// ListStoredBusinessBackups returns valid stored archives, newest first.
func ListStoredBusinessBackups(ctx context.Context, runtimeRoot string) ([]BusinessBackupFile, error) {
	return listStoredBusinessBackups(ctx, runtimeRoot, MaxStoredBusinessBackups)
}

func listStoredBusinessBackups(ctx context.Context, runtimeRoot string, limit int) ([]BusinessBackupFile, error) {
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := backupDirectory(root)
	if err != nil || dir == nil {
		return []BusinessBackupFile{}, err
	}
	defer dir.Close()
	list, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	entries, readErr := list.ReadDir(-1)
	closeErr := list.Close()
	if err := errors.Join(readErr, closeErr); err != nil && !errors.Is(readErr, io.EOF) {
		return nil, err
	}
	result := make([]BusinessBackupFile, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.Type().IsRegular() || !validBackupName(entry.Name()) {
			continue
		}
		archivePath := filepath.Join(root.Name(), "backups", entry.Name())
		info, err := os.Lstat(archivePath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		manifest, err := ReadBusinessBackupManifest(archivePath)
		if err != nil {
			continue
		}
		result = append(result, BusinessBackupFile{Name: entry.Name(), Size: info.Size(), CreatedAt: manifest.CreatedAt, Contents: BackupContents(manifest)})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt == result[j].CreatedAt {
			return result[i].Name > result[j].Name
		}
		return result[i].CreatedAt > result[j].CreatedAt
	})
	if limit > 0 && len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// ReadBusinessBackupManifest reads only the archive manifest for listing.
func ReadBusinessBackupManifest(archivePath string) (BusinessBackup, error) {
	var manifest BusinessBackup
	archive, reader, err := openBusinessBackup(archivePath)
	if err != nil {
		return manifest, err
	}
	defer archive.Close()
	var file *zip.File
	for _, item := range reader.File {
		if item.Name == "manifest.json" {
			file = item
			break
		}
	}
	if file == nil || file.UncompressedSize64 > maxBackupManifestBytes {
		return manifest, ErrBusinessBackup
	}
	stream, err := file.Open()
	if err != nil {
		return manifest, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stream, maxBackupManifestBytes+1))
	closeErr := stream.Close()
	if err := errors.Join(readErr, closeErr); err != nil || len(data) > maxBackupManifestBytes {
		return manifest, errors.Join(ErrBusinessBackup, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || decoder.Decode(new(any)) != io.EOF {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	if manifest.FormatVersion != BusinessBackupFormat || manifest.SchemaVersion < 0 || manifest.SchemaVersion > MaxSupportedBackupSchema || manifest.Entries == nil {
		return BusinessBackup{}, ErrBusinessBackup
	}
	if manifest.KeySHA256 != "" && !hexValue(manifest.KeySHA256, 32) {
		return BusinessBackup{}, ErrBusinessBackup
	}
	if _, err := time.Parse(time.RFC3339Nano, manifest.CreatedAt); err != nil {
		return BusinessBackup{}, ErrBusinessBackup
	}
	return manifest, nil
}

// CreateStoredBusinessBackup creates an online backup while the service is
// running. It writes the archive under the runtime backups directory and keeps
// at most MaxStoredBusinessBackups archives.
func CreateStoredBusinessBackup(ctx context.Context, runtimeRoot string, contents []string) (BusinessBackupFile, error) {
	result := BusinessBackupFile{}
	selected, err := BackupSelection(contents)
	if err != nil {
		return result, err
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return result, err
	}
	defer root.Close()
	if _, err := root.Lstat(recoveryPending); err == nil {
		return result, ErrRecoveryIncomplete
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}

	dir, err := privateDirectory(root, "backups", true)
	if err != nil {
		return result, err
	}
	defer dir.Close()
	result, err = createOnlineArchive(ctx, root, dir, selected)
	if err != nil {
		return result, err
	}
	// Local retention applies only to backups the user chose to keep locally.
	after, err := listStoredBusinessBackups(ctx, runtimeRoot, 0)
	if err == nil && len(after) > MaxStoredBusinessBackups {
		for _, old := range after[MaxStoredBusinessBackups:] {
			if old.Name != result.Name {
				_ = DeleteStoredBusinessBackup(ctx, runtimeRoot, old.Name)
			}
		}
	}
	return result, nil
}

// WithOnlineBusinessSnapshot uses the online SQLite image and archive writer
// without publishing to the manual backup list or consuming a retention slot.
func WithOnlineBusinessSnapshot(ctx context.Context, runtimeRoot string, use func(BusinessBackupFile, *os.File) error) error {
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := root.Lstat(recoveryPending); err == nil {
		return ErrRecoveryIncomplete
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	backups, err := privateDirectory(root, "backups", true)
	if err != nil {
		return err
	}
	defer backups.Close()
	dir, err := privateDirectory(backups, ".webdav-auto", true)
	if err != nil {
		return err
	}
	defer dir.Close()
	item, err := createOnlineArchive(ctx, root, dir, BackupContentCategories)
	if err != nil {
		return err
	}
	defer dir.Remove(item.Name)
	file, err := dir.Open(item.Name)
	if err != nil {
		return err
	}
	defer file.Close()
	return use(item, file)
}

func createOnlineArchive(ctx context.Context, root, dir *os.Root, selected []string) (BusinessBackupFile, error) {
	var result BusinessBackupFile
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return result, err
	}
	now := time.Now().UTC()
	name := "backup-" + now.Format("20060102-150405") + "-" + hex.EncodeToString(random[:]) + ".zip"
	if !validBackupName(name) {
		return result, errors.Join(ErrUnsafePath, errors.New("invalid backup name"))
	}
	if _, err := dir.Lstat(name); err == nil {
		return result, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	categories := make(map[string]bool, len(selected))
	for _, value := range selected {
		categories[value] = true
	}
	manifest, err := writeBusinessArchive(ctx, root, dir, name, categories, nil)
	if err != nil {
		return result, err
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return result, err
	}
	return BusinessBackupFile{Name: name, Size: info.Size(), CreatedAt: manifest.CreatedAt, Contents: BackupContents(manifest)}, nil
}

// OpenStoredBusinessBackup opens a stored archive by validated name.
func OpenStoredBusinessBackup(runtimeRoot, name string) (*os.File, os.FileInfo, error) {
	if !validBackupName(name) {
		return nil, nil, ErrUnsafePath
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	dir, err := backupDirectory(root)
	if err != nil {
		return nil, nil, err
	}
	if dir == nil {
		return nil, nil, os.ErrNotExist
	}
	defer dir.Close()
	file, err := privateFile(dir, name, os.O_RDONLY, MaxBusinessBackupBytes+(64<<20))
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, nil, ErrBusinessBackup
	}
	return file, info, nil
}

// DeleteStoredBusinessBackup removes one stored archive after syncing the directory.
func DeleteStoredBusinessBackup(ctx context.Context, runtimeRoot, name string) error {
	if !validBackupName(name) {
		return ErrUnsafePath
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := backupDirectory(root)
	if err != nil {
		return err
	}
	if dir == nil {
		return os.ErrNotExist
	}
	defer dir.Close()
	if _, err := dir.Lstat(name); err != nil {
		return err
	}
	if err := dir.Remove(name); err != nil {
		return err
	}
	return platform.SyncDirectory(dir)
}

// RestoreStoredArchive reads the pinned, server-created ZIP directly. Do not
// reserve twice the maximum archive size or apply the small upload ZIP limits.
func RestoreStoredArchive(ctx context.Context, runtimeRoot string, file *os.File, restoreID string, contents []string) (BusinessBackup, error) {
	info, err := file.Stat()
	if err != nil {
		return BusinessBackup{}, err
	}
	reader, err := zip.NewReader(file, info.Size())
	if err != nil {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	manifest, err := verifyBusinessBackup(ctx, reader)
	if err != nil {
		return BusinessBackup{}, err
	}
	return restoreIsolated(ctx, runtimeRoot, restoreID, reader, manifest, contents)
}

// StageStoredBackupArchive extracts and validates selected contents into an
// internal staging root under the runtime root, used by the pending restore that
// activates on restart.
func StageStoredBackupArchive(ctx context.Context, runtimeRoot, stageName string, file *os.File, contents []string) (BusinessBackup, error) {
	info, err := file.Stat()
	if err != nil {
		return BusinessBackup{}, err
	}
	reader, err := zip.NewReader(file, info.Size())
	if err != nil {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	manifest, err := verifyBusinessBackup(ctx, reader)
	if err != nil {
		return BusinessBackup{}, err
	}
	return stageRestoreArchive(ctx, runtimeRoot, stageName, reader, manifest, contents)
}

// StageBackupArchiveUpload saves an uploaded archive temporarily, verifies it,
// and extracts the selected contents into an internal staging root.
func StageBackupArchiveUpload(ctx context.Context, runtimeRoot, stageName string, source io.Reader, maxBytes int64, sha256 string, contents []string) (BusinessBackup, error) {
	if !hexValue(sha256, 32) || !validStageName(stageName) {
		return BusinessBackup{}, ErrBusinessBackup
	}
	return processBusinessBackupUpload(ctx, runtimeRoot, source, maxBytes, sha256, func(reader *zip.Reader, manifest BusinessBackup) (BusinessBackup, error) {
		return stageRestoreArchive(ctx, runtimeRoot, stageName, reader, manifest, contents)
	})
}

// StoredBusinessBackupDigest computes the archive digest used for restore identity.
func StoredBusinessBackupDigest(ctx context.Context, file *os.File) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, &contextReader{ctx: ctx, reader: file}); err != nil {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
