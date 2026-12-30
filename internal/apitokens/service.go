// Package apitokens manages long-lived API tokens for scripts and external
// integrations. Only the SHA-256 digest is stored; the plaintext appears once
// in the creation response. A token is either read-only or full-access and can
// be revoked at any time.
package apitokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fls-go/internal/store"
)

var (
	ErrInvalid  = errors.New("invalid API token input")
	ErrNotFound = errors.New("API token not found")
	ErrCapacity = errors.New("API token capacity reached")
	ErrDisabled = errors.New("API token is not valid")
)

const MaxTokens = 64

type tokenID = string

var idPattern = regexp.MustCompile(`^tok_[0-9a-f]{32}$`)

// Token is the public record; the plaintext and its digest never leave storage.
type Token struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Scope      string `json:"scope"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at,omitempty"`
	UseCount   int64  `json:"use_count"`
}

// Issued carries the one-time plaintext next to the stored record.
type Issued struct {
	Token
	TokenValue string
}

type Service struct {
	database *store.Store
	now      func() time.Time
}

func New(database *store.Store) *Service {
	return &Service{database: database, now: func() time.Time { return time.Now().UTC() }}
}

// ValidID guards route input before any database touch.
func ValidID(value string) bool { return idPattern.MatchString(value) }

// ValidScope reports whether a scope may be stored.
func ValidScope(value string) bool { return value == "read" || value == "write" }

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func validName(value string) bool {
	return utf8.ValidString(value) && value != "" && utf8.RuneCountInString(value) <= 64 &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func scanToken(row interface{ Scan(...any) error }) (Token, error) {
	var token Token
	var last sql.NullString
	if err := row.Scan(&token.ID, &token.Name, &token.Scope, &token.CreatedAt, &last, &token.UseCount); err != nil {
		return Token{}, err
	}
	if last.Valid {
		token.LastUsedAt = last.String
	}
	return token, nil
}

const columns = "id,name,scope,created_at,last_used_at,use_count"

func (s *Service) List(ctx context.Context) ([]Token, error) {
	rows, err := s.database.DB.QueryContext(ctx, "SELECT "+columns+" FROM api_tokens ORDER BY created_at DESC,id DESC LIMIT ?", MaxTokens)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make([]Token, 0, MaxTokens)
	for rows.Next() {
		token, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tokens, nil
}

// Create stores a new token and returns the plaintext exactly once.
func (s *Service) Create(ctx context.Context, name, scope string) (Issued, error) {
	name = strings.TrimSpace(name)
	if !validName(name) || !ValidScope(scope) {
		return Issued{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return Issued{}, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM api_tokens").Scan(&count); err != nil {
		return Issued{}, err
	}
	if count >= MaxTokens {
		return Issued{}, ErrCapacity
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Issued{}, err
	}
	plaintext := hex.EncodeToString(raw[:])
	var idRaw [16]byte
	if _, err := rand.Read(idRaw[:]); err != nil {
		return Issued{}, err
	}
	id := "tok_" + hex.EncodeToString(idRaw[:])
	createdAt := s.now().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, "INSERT INTO api_tokens(id,name,scope,token_hash,created_at) VALUES(?,?,?,?,?)", id, name, scope, digest(plaintext), createdAt); err != nil {
		return Issued{}, err
	}
	if err := tx.Commit(); err != nil {
		return Issued{}, err
	}
	return Issued{
		Token:      Token{ID: id, Name: name, Scope: scope, CreatedAt: createdAt},
		TokenValue: plaintext,
	}, nil
}

// Revoke removes one token; unknown identifiers report ErrNotFound.
func (s *Service) Revoke(ctx context.Context, id string) error {
	if !ValidID(id) {
		return ErrInvalid
	}
	result, err := s.database.DB.ExecContext(ctx, "DELETE FROM api_tokens WHERE id=?", id)
	if err != nil {
		return err
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if removed != 1 {
		return ErrNotFound
	}
	return nil
}

// Resolve maps a plaintext token to its record and records the use. Unknown or
// malformed tokens stay indistinguishable from a missing row.
func (s *Service) Resolve(ctx context.Context, plaintext string) (Token, error) {
	if len(plaintext) != 64 {
		return Token{}, ErrDisabled
	}
	if decoded, err := hex.DecodeString(plaintext); err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != plaintext {
		return Token{}, ErrDisabled
	}
	token, err := scanToken(s.database.DB.QueryRowContext(ctx, "SELECT "+columns+" FROM api_tokens WHERE token_hash=?", digest(plaintext)))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrDisabled
	}
	if err != nil {
		return Token{}, err
	}
	// The caller is authenticated even if usage bookkeeping fails; the read
	// above already proved the digest matched.
	_, _ = s.database.DB.ExecContext(ctx, "UPDATE api_tokens SET last_used_at=?,use_count=use_count+1 WHERE id=?", s.now().Format(time.RFC3339Nano), token.ID)
	return token, nil
}
