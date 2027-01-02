package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/subscriptions"
	"fls-go/internal/tasks"
)

func TestSubscriptionsHTTPCRUDRevisionAndSync(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	scriptsRoot := filepath.Join(root, "scripts")
	if err := os.MkdirAll(scriptsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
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
	receipts := operations.New(database)
	taskService := tasks.New(database, receipts)
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 4})
	if err != nil {
		t.Fatal(err)
	}
	service, err := subscriptions.New(database, receipts, root)
	if err != nil {
		t.Fatal(err)
	}
	service.SetTaskService(taskService)
	service.SetQueue(queue)
	if err := queue.Register(subscriptions.SyncKind, service.Handler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = queue.Stop(stopCtx)
		queue.Wait()
	})
	handler := NewRouter("subscriptions-test", time.Now(), account, receipts, Services{Subscriptions: service, Tasks: taskService, Jobs: queue})

	const base = "http://example.test/api/v1/subscriptions"
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest("GET", base, nil))
	assertAuthCode(t, unauthorized, http.StatusUnauthorized, "")

	_, token, _ := apiLoginTest(t, handler, "bearer")
	cookie, _, _ := apiLoginTest(t, handler, "cookie")
	request := func(method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
		return authRequest(t, handler, method, target, body, headers)
	}
	createBody := `{"name":"HTTP Sub","repository_url":"file:///tmp/repo","target_dir":"demo","extensions":"py","dependence":"utils[.]py|notify","auto_add":true,"auto_remove":true,"enabled":true,"task_enabled":true}`
	created := request("POST", base, createBody, writeHeaders(token, 1))
	assertAuthCode(t, created, http.StatusCreated, "")
	if created.Header().Get("X-Request-ID") != "00000000000000000000000000000001" {
		t.Fatalf("missing echoed request id: %v", created.Header())
	}
	var createdResponse struct {
		RequestID string             `json:"request_id"`
		Data      operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createdResponse); err != nil {
		t.Fatal(err)
	}
	if createdResponse.RequestID != "00000000000000000000000000000001" || createdResponse.Data.State != "succeeded" {
		t.Fatalf("unexpected create response: %s", created.Body.String())
	}
	var createdResult struct {
		Subscription subscriptions.Subscription `json:"subscription"`
	}
	if err := json.Unmarshal(createdResponse.Data.Result, &createdResult); err != nil || createdResult.Subscription.ID == "" {
		t.Fatalf("decode created subscription: %v %s", err, createdResponse.Data.Result)
	}
	if createdResult.Subscription.Dependence != "utils[.]py|notify" {
		t.Fatalf("dependence was not stored: %s", created.Body.String())
	}
	if bad := request("POST", base, `{"name":"Bad Dependence","repository_url":"file:///tmp/repo","target_dir":"bad","dependence":"([unclosed"}`, writeHeaders(token, 2)); bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid dependence pattern accepted: %d %s", bad.Code, bad.Body.String())
	}
	item := createdResult.Subscription

	replayed := request("POST", base, createBody, writeHeaders(token, 1))
	assertAuthCode(t, replayed, http.StatusCreated, "")
	var replayedResponse struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(replayed.Body.Bytes(), &replayedResponse); err != nil || replayedResponse.Data.ID != createdResponse.Data.ID {
		t.Fatalf("replay created another subscription: %s", replayed.Body.String())
	}

	wrongType := authRequest(t, handler, "POST", base, createBody, map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": id32(3), "Idempotency-Key": id32(3), "Content-Type": "text/plain"})
	assertAuthCode(t, wrongType, http.StatusBadRequest, "invalid_request")

	csrf := authRequest(t, handler, "POST", base, createBody, map[string]string{"Cookie": cookie.String(), "X-Request-ID": id32(4), "Idempotency-Key": id32(4), "Content-Type": "application/json", "Origin": ""})
	assertAuthCode(t, csrf, http.StatusForbidden, "csrf_failed")

	queryPost := request("POST", base+"?x=1", createBody, writeHeaders(token, 5))
	assertAuthCode(t, queryPost, http.StatusBadRequest, "invalid_request")

	list := request("GET", base+"?page=1&page_size=20", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, list, http.StatusOK, "")
	var listResponse struct {
		Data subscriptions.Page `json:"data"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listResponse); err != nil || listResponse.Data.Total != 1 || len(listResponse.Data.Items) != 1 || listResponse.Data.Items[0].ID != item.ID {
		t.Fatalf("unexpected list response: %s", list.Body.String())
	}

	get := request("GET", base+"/"+item.ID, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, get, http.StatusOK, "")
	missing := request("GET", base+"/sub_00000000000000000000000000000000", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, missing, http.StatusNotFound, "not_found")

	updateBody := `{"revision":1,"name":"HTTP Sub 2","repository_url":"file:///tmp/repo","target_dir":"demo","extensions":"py,sh","auto_add":true,"auto_remove":false,"enabled":true,"task_enabled":true}`
	updated := request("PUT", base+"/"+item.ID, updateBody, writeHeaders(token, 6))
	assertAuthCode(t, updated, http.StatusOK, "")
	var updatedResponse struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(updated.Body.Bytes(), &updatedResponse); err != nil {
		t.Fatal(err)
	}
	var updatedResult struct {
		Subscription subscriptions.Subscription `json:"subscription"`
	}
	if err := json.Unmarshal(updatedResponse.Data.Result, &updatedResult); err != nil || updatedResult.Subscription.Revision != 2 || updatedResult.Subscription.Name != "HTTP Sub 2" {
		t.Fatalf("update result: %v %s", err, updatedResponse.Data.Result)
	}
	stale := request("PUT", base+"/"+item.ID, updateBody, writeHeaders(token, 7))
	assertAuthCode(t, stale, http.StatusConflict, "stale_revision")
	queryPut := request("PUT", base+"/"+item.ID+"?x=1", updateBody, writeHeaders(token, 8))
	assertAuthCode(t, queryPut, http.StatusBadRequest, "invalid_request")

	tasksList := request("GET", base+"/"+item.ID+"/tasks", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, tasksList, http.StatusOK, "")
	var tasksResponse struct {
		Data struct {
			Items []subscriptions.ManagedTask `json:"items"`
			Total int                         `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(tasksList.Body.Bytes(), &tasksResponse); err != nil || tasksResponse.Data.Total != 0 || len(tasksResponse.Data.Items) != 0 {
		t.Fatalf("unexpected managed tasks: %s", tasksList.Body.String())
	}

	sync := request("POST", base+"/"+item.ID+"/sync", `{}`, writeHeaders(token, 9))
	assertAuthCode(t, sync, http.StatusAccepted, "")
	if sync.Header().Get("X-Request-ID") != id32(9) {
		t.Fatalf("sync response missing request id: %v", sync.Header())
	}
	var syncResponse struct {
		RequestID string `json:"request_id"`
		Data      struct {
			Job struct {
				ID         string  `json:"id"`
				Kind       string  `json:"kind"`
				Status     string  `json:"status"`
				ResourceID *string `json:"resource_id"`
			} `json:"job"`
			Operation operations.Receipt `json:"operation"`
		} `json:"data"`
	}
	if err := json.Unmarshal(sync.Body.Bytes(), &syncResponse); err != nil || syncResponse.Data.Job.Kind != subscriptions.SyncKind || syncResponse.Data.Job.Status != "queued" || syncResponse.Data.Operation.State != "accepted" {
		t.Fatalf("unexpected sync response: %s (%v)", sync.Body.String(), err)
	}
	if syncResponse.Data.Job.ResourceID == nil || *syncResponse.Data.Job.ResourceID != item.ID {
		t.Fatalf("sync job not associated with subscription: %s", sync.Body.String())
	}
	historyURL := base + "/" + item.ID + "/history"
	readHeaders := map[string]string{"Authorization": "Bearer " + token}
	assertAuthCode(t, request("GET", historyURL, "", nil), 401, "")
	history := request("GET", historyURL+"?page=1&page_size=1", "", readHeaders)
	assertAuthCode(t, history, 200, "")
	var page struct {
		Data struct {
			Items []struct {
				ID        string
				RequestID string `json:"request_id"`
				Trigger   string
			}
			Total int
		}
	}
	if err := json.Unmarshal(history.Body.Bytes(), &page); err != nil || history.Header().Get("Cache-Control") != "no-store" || page.Data.Total != 1 || len(page.Data.Items) != 1 || page.Data.Items[0].ID != syncResponse.Data.Job.ID || page.Data.Items[0].RequestID != id32(9) || page.Data.Items[0].Trigger != "manual" {
		t.Fatalf("history does not identify the submitted request: %s", history.Body.String())
	}
	assertAuthCode(t, request("GET", historyURL+"?page=0", "", readHeaders), 400, "")
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status string
		if err := database.DB.QueryRow("SELECT status FROM jobs WHERE id=?", syncResponse.Data.Job.ID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		switch status {
		case "succeeded", "failed", "cancelled", "partial", "unknown", "rejected":
			goto finished
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync job did not finish: %s", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
finished:
	querySync := request("POST", base+"/"+item.ID+"/sync?x=1", `{}`, writeHeaders(token, 10))
	assertAuthCode(t, querySync, http.StatusBadRequest, "invalid_request")
	syncMissing := request("POST", base+"/sub_00000000000000000000000000000000/sync", `{}`, writeHeaders(token, 11))
	assertAuthCode(t, syncMissing, http.StatusNotFound, "not_found")

	deleteQuery := request("DELETE", base+"/"+item.ID+"?x=1", `{"revision":2}`, writeHeaders(token, 12))
	assertAuthCode(t, deleteQuery, http.StatusBadRequest, "invalid_request")
	deleteStale := request("DELETE", base+"/"+item.ID, `{"revision":1}`, writeHeaders(token, 13))
	assertAuthCode(t, deleteStale, http.StatusConflict, "stale_revision")
	deleted := request("DELETE", base+"/"+item.ID, `{"revision":2}`, writeHeaders(token, 14))
	assertAuthCode(t, deleted, http.StatusOK, "")
	var deletedResponse struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(deleted.Body.Bytes(), &deletedResponse); err != nil || !strings.Contains(string(deletedResponse.Data.Result), `"tasks_retained":true`) {
		t.Fatalf("delete result: %v %s", err, deleted.Body.String())
	}
	afterDelete := request("GET", base+"/"+item.ID, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, afterDelete, http.StatusNotFound, "not_found")
}

func id32(n int) string {
	const hex = "0123456789abcdef"
	out := []byte(strings.Repeat("0", 32))
	i := 31
	for n > 0 && i >= 0 {
		out[i] = hex[n%16]
		n /= 16
		i--
	}
	return string(out)
}
