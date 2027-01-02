package store

import (
	"bytes"
	"regexp"
	"testing"

	"fls-go/internal/schema"
)

func TestEnvironmentAccountsPreserveDefaultIdentity(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 50)
	ciphertext, err := old.SealSecret("environment", "ACCOUNT", "value", []byte("default"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, `INSERT INTO environment(key,value_cipher,updated_at) VALUES('ACCOUNT',?,'then')`, ciphertext)
	var id string
	if err := old.DB.QueryRow(`SELECT id FROM environment WHERE key='ACCOUNT'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db := openTest(t, root)
	var value []byte
	if err := db.DB.QueryRow(`SELECT value_cipher FROM environment WHERE key='ACCOUNT' AND id=? AND slot=0 AND position=0 AND enabled=1`, id).Scan(&value); err != nil || !bytes.Equal(value, ciphertext) {
		t.Fatal("lost default account", err)
	}
	execTest(t, db.DB, `INSERT INTO environment(key,value_cipher,updated_at,slot) VALUES('ACCOUNT',?,'now',1)`, ciphertext)
	if _, err := db.DB.Exec(`INSERT INTO environment(key,value_cipher,updated_at) VALUES('ACCOUNT',?,'now')`, ciphertext); err == nil {
		t.Fatal("duplicate default account accepted")
	}
}

func TestEnvironmentIdentityUpgradeFrom47(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 47)
	ciphertext, err := old.SealSecret("environment", "TOKEN", "value", []byte("preserved"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, `INSERT INTO environment_groups(id,name,created_at,updated_at) VALUES('g','group','now','now')`)
	execTest(t, old.DB, `INSERT INTO environment(key,value_cipher,revision,updated_at,group_id) VALUES('TOKEN',?,7,'then','g')`, ciphertext)
	old.Close()
	db := openTest(t, root)
	var id string
	var value []byte
	if err := db.DB.QueryRow(`SELECT id,value_cipher FROM environment WHERE key='TOKEN' AND revision=7 AND group_id='g' AND updated_at='then'`).Scan(&id, &value); err != nil {
		t.Fatal(err)
	}
	validID := regexp.MustCompile(`^env_[0-9a-f]{32}$`)
	if !validID.MatchString(id) || !bytes.Equal(ciphertext, value) {
		t.Fatal("invalid identity or changed ciphertext")
	}
	execTest(t, db.DB, `DELETE FROM environment_groups WHERE id='g'`)
	db.Close()
	db = openTest(t, root)
	var got string
	if err := db.DB.QueryRow(`SELECT id FROM environment WHERE key='TOKEN' AND group_id IS NULL`).Scan(&got); err != nil || got != id {
		t.Fatal("identity lost on reopen", err)
	}
	execTest(t, db.DB, `DELETE FROM environment WHERE key='TOKEN'`)
	execTest(t, db.DB, `INSERT INTO environment(key,value_cipher,updated_at) VALUES('TOKEN',?,'now')`, ciphertext)
	if err := db.DB.QueryRow(`SELECT id FROM environment WHERE key='TOKEN'`).Scan(&got); err != nil || got == id || !validID.MatchString(got) {
		t.Fatal("reused identity", err)
	}
}

func TestSchemaThirtySevenPreservesEnvironmentCiphertextAndAddsRevisionHistory(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 36)
	ciphertext, err := old.SealSecret("environment", "GLOBAL_TOKEN", "value", []byte("preserved"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO environment(key,value_cipher,revision,updated_at) VALUES(?,?,7,'2026-12-15T00:00:00Z')", "GLOBAL_TOKEN", ciphertext)
	old.Close()
	migrated := openTest(t, root)
	var got []byte
	if err := migrated.DB.QueryRow("SELECT value_cipher FROM environment WHERE key='GLOBAL_TOKEN'").Scan(&got); err != nil || !bytes.Equal(got, ciphertext) {
		t.Fatal("schema migration changed encrypted variable bytes", err)
	}
	plain, err := migrated.OpenSecret("environment", "GLOBAL_TOKEN", "value", got)
	if err != nil || string(plain) != "preserved" {
		t.Fatal("migrated environment secret is unreadable", err)
	}
	execTest(t, migrated.DB, "INSERT INTO environment_retired_revisions(key,revision) VALUES('REMOVED',4)")
	var version int
	if err := migrated.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schema.Current().Max {
		t.Fatalf("migration version = %d, want %d: %v", version, schema.Current().Max, err)
	}
}
