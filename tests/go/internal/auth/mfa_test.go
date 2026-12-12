package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"fls-go/internal/store"
)

func TestRotateCredentialRevokesBothTransports(t *testing.T) {
	s, _, _, bootstrap := serviceTest(t)
	setupTest(t, s, bootstrap)
	cookie, bearer := loginTest(t, s, "cookie"), loginTest(t, s, "bearer")
	ctx := context.Background()
	state, err := s.AuthState(ctx, cookie.Token, "cookie")
	if err != nil || state.Revision != 1 || state.TOTPEnabled {
		t.Fatal(state, err)
	}
	next := "synthetic-new-admin-credential"
	if err := s.RotateCredential(ctx, cookie.Token, "cookie", testCredential, next, "", state.Revision); err != nil {
		t.Fatal(err)
	}
	for _, value := range []Credentials{cookie, bearer} {
		if _, err := s.Authenticate(ctx, value.Token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal("rotation retained an old session", err)
		}
		if _, err := s.Authenticate(ctx, value.Token, "bearer"); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal("rotation retained a bearer session", err)
		}
	}
	if _, err := s.LoginAccount(ctx, testUsername, testCredential, false, "cookie"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("old credential still works", err)
	}
	if _, err := s.LoginAccount(ctx, testUsername, next, false, "cookie"); err != nil {
		t.Fatal("new credential does not work", err)
	}
}

func TestRotationRejectsStaleInvalidExpiredAndReadOnly(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	ctx := context.Background()
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	next := "synthetic-next-admin-credential"
	for _, row := range []struct {
		current, next string
		revision      int64
		want          error
	}{
		{testCredential, next, 0, ErrInvalid}, {testCredential, next, 2, ErrStale},
		{"wrong-admin-credential", next, 1, ErrUnauthenticated}, {testCredential, "short", 1, ErrInvalid},
		{testCredential, testCredential, 1, ErrInvalid},
	} {
		if err := s.RotateCredential(ctx, cookie.Token, "cookie", row.current, row.next, "", row.revision); !errors.Is(err, row.want) {
			t.Fatal("invalid rotation", err, row.want)
		}
	}
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if err := s.RotateCredential(ctx, cookie.Token, "cookie", testCredential, next, "", 1); err == nil {
		t.Fatal("readonly rotation succeeded")
	}
	if _, err := db.DB.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, cookie.Token, "cookie"); err != nil {
		t.Fatal("failed rotation revoked session", err)
	}
	if _, err := s.LoginAccount(ctx, testUsername, testCredential, false, "bearer"); err != nil {
		t.Fatal("failed rotation changed credential", err)
	}
	if err := s.Logout(ctx, cookie.Token, "cookie"); err != nil {
		t.Fatal(err)
	}
	if err := s.RotateCredential(ctx, cookie.Token, "cookie", testCredential, next, "", 1); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("logged-out rotation", err)
	}
}

func TestConcurrentRotationHasSingleWinner(t *testing.T) {
	s, _, _, bootstrap := serviceTest(t)
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	results := make(chan error, 2)
	for _, next := range []string{"synthetic-first-new-credential", "synthetic-second-new-credential"} {
		go func(next string) {
			results <- s.RotateCredential(context.Background(), cookie.Token, "cookie", testCredential, next, "", 1)
		}(next)
	}
	wins := 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrUnauthenticated) && !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatal("non-atomic rotation", wins)
	}
}

func enableTOTPTest(t *testing.T, s *Service, bootstrap string, now *time.Time) string {
	t.Helper()
	s.now = func() time.Time { return *now }
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	enrollment, err := s.EnrollTOTP(context.Background(), cookie.Token, "cookie", testCredential, 1)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(enrollment.Secret, *now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmTOTP(context.Background(), cookie.Token, "cookie", enrollment.ID, code); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(30 * time.Second)
	return enrollment.Secret
}

func verifiedTest(t *testing.T, s *Service, secret, kind string, now time.Time) Credentials {
	t.Helper()
	login := loginTest(t, s, kind)
	if login.Challenge == nil {
		t.Fatal("MFA not required")
	}
	code, err := totp.GenerateCode(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.Verify(context.Background(), login.Challenge.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	return verified
}

func TestTOTPAttemptsExpirationAndCapacity(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	secret := enableTOTPTest(t, s, bootstrap, &now)
	ctx := context.Background()
	login := loginTest(t, s, "cookie")
	for i := 0; i < 5; i++ {
		_, err := s.Verify(ctx, login.Challenge.ID, "bad")
		want := ErrCode
		if i == 4 {
			want = ErrChallengeAttempts
		}
		if !errors.Is(err, want) {
			t.Fatal(i, err)
		}
	}
	code, _ := totp.GenerateCode(secret, now)
	if _, err := s.Verify(ctx, login.Challenge.ID, code); !errors.Is(err, ErrChallengeAttempts) {
		t.Fatal("exhausted challenge succeeded", err)
	}
	login = loginTest(t, s, "bearer")
	now = now.Add(5 * time.Minute)
	if _, err := s.Verify(ctx, login.Challenge.ID, code); !errors.Is(err, ErrChallengeExpired) {
		t.Fatal("expired challenge accepted", err)
	}
	if _, err := db.DB.Exec("DELETE FROM auth_challenges"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxSessions; i++ {
		digest := sha256.Sum256([]byte(fmt.Sprint(i)))
		if _, err := db.DB.Exec("INSERT INTO auth_challenges(id_hash,admin_id,admin_revision,kind,remember,expires_at,attempts) VALUES(?,1,2,'cookie',0,?,0)", digest[:], now.Add(5*time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.LoginAccount(ctx, testUsername, testCredential, false, "cookie"); !errors.Is(err, ErrBusy) {
		t.Fatal("unbounded challenges", err)
	}
	now = now.Add(5 * time.Minute)
	if login = loginTest(t, s, "cookie"); login.Challenge == nil {
		t.Fatal("expired capacity not reclaimed")
	}
}

func TestEnrollmentBoundToSessionReplacementAndAttempts(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	ctx := context.Background()
	setupTest(t, s, bootstrap)
	a, b := loginTest(t, s, "cookie"), loginTest(t, s, "cookie")
	one, err := s.EnrollTOTP(ctx, a.Token, "cookie", testCredential, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmTOTP(ctx, b.Token, "cookie", one.ID, "bad"); !errors.Is(err, ErrChallenge) {
		t.Fatal("another session used enrollment", err)
	}
	two, err := s.EnrollTOTP(ctx, a.Token, "cookie", testCredential, 1)
	if err != nil || two.ID == one.ID || two.Secret == one.Secret {
		t.Fatal("replacement did not rotate pending secret", err)
	}
	if err := s.ConfirmTOTP(ctx, a.Token, "cookie", one.ID, "bad"); !errors.Is(err, ErrChallenge) {
		t.Fatal("replaced enrollment accepted", err)
	}
	for i := 0; i < 5; i++ {
		err := s.ConfirmTOTP(ctx, a.Token, "cookie", two.ID, "bad")
		want := ErrCode
		if i == 4 {
			want = ErrChallengeAttempts
		}
		if !errors.Is(err, want) {
			t.Fatal(i, err)
		}
	}
	code, _ := totp.GenerateCode(two.Secret, s.now())
	if err := s.ConfirmTOTP(ctx, a.Token, "cookie", two.ID, code); !errors.Is(err, ErrChallengeAttempts) {
		t.Fatal("exhausted enrollment accepted", err)
	}
	var enabled bool
	if err := db.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM auth_totp)").Scan(&enabled); err != nil || enabled {
		t.Fatal("failed enrollment enabled MFA", err)
	}
	if err := s.Logout(ctx, a.Token, "cookie"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM auth_enrollments").Scan(&count); err != nil || count != 0 {
		t.Fatal("logout retained enrollment", count, err)
	}
}

func TestTOTPStateAndChallengeSurviveRestartWithoutPlaintext(t *testing.T) {
	s, db, root, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	secret := enableTOTPTest(t, s, bootstrap, &now)
	login := loginTest(t, s, "bearer")
	var cipher []byte
	if err := db.DB.QueryRow("SELECT secret_cipher FROM auth_totp").Scan(&cipher); err != nil || strings.Contains(string(cipher), secret) {
		t.Fatal("factor plaintext stored", err)
	}
	db.Close()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err = New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	code, _ := totp.GenerateCode(secret, now)
	credentials, err := s.Verify(context.Background(), login.Challenge.ID, code)
	if err != nil {
		t.Fatal("lost challenge on restart", err)
	}
	state, err := s.AuthState(context.Background(), credentials.Token, "bearer")
	if err != nil || !state.TOTPEnabled || state.Revision != 2 {
		t.Fatal(state, err)
	}
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthState(context.Background(), credentials.Token, "bearer"); err != nil {
		t.Fatal("state query writes", err)
	}
	if _, err := s.Authenticate(context.Background(), credentials.Token, "bearer"); err != nil {
		t.Fatal("session query writes", err)
	}
}

func TestVerifyConcurrentSingleUseAndPersistentReplayProtection(t *testing.T) {
	s, _, _, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	secret := enableTOTPTest(t, s, bootstrap, &now)
	login := loginTest(t, s, "cookie")
	code, _ := totp.GenerateCode(secret, now)
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Verify(context.Background(), login.Challenge.ID, code)
			results <- err
		}()
	}
	wg.Wait()
	wins := 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrChallenge) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatal("challenge double consumption", wins)
	}
	login = loginTest(t, s, "bearer")
	if _, err := s.Verify(context.Background(), login.Challenge.ID, code); !errors.Is(err, ErrCode) {
		t.Fatal("TOTP reused for another challenge", err)
	}
}

func TestTOTPRequiredForRotationAndDisable(t *testing.T) {
	for _, disable := range []bool{false, true} {
		t.Run(fmt.Sprint(disable), func(t *testing.T) {
			s, _, _, bootstrap := serviceTest(t)
			now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
			secret := enableTOTPTest(t, s, bootstrap, &now)
			credentials := verifiedTest(t, s, secret, "cookie", now)
			action := func(code string) error {
				if disable {
					return s.DisableTOTP(context.Background(), credentials.Token, "cookie", testCredential, code, 2)
				}
				return s.RotateCredential(context.Background(), credentials.Token, "cookie", testCredential, "synthetic-new-admin-credential", code, 2)
			}
			code, _ := totp.GenerateCode(secret, now)
			if err := action(code); !errors.Is(err, ErrCode) {
				t.Fatal("login code reused for sensitive operation", err)
			}
			if err := action(""); !errors.Is(err, ErrCode) {
				t.Fatal("TOTP omitted", err)
			}
			if _, err := s.Authenticate(context.Background(), credentials.Token, "cookie"); err != nil {
				t.Fatal("failed action revoked session", err)
			}
			now = now.Add(30 * time.Second)
			code, _ = totp.GenerateCode(secret, now)
			if err := action(code); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Authenticate(context.Background(), credentials.Token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
				t.Fatal("old session survived sensitive operation", err)
			}
			if disable {
				login := loginTest(t, s, "cookie")
				if login.Challenge != nil || login.Token == "" {
					t.Fatal("disable retained MFA")
				}
			}
		})
	}
}

func TestEnrollmentExpiryCipherTamperAndCanceledVerification(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	enrollment, err := s.EnrollTOTP(context.Background(), cookie.Token, "cookie", testCredential, 1)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	if err = s.ConfirmTOTP(context.Background(), cookie.Token, "cookie", enrollment.ID, "bad"); !errors.Is(err, ErrChallengeExpired) {
		t.Fatal("expired enrollment", err)
	}
	enrollment, err = s.EnrollTOTP(context.Background(), cookie.Token, "cookie", testCredential, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("UPDATE auth_enrollments SET secret_cipher=?", append([]byte{1}, make([]byte, 60)...)); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmTOTP(context.Background(), cookie.Token, "cookie", enrollment.ID, "123456"); !errors.Is(err, ErrFactor) {
		t.Fatal("tampered factor", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.Verify(ctx, strings.Repeat("a", 64), "123456"); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled verification", err)
	}
}

func TestTOTPClockWindowUsesRFC6238GoldenCodes(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for _, row := range []struct {
		at   int64
		code string
	}{{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"}, {1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"}} {
		step, err := totpStep(secret, row.code, time.Unix(row.at, 0))
		if err != nil || step != row.at/30 {
			t.Fatal("RFC6238 mismatch", row, step, err)
		}
	}
	if _, err := totpStep(secret, "287082", time.Unix(120, 0)); !errors.Is(err, ErrCode) {
		t.Fatal("out-of-window code accepted", err)
	}
}

func TestMissingEncryptionMetadataCannotRebindTOTPSecrets(t *testing.T) {
	s, db, root, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	enableTOTPTest(t, s, bootstrap, &now)
	keyPath := filepath.Join(root, "secrets/instance.key")
	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("DELETE FROM encryption_metadata"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if opened, err := store.Open(context.Background(), root); !errors.Is(err, store.ErrSecretKey) {
		if opened != nil {
			opened.Close()
		}
		t.Fatal("rebound orphan TOTP secrets", err)
	}
	after, err := os.ReadFile(keyPath)
	if err != nil || string(before) != string(after) {
		t.Fatal("replaced original key", err)
	}
}

func TestFailedVerificationDoesNotConsumeValidCode(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	secret := enableTOTPTest(t, s, bootstrap, &now)
	login := loginTest(t, s, "bearer")
	code, _ := totp.GenerateCode(secret, now)
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(context.Background(), login.Challenge.ID, code); err == nil {
		t.Fatal("readonly verification succeeded")
	}
	if _, err := db.DB.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(context.Background(), login.Challenge.ID, code); err != nil {
		t.Fatal("failure consumed code/challenge", err)
	}
}

func TestExpiredSessionCannotRotateOrEnroll(t *testing.T) {
	s, _, _, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	now = now.Add(12 * time.Hour)
	if err := s.RotateCredential(context.Background(), cookie.Token, "cookie", testCredential, "synthetic-new-admin-credential", "", 1); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("expired session rotated credential", err)
	}
	if _, err := s.EnrollTOTP(context.Background(), cookie.Token, "cookie", testCredential, 1); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("expired session enrolled TOTP", err)
	}
}

func TestTOTPEnrollmentChallengeAndReplay(t *testing.T) {
	s, db, _, bootstrap := serviceTest(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	enrollment, err := s.EnrollTOTP(ctx, cookie.Token, "cookie", testCredential, 1)
	if err != nil || enrollment.Secret == "" || enrollment.URI == "" {
		t.Fatal(enrollment, err)
	}
	code, err := totp.GenerateCode(enrollment.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmTOTP(ctx, cookie.Token, "cookie", enrollment.ID, code); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, cookie.Token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("enrollment retained unverified session", err)
	}
	login, err := s.LoginAccount(ctx, testUsername, testCredential, true, "bearer")
	if err != nil || login.Token != "" || login.Challenge == nil {
		t.Fatal("MFA bypassed", login, err)
	}
	var sessions int
	if err := db.DB.QueryRow("SELECT count(*) FROM auth_sessions").Scan(&sessions); err != nil || sessions != 0 {
		t.Fatal("challenge created a session", sessions, err)
	}
	if _, err := s.Verify(ctx, login.Challenge.ID, code); !errors.Is(err, ErrCode) {
		t.Fatal("replayed enrollment code", err)
	}
	now = now.Add(30 * time.Second)
	code, _ = totp.GenerateCode(enrollment.Secret, now)
	verified, err := s.Verify(ctx, login.Challenge.ID, code)
	if err != nil || verified.Token == "" || verified.Kind != "bearer" || !verified.Remember || verified.Session.Verification != "verified" {
		t.Fatal(verified, err)
	}
	if _, err := s.Authenticate(ctx, verified.Token, "bearer"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, login.Challenge.ID, code); !errors.Is(err, ErrChallenge) {
		t.Fatal("challenge used twice", err)
	}
}
