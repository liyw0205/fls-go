package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"

	"fls-go/internal/notify"
	"fls-go/internal/store"
)

var (
	ErrInitialized       = errors.New("already initialized")
	ErrSetupRequired     = errors.New("setup required")
	ErrMigrationRequired = errors.New("account credentials migration required")
	ErrInvalid           = errors.New("invalid authentication input")
	ErrUnauthenticated   = errors.New("unauthenticated")
	ErrExpired           = errors.New("session expired")
	ErrBusy              = errors.New("authentication capacity reached")
	ErrCredentialHash    = errors.New("unsupported credential hash")
)

const MaxSessions = 32

type Service struct {
	db      *sql.DB
	store   *store.Store
	work    chan struct{}
	now     func() time.Time
	limiter attemptLimiter
	sender  notify.Sender
	dataDir string
}

type SetupStatus struct {
	Required           bool `json:"required"`
	BootstrapReady     bool `json:"bootstrap_ready"`
	CredentialsVersion int  `json:"credentials_version"`
	MigrationRequired  bool `json:"migration_required"`
	FlowVersion        int  `json:"flow_version"`
}

type Session struct {
	Subject            string    `json:"subject"`
	Verification       string    `json:"verification"`
	CSRFToken          string    `json:"csrf_token"`
	ExpiresAt          time.Time `json:"expires_at"`
	MustChangePassword bool      `json:"must_change_password,omitempty"`
}

type Credentials struct {
	Token     string
	Session   Session
	Kind      string
	Remember  bool
	Challenge *Challenge
}

func New(ctx context.Context, database *store.Store, dataDir string) (*Service, error) {
	s := &Service{db: database.DB, store: database, work: make(chan struct{}, 2), now: time.Now, sender: notify.NewTelegramSender(), dataDir: dataDir}
	if _, err := s.Status(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) Status(ctx context.Context) (SetupStatus, error) {
	var count, version int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*),COALESCE(max(credentials_version),2) FROM auth_admin").Scan(&count, &version); err != nil {
		return SetupStatus{}, err
	}
	return SetupStatus{Required: count == 0, CredentialsVersion: version, MigrationRequired: count != 0 && version == 1, FlowVersion: 2}, nil
}

func (s *Service) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.work <- struct{}{}:
		return nil
	default:
		return ErrBusy
	}
}

func (s *Service) SetupAccount(ctx context.Context, username, credential string) error {
	status, err := s.Status(ctx)
	if err != nil {
		return err
	}
	if !status.Required {
		return ErrInitialized
	}
	if !ValidUsername(username) || !ValidPassword(credential) {
		return ErrInvalid
	}
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-s.work }()
	hash, err := hashCredential(credential)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, "INSERT INTO auth_admin(singleton,credential_hash,revision,created_at,credentials_version,username) VALUES(1,?,1,?,2,?) ON CONFLICT(singleton) DO NOTHING", hash, s.now().Unix(), username)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrInitialized
	}
	if s.dataDir != "" {
		_ = os.Remove(filepath.Join(s.dataDir, InitialCredentialsFileName))
	}
	return nil
}

func randomToken() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]), nil
}

func (s *Service) Login(ctx context.Context, credential string, remember bool, kind string) (Credentials, error) {
	if !validCredential(credential) || kind != "cookie" && kind != "bearer" {
		return Credentials{}, ErrInvalid
	}
	return s.login(ctx, "", credential, remember, kind, 1, nil)
}

func (s *Service) LoginAccount(ctx context.Context, username, password string, remember bool, kind string) (Credentials, error) {
	if !ValidUsername(username) || !ValidPassword(password) || kind != "cookie" && kind != "bearer" {
		return Credentials{}, ErrInvalid
	}
	return s.login(ctx, username, password, remember, kind, 2, nil)
}

func (s *Service) login(ctx context.Context, username, credential string, remember bool, kind string, expectedVersion int, source *loginSource) (Credentials, error) {
	if source != nil {
		if err := loginLock(ctx, s.db, source.key, s.now()); err != nil {
			return Credentials{}, err
		}
	}
	var hash string
	var revision, version int
	var actualUsername sql.NullString
	err := s.db.QueryRowContext(ctx, "SELECT credential_hash,revision,credentials_version,username FROM auth_admin WHERE singleton=1").Scan(&hash, &revision, &version, &actualUsername)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrSetupRequired
	}
	if err != nil {
		return Credentials{}, err
	}
	if version != expectedVersion {
		if version == 1 {
			return Credentials{}, ErrMigrationRequired
		}
		return Credentials{}, ErrUnauthenticated
	}
	if err := s.acquire(ctx); err != nil {
		return Credentials{}, err
	}
	defer func() { <-s.work }()
	valid, err := verifyCredential(credential, hash)
	if err != nil {
		return Credentials{}, err
	}
	if !valid || version == 2 && subtle.ConstantTimeCompare([]byte(username), []byte(actualUsername.String)) != 1 {
		if source != nil {
			return Credentials{}, s.recordLoginFailure(ctx, source, revision, hash)
		}
		return Credentials{}, ErrCredentials
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credentials{}, err
	}
	defer tx.Rollback()
	if source != nil {
		if err := loginLock(ctx, tx, source.key, s.now()); err != nil {
			return Credentials{}, err
		}
	}
	var enabled, notification bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM auth_totp WHERE admin_id=1),EXISTS(SELECT 1 FROM auth_notification WHERE admin_id=1 AND enabled=1) FROM auth_admin WHERE singleton=1 AND revision=? AND credential_hash=?", revision, hash).Scan(&enabled, &notification)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrUnauthenticated
	}
	if err != nil {
		return Credentials{}, err
	}
	var credentials Credentials
	var pending notificationSend
	if enabled && notification {
		return Credentials{}, ErrFactor
	}
	if enabled || notification {
		credentials, err = s.createChallenge(ctx, tx, int64(revision), kind, remember)
	} else {
		credentials, err = s.createSession(ctx, tx, int64(revision), kind, remember, "not_configured")
	}
	if err != nil {
		return Credentials{}, err
	}
	if notification {
		channel, e := s.notificationChannel(ctx, tx, true)
		if e != nil {
			return Credentials{}, e
		}
		id, _ := tokenDigest(credentials.Challenge.ID)
		if _, err = tx.ExecContext(ctx, "UPDATE auth_challenges SET method='notification' WHERE id_hash=?", id); err != nil {
			return Credentials{}, err
		}
		credentials.Challenge.Method = "notification"
		pending, err = s.prepareNotification(ctx, tx, credentials.Challenge, channel)
		if err != nil {
			return Credentials{}, err
		}
	}
	if source != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM auth_login_failures WHERE source_hash=?", source.key); err != nil {
			return Credentials{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Credentials{}, err
	}
	_, credentials.Session.MustChangePassword = s.initialPasswordActive(ctx)
	if notification {
		return s.deliverNotification(ctx, credentials, pending)
	}
	return credentials, nil
}

func tokenDigest(token string) ([]byte, error) {
	if len(token) != 64 {
		return nil, ErrUnauthenticated
	}
	decoded, err := hex.DecodeString(token)
	if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != token {
		return nil, ErrUnauthenticated
	}
	digest := sha256.Sum256([]byte(token))
	return digest[:], nil
}

func (s *Service) Authenticate(ctx context.Context, token, kind string) (Session, error) {
	digest, err := tokenDigest(token)
	if err != nil {
		return Session{}, err
	}
	var session Session
	var expires int64
	var verified bool
	err = s.db.QueryRowContext(ctx, "SELECT s.csrf_token,s.expires_at,(EXISTS(SELECT 1 FROM auth_totp WHERE admin_id=a.singleton) OR EXISTS(SELECT 1 FROM auth_notification WHERE admin_id=a.singleton AND enabled=1)) FROM auth_sessions s JOIN auth_admin a ON a.singleton=s.admin_id AND a.revision=s.admin_revision WHERE s.token_hash=? AND s.kind=?", digest, kind).Scan(&session.CSRFToken, &expires, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrUnauthenticated
	}
	if err != nil {
		return Session{}, err
	}
	if expires <= s.now().Unix() {
		return Session{}, ErrExpired
	}
	session.Subject = "admin"
	session.Verification = "not_configured"
	if verified {
		session.Verification = "verified"
	}
	_, session.MustChangePassword = s.initialPasswordActive(ctx)
	session.ExpiresAt = time.Unix(expires, 0).UTC()
	return session, nil
}

func (s *Service) Logout(ctx context.Context, token, kind string) error {
	digest, err := tokenDigest(token)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "DELETE FROM auth_sessions WHERE token_hash=? AND kind=?", digest, kind)
	return err
}
