package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"fls-go/internal/store"
)

func TestAccountValidationCountsUnicodeWithoutTrimming(t *testing.T) {
	for _, row := range []struct {
		value string
		valid bool
	}{
		{strings.Repeat("中", 7), false}, {strings.Repeat("中", 8), true},
		{strings.Repeat("😀", 32), true}, {strings.Repeat("😀", 33), false},
		{" space  ", true}, {"abcd\n123", false}, {"abcd\x7f123", false},
		{"abcd\u0085123", false}, {"abcd\xff123", false},
	} {
		if ValidPassword(row.value) != row.valid {
			t.Fatalf("password validation mismatch: length %d", len(row.value))
		}
	}
	for _, username := range []string{"ab", "admin\n", "管理员", strings.Repeat("a", 33), " admin", "a/b"} {
		if ValidUsername(username) {
			t.Fatal("invalid username accepted")
		}
	}
	for _, username := range []string{"Admin.User", "a_-", strings.Repeat("Z", 32)} {
		if !ValidUsername(username) {
			t.Fatal("valid username rejected")
		}
	}
}

func TestAccountLoginRequiresExactUsernameAndPassword(t *testing.T) {
	s, _, _, _ := serviceTest(t)
	ctx := context.Background()
	password := " 中文密码😀abc "
	if err := s.SetupAccount(ctx, "Admin.User", password); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ username, password string }{
		{"admin.user", password}, {"other", password}, {"Admin.User", "wrong-password"},
	} {
		if _, err := s.LoginAccount(ctx, row.username, row.password, false, "bearer"); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal("wrong credentials accepted", err)
		}
	}
	if _, err := s.LoginAccount(ctx, "Admin.User", password, false, "bearer"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, strings.TrimSpace(password), false, "bearer"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("legacy credential-only login accepted", err)
	}
}

func legacyAccountTest(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	s, db, _, _ := serviceTest(t)
	hash, err := hashCredential(testCredential)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,?)", hash, s.now().Unix()); err != nil {
		t.Fatal(err)
	}
	return s, db
}

func TestLegacyAccountMigrationIsExplicitAtomicAndRevokesSessions(t *testing.T) {
	s, db := legacyAccountTest(t)
	ctx := context.Background()
	status, err := s.Status(ctx)
	if err != nil || status.Required || !status.MigrationRequired || status.CredentialsVersion != 1 {
		t.Fatal(status, err)
	}
	if _, err = s.LoginAccount(ctx, testUsername, testCredential, false, "bearer"); !errors.Is(err, ErrMigrationRequired) {
		t.Fatal(err)
	}
	old, err := s.Login(ctx, testCredential, false, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.DB.Exec("UPDATE settings SET revision=7"); err != nil {
		t.Fatal(err)
	}
	sealed, err := db.SealSecret("environment", "migration", "secret", []byte("retained"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		current, password string
		revision          int64
		want              error
	}{
		{"wrong-synthetic-credential", "new-password", 1, ErrUnauthenticated},
		{testCredential, "short", 1, ErrInvalid}, {testCredential, "new-password", 2, ErrStale},
		{testCredential, testCredential, 1, ErrInvalid},
	} {
		if err = s.MigrateAccount(ctx, old.Token, "bearer", row.current, "admin", row.password, row.revision); !errors.Is(err, row.want) {
			t.Fatal(err, row.want)
		}
	}
	if _, err = s.Authenticate(ctx, old.Token, "bearer"); err != nil {
		t.Fatal("failed migration revoked old session", err)
	}
	if _, err = db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	if err = s.MigrateAccount(ctx, old.Token, "bearer", testCredential, "admin", "new-password", 1); err == nil {
		t.Fatal("read-only migration succeeded")
	}
	if _, err = db.DB.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	if err = s.MigrateAccount(ctx, old.Token, "bearer", testCredential, "admin", "new-password", 1); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(ctx, old.Token, "bearer"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("old session survived", err)
	}
	if _, err = s.Login(ctx, testCredential, false, "bearer"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("old credential survived", err)
	}
	if _, err = s.LoginAccount(ctx, "admin", "new-password", false, "cookie"); err != nil {
		t.Fatal(err)
	}
	var revision, events int
	if err = db.DB.QueryRow("SELECT revision FROM settings").Scan(&revision); err != nil || revision != 7 {
		t.Fatal("settings lost", err)
	}
	if err = db.DB.QueryRow("SELECT count(*) FROM auth_account_migrations").Scan(&events); err != nil || events != 1 {
		t.Fatal("missing local migration audit", err)
	}
	if value, err := db.OpenSecret("environment", "migration", "secret", sealed); err != nil || string(value) != "retained" {
		t.Fatal("instance key changed", err)
	}
}

func TestLegacyMigrationRequiresAndPreservesTOTP(t *testing.T) {
	s, db := legacyAccountTest(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	legacy, err := s.Login(ctx, testCredential, false, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := s.EnrollTOTP(ctx, legacy.Token, "bearer", testCredential, 1)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(enrollment.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmTOTP(ctx, legacy.Token, "bearer", enrollment.ID, code); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	pending, err := s.Login(ctx, testCredential, false, "bearer")
	if err != nil || pending.Challenge == nil {
		t.Fatal("MFA bypassed", err)
	}
	if err = s.MigrateAccount(ctx, pending.Token, "bearer", testCredential, "admin", "new-password", 2); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("unverified migration accepted", err)
	}
	code, err = totp.GenerateCode(enrollment.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.Verify(ctx, pending.Challenge.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.MigrateAccount(ctx, verified.Token, "bearer", testCredential, "admin", "new-password", 2); err != nil {
		t.Fatal(err)
	}
	var enabled, attempts int
	if err = db.DB.QueryRow("SELECT count(*) FROM auth_totp").Scan(&enabled); err != nil || enabled != 1 {
		t.Fatal("migration disabled TOTP", err)
	}
	if err = db.DB.QueryRow("SELECT count(*) FROM auth_challenges").Scan(&attempts); err != nil || attempts != 0 {
		t.Fatal("old challenges retained", err)
	}
	pending, err = s.LoginAccount(ctx, "admin", "new-password", false, "cookie")
	if err != nil || pending.Challenge == nil {
		t.Fatal("new account bypassed MFA", err)
	}
}

func TestEightCharacterPasswordReauthenticationAndRotation(t *testing.T) {
	s, _, _, _ := serviceTest(t)
	ctx := context.Background()
	if err := s.SetupAccount(ctx, "admin", "密码密码密码密码"); err != nil {
		t.Fatal(err)
	}
	old, err := s.LoginAccount(ctx, "admin", "密码密码密码密码", false, "cookie")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RotatePassword(ctx, old.Token, "cookie", "密码密码密码密码", strings.Repeat("😀", 32), "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err = s.LoginAccount(ctx, "admin", strings.Repeat("😀", 32), false, "bearer"); err != nil {
		t.Fatal(err)
	}
}
