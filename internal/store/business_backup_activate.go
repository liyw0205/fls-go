package store

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"fls-go/internal/platform"
)

// PendingRestoreFormat is the on-disk format of the pending restore marker.
const PendingRestoreFormat = 1

const pendingRestoreMarker = ".fls-go-restore-apply.json"

// PendingBusinessRestore records a validated restore that activates on restart.
type PendingBusinessRestore struct {
	FormatVersion int      `json:"format_version"`
	RestoreID     string   `json:"restore_id"`
	Principal     string   `json:"principal"`
	OperationID   string   `json:"operation_id"`
	RequestID     string   `json:"request_id,omitempty"`
	OperationVer  string   `json:"operation_version"`
	StageName     string   `json:"stage_name"`
	Contents      []string `json:"contents"`
	SchemaVersion int      `json:"schema_version"`
	BackupCreated string   `json:"backup_created_at"`
	PreviewFormat int      `json:"preview_format"`
	PreviewBytes  int64    `json:"preview_bytes"`
	PreviewCount  int      `json:"preview_entries"`
	RequestedAt   string   `json:"requested_at"`
}

// AppliedBusinessRestore describes a restore whose files were swapped into the
// runtime root while instance.lock was held. Schema migration happens right
// after via store.Open.
type AppliedBusinessRestore struct {
	Pending  PendingBusinessRestore
	ApplyErr string
}

// BackupPreviewSummary describes a staged restore for receipt results.
type BackupPreviewSummary struct {
	FormatVersion int
	CreatedAt     string
	SchemaVersion int
	TotalBytes    int64
	EntryCount    int
	Contents      []string
}

// PreviewSummary rebuilds the preview summary from the pending marker.
func (p PendingBusinessRestore) PreviewSummary() *BackupPreviewSummary {
	return &BackupPreviewSummary{
		FormatVersion: p.PreviewFormat, CreatedAt: p.BackupCreated, SchemaVersion: p.SchemaVersion,
		TotalBytes: p.PreviewBytes, EntryCount: p.PreviewCount, Contents: p.Contents,
	}
}

func (p PendingBusinessRestore) valid() bool {
	if p.FormatVersion != PendingRestoreFormat || !strings.HasPrefix(p.RestoreID, "restore-op_") || !hexValue(strings.TrimPrefix(p.RestoreID, "restore-op_"), 16) {
		return false
	}
	if p.OperationID != strings.TrimPrefix(p.RestoreID, "restore-") || p.StageName != RestoreStageName(p.RestoreID) {
		return false
	}
	if p.Principal == "" || len(p.Principal) > 200 || !hexValue(p.OperationVer, 32) {
		return false
	}
	contents, err := BackupSelection(p.Contents)
	if err != nil || !slices.Equal(contents, p.Contents) {
		return false
	}
	return p.SchemaVersion >= 0 && p.SchemaVersion <= MaxSupportedBackupSchema
}

// RestoreStageName returns the private staging directory name for a restore ID.
func RestoreStageName(restoreID string) string {
	return ".restore-stage-" + strings.TrimPrefix(restoreID, "restore-")
}

func validStageName(name string) bool {
	return strings.HasPrefix(name, ".restore-stage-op_") && hexValue(strings.TrimPrefix(name, ".restore-stage-op_"), 16)
}

// WritePendingBusinessRestore atomically writes the pending restore marker.
func WritePendingBusinessRestore(ctx context.Context, runtimeRoot string, pending PendingBusinessRestore) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !pending.valid() {
		return ErrBusinessBackup
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	tmp := ".fls-go-restore-apply.tmp"
	_ = root.Remove(tmp)
	if err := writePrivateFile(root, tmp, append(data, '\n')); err != nil {
		return err
	}
	if err := root.Rename(tmp, pendingRestoreMarker); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return platform.SyncDirectory(root)
}

// LoadPendingBusinessRestore returns nil when no restore is pending.
func LoadPendingBusinessRestore(ctx context.Context, runtimeRoot string) (*PendingBusinessRestore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readPendingMarker(root)
}

func readPendingMarker(root *os.Root) (*PendingBusinessRestore, error) {
	if _, err := root.Lstat(pendingRestoreMarker); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	file, err := privateFile(root, pendingRestoreMarker, os.O_RDONLY, 1<<20)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, ErrBusinessBackup
	}
	var pending PendingBusinessRestore
	if err := json.Unmarshal(data, &pending); err != nil || !pending.valid() {
		return nil, ErrBusinessBackup
	}
	return &pending, nil
}

// ClearPendingBusinessRestore removes the pending marker.
func ClearPendingBusinessRestore(runtimeRoot string) error {
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(pendingRestoreMarker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return platform.SyncDirectory(root)
}

// RemoveRestoreStage deletes a private staging directory for a restore ID.
func RemoveRestoreStage(runtimeRoot, stageName string) error {
	if !validStageName(stageName) {
		return ErrUnsafePath
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(stageName); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}

func stageRestoreArchive(ctx context.Context, runtimeRoot, stageName string, reader *zip.Reader, manifest BusinessBackup, contents []string) (BusinessBackup, error) {
	if !validStageName(stageName) {
		return BusinessBackup{}, ErrBusinessBackup
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer root.Close()
	if err := root.RemoveAll(stageName); err != nil {
		return BusinessBackup{}, err
	}
	return restoreVerifiedBackup(ctx, reader, manifest, root, stageName, ".fls-go-"+stageName+".part", nil, contents...)
}

// ApplyPendingBusinessRestore swaps validated staged files into the runtime
// root while instance.lock is held and before store.Open opens the database.
// Any failure rolls back replaced files and returns ApplyErr so startup continues.
func ApplyPendingBusinessRestore(ctx context.Context, runtimeRoot string) (*AppliedBusinessRestore, error) {
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	pending, err := readPendingMarker(root)
	if err != nil {
		_ = root.Remove(pendingRestoreMarker)
		return &AppliedBusinessRestore{ApplyErr: err.Error()}, nil
	}
	if pending == nil {
		return nil, nil
	}
	result := &AppliedBusinessRestore{Pending: *pending}
	if err := applyStagedFiles(ctx, root, *pending); err != nil {
		result.ApplyErr = err.Error()
		return result, nil
	}
	_ = root.Remove(pendingRestoreMarker)
	_ = platform.SyncDirectory(root)
	return result, nil
}

type restoreRollback struct {
	// Whole directory swaps: scripts / log
	dirSaves map[string]bool
	// Individual file swaps for database / data / secrets
	fileSaves []fileSave
	rollback  *os.Root
	root      *os.Root
}

type fileSave struct {
	live    string
	saved   string
	hadLive bool
	moved   bool
}

func applyStagedFiles(ctx context.Context, root *os.Root, pending PendingBusinessRestore) (resultErr error) {
	stage, err := privateDirectory(root, pending.StageName, false)
	if err != nil {
		return err
	}
	defer stage.Close()
	rollbackName := ".restore-rollback-" + pending.OperationID
	_ = root.RemoveAll(rollbackName)
	rollback, err := privateDirectory(root, rollbackName, true)
	if err != nil {
		return err
	}
	defer rollback.Close()
	defer root.RemoveAll(rollbackName)
	defer root.RemoveAll(pending.StageName)

	undo := &restoreRollback{dirSaves: map[string]bool{}, rollback: rollback, root: root}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, undo.restore())
		}
	}()

	selected := map[string]bool{}
	for _, category := range pending.Contents {
		selected[category] = true
	}
	// Whole-directory replacement for scripts and log so stale files are removed too.
	for _, dir := range []string{"scripts", "log"} {
		if !selected[dir] {
			continue
		}
		stagedDir := filepath.Join(stage.Name(), dir)
		if info, err := os.Stat(stagedDir); err != nil || !info.IsDir() {
			continue
		}
		if err := undo.swapDir(root, rollbackName, dir); err != nil {
			return err
		}
		// Copy staged directory recursively into a temp dir next to live, then rename.
		tmpDir := filepath.Join(root.Name(), ".restore-dir-"+dir)
		_ = os.RemoveAll(tmpDir)
		defer os.RemoveAll(tmpDir)
		if err := copyTree(stage, dir, tmpDir); err != nil {
			return err
		}
		liveDir := filepath.Join(root.Name(), dir)
		_ = os.MkdirAll(filepath.Dir(liveDir), 0700)
		if err := os.Rename(tmpDir, liveDir); err != nil {
			return err
		}
		undo.dirSaves[dir] = true
	}
	// File-level replacement for database (panel.sqlite + instance.key), data and secrets.
	files := make(map[string]bool)
	entries := 0
	err = filepath.WalkDir(stage.Name(), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return ErrBusinessBackup
		}
		entries++
		if entries > maxBackupEntries {
			return ErrBusinessBackup
		}
		rel, err := filepath.Rel(stage.Name(), path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		category := BackupContentCategory(slash)
		if category == "" || !selected[category] || category == "scripts" || category == "log" {
			return nil
		}
		files[slash] = true
		return nil
	})
	if err != nil {
		return err
	}
	// Instance key first, then database image, so panel.sqlite never pairs with a stale key for long.
	ordered := make([]string, 0, len(files))
	if files["secrets/instance.key"] {
		ordered = append(ordered, "secrets/instance.key")
	}
	for path := range files {
		if path != "secrets/instance.key" {
			ordered = append(ordered, path)
		}
	}
	slices.SortStableFunc(ordered, func(a, b string) int {
		if a == "data/panel.sqlite" {
			return 1
		}
		if b == "data/panel.sqlite" {
			return -1
		}
		return strings.Compare(a, b)
	})
	for _, slash := range ordered {
		if slash == "data/panel.sqlite" {
			for _, suffix := range []string{"-journal", "-wal", "-shm"} {
				_ = root.Remove("data/panel.sqlite" + suffix)
			}
		}
		if err := undo.swapFile(stage, filepath.FromSlash(slash), rollbackName); err != nil {
			return err
		}
	}
	return platform.SyncDirectory(root)
}

func (u *restoreRollback) swapDir(_ *os.Root, rollbackName, dir string) error {
	livePath := filepath.Join(u.root.Name(), dir)
	savedPath := filepath.Join(rollbackPath(rollbackName, u.root.Name()), dir+"-previous")
	if _, err := os.Lstat(livePath); err == nil {
		if err := os.Rename(livePath, savedPath); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func rollbackPath(rollbackName, root string) string { return filepath.Join(root, rollbackName) }

func (u *restoreRollback) swapFile(stage *os.Root, liveRel string, rollbackName string) error {
	// Write temp copy in live parent directory.
	parts := strings.Split(filepath.ToSlash(liveRel), "/")
	dirRel := strings.Join(parts[:len(parts)-1], "/")
	dirRoot, err := privateDirectory(u.root, dirRel, true)
	if err != nil {
		return err
	}
	defer dirRoot.Close()
	tmpName := ".restore-copy-" + backupRandHex()
	tmpPath := filepath.Join(dirRoot.Name(), tmpName)
	src, err := privateFile(stage, filepath.FromSlash(liveRel), os.O_RDONLY, MaxBusinessBackupBytes)
	if err != nil {
		return err
	}
	dst, err := dirRoot.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		src.Close()
		return err
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := errors.Join(src.Close(), dst.Sync(), dst.Close())
	if err := errors.Join(copyErr, closeErr); err != nil {
		_ = dirRoot.Remove(tmpName)
		return err
	}
	// Move existing live file into rollback if present.
	saveRelSlash := "files/" + strings.Join(parts, "/")
	saveDirRel := filepath.FromSlash(strings.Join(strings.Split(saveRelSlash, "/")[:len(parts)], "/"))
	if err := makePrivateDirs(u.rollback, saveDirRel); err != nil {
		_ = dirRoot.Remove(tmpName)
		return err
	}
	save := fileSave{live: strings.Join(parts, "/"), saved: saveRelSlash}
	if _, statErr := u.root.Lstat(save.live); statErr == nil {
		rollbackRoot, openErr := privateDirectory(u.rollback, "files", false)
		if openErr != nil {
			_ = dirRoot.Remove(tmpName)
			return openErr
		}
		// Rename relative to root for both source and target.
		rollbackRel := filepath.ToSlash(filepath.Join(rollbackName, filepath.FromSlash(save.saved)))
		renameErr := u.root.Rename(save.live, rollbackRel)
		rollbackRoot.Close()
		if renameErr != nil {
			_ = dirRoot.Remove(tmpName)
			return renameErr
		}
		save.hadLive = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		_ = dirRoot.Remove(tmpName)
		return statErr
	}
	u.fileSaves = append(u.fileSaves, save)
	tmpRootRel, err := filepath.Rel(u.root.Name(), tmpPath)
	if err != nil {
		return err
	}
	return u.root.Rename(tmpRootRel, save.live)
}

func makePrivateDirs(base *os.Root, relative string) error {
	current := base
	for _, part := range strings.Split(filepath.Clean(relative), string(os.PathSeparator)) {
		if part == "." || part == "" {
			continue
		}
		next, err := privateDirectory(current, part, true)
		if err != nil {
			return err
		}
		if current != base {
			current.Close()
		}
		current = next
	}
	if current != base {
		current.Close()
	}
	return nil
}

func (u *restoreRollback) restore() error {
	var result error
	for _, dir := range []string{"scripts", "log"} {
		if !u.dirSaves[dir] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(u.root.Name(), dir))
		saved := filepath.Join(u.rollback.Name(), dir+"-previous")
		if _, err := os.Stat(saved); err == nil {
			result = errors.Join(result, os.Rename(saved, filepath.Join(u.root.Name(), dir)))
		}
	}
	for i := len(u.fileSaves) - 1; i >= 0; i-- {
		save := u.fileSaves[i]
		live := filepath.FromSlash(save.live)
		if save.hadLive {
			result = errors.Join(result, u.root.Rename(filepath.FromSlash(save.saved), live))
		} else {
			_ = u.root.Remove(live)
		}
	}
	return result
}

func copyTree(root *os.Root, subDir, destination string) error {
	if err := os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	return filepath.WalkDir(filepath.Join(root.Name(), subDir), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(filepath.Join(root.Name(), subDir), path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !entry.Type().IsRegular() {
			return ErrBusinessBackup
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(dst, src)
		closeErr := errors.Join(src.Close(), dst.Sync(), dst.Close())
		return errors.Join(copyErr, closeErr)
	})
}

func backupRandHex() string {
	id, err := backupID()
	if err != nil {
		return "fallback"
	}
	return id
}
