package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	totplib "github.com/pquerna/otp/totp"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/notify"
	"fls-go/internal/store"
)

type codeSender struct {
	mu    sync.Mutex
	codes []string
	err   error
	hook  func()
}

func (s *codeSender) Send(ctx context.Context, c notify.Telegram, text string) error {
	parts := strings.Split(text, "code: ")
	if len(parts) != 2 || len(parts[1]) < 6 {
		return notify.ErrConfig
	}
	s.mu.Lock()
	s.codes = append(s.codes, parts[1][:6])
	s.mu.Unlock()
	if s.hook != nil {
		s.hook()
	}
	return s.err
}
func (s *codeSender) latest() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.codes[len(s.codes)-1]
}
func notificationConfigTest() notify.Telegram {
	return notify.Telegram{ChatID: "-12345", BotToken: "12345:synthetic_test_bot_token_123456"}
}

func notificationServiceTest(t *testing.T) (*Service, *store.Store, string, *codeSender, *time.Time, Credentials) {
	t.Helper()
	s, db, root, bootstrap := serviceTest(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	sender := &codeSender{}
	s.sender = sender
	setupTest(t, s, bootstrap)
	cookie := loginTest(t, s, "cookie")
	if err := s.ConfigureNotification(context.Background(), cookie.Token, "cookie", testCredential, "", 1, notificationConfigTest()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(context.Background(), cookie.Token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("configuration retained session", err)
	}
	cookie = loginTest(t, s, "cookie")
	return s, db, root, sender, &now, cookie
}

func enableNotificationTest(t *testing.T, s *Service, sender *codeSender, now *time.Time, cookie Credentials) {
	t.Helper()
	enrollment, err := s.EnrollNotification(context.Background(), cookie.Token, "cookie", testCredential, 2)
	if err != nil || enrollment.Challenge == nil || enrollment.Challenge.Delivery != "sent" {
		t.Fatal("enrollment", err)
	}
	if err = s.ConfirmNotification(context.Background(), cookie.Token, "cookie", enrollment.Challenge.ID, sender.latest()); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(60 * time.Second)
}

func TestNotificationEnrollmentBoundAndSingleUseLogin(t *testing.T) {
	s, db, _, sender, now, cookie := notificationServiceTest(t)
	ctx := context.Background()
	state, err := s.AuthState(ctx, cookie.Token, "cookie")
	if err != nil || !state.NotificationConfigured || state.NotificationEnabled || state.Revision != 2 {
		t.Fatal(state, err)
	}
	enrollment, err := s.EnrollNotification(ctx, cookie.Token, "cookie", testCredential, 2)
	if err != nil || enrollment.Token != "" || enrollment.Challenge.Method != "notification" || enrollment.Challenge.Delivery != "sent" {
		t.Fatal("enrollment created session", err)
	}
	other := loginTest(t, s, "cookie")
	if err = s.ConfirmNotification(ctx, other.Token, "cookie", enrollment.Challenge.ID, sender.latest()); !errors.Is(err, ErrChallenge) {
		t.Fatal("enrollment not bound", err)
	}
	if _, err = s.Verify(ctx, enrollment.Challenge.ID, sender.latest()); !errors.Is(err, ErrChallenge) {
		t.Fatal("enrollment used as login", err)
	}
	if _, err = s.ResendCode(ctx, enrollment.Challenge.ID); !errors.Is(err, ErrChallenge) {
		t.Fatal("enrollment used as public resend", err)
	}
	if err = s.ConfirmNotification(ctx, cookie.Token, "cookie", enrollment.Challenge.ID, sender.latest()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(ctx, other.Token, "cookie"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("confirmation retained other session", err)
	}
	if _, err = s.LoginAccount(ctx, testUsername, testCredential, false, "bearer"); err == nil {
		t.Fatal("login bypassed global send cooldown")
	}
	*now = now.Add(60 * time.Second)
	login, err := s.LoginAccount(ctx, testUsername, testCredential, true, "bearer")
	if err != nil || login.Token != "" || login.Challenge == nil || login.Challenge.Delivery != "sent" {
		t.Fatal("login granted early session", err)
	}
	var count int
	if err = db.DB.QueryRow("SELECT count(*) FROM auth_sessions").Scan(&count); err != nil || count != 0 {
		t.Fatal("pending login created session", err)
	}
	verified, err := s.Verify(ctx, login.Challenge.ID, sender.latest())
	if err != nil || verified.Kind != "bearer" || !verified.Remember || verified.Session.Verification != "verified" || verified.Session.ExpiresAt.Sub(*now) != 30*24*time.Hour {
		t.Fatal("original mode lost", err)
	}
	if _, err = s.Verify(ctx, login.Challenge.ID, sender.latest()); !errors.Is(err, ErrChallenge) {
		t.Fatal("challenge reused", err)
	}
	state, err = s.AuthState(ctx, verified.Token, "bearer")
	if err != nil || !state.NotificationEnabled || state.TOTPEnabled || state.Revision != 3 {
		t.Fatal(state, err)
	}
	if _, err = s.EnrollTOTP(ctx, verified.Token, "bearer", testCredential, 3); !errors.Is(err, ErrNotificationEnabled) {
		t.Fatal("TOTP bypassed notification policy", err)
	}
	if err = s.ConfigureNotification(ctx, verified.Token, "bearer", testCredential, "", 3, notificationConfigTest()); !errors.Is(err, ErrNotificationEnabled) {
		t.Fatal("active channel replaced", err)
	}
	if err = s.DisableNotification(ctx, verified.Token, "bearer", testCredential, 3); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(ctx, verified.Token, "bearer"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("disable retained session", err)
	}
	if c := loginTest(t, s, "cookie"); c.Challenge != nil {
		t.Fatal("disabled notification still required")
	}
}

func TestNotificationResendKeepsBudgetExpiryAndInvalidatesOldCode(t *testing.T) {
	s, db, _, sender, now, cookie := notificationServiceTest(t)
	enableNotificationTest(t, s, sender, now, cookie)
	ctx := context.Background()
	login := loginTest(t, s, "cookie")
	oldCode := sender.latest()
	if _, err := s.Verify(ctx, login.Challenge.ID, "bad"); !errors.Is(err, ErrCode) {
		t.Fatal(err)
	}
	var cooldown *CooldownError
	if _, err := s.ResendCode(ctx, login.Challenge.ID); !errors.As(err, &cooldown) || cooldown.Seconds != 60 {
		t.Fatal("resend cooldown", err)
	}
	*now = now.Add(60 * time.Second)
	resent, err := s.ResendCode(ctx, login.Challenge.ID)
	if err != nil || resent.Challenge.ID != login.Challenge.ID || !resent.Challenge.ExpiresAt.Equal(login.Challenge.ExpiresAt) || sender.latest() == oldCode {
		t.Fatal("resend replaced identity or reused code", err)
	}
	if _, err = s.Verify(ctx, login.Challenge.ID, oldCode); !errors.Is(err, ErrCode) {
		t.Fatal("old code accepted", err)
	}
	var attempts, sends int
	if err = db.DB.QueryRow("SELECT c.attempts,n.sends FROM auth_challenges c JOIN auth_notification_codes n ON n.id_hash=c.id_hash").Scan(&attempts, &sends); err != nil || attempts != 2 || sends != 2 {
		t.Fatal("budget reset", attempts, sends, err)
	}
	if _, err = s.Verify(ctx, login.Challenge.ID, sender.latest()); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationFailuresUnknownAndExplicitResend(t *testing.T) {
	for _, row := range []struct {
		name            string
		sendError, want error
		status          string
	}{{"failed", notify.ErrFailed, ErrDeliveryFailed, "failed"}, {"unknown", notify.ErrUnknown, ErrDeliveryUnknown, "unknown"}} {
		t.Run(row.name, func(t *testing.T) {
			s, db, _, sender, now, cookie := notificationServiceTest(t)
			enableNotificationTest(t, s, sender, now, cookie)
			sender.err = row.sendError
			login := loginTest(t, s, "bearer")
			old := sender.latest()
			if login.Challenge.Delivery != row.status {
				t.Fatal("fake delivery success")
			}
			if _, err := s.Verify(context.Background(), login.Challenge.ID, old); !errors.Is(err, row.want) {
				t.Fatal("unconfirmed delivery verified", err)
			}
			var attempts int
			if err := db.DB.QueryRow("SELECT attempts FROM auth_challenges").Scan(&attempts); err != nil || attempts != 0 {
				t.Fatal("unknown consumed code budget", err)
			}
			sender.err = nil
			*now = now.Add(60 * time.Second)
			if _, err := s.ResendCode(context.Background(), login.Challenge.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Verify(context.Background(), login.Challenge.ID, old); !errors.Is(err, ErrCode) {
				t.Fatal("unknown old code retained", err)
			}
			if _, err := s.Verify(context.Background(), login.Challenge.ID, sender.latest()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNotificationChallengeAttemptsExpiryAndSendCapacity(t *testing.T) {
	s, _, _, sender, now, cookie := notificationServiceTest(t)
	enableNotificationTest(t, s, sender, now, cookie)
	ctx := context.Background()
	login := loginTest(t, s, "cookie")
	for i := 0; i < 5; i++ {
		_, err := s.Verify(ctx, login.Challenge.ID, "invalid")
		want := ErrCode
		if i == 4 {
			want = ErrChallengeAttempts
		}
		if !errors.Is(err, want) {
			t.Fatal(i, err)
		}
	}
	*now = now.Add(60 * time.Second)
	if _, err := s.ResendCode(ctx, login.Challenge.ID); !errors.Is(err, ErrChallengeAttempts) {
		t.Fatal("resend replenished verification budget", err)
	}
	login = loginTest(t, s, "bearer")
	for i := 1; i < 5; i++ {
		*now = now.Add(60 * time.Second)
		if _, err := s.ResendCode(ctx, login.Challenge.ID); err != nil {
			t.Fatal(i, err)
		}
	}
	// A malformed future expiry does not bypass the independent send budget.
	if _, err := s.db.Exec("UPDATE auth_challenges SET expires_at=expires_at+300"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(60 * time.Second)
	if _, err := s.ResendCode(ctx, login.Challenge.ID); !errors.Is(err, ErrResendLimit) {
		t.Fatal("unbounded sends", err)
	}
	*now = now.Add(300 * time.Second)
	if _, err := s.Verify(ctx, login.Challenge.ID, sender.latest()); !errors.Is(err, ErrChallengeExpired) {
		t.Fatal("expired code accepted", err)
	}
}

func TestNotificationConcurrentVerifyAndResendSingleWinners(t *testing.T) {
	s, _, _, sender, now, cookie := notificationServiceTest(t)
	enableNotificationTest(t, s, sender, now, cookie)
	ctx := context.Background()
	login := loginTest(t, s, "cookie")
	*now = now.Add(60 * time.Second)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := s.ResendCode(ctx, login.Challenge.ID); results <- err }()
	}
	wins := 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			wins++
		} else {
			var cooldown *CooldownError
			if !errors.As(err, &cooldown) {
				t.Fatal(err)
			}
		}
	}
	if wins != 1 {
		t.Fatal("multiple sends claimed", wins)
	}
	code := sender.latest()
	for i := 0; i < 2; i++ {
		go func() { _, err := s.Verify(ctx, login.Challenge.ID, code); results <- err }()
	}
	wins = 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrChallenge) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatal("multiple sessions created", wins)
	}
}

func TestNotificationSendingDoesNotHoldTransactionOrSurviveRotation(t *testing.T) {
	s, _, _, sender, now, cookie := notificationServiceTest(t)
	enableNotificationTest(t, s, sender, now, cookie)
	ctx := context.Background()
	login := loginTest(t, s, "bearer")
	verified, err := s.Verify(ctx, login.Challenge.ID, sender.latest())
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(60 * time.Second)
	started, release := make(chan struct{}), make(chan struct{})
	sender.hook = func() { close(started); <-release }
	result := make(chan error, 1)
	go func() { _, err := s.LoginAccount(ctx, testUsername, testCredential, false, "cookie"); result <- err }()
	select {
	case <-started:
	case err = <-result:
		t.Fatal("send was not started", err)
	case <-time.After(5 * time.Second):
		t.Fatal("send start timeout")
	}
	var id []byte
	if err = s.db.QueryRow("SELECT id_hash FROM auth_challenges").Scan(&id); err != nil {
		close(release)
		t.Fatal(err)
	}
	if _, err = s.Authenticate(ctx, verified.Token, "bearer"); err != nil {
		close(release)
		t.Fatal("network holds DB transaction", err)
	}
	if err = s.RotateCredential(ctx, verified.Token, "bearer", testCredential, "synthetic-next-notify-credential", "", 3); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err = <-result; !errors.Is(err, ErrChallenge) {
		t.Fatal("obsolete send survived rotation", err)
	}
}

func TestNotificationRestartRetainsEncryptedCodeAndCooldown(t *testing.T) {
	s, db, root, sender, now, cookie := notificationServiceTest(t)
	enableNotificationTest(t, s, sender, now, cookie)
	ctx := context.Background()
	login := loginTest(t, s, "cookie")
	code := sender.latest()
	db.Close()
	reopened, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	s, err = New(ctx, reopened, root)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	s.sender = sender
	var cooldown *CooldownError
	if _, err = s.ResendCode(ctx, login.Challenge.ID); !errors.As(err, &cooldown) {
		t.Fatal("restart reset cooldown", err)
	}
	var cipher []byte
	id, _ := tokenDigest(login.Challenge.ID)
	if err = reopened.DB.QueryRow("SELECT code_cipher FROM auth_notification_codes WHERE id_hash=?", id).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	plain, err := reopened.OpenSecret("auth_notification_codes", hex.EncodeToString(id), "code_hash", cipher)
	digest := sha256.Sum256([]byte(code))
	if err != nil || string(plain) != string(digest[:]) || string(cipher) == code {
		t.Fatal("code is not encrypted hash", err)
	}
	if _, err = s.Verify(ctx, login.Challenge.ID, code); err != nil {
		t.Fatal("restart lost valid code", err)
	}
}

func TestNotificationRejectsUnconfiguredInactiveCorruptAndReadOnly(t *testing.T) {
	s, db, _, sender, now, cookie := notificationServiceTest(t)
	ctx := context.Background()
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnrollNotification(ctx, cookie.Token, "cookie", testCredential, 2); err == nil {
		t.Fatal("readonly enrollment succeeded")
	}
	if len(sender.codes) != 0 {
		t.Fatal("readonly enrollment sent")
	}
	if _, err := db.DB.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	enableNotificationTest(t, s, sender, now, cookie)
	for _, query := range []string{"UPDATE notification_channels SET enabled=0", "UPDATE notification_channels SET channel='webhook'"} {
		if _, err := db.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
		if _, err := s.LoginAccount(ctx, testUsername, testCredential, false, "cookie"); !errors.Is(err, ErrNotificationConfig) {
			t.Fatal("invalid channel granted session", err)
		}
		if _, err := db.DB.Exec("UPDATE notification_channels SET enabled=1,channel='telegram'"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.Exec("UPDATE notification_channels SET secrets_cipher=?", append([]byte{1}, make([]byte, 60)...)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginAccount(ctx, testUsername, testCredential, false, "cookie"); !errors.Is(err, ErrFactor) {
		t.Fatal("corrupt channel granted session", err)
	}
}

func TestNotificationVerifyReadOnlyCorruptionAndSendingRestart(t *testing.T) {
	s, db, root, sender, now, cookie := notificationServiceTest(t)
	enableNotificationTest(t, s, sender, now, cookie)
	ctx := context.Background()
	login := loginTest(t, s, "bearer")
	code := sender.latest()
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, login.Challenge.ID, code); err == nil {
		t.Fatal("readonly verification created session")
	}
	if _, err := db.DB.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	var cipher []byte
	if err := db.DB.QueryRow("SELECT code_cipher FROM auth_notification_codes").Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	broken := append([]byte(nil), cipher...)
	broken[len(broken)-1] ^= 0xff
	if _, err := db.DB.Exec("UPDATE auth_notification_codes SET code_cipher=?", broken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, login.Challenge.ID, code); !errors.Is(err, ErrFactor) {
		t.Fatal("corrupt code verified", err)
	}
	if _, err := db.DB.Exec("UPDATE auth_notification_codes SET code_cipher=?,status='sending'", cipher); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reopened, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	s, err = New(ctx, reopened, root)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	s.sender = sender
	if _, err = s.Verify(ctx, login.Challenge.ID, code); !errors.Is(err, ErrDeliveryUnknown) {
		t.Fatal("interrupted send became successful", err)
	}
	if len(sender.codes) != 2 {
		t.Fatal("restart resent notification")
	}
	*now = now.Add(60 * time.Second)
	if _, err = s.ResendCode(ctx, login.Challenge.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Verify(ctx, login.Challenge.ID, sender.latest()); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationSetupCancellationConfirmationRollbackAndTOTPIsolation(t *testing.T) {
	s, db, _, sender, now, cookie := notificationServiceTest(t)
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.EnrollNotification(cancelled, cookie.Token, "cookie", testCredential, 2); err == nil || len(sender.codes) != 0 {
		t.Fatal("cancelled enrollment sent", err)
	}
	enrollment, err := s.EnrollNotification(ctx, cookie.Token, "cookie", testCredential, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmNotification(ctx, cookie.Token, "cookie", enrollment.Challenge.ID, sender.latest()); err == nil {
		t.Fatal("readonly confirmation enabled policy")
	}
	if _, err = db.DB.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	state, err := s.AuthState(ctx, cookie.Token, "cookie")
	if err != nil || state.NotificationEnabled {
		t.Fatal("failed confirmation mutated policy", err)
	}
	if err = s.ConfirmNotification(ctx, cookie.Token, "cookie", enrollment.Challenge.ID, sender.latest()); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(60 * time.Second)
	login := loginTest(t, s, "cookie")
	verified, err := s.Verify(ctx, login.Challenge.ID, sender.latest())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DisableNotification(ctx, verified.Token, "cookie", "wrong-current-credential", 3); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("disable ignored current credential", err)
	}
	if err = s.DisableNotification(ctx, verified.Token, "cookie", testCredential, 4); !errors.Is(err, ErrStale) {
		t.Fatal("disable ignored revision", err)
	}
	if err = s.DisableNotification(ctx, verified.Token, "cookie", testCredential, 3); err != nil {
		t.Fatal(err)
	}
	cookie = loginTest(t, s, "cookie")
	totp, err := s.EnrollTOTP(ctx, cookie.Token, "cookie", testCredential, 4)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totplib.GenerateCode(totp.Secret, *now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmTOTP(ctx, cookie.Token, "cookie", totp.ID, code); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(30 * time.Second)
	verified = verifiedTest(t, s, totp.Secret, "cookie", *now)
	if _, err = s.EnrollNotification(ctx, verified.Token, "cookie", testCredential, 5); !errors.Is(err, ErrTOTPEnabled) {
		t.Fatal("notification bypassed TOTP", err)
	}
}
