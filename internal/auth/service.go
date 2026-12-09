package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"fls-go/internal/store"
)

var (
	ErrInitialized     = errors.New("already initialized")
	ErrSetupRequired   = errors.New("setup required")
	ErrBootstrap       = errors.New("invalid bootstrap token")
	ErrInvalid         = errors.New("invalid authentication input")
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrExpired         = errors.New("session expired")
	ErrBusy            = errors.New("authentication capacity reached")
	ErrCredentialHash  = errors.New("unsupported credential hash")
)

const MaxSessions = 32

type Service struct {
	db        *sql.DB
	bootstrap [32]byte
	work      chan struct{}
	now       func() time.Time
	limiter   attemptLimiter
}

type SetupStatus struct {
	Required       bool `json:"required"`
	BootstrapReady bool `json:"bootstrap_ready"`
}

type Session struct {
	Subject      string    `json:"subject"`
	Verification string    `json:"verification"`
	CSRFToken    string    `json:"csrf_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type Credentials struct {
	Token   string
	Session Session
}

func New(ctx context.Context, database *store.Store, runtimeRoot string) (*Service, error) {
	s := &Service{db: database.DB, work: make(chan struct{}, 2), now: time.Now}
	status, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	if status.Required {
		s.bootstrap, err = store.BootstrapDigest(runtimeRoot)
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Service) Status(ctx context.Context) (SetupStatus, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM auth_admin").Scan(&count); err != nil {
		return SetupStatus{}, err
	}
	return SetupStatus{Required: count == 0, BootstrapReady: count == 0 && s.bootstrap != [32]byte{}}, nil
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

func (s *Service) Setup(ctx context.Context, bootstrap, credential string) error {
	status, err := s.Status(ctx)
	if err != nil {
		return err
	}
	if !status.Required {
		return ErrInitialized
	}
	digest := sha256.Sum256([]byte(bootstrap))
	if len(bootstrap) != 64 || s.bootstrap == [32]byte{} || subtle.ConstantTimeCompare(digest[:], s.bootstrap[:]) != 1 {
		return ErrBootstrap
	}
	if !validCredential(credential) {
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
	result, err := s.db.ExecContext(ctx, "INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,?) ON CONFLICT(singleton) DO NOTHING", hash, s.now().Unix())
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
	var hash string
	var revision int
	err := s.db.QueryRowContext(ctx, "SELECT credential_hash,revision FROM auth_admin WHERE singleton=1").Scan(&hash, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, ErrSetupRequired
	}
	if err != nil {
		return Credentials{}, err
	}
	if err := s.acquire(ctx); err != nil {
		return Credentials{}, err
	}
	defer func() { <-s.work }()
	valid, err := verifyCredential(credential, hash)
	if err != nil {
		return Credentials{}, err
	}
	if !valid {
		return Credentials{}, ErrUnauthenticated
	}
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credentials{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM auth_sessions WHERE expires_at<=? OR admin_revision<>?", now.Unix(), revision); err != nil {
		return Credentials{}, err
	}
	// Reserve a bounded slot, with deterministic eviction for equal timestamps.
	if _, err := tx.ExecContext(ctx, "DELETE FROM auth_sessions WHERE token_hash IN (SELECT token_hash FROM auth_sessions ORDER BY created_at DESC,token_hash DESC LIMIT -1 OFFSET ?)", MaxSessions-1); err != nil {
		return Credentials{}, err
	}
	digest := sha256.Sum256([]byte(token))
	result, err := tx.ExecContext(ctx, "INSERT INTO auth_sessions(token_hash,admin_id,admin_revision,kind,csrf_token,created_at,expires_at) SELECT ?,1,?,?,?,?,? FROM auth_admin WHERE singleton=1 AND revision=? AND credential_hash=?", digest[:], revision, kind, csrf, now.Unix(), expires.Unix(), revision, hash)
	if err != nil {
		return Credentials{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Credentials{}, err
	}
	if count != 1 {
		return Credentials{}, ErrUnauthenticated
	}
	if err := tx.Commit(); err != nil {
		return Credentials{}, err
	}
	return Credentials{Token: token, Session: Session{Subject: "admin", Verification: "not_configured", CSRFToken: csrf, ExpiresAt: expires}}, nil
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
	err = s.db.QueryRowContext(ctx, "SELECT s.csrf_token,s.expires_at FROM auth_sessions s JOIN auth_admin a ON a.singleton=s.admin_id AND a.revision=s.admin_revision WHERE s.token_hash=? AND s.kind=?", digest, kind).Scan(&session.CSRFToken, &expires)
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
