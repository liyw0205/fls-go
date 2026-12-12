package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/schema"
)

func TestSchemaSeventeenPreservesCollectionsTasksAndOriginalReceipts(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 16)
	at, version := "2026-12-12T00:00:00.123456789Z", strings.Repeat("a", 64)
	execTest(t, old.DB, `INSERT INTO collections(id,name,remark,revision,created_at,updated_at) VALUES('legacy','Original','remark',7,?,?)`, at, at)
	execTest(t, old.DB, `INSERT INTO tasks(id,name,command,collection_id,revision,created_at,updated_at) VALUES('task','Original','echo original','legacy',5,?,?)`, at, at)
	cipher, err := old.SealSecret("task_env", "task", "TOKEN", []byte("synthetic secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task','TOKEN',?)", cipher)
	result := `{"original":true,"collection_id":"legacy"}`
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.update','task','task',?,'succeeded',?,?,?,?)`, strings.Repeat("b", 32), version, result, version, at, at)
	old.Close()
	s := openTest(t, root)
	var name, remark, created, updated, collection, command string
	var revision int
	if err := s.DB.QueryRow("SELECT name,remark,revision,created_at,updated_at FROM collections WHERE id='legacy'").Scan(&name, &remark, &revision, &created, &updated); err != nil || name != "Original" || remark != "remark" || revision != 7 || created != at || updated != at {
		t.Fatal("migration rewrote collection metadata", name, remark, revision, created, updated, err)
	}
	if err := s.DB.QueryRow("SELECT command,collection_id,revision FROM tasks WHERE id='task'").Scan(&command, &collection, &revision); err != nil || command != "echo original" || collection != "legacy" || revision != 5 {
		t.Fatal("migration rewrote task ownership", command, collection, revision, err)
	}
	var gotResult, gotVersion string
	if err := s.DB.QueryRow("SELECT result_json,version FROM operations WHERE id='operation'").Scan(&gotResult, &gotVersion); err != nil || gotResult != result || gotVersion != version {
		t.Fatal("migration rewrote receipt", err)
	}
	var gotCipher []byte
	if err := s.DB.QueryRow("SELECT value_cipher FROM task_env").Scan(&gotCipher); err != nil || !bytes.Equal(gotCipher, cipher) {
		t.Fatal("migration rewrote encrypted environment", err)
	}
	plain, err := s.OpenSecret("task_env", "task", "TOKEN", gotCipher)
	if err != nil || string(plain) != "synthetic secret" {
		t.Fatal("migration changed instance key", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "data", "migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("collection migration checkpoint missing", err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 16 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("collection checkpoint verification failed", checkpoint, err)
	}
}

func TestCollectionRevisionTracksAllMembershipWritersAndRollback(t *testing.T) {
	s := openTest(t, t.TempDir())
	at := "2026-12-12T00:00:00Z"
	for _, id := range []string{"first", "second"} {
		execTest(t, s.DB, `INSERT INTO collections(id,name,created_at,updated_at) VALUES(?,?,?,?)`, id, id, at, at)
	}
	check := func(first, second int) {
		t.Helper()
		var a, b int
		if err := s.DB.QueryRow("SELECT revision FROM collections WHERE id='first'").Scan(&a); err != nil {
			t.Fatal(err)
		}
		if err := s.DB.QueryRow("SELECT revision FROM collections WHERE id='second'").Scan(&b); err != nil || a != first || b != second {
			t.Fatal("collection revisions did not track membership", a, b, first, second, err)
		}
	}
	execTest(t, s.DB, `INSERT INTO tasks(id,name,command,collection_id,created_at,updated_at) VALUES('member','Member','echo','first',?,?)`, at, at)
	check(2, 1)
	execTest(t, s.DB, `UPDATE tasks SET name='Renamed',collection_id='first' WHERE id='member'`)
	check(2, 1)
	execTest(t, s.DB, `UPDATE tasks SET collection_id='second' WHERE id='member'`)
	check(3, 2)
	var taskRevision int
	if err := s.DB.QueryRow("SELECT revision FROM tasks").Scan(&taskRevision); err != nil || taskRevision != 2 {
		t.Fatal("membership double-incremented task revision", taskRevision, err)
	}
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE tasks SET collection_id=NULL"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	check(3, 2)
	execTest(t, s.DB, `DELETE FROM tasks WHERE id='member'`)
	check(3, 3)
	var updated string
	if err := s.DB.QueryRow("SELECT updated_at FROM collections WHERE id='second'").Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, updated); err != nil {
		t.Fatal("trigger wrote invalid UTC timestamp", updated, err)
	}
	for _, table := range []string{"operations", "runs", "jobs"} {
		var count int
		if err := s.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("membership trigger created unrelated business state", table, count, err)
		}
	}
}
