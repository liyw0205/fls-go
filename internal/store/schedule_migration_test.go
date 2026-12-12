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

func TestSchemaSixteenPreservesHistoricalRunsWithoutInventingSchedules(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 15)
	at, version := "2026-12-12T00:00:00Z", strings.Repeat("a", 64)
	result := `{"original":true}`
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task','Original','echo original',?,?)", at, at)
	execTest(t, old.DB, "INSERT INTO runs(id,task_id,task_name,command,source,status,retry_interval_seconds,created_at) VALUES('run','task','Original','echo original','manual','starting',5,?)", at)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('operation','admin',?,'tasks.run','run','run',?,'accepted',?,?,?,?)`, strings.Repeat("b", 32), version, result, version, at, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('operation',1,'admission','accepted','{}',?)", at)
	execTest(t, old.DB, "INSERT INTO run_submissions VALUES('admin','operation','run')")
	old.Close()
	s := openTest(t, root)
	var scheduled, virtual sql.NullString
	var interval int
	if err := s.DB.QueryRow("SELECT scheduled_at,scheduled_virtual_at,retry_interval_seconds FROM runs WHERE id='run'").Scan(&scheduled, &virtual, &interval); err != nil || scheduled.Valid || virtual.Valid || interval != 5 {
		t.Fatal("invented schedule evidence", scheduled, virtual, interval, err)
	}
	var got, gotVersion string
	if err := s.DB.QueryRow("SELECT result_json,version FROM operations WHERE id='operation'").Scan(&got, &gotVersion); err != nil || got != result || gotVersion != version {
		t.Fatal("rewrote original receipt", err)
	}
	for _, query := range []string{"UPDATE runs SET scheduled_at='2026-12-12T00:00:00Z' WHERE id='run'", "UPDATE runs SET scheduled_virtual_at='2026-12-12T08:00:00+08:00' WHERE id='run'", "INSERT INTO run_schedules VALUES('task','2026-12-12T00:00:00Z','run')"} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("schedule constraint missing", query)
		}
	}
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM run_schedules").Scan(&count); err != nil || count != 0 {
		t.Fatal("historical firing guessed", count, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "data", "migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("checkpoint missing", entries, err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 15 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("checkpoint verification", checkpoint, err)
	}
}
