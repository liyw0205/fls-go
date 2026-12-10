package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestSchemaThreeAuthUpgradePreservesSessionsAndKey(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 3)
	execTest(t, old.DB, "INSERT INTO auth_admin VALUES(1,?,7,1700000000)", strings.Repeat("x", 100))
	execTest(t, old.DB, "INSERT INTO auth_sessions VALUES(?,1,7,'cookie',?,1700000000,2000000000)", make([]byte, 32), strings.Repeat("a", 64))
	var key []byte
	if err := old.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&key); err != nil {
		t.Fatal(err)
	}
	old.Close()
	s := openTest(t, root)
	var hash, csrf string
	var revision int
	if err := s.DB.QueryRow("SELECT credential_hash,revision FROM auth_admin").Scan(&hash, &revision); err != nil || hash != strings.Repeat("x", 100) || revision != 7 {
		t.Fatal("upgrade changed credentials", err)
	}
	if err := s.DB.QueryRow("SELECT csrf_token FROM auth_sessions").Scan(&csrf); err != nil || csrf != strings.Repeat("a", 64) {
		t.Fatal("upgrade changed session", err)
	}
	var after []byte
	if err := s.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&after); err != nil || string(key) != string(after) {
		t.Fatal("upgrade changed key", err)
	}
	for _, name := range []string{"auth_totp", "auth_enrollments", "auth_challenges"} {
		var strict int
		if err := s.DB.QueryRow("SELECT strict FROM pragma_table_list WHERE name=?", name).Scan(&strict); err != nil || strict != 1 {
			t.Fatal("missing strict MFA table", name, err)
		}
	}
}

func TestSchemaFourMFAUpgradePreservesChallengesAndKey(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 4)
	execTest(t, old.DB, "INSERT INTO auth_admin VALUES(1,?,7,1700000000)", strings.Repeat("x", 100))
	id := sha256.Sum256([]byte("synthetic-old-challenge"))
	execTest(t, old.DB, "INSERT INTO auth_challenges VALUES(?,1,7,'bearer',1,2000000000,2)", id[:])
	cipher, err := old.SealSecret("auth_totp", "admin", "secret", []byte("synthetic-totp-secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO auth_totp VALUES(1,?,12345)", cipher)
	var key []byte
	if err = old.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&key); err != nil {
		t.Fatal(err)
	}
	old.Close()
	s := openTest(t, root)
	var method, purpose, kind string
	var remember bool
	var attempts int
	var session []byte
	if err = s.DB.QueryRow("SELECT method,purpose,kind,remember,attempts,session_hash FROM auth_challenges WHERE id_hash=?", id[:]).Scan(&method, &purpose, &kind, &remember, &attempts, &session); err != nil || method != "totp" || purpose != "login" || kind != "bearer" || !remember || attempts != 2 || session != nil {
		t.Fatal("upgrade changed challenge", err)
	}
	var after []byte
	if err = s.DB.QueryRow("SELECT secret_cipher FROM auth_totp").Scan(&after); err != nil || !bytes.Equal(after, cipher) {
		t.Fatal("upgrade changed TOTP", err)
	}
	if err = s.DB.QueryRow("SELECT key_digest FROM encryption_metadata").Scan(&after); err != nil || !bytes.Equal(after, key) {
		t.Fatal("upgrade changed key", err)
	}
	for _, name := range []string{"auth_notification", "auth_notification_codes"} {
		var strict int
		if err = s.DB.QueryRow("SELECT strict FROM pragma_table_list WHERE name=?", name).Scan(&strict); err != nil || strict != 1 {
			t.Fatal("missing strict notification table", err)
		}
	}
}

func TestUnboundNotificationCodeCannotRebindKey(t *testing.T) {
	root := t.TempDir()
	s := openTest(t, root)
	id := sha256.Sum256([]byte("synthetic-orphan-code"))
	hash := sha256.Sum256([]byte("123456"))
	execTest(t, s.DB, "INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,1700000000)", strings.Repeat("x", 100))
	execTest(t, s.DB, "INSERT INTO auth_challenges(id_hash,admin_id,admin_revision,kind,remember,expires_at,method) VALUES(?,1,1,'cookie',0,2000000000,'notification')", id[:])
	cipher, err := s.SealSecret("auth_notification_codes", "synthetic", "code_hash", hash[:])
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, s.DB, "INSERT INTO auth_notification_codes(id_hash,code_cipher,history_cipher,channel_revision,status,sends,next_send_at) VALUES(?,?,?,1,'sent',1,1800000000)", id[:], cipher, cipher)
	execTest(t, s.DB, "DELETE FROM encryption_metadata")
	s.Close()
	if _, err = Open(context.Background(), root); !errors.Is(err, ErrSecretKey) {
		t.Fatal("orphan notification code rebound key", err)
	}
}
