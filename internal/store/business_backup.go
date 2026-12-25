package store

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/platform"
	"fls-go/internal/schema"
	"modernc.org/sqlite"
)

const (
	BusinessBackupFormat   = 1
	MaxBusinessBackupBytes = int64(8 << 30)
	maxBackupEntries       = 50000
	maxBackupManifestBytes = 16 << 20
)

var MaxSupportedBackupSchema = schema.Current().Max

var ErrBusinessBackup = errors.New("business backup is invalid, incomplete, unsafe, or incompatible")
var ErrBusinessBackupPublished = errors.New("backup or restore was published but its parent directory could not be synced")
var ErrBusinessBackupTooLarge = errors.New("backup exceeds the online preview limit")
var ErrBusinessBackupRestoreUnknown = errors.New("restore completion cannot be proven")

type BusinessBackupEntry struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
	Mode      uint32 `json:"mode"`
	Directory bool   `json:"directory,omitempty"`
}

type BusinessBackup struct {
	FormatVersion int                   `json:"format_version"`
	CreatedAt     string                `json:"created_at"`
	SchemaVersion int                   `json:"schema_version"`
	KeySHA256     string                `json:"key_sha256"`
	TotalBytes    int64                 `json:"total_bytes"`
	Entries       []BusinessBackupEntry `json:"entries"`
}

type backupInput struct {
	entry      BusinessBackupEntry
	root       *os.Root
	name       string
	info       os.FileInfo
	appendOnly bool
}

// CreateBusinessBackup requires the caller to stop the instance. It also
// acquires instance.lock so the database and managed files share one snapshot.
func CreateBusinessBackup(ctx context.Context, runtimeRoot, destination string) (BusinessBackup, error) {
	var result BusinessBackup
	root, lock, err := lockCheckpointSource(runtimeRoot)
	if err != nil {
		return result, err
	}
	defer root.Close()
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if _, err := root.Lstat(recoveryPending); err == nil {
		return result, ErrRecoveryIncomplete
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	absolute, err := filepath.Abs(destination)
	if err != nil || destination == "" {
		return result, errors.Join(ErrUnsafePath, err)
	}
	if relative, relErr := filepath.Rel(root.Name(), absolute); relErr != nil || relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative) {
		return result, errors.Join(ErrUnsafePath, relErr)
	}
	parent, err := openRuntimeRoot(filepath.Dir(absolute))
	if err != nil {
		return result, err
	}
	defer parent.Close()
	name := filepath.Base(absolute)
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00:") {
		return result, ErrUnsafePath
	}
	if _, err := parent.Lstat(name); err == nil {
		return result, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	return writeBusinessArchive(ctx, root, parent, name, nil, func() error { return lock.Verify(root, "instance.lock") })
}

// A nil selection denotes the offline, instance-locked full backup.
func writeBusinessArchive(ctx context.Context, root, parent *os.Root, name string, selected map[string]bool, verifyLock func() error) (BusinessBackup, error) {
	var result BusinessBackup
	id, err := backupID()
	if err != nil {
		return result, err
	}
	temporary := ".fls-go-backup-" + id + ".part"
	databaseImage := temporary + ".sqlite"
	archive, err := parent.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return result, err
	}
	if err := protectSecret(filepath.Join(parent.Name(), temporary), archive, true, false); err != nil {
		archive.Close()
		parent.Remove(temporary)
		return result, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = parent.Remove(temporary)
			_ = removeBackupDatabaseImage(parent, databaseImage)
		}
	}()

	imagePath := filepath.Join(parent.Name(), databaseImage)
	manifest := BusinessBackup{FormatVersion: BusinessBackupFormat, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), SchemaVersion: schema.Current().Max}
	if selected == nil || selected["database"] {
		manifest, err = createBackupDatabaseImage(ctx, root, imagePath, selected != nil)
		if err != nil {
			archive.Close()
			return result, err
		}
	}
	inputs, roots, err := collectBusinessBackupInputs(root, imagePath, selected)
	if err != nil {
		archive.Close()
		closeBackupRoots(roots)
		return result, err
	}
	defer closeBackupRoots(roots)
	var expectedBytes int64
	seen := make(map[string]bool, len(inputs))
	for _, input := range inputs {
		folded := strings.ToLower(input.entry.Path)
		if !validBusinessBackupPath(input.entry.Path) || seen[folded] {
			archive.Close()
			return BusinessBackup{}, ErrBusinessBackup
		}
		seen[folded] = true
		expectedBytes += input.entry.Size
		if expectedBytes > MaxBusinessBackupBytes {
			archive.Close()
			return BusinessBackup{}, ErrBusinessBackup
		}
	}
	available, err := platform.AvailableBytes(parent)
	if err != nil || uint64(expectedBytes+(32<<20)) > available {
		archive.Close()
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	writer := zip.NewWriter(archive)
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].entry.Path < inputs[j].entry.Path })
	result = manifest
	result.Entries = make([]BusinessBackupEntry, 0, len(inputs))
	result.TotalBytes = 0
	for _, input := range inputs {
		if err := ctx.Err(); err != nil {
			writer.Close()
			archive.Close()
			return BusinessBackup{}, err
		}
		entry, err := writeBackupEntry(ctx, writer, input)
		if err != nil {
			writer.Close()
			archive.Close()
			return BusinessBackup{}, err
		}
		result.Entries = append(result.Entries, entry)
		result.TotalBytes += entry.Size
		if result.TotalBytes > MaxBusinessBackupBytes || len(result.Entries) > maxBackupEntries {
			writer.Close()
			archive.Close()
			return BusinessBackup{}, ErrBusinessBackup
		}
	}
	if len(BackupContents(result)) == 0 {
		writer.Close()
		archive.Close()
		return BusinessBackup{}, ErrBusinessBackupContents
	}
	manifestBytes, err := json.Marshal(result)
	if err == nil && len(manifestBytes) > maxBackupManifestBytes {
		err = ErrBusinessBackup
	}
	if err == nil {
		var target io.Writer
		target, err = writer.CreateHeader(backupHeader("manifest.json", 0600, false))
		if err == nil {
			_, err = target.Write(append(manifestBytes, '\n'))
		}
	}
	if err == nil {
		err = writer.Close()
	} else {
		_ = writer.Close()
	}
	err = errors.Join(err, archive.Sync(), archive.Close())
	if err != nil {
		return BusinessBackup{}, err
	}
	if verifyLock != nil {
		if err := verifyLock(); err != nil {
			return BusinessBackup{}, err
		}
	}
	if err := removeBackupDatabaseImage(parent, databaseImage); err != nil {
		return BusinessBackup{}, err
	}
	if err := publishBusinessFile(parent, temporary, name); err != nil {
		return BusinessBackup{}, err
	}
	cleanup = false
	if err := platform.SyncDirectory(parent); err != nil {
		return result, errors.Join(ErrBusinessBackupPublished, err)
	}
	return result, nil
}

// PreviewBusinessBackup validates every payload digest and the encrypted
// database/key pairing without extracting scripts or logs to the runtime.
func PreviewBusinessBackup(ctx context.Context, archivePath string) (BusinessBackup, error) {
	archiveFile, reader, err := openBusinessBackup(archivePath)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer archiveFile.Close()
	return verifyBusinessBackup(ctx, reader)
}

// CleanupBusinessBackupPreviews is only called while holding instance.lock,
// before HTTP starts. Unknown names and unsafe files are left for maintenance.
func CleanupBusinessBackupPreviews(runtimeRoot string) error {
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := root.Lstat(".backup-preview"); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	directory, err := privateDirectory(root, ".backup-preview", false)
	if err != nil {
		return err
	}
	defer directory.Close()
	list, err := directory.Open(".")
	if err != nil {
		return err
	}
	defer list.Close()
	entries, err := list.ReadDir(101)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) > 100 {
		return ErrBusinessBackup
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "scratch-") && len(name) == 8+32 && hexValue(name[8:], 16) {
			if err := cleanupPreviewScratch(directory, name); err != nil {
				return err
			}
			continue
		}
		if len(name) != len("preview-")+32+len(".zip") || !strings.HasPrefix(name, "preview-") || !strings.HasSuffix(name, ".zip") || !hexValue(name[8:40], 16) {
			return ErrBusinessBackup
		}
		file, err := privateFile(directory, name, os.O_RDONLY, MaxBusinessBackupBytes+(64<<20))
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "scratch-") {
			continue
		}
		if err := directory.Remove(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

func cleanupPreviewScratch(parent *os.Root, name string) error {
	directory, err := privateDirectory(parent, name, false)
	if err != nil {
		return err
	}
	file, err := directory.Open(".")
	if err != nil {
		directory.Close()
		return err
	}
	entries, err := file.ReadDir(5)
	file.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		directory.Close()
		return err
	}
	if len(entries) > 4 {
		directory.Close()
		return ErrBusinessBackup
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "panel.sqlite", "panel.sqlite-journal", "panel.sqlite-wal", "panel.sqlite-shm":
		default:
			directory.Close()
			return ErrBusinessBackup
		}
		f, err := privateFile(directory, entry.Name(), os.O_RDONLY, MaxCheckpointSize)
		if err != nil {
			directory.Close()
			return err
		}
		if err := f.Close(); err != nil {
			directory.Close()
			return err
		}
	}
	for _, entry := range entries {
		if err := directory.Remove(entry.Name()); err != nil {
			directory.Close()
			return err
		}
	}
	if err := directory.Close(); err != nil {
		return err
	}
	return parent.Remove(name)
}

// PreviewBusinessBackupUpload stores an uploaded archive briefly in a private
// runtime-owned directory, validates it with the same archive verifier, and
// removes the temporary file before returning. It never extracts payloads into
// the runtime root and never exposes the full manifest to an API caller.
func PreviewBusinessBackupUpload(ctx context.Context, runtimeRoot string, source io.Reader, maxBytes int64) (result BusinessBackup, resultErr error) {
	return processBusinessBackupUpload(ctx, runtimeRoot, source, maxBytes, "", nil)
}

// RestoreBusinessBackupUpload never accepts a filesystem target from HTTP.
// The target is a new generated root under a private sibling of runtimeRoot.
func RestoreBusinessBackupUpload(ctx context.Context, runtimeRoot string, source io.Reader, maxBytes int64, sha256, restoreID string, contents ...string) (BusinessBackup, error) {
	if !hexValue(sha256, 32) || !strings.HasPrefix(restoreID, "restore-op_") || !hexValue(strings.TrimPrefix(restoreID, "restore-op_"), 16) {
		return BusinessBackup{}, ErrBusinessBackup
	}
	return processBusinessBackupUpload(ctx, runtimeRoot, source, maxBytes, sha256, func(reader *zip.Reader, manifest BusinessBackup) (BusinessBackup, error) {
		return restoreIsolated(ctx, runtimeRoot, restoreID, reader, manifest, contents)
	})
}

func restoreIsolated(ctx context.Context, runtimeRoot, restoreID string, reader *zip.Reader, manifest BusinessBackup, contents []string) (BusinessBackup, error) {
	if !strings.HasPrefix(restoreID, "restore-op_") || !hexValue(strings.TrimPrefix(restoreID, "restore-op_"), 16) {
		return BusinessBackup{}, ErrBusinessBackup
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer root.Close()
	if filepath.Dir(root.Name()) == root.Name() {
		return BusinessBackup{}, ErrUnsafePath
	}
	parent, err := openRuntimeRoot(filepath.Dir(root.Name()))
	if err != nil {
		return BusinessBackup{}, err
	}
	defer parent.Close()
	isolated, err := privateDirectory(parent, filepath.Base(root.Name())+".restores", true)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer isolated.Close()
	list, err := isolated.Open(".")
	if err != nil {
		return BusinessBackup{}, err
	}
	entries, err := list.ReadDir(11)
	list.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(entries) >= 10 {
		return BusinessBackup{}, ErrBusinessBackup
	}
	return restoreVerifiedBackup(ctx, reader, manifest, isolated, restoreID, ".fls-go-"+restoreID+".part", nil, contents...)
}

func processBusinessBackupUpload(ctx context.Context, runtimeRoot string, source io.Reader, maxBytes int64, expectedSHA string, action func(*zip.Reader, BusinessBackup) (BusinessBackup, error)) (result BusinessBackup, resultErr error) {
	actionSucceeded := false
	if source == nil || maxBytes < 22 || maxBytes > MaxBusinessBackupBytes+(64<<20) {
		return BusinessBackup{}, ErrBusinessBackup
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer root.Close()
	directory, err := privateDirectory(root, ".backup-preview", true)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer directory.Close()
	available, err := platform.AvailableBytes(directory)
	if err != nil || available < uint64(maxBytes*2+(16<<20)) {
		return BusinessBackup{}, errors.Join(errors.New("backup upload storage unavailable"), err)
	}
	id, err := backupID()
	if err != nil {
		return BusinessBackup{}, err
	}
	name := "preview-" + id + ".zip"
	file, err := directory.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return BusinessBackup{}, err
	}
	absolute := filepath.Join(directory.Name(), name)
	defer func() {
		_ = file.Close()
		if err := directory.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = BusinessBackup{}
			resultErr = errors.Join(resultErr, err)
			if actionSucceeded {
				resultErr = errors.Join(ErrBusinessBackupRestoreUnknown, resultErr)
			}
		}
	}()
	if err := protectSecret(absolute, file, true, false); err != nil {
		return BusinessBackup{}, err
	}
	hash := sha256.New()
	count, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(&contextReader{ctx: ctx, reader: source}, maxBytes+1))
	if count > maxBytes {
		return BusinessBackup{}, ErrBusinessBackupTooLarge
	}
	if err != nil || count < 22 {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	if expectedSHA != "" && hex.EncodeToString(hash.Sum(nil)) != expectedSHA {
		return BusinessBackup{}, ErrBusinessBackup
	}
	if err := file.Sync(); err != nil {
		return BusinessBackup{}, err
	}
	// Keep the uploaded descriptor pinned through validation and publication.
	// Never reopen an archive by path after binding the submitted digest.
	if err := preflightPreviewZIP(ctx, file, count, maxBackupEntries+1); err != nil {
		return BusinessBackup{}, err
	}
	reader, err := zip.NewReader(file, count)
	if err != nil {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	scratchName := "scratch-" + id
	scratch, err := privateDirectory(directory, scratchName, true)
	if err != nil {
		return BusinessBackup{}, err
	}
	scratch.Close()
	defer func() {
		if err := cleanupPreviewScratch(directory, scratchName); err != nil {
			result = BusinessBackup{}
			resultErr = errors.Join(resultErr, err)
			if actionSucceeded {
				resultErr = errors.Join(ErrBusinessBackupRestoreUnknown, resultErr)
			}
		}
	}()
	scratchPath := filepath.Join(directory.Name(), scratchName)
	manifest, err := verifyBusinessBackupLimit(ctx, reader, maxBytes, scratchPath)
	if err != nil {
		return BusinessBackup{}, err
	}
	if action == nil {
		return manifest, nil
	}
	result, resultErr = action(reader, manifest)
	actionSucceeded = resultErr == nil
	return result, resultErr
}

func preflightPreviewZIP(ctx context.Context, file io.ReaderAt, size int64, maxEntries int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if size < 22 {
		return ErrBusinessBackup
	}
	var end [22]byte
	if _, err := file.ReadAt(end[:], size-22); err != nil {
		return errors.Join(ErrBusinessBackup, err)
	}
	u16 := binary.LittleEndian.Uint16
	u32 := binary.LittleEndian.Uint32
	if u32(end[:4]) != 0x06054b50 || u16(end[4:6]) != 0 || u16(end[6:8]) != 0 || u16(end[20:22]) != 0 {
		return ErrBusinessBackup
	}
	count := int(u16(end[10:12]))
	if count > maxEntries || count == 0xffff || int(u16(end[8:10])) != count {
		return ErrBusinessBackup
	}
	start, length := int64(u32(end[16:20])), int64(u32(end[12:16]))
	if start+length != size-22 || start < 0 || length < 0 {
		return ErrBusinessBackup
	}
	position := start
	actual := 0
	for position < size-22 {
		if err := ctx.Err(); err != nil {
			return err
		}
		actual++
		if actual > maxEntries || actual > count {
			return ErrBusinessBackup
		}
		var header [46]byte
		if _, err := file.ReadAt(header[:], position); err != nil {
			return errors.Join(ErrBusinessBackup, err)
		}
		if u32(header[:4]) != 0x02014b50 || u16(header[34:36]) != 0 {
			return ErrBusinessBackup
		}
		if u32(header[20:24]) == 0xffffffff || u32(header[24:28]) == 0xffffffff || u32(header[42:46]) == 0xffffffff {
			return ErrBusinessBackup
		}
		extraLength := int(u16(header[30:32]))
		extra := make([]byte, extraLength)
		if extraLength > 0 {
			if _, err := file.ReadAt(extra, position+46+int64(u16(header[28:30]))); err != nil {
				return ErrBusinessBackup
			}
			for len(extra) > 0 {
				if len(extra) < 4 {
					return ErrBusinessBackup
				}
				length := int(u16(extra[2:4]))
				if length > len(extra)-4 || u16(extra[:2]) == 1 {
					return ErrBusinessBackup
				}
				extra = extra[4+length:]
			}
		}
		position += 46 + int64(u16(header[28:30])) + int64(u16(header[30:32])) + int64(u16(header[32:34]))
		if position > size-22 {
			return ErrBusinessBackup
		}
	}
	if actual != count {
		return ErrBusinessBackup
	}
	return nil
}

func createBackupDatabaseImage(ctx context.Context, root *os.Root, destination string, online bool) (BusinessBackup, error) {
	manifest := BusinessBackup{FormatVersion: BusinessBackupFormat, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), SchemaVersion: schema.Current().Max}
	if !online {
		for _, name := range []string{"panel.sqlite-journal", "panel.sqlite-wal", "panel.sqlite-shm"} {
			file, err := root.OpenRoot("data")
			if err != nil {
				return manifest, err
			}
			info, statErr := file.Lstat(name)
			file.Close()
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			if statErr != nil || !info.Mode().IsRegular() || info.Size() != 0 {
				return manifest, errors.Join(ErrBusinessBackup, statErr)
			}
		}
	}
	databasePath := filepath.Join(root.Name(), "data", "panel.sqlite")
	database, err := sql.Open("sqlite", databaseURI(databasePath, "ro"))
	if err != nil {
		return manifest, err
	}
	database.SetMaxOpenConns(1)
	defer database.Close()
	steps := migrations()
	version, err := migrationVersion(ctx, database, steps)
	if err != nil || version < 1 || version > len(steps) {
		return manifest, errors.Join(ErrBusinessBackup, err)
	}
	manifest.SchemaVersion = version
	manifest.KeySHA256, err = checkpointKey(ctx, database, version)
	if err != nil || !hexValue(manifest.KeySHA256, 32) {
		return manifest, errors.Join(ErrBusinessBackup, err)
	}
	if _, err := readCheckpointKey(root, manifest.KeySHA256); err != nil {
		return manifest, err
	}
	if !online {
		if err := validateCheckpointDatabase(ctx, databasePath, version, manifest.KeySHA256); err != nil {
			return manifest, err
		}
	}
	image, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return manifest, err
	}
	if err := protectSecret(destination, image, true, false); err != nil {
		image.Close()
		os.Remove(destination)
		return manifest, err
	}
	if err := image.Close(); err != nil {
		return manifest, err
	}
	connection, err := database.Conn(ctx)
	if err != nil {
		return manifest, err
	}
	err = connection.Raw(func(driverConn any) (result error) {
		backuper, ok := driverConn.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite backup API is unavailable")
		}
		backup, err := backuper.NewBackup(databaseURI(destination, "rw"))
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, backup.Finish()) }()
		for more := true; more; {
			if err := ctx.Err(); err != nil {
				return err
			}
			more, err = backup.Step(128)
			if err != nil {
				return err
			}
		}
		return nil
	})
	err = errors.Join(err, connection.Close())
	if err != nil {
		return manifest, err
	}
	if err := validateCheckpointDatabase(ctx, destination, version, manifest.KeySHA256); err != nil {
		return manifest, err
	}
	file, err := os.OpenFile(destination, os.O_RDWR, 0600)
	if err != nil {
		return manifest, err
	}
	var digest string
	digest, manifest.TotalBytes, err = fileDigest(ctx, file)
	closeErr := errors.Join(file.Sync(), file.Close())
	if err := errors.Join(err, closeErr); err != nil {
		return manifest, err
	}
	manifest.Entries = []BusinessBackupEntry{{Path: "data/panel.sqlite", Size: manifest.TotalBytes, SHA256: digest, Mode: 0600}}
	return manifest, nil
}

func collectBusinessBackupInputs(root *os.Root, imagePath string, selected map[string]bool) ([]backupInput, []*os.Root, error) {
	inputs := make([]backupInput, 0)
	roots := make([]*os.Root, 0, 4)
	for _, name := range []string{"data", "secrets", "scripts", "log"} {
		var directory *os.Root
		var err error
		if name == "data" {
			directory, err = runtimeDataDirectory(root)
		} else {
			directory, err = privateDirectory(root, name, false)
		}
		if err != nil {
			return nil, roots, err
		}
		roots = append(roots, directory)
		if selected != nil && !selected[name] && !(name == "secrets" && selected["database"]) {
			inputs = append(inputs, backupInput{entry: BusinessBackupEntry{Path: name, Mode: 0700, Directory: true}, root: directory})
			continue
		}
		found, err := collectBackupTree(directory, ".", name, selected)
		if err != nil {
			return nil, roots, err
		}
		for _, item := range found {
			if name == "data" && (item.name == "panel.sqlite" || item.name == "migration-checkpoints" || item.name == "panel.sqlite-journal" || item.name == "panel.sqlite-wal" || item.name == "panel.sqlite-shm") {
				continue
			}
			inputs = append(inputs, item)
			if len(inputs) > maxBackupEntries {
				return nil, roots, ErrBusinessBackup
			}
		}
	}
	if selected != nil && !selected["database"] {
		return inputs, roots, nil
	}
	imageInfo, err := os.Stat(imagePath)
	if err != nil {
		return nil, roots, err
	}
	inputs = append(inputs, backupInput{entry: BusinessBackupEntry{Path: "data/panel.sqlite", Size: imageInfo.Size(), Mode: 0600}, name: imagePath})
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].entry.Path < inputs[j].entry.Path })
	return inputs, roots, nil
}

func collectBackupTree(root *os.Root, diskRoot, archiveRoot string, selected map[string]bool) ([]backupInput, error) {
	inputs := []backupInput{{entry: BusinessBackupEntry{Path: archiveRoot, Mode: 0700, Directory: true}, root: root}}
	var total int64
	var walk func(string, string) error
	walk = func(diskName, archiveName string) error {
		file, err := root.Open(diskName)
		if err != nil {
			return err
		}
		children, err := file.ReadDir(maxBackupEntries + 1)
		closeErr := file.Close()
		if errors.Is(err, io.EOF) {
			err = nil
		}
		if err := errors.Join(err, closeErr); err != nil {
			return err
		}
		if len(children) > maxBackupEntries {
			return ErrBusinessBackup
		}
		sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
		for _, child := range children {
			if archiveRoot == "data" && diskName == "." && (child.Name() == "migration-checkpoints" || child.Name() == ".fls-go-data.json") {
				continue
			}
			diskPath := path.Join(diskName, child.Name())
			archivePath := path.Join(archiveName, child.Name())
			if selected != nil && (!selected[BackupContentCategory(archivePath)] || archivePath == "data/panel.sqlite" || archivePath == "data/panel.sqlite-journal" || archivePath == "data/panel.sqlite-wal" || archivePath == "data/panel.sqlite-shm") {
				continue
			}
			if !validBusinessBackupPath(archivePath) {
				return ErrBusinessBackup
			}
			info, err := root.Lstat(diskPath)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				return errors.Join(ErrBusinessBackup, err)
			}
			if info.IsDir() {
				inputs = append(inputs, backupInput{entry: BusinessBackupEntry{Path: archivePath, Mode: uint32(info.Mode().Perm()), Directory: true}, root: root, name: diskPath})
				if len(inputs) > maxBackupEntries {
					return ErrBusinessBackup
				}
				if err := walk(diskPath, archivePath); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				return ErrBusinessBackup
			}
			total += info.Size()
			if total > MaxBusinessBackupBytes {
				return ErrBusinessBackup
			}
			inputs = append(inputs, backupInput{entry: BusinessBackupEntry{Path: archivePath, Size: info.Size(), Mode: uint32(info.Mode().Perm())}, root: root, name: diskPath, info: info, appendOnly: selected != nil && archiveRoot == "log"})
			if len(inputs) > maxBackupEntries {
				return ErrBusinessBackup
			}
		}
		return nil
	}
	if err := walk(diskRoot, archiveRoot); err != nil {
		return nil, err
	}
	return inputs, nil
}

func writeBackupEntry(ctx context.Context, writer *zip.Writer, input backupInput) (BusinessBackupEntry, error) {
	entry := input.entry
	headerName := entry.Path
	if entry.Directory {
		headerName += "/"
	}
	header := backupHeader(headerName, os.FileMode(entry.Mode), entry.Directory)
	target, err := writer.CreateHeader(header)
	if err != nil {
		return entry, err
	}
	if entry.Directory {
		entry.Size, entry.SHA256 = 0, ""
		return entry, nil
	}
	var source *os.File
	if input.root != nil {
		source, err = input.root.Open(input.name)
	} else {
		source, err = os.Open(input.name)
	}
	if err != nil {
		return entry, err
	}
	// Capture just the prefix present at enumeration, even if a running task appends more output.
	unchanged := func(a, b os.FileInfo) bool {
		return os.SameFile(a, b) && (input.appendOnly && b.Size() > a.Size() || b.Size() == a.Size() && a.ModTime().Equal(b.ModTime()))
	}
	before, err := source.Stat()
	if err != nil || !before.Mode().IsRegular() || input.info != nil && !unchanged(input.info, before) || backupRegularFile(source) != nil {
		source.Close()
		return entry, errors.Join(ErrBusinessBackup, err)
	}
	hash := sha256.New()
	limit := entry.Size + 1
	if input.appendOnly {
		limit = entry.Size
	}
	count, err := io.Copy(io.MultiWriter(target, hash), io.LimitReader(&contextReader{ctx: ctx, reader: source}, limit))
	if err != nil || count != entry.Size {
		source.Close()
		return entry, errors.Join(ErrBusinessBackup, err)
	}
	after, err := source.Stat()
	regularErr := backupRegularFile(source)
	closeErr := source.Close()
	if err != nil || closeErr != nil || regularErr != nil || !unchanged(before, after) {
		return entry, errors.Join(ErrBusinessBackup, err, regularErr, closeErr)
	}
	entry.Size, entry.SHA256 = count, hex.EncodeToString(hash.Sum(nil))
	return entry, nil
}

func backupHeader(name string, mode os.FileMode, directory bool) *zip.FileHeader {
	header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)}
	if directory {
		header.Method = zip.Store
		mode |= os.ModeDir
	}
	header.SetMode(mode)
	return header
}

func openBusinessBackup(archivePath string) (*os.File, *zip.Reader, error) {
	absolute, err := filepath.Abs(archivePath)
	if err != nil || archivePath == "" {
		return nil, nil, errors.Join(ErrBusinessBackup, err)
	}
	parent, err := openRuntimeRoot(filepath.Dir(absolute))
	if err != nil {
		return nil, nil, errors.Join(ErrBusinessBackup, err)
	}
	defer parent.Close()
	name := filepath.Base(absolute)
	file, err := privateFile(parent, name, os.O_RDONLY, MaxBusinessBackupBytes+(64<<20))
	if err != nil {
		return nil, nil, errors.Join(ErrBusinessBackup, err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() < 22 {
		file.Close()
		return nil, nil, errors.Join(ErrBusinessBackup, err)
	}
	reader, err := zip.NewReader(file, info.Size())
	if err != nil {
		file.Close()
		return nil, nil, errors.Join(ErrBusinessBackup, err)
	}
	return file, reader, nil
}

func verifyBusinessBackup(ctx context.Context, reader *zip.Reader) (BusinessBackup, error) {
	return verifyBusinessBackupLimit(ctx, reader, MaxBusinessBackupBytes)
}

func verifyBusinessBackupLimit(ctx context.Context, reader *zip.Reader, maxBytes int64, scratch ...string) (BusinessBackup, error) {
	var result BusinessBackup
	if len(reader.File) < 6 || len(reader.File) > maxBackupEntries+1 {
		return result, ErrBusinessBackup
	}
	var manifestFile *zip.File
	files := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		if _, exists := files[file.Name]; exists {
			return result, ErrBusinessBackup
		}
		files[file.Name] = file
		if file.Name == "manifest.json" {
			manifestFile = file
		}
	}
	if manifestFile == nil || manifestFile.UncompressedSize64 > maxBackupManifestBytes {
		return result, ErrBusinessBackup
	}
	manifestReader, err := manifestFile.Open()
	if err != nil {
		return result, err
	}
	manifestBytes, readErr := io.ReadAll(io.LimitReader(manifestReader, maxBackupManifestBytes+1))
	closeErr := manifestReader.Close()
	if err := errors.Join(readErr, closeErr); err != nil || len(manifestBytes) > maxBackupManifestBytes {
		return result, errors.Join(ErrBusinessBackup, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(manifestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil || decoder.Decode(new(any)) != io.EOF {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	if result.FormatVersion != BusinessBackupFormat || result.SchemaVersion < 0 || result.SchemaVersion > MaxSupportedBackupSchema || result.KeySHA256 != "" && !hexValue(result.KeySHA256, 32) || result.TotalBytes < 0 || result.TotalBytes > MaxBusinessBackupBytes || result.Entries == nil || len(result.Entries) != len(reader.File)-1 {
		return BusinessBackup{}, ErrBusinessBackup
	}
	if result.TotalBytes > maxBytes {
		return BusinessBackup{}, ErrBusinessBackupTooLarge
	}
	if _, err := time.Parse(time.RFC3339Nano, result.CreatedAt); err != nil {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	seen := make(map[string]BusinessBackupEntry, len(result.Entries))
	var total int64
	for _, entry := range result.Entries {
		if !validBusinessBackupPath(entry.Path) || entry.Mode > 0777 || entry.Size < 0 || entry.Directory && (entry.Size != 0 || entry.SHA256 != "") || !entry.Directory && !hexValue(entry.SHA256, 32) {
			return BusinessBackup{}, ErrBusinessBackup
		}
		if entry.Path == "secrets/instance.key" && (entry.Directory || entry.Size != 32) || entry.Path == "data/panel.sqlite" && (entry.Directory || entry.Size < 100 || entry.Size > MaxCheckpointSize) {
			return BusinessBackup{}, ErrBusinessBackup
		}
		folded := strings.ToLower(entry.Path)
		if _, exists := seen[folded]; exists {
			return BusinessBackup{}, ErrBusinessBackup
		}
		seen[folded] = entry
		file := files[entry.Path]
		if entry.Directory {
			file = files[entry.Path+"/"]
		}
		if file == nil || entry.Directory != file.FileInfo().IsDir() || file.Mode()&os.ModeSymlink != 0 || !entry.Directory && !file.Mode().IsRegular() || int64(file.UncompressedSize64) != entry.Size {
			return BusinessBackup{}, ErrBusinessBackup
		}
		if !entry.Directory {
			total += entry.Size
			if total > MaxBusinessBackupBytes {
				return BusinessBackup{}, ErrBusinessBackup
			}
		}
		if path.Dir(entry.Path) != "." {
			parent := seen[strings.ToLower(path.Dir(entry.Path))]
			if !parent.Directory {
				return BusinessBackup{}, ErrBusinessBackup
			}
		}
	}
	if total != result.TotalBytes || !seen["data"].Directory || !seen["secrets"].Directory || !seen["scripts"].Directory || !seen["log"].Directory || seen["data/panel.sqlite"].Directory || seen["secrets/instance.key"].Directory {
		return BusinessBackup{}, ErrBusinessBackup
	}
	// The database, key and expected key digest must be present together or all absent.
	db, hasDB := seen["data/panel.sqlite"]
	key, hasKey := seen["secrets/instance.key"]
	if hasDB != hasKey || hasDB != (result.KeySHA256 != "") || hasDB && (db.Path != "data/panel.sqlite" || key.Path != "secrets/instance.key") {
		return BusinessBackup{}, ErrBusinessBackup
	}
	for archiveName := range files {
		if archiveName == "manifest.json" {
			continue
		}
		name := strings.TrimSuffix(archiveName, "/")
		if _, ok := seen[strings.ToLower(name)]; !ok {
			return BusinessBackup{}, ErrBusinessBackup
		}
	}
	return verifyBusinessBackupPayloads(ctx, reader, result, scratch...)
}

func validBusinessBackupPath(name string) bool {
	if name == "" || !utf8.ValidString(name) || path.IsAbs(name) || path.Clean(name) != name || strings.ContainsAny(name, "\\\x00:<>\"|?*") || len(name) > 4096 {
		return false
	}
	for _, value := range name {
		if value < 32 || value == 127 {
			return false
		}
	}
	parts := strings.Split(name, "/")
	first := parts[0]
	if first != "data" && first != "secrets" && first != "scripts" && first != "log" {
		return false
	}
	for _, part := range parts[1:] {
		base := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
		if part == "" || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || base == "CONIN$" || base == "CONOUT$" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
			return false
		}
	}
	return true
}

func verifyBusinessBackupPayloads(ctx context.Context, reader *zip.Reader, manifest BusinessBackup, scratch ...string) (BusinessBackup, error) {
	var temporary string
	var err error
	if len(scratch) == 1 {
		temporary = scratch[0]
	} else {
		temporary, err = os.MkdirTemp("", "fls-go-backup-preview-")
		if err != nil {
			return BusinessBackup{}, err
		}
		defer os.RemoveAll(temporary)
	}
	directory, err := os.Open(temporary)
	if err != nil {
		return BusinessBackup{}, err
	}
	if err := errors.Join(protectSecret(temporary, directory, true, true), directory.Close()); err != nil {
		return BusinessBackup{}, err
	}
	databasePath := filepath.Join(temporary, "panel.sqlite")
	key := make([]byte, 0, 32)
	byName := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		byName[strings.TrimSuffix(file.Name, "/")] = file
	}
	for _, item := range manifest.Entries {
		if err := ctx.Err(); err != nil {
			return BusinessBackup{}, err
		}
		file := byName[item.Path]
		if item.Directory {
			continue
		}
		input, err := file.Open()
		if err != nil {
			return BusinessBackup{}, err
		}
		var destination io.Writer = io.Discard
		var output *os.File
		var keyData bytes.Buffer
		if item.Path == "data/panel.sqlite" {
			output, err = os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				input.Close()
				return BusinessBackup{}, err
			}
			if err := protectSecret(databasePath, output, true, false); err != nil {
				input.Close()
				output.Close()
				return BusinessBackup{}, err
			}
			destination = output
		} else if item.Path == "secrets/instance.key" {
			destination = &keyData
		}
		hash := sha256.New()
		count, copyErr := io.Copy(io.MultiWriter(destination, hash), io.LimitReader(&contextReader{ctx: ctx, reader: input}, item.Size+1))
		closeErr := input.Close()
		if output != nil {
			closeErr = errors.Join(closeErr, output.Sync(), output.Close())
		}
		if err := errors.Join(err, copyErr, closeErr); err != nil || count != item.Size || hex.EncodeToString(hash.Sum(nil)) != item.SHA256 {
			return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
		}
		if item.Path == "secrets/instance.key" {
			key = keyData.Bytes()
		}
	}
	if len(key) > 0 {
		keyHash := sha256.Sum256(key)
		if len(key) != 32 || manifest.KeySHA256 == "" || hex.EncodeToString(keyHash[:]) != manifest.KeySHA256 {
			return BusinessBackup{}, ErrBusinessBackup
		}
	} else if manifest.KeySHA256 != "" {
		return BusinessBackup{}, ErrBusinessBackup
	}
	if manifest.KeySHA256 != "" {
		if err := validateBusinessBackupDatabase(ctx, databasePath, manifest.SchemaVersion, manifest.KeySHA256); err != nil {
			return BusinessBackup{}, err
		}
	}
	return manifest, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(value []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(value)
}

func backupID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func closeBackupRoots(roots []*os.Root) {
	for _, root := range roots {
		if root != nil {
			_ = root.Close()
		}
	}
}

func removeBackupDatabaseImage(parent *os.Root, name string) error {
	var result error
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		if err := parent.Remove(name + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	return result
}

// RestoreBusinessBackup builds a complete private runtime root beside the
// destination and publishes it only after all files and the DB/key pair verify.
func RestoreBusinessBackup(ctx context.Context, archivePath, target string) (result BusinessBackup, resultErr error) {
	return restoreBusinessBackup(ctx, archivePath, target, nil)
}

func restoreBusinessBackup(ctx context.Context, archivePath, target string, point func(string) error) (BusinessBackup, error) {
	archive, reader, err := openBusinessBackup(archivePath)
	if err != nil {
		return BusinessBackup{}, err
	}
	defer archive.Close()
	manifest, err := verifyBusinessBackup(ctx, reader)
	if err != nil {
		return BusinessBackup{}, err
	}
	absolute, err := filepath.Abs(target)
	if err != nil || target == "" {
		return BusinessBackup{}, errors.Join(ErrUnsafePath, err)
	}
	parent, err := openRuntimeRoot(filepath.Dir(absolute))
	if err != nil {
		return BusinessBackup{}, err
	}
	defer parent.Close()
	name := filepath.Base(absolute)
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00:") {
		return BusinessBackup{}, ErrUnsafePath
	}
	id, err := backupID()
	if err != nil {
		return BusinessBackup{}, err
	}
	return restoreVerifiedBackup(ctx, reader, manifest, parent, name, ".fls-go-restore-"+id+".part", point)
}

// Extraction checks every copied payload against the already verified manifest.
func restoreVerifiedBackup(ctx context.Context, reader *zip.Reader, manifest BusinessBackup, parent *os.Root, name, stageName string, point func(string) error, contents ...string) (result BusinessBackup, resultErr error) {
	if len(contents) != 0 {
		available := BackupContents(manifest)
		selected, err := BackupSelection(contents)
		if err != nil {
			return BusinessBackup{}, err
		}
		for _, category := range selected {
			if !slices.Contains(available, category) {
				return BusinessBackup{}, ErrBusinessBackupContents
			}
		}
		// All subsequent steps (including directory sync and log rebinding) must
		// operate on the exact subset that will be extracted.
		entries := make([]BusinessBackupEntry, 0, len(manifest.Entries))
		manifest.TotalBytes = 0
		for _, entry := range manifest.Entries {
			category := BackupContentCategory(entry.Path)
			if category == "" || slices.Contains(selected, category) {
				entries = append(entries, entry)
				manifest.TotalBytes += entry.Size
			}
		}
		manifest.Entries = entries
		if !slices.Contains(selected, "database") {
			manifest.KeySHA256 = ""
		}
	}
	available, err := platform.AvailableBytes(parent)
	if err != nil || uint64(manifest.TotalBytes+(16<<20)) > available {
		return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
	}
	if _, err := parent.Lstat(name); err == nil {
		return BusinessBackup{}, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return BusinessBackup{}, err
	}
	if err := parent.Mkdir(stageName, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return BusinessBackup{}, errors.Join(ErrBusinessBackupRestoreUnknown, err)
		}
		return BusinessBackup{}, err
	}
	published := false
	var stage *os.Root
	defer func() {
		if stage != nil {
			_ = stage.Close()
		}
		if !published {
			if err := parent.RemoveAll(stageName); err != nil {
				resultErr = errors.Join(resultErr, ErrBusinessBackupRestoreUnknown, err)
			}
		}
	}()
	stagePath := filepath.Join(parent.Name(), stageName)
	stageFile, err := parent.Open(stageName)
	if err != nil {
		return BusinessBackup{}, err
	}
	err = errors.Join(protectSecret(stagePath, stageFile, true, true), stageFile.Close())
	if err != nil {
		return BusinessBackup{}, err
	}
	stage, err = privateDirectory(parent, stageName, false)
	if err != nil {
		return BusinessBackup{}, err
	}
	for _, directory := range []string{"data", "secrets", "scripts", "log"} {
		root, err := privateDirectory(stage, directory, true)
		if err != nil {
			return BusinessBackup{}, err
		}
		if err := root.Close(); err != nil {
			return BusinessBackup{}, err
		}
	}
	filesByName := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		filesByName[strings.TrimSuffix(file.Name, "/")] = file
	}
	for _, entry := range manifest.Entries {
		if err := ctx.Err(); err != nil {
			return BusinessBackup{}, err
		}
		if entry.Path == "data" || entry.Path == "secrets" || entry.Path == "scripts" || entry.Path == "log" {
			continue
		}
		if entry.Directory {
			if err := stage.Mkdir(filepath.FromSlash(entry.Path), 0700); err != nil {
				return BusinessBackup{}, err
			}
			continue
		}
		mode := os.FileMode(entry.Mode)
		if strings.HasPrefix(entry.Path, "data/") || strings.HasPrefix(entry.Path, "secrets/") {
			mode = 0600
		}
		output, err := stage.OpenFile(filepath.FromSlash(entry.Path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return BusinessBackup{}, err
		}
		if strings.HasPrefix(entry.Path, "data/") || strings.HasPrefix(entry.Path, "secrets/") || strings.HasPrefix(entry.Path, "log/") {
			if err := protectSecret(filepath.Join(stagePath, filepath.FromSlash(entry.Path)), output, true, false); err != nil {
				output.Close()
				return BusinessBackup{}, err
			}
		}
		input, err := filesByName[entry.Path].Open()
		if err != nil {
			output.Close()
			return BusinessBackup{}, err
		}
		hash := sha256.New()
		count, copyErr := io.Copy(io.MultiWriter(output, hash), io.LimitReader(&contextReader{ctx: ctx, reader: input}, entry.Size+1))
		closeErr := errors.Join(input.Close(), output.Sync(), output.Close())
		if err := errors.Join(copyErr, closeErr); err != nil || count != entry.Size || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return BusinessBackup{}, errors.Join(ErrBusinessBackup, err)
		}
	}
	if manifest.KeySHA256 != "" {
		if err := validateBusinessBackupDatabase(ctx, filepath.Join(stagePath, "data", "panel.sqlite"), manifest.SchemaVersion, manifest.KeySHA256); err != nil {
			return BusinessBackup{}, err
		}

		if _, err := readCheckpointKey(stage, manifest.KeySHA256); err != nil {
			return BusinessBackup{}, err
		}

		if err := rebindBusinessBackupLogs(ctx, stage, manifest); err != nil {
			return BusinessBackup{}, err
		}
	}
	for index := len(manifest.Entries) - 1; index >= 0; index-- {
		entry := manifest.Entries[index]
		if !entry.Directory {
			continue
		}
		directory, err := stage.OpenRoot(filepath.FromSlash(entry.Path))
		if err != nil {
			return BusinessBackup{}, err
		}
		err = errors.Join(platform.SyncDirectory(directory), directory.Close())
		if err != nil {
			return BusinessBackup{}, err
		}
	}
	if err := platform.SyncDirectory(stage); err != nil {
		return BusinessBackup{}, err
	}
	if err := ctx.Err(); err != nil {
		return BusinessBackup{}, err
	}
	if point != nil {
		if err := point("prepared"); err != nil {
			return BusinessBackup{}, err
		}
	}
	if err := publishBusinessFile(parent, stageName, name); err != nil {
		return BusinessBackup{}, err
	}
	published = true
	if err := platform.SyncDirectory(parent); err != nil {
		return manifest, errors.Join(ErrBusinessBackupPublished, err)
	}
	return manifest, nil
}

// Backup content categories let callers create and restore a subset of a
// backup. Category membership is derived from entry paths only.
var BackupContentCategories = []string{"database", "data", "secrets", "scripts", "log"}

// BackupContentCategory maps an archive entry path to its selectable category.
func BackupContentCategory(name string) string {
	switch {
	case name == "data/panel.sqlite":
		return "database"
	case strings.HasPrefix(name, "data/"):
		return "data"
	case name == "secrets/instance.key":
		return "database"
	case strings.HasPrefix(name, "secrets/"):
		return "secrets"
	case strings.HasPrefix(name, "scripts/"):
		return "scripts"
	case strings.HasPrefix(name, "log/"):
		return "log"
	default:
		return ""
	}
}

// BackupContents reports the non-empty selectable categories present in a manifest.
func BackupContents(manifest BusinessBackup) []string {
	seen := map[string]bool{}
	for _, entry := range manifest.Entries {
		if category := BackupContentCategory(entry.Path); category != "" {
			seen[category] = true
		}
	}
	result := make([]string, 0, len(seen))
	for _, category := range BackupContentCategories {
		if seen[category] {
			result = append(result, category)
		}
	}
	return result
}
