package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/store"
)

const testCredential = "synthetic-admin-credential-2026"
const testUsername = "admin"

func serviceTest(t *testing.T) (*Service, *store.Store, string, string) {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	s, err := New(context.Background(), database, root)
	if err != nil {
		t.Fatal(err)
	}
	return s, database, root, testUsername
}

func setupTest(t *testing.T, s *Service, bootstrap string) {
	t.Helper()
	if err := s.SetupAccount(context.Background(), bootstrap, testCredential); err != nil {
		t.Fatal(err)
	}
}

func loginTest(t *testing.T, s *Service, kind string) Credentials {
	t.Helper()
	value, err := s.LoginAccount(context.Background(), testUsername, testCredential, false, kind)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestSetupPersistsOnlyArgonDigestAndSurvivesRestart(t *testing.T) {
	s, db, root, bootstrap := serviceTest(t)
	status, err := s.Status(context.Background())
	if err != nil || !status.Required || status.BootstrapReady || status.CredentialsVersion != 2 {
		t.Fatal(status, err)
	}
	if err := s.SetupAccount(context.Background(), strings.Repeat("a", 64), testCredential); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid username accepted", err)
	}
	setupTest(t, s, bootstrap)
	var encoded string
	if err := db.DB.QueryRow("SELECT credential_hash FROM auth_admin").Scan(&encoded); err != nil || !strings.HasPrefix(encoded, hashPrefix) || strings.Contains(encoded, testCredential) {
		t.Fatal("credential is not an Argon2id digest", err)
	}
	valid, err := verifyCredential(testCredential, encoded)
	if err != nil || !valid {
		t.Fatal("saved digest does not verify", err)
	}
	if err := s.SetupAccount(context.Background(), bootstrap, "another-valid-credential"); !errors.Is(err, ErrInitialized) {
		t.Fatal("bootstrap reused", err)
	}
	credentials := loginTest(t, s, "cookie")
	db.Close()
	if _, err := os.Stat(filepath.Join(root, store.BootstrapFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("account setup created a bootstrap token", err)
	}
	db, err = store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err = New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	status, err = s.Status(context.Background())
	if err != nil || status.Required || status.BootstrapReady {
		t.Fatal("initialized instance reopened setup", status, err)
	}
	if _, err := os.Stat(filepath.Join(root, store.BootstrapFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recreated consumed bootstrap", err)
	}
	if _, err := s.Authenticate(context.Background(), credentials.Token, "cookie"); err != nil {
		t.Fatal("lost session on restart", err)
	}
}

func TestSetupConcurrentSingleWinner(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- s.SetupAccount(context.Background(), bootstrap, testCredential) }()
	}
	wins, conflicts := 0, 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			wins++
		} else if errors.Is(err, ErrInitialized) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	var count int
	db.DB.QueryRow("SELECT count(*) FROM auth_admin").Scan(&count)
	if wins != 1 || conflicts != 1 || count != 1 {
		t.Fatal("non-atomic setup", wins, conflicts, count)
	}
}

func TestCredentialValidationAndBoundedHashParsing(t *testing.T) {
	for _, value := range []string{"", "short", strings.Repeat("a", 513), " 1234567890123456", "1234567890123456\n", "1234567890123456\x00", "1234567890123456\xff"} {
		if validCredential(value) {
			t.Fatal("invalid credential accepted")
		}
	}
	encoded, err := hashCredential(testCredential)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", strings.Replace(encoded, "m=65536", "m=4294967295", 1), strings.Replace(encoded, "v=19", "v=16", 1), encoded + "$extra", hashPrefix + "AA$AA", hashPrefix + "?$?"} {
		if _, err := verifyCredential(testCredential, value); !errors.Is(err, ErrCredentialHash) {
			t.Fatal("unbounded or malformed hash accepted", err)
		}
	}
	valid, err := verifyCredential("wrong-synthetic-credential", encoded)
	if err != nil || valid {
		t.Fatal("wrong credential accepted", err)
	}
}

func TestLoginExpiryTransportRevisionAndLogout(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.LoginAccount(context.Background(), testUsername, testCredential, false, "cookie"); !errors.Is(err, ErrSetupRequired) {
		t.Fatal("login before setup", err)
	}
	setupTest(t, s, bootstrap)
	if _, err := s.LoginAccount(context.Background(), testUsername, "wrong-synthetic-credential", false, "cookie"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("wrong login", err)
	}
	cookie := loginTest(t, s, "cookie")
	bearer, err := s.LoginAccount(context.Background(), testUsername, testCredential, true, "bearer")
	if err != nil || bearer.Session.ExpiresAt.Sub(now) != 30*24*time.Hour || cookie.Session.ExpiresAt.Sub(now) != 12*time.Hour {
		t.Fatal("incorrect session lifetime", err)
	}
	var digest []byte
	if err := db.DB.QueryRow("SELECT token_hash FROM auth_sessions WHERE kind='cookie'").Scan(&digest); err != nil || string(digest) == cookie.Token || len(digest) != 32 {
		t.Fatal("stored session plaintext", err)
	}
	for _, token := range []string{"", cookie.Token + "a", strings.ToUpper(cookie.Token), strings.Repeat("0", 64)} {
		if _, err := s.Authenticate(context.Background(), token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal("invalid session accepted", err)
		}
	}
	if _, err := s.Authenticate(context.Background(), cookie.Token, "bearer"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("cookie token bypassed CSRF as bearer", err)
	}
	now = now.Add(12 * time.Hour)
	if _, err := s.Authenticate(context.Background(), cookie.Token, "cookie"); !errors.Is(err, ErrExpired) {
		t.Fatal("expired session accepted", err)
	}
	if _, err := s.Authenticate(context.Background(), bearer.Token, "bearer"); err != nil {
		t.Fatal("remember session expired early", err)
	}
	if err := s.Logout(context.Background(), bearer.Token, "bearer"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(context.Background(), bearer.Token, "bearer"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("revoked session survived", err)
	}
	if err := s.Logout(context.Background(), bearer.Token, "bearer"); err != nil {
		t.Fatal("logout not idempotent", err)
	}
	cookie = loginTest(t, s, "cookie")
	if _, err := db.DB.Exec("UPDATE auth_admin SET revision=2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(context.Background(), cookie.Token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("old revision session survived", err)
	}
}

func TestSessionCapacityAndReadDoesNotWrite(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	setupTest(t, s, bootstrap)
	for i := 0; i < MaxSessions+4; i++ {
		digest := sha256.Sum256([]byte(fmt.Sprint(i)))
		if _, err := db.DB.Exec("INSERT INTO auth_sessions VALUES(?,1,1,'cookie',?,?,?)", digest[:], strings.Repeat("a", 64), s.now().Unix()-100+int64(i), s.now().Unix()+3600); err != nil {
			t.Fatal(err)
		}
	}
	credentials := loginTest(t, s, "cookie")
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM auth_sessions").Scan(&count); err != nil || count != MaxSessions {
		t.Fatal("unbounded sessions", count, err)
	}
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(context.Background(), credentials.Token, "cookie"); err != nil {
		t.Fatal("session query has side effects", err)
	}
	if _, err := s.Status(context.Background()); err != nil {
		t.Fatal("setup query has side effects", err)
	}
	if err := s.Logout(context.Background(), credentials.Token, "cookie"); err == nil {
		t.Fatal("failed logout reported success")
	}
}

func TestCanceledAndBusyAuthenticationNeverInitializes(t *testing.T) {
	s, _, _, bootstrap := serviceTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.SetupAccount(ctx, bootstrap, testCredential); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored", err)
	}
	s.work <- struct{}{}
	s.work <- struct{}{}
	if err := s.SetupAccount(context.Background(), bootstrap, testCredential); !errors.Is(err, ErrBusy) {
		t.Fatal("hash concurrency unbounded", err)
	}
	<-s.work
	<-s.work
	status, err := s.Status(context.Background())
	if err != nil || !status.Required {
		t.Fatal("failure initialized instance", status, err)
	}
	setupTest(t, s, bootstrap)
}

func TestSetupWriteContentionPreservesBootstrapAndRetries(t *testing.T) {
	s, _, root, bootstrap := serviceTest(t)
	writer, err := sql.Open("sqlite", filepath.Join(root, "data/panel.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE settings SET revision=revision+1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.SetupAccount(ctx, bootstrap, testCredential); err == nil {
		t.Fatal("contended setup reported success")
	}
	status, err := s.Status(context.Background())
	if err != nil || !status.Required {
		t.Fatal("failed setup mutated state", status, err)
	}
	tx.Rollback()
	setupTest(t, s, bootstrap)
}

func TestAttemptLimitConcurrencyGlobalAndCooldown(t *testing.T) {
	s, _, _, _ := serviceTest(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	var wg sync.WaitGroup
	results := make(chan bool, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); allowed, _ := s.AllowAttempt("one"); results <- allowed }()
	}
	wg.Wait()
	close(results)
	count := 0
	for allowed := range results {
		if allowed {
			count++
		}
	}
	if count != 5 {
		t.Fatal("per-peer limit race", count)
	}
	for i := 0; i < 55; i++ {
		if ok, _ := s.AllowAttempt(fmt.Sprint(i)); !ok {
			t.Fatal("global limit too early")
		}
	}
	if ok, retry := s.AllowAttempt("extra"); ok || retry < 1 {
		t.Fatal("global limit missing")
	}
	now = now.Add(time.Minute)
	if ok, _ := s.AllowAttempt("one"); !ok {
		t.Fatal("cooldown did not reset")
	}
	if len(s.limiter.sources) != 1 {
		t.Fatal("expired source entries retained")
	}
}
