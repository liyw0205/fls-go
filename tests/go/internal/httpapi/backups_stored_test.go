package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/operations"
	"fls-go/internal/schema"
	"fls-go/internal/store"
)

const storedURL = "http://example.test/api/v1/backups"

func storedList(t *testing.T, response *httptest.ResponseRecorder, status int) []store.BusinessBackupFile {
	t.Helper()
	assertAuthCode(t, response, status, "")
	var envelope struct {
		Data struct {
			Items []store.BusinessBackupFile
			Limit int
		}
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.Limit != 5 || envelope.Data.Items == nil {
		t.Fatalf("invalid backup list: %s (%v)", response.Body, err)
	}
	return envelope.Data.Items
}

func TestStoredBackupLifecycleAndSelectiveReplay(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	read := map[string]string{"Authorization": "Bearer " + token}
	list := func() []store.BusinessBackupFile {
		return storedList(t, authRequest(t, f.handler, "GET", storedURL, "", read), 200)
	}
	if len(list()) != 0 {
		t.Fatal("new instance should have no stored backups")
	}
	created := storedList(t, authRequest(t, f.handler, "POST", storedURL, `{"contents":["log","database","scripts"]}`, writeHeaders(token, 2100)), 201)
	if len(created) != 1 || !slices.Equal(created[0].Contents, []string{"database", "scripts", "log"}) {
		t.Fatalf("unexpected contents: %+v", created)
	}
	item := created[0]
	if got := list(); len(got) != 1 || got[0].Name != item.Name || item.Size <= 0 {
		t.Fatalf("missing stored backup: %+v", got)
	}
	url := storedURL + "/" + item.Name
	download := authRequest(t, f.handler, "GET", url+"/download", "", read)
	assertAuthCode(t, download, 200, "")
	if download.Header().Get("Content-Type") != "application/zip" || !strings.Contains(download.Header().Get("Content-Disposition"), item.Name) || int64(download.Body.Len()) != item.Size {
		t.Fatal("incorrect download metadata")
	}
	if _, err := zip.NewReader(bytes.NewReader(download.Body.Bytes()), item.Size); err != nil {
		t.Fatal(err)
	}
	headers := writeHeaders(token, 2101)
	restore := func() operations.Receipt {
		response := authRequest(t, f.handler, "POST", url+"/restore", `{"contents":["scripts"]}`, headers)
		assertAuthCode(t, response, http.StatusAccepted, "")
		var result struct{ Data operations.Receipt }
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Data.State != "running" || result.Data.Code != "restore_restart" || result.Data.RequestID != headers["X-Request-ID"] {
			t.Fatalf("staged restore receipt unexpected: %s (%v)", response.Body, err)
		}
		return result.Data
	}
	receipt := restore()
	if restore().ID != receipt.ID {
		t.Fatal("replaying a staged restore produced a different receipt")
	}
	// A second distinct restore must be rejected while one is pending restart.
	assertAuthCode(t, authRequest(t, f.handler, "POST", url+"/restore", `{"contents":["log"]}`, writeHeaders(token, 2103)), 409, "restore_in_progress")
	pending, err := store.LoadPendingBusinessRestore(t.Context(), f.root)
	if err != nil || pending == nil || pending.OperationID != receipt.ID {
		t.Fatalf("expected pending restore marker: %+v (%v)", pending, err)
	}
	stage := filepath.Join(f.root, pending.StageName)
	const script = "scripts/live-runtime-script.py"
	if data, err := os.ReadFile(filepath.Join(stage, script)); err != nil || string(data) != backupRestoreLiveFiles()[script] {
		t.Fatalf("staged script differs from live: %q (%v)", data, err)
	}
	// Staging contains the script from the live runtime when the online backup was made.
	if data, err := os.ReadFile(filepath.Join(stage, "scripts", "live-runtime-script.py")); err != nil || string(data) != backupRestoreLiveFiles()[script] {
		t.Fatalf("staged backup script mismatch: %q (%v)", data, err)
	}
	// Unselected runtime remains untouched before activation.
	f.assertRuntimeUnchanged(t)
	// Simulate restart: stop the old DB, apply staged files, reopen (migrates), finalize.
	f.closeLiveForRestore(t)
	applied, err := store.ApplyPendingBusinessRestore(t.Context(), f.root)
	if err != nil || applied == nil || applied.ApplyErr != "" {
		t.Fatalf("apply pending restore failed: %+v (%v)", applied, err)
	}
	reopened := f.reopenLiveAfterRestore(t)
	ops := operations.New(reopened)
	if err := backupweb.FinalizeRestore(t.Context(), f.root, ops, applied); err != nil {
		t.Fatalf("finalize restore: %v", err)
	}
	final, err := ops.ByRequest(t.Context(), pending.Principal, pending.RequestID)
	if err != nil || final.State != "succeeded" {
		t.Fatalf("final restore receipt should be succeeded: %+v (%v)", final, err)
	}
	// Only scripts were selected: script directory restored from backup, database unchanged.
	if data, err := os.ReadFile(filepath.Join(f.root, "scripts", "live-runtime-script.py")); err != nil || string(data) != backupRestoreLiveFiles()[script] {
		t.Fatalf("activated script missing: %q (%v)", data, err)
	}
	var rev int
	if err := f.database.DB.QueryRow("SELECT revision FROM settings").Scan(&rev); err != nil || rev != 37 {
		t.Fatalf("database changed although database was not selected: rev=%d err=%v", rev, err)
	}
	account, err := auth.New(t.Context(), f.database, f.root)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := backupweb.New(f.root, ops)
	if err != nil {
		t.Fatal(err)
	}
	f.service = svc
	f.handler = NewRouter("stored-after", time.Now(), account, ops, Services{Backup: svc})
	assertAuthCode(t, authRequest(t, f.handler, "DELETE", url, "{}", writeHeaders(token, 2102)), 200, "")
	assertAuthCode(t, authRequest(t, f.handler, "GET", url+"/download", "", read), 404, "not_found")
}

func TestStoredBackupSessionGuards(t *testing.T) {
	f := newBackupRestoreFixture(t)
	cookie, _, _ := apiLoginTest(t, f.handler, "cookie")
	const archive = storedURL + "/backup-20261225-121212-abcdef12.zip"
	for _, tc := range []struct{ method, path string }{
		{"GET", storedURL}, {"POST", storedURL}, {"GET", archive + "/download"},
		{"POST", archive + "/restore"}, {"DELETE", archive},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			assertAuthCode(t, authRequest(t, f.handler, tc.method, tc.path, "", nil), 401, "unauthenticated")
			if tc.method != "GET" {
				assertAuthCode(t, authRequest(t, f.handler, tc.method, tc.path, "{}", map[string]string{"Cookie": cookie.String()}), 403, "csrf_failed")
			}
		})
	}
	f.assertReceiptCounts(t, 0, 0, 0)
}

func TestStoredBackupValidationAndCapacity(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	const body = `{"contents":["scripts"]}`
	for i, invalid := range []string{`{}`, `{"contents":[]}`, `{"contents":["scripts","scripts"]}`, `{"contents":["other"]}`} {
		assertAuthCode(t, authRequest(t, f.handler, "POST", storedURL, invalid, writeHeaders(token, 2200+i)), 400, "invalid_request")
	}
	release, err := f.service.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	busy := authRequest(t, f.handler, "POST", storedURL, body, writeHeaders(token, 2210))
	release()
	assertAuthCode(t, busy, 429, "backup_preview_busy")
	var firstName string
	for i := 0; i < 6; i++ {
		items := storedList(t, authRequest(t, f.handler, "POST", storedURL, body, writeHeaders(token, 2220+i)), 201)
		if len(items) != min(i+1, store.MaxStoredBusinessBackups) {
			t.Fatalf("created %d backups, listed %d", i+1, len(items))
		}
		if i == 0 {
			firstName = items[len(items)-1].Name
		}
	}
	// Six backups were created, but rotation keeps only MaxStoredBusinessBackups and evicts the oldest.
	if _, _, err := f.service.OpenDownload(firstName); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oldest backup should be rotated out: %v", err)
	}
}

func TestStoredBackupDeadlines(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	account, err := auth.New(context.Background(), f.database, f.root)
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.service.Create(context.Background(), []string{"scripts"})
	if err != nil {
		t.Fatal(err)
	}
	url := storedURL + "/" + item.Name
	for i, tc := range []struct {
		method, path string
		long         bool
	}{
		{"POST", storedURL, true}, {"POST", url + "/restore", true}, {"GET", url + "/download", true},
		{"GET", storedURL, false}, {"DELETE", url, false},
		{"GET", url + "/restore", false}, {"POST", url + "/download", false},
		{"POST", url + "/nested/restore", false}, {"POST", storedURL + "//restore", false},
	} {
		headers := writeHeaders(token, 2300+i)
		check := authentication(account)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, bounded := r.Context().Deadline()
			if bounded == tc.long {
				t.Errorf("unexpected authentication deadline on %s %s", tc.method, tc.path)
			}
		}))
		assertAuthCode(t, authRequest(t, check, tc.method, tc.path, "", headers), 200, "")
		if !tc.long {
			continue
		}
		recorder := &backupDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"contents":["scripts"]}`))
		req.Header.Set("Content-Type", "application/json")
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		f.handler.ServeHTTP(recorder, req)
		if recorder.Code >= 300 || time.Until(recorder.write) < 9*time.Minute || tc.method == "POST" && time.Until(recorder.read) < 9*time.Minute {
			t.Errorf("missing extended server deadline on %s %s: status=%d read=%v write=%v", tc.method, tc.path, recorder.Code, recorder.read, recorder.write)
		}
	}
}

type backupDeadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (r *backupDeadlineRecorder) SetReadDeadline(t time.Time) error  { r.read = t; return nil }
func (r *backupDeadlineRecorder) SetWriteDeadline(t time.Time) error { r.write = t; return nil }

type slowBackupWriter struct {
	http.ResponseWriter
	delay time.Duration
}

func (w slowBackupWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w slowBackupWriter) WriteHeader(status int) {
	// Delay ServeContent's first bytes past the default socket deadline.
	time.Sleep(w.delay)
	w.ResponseWriter.WriteHeader(status)
}

func TestStoredBackupSlowDownload(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	data := make([]byte, 512<<10)
	rand.Read(data)
	if err := os.WriteFile(filepath.Join(f.root, "scripts", "large.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	item, err := f.service.Create(t.Context(), []string{"scripts"})
	if err != nil {
		t.Fatal(err)
	}
	const shortTimeout = 250 * time.Millisecond
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(slowBackupWriter{w, 2 * shortTimeout}, r)
	}))
	server.Config.WriteTimeout = shortTimeout
	server.Start()
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/v1/backups/"+item.Name+"/download", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := server.Client()
	client.Timeout = 5 * time.Second
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	n, err := io.Copy(io.Discard, res.Body)
	if err != nil || res.StatusCode != 200 || n != item.Size {
		t.Fatalf("download: %s, %d/%d bytes, error %v", res.Status, n, item.Size, err)
	}
}

func rewriteManifestSchemaVersion(t *testing.T, archive []byte, version int) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, item := range reader.File {
		header := item.FileHeader
		src, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		payload, err := io.ReadAll(src)
		src.Close()
		if err != nil {
			t.Fatal(err)
		}
		if item.Name == "manifest.json" {
			var manifest map[string]any
			if err := json.Unmarshal(payload, &manifest); err != nil {
				t.Fatal(err)
			}
			manifest["schema_version"] = version
			payload, _ = json.Marshal(manifest)
		}
		dst, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dst.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestRestoreMigratesOlderSchema38Backup proves restoring an older schema-38
// backup works end to end: verify, stage, apply on restart, store.Open migrate
// 38 -> current, and FinalizeRestore receipt persistence.
func receiptPrincipal(t *testing.T, db *store.Store, id string) string {
	t.Helper()
	var p string
	if err := db.DB.QueryRow("SELECT principal FROM operations WHERE id=?", id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRestoreMigratesOlderSchema38Backup(t *testing.T) {
	ctx := context.Background()
	oldRoot := t.TempDir()
	oldDB, err := store.Open(ctx, oldRoot)
	if err != nil {
		t.Fatal(err)
	}
	// Reconstruct a genuine schema-38 catalog without post-38 triggers/columns.
	for _, trigger := range []string{"subscription_manifest_success", "operation_archive_once"} {
		if _, err := oldDB.DB.Exec("DROP TRIGGER IF EXISTS " + trigger); err != nil {
			t.Fatal(err)
		}
	}
	for _, index := range []string{"operations_active_receipts", "operation_confirmations_operation", "run_submissions_operation", "job_submissions_operation", "environment_group"} {
		if _, err := oldDB.DB.Exec("DROP INDEX IF EXISTS " + index); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"subscription_manifest_installs", "api_tokens", "task_webhooks", "webdav_archives", "webdav_schedule", "webdav_backups", "cleanup_settings", "subscription_tasks", "subscriptions"} {
		if _, err := oldDB.DB.Exec("DROP TABLE IF EXISTS " + table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := oldDB.DB.Exec("ALTER TABLE operations DROP COLUMN archived_at"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("ALTER TABLE notification_channels DROP COLUMN proxy_id"); err != nil {
	}
	if _, err := oldDB.DB.Exec(`CREATE TABLE environment_v38 (
key TEXT PRIMARY KEY NOT NULL CHECK (length(key)>0 AND substr(key,1,1) GLOB '[A-Za-z_]' AND key NOT GLOB '*[^A-Za-z0-9_]*'),
value_cipher BLOB NOT NULL CHECK(length(value_cipher) BETWEEN 29 AND 65565 AND substr(value_cipher,1,1)=x'01'),
revision INTEGER NOT NULL DEFAULT 1 CHECK(revision>0), updated_at TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("INSERT INTO environment_v38(key,value_cipher,revision,updated_at) SELECT key,value_cipher,revision,updated_at FROM environment WHERE slot=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("DROP TABLE environment"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("ALTER TABLE environment_v38 RENAME TO environment"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("DROP TABLE IF EXISTS environment_groups"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("DELETE FROM schema_migrations WHERE version > 38"); err != nil {
		t.Fatal(err)
	}
	if _, err := oldDB.DB.Exec("PRAGMA user_version = 38"); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"scripts", "log"} {
		if err := os.MkdirAll(filepath.Join(oldRoot, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "scripts", "old38.py"), []byte("print('from-schema-38')\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}

	archivePath := filepath.Join(t.TempDir(), "old38.zip")
	manifest, err := store.CreateBusinessBackup(ctx, oldRoot, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	patched := rewriteManifestSchemaVersion(t, archiveBytes, 38)
	archiveFile := filepath.Join(t.TempDir(), "old38-patched.zip")
	if err := os.WriteFile(archiveFile, patched, 0600); err != nil {
		t.Fatal(err)
	}

	liveRoot := t.TempDir()
	liveDB, err := store.Open(ctx, liveRoot)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(liveRoot, name)), 0700)
		if err := os.WriteFile(filepath.Join(liveRoot, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("scripts/live-before.py", "print('live')")

	// Full upload + preview validation must accept schema 38 (no strict equality).
	preview, err := store.PreviewBusinessBackup(ctx, archiveFile)
	if err != nil || preview.SchemaVersion != 38 {
		t.Fatalf("preview schema 38 failed: %+v (%v)", preview, err)
	}
	_ = manifest

	ops := operations.New(liveDB)
	sum := sha256.Sum256(patched)
	var restartCount atomic.Int32
	// Rebuild service with a restart callback counter (service already created without callback).
	svc, err := backupweb.NewWithRestart(liveRoot, func() { restartCount.Add(1) }, ops)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := svc.Restore(ctx, operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32)},
		hex.EncodeToString(sum[:]), bytes.NewReader(patched), "database", "scripts")
	if err != nil || receipt.State != "running" || receipt.Code != "restore_restart" {
		t.Fatalf("restore staging receipt: %+v (%v)", receipt, err)
	}
	// Poll for the async restart callback instead of a fixed 500ms sleep.
	restartDeadline := time.Now().Add(5 * time.Second)
	for restartCount.Load() != 1 && time.Now().Before(restartDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := restartCount.Load(); got != 1 {
		t.Fatalf("expected restart callback to be invoked once, got %d", got)
	}

	// Simulate restart: close old DB, apply pending marker, reopen via store.Open (migrates).
	if err := liveDB.Close(); err != nil {
		t.Fatal(err)
	}
	applied, err := store.ApplyPendingBusinessRestore(ctx, liveRoot)
	if err != nil || applied == nil || applied.ApplyErr != "" {
		t.Fatalf("apply: %+v (%v)", applied, err)
	}
	migrated, err := store.Open(ctx, liveRoot)
	if err != nil {
		t.Fatalf("open+migrate restored schema 38 DB: %v", err)
	}
	defer migrated.Close()
	var version int
	if err := migrated.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schema.Current().Max {
		t.Fatalf("expected user_version=%d after migration, got %d (%v)", schema.Current().Max, version, err)
	}
	// Column proxy_id restored by migration 039.
	if _, err := migrated.DB.Exec("SELECT proxy_id FROM notification_channels LIMIT 1"); err != nil {
		t.Fatalf("migration 039 did not add proxy_id: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(liveRoot, "scripts", "old38.py")); err != nil || !strings.Contains(string(data), "from-schema-38") {
		t.Fatalf("restored script missing: %q (%v)", data, err)
	}
	if _, err := os.Stat(filepath.Join(liveRoot, "scripts", "live-before.py")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("live script should have been replaced: %v", err)
	}
	if err := backupweb.FinalizeRestore(ctx, liveRoot, operations.New(migrated), applied); err != nil {
		t.Fatalf("finalize restore: %v", err)
	}
	finalOps := operations.New(migrated)
	got, err := finalOps.ByRequest(ctx, receiptPrincipal(t, migrated, receipt.ID), strings.Repeat("1", 32))
	if err != nil || got.State != "succeeded" {
		t.Fatalf("final restore receipt should be succeeded: %+v (%v)", got, err)
	}
}
