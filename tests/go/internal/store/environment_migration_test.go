package store

import (
	"bytes"
	"testing"

	"fls-go/internal/schema"
)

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
