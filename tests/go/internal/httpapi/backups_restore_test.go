package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

const backupRestoreURL = "http://example.test/api/v1/backups/restore"

type backupRestoreFixture struct {
	backupHTTPFixture
	digest  string
	liveKey []byte
	liveBot []byte
}

func newBackupRestoreFixture(t *testing.T) backupRestoreFixture {
	t.Helper()
	f := newBackupHTTPFixture(t)
	receipts := operations.New(f.database)
	service, err := backupweb.New(f.root, receipts)
	if err != nil {
		t.Fatal(err)
	}
	account, err := auth.New(context.Background(), f.database, f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.service = service
	f.handler = NewRouter("restore-test", time.Now(), account, receipts, Services{Backup: service})
	digest := sha256.Sum256(f.archive)
	result := backupRestoreFixture{backupHTTPFixture: f, digest: hex.EncodeToString(digest[:])}
	result.liveKey, err = os.ReadFile(filepath.Join(f.root, "secrets", "instance.key"))
	if err != nil {
		t.Fatal(err)
	}
	result.liveBot, err = f.database.SealSecret("bots", "telegram", "token", []byte("synthetic-live-runtime-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.DB.Exec("UPDATE bots SET token_cipher=? WHERE kind='telegram'", result.liveBot); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.DB.Exec("UPDATE settings SET revision=37"); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"scripts", "log"} {
		if err := os.Mkdir(filepath.Join(f.root, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range backupRestoreLiveFiles() {
		if err := os.WriteFile(filepath.Join(f.root, filepath.FromSlash(name)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// The service deliberately creates a sibling, outside t.TempDir's root.
	// Remove only this fixture-owned sibling, never an arbitrary restore target.
	t.Cleanup(func() {
		sibling := f.root + ".restores"
		if filepath.Dir(sibling) != filepath.Dir(f.root) || filepath.Base(sibling) != filepath.Base(f.root)+".restores" {
			t.Error("unsafe fixture restore cleanup path")
			return
		}
		if err := os.RemoveAll(sibling); err != nil {
			t.Error(err)
		}
	})
	return result
}

func backupRestoreLiveFiles() map[string]string {
	return map[string]string{
		"scripts/live-runtime-script.py": "print('current runtime must remain active')",
		"log/live-runtime-run.log":       "current runtime log must remain unchanged",
		"runtime-only-marker":            "current runtime identity",
	}
}

func (f backupRestoreFixture) headers(token string, n int) map[string]string {
	headers := writeHeaders(token, n)
	headers["Content-Type"] = "application/zip"
	headers["X-Confirm-Restore"] = "new-isolated-root"
	headers["X-Backup-SHA256"] = f.digest
	return headers
}

func (f backupRestoreFixture) request(t *testing.T, target string, source io.Reader, headers map[string]string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, source)
	request.Header.Set("Origin", "http://example.test")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	for _, mutate := range change {
		mutate(request)
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	f.assertRuntimeUnchanged(t)
	return response
}

func (f backupRestoreFixture) assertRuntimeUnchanged(t *testing.T) {
	t.Helper()
	key, err := os.ReadFile(filepath.Join(f.root, "secrets", "instance.key"))
	if err != nil || !bytes.Equal(key, f.liveKey) {
		t.Fatalf("restore replaced current runtime key: %v", err)
	}
	var cipher []byte
	if err := f.database.DB.QueryRow("SELECT token_cipher FROM bots WHERE kind='telegram'").Scan(&cipher); err != nil || !bytes.Equal(cipher, f.liveBot) {
		t.Fatalf("restore replaced current runtime business data: %v", err)
	}
	var revision int
	if err := f.database.DB.QueryRow("SELECT revision FROM settings").Scan(&revision); err != nil || revision != 37 {
		t.Fatalf("restore replaced current runtime settings: revision=%d (%v)", revision, err)
	}
	for name, want := range backupRestoreLiveFiles() {
		got, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Fatalf("restore changed live runtime file %s: %v", name, err)
		}
	}
	for _, name := range []string{"scripts/private-backup-script.py", "log/private-backup-run.log"} {
		if _, err := os.Stat(filepath.Join(f.root, filepath.FromSlash(name))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restore activated archive payload in current runtime: %s (%v)", name, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(f.root, ".backup-preview"))
	if !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		t.Fatalf("restore retained temporary uploads or scratch: %v (%v)", entries, err)
	}
}

func (f backupRestoreFixture) assertReceiptCounts(t *testing.T, wantOperations, wantRequests, wantEvents int) {
	t.Helper()
	for table, want := range map[string]int{"operations": wantOperations, "operation_requests": wantRequests, "operation_events": wantEvents} {
		var got int
		if err := f.database.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&got); err != nil || got != want {
			t.Fatalf("unexpected %s count: got %d, want %d (%v)", table, got, want, err)
		}
	}
}

func (f backupRestoreFixture) receipt(t *testing.T, response *httptest.ResponseRecorder, requestID, state string) (operations.Receipt, json.RawMessage) {
	t.Helper()
	status := http.StatusOK
	if state == "unknown" || state == "running" || state == "accepted" || state == "prepared" {
		status = http.StatusAccepted
	}
	assertAuthCode(t, response, status, "")
	var envelope struct {
		OK        bool            `json:"ok"`
		RequestID string          `json:"request_id"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK || envelope.RequestID != requestID || response.Header().Get("X-Request-ID") != requestID {
		t.Fatalf("incorrect restore response identity: %s (%v)", response.Body.String(), err)
	}
	var receipt operations.Receipt
	if err := json.Unmarshal(envelope.Data, &receipt); err != nil || receipt.State != state || receipt.Kind != "backups.restore" || receipt.ResourceType != "backup_restore" || !isSPAResourceID(receipt.ID, "op_") {
		t.Fatalf("incorrect restore receipt: %s (%v)", envelope.Data, err)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(receipt.Result, &result); err != nil {
		t.Fatalf("invalid restore result json: %v", err)
	}
	var restoreID string
	if err := json.Unmarshal(result["restore_id"], &restoreID); err != nil || restoreID != "restore-"+receipt.ID || receipt.ResourceID == nil || *receipt.ResourceID != restoreID {
		t.Fatalf("restore target identity is not generated from receipt: %s (%v)", receipt.Result, err)
	}
	if string(result["activated"]) != "true" && string(result["activated"]) != "false" {
		t.Fatalf("restore omitted boolean activation state: %s", receipt.Result)
	}
	if state == "succeeded" && string(result["activated"]) != "true" {
		t.Fatalf("succeeded restore must be activated: %s", receipt.Result)
	}
	_, hasPreview := result["preview"]
	if state == "succeeded" || state == "running" && receipt.Code == "restore_restart" {
		if !hasPreview {
			t.Fatalf("staged/succeeded restore must carry preview: %s", receipt.Result)
		}
		var preview backupweb.Preview
		if err := json.Unmarshal(result["preview"], &preview); err != nil {
			t.Fatalf("restore preview differs from archive: %s (%v)", result["preview"], err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(result["preview"], &fields); err != nil || len(fields) != 6 {
			t.Fatalf("restore preview exposes more than the sanitized summary: %s (%v)", result["preview"], err)
		}
	} else if state == "failed" && hasPreview {
		t.Fatalf("failed restore must not carry preview: %s", receipt.Result)
	}
	for _, forbidden := range []string{f.root, f.source, f.manifest.KeySHA256, "secrets/instance.key", "private-backup-script.py", "private-backup-run.log", "synthetic-backup-secret", "synthetic-live-runtime-secret", hex.EncodeToString(f.key), hex.EncodeToString(f.cipher), `"idempotency_key"`, `"principal"`} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Fatalf("restore response leaked private data: %q", forbidden)
		}
	}
	return receipt, envelope.Data
}

func (f backupRestoreFixture) stageDir(receipt operations.Receipt) string {
	name := strings.TrimPrefix("restore-"+receipt.ID, "restore-")
	return filepath.Join(f.root, ".restore-stage-"+name)
}

type backupRestoreUnreadBody struct{ reads int }

func (body *backupRestoreUnreadBody) Read([]byte) (int, error) {
	body.reads++
	return 0, errors.New("restore must not read this body")
}

func (f *backupRestoreFixture) closeLiveForRestore(t *testing.T) {
	t.Helper()
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
}

func (f *backupRestoreFixture) reopenLiveAfterRestore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), f.root)
	if err != nil {
		t.Fatalf("reopen restored database: %v", err)
	}
	f.database = db
	return db
}

func TestBackupRestoreStagesAndActivatesOnRestart(t *testing.T) {
	for _, mode := range []string{"cookie", "bearer"} {
		t.Run(mode, func(t *testing.T) {
			f := newBackupRestoreFixture(t)
			cookie, token, session := apiLoginTest(t, f.handler, mode)
			headers := f.headers(token, 1100)
			if mode == "cookie" {
				delete(headers, "Authorization")
				headers["Cookie"] = cookie.String()
				headers["X-CSRF-Token"] = session.CSRFToken
			} else {
				headers["Origin"] = ""
			}
			restarts := 0
			_ = restarts
			response := f.request(t, backupRestoreURL, bytes.NewReader(f.archive), headers)
			receipt, original := f.receipt(t, response, headers["X-Request-ID"], "running")
			if receipt.Code != "restore_restart" || receipt.RequestID != headers["X-Request-ID"] {
				t.Fatalf("unexpected staged completion evidence: %+v", receipt)
			}
			stage := f.stageDir(receipt)
			for name, want := range map[string][]byte{"scripts/private-backup-script.py": []byte("print('synthetic-private-script-content')"), "log/private-backup-run.log": []byte("synthetic-private-log-content"), "secrets/instance.key": f.key} {
				got, err := os.ReadFile(filepath.Join(stage, filepath.FromSlash(name)))
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("staged restore lost %s: %v", name, err)
				}
			}
			f.assertRuntimeUnchanged(t)
			f.assertReceiptCounts(t, 1, 1, 4)
			for step := 0; step < 3; step++ {
				if step == 2 {
					headers["X-Request-ID"] = strings.Repeat("a", 32)
				}
				body := &backupRestoreUnreadBody{}
				replay := f.request(t, backupRestoreURL, body, headers)
				_, raw := f.receipt(t, replay, headers["X-Request-ID"], "running")
				if body.reads != 0 || !bytes.Equal(raw, original) {
					t.Fatalf("replay read the body or changed original receipt: reads=%d, got %s, want %s", body.reads, raw, original)
				}
			}
			f.assertReceiptCounts(t, 1, 2, 4)
			for _, path := range []string{"operations/" + receipt.ID, "operations/by-request/" + receipt.RequestID, "operations/by-request/" + headers["X-Request-ID"]} {
				query := authRequest(t, f.handler, http.MethodGet, "http://example.test/api/v1/"+path, "", headers)
				assertAuthCode(t, query, http.StatusOK, "")
				var envelope struct {
					Data json.RawMessage `json:"data"`
				}
				if err := json.Unmarshal(query.Body.Bytes(), &envelope); err != nil || !bytes.Equal(envelope.Data, original) {
					t.Fatalf("receipt recovery did not return original evidence: %s (%v)", query.Body.String(), err)
				}
			}
			changed := make(map[string]string, len(headers))
			for name, value := range headers {
				changed[name] = value
			}
			changed["X-Backup-SHA256"] = strings.Repeat("0", 64)
			for _, requestID := range []string{receipt.RequestID, strings.Repeat("b", 32)} {
				changed["X-Request-ID"] = requestID
				body := &backupRestoreUnreadBody{}
				assertAuthCode(t, f.request(t, backupRestoreURL, body, changed), http.StatusConflict, "idempotency_conflict")
				if body.reads != 0 {
					t.Fatal("digest conflict read upload body")
				}
			}

			// Now simulate the automatic restart that activates the staged data.
			pending, err := store.LoadPendingBusinessRestore(t.Context(), f.root)
			if err != nil || pending == nil {
				t.Fatalf("missing pending marker: %v", err)
			}
			f.closeLiveForRestore(t)
			applied, err := store.ApplyPendingBusinessRestore(t.Context(), f.root)
			if err != nil || applied == nil || applied.ApplyErr != "" {
				t.Fatalf("apply failed: %+v (%v)", applied, err)
			}
			reopened := f.reopenLiveAfterRestore(t)
			ops := operations.New(reopened)
			if err := backupweb.FinalizeRestore(t.Context(), f.root, ops, applied); err != nil {
				t.Fatalf("finalize err: %v", err)
			}

			final, err := ops.ByRequest(t.Context(), pending.Principal, receipt.RequestID)
			if err != nil || final.State != "succeeded" {
				t.Fatalf("final receipt after restart: %+v (%v)", final, err)
			}
			if _, err := json.Marshal(final.Result); err != nil {
				t.Fatal(err)
			}
			var finalResult map[string]json.RawMessage
			_ = json.Unmarshal(final.Result, &finalResult)
			if string(finalResult["activated"]) != "true" {
				t.Fatalf("final receipt must report activated=true: %s", final.Result)
			}

			// Live database now holds the backup's secret and instance key, and
			// scripts directory was replaced from the archive.
			var cipher []byte
			if err := reopened.DB.QueryRow("SELECT token_cipher FROM bots WHERE kind='telegram'").Scan(&cipher); err != nil {
				t.Fatal(err)
			}
			secret, secretErr := reopened.OpenSecret("bots", "telegram", "token", cipher)
			if secretErr != nil || string(secret) != "synthetic-backup-secret" || !bytes.Equal(cipher, f.cipher) {
				t.Fatalf("restored secret mismatch: %q (%v)", secret, secretErr)
			}
			liveKey, _ := os.ReadFile(filepath.Join(f.root, "secrets", "instance.key"))
			if !bytes.Equal(liveKey, f.key) {
				t.Fatal("live instance key was not replaced by backup key")
			}
			if data, err := os.ReadFile(filepath.Join(f.root, "scripts", "private-backup-script.py")); err != nil || string(data) != "print('synthetic-private-script-content')" {
				t.Fatalf("backup script not activated: %q (%v)", data, err)
			}
			if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging directory not cleaned after activation: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.root, ".fls-go-restore-apply.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pending restore marker not cleared: %v", err)
			}
		})
	}
}

func TestBackupRestoreWrongDigestAndInvalidArchiveNeverPublishOrRepeat(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	for i, test := range []struct {
		name    string
		archive []byte
		digest  string
	}{
		{"wrong-digest", f.archive, strings.Repeat("0", 64)},
		{"invalid-archive-with-correct-digest", []byte("not a backup archive, despite matching its digest"), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			headers := f.headers(token, 1200+i)
			headers["X-Backup-SHA256"] = test.digest
			if test.digest == "" {
				digest := sha256.Sum256(test.archive)
				headers["X-Backup-SHA256"] = hex.EncodeToString(digest[:])
			}
			response := f.request(t, backupRestoreURL, bytes.NewReader(test.archive), headers)
			receipt, original := f.receipt(t, response, headers["X-Request-ID"], "failed")
			if receipt.Code != "backup_restore_failed" || len(receipt.Events) != 4 {
				t.Fatalf("invalid upload omitted terminal failure evidence: %+v", receipt)
			}
			pending, err := store.LoadPendingBusinessRestore(t.Context(), f.root)
			if err != nil || pending != nil {
				t.Fatalf("invalid upload persisted pending marker: %+v %v", pending, err)
			}
			body := &backupRestoreUnreadBody{}
			_, raw := f.receipt(t, f.request(t, backupRestoreURL, body, headers), headers["X-Request-ID"], "failed")
			if body.reads != 0 || !bytes.Equal(raw, original) {
				t.Fatal("failed original-key replay repeated upload or changed evidence")
			}
			f.assertReceiptCounts(t, i+1, i+1, 4*(i+1))
		})
	}
}

func TestBackupRestoreGuardsRejectBeforeReadingOrClaiming(t *testing.T) {
	f := newBackupRestoreFixture(t)
	cookie, _, session := apiLoginTest(t, f.handler, "cookie")
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	for _, test := range []struct {
		name   string
		suffix string
		change func(http.Header)
		status int
		code   string
	}{
		{"no-auth", "", func(h http.Header) { h.Del("Authorization") }, 401, "unauthenticated"},
		{"invalid-bearer-no-cookie-fallback", "", func(h http.Header) { h.Set("Authorization", "Bearer invalid"); h.Set("Cookie", cookie.String()) }, 401, "unauthenticated"},
		{"cookie-missing-csrf", "", func(h http.Header) { h.Del("Authorization"); h.Set("Cookie", cookie.String()) }, 403, "csrf_failed"},
		{"cookie-wrong-csrf", "", func(h http.Header) {
			h.Del("Authorization")
			h.Set("Cookie", cookie.String())
			h.Set("X-CSRF-Token", strings.Repeat("0", 64))
		}, 403, "csrf_failed"},
		{"cookie-missing-origin", "", func(h http.Header) {
			h.Del("Authorization")
			h.Set("Cookie", cookie.String())
			h.Set("X-CSRF-Token", session.CSRFToken)
			h.Del("Origin")
		}, 403, "csrf_failed"},
		{"cookie-hostile-origin", "", func(h http.Header) {
			h.Del("Authorization")
			h.Set("Cookie", cookie.String())
			h.Set("X-CSRF-Token", session.CSRFToken)
			h.Set("Origin", "http://hostile.test")
		}, 403, "csrf_failed"},
		{"cookie-cross-site", "", func(h http.Header) {
			h.Del("Authorization")
			h.Set("Cookie", cookie.String())
			h.Set("X-CSRF-Token", session.CSRFToken)
			h.Set("Sec-Fetch-Site", "cross-site")
		}, 403, "csrf_failed"},
		{"missing-request-id", "", func(h http.Header) { h.Del("X-Request-ID") }, 400, "invalid_request_id"},
		{"invalid-request-id", "", func(h http.Header) { h.Set("X-Request-ID", strings.Repeat("A", 32)) }, 400, "invalid_request_id"},
		{"duplicate-request-id", "", func(h http.Header) { h.Add("X-Request-ID", h.Get("X-Request-ID")) }, 400, "invalid_request_id"},
		{"missing-idempotency-key", "", func(h http.Header) { h.Del("Idempotency-Key") }, 400, "invalid_request_id"},
		{"invalid-idempotency-key", "", func(h http.Header) { h.Set("Idempotency-Key", "not-an-id") }, 400, "invalid_request_id"},
		{"duplicate-idempotency-key", "", func(h http.Header) { h.Add("Idempotency-Key", h.Get("Idempotency-Key")) }, 400, "invalid_request_id"},
		{"missing-confirmation", "", func(h http.Header) { h.Del("X-Confirm-Restore") }, 400, "invalid_request"},
		{"wrong-confirmation", "", func(h http.Header) { h.Set("X-Confirm-Restore", "activate-current-root") }, 400, "invalid_request"},
		{"duplicate-confirmation", "", func(h http.Header) { h.Add("X-Confirm-Restore", h.Get("X-Confirm-Restore")) }, 400, "invalid_request"},
		{"missing-digest", "", func(h http.Header) { h.Del("X-Backup-SHA256") }, 400, "invalid_request"},
		{"invalid-digest", "", func(h http.Header) { h.Set("X-Backup-SHA256", "not-a-digest") }, 400, "invalid_request"},
		{"short-digest", "", func(h http.Header) { h.Set("X-Backup-SHA256", strings.Repeat("0", 63)) }, 400, "invalid_request"},
		{"uppercase-digest", "", func(h http.Header) { h.Set("X-Backup-SHA256", strings.Repeat("A", 64)) }, 400, "invalid_request"},
		{"duplicate-digest", "", func(h http.Header) { h.Add("X-Backup-SHA256", h.Get("X-Backup-SHA256")) }, 400, "invalid_request"},
		{"missing-media", "", func(h http.Header) { h.Del("Content-Type") }, 400, "invalid_request"},
		{"json-media", "", func(h http.Header) { h.Set("Content-Type", "application/json") }, 400, "invalid_request"},
		{"multipart-media", "", func(h http.Header) { h.Set("Content-Type", "multipart/form-data; boundary=archive") }, 400, "invalid_request"},
		{"malformed-media", "", func(h http.Header) { h.Set("Content-Type", `application/zip; invalid="`) }, 400, "invalid_request"},
		{"duplicate-media", "", func(h http.Header) { h.Add("Content-Type", "application/zip") }, 400, "invalid_request"},
		{"query", "?unexpected=1", nil, 400, "invalid_request"},
		{"caller-target-query", "?target=/private/runtime", nil, 400, "invalid_request"},
		{"empty-query", "?", nil, 400, "invalid_request"},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := &backupRestoreUnreadBody{}
			response := f.request(t, backupRestoreURL+test.suffix, body, f.headers(token, 1300), func(r *http.Request) {
				if test.change != nil {
					test.change(r.Header)
				}
			})
			assertAuthCode(t, response, test.status, test.code)
			if body.reads != 0 {
				t.Fatalf("invalid restore request read body %d times", body.reads)
			}
			f.assertReceiptCounts(t, 0, 0, 0)
		})
	}
	// A rejected request must leave the shared upload slot available.
	headers := f.headers(token, 1300)
	f.receipt(t, f.request(t, backupRestoreURL, bytes.NewReader(f.archive), headers), headers["X-Request-ID"], "running")
}

func TestBackupRestoreSharedCapacityRejectsBeforeReadingOrClaiming(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	release, err := f.service.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer release()
		body := &backupRestoreUnreadBody{}
		response := f.request(t, backupRestoreURL, body, f.headers(token, 1400))
		assertAuthCode(t, response, http.StatusTooManyRequests, "backup_preview_busy")
		if response.Header().Get("Retry-After") != "5" || body.reads != 0 {
			t.Fatal("busy restore read body or omitted bounded retry guidance")
		}
		f.assertReceiptCounts(t, 0, 0, 0)
	}()
	headers := f.headers(token, 1400)
	f.receipt(t, f.request(t, backupRestoreURL, bytes.NewReader(f.archive), headers), headers["X-Request-ID"], "running")
}

type backupRestoreBeforeRead struct {
	reader *bytes.Reader
	once   func()
}

func (body *backupRestoreBeforeRead) Read(data []byte) (int, error) {
	if body.once != nil {
		callback := body.once
		body.once = nil
		callback()
	}
	return body.reader.Read(data)
}

func TestBackupRestoreRestagesOverLeftoverStage(t *testing.T) {
	f := newBackupRestoreFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	headers := f.headers(token, 1500)
	var stage string
	body := &backupRestoreBeforeRead{reader: bytes.NewReader(f.archive), once: func() {
		var id string
		if err := f.database.DB.QueryRow("SELECT id FROM operations WHERE state='running'").Scan(&id); err != nil {
			t.Fatal("restore read upload before durable claim", err)
		}
		stage = filepath.Join(f.root, store.RestoreStageName("restore-"+id))
		if err := os.MkdirAll(stage, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stage, "stale-from-crash"), []byte("leftover"), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	receipt, _ := f.receipt(t, f.request(t, backupRestoreURL, body, headers), headers["X-Request-ID"], "running")
	if stage != f.stageDir(receipt) {
		t.Fatal("unexpected stage path")
	}
	if _, err := os.Stat(filepath.Join(stage, "stale-from-crash")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging content was not cleaned: %v", err)
	}
}
