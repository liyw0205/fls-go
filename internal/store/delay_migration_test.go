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

func TestSchemaFourteenPreservesRunsWithoutInventingDelay(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 13)
	at := "2026-12-12T00:00:00Z"
	version := strings.Repeat("a", 64)
	result := `{"run_id":"run","original":true}`
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task','Original','echo original',?,?)", at, at)
	execTest(t, old.DB, "INSERT INTO runs(id,task_id,task_name,command,source,status,timeout_seconds,stop_reason,created_at) VALUES('run','task','Original','echo original','manual','delaying',7,'stop_requested',?)", at)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.run','run','run',?,'accepted',?,?,?,?)`, strings.Repeat("b", 32), version, result, version, at, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('operation',1,'admission','accepted','{}',?)", at)
	execTest(t, old.DB, "INSERT INTO run_submissions VALUES('admin','operation','run')")
	old.Close()
	s := openTest(t, root)
	var delay sql.NullInt64
	var timeout int
	var reason, status string
	if err := s.DB.QueryRow("SELECT delay_seconds,timeout_seconds,stop_reason,status FROM runs WHERE id='run'").Scan(&delay, &timeout, &reason, &status); err != nil || delay.Valid || timeout != 7 || reason != "stop_requested" || status != "delaying" {
		t.Fatal("migration changed original execution evidence", delay, timeout, reason, status, err)
	}
	var gotResult, gotVersion string
	if err := s.DB.QueryRow("SELECT result_json,version FROM operations WHERE id='operation'").Scan(&gotResult, &gotVersion); err != nil || gotResult != result || gotVersion != version {
		t.Fatal("migration rewrote original operation result", err)
	}
	for _, query := range []string{
		"UPDATE runs SET delay_seconds=1 WHERE id='run'",
		"INSERT INTO runs(id,task_name,command,source,status,delay_seconds,created_at) VALUES('bad','Bad','echo','manual','starting',-1,'2026-12-12T00:00:00Z')",
		"INSERT INTO runs(id,task_name,command,source,status,delay_seconds,created_at) VALUES('bad','Bad','echo','manual','starting',121,'2026-12-12T00:00:00Z')",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("delay constraint or immutability was not enforced", query)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "data", "migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("delay migration lost checkpoint", entries, err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 13 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("delay migration checkpoint failed verification", checkpoint, err)
	}
}
