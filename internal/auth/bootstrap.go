package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const InitialCredentialsFileName = "initial-credentials.json"

type initialCredentialRecord struct {
	Username       string `json:"username"`
	Password       string `json:"password"`
	CredentialHash string `json:"-"`
}

// readInitialCredentialHash returns the Argon2 hash that belongs to the initial
// auto-generated password while that password has not been changed yet.
func readInitialCredentialHash(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	path := filepath.Join(dataDir, InitialCredentialsFileName)
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 4096 {
		return ""
	}
	var record struct {
		Username string `json:"username"`
		Hash     string `json:"credential_hash"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || record.Username == "" || !strings.HasPrefix(record.Hash, hashPrefix) {
		return ""
	}
	return record.Hash
}

func writeInitialCredentials(dataDir, username, password, hash string) error {
	// Persist username/password so the user (or install script) can retrieve the
	// generated credentials without needing access to process logs.
	payload, err := json.MarshalIndent(map[string]string{
		"username":        username,
		"password":        password,
		"credential_hash": hash,
	}, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, InitialCredentialsFileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(payload, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func generateInitialPassword() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	// 20 characters from a 58-symbol alphabet (~117 bits of entropy).
	random := make([]byte, 20)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, value := range random {
		b.WriteByte(alphabet[int(value)%len(alphabet)])
	}
	return b.String(), nil
}

// EnsureInitialAccount creates a random admin account on first start so the
// panel can be opened on 0.0.0.0 without a loopback-only setup page.
func (s *Service) EnsureInitialAccount(ctx context.Context, dataDir string) (username, password string, generated bool, err error) {
	if dataDir == "" {
		return "", "", false, errors.New("data dir is required")
	}
	status, err := s.Status(ctx)
	if err != nil {
		return "", "", false, err
	}
	if status.Required {
		password, err = generateInitialPassword()
		if err != nil {
			return "", "", false, err
		}
		username = "admin"
		if err = s.SetupAccount(ctx, username, password); err != nil {
			// Another concurrent process may have initialized the database.
			return "", "", false, err
		}
		hash, err := s.currentCredentialHash(ctx)
		if err != nil {
			return "", "", false, err
		}
		if err := writeInitialCredentials(dataDir, username, password, hash); err != nil {
			return "", "", false, fmt.Errorf("save initial credentials: %w", err)
		}
		return username, password, true, nil
	}
	// Already initialized: keep an existing initial-credentials file readable.
	existingPath := filepath.Join(dataDir, InitialCredentialsFileName)
	raw, readErr := os.ReadFile(existingPath)
	if readErr == nil {
		var rec map[string]string
		if json.Unmarshal(raw, &rec) == nil && rec["password"] != "" {
			return rec["username"], rec["password"], false, nil
		}
	}
	return "", "", false, nil
}

func (s *Service) currentCredentialHash(ctx context.Context) (string, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, "SELECT credential_hash FROM auth_admin WHERE singleton=1").Scan(&hash)
	return hash, err
}

func (s *Service) initialPasswordActive(ctx context.Context) (string, bool) {
	hash := readInitialCredentialHash(s.dataDir)
	if hash == "" {
		return "", false
	}
	current, err := s.currentCredentialHash(ctx)
	if err != nil {
		return "", false
	}
	if current != hash {
		// Password was rotated; remove the initial secret file.
		_ = os.Remove(filepath.Join(s.dataDir, InitialCredentialsFileName))
		return "", false
	}
	return hash, true
}

// ReplaceInitialAccount allows a local loopback caller to replace the
// auto-generated initial password before it has been changed by anyone else.
func (s *Service) ReplaceInitialAccount(ctx context.Context, username, password string) error {
	if !ValidUsername(username) || !ValidPassword(password) {
		return ErrInvalid
	}
	if _, active := s.initialPasswordActive(ctx); !active {
		return ErrInitialized
	}
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-s.work }()
	hash, err := hashCredential(password)
	if err != nil {
		return err
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE auth_admin SET username=?,credential_hash=? WHERE singleton=1", username, hash); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(s.dataDir, InitialCredentialsFileName))
	return nil
}
