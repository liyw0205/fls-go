package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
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

const backupPreviewURL = "http://example.test/api/v1/backups/preview"

type backupHTTPFixture struct {
	handler  http.Handler
	service  *backupweb.Service
	database *store.Store
	root     string
	source   string
	archive  []byte
	manifest store.BusinessBackup
	key      []byte
	cipher   []byte
}

func newBackupHTTPFixture(t *testing.T) backupHTTPFixture {
	t.Helper()
	ctx := context.Background()
	source := t.TempDir()
	sourceDB, err := store.Open(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sourceDB.Close() })
	cipher, err := sourceDB.SealSecret("bots", "telegram", "token", []byte("synthetic-backup-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sourceDB.DB.ExecContext(ctx, "UPDATE bots SET token_cipher=? WHERE kind='telegram'", cipher); err != nil {
		t.Fatal(err)
	}
	if err := sourceDB.Close(); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"scripts", "log"} {
		if err := os.Mkdir(filepath.Join(source, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		"scripts/private-backup-script.py": "print('synthetic-private-script-content')",
		"log/private-backup-run.log":       "synthetic-private-log-content",
	} {
		if err := os.WriteFile(filepath.Join(source, filepath.FromSlash(path)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	archivePath := filepath.Join(t.TempDir(), "private-business-backup.zip")
	manifest, err := store.CreateBusinessBackup(ctx, source, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(source, "secrets", "instance.key"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	service, err := backupweb.New(root)
	if err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	fixture := backupHTTPFixture{
		handler: NewRouter("backup-test", time.Now(), account, receipts, Services{Backup: service}),
		service: service, database: database, root: root, source: source,
		archive: archive, manifest: manifest, key: key, cipher: cipher,
	}
	fixture.assertReadOnly(t)
	return fixture
}

type backupUploadPart struct {
	name, filename string
	content        []byte
}

func backupMultipart(t *testing.T, parts ...backupUploadPart) (string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, part := range parts {
		var target io.Writer
		var err error
		if part.filename == "" {
			target, err = writer.CreateFormField(part.name)
		} else {
			target, err = writer.CreateFormFile(part.name, part.filename)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := target.Write(part.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.String(), writer.FormDataContentType()
}

func (f backupHTTPFixture) upload(t *testing.T, target, body, contentType string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	requestHeaders := map[string]string{"Content-Type": contentType}
	for name, value := range headers {
		requestHeaders[name] = value
	}
	response := authRequest(t, f.handler, http.MethodPost, target, body, requestHeaders)
	f.assertReadOnly(t)
	return response
}

func (f backupHTTPFixture) assertReadOnly(t *testing.T) {
	t.Helper()
	var count int
	if err := f.database.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("preview created operation receipts: count=%d (%v)", count, err)
	}
	entries, err := os.ReadDir(filepath.Join(f.root, ".backup-preview"))
	if !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		t.Fatalf("preview retained temporary uploads: %v (%v)", entries, err)
	}
	for _, path := range []string{"scripts/private-backup-script.py", "log/private-backup-run.log"} {
		if _, err := os.Stat(filepath.Join(f.root, filepath.FromSlash(path))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preview extracted %s into runtime: %v", path, err)
		}
	}
	var cipher []byte
	if err := f.database.DB.QueryRow("SELECT token_cipher FROM bots WHERE kind='telegram'").Scan(&cipher); err != nil || len(cipher) != 0 {
		t.Fatalf("preview imported business secrets: ciphertext bytes=%d (%v)", len(cipher), err)
	}
}

func (f backupHTTPFixture) assertSanitized(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	assertAuthCode(t, response, http.StatusOK, "")
	var envelope struct {
		OK   bool                       `json:"ok"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		t.Fatalf("invalid preview envelope: %s (%v)", response.Body.String(), err)
	}
	want := map[string]any{
		"format_version": f.manifest.FormatVersion, "created_at": f.manifest.CreatedAt,
		"schema_version": f.manifest.SchemaVersion, "total_bytes": f.manifest.TotalBytes,
		"entry_count": len(f.manifest.Entries),
		"contents":    store.BackupContents(f.manifest),
	}
	if len(envelope.Data) != len(want) {
		t.Fatalf("preview must expose exactly six summary fields: %s", response.Body.String())
	}
	for field, value := range want {
		expected, err := json.Marshal(value)
		if err != nil || !bytes.Equal(envelope.Data[field], expected) {
			t.Fatalf("incorrect summary field %s: got %s, want %s (%v)", field, envelope.Data[field], expected, err)
		}
	}
	for _, forbidden := range []string{
		`"key_sha256"`, `"entries"`, `"path"`, f.manifest.KeySHA256, f.root, f.source,
		"secrets/instance.key", "private-business-backup.zip", "private-backup-script.py", "private-backup-run.log",
		"synthetic-backup-secret", "synthetic-private-script-content", "synthetic-private-log-content", apiCredential,
		hex.EncodeToString(f.key), base64.StdEncoding.EncodeToString(f.key),
		hex.EncodeToString(f.cipher), base64.StdEncoding.EncodeToString(f.cipher),
	} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Fatalf("preview leaked private archive data: %q", forbidden)
		}
	}
}

func TestBackupPreviewSanitizedCookieAndBearerWithoutOperations(t *testing.T) {
	f := newBackupHTTPFixture(t)
	body, contentType := backupMultipart(t, backupUploadPart{"archive", "private-business-backup.zip", f.archive})
	cookie, _, session := apiLoginTest(t, f.handler, "cookie")
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	for _, test := range []struct {
		name    string
		headers map[string]string
	}{
		{"cookie-with-origin-and-csrf", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}},
		{"bearer-without-origin-csrf-or-operation-headers", map[string]string{"Authorization": "Bearer " + token, "Origin": ""}},
		{"bearer-with-operation-headers", writeHeaders(token, 980)},
		{"repeated-preview-with-same-operation-headers", writeHeaders(token, 980)},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := f.upload(t, backupPreviewURL, body, contentType, test.headers)
			f.assertSanitized(t, response)
			for _, credential := range []string{cookie.Value, token, session.CSRFToken} {
				if strings.Contains(response.Body.String(), credential) {
					t.Fatal("preview exposed authentication credentials")
				}
			}
		})
	}
}

func TestBackupPreviewRequiresAuthenticationAndCookieCSRFOrigin(t *testing.T) {
	f := newBackupHTTPFixture(t)
	body, contentType := backupMultipart(t, backupUploadPart{"archive", "backup.zip", f.archive})
	cookie, _, session := apiLoginTest(t, f.handler, "cookie")
	for _, test := range []struct {
		name    string
		headers map[string]string
		status  int
		code    string
	}{
		{"no-auth", nil, http.StatusUnauthorized, "unauthenticated"},
		{"invalid-bearer-does-not-fall-back-to-cookie", map[string]string{"Cookie": cookie.String(), "Authorization": "Bearer invalid"}, http.StatusUnauthorized, "unauthenticated"},
		{"missing-csrf", map[string]string{"Cookie": cookie.String()}, http.StatusForbidden, "csrf_failed"},
		{"wrong-csrf", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": strings.Repeat("0", 64)}, http.StatusForbidden, "csrf_failed"},
		{"missing-origin", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken, "Origin": ""}, http.StatusForbidden, "csrf_failed"},
		{"hostile-origin", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken, "Origin": "http://hostile.test"}, http.StatusForbidden, "csrf_failed"},
		{"null-origin", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken, "Origin": "null"}, http.StatusForbidden, "csrf_failed"},
		{"cross-site", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken, "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden, "csrf_failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := f.upload(t, backupPreviewURL, body, contentType, test.headers)
			assertAuthCode(t, response, test.status, test.code)
		})
	}
}

func TestBackupPreviewRejectsMalformedMultipartExtraPartsAndQueries(t *testing.T) {
	f := newBackupHTTPFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	body, contentType := backupMultipart(t, backupUploadPart{"archive", "backup.zip", f.archive})
	tests := []struct{ name, target, body, contentType string }{
		{"json", backupPreviewURL, `{}`, "application/json"},
		{"missing-content-type", backupPreviewURL, body, ""},
		{"malformed-content-type", backupPreviewURL, body, `multipart/form-data; boundary="`},
		{"missing-boundary", backupPreviewURL, body, "multipart/form-data"},
		{"wrong-boundary", backupPreviewURL, body, "multipart/form-data; boundary=not-the-upload-boundary"},
		{"malformed-body", backupPreviewURL, "not multipart", contentType},
		{"query", backupPreviewURL + "?unexpected=1", body, contentType},
		{"archive-path-query", backupPreviewURL + "?archive_path=/private/backup.zip", body, contentType},
		{"empty-query", backupPreviewURL + "?", body, contentType},
	}
	for _, test := range []struct {
		name  string
		parts []backupUploadPart
	}{
		{"empty-multipart", nil},
		{"wrong-field", []backupUploadPart{{"file", "backup.zip", f.archive}}},
		{"missing-filename", []backupUploadPart{{"archive", "", f.archive}}},
		{"form-before-archive", []backupUploadPart{{"unexpected", "", []byte("value")}, {"archive", "backup.zip", f.archive}}},
		{"extra-form", []backupUploadPart{{"archive", "backup.zip", f.archive}, {"unexpected", "", []byte("value")}}},
		{"extra-file", []backupUploadPart{{"archive", "backup.zip", f.archive}, {"unexpected", "second.zip", f.archive}}},
		{"duplicate-archive", []backupUploadPart{{"archive", "backup.zip", f.archive}, {"archive", "second.zip", f.archive}}},
	} {
		upload, media := backupMultipart(t, test.parts...)
		tests = append(tests, struct{ name, target, body, contentType string }{test.name, backupPreviewURL, upload, media})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := f.upload(t, test.target, test.body, test.contentType, map[string]string{"Authorization": "Bearer " + token})
			assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
		})
	}
	// Every rejected request must release the preview slot for a subsequent upload.
	f.assertSanitized(t, f.upload(t, backupPreviewURL, body, contentType, map[string]string{"Authorization": "Bearer " + token}))
}

func TestBackupPreviewBusyAndInvalidArchiveCleanUp(t *testing.T) {
	f := newBackupHTTPFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	body, contentType := backupMultipart(t, backupUploadPart{"archive", "backup.zip", f.archive})
	t.Run("held-capacity", func(t *testing.T) {
		release, err := f.service.Acquire()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		response := f.upload(t, backupPreviewURL, body, contentType, headers)
		assertAuthCode(t, response, http.StatusTooManyRequests, "backup_preview_busy")
		if response.Header().Get("Retry-After") != "5" {
			t.Fatal("busy preview omitted bounded retry guidance")
		}
	})
	for _, test := range []struct {
		name    string
		archive []byte
	}{
		{"empty-file", nil},
		{"not-a-zip", []byte(strings.Repeat("not a backup archive", 4))},
		{"truncated-zip", f.archive[:len(f.archive)/2]},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalidBody, media := backupMultipart(t, backupUploadPart{"archive", "backup.zip", test.archive})
			response := f.upload(t, backupPreviewURL, invalidBody, media, headers)
			assertAuthCode(t, response, http.StatusUnprocessableEntity, "invalid_backup")
			if _, err := os.Stat(filepath.Join(f.root, ".backup-preview")); err != nil {
				t.Fatalf("invalid archive did not exercise temporary upload cleanup: %v", err)
			}
		})
	}
	f.assertSanitized(t, f.upload(t, backupPreviewURL, body, contentType, headers))
}

func TestBackupPreviewRejectsDuplicateContentTypeAndOversizedDeclaredBody(t *testing.T) {
	f := newBackupHTTPFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	body, contentType := backupMultipart(t, backupUploadPart{"archive", "backup.zip", f.archive})
	for _, test := range []struct {
		name              string
		duplicateType     bool
		declaredBodyBytes int64
		status            int
		code              string
	}{
		{"duplicate-content-type", true, int64(len(body)), http.StatusBadRequest, "invalid_request"},
		{"oversized-declared-body", false, backupweb.MaxUploadBytes + (1 << 20) + 1, http.StatusRequestEntityTooLarge, "body_too_large"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, backupPreviewURL, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Content-Type", contentType)
			if test.duplicateType {
				request.Header.Add("Content-Type", contentType)
			}
			request.ContentLength = test.declaredBodyBytes
			response := httptest.NewRecorder()
			f.handler.ServeHTTP(response, request)
			assertAuthCode(t, response, test.status, test.code)
			f.assertReadOnly(t)
		})
	}
	f.assertSanitized(t, f.upload(t, backupPreviewURL, body, contentType, map[string]string{"Authorization": "Bearer " + token}))
}
