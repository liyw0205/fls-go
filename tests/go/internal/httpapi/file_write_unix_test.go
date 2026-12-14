//go:build linux || android

package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func fileWriteRouter(t *testing.T) (http.Handler, *files.Service, *store.Store, string) {
	h, s, db, root, _ := configWriteRouter(t)
	return h, s, db, root
}

func configWriteRouter(t *testing.T) (http.Handler, *files.Service, *store.Store, string, *tasks.Service) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a, err := auth.New(t.Context(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetupAccount(t.Context(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := files.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ops := operations.New(db)
	w := files.NewWriter(db, ops, s)
	t.Cleanup(func() { w.Close() })
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.RegisterPreview(); err != nil {
		t.Fatal(err)
	}
	taskService := tasks.New(db, ops)
	taskService.SetRunCoordinator(&configWriteCoordinator{})
	return NewRouter("write-test", time.Now(), a, ops, Services{Files: s, Writer: w, Tasks: taskService}), s, db, root, taskService
}

func fileWriteBody(t *testing.T, s *files.Service, root, content string) string {
	t.Helper()
	fileFixture(t, root, "content", []byte("original"))
	before, err := s.Inspect(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]string{"path": "content", "content": content, "expected_version": before.Version})
	return string(data)
}

func fileWritePayload(t *testing.T, r *httptest.ResponseRecorder) (operations.Receipt, bool) {
	t.Helper()
	var payload struct {
		Data           operations.Receipt `json:"data"`
		CleanupPending bool               `json:"cleanup_pending"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &payload); err != nil || payload.Data.ID == "" {
		t.Fatal(r.Body.String(), err)
	}
	if r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("X-Request-ID") == "" {
		t.Fatal("write cache/identity headers drift")
	}
	return payload.Data, payload.CleanupPending
}

func TestScriptCreateHTTPStrictPreviewOriginalReceiptAndVerify(t *testing.T) {
	h, _, db, root := fileWriteRouter(t)
	url := "http://example.test/api/v1/scripts/file"
	body := `{"path":"created.py","content":"private creation"}`
	assertAuthCode(t, authRequest(t, h, "POST", url, body, nil), 401, "unauthenticated")
	cookie, _, csrf := apiLoginTest(t, h, "cookie")
	headers := map[string]string{"Cookie": cookie.String(), "X-Request-ID": strings.Repeat("1", 32), "Idempotency-Key": strings.Repeat("1", 32)}
	assertAuthCode(t, authRequest(t, h, "POST", url, body, headers), 403, "csrf_failed")
	headers["Origin"], headers["X-CSRF-Token"] = "http://example.test", csrf.CSRFToken
	for _, input := range []string{`{}`, `{"path":"created.py"}`, `{"path":"created.py","content":null}`, `{"path":"created.py","content":"a","path":"other"}`, `{"path":"created.py","content":"a","expected_version":"x"}`, `{"path":"../outside","content":"a"}`} {
		assertAuthCode(t, authRequest(t, h, "POST", url, input, headers), 400, "invalid_request")
	}
	assertAuthCode(t, authRequest(t, h, "POST", url+"?", body, headers), 400, "invalid_request")
	hash := sha256.Sum256([]byte("private creation"))
	options := fmt.Sprintf(`{"path":"created.py","content_sha256":"%s","size":16}`, hex.EncodeToString(hash[:]))
	for _, invalid := range []string{strings.Replace(options, `,"size":16`, "", 1), strings.Replace(options, `"size":16`, `"size":null`, 1), strings.Replace(options, `"size":16`, `"size":16,"extra":true`, 1)} {
		assertAuthCode(t, authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", `{"kind":"scripts.create","options":`+invalid+`}`, headers), 400, "invalid_request")
	}
	r := authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", `{"kind":"scripts.create","options":`+options+`}`, headers)
	assertAuthCode(t, r, 200, "")
	var preview struct {
		Data operations.Preview `json:"data"`
	}
	if json.Unmarshal(r.Body.Bytes(), &preview) != nil || preview.Data.ConfirmationToken == "" || strings.Contains(r.Body.String(), "private creation") {
		t.Fatal("creation preview leaked text or omitted confirmation", r.Body.String())
	}
	input := map[string]string{"path": "created.py", "content": "changed", "confirmation_token": preview.Data.ConfirmationToken}
	encoded, _ := json.Marshal(input)
	assertAuthCode(t, authRequest(t, h, "POST", url, string(encoded), headers), 409, "confirmation_required")
	input["content"] = "private creation"
	encoded, _ = json.Marshal(input)
	r = authRequest(t, h, "POST", url, string(encoded), headers)
	assertAuthCode(t, r, 200, "")
	receipt, cleanup := fileWritePayload(t, r)
	if receipt.Kind != "scripts.create" || receipt.State != "succeeded" || receipt.IntentHash != preview.Data.IntentHash || cleanup || strings.Contains(r.Body.String(), input["content"]) {
		t.Fatal("creation receipt drift", r.Body.String())
	}
	if err := os.Remove(filepath.Join(root, "scripts", "created.py")); err != nil {
		t.Fatal(err)
	}
	r = authRequest(t, h, "POST", url, string(encoded), headers)
	replay, _ := fileWritePayload(t, r)
	if replay.ID != receipt.ID || replay.Version != receipt.Version {
		t.Fatal("creation replay changed the original", replay)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "created.py")); !os.IsNotExist(err) {
		t.Fatal("creation replay recreated the missing file", err)
	}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("2", 32), strings.Repeat("2", 32)
	r = authRequest(t, h, "POST", "http://example.test/api/v1/operations/"+receipt.ID+"/reconcile", fmt.Sprintf(`{"expected_version":"%s","action":"verify"}`, receipt.Version), headers)
	assertAuthCode(t, r, 200, "")
	audit, _ := fileWritePayload(t, r)
	var verified files.ReconcileResult
	if audit.Kind != "operations.reconcile" || json.Unmarshal(audit.Result, &verified) != nil || verified.Operation.ID != receipt.ID || verified.Operation.Version != receipt.Version || verified.CleanupPending {
		t.Fatal("terminal creation audit rewrote the original", audit)
	}
	if _, err := db.DB.Exec(`CREATE TRIGGER reject_create_success BEFORE UPDATE ON operations WHEN NEW.kind='scripts.create' AND NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("3", 32), strings.Repeat("3", 32)
	r = authRequest(t, h, "POST", url, `{"path":"unknown.py","content":""}`, headers)
	assertAuthCode(t, r, 202, "file_create_unknown")
	unknown, _ := fileWritePayload(t, r)
	if unknown.State != "unknown" || unknown.Kind != "scripts.create" {
		t.Fatal(unknown)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_create_success"); err != nil {
		t.Fatal(err)
	}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("4", 32), strings.Repeat("4", 32)
	r = authRequest(t, h, "POST", "http://example.test/api/v1/operations/"+unknown.ID+"/reconcile", fmt.Sprintf(`{"expected_version":"%s","action":"verify"}`, unknown.Version), headers)
	assertAuthCode(t, r, 200, "")
	audit, _ = fileWritePayload(t, r)
	if json.Unmarshal(audit.Result, &verified) != nil || verified.Operation.State != "succeeded" || verified.CleanupPending {
		t.Fatal("creation HTTP verification was not routed to the file writer", audit)
	}
}

func TestScriptDirectoryCreateHTTPPreviewReplayConflictAndVerify(t *testing.T) {
	h, _, db, root := fileWriteRouter(t)
	base := "http://example.test/api/v1/scripts/directory"
	body := `{"path":"created"}`
	assertAuthCode(t, authRequest(t, h, "POST", base, body, nil), 401, "unauthenticated")
	cookie, _, csrf := apiLoginTest(t, h, "cookie")
	headers := map[string]string{"Cookie": cookie.String(), "X-Request-ID": strings.Repeat("5", 32), "Idempotency-Key": strings.Repeat("5", 32)}
	assertAuthCode(t, authRequest(t, h, "POST", base, body, headers), 403, "csrf_failed")
	headers["Origin"], headers["X-CSRF-Token"] = "http://example.test", csrf.CSRFToken
	for _, invalid := range []string{`{}`, `{"path":null}`, `{"path":"../outside"}`, `{"path":"created","unexpected":true}`, `{"path":"created","path":"other"}`, `{"path":"created","confirmation_token":null}`} {
		assertAuthCode(t, authRequest(t, h, "POST", base, invalid, headers), 400, "invalid_request")
	}
	assertAuthCode(t, authRequest(t, h, "POST", base+"?", body, headers), 400, "invalid_request")

	r := authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", `{"kind":"scripts.directory.create","options":{"path":"created"}}`, headers)
	assertAuthCode(t, r, 200, "")
	var preview struct {
		Data operations.Preview `json:"data"`
	}
	if json.Unmarshal(r.Body.Bytes(), &preview) != nil || preview.Data.ConfirmationToken == "" || preview.Data.Kind != "scripts.directory.create" {
		t.Fatal("directory preview omitted confirmation", r.Body.String())
	}
	for _, invalidPreview := range []string{
		`{"kind":"scripts.directory.create","options":{"path":"created","extra":true}}`,
		`{"kind":"scripts.directory.create","targets":["task-1"],"options":{"path":"created"}}`,
	} {
		assertAuthCode(t, authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", invalidPreview, headers), 400, "invalid_request")
	}
	requestBody, _ := json.Marshal(map[string]string{"path": "created", "confirmation_token": preview.Data.ConfirmationToken})
	assertAuthCode(t, authRequest(t, h, "POST", base, `{"path":"other","confirmation_token":"`+preview.Data.ConfirmationToken+`"}`, headers), 409, "confirmation_required")
	r = authRequest(t, h, "POST", base, string(requestBody), headers)
	assertAuthCode(t, r, 200, "")
	receipt, cleanup := fileWritePayload(t, r)
	if receipt.Kind != "scripts.directory.create" || receipt.State != "succeeded" || cleanup || strings.Contains(r.Body.String(), root) {
		t.Fatal("directory create receipt drift or leaked filesystem root", r.Body.String())
	}
	created := filepath.Join(root, "scripts", "created")
	info, err := os.Stat(created)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("directory was not created privately", info, err)
	}
	if err := os.Remove(created); err != nil {
		t.Fatal(err)
	}
	r = authRequest(t, h, "POST", base, string(requestBody), headers)
	replay, _ := fileWritePayload(t, r)
	if replay.ID != receipt.ID || replay.Version != receipt.Version {
		t.Fatal("directory replay changed original receipt", replay)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatal("replay recreated the removed directory", err)
	}

	if _, err := db.DB.Exec(`CREATE TRIGGER reject_directory_success BEFORE UPDATE ON operations WHEN NEW.kind='scripts.directory.create' AND NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	unknownID := strings.Repeat("6", 32)
	headers["X-Request-ID"], headers["Idempotency-Key"] = unknownID, unknownID
	unknownBody := `{"path":"published-before-commit"}`
	r = authRequest(t, h, "POST", base, unknownBody, headers)
	assertAuthCode(t, r, 202, "directory_create_unknown")
	unknown, _ := fileWritePayload(t, r)
	if unknown.State != "unknown" || unknown.Kind != "scripts.directory.create" {
		t.Fatal("directory did not retain unknown original", unknown)
	}
	if _, err := db.DB.Exec("DROP TRIGGER reject_directory_success"); err != nil {
		t.Fatal(err)
	}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("7", 32), strings.Repeat("7", 32)
	r = authRequest(t, h, "POST", "http://example.test/api/v1/operations/"+unknown.ID+"/reconcile", fmt.Sprintf(`{"expected_version":"%s","action":"verify"}`, unknown.Version), headers)
	assertAuthCode(t, r, 200, "")
	audit, pending := fileWritePayload(t, r)
	var verified files.ReconcileResult
	if pending || json.Unmarshal(audit.Result, &verified) != nil || verified.Operation.ID != unknown.ID || verified.Operation.State != "succeeded" || verified.CleanupPending {
		t.Fatal("directory verification did not return original evidence", audit, pending)
	}
	var occupied int
	if err := db.DB.QueryRow("SELECT count(*) FROM script_directories WHERE operation_id=?", unknown.ID).Scan(&occupied); err != nil || occupied != 0 {
		t.Fatal("verified directory path claim was not released", occupied, err)
	}

	conflictID := strings.Repeat("8", 32)
	headers["X-Request-ID"], headers["Idempotency-Key"] = conflictID, conflictID
	previewBody := `{"kind":"scripts.directory.create","options":{"path":"published-before-commit"}}`
	r = authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", previewBody, headers)
	assertAuthCode(t, r, 200, "")
	if json.Unmarshal(r.Body.Bytes(), &preview) != nil {
		t.Fatal(r.Body.String())
	}
	conflictBody, _ := json.Marshal(map[string]string{"path": "published-before-commit", "confirmation_token": preview.Data.ConfirmationToken})
	r = authRequest(t, h, "POST", base, string(conflictBody), headers)
	assertAuthCode(t, r, 200, "")
	conflict, _ := fileWritePayload(t, r)
	if conflict.State != "failed" || conflict.Code != "target_exists" {
		t.Fatal("existing directory was not rejected", conflict)
	}
}

func TestFileWriteHTTPAuthenticationStrictJSONAndLimits(t *testing.T) {
	h, s, db, root := fileWriteRouter(t)
	body := fileWriteBody(t, s, root, "replacement")
	base := "http://example.test/api/v1/scripts/file"
	assertAuthCode(t, authRequest(t, h, "PUT", base, body, nil), 401, "unauthenticated")
	cookie, _, csrf := apiLoginTest(t, h, "cookie")
	cookieHeaders := map[string]string{"Cookie": cookie.String(), "X-Request-ID": strings.Repeat("a", 32), "Idempotency-Key": strings.Repeat("a", 32)}
	assertAuthCode(t, authRequest(t, h, "PUT", base, body, cookieHeaders), 403, "csrf_failed")
	cookieHeaders["Origin"] = "http://other.test"
	cookieHeaders["X-CSRF-Token"] = csrf.CSRFToken
	assertAuthCode(t, authRequest(t, h, "PUT", base, body, cookieHeaders), 403, "csrf_failed")
	cookieHeaders["Origin"] = "http://example.test"
	r := authRequest(t, h, "PUT", base, body, cookieHeaders)
	assertAuthCode(t, r, 200, "")
	receipt, pending := fileWritePayload(t, r)
	if receipt.State != "succeeded" || pending {
		t.Fatal(receipt, pending)
	}
	_, token, _ := apiLoginTest(t, h, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": strings.Repeat("b", 32), "Idempotency-Key": strings.Repeat("b", 32)}
	for _, bad := range []string{
		`{}`, `[]`, `null`, body + ` {}`, strings.TrimSuffix(body, "}") + `,"extra":"x"}`,
		strings.TrimSuffix(body, "}") + `,"content":"again"}`, strings.Replace(body, `"path"`, `"PATH"`, 1),
		strings.Replace(body, `"replacement"`, `null`, 1), strings.Replace(body, `"replacement"`, `1`, 1),
		strings.Replace(body, `"content":"replacement",`, "", 1), strings.Replace(body, `"replacement"`, `"\u0000"`, 1),
		strings.TrimSuffix(body, "}") + `,"confirmation_token":null}`, strings.Replace(body, "replacement", string([]byte{0xff}), 1),
	} {
		assertAuthCode(t, authRequest(t, h, "PUT", base, bad, headers), 400, "invalid_request")
	}
	for _, query := range []string{"?", "?path=content", "?x=%zz"} {
		assertAuthCode(t, authRequest(t, h, "PUT", base+query, body, headers), 400, "invalid_request")
	}
	delete(headers, "Idempotency-Key")
	assertAuthCode(t, authRequest(t, h, "PUT", base, body, headers), 400, "invalid_request_id")
	headers["Idempotency-Key"] = strings.Repeat("b", 32)
	for _, name := range []string{"X-Request-ID", "Idempotency-Key", "Content-Type"} {
		request := httptest.NewRequest("PUT", base, strings.NewReader(body))
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Add(name, request.Header.Get(name))
		response := httptest.NewRecorder()
		h.ServeHTTP(response, request)
		code := "invalid_request_id"
		if name == "Content-Type" {
			code = "invalid_request"
		}
		assertAuthCode(t, response, 400, code)
	}
	headers["Content-Type"] = "text/plain"
	assertAuthCode(t, authRequest(t, h, "PUT", base, body, headers), 400, "invalid_request")
	delete(headers, "Content-Type")
	large := fileWriteBody(t, s, root, strings.Repeat("x", files.MaxContent+1))
	assertAuthCode(t, authRequest(t, h, "PUT", base, large, headers), 413, "write_too_large")
	assertAuthCode(t, authRequest(t, h, "PUT", base, strings.Repeat(" ", 6*files.MaxContent+8193), headers), 413, "body_too_large")
	// Worst-case legal JSON escaping must not inherit the generic 1 MiB limit.
	body = fileWriteBody(t, s, root, strings.Repeat("\n", files.MaxContent))
	body = strings.ReplaceAll(body, `\n`, `\u000a`)
	r = authRequest(t, h, "PUT", base, body, headers)
	assertAuthCode(t, r, 200, "")
	receipt, _ = fileWritePayload(t, r)
	if receipt.State != "succeeded" {
		t.Fatal(receipt)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 2 {
		t.Fatal("invalid inputs claimed work", count, err)
	}
}

func TestFileWriteHTTPPreviewDigestReplayAndVersionFailure(t *testing.T) {
	h, s, db, root := fileWriteRouter(t)
	_, token, _ := apiLoginTest(t, h, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": strings.Repeat("c", 32), "Idempotency-Key": strings.Repeat("c", 32)}
	body := fileWriteBody(t, s, root, "private replacement")
	var input map[string]string
	json.Unmarshal([]byte(body), &input)
	hash := sha256.Sum256([]byte(input["content"]))
	previewBody, _ := json.Marshal(operations.PreviewRequest{Kind: "scripts.update", Versions: map[string]string{"file": input["expected_version"]}, Options: json.RawMessage(fmt.Sprintf(`{"path":"content","content_sha256":"%s"}`, hex.EncodeToString(hash[:])))})
	r := authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", string(previewBody), headers)
	assertAuthCode(t, r, 200, "")
	var preview struct {
		Data operations.Preview `json:"data"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &preview); err != nil || preview.Data.ConfirmationToken == "" || strings.Contains(r.Body.String(), input["content"]) {
		t.Fatal(r.Body.String(), err)
	}
	input["confirmation_token"] = preview.Data.ConfirmationToken
	input["content"] = "other content"
	changed, _ := json.Marshal(input)
	assertAuthCode(t, authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", string(changed), headers), 409, "confirmation_required")
	input["content"] = "private replacement"
	bodyBytes, _ := json.Marshal(input)
	r = authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", string(bodyBytes), headers)
	assertAuthCode(t, r, 200, "")
	original, _ := fileWritePayload(t, r)
	if original.State != "succeeded" || original.IntentHash != preview.Data.IntentHash {
		t.Fatal(original)
	}
	if err := os.Remove(filepath.Join(root, "scripts/content")); err != nil {
		t.Fatal(err)
	}
	headers["X-Request-ID"] = strings.Repeat("d", 32)
	r = authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", string(bodyBytes), headers)
	assertAuthCode(t, r, 200, "")
	replay, _ := fileWritePayload(t, r)
	if replay.ID != original.ID || replay.Version != original.Version {
		t.Fatal("alias re-executed", replay)
	}
	r = authRequest(t, h, "GET", "http://example.test/api/v1/operations/by-request/"+headers["X-Request-ID"], "", headers)
	assertAuthCode(t, r, 200, "")
	input["content"] = "different"
	delete(input, "confirmation_token")
	changed, _ = json.Marshal(input)
	assertAuthCode(t, authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", string(changed), headers), 409, "idempotency_conflict")
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("e", 32), strings.Repeat("e", 32)
	fileFixture(t, root, "content", []byte("current"))
	r = authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", body, headers)
	assertAuthCode(t, r, 200, "")
	failed, _ := fileWritePayload(t, r)
	if failed.State != "failed" || failed.Code != "stale_file" {
		t.Fatal(failed)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestFileWriteHTTPUnknownCleanupAndScopedReconciliation(t *testing.T) {
	for _, fault := range []string{"prepared", "terminal", "cleanup"} {
		t.Run(fault, func(t *testing.T) {
			h, s, db, root := fileWriteRouter(t)
			_, token, _ := apiLoginTest(t, h, "bearer")
			headers := map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": strings.Repeat("f", 32), "Idempotency-Key": strings.Repeat("f", 32)}
			body := fileWriteBody(t, s, root, "replacement")
			trigger := "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='prepared' BEGIN SELECT RAISE(ABORT,'synthetic prepared failure'); END"
			if fault == "terminal" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE INSERT ON operation_events WHEN NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic terminal failure'); END"
			}
			if fault == "cleanup" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE DELETE ON file_updates BEGIN SELECT RAISE(ABORT,'synthetic cleanup failure'); END"
			}
			if _, err := db.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			r := authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", body, headers)
			wantStatus := 202
			if fault == "cleanup" {
				wantStatus = 200
			}
			if r.Code != wantStatus {
				t.Fatal(r.Code, r.Body.String())
			}
			original, pending := fileWritePayload(t, r)
			if fault == "cleanup" && (original.State != "succeeded" || !pending) || fault != "cleanup" && original.State != "unknown" {
				t.Fatal(original, pending)
			}
			if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
				t.Fatal(err)
			}
			// Reads and same-key replay cannot finish, clean up, or republish.
			r = authRequest(t, h, "GET", "http://example.test/api/v1/operations/by-request/"+original.RequestID, "", headers)
			assertAuthCode(t, r, 200, "")
			replay, _ := fileWritePayload(t, r)
			if replay.Version != original.Version {
				t.Fatal("GET reconciled original")
			}
			r = authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", body, headers)
			if r.Code != wantStatus {
				t.Fatal("replay state/cleanup drift", r.Code, r.Body.String())
			}
			_, pending = fileWritePayload(t, r)
			if fault == "cleanup" && !pending {
				t.Fatal("replay hid pending cleanup")
			}
			headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("1", 32), strings.Repeat("1", 32)
			assertAuthCode(t, authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", body, headers), 429, "write_capacity")
			verify := fmt.Sprintf(`{"expected_version":"%s","action":"verify"}`, original.Version)
			r = authRequest(t, h, "POST", "http://example.test/api/v1/operations/"+original.ID+"/reconcile", verify, headers)
			assertAuthCode(t, r, 200, "")
			audit, _ := fileWritePayload(t, r)
			var result files.ReconcileResult
			if err := json.Unmarshal(audit.Result, &result); err != nil || result.Operation.ID != original.ID {
				t.Fatal(audit, err)
			}
			want := "succeeded"
			if fault == "prepared" {
				want = "failed"
			}
			if result.Operation.State != want || fault == "prepared" && !result.CleanupPending {
				t.Fatal(result)
			}
			if fault == "cleanup" && result.Operation.Version != original.Version {
				t.Fatal("cleanup rewrote original success")
			}
			r = authRequest(t, h, "POST", "http://example.test/api/v1/operations/"+original.ID+"/reconcile", verify, headers)
			assertAuthCode(t, r, 200, "")
			repeated, _ := fileWritePayload(t, r)
			if repeated.ID != audit.ID || repeated.Version != audit.Version {
				t.Fatal("audit replay changed")
			}
		})
	}
}

func TestFileWriteHTTPLongPathPreviewAndExistingTextBoundary(t *testing.T) {
	h, s, _, root := fileWriteRouter(t)
	_, token, _ := apiLoginTest(t, h, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	name := "nested/" + strings.Repeat("x", 220)
	fileFixture(t, root, name, []byte("original"))
	if err := os.Chmod(filepath.Join(root, "scripts", name), 0640); err != nil {
		t.Fatal(err)
	}
	before, err := s.Inspect(t.Context(), name, "")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(""))
	preview := operations.PreviewRequest{Kind: "scripts.update", Versions: map[string]string{"file": before.Version}}
	preview.Options, _ = json.Marshal(map[string]string{"path": name, "content_sha256": hex.EncodeToString(hash[:])})
	for _, bad := range []operations.PreviewRequest{
		{Kind: preview.Kind, Targets: []string{name}, Versions: preview.Versions, Options: preview.Options},
		{Kind: preview.Kind, Versions: map[string]string{name: before.Version}, Options: preview.Options},
		{Kind: preview.Kind, Versions: preview.Versions, Options: json.RawMessage(`{"path":"content","content":"secret"}`)},
		{Kind: preview.Kind, Versions: preview.Versions, Options: json.RawMessage(`{"path":"content","content_sha256":null}`)},
	} {
		body, _ := json.Marshal(bad)
		assertAuthCode(t, authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", string(body), headers), 400, "invalid_request")
	}
	body, _ := json.Marshal(preview)
	r := authRequest(t, h, "POST", "http://example.test/api/v1/operations/preview", string(body), headers)
	assertAuthCode(t, r, 200, "")
	var payload struct {
		Data operations.Preview `json:"data"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("a", 32), strings.Repeat("a", 32)
	body, _ = json.Marshal(map[string]string{"path": name, "content": "", "expected_version": before.Version, "confirmation_token": payload.Data.ConfirmationToken})
	r = authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", string(body), headers)
	assertAuthCode(t, r, 200, "")
	receipt, _ := fileWritePayload(t, r)
	if receipt.State != "succeeded" || receipt.IntentHash != payload.Data.IntentHash || receipt.ResourceID != nil {
		t.Fatal(receipt)
	}
	if info, err := os.Stat(filepath.Join(root, "scripts", name)); err != nil || info.Size() != 0 || info.Mode().Perm() != 0640 {
		t.Fatal("long path/empty content/mode drift", err)
	}
	for index, test := range []struct {
		name string
		data []byte
		code string
	}{
		{"binary", []byte{0, 0xff}, "unsafe_path"},
		{"large", []byte(strings.Repeat("x", files.MaxContent+1)), "write_too_large"},
		{"missing", nil, "file_update_failed"},
	} {
		version := strings.Repeat("a", 64)
		if test.data != nil {
			fileFixture(t, root, test.name, test.data)
			current, err := s.Inspect(t.Context(), test.name, "")
			if err != nil {
				t.Fatal(err)
			}
			version = current.Version
		}
		headers["X-Request-ID"], headers["Idempotency-Key"] = fmt.Sprintf("%032x", index+1), fmt.Sprintf("%032x", index+1)
		body, _ = json.Marshal(map[string]string{"path": test.name, "content": "replacement", "expected_version": version})
		r = authRequest(t, h, "PUT", "http://example.test/api/v1/scripts/file", string(body), headers)
		assertAuthCode(t, r, 200, "")
		receipt, _ = fileWritePayload(t, r)
		if receipt.State != "failed" || receipt.Code != test.code {
			t.Fatal("non-editable file updated", receipt)
		}
	}
}
