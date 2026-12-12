package store

import (
	"bytes"
	"strings"
	"testing"
)

func TestSchemaTwelvePreservesRunsAndAddsImmutableOwnership(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 11)
	at := "2026-12-12T00:00:00Z"
	version := strings.Repeat("a", 64)
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task','Retained','printf retained',?,?)", at, at)
	execTest(t, old.DB, `INSERT INTO runs(id,task_id,task_name,command,source,status,return_code,slot_released,created_at) VALUES('run','task','Original','printf original','manual','failed',7,1,?)`, at)
	cipher, err := old.SealSecret("task_env", "task", "TOKEN", []byte("retained private value"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task','TOKEN',?)", cipher)
	old.Close()
	s := openTest(t, root)
	var name, command, status string
	var code, slot int
	if err := s.DB.QueryRow("SELECT task_name,command,status,return_code,slot_released FROM runs WHERE id='run'").Scan(&name, &command, &status, &code, &slot); err != nil || name != "Original" || command != "printf original" || status != "failed" || code != 7 || slot != 1 {
		t.Fatal("migration changed run evidence", err)
	}
	var got []byte
	if err := s.DB.QueryRow("SELECT value_cipher FROM task_env").Scan(&got); err != nil || !bytes.Equal(got, cipher) {
		t.Fatal("migration changed secrets", err)
	}
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM run_submissions").Scan(&count); err != nil || count != 0 {
		t.Fatal("migration guessed old ownership", err)
	}
	execTest(t, s.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.run','run','run',?,'failed','{}',?,?,?)`, strings.Repeat("b", 32), version, version, at, at)
	execTest(t, s.DB, "INSERT INTO run_submissions VALUES('admin','operation','run')")
	for _, query := range []string{
		"UPDATE run_submissions SET principal='other'", "DELETE FROM run_submissions", "DELETE FROM runs WHERE id='run'",
		"UPDATE runs SET command='changed' WHERE id='run'", "UPDATE runs SET task_name='changed' WHERE id='run'", "UPDATE runs SET source='cron' WHERE id='run'",
		"INSERT INTO run_submissions VALUES('other','operation','run')",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("run submission identity mutable", query)
		}
	}
	execTest(t, s.DB, "DELETE FROM tasks WHERE id='task'")
	if err := s.DB.QueryRow("SELECT count(*) FROM runs WHERE task_id IS NULL AND task_name='Original'").Scan(&count); err != nil || count != 1 {
		t.Fatal("deleted task lost run snapshot", err)
	}
}
