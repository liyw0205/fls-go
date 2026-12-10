package store

import (
	"bytes"
	"strings"
	"testing"
)

func TestSchemaSixJobUpgradePreservesEvidenceAndSecrets(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 6)
	version := strings.Repeat("a", 64)
	key := strings.Repeat("b", 32)
	at := "2026-12-10T00:00:00Z"
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) VALUES('op_old','admin',?,'tasks.bulk','task_batch','job_old',?,'running','{"job_id":"job_old"}',?,?,?)`, key, version, version, at, at)
	execTest(t, old.DB, "INSERT INTO operation_requests VALUES('admin',?,'op_old',1,?)", key, at)
	execTest(t, old.DB, "INSERT INTO operation_events VALUES('op_old',1,'execute','running','{}',?)", at)
	execTest(t, old.DB, `INSERT INTO jobs(id,kind,operation_id,resource_type,status,progress_json,result_json,version,created_at,updated_at) VALUES('job_old','tasks.bulk','op_old','task_batch','running','{"processed":3}','{"retained":true}',?,?,?)`, version, at, at)
	execTest(t, old.DB, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task_old','Retained','true',?,?)", at, at)
	cipher, err := old.SealSecret("task_env", "task_old", "TOKEN", []byte("synthetic-private-value"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO task_env VALUES('task_old','TOKEN',?)", cipher)
	old.Close()
	s := openTest(t, root)
	var principal, operation, status, progress, result, input, gotVersion, code, message, created, updated string
	if err = s.DB.QueryRow("SELECT principal,operation_id,status,progress_json,result_json,input_json,version,code,message,created_at,updated_at FROM jobs WHERE id='job_old'").Scan(&principal, &operation, &status, &progress, &result, &input, &gotVersion, &code, &message, &created, &updated); err != nil || principal != "admin" || operation != "op_old" || status != "running" || progress != `{"processed":3}` || result != `{"retained":true}` || input != `{}` || gotVersion != version || code != "" || message != "" || created != at || updated != at {
		t.Fatal("upgrade changed job evidence", err)
	}
	var count int
	if err = s.DB.QueryRow("SELECT count(*) FROM job_submissions WHERE principal='admin' AND operation_id='op_old' AND job_id='job_old'").Scan(&count); err != nil || count != 1 {
		t.Fatal("mapping not backfilled", count, err)
	}
	var retained []byte
	if err = s.DB.QueryRow("SELECT value_cipher FROM task_env").Scan(&retained); err != nil || !bytes.Equal(retained, cipher) {
		t.Fatal("cipher changed", err)
	}
	plain, err := s.OpenSecret("task_env", "task_old", "TOKEN", retained)
	if err != nil || string(plain) != "synthetic-private-value" {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE job_submissions SET job_id='other'",
		"DELETE FROM job_submissions",
		"DELETE FROM jobs WHERE id='job_old'",
		"UPDATE jobs SET principal='other' WHERE id='job_old'",
		"UPDATE jobs SET operation_id=NULL WHERE id='job_old'",
		"UPDATE jobs SET input_json='{\"changed\":true}' WHERE id='job_old'",
		"UPDATE jobs SET kind='different' WHERE id='job_old'",
	} {
		if _, err = s.DB.Exec(query); err == nil {
			t.Fatal("submission identity mutable", query)
		}
	}
}
