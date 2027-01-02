package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
	"fls-go/internal/cleanup"
	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

type cleanupHTTPFixture struct {
	handler http.Handler
	service *cleanup.Service
}

func newCleanupHTTPFixture(t *testing.T) cleanupHTTPFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	receipts := operations.New(database)
	logs, err := logmanage.New(database, receipts, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	service := cleanup.New(database, logs)
	// Mount with the same session middleware NewRouter uses, without editing router.go.
	router := chi.NewRouter()
	router.Use(authentication(account))
	registerAuth(router, account, nil)
	RegisterCleanup(router, service)
	return cleanupHTTPFixture{handler: router, service: service}
}

func TestReceiptRetentionCanRunWithoutHistoryDeletion(t *testing.T) {
	f := newCleanupHTTPFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	const url = "http://example.test/api/v1/cleanup"
	for i, body := range []string{`{"history_days":0,"receipt_days":15,"revision":0}`, `{"history_days":0,"revision":1}`} {
		res := authRequest(t, f.handler, "PUT", url, body, writeHeaders(token, 900+i))
		assertAuthCode(t, res, 200, "")
		if !strings.Contains(res.Body.String(), `"receipt_days":15`) || !strings.Contains(res.Body.String(), `"max_operations":4096`) {
			t.Fatal(res.Body.String())
		}
	}
	res := authRequest(t, f.handler, "POST", url+"/run", `{}`, writeHeaders(token, 902))
	assertAuthCode(t, res, 200, "")
	if !strings.Contains(res.Body.String(), `"receipts_archived":0`) {
		t.Fatal(res.Body.String())
	}
}

func TestCleanupHTTPFlowAndAuth(t *testing.T) {
	f := newCleanupHTTPFixture(t)
	baseURL := "http://example.test"

	resp := authRequest(t, f.handler, http.MethodGet, baseURL+"/api/v1/cleanup", "", nil)
	assertAuthCode(t, resp, http.StatusUnauthorized, "unauthenticated")

	cookie, _, session := apiLoginTest(t, f.handler, "cookie")
	seq := 0
	cookieHeaders := func() map[string]string {
		seq++
		return map[string]string{
			"Cookie":          cookie.String(),
			"Origin":          baseURL,
			"X-CSRF-Token":    session.CSRFToken,
			"X-Request-ID":    fmt.Sprintf("%032x", 100+seq),
			"Idempotency-Key": fmt.Sprintf("%032x", 500+seq),
		}
	}

	resp = authRequest(t, f.handler, http.MethodGet, baseURL+"/api/v1/cleanup", "", map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, resp, http.StatusOK, "")
	var envelope struct {
		Ok   bool `json:"ok"`
		Data struct {
			HistoryDays int   `json:"history_days"`
			Revision    int64 `json:"revision"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil || !envelope.Ok || envelope.Data.HistoryDays != 0 {
		t.Fatalf("GET /cleanup body=%s err=%v", resp.Body.String(), err)
	}

	resp = authRequest(t, f.handler, http.MethodGet, baseURL+"/api/v1/cleanup?x=1", "", map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, resp, http.StatusBadRequest, "invalid_request")

	resp = authRequest(t, f.handler, http.MethodPut, baseURL+"/api/v1/cleanup", `{"history_days":7,"revision":0}`,
		map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, resp, http.StatusForbidden, "csrf_failed")

	resp = authRequest(t, f.handler, http.MethodPut, baseURL+"/api/v1/cleanup", `{"history_days":3651,"revision":0}`, cookieHeaders())
	assertAuthCode(t, resp, http.StatusBadRequest, "invalid_request")

	resp = authRequest(t, f.handler, http.MethodPost, baseURL+"/api/v1/cleanup/run", `{}`, cookieHeaders())
	assertAuthCode(t, resp, http.StatusBadRequest, "cleanup_disabled")
	if !strings.Contains(resp.Body.String(), "请先设置大于 0 的保留天数并保存后再立即清理") {
		t.Fatalf("unexpected disabled message: %s", resp.Body.String())
	}

	resp = authRequest(t, f.handler, http.MethodPut, baseURL+"/api/v1/cleanup", `{"history_days":7,"revision":0}`, cookieHeaders())
	assertAuthCode(t, resp, http.StatusOK, "")
	if err := json.Unmarshal(resp.Body.Bytes(), &envelope); err != nil || envelope.Data.HistoryDays != 7 || envelope.Data.Revision != 1 {
		t.Fatalf("PUT /cleanup body=%s err=%v", resp.Body.String(), err)
	}

	resp = authRequest(t, f.handler, http.MethodPut, baseURL+"/api/v1/cleanup", `{"history_days":14,"revision":0}`, cookieHeaders())
	assertAuthCode(t, resp, http.StatusConflict, "stale_revision")

	headers := cookieHeaders()
	resp = authRequest(t, f.handler, http.MethodPost, baseURL+"/api/v1/cleanup/run", `{}`, headers)
	assertAuthCode(t, resp, http.StatusOK, "")
	var runEnvelope struct {
		Ok        bool   `json:"ok"`
		RequestID string `json:"request_id"`
		Data      struct {
			At          string `json:"at"`
			RunsDeleted int64  `json:"runs_deleted"`
			LogsDeleted int64  `json:"logs_deleted"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &runEnvelope); err != nil || !runEnvelope.Ok || runEnvelope.Data.At == "" || runEnvelope.RequestID != headers["X-Request-ID"] {
		t.Fatalf("POST /cleanup/run body=%s err=%v", resp.Body.String(), err)
	}

	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	resp = authRequest(t, f.handler, http.MethodGet, baseURL+"/api/v1/cleanup", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, resp, http.StatusOK, "")
}
