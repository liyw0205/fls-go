package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestTaskBulkMembershipHTTPConfirmationTransportAndOriginalReceipts(t *testing.T) {
	for _, mode := range []string{"bearer", "cookie"} {
		t.Run(mode, func(t *testing.T) {
			handler, db, executor := taskRouterTest(t, nil)
			base := "http://example.test/api/v1"
			assertAuthCode(t, authRequest(t, handler, "POST", base+"/tasks/bulk", `{}`, nil), 401, "unauthenticated")
			cookie, token, session := apiLoginTest(t, handler, mode)
			headers := func(n int) map[string]string {
				h := writeHeaders(token, n)
				if mode == "cookie" {
					delete(h, "Authorization")
					h["Cookie"], h["X-CSRF-Token"] = cookie.String(), session.CSRFToken
				}
				return h
			}
			call := func(method, path, body string, key, status int, code string) *httptest.ResponseRecorder {
				t.Helper()
				r := authRequest(t, handler, method, base+path, body, headers(key))
				assertAuthCode(t, r, status, code)
				return r
			}
			_, source := collectionReceipt(t, call("POST", "/collections", `{"name":"Source"}`, 1, 201, "").Body.Bytes())
			_, target := collectionReceipt(t, call("POST", "/collections", `{"name":"Target"}`, 2, 201, "").Body.Bytes())
			_, task := receiptTask(t, call("POST", "/tasks", fmt.Sprintf(`{"name":"Task","command":"echo synthetic-private","collection_id":%q}`, source.ID), 3, 201, "").Body.Bytes())
			body := fmt.Sprintf(`{"action":"move","collection_id":%q,"items":[{"id":%q,"revision":1}]}`, target.ID, task.ID)
			if mode == "cookie" {
				for _, field := range []string{"X-CSRF-Token", "Origin"} {
					h := headers(4)
					h[field] = ""
					assertAuthCode(t, authRequest(t, handler, "POST", base+"/tasks/bulk", body, h), 403, "csrf_failed")
				}
			}
			previewBody := fmt.Sprintf(`{"kind":"tasks.bulk","targets":[%q],"revisions":{%q:1},"options":{"action":"move","collection_id":%q}}`, task.ID, task.ID, target.ID)
			var preview struct {
				Data operations.Preview `json:"data"`
			}
			if err := json.Unmarshal(call("POST", "/operations/preview", previewBody, 0, 200, "").Body.Bytes(), &preview); err != nil || preview.Data.Effects["collection_id"] != target.ID || len(preview.Data.Items) != 1 || !preview.Data.Items[0].CanApply {
				t.Fatal("membership preview lost its target", preview, err)
			}
			confirmedBody := func(action, collectionID string) string {
				return fmt.Sprintf(`{"action":%q,"collection_id":%q,"items":[{"id":%q,"revision":1}],"confirmation_token":%q}`, action, collectionID, task.ID, preview.Data.ConfirmationToken)
			}
			call("POST", "/tasks/bulk", confirmedBody("move", source.ID), 4, 409, "confirmation_required")
			call("POST", "/tasks/bulk", confirmedBody("remove", target.ID), 4, 409, "confirmation_required")
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 0 {
				t.Fatal("changed confirmation created work", count, err)
			}
			confirmed := confirmedBody("move", target.ID)
			response := call("POST", "/tasks/bulk", confirmed, 4, 202, "")
			var submission struct {
				Data jobs.Submission `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil || submission.Data.Operation.IntentHash != preview.Data.IntentHash || submission.Data.Job.ID == "" {
				t.Fatal("preview/write intent mismatch", response.Body.String(), err)
			}
			wait := func(id string) jobs.Job {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					job, err := executor.Get(t.Context(), session.Subject, id)
					if err != nil {
						t.Fatal(err)
					}
					if job.Status != "queued" && job.Status != "running" {
						return job
					}
					time.Sleep(time.Millisecond)
				}
				t.Fatal("membership job timeout")
				return jobs.Job{}
			}
			job := wait(submission.Data.Job.ID)
			var result struct {
				Applied int `json:"applied"`
				Items   []struct {
					RequestID string `json:"request_id"`
				} `json:"items"`
			}
			if err := json.Unmarshal(job.Result, &result); err != nil || job.Status != "succeeded" || result.Applied != 1 || len(result.Items) != 1 {
				t.Fatal(job, err)
			}
			original := call("GET", "/operations/by-request/"+result.Items[0].RequestID, "", 0, 200, "").Body.Bytes()
			if bytes.Contains(original, []byte(task.Command)) || !bytes.Contains(original, []byte(`"state":"moved"`)) {
				t.Fatal("membership receipt leaks or lacks state", string(original))
			}
			call("DELETE", "/collections/"+target.ID, `{"revision":2}`, 5, 200, "")
			replay := call("POST", "/tasks/bulk", confirmed, 4, 202, "")
			var replaySubmission struct {
				Data jobs.Submission `json:"data"`
			}
			if err := json.Unmarshal(replay.Body.Bytes(), &replaySubmission); err != nil || replaySubmission.Data.Job.ID != job.ID || !bytes.Equal(replaySubmission.Data.Job.Result, job.Result) {
				t.Fatal("deleted target caused a new job", replay.Body.String(), err)
			}
			historical := call("GET", "/operations/by-request/"+result.Items[0].RequestID, "", 0, 200, "").Body.Bytes()
			if !bytes.Equal(original, historical) {
				t.Fatal("current membership replaced original receipt", string(historical))
			}
			call("POST", "/tasks/bulk", confirmedBody("remove", target.ID), 4, 409, "idempotency_conflict")
			if err := db.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 1 {
				t.Fatal("replay created work", count, err)
			}
		})
	}
}

func TestTaskBulkMembershipHTTPReconcilesUnknownWithoutRerunning(t *testing.T) {
	var db *store.Store
	handler, database, executor := taskRouterTest(t, func(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
		return tasks.New(db, operations.New(db)).BulkHandler(ctx, job, func(json.RawMessage) error { return errors.New("injected progress storage failure") })
	})
	db = database
	_, token, session := apiLoginTest(t, handler, "bearer")
	base := "http://example.test/api/v1"
	call := func(method, path, body string, key, status int) []byte {
		t.Helper()
		r := authRequest(t, handler, method, base+path, body, writeHeaders(token, key))
		assertAuthCode(t, r, status, "")
		return r.Body.Bytes()
	}
	_, target := collectionReceipt(t, call("POST", "/collections", `{"name":"Target"}`, 1, 201))
	_, a := receiptTask(t, call("POST", "/tasks", `{"name":"A","command":"true"}`, 2, 201))
	_, b := receiptTask(t, call("POST", "/tasks", `{"name":"B","command":"true"}`, 3, 201))
	var submission struct {
		Data jobs.Submission `json:"data"`
	}
	body := fmt.Sprintf(`{"action":"move","collection_id":%q,"items":[{"id":%q,"revision":1},{"id":%q,"revision":1}]}`, target.ID, a.ID, b.ID)
	if err := json.Unmarshal(call("POST", "/tasks/bulk", body, 4, 202), &submission); err != nil || submission.Data.Job.ID == "" {
		t.Fatal(err)
	}
	var job jobs.Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		job, err = executor.Get(t.Context(), session.Subject, submission.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "unknown" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.Status != "unknown" {
		t.Fatal("interrupted job did not become unknown", job)
	}
	call("DELETE", "/tasks/"+a.ID, `{"revision":2}`, 5, 200)
	call("DELETE", "/collections/"+target.ID, `{"revision":3}`, 6, 200)
	operation, err := operations.New(db).Get(t.Context(), session.Subject, submission.Data.Operation.ID)
	if err != nil || operation.State != "unknown" {
		t.Fatal(operation, err)
	}
	reconcile := fmt.Sprintf(`{"expected_version":%q,"action":"verify"}`, operation.Version)
	first := call("POST", "/operations/"+operation.ID+"/reconcile", reconcile, 7, 200)
	second := call("POST", "/operations/"+operation.ID+"/reconcile", reconcile, 7, 200)
	if !bytes.Equal(first, second) {
		t.Fatal("reconciliation replay changed original receipt")
	}
	job, err = executor.Get(t.Context(), session.Subject, job.ID)
	if err != nil || job.Status != "partial" || !bytes.Contains(job.Result, []byte(`"applied":1`)) || !bytes.Contains(job.Result, []byte(`"code":"not_applied"`)) {
		t.Fatal(job, err)
	}
	var current struct {
		Data tasks.Task `json:"data"`
	}
	if err := json.Unmarshal(call("GET", "/tasks/"+b.ID, "", 0, 200), &current); err != nil || current.Data.Revision != 1 || current.Data.CollectionID != nil {
		t.Fatal("reconcile reran unprocessed item", current, err)
	}
}

func TestTaskBulkMembershipHTTPRejectsMalformedRequestsWithoutWork(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	base := "http://example.test/api/v1/tasks/bulk"
	valid := `{"action":"move","items":[{"id":"task_a","revision":1}],"collection_id":"collection_a"}`
	for _, body := range []string{
		`{}`, `null`, `[]`, valid + `{}`,
		`{"action":"move","items":[{"id":"task_a","revision":1}]}`,
		`{"action":"remove","collection_id":null,"items":[{"id":"task_a","revision":1}]}`,
		`{"action":"move","collection_id":"","items":[{"id":"task_a","revision":1}]}`,
		`{"action":"enable","collection_id":"collection_a","items":[{"id":"task_a","revision":1}]}`,
		`{"action":"move","action":"remove","collection_id":"collection_a","items":[{"id":"task_a","revision":1}]}`,
		`{"action":"move","collection_id":"collection_a","items":[{"id":"task_a","revision":1,"revision":2}]}`,
		`{"action":"move","collection_id":"collection_a","items":[{"id":"task_a","revision":1}],"extra":true}`,
	} {
		assertAuthCode(t, authRequest(t, handler, "POST", base, body, writeHeaders(token, 1)), 400, "invalid_request")
	}
	for _, suffix := range []string{"?", "?collection_id=collection_other", "?extra=1", "?%FF"} {
		assertAuthCode(t, authRequest(t, handler, "POST", base+suffix, valid, writeHeaders(token, 1)), 400, "invalid_request")
	}
	assertAuthCode(t, authRequest(t, handler, "POST", base, valid, map[string]string{"Authorization": "Bearer " + token}), 400, "invalid_request_id")
	h := writeHeaders(token, 1)
	h["Content-Type"] = "text/plain"
	assertAuthCode(t, authRequest(t, handler, "POST", base, valid, h), 400, "invalid_request")
	assertAuthCode(t, authRequest(t, handler, "POST", base, `{"action":"`+strings.Repeat("x", operations.MaxJSON)+`"}`, writeHeaders(token, 1)), 413, "body_too_large")
	for _, table := range []string{"jobs", "operations", "operation_requests", "operation_events", "operation_confirmations"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("invalid request created work/evidence", table, count, err)
		}
	}
}
