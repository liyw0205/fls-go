package store

import (
	"context"
	"crypto/cipher"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	_ "modernc.org/sqlite"
)

var ErrUnsafePath = errors.New("database path must be private and contain only regular files and real directories")

type Store struct {
	DB      *sql.DB
	secrets cipher.AEAD
}

func (s *Store) Close() error { return s.DB.Close() }

// Open is called while the service holds the runtime root's instance.lock.
func Open(ctx context.Context, runtimeRoot string) (*Store, error) {
	path, err := databasePath(runtimeRoot)
	if err != nil {
		return nil, fmt.Errorf("prepare database: %w", err)
	}
	db, err := sql.Open("sqlite", databaseURI(path, "rw"))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	fail := func(err error) (*Store, error) { return nil, errors.Join(err, db.Close()) }
	if err := db.PingContext(ctx); err != nil {
		return fail(fmt.Errorf("open database: %w", err))
	}
	var mode, integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fail(fmt.Errorf("inspect database: %w", err))
	}
	if mode != "delete" {
		return fail(errors.New("database journal mode is not validated; expected DELETE"))
	}
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return fail(fmt.Errorf("check database integrity: %w", err))
	}
	if integrity != "ok" {
		return fail(errors.New("database integrity check failed"))
	}
	steps := migrations()
	if err := migrateWithCheckpoint(ctx, db, steps, func(conn *sql.Conn, from int) error {
		_, err := createMigrationCheckpoint(ctx, runtimeRoot, conn, from, len(steps), nil)
		return err
	}); err != nil {
		return fail(fmt.Errorf("migrate database: %w", err))
	}
	secrets, err := loadSecrets(ctx, runtimeRoot, db)
	if err != nil {
		return fail(fmt.Errorf("load instance secrets: %w", err))
	}
	return &Store{DB: db, secrets: secrets}, nil
}

func databaseURI(path, mode string) string {
	query := url.Values{"mode": {mode}, "cache": {"private"}, "_pragma": {"foreign_keys(ON)", "busy_timeout(1000)", "synchronous(FULL)"}}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: query.Encode()}
	if runtime.GOOS == "windows" {
		uri.Path = "/" + uri.Path
	}
	return uri.String()
}

func private(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0
}

func openRuntimeRoot(root string) (*os.Root, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	for path := absolute; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, ErrUnsafePath
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	dir, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, err
	}
	rootFile, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	rootErr := checkSecretRoot(rootFile)
	if err := errors.Join(rootErr, rootFile.Close()); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func databasePath(root string) (string, error) {
	dir, err := openRuntimeRoot(root)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	absolute := dir.Name()
	if _, err := dir.Lstat(recoveryPending); err == nil {
		return "", ErrRecoveryIncomplete
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := dir.Mkdir("data", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := dir.Lstat("data")
	if err != nil || !info.IsDir() || !private(info) {
		return "", errors.Join(ErrUnsafePath, err)
	}
	data, err := dir.OpenRoot("data")
	if err != nil {
		return "", err
	}
	defer data.Close()
	for _, name := range []string{"panel.sqlite", "panel.sqlite-journal", "panel.sqlite-wal", "panel.sqlite-shm"} {
		info, err := data.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || !private(info) {
			return "", errors.Join(ErrUnsafePath, err)
		}
	}
	file, err := data.OpenFile("panel.sqlite", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		if err := file.Close(); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return filepath.Join(absolute, "data", "panel.sqlite"), nil
}
