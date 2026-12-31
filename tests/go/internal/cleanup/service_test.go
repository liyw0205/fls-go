package cleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

type fixture struct {
	root  string
	db    *store.Store
	logs  *logmanage.Service
	svc   *Service
	oldAt string
	newAt string
	seq   int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	logs, err := logmanage.New(db, operations.New(db), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	now := time.Now().UTC()
	return &fixture{
		root:  root,
		db:    db,
		logs:  logs,
		svc:   New(db, logs),
		oldAt: now.AddDate(0, 0, -40).Format(time.RFC3339Nano),
		newAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	}
}

func (f *fixture) nextID(prefix string) (string, int) {
	f.seq++
	return fmt.Sprintf("%s_%032x", prefix, f.seq), f.seq
}

func (f *fixture) op(t *testing.T) string {
	t.Helper()
	id, n := f.nextID("op")
	key := fmt.Sprintf("%032x", 1000+n)
	if _, err := f.db.DB.Exec(`INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,version,created_at,updated_at) VALUES(?,'admin',?,'tasks.run','run',?,'succeeded',?,?,?)`,
		id, key, strings.Repeat("a", 64), strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *fixture) logFile(t *testing.T, logID, createdAt, source string) string {
	t.Helper()
	filename := logID + ".log"
	full := filepath.Join(f.root, "log", filename)
	if err := os.WriteFile(full, []byte("log content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(full)
	if err != nil {
		t.Fatal(err)
	}
	identity, identityErr := runner.LogIdentity(file)
	_ = file.Close()
	if identityErr != nil {
		t.Fatal(identityErr)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO logs(id,relative_path,source,resource_type,file_identity_json,created_at,updated_at) VALUES(?,?,?,'run',?,?,?)`,
		logID, filename, source, identity, createdAt, createdAt); err != nil {
		t.Fatal(err)
	}
	return full
}

func (f *fixture) run(t *testing.T, id, status string, released int, createdAt string) (string, string) {
	t.Helper()
	logID, _ := f.nextID("log")
	f.logFile(t, logID, createdAt, "task")
	if _, err := f.db.DB.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,log_id,created_at) VALUES(?,'t','echo','manual',?,?,?,?)`,
		id, status, released, logID, createdAt); err != nil {
		t.Fatal(err)
	}
	return id, logID
}

func (f *fixture) job(t *testing.T, id, status string, createdAt string, withLog bool) (string, string) {
	t.Helper()
	var logID string
	if withLog {
		logID, _ = f.nextID("log")
		f.logFile(t, logID, createdAt, "job")
	}
	if _, err := f.db.DB.Exec(`INSERT INTO jobs(id,kind,resource_type,status,log_id,version,created_at,updated_at,principal) VALUES(?,'tasks.run','run',?,?,?,?,?,'admin')`,
		id, status, nullableString(logID), strings.Repeat("0", 64), createdAt, createdAt); err != nil {
		t.Fatal(err)
	}
	return id, logID
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func rowExists(t *testing.T, db *store.Store, table, id string) bool {
	t.Helper()
	var n int
	if err := db.DB.QueryRow(`SELECT count(*) FROM "`+table+`" WHERE id=?`, id).Scan(&n); err != nil {
		t.Fatalf("count %s.%s: %v", table, id, err)
	}
	return n > 0
}

func assertFKClean(t *testing.T, db *store.Store) {
	t.Helper()
	rows, err := db.DB.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, parent string
		var rowid any
		var fk int
		if err := rows.Scan(&table, &rowid, &parent, &fk); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("foreign_key_check violation: table=%s row=%v parent=%s fk=%d", table, rowid, parent, fk)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupDisabledByDefault(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	settings, err := f.svc.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.HistoryDays != 0 || settings.Revision != 0 || settings.LastResult != nil {
		t.Fatalf("unexpected default settings: %+v", settings)
	}
	f.run(t, "run_keep_default", "success", 1, f.oldAt)
	if _, err := f.svc.RunNow(ctx); !errors.Is(err, ErrDisabled) {
		t.Fatalf("RunNow with history_days=0: want ErrDisabled, got %v", err)
	}
	if !rowExists(t, f.db, "runs", "run_keep_default") {
		t.Fatal("disabled cleanup deleted a run")
	}
}

func TestCleanupRunNowDeletesExpiredAndProtectsActive(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.db.DB.Exec(`INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task_keep','task','echo 1',?,?)`, f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}

	// Expired run with submissions and notification policy.
	runExp, runExpLog := f.run(t, "run_exp", "success", 1, f.oldAt)
	opRunExp := f.op(t)
	if _, err := f.db.DB.Exec(`INSERT INTO run_submissions VALUES('admin',?,?)`, opRunExp, runExp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO run_notification_policies VALUES(?,'admin','{}',?)`, runExp, f.oldAt); err != nil {
		t.Fatal(err)
	}

	// Expired cron run with run_schedules.
	runCron, runCronLog := f.run(t, "run_cron", "failed", 1, f.oldAt)
	if _, err := f.db.DB.Exec(`UPDATE runs SET source='cron',task_id='task_keep',scheduled_at=? WHERE id=?`, f.oldAt, runCron); err != nil {
		t.Fatal(err)
	}
	opCron := f.op(t)
	if _, err := f.db.DB.Exec(`INSERT INTO run_submissions VALUES('admin',?,?)`, opCron, runCron); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO run_schedules VALUES('task_keep',?,?)`, f.oldAt, runCron); err != nil {
		t.Fatal(err)
	}

	// Recent run whose retry_of and parent's retry_run_id point at run_exp.
	// The retry link is written before the submission row exists: a submitted run
	// may not change its retry snapshot afterwards.
	retryChainRun, retryChainLog := f.run(t, "run_retry_new", "success", 1, f.newAt)
	if _, err := f.db.DB.Exec(`UPDATE runs SET retry_of=?,retry_attempt=1,max_retries=1 WHERE id=?`, runExp, retryChainRun); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`UPDATE runs SET retry_run_id=? WHERE id=?`, retryChainRun, runExp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO run_submissions VALUES('admin',?,?)`, f.op(t), retryChainRun); err != nil {
		t.Fatal(err)
	}
	_ = retryChainLog

	// Protected runs.
	runUnknown, _ := f.run(t, "run_unknown", "unknown", 0, f.oldAt)
	runUnreleased, _ := f.run(t, "run_unreleased", "success", 0, f.oldAt)
	runLegacy, _ := f.run(t, "run_legacy", "success", 1, f.oldAt)
	if _, err := f.db.DB.Exec(`UPDATE runs SET log_id=NULL WHERE id=?`, runLegacy); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO legacy_run_owners(run_id,principal,source_id,source_manifest_sha256) VALUES(?,'admin','legacy-1',?)`, runLegacy, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}

	// Old run with notification event pointing to a KEPT recent job -> run must be skipped.
	runKeepNotify, _ := f.run(t, "run_keep_notify", "success", 1, f.oldAt)
	jobKeep, _ := f.job(t, "job_keep", "succeeded", f.newAt, false)
	if _, err := f.db.DB.Exec(`INSERT INTO notification_events(id,principal,run_id,channel_id,snapshot_json,payload_cipher,job_id,created_at) VALUES('ev_keep','admin',?,'ch1','{}',?,?,?)`,
		runKeepNotify, append([]byte{1}, make([]byte, 40)...), jobKeep, f.oldAt); err != nil {
		t.Fatal(err)
	}

	// Old run with notification event pointing to an expired notification job -> both removed.
	runExpNotify, runExpNotifyLog := f.run(t, "run_exp_notify", "success", 1, f.oldAt)
	jobNotifyExp, _ := f.job(t, "job_notify_exp", "succeeded", f.oldAt, false)
	if _, err := f.db.DB.Exec(`UPDATE jobs SET kind='notifications.event' WHERE id=?`, jobNotifyExp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO notification_events(id,principal,run_id,channel_id,snapshot_json,payload_cipher,job_id,created_at) VALUES('ev_exp','admin',?,'ch1','{}',?,?,?)`,
		runExpNotify, append([]byte{1}, make([]byte, 40)...), jobNotifyExp, f.oldAt); err != nil {
		t.Fatal(err)
	}

	// Expired job with submissions, proxy_checks chain, preflight+restore, deliveries chain, log.
	jobExp, jobExpLog := f.job(t, "job_exp", "failed", f.oldAt, true)
	opJobExp := f.op(t)
	if _, err := f.db.DB.Exec(`UPDATE jobs SET operation_id=? WHERE id=?`, opJobExp, jobExp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO job_submissions VALUES('admin',?,?)`, opJobExp, jobExp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO proxy_checks(id,proxy_snapshot_json,job_id,status,version,created_at,updated_at) VALUES('pc1','{}',?,'ok',?,?,?)`,
		jobExp, strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO proxy_checks(id,proxy_snapshot_json,job_id,status,version,created_at,updated_at,retry_of) VALUES('pc2','{}',?,'ok',?,?,?,'pc1')`,
		jobExp, strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO preflights(id,job_id,archive_sha256,target_identity,target_schema,items_json,size,status,expires_at,version,created_at,updated_at) VALUES('pf_exp',?,?,'target',44,'["scripts"]',1,'ok',?,?,?,?)`,
		jobExp, strings.Repeat("c", 64), f.newAt, strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO restores(id,preflight_id,job_id,items_json,status,version,created_at,updated_at) VALUES('rs_exp','pf_exp',?,'["scripts"]','ok',?,?,?)`,
		jobKeep, strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO deliveries(id,channel_snapshot_json,job_id,status,version,created_at,updated_at) VALUES('d1','{}',?,'sent',?,?,?)`,
		jobExp, strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO deliveries(id,channel_snapshot_json,job_id,status,version,created_at,updated_at,retry_of) VALUES('d2','{}',?,'sent',?,?,?,'d1')`,
		jobExp, strings.Repeat("0", 64), f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}

	// Recent job with retry_of pointing to expired job -> job kept, retry_of cleared.
	jobRecent, jobRecentLog := f.job(t, "job_recent", "succeeded", f.newAt, true)
	if _, err := f.db.DB.Exec(`UPDATE jobs SET retry_of=? WHERE id=?`, jobExp, jobRecent); err != nil {
		t.Fatal(err)
	}
	_, jobRunningLog := f.job(t, "job_running", "running", f.oldAt, true)

	settings, err := f.svc.Save(ctx, 7, 0)
	if err != nil || settings.HistoryDays != 7 || settings.Revision != 1 {
		t.Fatalf("Save: %+v err=%v", settings, err)
	}
	summary, err := f.svc.RunNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.RunsDeleted != 3 || summary.JobsDeleted != 2 || summary.LogsDeleted != 5 {
		t.Fatalf("unexpected summary (want 3 runs, 2 jobs, 5 logs): %+v", summary)
	}

	assertFKClean(t, f.db)

	for _, id := range []string{runExp, runCron, runExpNotify} {
		if rowExists(t, f.db, "runs", id) {
			t.Fatalf("expired run %s was not deleted", id)
		}
	}
	for _, id := range []string{retryChainRun, runUnknown, runUnreleased, runLegacy, runKeepNotify} {
		if !rowExists(t, f.db, "runs", id) {
			t.Fatalf("protected/recent run %s was deleted", id)
		}
	}
	var retryOf *string
	if err := f.db.DB.QueryRow(`SELECT retry_of FROM runs WHERE id=?`, retryChainRun).Scan(&retryOf); err != nil {
		t.Fatal(err)
	}
	if retryOf != nil {
		t.Fatalf("kept run retry_of not cleared: %v", *retryOf)
	}

	for _, id := range []string{jobExp, jobNotifyExp} {
		if rowExists(t, f.db, "jobs", id) {
			t.Fatalf("expired job %s was not deleted", id)
		}
	}
	for _, id := range []string{jobRecent, jobKeep, "job_running"} {
		if !rowExists(t, f.db, "jobs", id) {
			t.Fatalf("protected/recent job %s was deleted", id)
		}
	}
	var jobRetry *string
	if err := f.db.DB.QueryRow(`SELECT retry_of FROM jobs WHERE id=?`, jobRecent).Scan(&jobRetry); err != nil || jobRetry != nil {
		t.Fatalf("job_recent.retry_of should be NULL: %v err=%v", jobRetry, err)
	}

	for _, check := range []struct{ query string }{
		{`SELECT count(*) FROM run_submissions WHERE run_id='` + runExp + `'`},
		{`SELECT count(*) FROM run_notification_policies WHERE run_id='` + runExp + `'`},
		{`SELECT count(*) FROM run_schedules WHERE run_id='` + runCron + `'`},
		{`SELECT count(*) FROM job_submissions WHERE job_id='` + jobExp + `'`},
		{`SELECT count(*) FROM proxy_checks`},
		{`SELECT count(*) FROM preflights`},
		{`SELECT count(*) FROM restores`},
		{`SELECT count(*) FROM deliveries`},
	} {
		var n int
		if err := f.db.DB.QueryRow(check.query).Scan(&n); err != nil || n != 0 {
			t.Fatalf("child rows left (%s): n=%d err=%v", check.query, n, err)
		}
	}
	if !rowExists(t, f.db, "notification_events", "ev_keep") {
		t.Fatal("notification event for kept job was deleted")
	}
	if rowExists(t, f.db, "notification_events", "ev_exp") {
		t.Fatal("notification event for deleted run/job was not deleted")
	}

	if !rowExists(t, f.db, "tasks", "task_keep") {
		t.Fatal("task definition was deleted")
	}
	if !rowExists(t, f.db, "operations", opRunExp) || !rowExists(t, f.db, "operations", opJobExp) {
		t.Fatal("operation receipts must not be deleted")
	}

	// Disk log files: expired run/job logs gone, recent/protected run logs present.
	for _, logID := range []string{runExpLog, runCronLog, runExpNotifyLog, jobExpLog} {
		if _, err := os.Stat(filepath.Join(f.root, "log", logID+".log")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("deleted log file %s still on disk: %v", logID, err)
		}
	}
	for _, logID := range []string{retryChainLog, jobRecentLog, jobRunningLog} {
		if _, err := os.Stat(filepath.Join(f.root, "log", logID+".log")); err != nil {
			t.Fatalf("retained log file %s missing: %v", logID, err)
		}
	}

	got, err := f.svc.Get(ctx)
	if err != nil || got.LastResult == nil || got.LastResult.RunsDeleted != summary.RunsDeleted {
		t.Fatalf("Get LastResult mismatch: %+v err=%v", got, err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	f.db = reopened
	f.svc = New(reopened, f.logs)
	got, err = f.svc.Get(ctx)
	if err != nil || got.LastResult == nil || got.LastResult.RunsDeleted != summary.RunsDeleted {
		t.Fatalf("LastResult not persisted across reopen: %+v err=%v", got, err)
	}
}

func TestCleanupOrphanLogsWithoutSubmissionAreCleaned(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	oldPath := f.logFile(t, "log_"+strings.Repeat("1", 32), f.oldAt, "task")
	recentPath := f.logFile(t, "log_"+strings.Repeat("2", 32), f.newAt, "task")
	if _, err := f.svc.Save(ctx, 7, 0); err != nil {
		t.Fatal(err)
	}
	summary, err := f.svc.RunNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.LogsDeleted != 1 {
		t.Fatalf("LogsDeleted=%d, want 1", summary.LogsDeleted)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old orphan log file still on disk: %v", err)
	}
	if _, err := os.Stat(recentPath); err != nil {
		t.Fatalf("recent log file should remain: %v", err)
	}
}

func TestCleanupRevisionAndDaysBoundaries(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	for _, days := range []int{-1, 3651} {
		if _, err := f.svc.Save(ctx, days, 0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("days=%d: want ErrInvalid, got %v", days, err)
		}
	}
	s, err := f.svc.Save(ctx, 0, 1) // current revision 0 also allows expected 1
	if err != nil || s.Revision != 1 || s.HistoryDays != 0 {
		t.Fatalf("Save(0,1): %+v %v", s, err)
	}
	if _, err := f.svc.Save(ctx, 1, 0); !errors.Is(err, ErrStale) {
		t.Fatalf("stale revision 0 after save: want ErrStale, got %v", err)
	}
	s, err = f.svc.Save(ctx, 1, 1)
	if err != nil || s.HistoryDays != 1 || s.Revision != 2 {
		t.Fatalf("Save(1,1): %+v %v", s, err)
	}
	s, err = f.svc.Save(ctx, 3650, 2)
	if err != nil || s.HistoryDays != 3650 || s.Revision != 3 {
		t.Fatalf("Save(3650,2): %+v %v", s, err)
	}
}
