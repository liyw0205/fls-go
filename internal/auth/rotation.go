package auth

import (
	"context"
	"os"
	"path/filepath"
)

func (s *Service) RotateCredential(ctx context.Context, token, kind, current, next, code string, revision int64) error {
	if !(validCredential(next) || ValidPassword(next)) || next == current {
		return ErrInvalid
	}
	state, err := s.AuthState(ctx, token, kind)
	if err != nil {
		return err
	}
	if state.CredentialsVersion == 2 && !ValidPassword(next) || state.CredentialsVersion == 1 && !validCredential(next) {
		return ErrInvalid
	}
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return err
	}
	if err = s.acquire(ctx); err != nil {
		return err
	}
	nextHash, err := hashCredential(next)
	<-s.work
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.sessionRevision(ctx, tx, token, kind, revision, hash); err != nil {
		return err
	}
	var enabled bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_totp)").Scan(&enabled); err != nil {
		return err
	}
	if enabled {
		if err = s.consumeTOTP(ctx, tx, code); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE auth_admin SET credential_hash=? WHERE singleton=1 AND revision=?", nextHash, revision); err != nil {
		return err
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if s.dataDir != "" {
		_ = os.Remove(filepath.Join(s.dataDir, InitialCredentialsFileName))
	}
	return nil
}

func (s *Service) RotatePassword(ctx context.Context, token, kind, current, next, code string, revision int64) error {
	if !ValidPassword(current) || !ValidPassword(next) {
		return ErrInvalid
	}
	state, err := s.AuthState(ctx, token, kind)
	if err != nil {
		return err
	}
	if state.CredentialsVersion != 2 {
		return ErrMigrationRequired
	}
	return s.RotateCredential(ctx, token, kind, current, next, code, revision)
}

func (s *Service) DisableTOTP(ctx context.Context, token, kind, current, code string, revision int64) error {
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.sessionRevision(ctx, tx, token, kind, revision, hash); err != nil {
		return err
	}
	if err = s.consumeTOTP(ctx, tx, code); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_totp"); err != nil {
		return err
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}
