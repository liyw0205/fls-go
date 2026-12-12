package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/schema"
)

func TestSchemaFifteenPreservesEvidenceAndConstrainsRetryLinks(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 14)
	at := "2026-12-12T00:00:00Z"
	version := strings.Repeat("a", 64)
	result := `{"run_id":"run","original":true}`
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task','Original','echo original',?,?)", at, at)
	execTest(t, old.DB, "INSERT INTO runs(id,task_id,task_name,command,source,status,delay_seconds,timeout_seconds,created_at) VALUES('run','task','Original','echo original','manual','delaying',7,1800,?)", at)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.run','run','run',?,'accepted',?,?,?,?)`, strings.Repeat("b", 32), version, result, version, at, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('operation',1,'admission','accepted','{}',?)", at)
	execTest(t, old.DB, "INSERT INTO run_submissions VALUES('admin','operation','run')")
	old.Close()
	s := openTest(t, root)
	var interval sql.NullInt64
	var parent, child sql.NullString
	var delay int
	if err := s.DB.QueryRow("SELECT retry_interval_seconds,retry_of,retry_run_id,delay_seconds FROM runs WHERE id='run'").Scan(&interval, &parent, &child, &delay); err != nil || interval.Valid || parent.Valid || child.Valid || delay != 7 {
		t.Fatal("migration invented retry evidence", interval, parent, child, delay, err)
	}
	var gotResult, gotVersion string
	if err := s.DB.QueryRow("SELECT result_json,version FROM operations WHERE id='operation'").Scan(&gotResult, &gotVersion); err != nil || gotResult != result || gotVersion != version {
		t.Fatal("migration rewrote original receipt", err)
	}
	for _, query := range []string{
		"UPDATE runs SET retry_interval_seconds=5 WHERE id='run'",
		"UPDATE runs SET retry_of='run' WHERE id='run'",
		"UPDATE runs SET retry_run_id='run' WHERE id='run'",
		"INSERT INTO runs(id,task_name,command,source,status,retry_interval_seconds,created_at) VALUES('bad','Bad','echo','retry','retry_wait',4,'2026-12-12T00:00:00Z')",
		"INSERT INTO runs(id,task_name,command,source,status,retry_interval_seconds,created_at) VALUES('bad','Bad','echo','retry','retry_wait',3601,'2026-12-12T00:00:00Z')",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("retry snapshot/link constraint was not enforced", query)
		}
	}
	execTest(t, s.DB, "INSERT INTO runs(id,task_name,command,source,status,retry_of,retry_attempt,max_retries,retry_interval_seconds,created_at) VALUES('child','Original','echo original','retry','retry_wait','run',1,1,5,?)", at)
	execTest(t, s.DB, "UPDATE runs SET retry_run_id='child' WHERE id='run'")
	for _, query := range []string{
		"UPDATE runs SET retry_run_id=NULL WHERE id='run'",
		"INSERT INTO runs(id,task_name,command,source,status,retry_of,created_at) VALUES('duplicate','Bad','echo','retry','retry_wait','run','2026-12-12T00:00:00Z')",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("original retry relation was replaced", query)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "data", "migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("retry migration lost checkpoint", entries, err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 14 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("retry migration checkpoint failed verification", checkpoint, err)
	}
}
