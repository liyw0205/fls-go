package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/schema"
)

func TestSchemaEighteenPreservesDataAndConstrainsFileEvidence(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 17)
	at, version := "2026-12-12T00:00:00.123456789Z", strings.Repeat("a", 64)
	execTest(t, old.DB, `INSERT INTO tasks(id,name,command,revision,created_at,updated_at) VALUES('task','Original','echo original',5,?,?)`, at, at)
	cipher, err := old.SealSecret("task_env", "task", "TOKEN", []byte("synthetic secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task','TOKEN',?)", cipher)
	result := `{"original":true}`
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.update','task',?,'succeeded',?,?,?,?)`, strings.Repeat("b", 32), version, result, version, at, at)
	old.Close()
	s := openTest(t, root)
	var command, gotResult, gotVersion string
	var revision, count int
	if err := s.DB.QueryRow("SELECT command,revision FROM tasks").Scan(&command, &revision); err != nil || command != "echo original" || revision != 5 {
		t.Fatal("migration changed task", err)
	}
	if err := s.DB.QueryRow("SELECT result_json,version FROM operations").Scan(&gotResult, &gotVersion); err != nil || gotResult != result || gotVersion != version {
		t.Fatal("migration rewrote historical receipt", err)
	}
	var gotCipher []byte
	if err := s.DB.QueryRow("SELECT value_cipher FROM task_env").Scan(&gotCipher); err != nil || !bytes.Equal(gotCipher, cipher) {
		t.Fatal("migration rewrote ciphertext", err)
	}
	if plain, err := s.OpenSecret("task_env", "task", "TOKEN", gotCipher); err != nil || string(plain) != "synthetic secret" {
		t.Fatal("migration changed instance key", err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM file_updates").Scan(&count); err != nil || count != 0 {
		t.Fatal("migration invented file intents", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "data/migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("missing upgrade checkpoint", err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 17 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("checkpoint identity drift", checkpoint, err)
	}
	insert := `INSERT INTO file_updates(operation_id,principal,path,temporary,expected_version,content_sha256,phase,record_json,outcome) VALUES(?,?,?,?,?,?,?,?,?)`
	for _, test := range []struct{ operation, phase, record, outcome string }{
		{"missing", "reserved", "", ""},
		{"operation", "invalid", "", ""},
		{"operation", "reserved", "{}", ""},
		{"operation", "prepared", "", ""},
		{"operation", "terminal", "", ""},
	} {
		if _, err := s.DB.Exec(insert, test.operation, "admin", "content", strings.Repeat("c", 64)+".tmp", version, version, test.phase, test.record, test.outcome); err == nil {
			t.Fatal("invalid file journal row accepted", test)
		}
	}
}
