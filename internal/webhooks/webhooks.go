// Package webhooks manages per-task bearer-token triggers. A token maps to a
// task through its SHA-256 digest; the plaintext exists only in the issuing
// response. Triggered runs go through the normal Runner lifecycle as manual
// executions, and per-token rate limiting lives in this process only.
package webhooks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"sync"
	"time"

	"fls-go/internal/store"
)

var (
	ErrUnknown = errors.New("webhook is not configured")
	ErrLimited = errors.New("webhook rate limit exceeded")
	tokenShape = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type Status struct {
	Configured   bool   `json:"configured"`
	CreatedAt    string `json:"created_at,omitempty"`
	LastUsedAt   string `json:"last_used_at,omitempty"`
	TriggerCount int64  `json:"trigger_count"`
}

type Service struct {
	database *store.Store
	now      func() time.Time
	mu       sync.Mutex
	windows  map[string]rateWindow
}

type rateWindow struct {
	since time.Time
	count int
}

const (
	rateLimitWindow = time.Minute
	rateLimitBurst  = 6
)

func New(database *store.Store) *Service {
	return &Service{database: database, now: func() time.Time { return time.Now().UTC() }, windows: map[string]rateWindow{}}
}

func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidToken guards route input before any database touch.
func ValidToken(value string) bool { return tokenShape.MatchString(value) }

func (s *Service) Status(ctx context.Context, taskID string) (Status, error) {
	var out Status
	err := s.database.DB.QueryRowContext(ctx, `SELECT created_at,COALESCE(last_used_at,''),trigger_count FROM task_webhooks WHERE task_id=?`, taskID).Scan(&out.CreatedAt, &out.LastUsedAt, &out.TriggerCount)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Configured = true
	return out, nil
}

// Issue creates or rotates the task token; the returned plaintext is shown once.
func (s *Service) Issue(ctx context.Context, taskID string) (string, error) {
	var exists int
	if err := s.database.DB.QueryRowContext(ctx, "SELECT 1 FROM tasks WHERE id=?", taskID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnknown
	} else if err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	_, err := s.database.DB.ExecContext(ctx, `INSERT INTO task_webhooks(task_id,token_hash,created_at) VALUES(?,?,?)
		ON CONFLICT(task_id) DO UPDATE SET token_hash=excluded.token_hash,created_at=excluded.created_at,last_used_at=NULL,trigger_count=0`, taskID, digest(token), s.now().Format(time.RFC3339Nano))
	if err != nil {
		return "", err
	}
	// Rotation invalidates the previous token; the in-process limiter windows
	// keyed by its digest can no longer resolve, so drop them.
	s.mu.Lock()
	clear(s.windows)
	s.mu.Unlock()
	return token, nil
}

func (s *Service) Revoke(ctx context.Context, taskID string) (bool, error) {
	result, err := s.database.DB.ExecContext(ctx, "DELETE FROM task_webhooks WHERE task_id=?", taskID)
	if err != nil {
		return false, err
	}
	removed, err := result.RowsAffected()
	return removed > 0, err
}

// Resolve maps a plaintext token to its task while enforcing the rate limit.
func (s *Service) Resolve(ctx context.Context, token string) (string, error) {
	sealed := digest(token)
	var taskID string
	if err := s.database.DB.QueryRowContext(ctx, "SELECT task_id FROM task_webhooks WHERE token_hash=?", sealed).Scan(&taskID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrUnknown
		}
		return "", err
	}
	now := s.now()
	s.mu.Lock()
	window := s.windows[sealed]
	if window.since.IsZero() || now.Sub(window.since) >= rateLimitWindow {
		s.windows[sealed] = rateWindow{since: now, count: 1}
		s.mu.Unlock()
	} else {
		if window.count >= rateLimitBurst {
			s.mu.Unlock()
			return "", ErrLimited
		}
		s.windows[sealed] = rateWindow{since: window.since, count: window.count + 1}
		s.mu.Unlock()
	}
	return taskID, nil
}

func (s *Service) MarkUsed(ctx context.Context, taskID string) error {
	_, err := s.database.DB.ExecContext(ctx, "UPDATE task_webhooks SET last_used_at=?,trigger_count=trigger_count+1 WHERE task_id=?", s.now().Format(time.RFC3339Nano), taskID)
	return err
}
