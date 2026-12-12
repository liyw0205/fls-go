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

func TestSchemaNineteenRetainsOriginalFilesAndAddsImmutableBindings(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 18)
	version, key, at := strings.Repeat("a", 64), strings.Repeat("b", 32), "2026-12-13T00:00:00Z"
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,result_json,version,created_at,updated_at) VALUES('original','admin',?,'scripts.update','file',?,'running','{}',?,?,?)`, key, version, version, at, at)
	execTest(t, old.DB, `INSERT INTO file_updates(operation_id,principal,path,temporary,expected_version,content_sha256,phase) VALUES('original','admin','content',?,?,?,'reserved')`, strings.Repeat("c", 64)+".tmp", version, version)
	execTest(t, old.DB, `INSERT INTO tasks(id,name,command,config_path,revision,created_at,updated_at) VALUES('task-old','Original','private command','content',3,?,?)`, at, at)
	cipher, err := old.SealSecret("task_env", "task-old", "TOKEN", []byte("synthetic secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task-old','TOKEN',?)", cipher)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var gotCipher []byte
	if err := s.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id='task-old'").Scan(&gotCipher); err != nil || !bytes.Equal(gotCipher, cipher) {
		t.Fatal("cipher changed", err)
	}
	if plain, err := s.OpenSecret("task_env", "task-old", "TOKEN", gotCipher); err != nil || string(plain) != "synthetic secret" {
		t.Fatal("instance key changed", err)
	}
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM file_updates WHERE operation_id='original' AND path='content' AND phase='reserved'").Scan(&count); err != nil || count != 1 {
		t.Fatal("old intent lost", count, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM file_update_bindings").Scan(&count); err != nil || count != 0 {
		t.Fatal("migration invented bindings", count, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "data/migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal(err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 18 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal(checkpoint, err)
	}
	insert := `INSERT INTO file_update_bindings(operation_id,principal,idempotency_key,task_id,task_revision,path,expected_version,content_sha256) VALUES(?,?,?,?,?,?,?,?)`
	for _, bad := range []struct {
		id       string
		revision int
	}{{"missing", 1}, {"original", 0}, {"original", -1}} {
		if _, err := s.DB.Exec(insert, bad.id, "admin", key, "task-config", bad.revision, "content", version, version); err == nil {
			t.Fatal("invalid binding accepted", bad)
		}
	}
	execTest(t, s.DB, insert, "original", "admin", key, "deleted-task", 1, "content", version, version)
	if _, err := s.DB.Exec("UPDATE file_update_bindings SET path='other'"); err == nil {
		t.Fatal("binding was mutable")
	}
	if _, err := s.DB.Exec("DELETE FROM file_update_bindings"); err == nil {
		t.Fatal("historical binding was deleted")
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM file_update_bindings WHERE task_id='deleted-task' AND path='content'").Scan(&count); err != nil || count != 1 {
		t.Fatal("binding requires live task", count, err)
	}
}
