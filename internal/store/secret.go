package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const MaxSecretSize = 64 << 10

var ErrSecretKey = errors.New("instance encryption key is missing, invalid, or differs from the database")
var ErrSecret = errors.New("secret is malformed, cannot be authenticated, or has invalid context")

func secretAAD(resource, id, field string) ([]byte, error) {
	switch resource {
	case "environment", "task_env", "proxies", "proxy_checks", "notification_channels", "notification_events", "notification_deliveries", "auth_totp", "auth_enrollments", "auth_notification_codes", "operation_confirmations", "bots", "bot_llm", "webdav_backups":
	default:
		return nil, ErrSecret
	}
	if len(resource)+len(id)+len(field) > 1<<20 {
		return nil, ErrSecret
	}
	for _, part := range []string{id, field} {
		if part == "" || !utf8.ValidString(part) || strings.ContainsRune(part, 0) {
			return nil, ErrSecret
		}
	}
	return json.Marshal([3]string{resource, id, field})
}

// SealSecret binds ciphertext to one resource, identity and field. The instance
// key is never stored in the database; GCM generates and carries its own nonce.
func (s *Store) SealSecret(resource, id, field string, value []byte) ([]byte, error) {
	aad, err := secretAAD(resource, id, field)
	if err != nil || len(value) > MaxSecretSize || s.secrets == nil {
		return nil, ErrSecret
	}
	return s.secrets.Seal([]byte{1}, nil, value, aad), nil
}

func (s *Store) OpenSecret(resource, id, field string, value []byte) ([]byte, error) {
	aad, err := secretAAD(resource, id, field)
	if err != nil || s.secrets == nil || len(value) < 29 || len(value) > MaxSecretSize+29 || value[0] != 1 {
		return nil, ErrSecret
	}
	plain, err := s.secrets.Open(nil, nil, value[1:], aad)
	if err != nil {
		return nil, ErrSecret
	}
	return plain, nil
}

func loadSecrets(ctx context.Context, runtimeRoot string, db *sql.DB) (cipher.AEAD, error) {
	var fingerprint []byte
	err := db.QueryRowContext(ctx, "SELECT key_digest FROM encryption_metadata WHERE singleton=1").Scan(&fingerprint)
	bound := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !bound {
		var encrypted int
		if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM environment) + (SELECT count(*) FROM task_env) + (SELECT count(*) FROM proxies WHERE password_cipher IS NOT NULL) + (SELECT count(*) FROM notification_channels WHERE secrets_cipher IS NOT NULL)").Scan(&encrypted); err != nil {
			return nil, err
		}
		var hasTOTP int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='auth_totp'").Scan(&hasTOTP); err != nil {
			return nil, err
		}
		if hasTOTP != 0 {
			var factors int
			if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM auth_totp) + (SELECT count(*) FROM auth_enrollments)").Scan(&factors); err != nil {
				return nil, err
			}
			encrypted += factors
		}
		var hasCodes int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='auth_notification_codes'").Scan(&hasCodes); err != nil {
			return nil, err
		}
		if hasCodes != 0 {
			var codes int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM auth_notification_codes").Scan(&codes); err != nil {
				return nil, err
			}
			encrypted += codes
		}
		var hasJobs int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='jobs'").Scan(&hasJobs); err != nil {
			return nil, err
		}
		if hasJobs != 0 {
			var hasInput int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('jobs') WHERE name='input_json'").Scan(&hasInput); err != nil {
				return nil, err
			}
			if hasInput != 0 {
				var drafts int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE kind IN ('proxies.check','notifications.event','notifications.script') AND json_type(input_json,'$.cipher') IS NOT NULL").Scan(&drafts); err != nil {
					return nil, err
				}
				encrypted += drafts
			}
		}
		var hasBots int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='bots'").Scan(&hasBots); err != nil {
			return nil, err
		}
		if hasBots != 0 {
			var tokens int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM bots WHERE token_cipher IS NOT NULL").Scan(&tokens); err != nil {
				return nil, err
			}
			encrypted += tokens
		}
		var hasEvents int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='notification_events'").Scan(&hasEvents); err != nil {
			return nil, err
		}
		if hasEvents != 0 {
			var events int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM notification_events").Scan(&events); err != nil {
				return nil, err
			}
			encrypted += events
		}
		if encrypted != 0 {
			return nil, ErrSecretKey
		}
	}
	absolute, err := filepath.Abs(runtimeRoot)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rootFile, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer rootFile.Close()
	if err := checkSecretRoot(rootFile); err != nil {
		return nil, err
	}
	info, err := root.Lstat("secrets")
	created := false
	if errors.Is(err, os.ErrNotExist) {
		if bound {
			return nil, ErrSecretKey
		}
		if err := root.Mkdir("secrets", 0700); err != nil {
			return nil, err
		}
		created = true
		info, err = root.Lstat("secrets")
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.Join(ErrUnsafePath, err)
	}
	dirFile, err := root.Open("secrets")
	if err != nil {
		return nil, err
	}
	defer dirFile.Close()
	openedDir, err := dirFile.Stat()
	if err != nil || !os.SameFile(info, openedDir) {
		return nil, errors.Join(ErrUnsafePath, err)
	}
	if err := protectSecret(filepath.Join(absolute, "secrets"), dirFile, created, true); err != nil {
		return nil, err
	}
	dir, err := root.OpenRoot("secrets")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err = dir.Lstat("instance.key")
	if errors.Is(err, os.ErrNotExist) {
		if bound {
			return nil, ErrSecretKey
		}
		file, err := dir.OpenFile("instance.key", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if err := protectSecret(filepath.Join(absolute, "secrets", "instance.key"), file, true, false); err != nil {
			return nil, err
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		n, writeErr := file.Write(key)
		if n != len(key) && writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
			return nil, err
		}
		if err := errors.Join(syncSecretDirectory(dirFile), syncSecretDirectory(rootFile)); err != nil {
			return nil, err
		}
	}
	info, err = dir.Lstat("instance.key")
	if err != nil || !info.Mode().IsRegular() || info.Size() != 32 {
		return nil, errors.Join(ErrSecretKey, err)
	}
	file, err := dir.Open("instance.key")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.Join(ErrUnsafePath, err)
	}
	if err := protectSecret(filepath.Join(absolute, "secrets", "instance.key"), file, false, false); err != nil {
		return nil, err
	}
	key, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil || len(key) != 32 {
		return nil, errors.Join(ErrSecretKey, err)
	}
	digest := sha256.Sum256(key)
	if bound {
		if subtle.ConstantTimeCompare(fingerprint, digest[:]) != 1 {
			return nil, ErrSecretKey
		}
	} else if _, err := db.ExecContext(ctx, "INSERT INTO encryption_metadata(singleton,key_digest) VALUES(1,?)", digest[:]); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
