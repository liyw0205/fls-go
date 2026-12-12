package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchemaSevenConfirmationUpgradePreservesTasksAndEncryptedEnvironment(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 7)
	at := "2026-12-10T00:00:00Z"
	digest := strings.Repeat("a", 64)
	key := strings.Repeat("b", 32)
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,revision,created_at,updated_at) VALUES('task_retained','Retained','true',9,?,?)", at, at)
	cipher, err := old.SealSecret("task_env", "task_retained", "TOKEN", []byte("synthetic-seven-secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task_retained','TOKEN',?)", cipher)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,result_json,version,created_at,updated_at) VALUES('op_retained','admin',?,'tasks.create','task',?,'succeeded','{"retained":true}',?,?,?)`, key, digest, digest, at, at)
	execTest(t, old.DB, "INSERT INTO operation_requests VALUES('admin',?,'op_retained',1,?)", key, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('op_retained',1,'complete','succeeded','{}',?)", at)
	old.Close()
	current := openTest(t, root)
	checkpoints := filepath.Join(root, "data", "migration-checkpoints")
	entries, err := os.ReadDir(checkpoints)
	if err != nil || len(entries) != 1 {
		t.Fatal("schema 7 upgrade did not create one checkpoint", len(entries), err)
	}
	if _, err = VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name()); err != nil {
		t.Fatal("schema 7 checkpoint failed verification", err)
	}
	var revision int
	var retained []byte
	var result, version string
	if err = current.DB.QueryRow("SELECT revision FROM tasks WHERE id='task_retained'").Scan(&revision); err != nil || revision != 9 {
		t.Fatal(revision, err)
	}
	if err = current.DB.QueryRow("SELECT value_cipher FROM task_env").Scan(&retained); err != nil || !bytes.Equal(retained, cipher) {
		t.Fatal("upgrade changed ciphertext", err)
	}
	if _, err = current.OpenSecret("task_env", "task_retained", "TOKEN", retained); err != nil {
		t.Fatal(err)
	}
	if err = current.DB.QueryRow("SELECT result_json,version FROM operations WHERE id='op_retained'").Scan(&result, &version); err != nil || result != `{"retained":true}` || version != digest {
		t.Fatal(result, version, err)
	}
	id := strings.Repeat("c", 32)
	execTest(t, current.DB, "INSERT INTO operation_confirmations(id,principal,intent_hash,expires_at,created_at) VALUES(?,'admin',?,120,0)", id, digest)
	for _, query := range []string{"UPDATE operation_confirmations SET expires_at=121", "UPDATE operation_confirmations SET principal='other'", "UPDATE operation_confirmations SET operation_id='missing'"} {
		if _, err = current.DB.Exec(query); err == nil {
			t.Fatal(query)
		}
	}
	execTest(t, current.DB, "UPDATE operation_confirmations SET operation_id='op_retained' WHERE id=?", id)
	for _, query := range []string{"DELETE FROM operation_confirmations", "UPDATE operation_confirmations SET operation_id=NULL", "UPDATE operation_confirmations SET operation_id='op_retained'"} {
		if _, err = current.DB.Exec(query); err == nil {
			t.Fatal("consumed evidence mutable", query)
		}
	}
	for _, args := range [][]any{{"invalid", digest, 120, 0}, {strings.Repeat("d", 32), "bad", 120, 0}, {strings.Repeat("e", 32), digest, 121, 0}} {
		if _, err = current.DB.Exec("INSERT INTO operation_confirmations(id,principal,intent_hash,expires_at,created_at) VALUES(?,'admin',?,?,?)", args...); err == nil {
			t.Fatal("invalid confirmation row accepted", args)
		}
	}
}
