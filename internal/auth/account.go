package auth

import "context"

func (s *Service) MigrateAccount(ctx context.Context, token, kind, current, username, password string, revision int64) error {
	if !ValidUsername(username) || !ValidPassword(password) || password == current {
		return ErrInvalid
	}
	state, err := s.AuthState(ctx, token, kind)
	if err != nil {
		return err
	}
	if state.CredentialsVersion != 1 {
		return ErrInitialized
	}
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return err
	}
	if err = s.acquire(ctx); err != nil {
		return err
	}
	nextHash, err := hashCredential(password)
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
	result, err := tx.ExecContext(ctx, "UPDATE auth_admin SET credentials_version=2,username=?,credential_hash=? WHERE singleton=1 AND revision=? AND credentials_version=1", username, nextHash, revision)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrStale
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_account_migrations(singleton,previous_revision,completed_at) VALUES(1,?,?)", revision, s.now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}
