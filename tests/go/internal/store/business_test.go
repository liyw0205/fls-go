package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/schema"
)

const testTime = "2026-12-09T00:00:00.000000000Z"

func taskTest(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	execTest(t, db, "INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES(?,?,?,?,?)", id, "Task "+id, "task scripts/example.py", testTime, testTime)
}

func operationTest(t *testing.T, db *sql.DB, id, principal, key string) {
	t.Helper()
	execTest(t, db, "INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,version,created_at,updated_at) VALUES(?,?,?,'test','task','task',?,'prepared',?,?,?)", id, principal, key, strings.Repeat("a", 64), strings.Repeat("b", 64), testTime, testTime)
}

func TestBusinessTablesAndForeignKeys(t *testing.T) {
	s := openTest(t, t.TempDir())
	names := []string{"schema_migrations", "settings", "encryption_metadata", "collections", "proxies", "notification_channels", "notification_defaults", "online_sources", "online_scripts", "tasks", "task_env", "environment", "logs", "runs", "legacy_log_files", "legacy_run_logs", "operations", "operation_events", "jobs", "deliveries", "proxy_checks", "backups", "preflights", "restores", "maintenance_records", "migration_runs", "legacy_records", "onboarding_state"}
	for _, name := range names {
		var strict int
		if err := s.DB.QueryRow("SELECT strict FROM pragma_table_list WHERE name=?", name).Scan(&strict); err != nil || strict != 1 {
			t.Fatalf("missing STRICT table %s: %d %v", name, strict, err)
		}
	}
	rows, err := s.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatal("invalid foreign keys", rows.Err())
	}
}

func TestVersionOneUpgradePreservesSettings(t *testing.T) {
	root := t.TempDir()
	path, err := databasePath(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(context.Background(), db, migrations()[:1]); err != nil {
		t.Fatal(err)
	}
	execTest(t, db, "UPDATE settings SET revision=7,value_json=?", `{"persisted":true}`)
	db.Close()
	s := openTest(t, root)
	var value string
	var revision, version, count int
	if err := s.DB.QueryRow("SELECT revision,value_json FROM settings").Scan(&revision, &value); err != nil || revision != 7 || value != `{"persisted":true}` {
		t.Fatalf("lost settings: %d %q %v", revision, value, err)
	}
	s.DB.QueryRow("PRAGMA user_version").Scan(&version)
	s.DB.QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count)
	if version != schema.Current().Max || count != schema.Current().Max {
		t.Fatalf("not upgraded: %d %d", version, count)
	}
	taskTest(t, s.DB, "preserved-task")
	s.Close()
	s = openTest(t, root)
	if err := s.DB.QueryRow("SELECT name FROM tasks WHERE id='preserved-task'").Scan(&value); err != nil || value != "Task preserved-task" {
		t.Fatalf("lost task on restart: %q %v", value, err)
	}
}

func TestTaskConstraintsAndStableOnlineKeys(t *testing.T) {
	s := openTest(t, t.TempDir())
	taskTest(t, s.DB, "one")
	taskTest(t, s.DB, "two")
	for _, change := range []string{
		"name=''", "name='" + strings.Repeat("a", 201) + "'", "command=''", "command=char(0)", "remark='" + strings.Repeat("a", 2001) + "'",
		"enabled=2", "pinned=-1", "revision=0", "run_count=-1", "collection_id='missing'", "proxy_id='missing'",
		"notify_json='{}'", "notify_json='[]'", `notify_json='{"mode":"none","ids":["missing"]}'`,
		"delay_json='{}'", `delay_json='{"mode":"custom","seconds":121}'`, `delay_json='{"mode":"custom","seconds":"1"}'`,
		"retry_json='{}'", `retry_json='{"attempts":6,"interval_seconds":60}'`, `retry_json='{"attempts":1,"interval_seconds":4}'`,
		"online_task_key='key'", "online_script_id='missing',online_task_key='key'",
	} {
		t.Run(change, func(t *testing.T) {
			if _, err := s.DB.Exec("UPDATE tasks SET " + change + " WHERE id='one'"); err == nil {
				t.Fatal("accepted invalid task", change)
			}
		})
	}
	execTest(t, s.DB, "INSERT INTO online_sources(id,url,version,created_at,updated_at) VALUES('source','https://example.invalid/catalog',?,?,?)", strings.Repeat("c", 64), testTime, testTime)
	execTest(t, s.DB, "INSERT INTO online_scripts(id,source_id,version,created_at,updated_at) VALUES('script','source',?,?,?)", strings.Repeat("d", 64), testTime, testTime)
	execTest(t, s.DB, "UPDATE tasks SET online_script_id='script',online_task_key='key' WHERE id='one'")
	if _, err := s.DB.Exec("UPDATE tasks SET online_script_id='script',online_task_key='key' WHERE id='two'"); err == nil {
		t.Fatal("duplicate online import key")
	}
}

func TestDeletionUnbindsCollectionsAndPreservesRunSnapshot(t *testing.T) {
	s := openTest(t, t.TempDir())
	execTest(t, s.DB, "INSERT INTO collections(id,name,created_at,updated_at) VALUES('collection','Collection',?,?)", testTime, testTime)
	execTest(t, s.DB, "INSERT INTO proxies(id,name,type,host,port,created_at,updated_at) VALUES('proxy','Proxy','http','127.0.0.1',8080,?,?)", testTime, testTime)
	taskTest(t, s.DB, "task")
	execTest(t, s.DB, "UPDATE tasks SET collection_id='collection',proxy_id='proxy' WHERE id='task'")
	execTest(t, s.DB, "DELETE FROM collections WHERE id='collection'")
	var collection sql.NullString
	if err := s.DB.QueryRow("SELECT collection_id FROM tasks").Scan(&collection); err != nil || collection.Valid {
		t.Fatal("collection did not unbind", err)
	}
	if _, err := s.DB.Exec("DELETE FROM proxies WHERE id='proxy'"); err == nil {
		t.Fatal("deleted referenced proxy")
	}
	execTest(t, s.DB, "UPDATE tasks SET proxy_id=NULL")
	execTest(t, s.DB, "DELETE FROM proxies WHERE id='proxy'")
	execTest(t, s.DB, "INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES('run','task','Snapshot','original command','manual','running',?)", testTime)
	if _, err := s.DB.Exec("DELETE FROM tasks WHERE id='task'"); err == nil {
		t.Fatal("deleted occupied task")
	}
	if _, err := s.DB.Exec("INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES('other','task','Snapshot','original command','manual','queued',?)", testTime); err == nil {
		t.Fatal("duplicate execution occupancy")
	}
	execTest(t, s.DB, "UPDATE runs SET status='unknown'")
	if _, err := s.DB.Exec("DELETE FROM tasks WHERE id='task'"); err == nil {
		t.Fatal("unknown run released occupancy")
	}
	execTest(t, s.DB, "UPDATE runs SET slot_released=1")
	execTest(t, s.DB, "DELETE FROM tasks WHERE id='task'")
	var task sql.NullString
	var name, command string
	if err := s.DB.QueryRow("SELECT task_id,task_name,command FROM runs").Scan(&task, &name, &command); err != nil || task.Valid || name != "Snapshot" || command != "original command" {
		t.Fatal("deleted or changed run snapshot", err)
	}
}

func TestOperationIdentityAndAppendOnlyEvents(t *testing.T) {
	s := openTest(t, t.TempDir())
	key := strings.Repeat("1", 32)
	operationTest(t, s.DB, "one", "principal", key)
	operationTest(t, s.DB, "other-principal", "other", key)
	if _, err := s.DB.Exec("INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at) SELECT 'duplicate',principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at FROM operations WHERE id='one'"); err == nil {
		t.Fatal("duplicate principal/request key")
	}
	execTest(t, s.DB, "INSERT INTO operation_events(operation_id,seq,phase,state,created_at) VALUES('one',1,'prepare','prepared',?)", testTime)
	for _, query := range []string{
		"UPDATE operation_events SET state='failed'", "DELETE FROM operation_events",
		"INSERT INTO operation_events(operation_id,seq,phase,state,created_at) VALUES('one',3,'skip','running','" + testTime + "')",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("changed original events", query)
		}
	}
	execTest(t, s.DB, "INSERT INTO operation_events(operation_id,seq,phase,state,created_at) VALUES('one',2,'run','running',?)", testTime)
	execTest(t, s.DB, "DELETE FROM operations WHERE id='one'")
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM operation_events").Scan(&count); err != nil || count != 0 {
		t.Fatal("operation cleanup did not remove its events", err)
	}
}

func TestAllBusinessFamiliesRoundTripAndReferences(t *testing.T) {
	s := openTest(t, t.TempDir())
	version := strings.Repeat("e", 64)
	operationTest(t, s.DB, "operation", "owner", strings.Repeat("2", 32))
	execTest(t, s.DB, "INSERT INTO logs(id,relative_path,source,resource_type,created_at,updated_at) VALUES('log','jobs/example.log','job','job',?,?)", testTime, testTime)
	execTest(t, s.DB, "INSERT INTO jobs(id,kind,operation_id,resource_type,status,log_id,version,created_at,updated_at) VALUES('job','backup','operation','backup','running','log',?,?,?)", version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO notification_channels(id,name,channel,log_mode,created_at,updated_at) VALUES('channel','Webhook','webhook','trimmed',?,?)", testTime, testTime)
	execTest(t, s.DB, "INSERT INTO notification_defaults VALUES('channel')")
	execTest(t, s.DB, "INSERT INTO deliveries(id,channel_id,channel_snapshot_json,job_id,status,version,created_at,updated_at) VALUES('delivery','channel',?,'job','unknown',?,?,?)", `{"name":"retained"}`, version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO proxies(id,name,type,url,created_at,updated_at) VALUES('proxy','GitHub','github','https://example.invalid/',?,?)", testTime, testTime)
	execTest(t, s.DB, "INSERT INTO proxy_checks(id,proxy_id,proxy_snapshot_json,job_id,status,version,created_at,updated_at) VALUES('check','proxy',?,'job','unknown',?,?,?)", `{"name":"retained"}`, version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO backups(id,job_id,relative_path,sha256,size,items_json,software_version,schema_version,status,version,created_at,updated_at) VALUES('backup','job','backups/example.tar.gz',?,123,'[\"data\"]','0.1.0-dev.5',2,'succeeded',?,?,?)", version, version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO preflights(id,job_id,archive_sha256,target_identity,target_schema,items_json,size,status,expires_at,version,created_at,updated_at) VALUES('preflight','job',?,'instance',2,'[\"data\"]',123,'ready',?,?,?,?)", version, testTime, version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO restores(id,preflight_id,job_id,items_json,status,version,created_at,updated_at) VALUES('restore','preflight','job','[\"data\"]','unknown',?,?,?)", version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO maintenance_records(id,resource_type,resource_id,phase,journal_path,journal_sha256,version,created_at,updated_at) VALUES('maintenance','restore','restore','publishing','staging/restore/journal.json',?,?,?,?)", version, version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,phase,version,created_at,updated_at) VALUES('migration',?,2,'prepared',?,?,?)", version, version, testTime, testTime)
	execTest(t, s.DB, "INSERT INTO legacy_records(migration_id,source_type,source_id,source_json) VALUES('migration','old_job','source','{\"state\":\"unknown\"}')")
	for _, table := range []string{"logs", "jobs", "notification_channels", "notification_defaults", "deliveries", "proxies", "proxy_checks", "backups", "preflights", "restores", "maintenance_records", "migration_runs", "legacy_records"} {
		var count int
		if err := s.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("round trip %s: %d %v", table, count, err)
		}
	}
	for _, query := range []string{
		"DELETE FROM operations WHERE id='operation'", "DELETE FROM jobs WHERE id='job'", "DELETE FROM preflights WHERE id='preflight'", "DELETE FROM migration_runs WHERE id='migration'",
		"INSERT INTO restores(id,preflight_id,items_json,status,version,created_at,updated_at) SELECT 'again',preflight_id,items_json,status,version,created_at,updated_at FROM restores",
		"INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,phase,version,created_at,updated_at) SELECT 'again',source_manifest_sha256,target_schema,phase,version,created_at,updated_at FROM migration_runs",
		"UPDATE jobs SET result_json='[]'", "UPDATE preflights SET expanded_bytes=2147483649", "UPDATE preflights SET entries=10001", "UPDATE maintenance_records SET journal_path='../outside'",
	} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("accepted invalid relation or value", query)
		}
	}
	execTest(t, s.DB, "DELETE FROM notification_channels WHERE id='channel'")
	execTest(t, s.DB, "DELETE FROM proxies WHERE id='proxy'")
	var reference sql.NullString
	var snapshot string
	for _, query := range []string{"SELECT channel_id,channel_snapshot_json FROM deliveries", "SELECT proxy_id,proxy_snapshot_json FROM proxy_checks"} {
		if err := s.DB.QueryRow(query).Scan(&reference, &snapshot); err != nil || reference.Valid || snapshot != `{"name":"retained"}` {
			t.Fatal("lost diagnostic snapshot", err)
		}
	}
}

func TestNotificationPolicyReferencesAndSafeLogPaths(t *testing.T) {
	s := openTest(t, t.TempDir())
	taskTest(t, s.DB, "task")
	execTest(t, s.DB, "INSERT INTO notification_channels(id,name,channel,created_at,updated_at) VALUES('channel','Webhook','webhook',?,?)", testTime, testTime)
	execTest(t, s.DB, "UPDATE tasks SET notify_json=?", `{"mode":"custom","ids":["channel"]}`)
	if _, err := s.DB.Exec("DELETE FROM notification_channels WHERE id='channel'"); err == nil {
		t.Fatal("deleted a channel referenced in task policy")
	}
	if _, err := s.DB.Exec("UPDATE notification_channels SET id='renamed' WHERE id='channel'"); err == nil {
		t.Fatal("renamed a channel referenced in task policy")
	}
	for _, value := range []string{`{"mode":"custom","ids":["channel","channel"]}`, `{"mode":"custom","ids":[1]}`, `{"mode":"custom","ids":[]}`, `{"mode":"default"}`} {
		if _, err := s.DB.Exec("UPDATE tasks SET notify_json=?", value); err == nil {
			t.Fatal("accepted notification policy", value)
		}
	}
	for _, path := range []string{"", "/outside", "../outside", "logs/../outside", "C:/outside", "logs\\outside", "logs\x00outside", "logs/./outside", "logs//outside"} {
		if _, err := s.DB.Exec("INSERT INTO logs(id,relative_path,source,resource_type,created_at,updated_at) VALUES('bad',?,'test','test',?,?)", path, testTime, testTime); err == nil {
			t.Fatal("accepted unsafe indexed path", path)
		}
	}
}

func TestStableHistoryUsesOrderedIndexes(t *testing.T) {
	s := openTest(t, t.TempDir())
	taskTest(t, s.DB, "task")
	for _, id := range []string{"a", "b", "c"} {
		execTest(t, s.DB, "INSERT INTO runs(id,task_id,task_name,command,source,status,slot_released,created_at) VALUES(?,'task','Snapshot','command','manual','success',1,?)", id, testTime)
	}
	for _, filter := range []string{"", " WHERE task_id='task'", " WHERE status='success'"} {
		query := "SELECT id FROM runs" + filter + " ORDER BY created_at DESC,id DESC LIMIT 2"
		rows, err := s.DB.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if strings.Join(ids, ",") != "c,b" {
			t.Fatal("unstable history ordering", ids)
		}
		var a, b, c int
		var detail string
		if err := s.DB.QueryRow("EXPLAIN QUERY PLAN "+query).Scan(&a, &b, &c, &detail); err != nil || !strings.Contains(detail, "INDEX runs_") {
			t.Fatal("history query does not use ordered index", detail, err)
		}
	}
}

func TestBusinessMigrationFailureKeepsVersionOne(t *testing.T) {
	root := t.TempDir()
	path, err := databasePath(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(context.Background(), db, migrations()[:1]); err != nil {
		t.Fatal(err)
	}
	execTest(t, db, "CREATE TABLE tasks(id INTEGER)")
	if err := migrate(context.Background(), db, migrations()); err == nil {
		t.Fatal("adopted colliding business table")
	}
	var version, count int
	db.QueryRow("PRAGMA user_version").Scan(&version)
	db.QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count)
	if version != 1 || count != 1 {
		t.Fatalf("partial migration: %d %d", version, count)
	}
	db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='collections'").Scan(&count)
	if count != 0 {
		t.Fatal("partially committed business tables")
	}
}
