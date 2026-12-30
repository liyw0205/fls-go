package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

var (
	ErrStale             = errors.New("stale authentication revision")
	ErrCode              = errors.New("invalid or reused verification code")
	ErrChallenge         = errors.New("verification challenge unavailable")
	ErrChallengeExpired  = errors.New("verification challenge expired")
	ErrChallengeAttempts = errors.New("verification attempts exhausted")
	ErrTOTPEnabled       = errors.New("TOTP already enabled")
	ErrTOTPDisabled      = errors.New("TOTP not configured")
	ErrFactor            = errors.New("verification secret requires maintenance")
)

type AuthState struct {
	Username               string `json:"username"`
	CredentialsVersion     int    `json:"credentials_version"`
	Revision               int64  `json:"revision"`
	TOTPEnabled            bool   `json:"totp_enabled"`
	NotificationConfigured bool   `json:"notification_configured"`
	NotificationEnabled    bool   `json:"notification_enabled"`
}

type Challenge struct {
	ID        string     `json:"challenge_id"`
	Method    string     `json:"method"`
	ExpiresAt time.Time  `json:"expires_at"`
	Delivery  string     `json:"delivery_status,omitempty"`
	ResendAt  *time.Time `json:"resend_at,omitempty"`
}

type Enrollment struct {
	ID        string    `json:"enrollment_id"`
	Secret    string    `json:"secret"`
	URI       string    `json:"uri"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Service) AuthState(ctx context.Context, token, kind string) (AuthState, error) {
	digest, err := tokenDigest(token)
	if err != nil {
		return AuthState{}, err
	}
	var state AuthState
	err = s.db.QueryRowContext(ctx, "SELECT a.revision,EXISTS(SELECT 1 FROM auth_totp WHERE admin_id=a.singleton),EXISTS(SELECT 1 FROM auth_notification WHERE admin_id=a.singleton),EXISTS(SELECT 1 FROM auth_notification WHERE admin_id=a.singleton AND enabled=1),COALESCE(a.username,''),a.credentials_version FROM auth_admin a JOIN auth_sessions s ON s.admin_id=a.singleton AND s.admin_revision=a.revision WHERE s.token_hash=? AND s.kind=? AND s.expires_at>?", digest, kind, s.now().Unix()).Scan(&state.Revision, &state.TOTPEnabled, &state.NotificationConfigured, &state.NotificationEnabled, &state.Username, &state.CredentialsVersion)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrUnauthenticated
	}
	return state, err
}

// ConfirmPassword re-verifies the caller's live session against the current
// administrator password and revision, the same gate sensitive auth changes use.
func (s *Service) ConfirmPassword(ctx context.Context, token, kind, current string, revision int64) error {
	_, err := s.reauthenticate(ctx, token, kind, current, revision)
	return err
}

func (s *Service) reauthenticate(ctx context.Context, token, kind, current string, revision int64) (string, error) {
	if revision < 1 || !(validCredential(current) || ValidPassword(current)) {
		return "", ErrInvalid
	}
	digest, err := tokenDigest(token)
	if err != nil {
		return "", err
	}
	var hash string
	var actual int64
	var version int
	err = s.db.QueryRowContext(ctx, "SELECT a.credential_hash,a.revision,a.credentials_version FROM auth_admin a JOIN auth_sessions s ON s.admin_id=a.singleton AND s.admin_revision=a.revision WHERE s.token_hash=? AND s.kind=? AND s.expires_at>?", digest, kind, s.now().Unix()).Scan(&hash, &actual, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnauthenticated
	}
	if err != nil {
		return "", err
	}
	if version == 2 && !ValidPassword(current) || version == 1 && !validCredential(current) {
		return "", ErrInvalid
	}
	if revision != actual {
		return "", ErrStale
	}
	if err = s.acquire(ctx); err != nil {
		return "", err
	}
	defer func() { <-s.work }()
	valid, err := verifyCredential(current, hash)
	if err != nil {
		return "", err
	}
	if !valid {
		return "", ErrUnauthenticated
	}
	return hash, nil
}

func (s *Service) sessionRevision(ctx context.Context, tx *sql.Tx, token, kind string, expected int64, hash string) (int64, error) {
	digest, err := tokenDigest(token)
	if err != nil {
		return 0, err
	}
	var revision int64
	var actualHash string
	err = tx.QueryRowContext(ctx, "SELECT a.revision,a.credential_hash FROM auth_admin a JOIN auth_sessions s ON s.admin_id=a.singleton AND s.admin_revision=a.revision WHERE s.token_hash=? AND s.kind=? AND s.expires_at>?", digest, kind, s.now().Unix()).Scan(&revision, &actualHash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrUnauthenticated
	}
	if err != nil {
		return 0, err
	}
	if expected != 0 && expected != revision {
		return 0, ErrStale
	}
	if hash != "" && hash != actualHash {
		return 0, ErrUnauthenticated
	}
	return revision, nil
}

func invalidateSessions(ctx context.Context, tx *sql.Tx, revision int64) error {
	result, err := tx.ExecContext(ctx, "UPDATE auth_admin SET revision=revision+1 WHERE singleton=1 AND revision=?", revision)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_sessions"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM auth_challenges")
	return err
}

func (s *Service) createSession(ctx context.Context, tx *sql.Tx, revision int64, kind string, remember bool, verification string) (Credentials, error) {
	token, err := randomToken()
	if err != nil {
		return Credentials{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return Credentials{}, err
	}
	now := s.now().UTC().Truncate(time.Second)
	duration := 12 * time.Hour
	if remember {
		duration = 30 * 24 * time.Hour
	}
	expires := now.Add(duration)
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_sessions WHERE expires_at<=? OR admin_revision<>?", now.Unix(), revision); err != nil {
		return Credentials{}, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_sessions WHERE token_hash IN (SELECT token_hash FROM auth_sessions ORDER BY created_at DESC,token_hash DESC LIMIT -1 OFFSET ?)", MaxSessions-1); err != nil {
		return Credentials{}, err
	}
	digest, _ := tokenDigest(token)
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_sessions(token_hash,admin_id,admin_revision,kind,csrf_token,created_at,expires_at) VALUES(?,1,?,?,?,?,?)", digest, revision, kind, csrf, now.Unix(), expires.Unix()); err != nil {
		return Credentials{}, err
	}
	return Credentials{Token: token, Kind: kind, Remember: remember, Session: Session{Subject: "admin", Verification: verification, CSRFToken: csrf, ExpiresAt: expires}}, nil
}

func (s *Service) createChallenge(ctx context.Context, tx *sql.Tx, revision int64, kind string, remember bool) (Credentials, error) {
	now := s.now().UTC().Truncate(time.Second)
	if _, err := tx.ExecContext(ctx, "DELETE FROM auth_challenges WHERE expires_at<=? OR admin_revision<>?", now.Unix(), revision); err != nil {
		return Credentials{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM auth_challenges").Scan(&count); err != nil {
		return Credentials{}, err
	}
	if count >= MaxSessions {
		return Credentials{}, ErrBusy
	}
	id, err := randomToken()
	if err != nil {
		return Credentials{}, err
	}
	digest, _ := tokenDigest(id)
	expires := now.Add(5 * time.Minute)
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_challenges(id_hash,admin_id,admin_revision,kind,remember,expires_at) VALUES(?,1,?,?,?,?)", digest, revision, kind, remember, expires.Unix()); err != nil {
		return Credentials{}, err
	}
	return Credentials{Challenge: &Challenge{ID: id, Method: "totp", ExpiresAt: expires}}, nil
}

func (s *Service) EnrollTOTP(ctx context.Context, token, kind, current string, revision int64) (Enrollment, error) {
	hash, err := s.reauthenticate(ctx, token, kind, current, revision)
	if err != nil {
		return Enrollment{}, err
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "fls-go", AccountName: "admin", Period: 30, SecretSize: 32, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		return Enrollment{}, err
	}
	id, err := randomToken()
	if err != nil {
		return Enrollment{}, err
	}
	digest, _ := tokenDigest(id)
	ciphertext, err := s.store.SealSecret("auth_enrollments", hex.EncodeToString(digest), "secret", []byte(key.Secret()))
	if err != nil {
		return Enrollment{}, ErrFactor
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Enrollment{}, err
	}
	defer tx.Rollback()
	if _, err = s.sessionRevision(ctx, tx, token, kind, revision, hash); err != nil {
		return Enrollment{}, err
	}
	var enabled bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_totp)").Scan(&enabled); err != nil {
		return Enrollment{}, err
	}
	if enabled {
		return Enrollment{}, ErrTOTPEnabled
	}
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_notification WHERE enabled=1)").Scan(&enabled); err != nil {
		return Enrollment{}, err
	}
	if enabled {
		return Enrollment{}, ErrNotificationEnabled
	}
	sessionHash, _ := tokenDigest(token)
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_enrollments WHERE session_hash=? OR expires_at<=?", sessionHash, s.now().Unix()); err != nil {
		return Enrollment{}, err
	}
	expires := s.now().UTC().Truncate(time.Second).Add(10 * time.Minute)
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_enrollments(id_hash,session_hash,admin_revision,secret_cipher,expires_at) VALUES(?,?,?,?,?)", digest, sessionHash, revision, ciphertext, expires.Unix()); err != nil {
		return Enrollment{}, err
	}
	if err = tx.Commit(); err != nil {
		return Enrollment{}, err
	}
	return Enrollment{ID: id, Secret: key.Secret(), URI: key.URL(), ExpiresAt: expires}, nil
}

func totpStep(secret, code string, now time.Time) (int64, error) {
	if len(code) != 6 {
		return 0, ErrCode
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return 0, ErrCode
		}
	}
	step := now.Unix() / 30
	for _, offset := range []int64{1, 0, -1} {
		if step+offset < 0 {
			continue
		}
		generated, err := totp.GenerateCodeCustom(secret, time.Unix((step+offset)*30, 0), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil {
			return 0, ErrFactor
		}
		if subtle.ConstantTimeCompare([]byte(generated), []byte(code)) == 1 {
			return step + offset, nil
		}
	}
	return 0, ErrCode
}

// Commit failed attempts before reporting the semantic error; a rollback would
// silently give every guessed code a fresh attempt budget.
func failedCode(ctx context.Context, tx *sql.Tx, enrollment bool, digest []byte, attempts int) error {
	query := "UPDATE auth_challenges SET attempts=attempts+1 WHERE id_hash=?"
	if enrollment {
		query = "UPDATE auth_enrollments SET attempts=attempts+1 WHERE id_hash=?"
	}
	if _, err := tx.ExecContext(ctx, query, digest); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if attempts+1 >= 5 {
		return ErrChallengeAttempts
	}
	return ErrCode
}

func (s *Service) ConfirmTOTP(ctx context.Context, token, kind, id, code string) error {
	digest, err := tokenDigest(id)
	if err != nil {
		return ErrChallenge
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revision, err := s.sessionRevision(ctx, tx, token, kind, 0, "")
	if err != nil {
		return err
	}
	sessionHash, _ := tokenDigest(token)
	var ciphertext []byte
	var expires int64
	var attempts int
	err = tx.QueryRowContext(ctx, "SELECT secret_cipher,expires_at,attempts FROM auth_enrollments WHERE id_hash=? AND session_hash=? AND admin_revision=?", digest, sessionHash, revision).Scan(&ciphertext, &expires, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChallenge
	}
	if err != nil {
		return err
	}
	if expires <= s.now().Unix() {
		return ErrChallengeExpired
	}
	if attempts >= 5 {
		return ErrChallengeAttempts
	}
	secret, err := s.store.OpenSecret("auth_enrollments", hex.EncodeToString(digest), "secret", ciphertext)
	if err != nil {
		return ErrFactor
	}
	step, err := totpStep(string(secret), code, s.now())
	if errors.Is(err, ErrCode) {
		return failedCode(ctx, tx, true, digest, attempts)
	}
	if err != nil {
		return err
	}
	ciphertext, err = s.store.SealSecret("auth_totp", "admin", "secret", secret)
	if err != nil {
		return ErrFactor
	}
	var enabled bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_totp)").Scan(&enabled); err != nil {
		return err
	}
	if enabled {
		return ErrTOTPEnabled
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO auth_totp VALUES(1,?,?)", ciphertext, step); err != nil {
		return err
	}
	if err = invalidateSessions(ctx, tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) consumeTOTP(ctx context.Context, tx *sql.Tx, code string) error {
	var ciphertext []byte
	var last int64
	err := tx.QueryRowContext(ctx, "SELECT secret_cipher,last_step FROM auth_totp WHERE admin_id=1").Scan(&ciphertext, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTOTPDisabled
	}
	if err != nil {
		return err
	}
	secret, err := s.store.OpenSecret("auth_totp", "admin", "secret", ciphertext)
	if err != nil {
		return ErrFactor
	}
	step, err := totpStep(string(secret), code, s.now())
	if err != nil {
		return err
	}
	if step <= last {
		return ErrCode
	}
	_, err = tx.ExecContext(ctx, "UPDATE auth_totp SET last_step=? WHERE admin_id=1", step)
	return err
}

func (s *Service) VerificationKind(ctx context.Context, id string) (string, error) {
	digest, err := tokenDigest(id)
	if err != nil {
		return "", ErrChallenge
	}
	var kind string
	err = s.db.QueryRowContext(ctx, "SELECT c.kind FROM auth_challenges c JOIN auth_admin a ON a.singleton=c.admin_id AND a.revision=c.admin_revision WHERE c.id_hash=? AND c.purpose='login'", digest).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrChallenge
	}
	return kind, err
}

func (s *Service) Verify(ctx context.Context, id, code string) (Credentials, error) {
	digest, err := tokenDigest(id)
	if err != nil {
		return Credentials{}, ErrChallenge
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credentials{}, err
	}
	defer tx.Rollback()
	var kind, method string
	var remember bool
	var revision, expires int64
	var attempts int
	err = tx.QueryRowContext(ctx, "SELECT c.kind,c.remember,c.admin_revision,c.expires_at,c.attempts,c.method FROM auth_challenges c JOIN auth_admin a ON a.singleton=c.admin_id AND a.revision=c.admin_revision WHERE c.id_hash=? AND c.purpose='login'", digest).Scan(&kind, &remember, &revision, &expires, &attempts, &method)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrChallenge
	}
	if err != nil {
		return Credentials{}, err
	}
	if expires <= s.now().Unix() {
		return Credentials{}, ErrChallengeExpired
	}
	if attempts >= 5 {
		return Credentials{}, ErrChallengeAttempts
	}
	if method == "notification" {
		err = s.consumeNotification(ctx, tx, digest, code, false)
	} else {
		err = s.consumeTOTP(ctx, tx, code)
	}
	if errors.Is(err, ErrCode) {
		return Credentials{}, failedCode(ctx, tx, false, digest, attempts)
	}
	if err != nil {
		return Credentials{}, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM auth_challenges WHERE id_hash=?", digest); err != nil {
		return Credentials{}, err
	}
	credentials, err := s.createSession(ctx, tx, revision, kind, remember, "verified")
	if err != nil {
		return Credentials{}, err
	}
	if err = tx.Commit(); err != nil {
		return Credentials{}, err
	}
	return credentials, nil
}
