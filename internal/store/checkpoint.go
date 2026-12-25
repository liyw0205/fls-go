package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fls-go/internal/platform"
	"modernc.org/sqlite"
)

const MaxMigrationCheckpoints = 16
const MaxCheckpointSize int64 = 2 << 30

var ErrCheckpoint = errors.New("migration checkpoint is missing, unsafe, incomplete, or invalid")

type MigrationCheckpoint struct {
	Format         int    `json:"format_version"`
	ID             string `json:"id"`
	SourceRoot     string `json:"source_root"`
	FromSchema     int    `json:"from_schema"`
	ToSchema       int    `json:"to_schema"`
	DatabaseSHA256 string `json:"database_sha256"`
	DatabaseSize   int64  `json:"database_size"`
	KeySHA256      string `json:"key_sha256"`
	CreatedAt      string `json:"created_at"`
}

func hexValue(value string, size int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == size && strings.ToLower(value) == value
}

func privateDirectory(parent *os.Root, name string, create bool) (*os.Root, error) {
	return checkedDirectory(parent, name, create, true)
}

func runtimeDataDirectory(root *os.Root) (*os.Root, error) {
	return checkedDirectory(root, "data", false, false)
}

func checkedDirectory(parent *os.Root, name string, create, secret bool) (*os.Root, error) {
	info, err := parent.Lstat(name)
	created := false
	if create && errors.Is(err, os.ErrNotExist) {
		if err := parent.Mkdir(name, 0700); err != nil {
			return nil, err
		}
		created = true
		info, err = parent.Lstat(name)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.Join(ErrUnsafePath, err)
	}
	file, err := parent.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errors.Join(ErrUnsafePath, err)
	}
	if secret {
		if err := protectSecret(filepath.Join(parent.Name(), name), file, created, true); err != nil {
			return nil, err
		}
	} else {
		// Older Windows data directories may have inherited read-only ACEs.
		// Verify that they are not writable by others without rewriting the ACL.
		if err := checkSecretRoot(file); err != nil || !private(actual) {
			return nil, errors.Join(ErrUnsafePath, err)
		}
	}
	if created {
		if err := platform.SyncDirectory(parent); err != nil {
			return nil, err
		}
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	actual, statErr := opened.Stat()
	current, pathErr := parent.Lstat(name)
	closeErr := opened.Close()
	if statErr != nil || pathErr != nil || closeErr != nil || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, actual) || !os.SameFile(actual, current) {
		dir.Close()
		return nil, errors.Join(ErrUnsafePath, statErr, pathErr, closeErr)
	}
	return dir, nil
}

func privateFile(root *os.Root, name string, flags int, maximum int64) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, errors.Join(ErrUnsafePath, err)
	}
	file, err := root.OpenFile(name, flags, 0600)
	if err != nil {
		return nil, err
	}
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		file.Close()
		return nil, errors.Join(ErrUnsafePath, err)
	}
	if err := protectSecret(filepath.Join(root.Name(), name), file, false, false); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func writePrivateFile(root *os.Root, name string, content []byte) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := protectSecret(filepath.Join(root.Name(), name), file, true, false); err != nil {
		return err
	}
	n, err := file.Write(content)
	if err != nil {
		return err
	}
	if n != len(content) {
		return io.ErrShortWrite
	}
	return errors.Join(file.Sync(), file.Close())
}

func checkpointKey(ctx context.Context, reader migrationReader, version int) (string, error) {
	if version < 2 {
		return "", nil
	}
	var digest []byte
	if err := reader.QueryRowContext(ctx, "SELECT key_digest FROM encryption_metadata WHERE singleton=1").Scan(&digest); err != nil || len(digest) != 32 {
		return "", errors.Join(ErrSecretKey, err)
	}
	return hex.EncodeToString(digest), nil
}

func readCheckpointKey(root *os.Root, digest string) ([]byte, error) {
	if digest == "" {
		return nil, nil
	}
	dir, err := privateDirectory(root, "secrets", false)
	if err != nil {
		return nil, errors.Join(ErrSecretKey, err)
	}
	defer dir.Close()
	file, err := privateFile(dir, "instance.key", os.O_RDONLY, 32)
	if err != nil {
		return nil, errors.Join(ErrSecretKey, err)
	}
	defer file.Close()
	key, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil || len(key) != 32 || fmt.Sprintf("%x", sha256.Sum256(key)) != digest {
		return nil, ErrSecretKey
	}
	return key, nil
}

func fileDigest(ctx context.Context, file *os.File) (string, int64, error) {
	hash := sha256.New()
	var size int64
	buffer := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", size, err
		}
		n, err := file.Read(buffer)
		size += int64(n)
		if size > MaxCheckpointSize {
			return "", size, ErrCheckpoint
		}
		hash.Write(buffer[:n])
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(hash.Sum(nil)), size, nil
		}
		if err != nil {
			return "", size, err
		}
	}
}

func validateCheckpointDatabase(ctx context.Context, path string, version int, keyDigest string) error {
	db, err := sql.Open("sqlite", databaseURI(path, "ro"))
	if err != nil {
		return err
	}
	defer db.Close()
	return validateCheckpointReader(ctx, db, version, keyDigest)
}

func validateCheckpointReader(ctx context.Context, reader migrationReader, version int, keyDigest string) error {
	var mode, integrity string
	if err := reader.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
		return errors.Join(ErrCheckpoint, err)
	}
	if err := reader.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return errors.Join(ErrCheckpoint, err)
	}
	steps := migrations()
	if version < 0 || version > len(steps) {
		return ErrCheckpoint
	}
	applied, err := migrationVersion(ctx, reader, steps[:version])
	if err != nil || applied != version {
		return errors.Join(ErrCheckpoint, err)
	}
	digest, err := checkpointKey(ctx, reader, version)
	if err != nil || digest != keyDigest {
		return errors.Join(ErrCheckpoint, err)
	}
	rows, err := reader.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		return errors.Join(ErrCheckpoint, rows.Err())
	}
	return nil
}

func createMigrationCheckpoint(ctx context.Context, runtimeRoot string, conn *sql.Conn, from, to int, point func(string) error) (MigrationCheckpoint, error) {
	checkpoint := MigrationCheckpoint{Format: 1, FromSchema: from, ToSchema: to, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	check := func(stage string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if point != nil {
			return point(stage)
		}
		return nil
	}
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return checkpoint, err
	}
	defer root.Close()
	checkpoint.SourceRoot = root.Name()
	checkpoint.KeySHA256, err = checkpointKey(ctx, conn, from)
	if err != nil {
		return checkpoint, err
	}
	if _, err := readCheckpointKey(root, checkpoint.KeySHA256); err != nil {
		return checkpoint, err
	}
	data, err := runtimeDataDirectory(root)
	if err != nil {
		return checkpoint, err
	}
	defer data.Close()
	base, err := privateDirectory(data, "migration-checkpoints", true)
	if err != nil {
		return checkpoint, err
	}
	defer base.Close()
	file, err := base.Open(".")
	if err != nil {
		return checkpoint, err
	}
	entries, readErr := file.ReadDir(MaxMigrationCheckpoints + 1)
	file.Close()
	if (readErr != nil && !errors.Is(readErr, io.EOF)) || len(entries) >= MaxMigrationCheckpoints {
		return checkpoint, errors.New("migration checkpoint capacity reached or cannot be inspected; retain and review existing evidence")
	}
	var pages, pageSize int64
	if err := conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return checkpoint, err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return checkpoint, err
	}
	if pages <= 0 || pageSize <= 0 || pages > MaxCheckpointSize/pageSize {
		return checkpoint, errors.New("database exceeds migration checkpoint size limit")
	}
	available, err := platform.AvailableBytes(base)
	if err != nil || uint64(pages*pageSize+(1<<20)) > available {
		return checkpoint, errors.Join(errors.New("insufficient space for migration checkpoint"), err)
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return checkpoint, err
	}
	checkpoint.ID = hex.EncodeToString(id[:])
	// Never adopt a previously existing directory, even on an ID collision.
	if err := base.Mkdir(checkpoint.ID, 0700); err != nil {
		return checkpoint, err
	}
	file, err = base.Open(checkpoint.ID)
	if err != nil {
		return checkpoint, err
	}
	err = errors.Join(protectSecret(filepath.Join(base.Name(), checkpoint.ID), file, true, true), file.Close())
	if err != nil {
		return checkpoint, err
	}
	dir, err := privateDirectory(base, checkpoint.ID, true)
	if err != nil {
		return checkpoint, err
	}
	defer dir.Close()
	if err := writePrivateFile(dir, "panel.sqlite", nil); err != nil {
		return checkpoint, err
	}
	if err := check("created"); err != nil {
		return checkpoint, err
	}
	path := filepath.Join(dir.Name(), "panel.sqlite")
	err = conn.Raw(func(driverConn any) (result error) {
		backuper, ok := driverConn.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite backup API is unavailable")
		}
		backup, err := backuper.NewBackup(databaseURI(path, "rw"))
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, backup.Finish()) }()
		for more := true; more; {
			if err := check("copying"); err != nil {
				return err
			}
			more, err = backup.Step(128)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return checkpoint, err
	}
	if err := validateCheckpointDatabase(ctx, path, from, checkpoint.KeySHA256); err != nil {
		return checkpoint, err
	}
	file, err = privateFile(dir, "panel.sqlite", os.O_RDWR, MaxCheckpointSize)
	if err != nil {
		return checkpoint, err
	}
	checkpoint.DatabaseSHA256, checkpoint.DatabaseSize, err = fileDigest(ctx, file)
	syncErr := errors.Join(file.Sync(), file.Close())
	if err := errors.Join(err, syncErr, check("verified")); err != nil {
		return checkpoint, err
	}
	manifest, err := json.Marshal(checkpoint)
	if err != nil {
		return checkpoint, err
	}
	if err := writePrivateFile(dir, "manifest.json", append(manifest, '\n')); err != nil {
		return checkpoint, err
	}
	if err := errors.Join(platform.SyncDirectory(dir), platform.SyncDirectory(base), platform.SyncDirectory(data), check("durable")); err != nil {
		return checkpoint, err
	}
	return checkpoint, nil
}

// VerifyMigrationCheckpoint reads the database and key under instance.lock.
// It verifies a local physical rollback copy, not a portable logical backup.
func VerifyMigrationCheckpoint(ctx context.Context, runtimeRoot, id string) (MigrationCheckpoint, error) {
	root, lock, err := lockCheckpointSource(runtimeRoot)
	if err != nil {
		return MigrationCheckpoint{}, err
	}
	defer root.Close()
	defer lock.Close()
	checkpoint, err := verifyMigrationCheckpoint(ctx, root, id)
	return checkpoint, errors.Join(err, lock.Verify(root, "instance.lock"))
}

func lockCheckpointSource(runtimeRoot string) (*os.Root, *platform.Lock, error) {
	root, err := openRuntimeRoot(runtimeRoot)
	if err != nil {
		return nil, nil, errors.Join(ErrCheckpoint, err)
	}
	lock, err := platform.AcquireLock(filepath.Join(root.Name(), "instance.lock"))
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	if err := lock.Verify(root, "instance.lock"); err != nil {
		lock.Close()
		root.Close()
		return nil, nil, err
	}
	return root, lock, nil
}

func verifyMigrationCheckpoint(ctx context.Context, root *os.Root, id string) (MigrationCheckpoint, error) {
	var checkpoint MigrationCheckpoint
	if !hexValue(id, 16) {
		return checkpoint, ErrCheckpoint
	}
	data, err := runtimeDataDirectory(root)
	if err != nil {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	defer data.Close()
	base, err := privateDirectory(data, "migration-checkpoints", false)
	if err != nil {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	defer base.Close()
	dir, err := privateDirectory(base, id, false)
	if err != nil {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	defer dir.Close()
	file, err := dir.Open(".")
	if err != nil {
		return checkpoint, err
	}
	entries, readErr := file.ReadDir(3)
	file.Close()
	if (readErr != nil && !errors.Is(readErr, io.EOF)) || len(entries) != 2 {
		return checkpoint, ErrCheckpoint
	}
	file, err = privateFile(dir, "manifest.json", os.O_RDONLY, 64<<10)
	if err != nil {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	content, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	file.Close()
	if err != nil {
		return checkpoint, err
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&checkpoint); err != nil {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return checkpoint, ErrCheckpoint
	}
	_, timeErr := time.Parse(time.RFC3339Nano, checkpoint.CreatedAt)
	if checkpoint.Format != 1 || checkpoint.ID != id || checkpoint.SourceRoot != root.Name() || checkpoint.FromSchema < 1 || checkpoint.ToSchema <= checkpoint.FromSchema || checkpoint.ToSchema > 65535 || !hexValue(checkpoint.DatabaseSHA256, 32) || checkpoint.DatabaseSize < 100 || checkpoint.DatabaseSize > MaxCheckpointSize || checkpoint.KeySHA256 != "" && !hexValue(checkpoint.KeySHA256, 32) || timeErr != nil {
		return checkpoint, ErrCheckpoint
	}
	file, err = privateFile(dir, "panel.sqlite", os.O_RDONLY, MaxCheckpointSize)
	if err != nil {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	digest, size, err := fileDigest(ctx, file)
	file.Close()
	if err != nil || digest != checkpoint.DatabaseSHA256 || size != checkpoint.DatabaseSize {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	if err := validateCheckpointDatabase(ctx, filepath.Join(dir.Name(), "panel.sqlite"), checkpoint.FromSchema, checkpoint.KeySHA256); err != nil {
		return checkpoint, err
	}
	if _, err := readCheckpointKey(root, checkpoint.KeySHA256); err != nil {
		return checkpoint, err
	}
	return checkpoint, nil
}
