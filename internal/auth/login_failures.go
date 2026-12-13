package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"fls-go/internal/notify"
)

var ErrCredentials = fmt.Errorf("invalid credentials: %w", ErrUnauthenticated)

type LoginLockedError struct{ Seconds int }

func (e *LoginLockedError) Error() string { return "login temporarily locked" }
func (e *LoginLockedError) Unwrap() error { return ErrBusy }

type loginSource struct {
	key, peer, agent string
	events           *notify.Service
}

func (s *Service) LoginAccountFrom(ctx context.Context, username, password string, remember bool, kind, peer, agent string, events *notify.Service) (Credentials, error) {
	if !ValidUsername(username) || !ValidPassword(password) || kind != "cookie" && kind != "bearer" {
		return Credentials{}, ErrInvalid
	}
	digest := sha256.Sum256([]byte(peer))
	source := &loginSource{hex.EncodeToString(digest[:]), peer, agent, events}
	return s.login(ctx, username, password, remember, kind, 2, source)
}

func loginLock(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string, now time.Time) error {
	var until int64
	err := reader.QueryRowContext(ctx, "SELECT lock_until FROM auth_login_failures WHERE source_hash=?", key).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if until > now.Unix() {
		return &LoginLockedError{int(until - now.Unix())}
	}
	return nil
}

func (s *Service) recordLoginFailure(ctx context.Context, source *loginSource, revision int, hash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_admin WHERE singleton=1 AND revision=? AND credential_hash=?)", revision, hash).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrUnauthenticated
	}
	now := s.now()
	if err := loginLock(ctx, tx, source.key, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM auth_login_failures WHERE lock_until>0 AND lock_until<=?", now.Unix()); err != nil {
		return err
	}
	var failures int
	err = tx.QueryRowContext(ctx, "SELECT failures FROM auth_login_failures WHERE source_hash=?", source.key).Scan(&failures)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if failures == 0 {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM auth_login_failures").Scan(&count); err != nil {
			return err
		}
		if count >= 256 {
			// Never evict an active lock to admit a new source.
			result, err := tx.ExecContext(ctx, `DELETE FROM auth_login_failures WHERE source_hash=(
SELECT source_hash FROM auth_login_failures WHERE lock_until=0 ORDER BY updated_at,source_hash LIMIT 1)`)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return ErrBusy
			}
		}
	}
	failures++
	var until int64
	if failures == 3 {
		until = now.Unix() + 300
		if source.events != nil {
			id, err := randomToken()
			if err != nil {
				return err
			}
			event := notify.SystemEvent{ID: id[:32], Type: "login_locked"}
			if _, err := source.events.SystemEventTx(ctx, tx, "admin", event, source.peer, source.agent, now); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO auth_login_failures VALUES(?,?,?,?)
ON CONFLICT(source_hash) DO UPDATE SET failures=excluded.failures,lock_until=excluded.lock_until,updated_at=excluded.updated_at`, source.key, failures, until, now.Unix()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if until != 0 {
		return &LoginLockedError{300}
	}
	return ErrCredentials
}
