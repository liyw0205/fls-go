package store

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/schema"
)

func TestSchemaThirteenPreservesEvidenceWithoutInventingTimeoutSnapshots(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 12)
	at := "2026-12-12T00:00:00Z"
	version := strings.Repeat("a", 64)
	result := `{"run_id":"run","original":true}`
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task','Original','echo original',?,?)", at, at)
	execTest(t, old.DB, "INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES('run','task','Original','echo original','manual','queued',?)", at)
	execTest(t, old.DB, "INSERT INTO runs(id,task_name,command,source,status,stop_requested,created_at) VALUES('historical','Historical','echo historical','manual','unknown',1,?)", at)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.run','run','run',?,'accepted',?,?,?,?)`, strings.Repeat("b", 32), version, result, version, at, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('operation',1,'admission','accepted','{}',?)", at)
	execTest(t, old.DB, "INSERT INTO run_submissions VALUES('admin','operation','run')")
	execTest(t, old.DB, "UPDATE settings SET revision=7,value_json=?", `{"task_timeout_seconds":7,"retain":true}`)
	cipher, err := old.SealSecret("task_env", "task", "TOKEN", []byte("retained synthetic secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task','TOKEN',?)", cipher)
	old.Close()
	s := openTest(t, root)
	for _, id := range []string{"run", "historical"} {
		var timeout sql.NullInt64
		var reason, status string
		var stop bool
		if err := s.DB.QueryRow("SELECT timeout_seconds,stop_reason,status,stop_requested FROM runs WHERE id=?", id).Scan(&timeout, &reason, &status, &stop); err != nil || timeout.Valid || reason != "" || id == "run" && (status != "queued" || stop) || id == "historical" && (status != "unknown" || !stop) {
			t.Fatal("migration invented timeout or stop evidence", id, timeout, reason, status, stop, err)
		}
	}
	var gotResult, gotVersion, state, principal, runID string
	if err := s.DB.QueryRow("SELECT result_json,version,state FROM operations WHERE id='operation'").Scan(&gotResult, &gotVersion, &state); err != nil || gotResult != result || gotVersion != version || state != "accepted" {
		t.Fatal("migration rewrote original receipt", err)
	}
	if err := s.DB.QueryRow("SELECT principal,run_id FROM run_submissions WHERE operation_id='operation'").Scan(&principal, &runID); err != nil || principal != "admin" || runID != "run" {
		t.Fatal("migration changed original ownership", err)
	}
	var got []byte
	if err := s.DB.QueryRow("SELECT value_cipher FROM task_env").Scan(&got); err != nil || !bytes.Equal(got, cipher) {
		t.Fatal("migration changed secret ciphertext", err)
	}
	var revision int
	var settings string
	if err := s.DB.QueryRow("SELECT revision,value_json FROM settings").Scan(&revision, &settings); err != nil || revision != 7 || settings != `{"task_timeout_seconds":7,"retain":true}` {
		t.Fatal("migration changed saved settings", err)
	}
	for _, query := range []string{
		"UPDATE runs SET timeout_seconds=1 WHERE id='run'",
		"UPDATE runs SET timeout_seconds=-1 WHERE id='historical'",
		"UPDATE runs SET timeout_seconds=9223372037 WHERE id='historical'",
		"UPDATE runs SET stop_reason='unverified' WHERE id='historical'",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("timeout snapshot or reason constraint missing", query)
		}
	}
	execTest(t, s.DB, "UPDATE runs SET timeout_seconds=NULL WHERE id='run'")
	entries, err := os.ReadDir(filepath.Join(root, "data", "migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("timeout migration did not retain a checkpoint", entries, err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 12 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("timeout migration checkpoint was not verified", checkpoint, err)
	}
}
