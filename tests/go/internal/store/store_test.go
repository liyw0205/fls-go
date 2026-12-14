package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/schema"
)

func openTest(t *testing.T, root string) *Store {
	t.Helper()
	s, err := Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func execTest(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestCreateReopenAndURIPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "space # percent% question?")
	if runtime.GOOS == "windows" {
		root = filepath.Join(t.TempDir(), "space # percent%")
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var version, revision, count int
	var value, checksum string
	if err := s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schema.Current().Max {
		t.Fatalf("schema: %d %v", version, err)
	}
	if err := s.DB.QueryRow("SELECT checksum FROM schema_migrations WHERE version=1").Scan(&checksum); err != nil || checksum != migrations()[0].checksum {
		t.Fatalf("checksum: %q %v", checksum, err)
	}
	execTest(t, s.DB, "UPDATE settings SET revision=2, value_json=? WHERE singleton=1", `{"test":"persisted"}`)
	s.Close()
	s = openTest(t, root)
	if err := s.DB.QueryRow("SELECT revision, value_json FROM settings WHERE singleton=1").Scan(&revision, &value); err != nil || revision != 2 || value != `{"test":"persisted"}` {
		t.Fatalf("lost persisted settings: %d %s %v", revision, value, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count); err != nil || count != schema.Current().Max {
		t.Fatalf("reapplied migration: %d %v", count, err)
	}
	info, err := os.Stat(filepath.Join(root, "data", "panel.sqlite"))
	if err != nil || !private(info) {
		t.Fatal("database permissions", err)
	}
}

func TestSchemaThirtyPreservesOnboardingEvidenceAndBotData(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 29)
	job := "job_" + strings.Repeat("a", 32)
	version := strings.Repeat("b", 64)
	binding := "binding_" + strings.Repeat("c", 32)
	execTest(t, old.DB, "UPDATE onboarding_state SET notification_state='configured',revision=9,notification_channel_id='original',notification_channel_revision=7,notification_job_id=?,notification_job_version=?", job, version)
	cipher, err := old.SealSecret("bots", "telegram", "token", []byte("123:abcdefghijklmnopqrst"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "UPDATE bots SET revision=5,epoch=3,cursor=12,token_cipher=? WHERE kind='telegram'", cipher)
	execTest(t, old.DB, "INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) VALUES(?,'telegram',3,'admin','7','10',?)", binding, testTime)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var status, botStatus, channel, originalJob, originalVersion string
	var revision, channelRevision, empty, botRevision, epoch, cursor int
	var actual []byte
	if err := s.DB.QueryRow("SELECT notification_state,bots_state,revision,notification_channel_id,notification_channel_revision,notification_job_id,notification_job_version,bot_kind IS NULL AND bot_revision IS NULL AND bot_binding_id IS NULL AND bot_test_id IS NULL AND bot_test_version IS NULL FROM onboarding_state").Scan(&status, &botStatus, &revision, &channel, &channelRevision, &originalJob, &originalVersion, &empty); err != nil || status != "configured" || botStatus != "pending" || revision != 9 || channel != "original" || channelRevision != 7 || originalJob != job || originalVersion != version || empty != 1 {
		t.Fatal("schema30 changed original onboarding", err)
	}
	if err := s.DB.QueryRow("SELECT revision,epoch,cursor,token_cipher FROM bots WHERE kind='telegram'").Scan(&botRevision, &epoch, &cursor, &actual); err != nil || botRevision != 5 || epoch != 3 || cursor != 12 || !bytes.Equal(actual, cipher) {
		t.Fatal("schema30 changed Bot data", err)
	}
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM bot_bindings WHERE id=?", binding).Scan(&count); err != nil || count != 1 {
		t.Fatal("schema30 lost binding", err)
	}
	for _, sql := range []string{"UPDATE onboarding_state SET bots_state='configured'", "UPDATE onboarding_state SET bot_kind='telegram'", "UPDATE onboarding_state SET bots_state='configured',bot_kind='invalid',bot_revision=2,bot_binding_id='invalid',bot_test_id='invalid',bot_test_version='invalid'"} {
		if _, err := s.DB.Exec(sql); err == nil {
			t.Fatal("partial or invalid Bot evidence accepted", sql)
		}
	}
	execTest(t, s.DB, "UPDATE onboarding_state SET bots_state='configured',bot_kind='telegram',bot_revision=5,bot_binding_id=?,bot_test_id=?,bot_test_version=?", binding, job, version)
	execTest(t, s.DB, "DELETE FROM bot_bindings WHERE id=?", binding)
	if err := s.DB.QueryRow("SELECT count(*) FROM onboarding_state WHERE bots_state='configured' AND bot_binding_id=? AND notification_channel_id='original'", binding).Scan(&count); err != nil || count != 1 {
		t.Fatal("revocation erased historical evidence", err)
	}
	rows, err := s.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatal("schema30 foreign keys", rows.Err())
	}
}

func TestSchemaThirtyTwoPreservesFileUpdateAndConstrainsCreatesAndDirectories(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 30)
	version := strings.Repeat("a", 64)
	key := strings.Repeat("b", 32)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,result_json,version,created_at,updated_at)
VALUES('original','admin',?,'scripts.update','file',?,'unknown','{}',?,?,?)`, key, version, version, testTime, testTime)
	execTest(t, old.DB, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,result_json,version,created_at,updated_at)
VALUES('directory','admin',?,'scripts.directory.create','directory',?,'unknown','{}',?,?,?)`, strings.Repeat("c", 32), version, version, testTime, testTime)
	execTest(t, old.DB, `INSERT INTO file_updates(operation_id,principal,path,temporary,expected_version,content_sha256,phase)
VALUES('original','admin','old.py',?,?,?,'reserved')`, "tmp_"+version, version, version)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM file_updates WHERE operation_id='original' AND path='old.py' AND phase='reserved'").Scan(&count); err != nil || count != 1 {
		t.Fatal("schema31 changed unresolved file updates", count, err)
	}
	execTest(t, s.DB, `INSERT INTO script_creates(operation_id,principal,path,content_sha256,size,phase)
VALUES('original','admin','new.py',?,0,'reserved')`, version)
	execTest(t, s.DB, `INSERT INTO script_directories(operation_id,principal,path,phase)
VALUES('directory','admin','new-directory','reserved')`)
	for _, query := range []string{"UPDATE script_directories SET phase='terminal'", "UPDATE script_directories SET outcome='invalid'", "DELETE FROM operations WHERE id='directory'"} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("invalid directory ledger accepted", query)
		}
	}
	for _, query := range []string{"UPDATE script_creates SET size=2097153", "UPDATE script_creates SET phase='terminal'", "UPDATE script_creates SET outcome='applied'", "DELETE FROM operations WHERE id='original'"} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatal("invalid creation ledger accepted", query)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO script_creates(operation_id,principal,path,content_sha256,size,phase) VALUES('missing','admin','missing.py',?,0,'reserved')`, version); err == nil {
		t.Fatal("creation without original operation accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, root)
	if err := s.DB.QueryRow("SELECT count(*) FROM script_creates WHERE operation_id='original' AND size=0 AND phase='reserved'").Scan(&count); err != nil || count != 1 {
		t.Fatal("creation intent lost on reopen", count, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM script_directories WHERE operation_id='directory' AND path='new-directory' AND phase='reserved'").Scan(&count); err != nil || count != 1 {
		t.Fatal("directory reservation lost on reopen", count, err)
	}
}

func TestSchemaTwentySevenPreservesTelegramSecretsCursorAndBindings(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 26)
	cipher, err := old.SealSecret("bots", "telegram", "token", []byte("123:abcdefghijklmnopqrst"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "UPDATE bots SET revision=7,epoch=3,cursor=12,token_cipher=?,config_json=? WHERE kind='telegram'", cipher, `{"api_base":"https://api.telegram.org","allowed_users":["7"],"allowed_chats":["10"]}`)
	execTest(t, old.DB, "INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) VALUES('old-binding','telegram',3,'admin','7','10',?)", testTime)
	execTest(t, old.DB, "INSERT INTO bot_binding_challenges VALUES('old-challenge','telegram',7,3,'admin','7','10',?,9999999999)", bytes.Repeat([]byte{1}, 32))
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var actual []byte
	var revision, epoch, cursor, count int
	if err := s.DB.QueryRow("SELECT revision,epoch,cursor,token_cipher FROM bots WHERE kind='telegram'").Scan(&revision, &epoch, &cursor, &actual); err != nil || revision != 7 || epoch != 3 || cursor != 12 || !bytes.Equal(actual, cipher) {
		t.Fatal("Telegram changed by QQ migration", err)
	}
	if plain, err := s.OpenSecret("bots", "telegram", "token", actual); err != nil || string(plain) != "123:abcdefghijklmnopqrst" {
		t.Fatal("Telegram key changed", err)
	}
	if err := s.DB.QueryRow("SELECT (SELECT count(*) FROM bot_bindings WHERE id='old-binding')+(SELECT count(*) FROM bot_binding_challenges WHERE id='old-challenge')").Scan(&count); err != nil || count != 2 {
		t.Fatal("bindings lost", count, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM bots WHERE kind='qq' AND enabled=0 AND token_cipher IS NULL").Scan(&count); err != nil || count != 1 {
		t.Fatal("QQ initial state", count, err)
	}
	rows, err := s.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatal("bot migration broke foreign keys", rows.Err())
	}
	entries, err := os.ReadDir(filepath.Join(root, "data/migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("QQ migration checkpoint", err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 26 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("QQ checkpoint", checkpoint, err)
	}
}

func TestSchemaTwentyEightPreservesQQBindingsSecretsAndDeduplication(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 27)
	cipher, err := old.SealSecret("bots", "qq", "token", []byte("qq-private-secret"))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "UPDATE bots SET revision=5,epoch=3,token_cipher=?,config_json=? WHERE kind='qq'", cipher, `{"app_id":"123456","sandbox":false,"allowed_users":["c2c:alice"],"allowed_chats":["c2c:alice"]}`)
	execTest(t, old.DB, "INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) VALUES('qq-binding','qq',3,'admin','c2c:alice','c2c:alice',?)", testTime)
	execTest(t, old.DB, "INSERT INTO bot_binding_challenges VALUES('qq-challenge','qq',5,3,'admin','c2c:alice','c2c:alice',?,9999999999)", bytes.Repeat([]byte{1}, 32))
	execTest(t, old.DB, "INSERT INTO bot_messages VALUES('qq',3,'original')")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var actual []byte
	var revision, epoch, count int
	if err := s.DB.QueryRow("SELECT revision,epoch,token_cipher FROM bots WHERE kind='qq'").Scan(&revision, &epoch, &actual); err != nil || revision != 5 || epoch != 3 || !bytes.Equal(actual, cipher) {
		t.Fatal("QQ changed during OneBot upgrade", err)
	}
	if plain, err := s.OpenSecret("bots", "qq", "token", actual); err != nil || string(plain) != "qq-private-secret" {
		t.Fatal("QQ cipher binding changed", err)
	}
	if err := s.DB.QueryRow("SELECT (SELECT count(*) FROM bot_bindings WHERE id='qq-binding')+(SELECT count(*) FROM bot_binding_challenges WHERE id='qq-challenge')+(SELECT count(*) FROM bot_messages WHERE kind='qq' AND epoch=3 AND message_id='original')").Scan(&count); err != nil || count != 3 {
		t.Fatal("QQ evidence lost", count, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM bots WHERE kind='onebot-v11' AND enabled=0 AND token_cipher IS NULL").Scan(&count); err != nil || count != 1 {
		t.Fatal("OneBot initial state", count, err)
	}
	rows, err := s.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatal("OneBot foreign keys", rows.Err())
	}
	entries, err := os.ReadDir(filepath.Join(root, "data/migration-checkpoints"))
	if err != nil || len(entries) != 1 {
		t.Fatal("OneBot checkpoint", err)
	}
	checkpoint, err := VerifyMigrationCheckpoint(context.Background(), root, entries[0].Name())
	if err != nil || checkpoint.FromSchema != 27 || checkpoint.ToSchema != schema.Current().Max {
		t.Fatal("OneBot checkpoint versions", checkpoint, err)
	}
}

func TestSchemaTwentyNinePreservesNotificationReferencesAndCiphertext(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 28)
	cipher, err := old.SealSecret("notification_channels", "ordinary", "secrets", []byte(`{"WEBHOOK_URL":"https://private.test"}`))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO auth_admin(singleton,credential_hash,revision,created_at) VALUES(1,?,1,1)", strings.Repeat("x", 80))
	for _, id := range []string{"ordinary", "auth"} {
		execTest(t, old.DB, "INSERT INTO notification_channels(id,name,channel,secrets_cipher,revision,created_at,updated_at) VALUES(?,?,'webhook',?,7,?,?)", id, id, cipher, testTime, testTime)
	}
	execTest(t, old.DB, "INSERT INTO notification_defaults VALUES('ordinary')")
	execTest(t, old.DB, "INSERT INTO auth_notification VALUES(1,'auth',1,123)")
	execTest(t, old.DB, `INSERT INTO tasks(id,name,command,notify_json,created_at,updated_at) VALUES('task','Task','true','{"mode":"custom","ids":["ordinary"]}',?,?)`, testTime, testTime)
	for _, row := range []struct {
		id       string
		previous any
	}{{"delivery", nil}, {"retry", "delivery"}} {
		execTest(t, old.DB, "INSERT INTO deliveries(id,channel_id,channel_snapshot_json,status,retry_of,version,created_at,updated_at) VALUES(?,'ordinary','{}','unknown',?,?,?,?)", row.id, row.previous, strings.Repeat("a", 64), testTime, testTime)
	}
	var policy int
	if err = old.DB.QueryRow("SELECT revision FROM notification_policy").Scan(&policy); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var actual []byte
	var count, revision int
	if err = s.DB.QueryRow("SELECT secrets_cipher,revision FROM notification_channels WHERE id='ordinary'").Scan(&actual, &revision); err != nil || !bytes.Equal(actual, cipher) || revision != 7 {
		t.Fatal("ordinary channel changed", err)
	}
	if plain, err := s.OpenSecret("notification_channels", "ordinary", "secrets", actual); err != nil || string(plain) != `{"WEBHOOK_URL":"https://private.test"}` {
		t.Fatal("cipher binding changed", err)
	}
	if err = s.DB.QueryRow("SELECT revision FROM notification_policy").Scan(&revision); err != nil || revision != policy {
		t.Fatal("defaults revision changed during rebuild", err)
	}
	if err = s.DB.QueryRow("SELECT (SELECT count(*) FROM notification_defaults WHERE channel_id='ordinary')+(SELECT count(*) FROM auth_notification WHERE channel_id='auth' AND enabled=1 AND next_send_at=123)+(SELECT count(*) FROM deliveries WHERE channel_id='ordinary')").Scan(&count); err != nil || count != 4 {
		t.Fatal("references lost", count, err)
	}
	if _, err = s.DB.Exec("DELETE FROM notification_channels WHERE id='ordinary'"); err == nil {
		t.Fatal("task deletion protection lost")
	}
	if _, err = s.DB.Exec("UPDATE tasks SET notify_json=? WHERE id='task'", `{"mode":"custom","ids":["missing"]}`); err == nil {
		t.Fatal("task reference trigger lost")
	}
	execTest(t, s.DB, "INSERT INTO notification_channels(id,name,channel,created_at,updated_at) VALUES('bot','Bot','bot',?,?)", testTime, testTime)
	execTest(t, s.DB, "INSERT INTO notification_defaults VALUES('bot')")
	if err = s.DB.QueryRow("SELECT revision FROM notification_policy").Scan(&revision); err != nil || revision != policy+1 {
		t.Fatal("defaults trigger lost", err)
	}
	rows, err := s.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatal("notification migration foreign keys", rows.Err())
	}
}

func TestSchemaTwentyFourPreservesRunEventsAndAllowsImmutableSystemEvents(t *testing.T) {
	root := t.TempDir()
	old := versionStoreTest(t, root, 23)
	execTest(t, old.DB, "INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES('run','Task','true','manual','unknown',?)", testTime)
	cipher, err := old.SealSecret("notification_events", "original", "message", []byte(`{"title":"Private","content":"original body"}`))
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, old.DB, "INSERT INTO notification_events VALUES('original','admin','run','channel','{}',?,NULL,?)", cipher, testTime)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, root)
	var stored []byte
	var run string
	if err := s.DB.QueryRow("SELECT run_id,payload_cipher FROM notification_events WHERE id='original'").Scan(&run, &stored); err != nil || run != "run" {
		t.Fatal("old event changed", run, err)
	}
	if plain, err := s.OpenSecret("notification_events", "original", "message", stored); err != nil || string(plain) != `{"title":"Private","content":"original body"}` {
		t.Fatal("event cipher or key changed", err)
	}
	meta := `{"system_event":{"event_id":"0123456789abcdef0123456789abcdef","type":"login_locked"}}`
	execTest(t, s.DB, "INSERT INTO notification_events VALUES('system','admin',NULL,'channel',?,?,NULL,?)", meta, cipher, testTime)
	if _, err := s.DB.Exec("INSERT INTO notification_events VALUES('duplicate','admin',NULL,'channel',?,?,NULL,?)", meta, cipher, testTime); err == nil {
		t.Fatal("duplicate system channel accepted")
	}
	if _, err := s.DB.Exec("UPDATE notification_events SET run_id='run' WHERE id='system'"); err == nil {
		t.Fatal("nullable binding mutable")
	}
	if _, err := s.DB.Exec("DELETE FROM notification_events WHERE id='system'"); err == nil {
		t.Fatal("system evidence deleted")
	}
	if _, err := s.DB.Exec("INSERT INTO notification_events VALUES('missing','admin',NULL,'channel','{}',?,NULL,?)", cipher, testTime); err == nil {
		t.Fatal("missing system identity accepted")
	}
	rows, err := s.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatal("migration broke foreign keys", rows.Err())
	}
}

func TestPragmasSurviveConnectionReplacement(t *testing.T) {
	s := openTest(t, t.TempDir())
	execTest(t, s.DB, "CREATE TABLE parent(id INTEGER PRIMARY KEY)")
	execTest(t, s.DB, "CREATE TABLE child(parent_id INTEGER REFERENCES parent(id))")
	for index := 0; index < 2; index++ {
		var enabled, timeout, synchronous int
		for query, destination := range map[string]*int{"PRAGMA foreign_keys": &enabled, "PRAGMA busy_timeout": &timeout, "PRAGMA synchronous": &synchronous} {
			if err := s.DB.QueryRow(query).Scan(destination); err != nil {
				t.Fatal(err)
			}
		}
		if enabled != 1 || timeout != 1000 || synchronous != 2 {
			t.Fatalf("unsafe connection settings: %d %d %d", enabled, timeout, synchronous)
		}
		if _, err := s.DB.Exec("INSERT INTO child VALUES (42)"); err == nil {
			t.Fatal("foreign key enforcement disabled")
		}
		s.DB.SetMaxIdleConns(0)
		s.DB.SetMaxIdleConns(1)
	}
}

func TestReadOnlyPublicRuntimeRootKeepsDatabasePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not apply")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	openTest(t, root)
	for _, path := range []string{"data", "data/panel.sqlite"} {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil || !private(info) {
			t.Fatalf("public database path %s: %v", path, err)
		}
	}
}

func TestLinkedRuntimeRootRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unprivileged symlink creation does not apply")
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(t.TempDir(), linked); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), linked); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("accepted a linked runtime root: %v", err)
	}
}

func TestSettingsConstraints(t *testing.T) {
	s := openTest(t, t.TempDir())
	for _, query := range []string{"INSERT INTO settings VALUES(2,1,'{}')", "UPDATE settings SET revision=0", "UPDATE settings SET value_json='invalid'", "UPDATE settings SET value_json='[]'"} {
		if _, err := s.DB.Exec(query); err == nil {
			t.Fatalf("accepted invalid settings: %s", query)
		}
	}
}

func TestMigrationHistoryRejectedWithoutOverwriting(t *testing.T) {
	for _, change := range []string{"UPDATE schema_migrations SET checksum='drift'", "PRAGMA user_version=99", "DELETE FROM schema_migrations", "UPDATE schema_migrations SET version=99 WHERE version=1"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			s := openTest(t, root)
			execTest(t, s.DB, "UPDATE settings SET value_json=?", `{"retain":true}`)
			execTest(t, s.DB, change)
			s.Close()
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrSchema) {
				t.Fatalf("accepted migration history: %v", err)
			}
			db, err := sql.Open("sqlite", filepath.Join(root, "data", "panel.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var value string
			if err := db.QueryRow("SELECT value_json FROM settings").Scan(&value); err != nil || value != `{"retain":true}` {
				t.Fatalf("rewrote incompatible database: %q %v", value, err)
			}
		})
	}
}

func TestMigrationFailureRollsBackDDLAndLedger(t *testing.T) {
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
	steps := []migration{{1, "CREATE TABLE provisional(id INTEGER); INSERT INTO missing VALUES(1)", "test"}}
	if err := migrate(context.Background(), db, steps); err == nil {
		t.Fatal("invalid migration succeeded")
	}
	var count, version int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='table'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial migration survived: %d %v", count, err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 0 {
		t.Fatalf("partial schema version survived: %d %v", version, err)
	}
	if err := migrate(context.Background(), db, migrations()); err != nil {
		t.Fatal("failed migration could not be retried", err)
	}
}

func TestUnknownDatabaseIsNotAdopted(t *testing.T) {
	root := t.TempDir()
	path, err := databasePath(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	execTest(t, db, "CREATE TABLE unrelated(id INTEGER)")
	db.Close()
	if _, err := Open(context.Background(), root); !errors.Is(err, ErrSchema) {
		t.Fatalf("adopted an unrecognized database: %v", err)
	}
}

func TestCorruptDatabasePreserved(t *testing.T) {
	root := t.TempDir()
	path, err := databasePath(root)
	if err != nil {
		t.Fatal(err)
	}
	content := "synthetic corrupt database"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), root); err == nil || !strings.Contains(err.Error(), "database") {
		t.Fatalf("missing bad database diagnosis: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != content {
		t.Fatal("corrupt database overwritten", err)
	}
}

func TestUnsafeDatabaseFilesRejected(t *testing.T) {
	for _, name := range []string{"data", "data/panel.sqlite", "data/panel.sqlite-journal", "data/panel.sqlite-wal", "data/panel.sqlite-shm"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if name != "data" {
				if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, filepath.FromSlash(name))
			if name == "data" {
				if err := os.WriteFile(path, []byte("unchanged"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("accepted special path: %v", err)
			}
		})
	}
}

func TestDatabaseSymlinksAndPermissionsRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions and unprivileged symlink creation do not apply")
	}
	for _, name := range []string{"data", "data/panel.sqlite", "data/panel.sqlite-journal", "data/panel.sqlite-wal", "data/panel.sqlite-shm"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if name != "data" {
				os.Mkdir(filepath.Join(root, "data"), 0700)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("accepted symlink: %v", err)
			}
		})
	}
	for _, name := range []string{"", "data", "data/panel.sqlite"} {
		t.Run("permissions-"+name, func(t *testing.T) {
			root := t.TempDir()
			path, err := databasePath(root)
			if err != nil {
				t.Fatal(err)
			}
			if name != "data/panel.sqlite" {
				path = filepath.Join(root, name)
			}
			if err := os.Chmod(path, 0777); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(context.Background(), root); !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("accepted public database path: %v", err)
			}
		})
	}
}

func TestBusyWriteIsBoundedAndDoesNotCommit(t *testing.T) {
	root := t.TempDir()
	s := openTest(t, root)
	other, err := sql.Open("sqlite", filepath.Join(root, "data", "panel.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	execTest(t, other, "BEGIN IMMEDIATE")
	defer other.Exec("ROLLBACK")
	started := time.Now()
	if _, err := s.DB.Exec("UPDATE settings SET revision=99"); err == nil {
		t.Fatal("concurrent write bypassed lock")
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("unbounded busy wait: %s", elapsed)
	}
	var revision int
	if err := s.DB.QueryRow("SELECT revision FROM settings").Scan(&revision); err != nil || revision != 1 {
		t.Fatalf("failed write committed: %d %v", revision, err)
	}
}

func TestCancelledOpenAndUnvalidatedWAL(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Open(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled startup: %v", err)
	}
	root := t.TempDir()
	s := openTest(t, root)
	execTest(t, s.DB, "PRAGMA journal_mode=WAL")
	s.Close()
	if _, err := Open(context.Background(), root); err == nil || !strings.Contains(err.Error(), "journal mode") {
		t.Fatalf("unvalidated WAL accepted: %v", err)
	}
}
