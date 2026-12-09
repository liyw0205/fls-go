package store

import (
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
