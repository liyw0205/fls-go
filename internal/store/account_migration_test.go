package store

import (
	"strings"
	"testing"
)

func TestSchemaNinePreservesLegacyCredentialsUntilExplicitMigration(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 8)
	execTest(t, old.DB, "INSERT INTO auth_admin VALUES(1,?,7,1700000000)", strings.Repeat("x", 100))
	old.Close()
	s := openTest(t, root)
	var version, revision int
	var hash string
	var username *string
	if err := s.DB.QueryRow("SELECT credentials_version,username,credential_hash,revision FROM auth_admin").Scan(&version, &username, &hash, &revision); err != nil || version != 1 || username != nil || hash != strings.Repeat("x", 100) || revision != 7 {
		t.Fatal("implicit credential conversion", err)
	}
	for _, query := range []string{
		"UPDATE auth_admin SET credentials_version=2",
		"UPDATE auth_admin SET username='admin'",
		"UPDATE auth_admin SET credentials_version=2,username='a/b'",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("invalid account state accepted")
		}
	}
}
