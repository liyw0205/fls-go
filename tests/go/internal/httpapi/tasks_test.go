package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/proxies"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func taskRouterTest(t *testing.T, handler jobs.Handler, schedulerRuntimes ...*scheduler.Runtime) (http.Handler, *store.Store, *jobs.Service) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	authentication, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = authentication.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	taskService := tasks.New(db, receipts)
	jobService, err := jobs.New(db, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if handler == nil {
		handler = taskService.BulkHandler
	}
	if err = jobService.Register("tasks.bulk", handler); err != nil {
		t.Fatal(err)
	}
	if err = jobService.RegisterReconciler("tasks.bulk", taskService.ReconcileBulk); err != nil {
		t.Fatal(err)
	}
	var schedulerRuntime *scheduler.Runtime
	if len(schedulerRuntimes) > 0 {
		schedulerRuntime = schedulerRuntimes[0]
		if schedulerRuntime == nil || jobService.Register("scheduler.reload", SchedulerReloadHandler(schedulerRuntime)) != nil {
			t.Fatal("failed to register scheduler reload")
		}
	}
	if err = taskService.RegisterPreviews(true); err != nil {
		t.Fatal(err)
	}
	if err = jobService.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = jobService.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = jobService.Stop(ctx)
		jobService.Wait()
	})
	return NewRouter("tasks-test", time.Now(), authentication, receipts, Services{Tasks: taskService, Jobs: jobService, Scheduler: schedulerRuntime, Proxies: proxies.New(db, receipts)}), db, jobService
}

func TestProxyManagementAPIKeepsSecretsAndOriginalReceipts(t *testing.T) {
	handler, _, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	body := `{"name":"HTTP proxy","type":"http","host":"127.0.0.1","port":8080,"username":"user","enabled":true,"password_mode":"replace","password":"synthetic-proxy-secret"}`
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/proxies", body, writeHeaders(token, 880))
	assertAuthCode(t, response, 201, "")
	var envelope struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	id, original := *envelope.Data.ResourceID, envelope.Data.ID
	if strings.Contains(response.Body.String(), "synthetic-proxy-secret") || !strings.Contains(response.Body.String(), `"password_set":true`) {
		t.Fatal("API leaked proxy password")
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/proxies?page=1&page_size=20", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "synthetic-proxy-secret") || !strings.Contains(response.Body.String(), id) {
		t.Fatal("list secret or identity")
	}
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/proxies/"+id, `{"name":"Changed","type":"http","host":"127.0.0.1","port":8080,"enabled":true,"revision":1,"password_mode":"clear"}`, writeHeaders(token, 881))
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "DELETE", "http://example.test/api/v1/proxies/"+id, `{"revision":1}`, writeHeaders(token, 882))
	assertAuthCode(t, response, 409, "stale_revision")
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/proxies", body, writeHeaders(token, 880))
	assertAuthCode(t, response, 201, "")
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.ID != original || !strings.Contains(response.Body.String(), `"revision":1`) {
		t.Fatal("replay used current config", err)
	}
}

func TestProxySPARouteIsServedButUnknownProxyPagesAreNot(t *testing.T) {
	handler := NewRouter("proxy-spa", time.Now(), nil, nil)
	response := authRequest(t, handler, "GET", "http://example.test/proxies", "", nil)
	if response.Code != 200 || !strings.Contains(response.Header().Get("Content-Type"), "text/html") {
		t.Fatal("proxy SPA missing", response.Code)
	}
	response = authRequest(t, handler, "GET", "http://example.test/proxies/unknown", "", nil)
	if response.Code != 404 {
		t.Fatal("unknown proxy page fell back to SPA", response.Code)
	}
}

func writeHeaders(token string, n int) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token, "X-Request-ID": fmt.Sprintf("%032x", n), "Idempotency-Key": fmt.Sprintf("%032x", n)}
}

func TestDecodeSchedulerReloadRevisionRequiresOneKnownValue(t *testing.T) {
	tests := []struct {
		name string
		data string
		want uint64
		bad  bool
	}{
		{name: "revision zero", data: `{"expected_config_revision":0}`, want: 0},
		{name: "revision", data: `{"expected_config_revision":7}`, want: 7},
		{name: "missing", data: `{}`, bad: true},
		{name: "null", data: `{"expected_config_revision":null}`, bad: true},
		{name: "unknown field", data: `{"expected_config_revision":1,"extra":true}`, bad: true},
		{name: "trailing value", data: `{"expected_config_revision":1}{}`, bad: true},
		{name: "invalid JSON", data: `{"expected_config_revision":`, bad: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeSchedulerReloadRevision([]byte(test.data))
			if test.bad {
				if err == nil {
					t.Fatalf("accepted invalid input %q", test.data)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("decodeSchedulerReloadRevision(%q) = %d, %v; want %d", test.data, got, err, test.want)
			}
		})
	}
}

func receiptTask(t *testing.T, data []byte) (operations.Receipt, tasks.Task) {
	t.Helper()
	var body struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Task tasks.Task `json:"task"`
	}
	if err := json.Unmarshal(body.Data.Result, &result); err != nil {
		t.Fatal(err)
	}
	return body.Data, result.Task
}

func TestCookieTaskFormSavePreservesSecretsAndOriginalRevision(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := func(n int) map[string]string {
		return map[string]string{
			"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken,
			"X-Request-ID": fmt.Sprintf("%032x", n), "Idempotency-Key": fmt.Sprintf("%032x", n),
		}
	}
	body := `{"name":"Cookie form","command":"printf cookie","env":{"TOKEN":"synthetic-form-secret"}}`
	missingCSRF := headers(701)
	delete(missingCSRF, "X-CSRF-Token")
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, missingCSRF)
	assertAuthCode(t, response, http.StatusForbidden, "csrf_failed")
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, headers(701))
	assertAuthCode(t, response, http.StatusCreated, "")
	original, task := receiptTask(t, response.Body.Bytes())
	if task.Revision != 1 || !task.EnvSet["TOKEN"] || strings.Contains(response.Body.String(), "synthetic-form-secret") || !strings.Contains(response.Body.String(), "scheduler_pending") {
		t.Fatal("invalid form save boundary", response.Body.String())
	}
	var secretBefore []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='TOKEN'", task.ID).Scan(&secretBefore); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]any{"name": "Edited form", "command": "printf edited", "revision": task.Revision, "enabled": false, "pinned": true})
	if err != nil {
		t.Fatal(err)
	}
	path := "http://example.test/api/v1/tasks/" + task.ID
	response = authRequest(t, handler, "PUT", path, string(input), headers(702))
	assertAuthCode(t, response, http.StatusOK, "")
	_, edited := receiptTask(t, response.Body.Bytes())
	if edited.Revision != 2 || edited.Name != "Edited form" || edited.Enabled || !edited.Pinned || !edited.EnvSet["TOKEN"] || strings.Contains(response.Body.String(), "synthetic-form-secret") {
		t.Fatal("invalid form update", response.Body.String())
	}
	var secretAfter []byte
	if err = db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=? AND key='TOKEN'", task.ID).Scan(&secretAfter); err != nil || !bytes.Equal(secretBefore, secretAfter) {
		t.Fatal("omitted environment must retain original ciphertext", err)
	}
	response = authRequest(t, handler, "PUT", path, string(input), headers(703))
	assertAuthCode(t, response, http.StatusConflict, "stale_revision")
	response = authRequest(t, handler, "GET", path, "", headers(704))
	assertAuthCode(t, response, http.StatusOK, "")
	if !strings.Contains(response.Body.String(), `"revision":2`) || strings.Contains(response.Body.String(), "synthetic-form-secret") {
		t.Fatal("conflict changed the task or exposed secrets", response.Body.String())
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+fmt.Sprintf("%032x", 701), "", headers(705))
	assertAuthCode(t, response, http.StatusOK, "")
	receipt, saved := receiptTask(t, response.Body.Bytes())
	if receipt.ID != original.ID || saved.Revision != 1 || saved.Name != "Cookie form" || !saved.Enabled {
		t.Fatal("original save receipt must not become the latest task", response.Body.String())
	}
}

func TestSchedulerReloadUsesAuthenticatedJobAndChecksPlanRevision(t *testing.T) {
	runtime, err := scheduler.NewRuntime(func(context.Context) ([]scheduler.Task, error) {
		return []scheduler.Task{{ID: "task_00000000000000000000000000000001", Cron: "0 8 * * *", Enabled: true}}, nil
	}, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler, _, jobService := taskRouterTest(t, nil, runtime)
	_, token, session := apiLoginTest(t, handler, "bearer")
	if _, err := operations.Digest(session.Subject, schedulerReloadIntent(1)); err != nil {
		t.Fatalf("authenticated scheduler reload intent invalid for %q: %v", session.Subject, err)
	}
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/scheduler", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, http.StatusOK, "")
	if !strings.Contains(response.Body.String(), `"revision":1`) || !strings.Contains(response.Body.String(), `"scheduled_count":1`) {
		t.Fatal("scheduler status did not return active plan", response.Body.String())
	}

	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/scheduler/reload", `{}`, writeHeaders(token, 901))
	assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/scheduler/reload", `{"expected_config_revision":1,"unexpected":true}`, writeHeaders(token, 904))
	assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/scheduler/reload", `{"expected_config_revision":1}{}`, writeHeaders(token, 905))
	assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/scheduler/reload", `{"expected_config_revision":1}`, writeHeaders(token, 902))
	assertAuthCode(t, response, http.StatusAccepted, "")
	var submitted struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		job, err = jobService.Get(context.Background(), "admin", submitted.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "succeeded" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.Status != "succeeded" || runtime.Snapshot().Revision != 1 {
		t.Fatalf("reload job failed or changed unchanged config: job=%#v plan=%#v", job, runtime.Snapshot())
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/scheduler/reload", `{"expected_config_revision":0}`, writeHeaders(token, 903))
	assertAuthCode(t, response, http.StatusAccepted, "")
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err = jobService.Get(context.Background(), "admin", submitted.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "failed" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.Status != "failed" || job.Code != "stale_revision" || runtime.Snapshot().Revision != 1 {
		t.Fatalf("stale reload was not rejected: job=%#v plan=%#v", job, runtime.Snapshot())
	}
}

func TestTaskHTTPCRUDOriginalReceiptAndSecretBoundaries(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	body := `{"name":"Synthetic","command":"printf test","env":{"TOKEN":"private-task-value"}}`
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, writeHeaders(token, 1))
	assertAuthCode(t, response, 201, "")
	receipt, task := receiptTask(t, response.Body.Bytes())
	if receipt.State != "succeeded" || task.ID == "" || !task.EnvSet["TOKEN"] || strings.Contains(response.Body.String(), "private-task-value") || !strings.Contains(response.Body.String(), "scheduler_pending") {
		t.Fatal(response.Body.String())
	}
	path := "http://example.test/api/v1/tasks/" + task.ID
	response = authRequest(t, handler, "POST", path+"/enabled", `{"revision":1,"enabled":false}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, writeHeaders(token, 1))
	assertAuthCode(t, response, 201, "")
	again, original := receiptTask(t, response.Body.Bytes())
	if again.ID != receipt.ID || !original.Enabled || original.Revision != 1 {
		t.Fatal("replay returned current state", response.Body.String())
	}
	headers := writeHeaders(token, 1)
	headers["X-Request-ID"] = fmt.Sprintf("%032x", 3)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, headers)
	assertAuthCode(t, response, 201, "")
	if response.Header().Get("X-Request-ID") != headers["X-Request-ID"] || !strings.Contains(response.Body.String(), `"request_id":"`+headers["X-Request-ID"]+`"`) {
		t.Fatal("alias response identity lost")
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+headers["X-Request-ID"], "", headers)
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "GET", path, "", headers)
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "private-task-value") || !strings.Contains(response.Body.String(), `"revision":2`) {
		t.Fatal(response.Body.String())
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", `{"name":"Changed","command":"true"}`, writeHeaders(token, 1))
	assertAuthCode(t, response, 409, "idempotency_conflict")
	response = authRequest(t, handler, "PUT", path, `{"revision":1,"name":"Updated","command":"true"}`, writeHeaders(token, 4))
	assertAuthCode(t, response, 409, "stale_revision")
	response = authRequest(t, handler, "PUT", path, `{"revision":2,"name":"Updated","command":"true"}`, writeHeaders(token, 4))
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "POST", path+"/copy", `{"revision":3,"name":"Copy"}`, writeHeaders(token, 5))
	assertAuthCode(t, response, 200, "")
	_, copy := receiptTask(t, response.Body.Bytes())
	if copy.ID == task.ID || !copy.EnvSet["TOKEN"] {
		t.Fatal(copy)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/tasks?page_size=1&q=copy", "", headers)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"total":1`) {
		t.Fatal(response.Body.String())
	}
	response = authRequest(t, handler, "DELETE", path, `{"revision":3}`, writeHeaders(token, 6))
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "GET", path, "", headers)
	assertAuthCode(t, response, 404, "not_found")
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM tasks").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestTaskHTTPRejectsInvalidBodyIdentityAndCSRF(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	path := "http://example.test/api/v1/tasks"
	response := authRequest(t, handler, "POST", path, `{"name":"n","command":"true"}`, nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	headers := writeHeaders(token, 1)
	delete(headers, "Authorization")
	headers["Cookie"] = cookie.Name + "=" + cookie.Value
	response = authRequest(t, handler, "POST", path, `{"name":"n","command":"true"}`, headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	response = authRequest(t, handler, "POST", path, `{"name":"n","command":"true"}`, headers)
	assertAuthCode(t, response, 201, "")
	response = authRequest(t, handler, "POST", path, `{"name":"scheduled","command":"true","cron":"0 8 * * 0"}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 201, "")
	if !strings.Contains(response.Body.String(), `"cron":"0 8 * * 0"`) || !strings.Contains(response.Body.String(), `"scheduler_pending"`) {
		t.Fatal("scheduled task save did not preserve cron and pending status", response.Body.String())
	}
	for _, body := range []string{`null`, `[]`, `{"name":"n","name":"m","command":"true"}`, `{"name":"n","command":"true","unknown":1}`, `{"name":"n","command":"true"} {}`, `{"name":"n","command":"true","env":{"TOKEN":"a","TOKEN":"b"}}`, `{"name":"n","command":"true","cron":"bad cron"}`} {
		response = authRequest(t, handler, "POST", path, body, writeHeaders(token, 3))
		assertAuthCode(t, response, 400, "invalid_request")
	}
	response = authRequest(t, handler, "POST", path, `{"name":"n","command":"true"}`, map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 400, "invalid_request_id")
	response = authRequest(t, handler, "POST", path, `{"name":"`+strings.Repeat("x", operations.MaxJSON)+`"}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 413, "body_too_large")
	for _, query := range []string{"page=0", "page_size=101", "enabled=invalid", "status=running", "q=a&q=b", "q=%ZZ"} {
		response = authRequest(t, handler, "GET", path+"?"+query, "", writeHeaders(token, 3))
		assertAuthCode(t, response, 400, "invalid_request")
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM tasks").Scan(&count); err != nil || count != 2 {
		t.Fatal("invalid requests mutated tasks", count, err)
	}
}

func TestTaskHTTPBulkActualConsumerAndJobQuery(t *testing.T) {
	handler, db, jobService := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", `{"name":"n","command":"true"}`, writeHeaders(token, 1))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	body := fmt.Sprintf(`{"action":"disable","items":[{"id":%q,"revision":1},{"id":"missing","revision":1}]}`, task.ID)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks/bulk", body, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	var result struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	id := result.Data.Job.ID
	if id == "" {
		t.Fatal(response.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		job, err := jobService.Get(context.Background(), "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "partial" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bulk did not finish", job)
		}
		time.Sleep(time.Millisecond)
	}
	for _, path := range []string{"jobs/" + id, "jobs?kind=tasks.bulk&status=partial"} {
		response = authRequest(t, handler, "GET", "http://example.test/api/v1/"+path, "", writeHeaders(token, 2))
		assertAuthCode(t, response, 200, "")
		if strings.Contains(response.Body.String(), `"input"`) || strings.Contains(response.Body.String(), `"principal"`) || !strings.Contains(response.Body.String(), `"applied":1`) {
			t.Fatal(response.Body.String())
		}
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks/bulk", body, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	var revision int
	var enabled bool
	if err := db.DB.QueryRow("SELECT revision,enabled FROM tasks WHERE id=?", task.ID).Scan(&revision, &enabled); err != nil || revision != 2 || enabled {
		t.Fatal("bulk replayed", revision, enabled, err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/jobs/"+id, "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/jobs/missing", "", writeHeaders(token, 2))
	assertAuthCode(t, response, 404, "not_found")
}

func TestJobHTTPCancelIsolationAndStorageRedaction(t *testing.T) {
	started := make(chan struct{}, 1)
	handler, db, jobService := taskRouterTest(t, func(ctx context.Context, _ jobs.Job, _ jobs.Progress) (operations.Change, error) {
		started <- struct{}{}
		<-ctx.Done()
		return operations.Change{State: "cancelled"}, nil
	})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	body := `{"action":"copy","items":[{"id":"synthetic","revision":1}]}`
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/tasks/bulk", body, writeHeaders(token, 1))
	assertAuthCode(t, response, 202, "")
	<-started
	var result struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	job, err := jobService.Get(context.Background(), "admin", result.Data.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := "http://example.test/api/v1/jobs/" + job.ID + "/cancel"
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+strings.Repeat("a", 64)+`"}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 409, "stale_version")
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+job.Version+`"}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+job.Version+`"}`, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	req := operations.Request{Principal: "other", RequestID: strings.Repeat("f", 32), Key: strings.Repeat("f", 32), Intent: operations.Intent{Kind: "tasks.bulk", ResourceType: "task_batch", Options: json.RawMessage(body)}}
	foreign, err := jobService.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/jobs/"+foreign.Job.ID, "", writeHeaders(token, 3))
	assertAuthCode(t, response, 404, "not_found")
	if _, err = db.DB.Exec("DROP TABLE job_submissions"); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/jobs/"+job.ID, "", writeHeaders(token, 3))
	assertAuthCode(t, response, 503, "maintenance_required")
	if strings.Contains(response.Body.String(), "SQL") || strings.Contains(response.Body.String(), "job_submissions") {
		t.Fatal("storage internals leaked")
	}
}

func TestOperationHTTPReconcileUnknownBulkEvidenceAndIdempotency(t *testing.T) {
	handler, _, jobService := taskRouterTest(t, func(context.Context, jobs.Job, jobs.Progress) (operations.Change, error) {
		return operations.Change{State: "unknown", Code: "executor_unknown", Message: "Completion evidence was interrupted"}, nil
	})
	_, token, _ := apiLoginTest(t, handler, "bearer")

	response := authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", `{"name":"reconcile","command":"true"}`, writeHeaders(token, 1))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	body := fmt.Sprintf(`{"action":"disable","items":[{"id":%q,"revision":1}]}`, task.ID)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks/bulk", body, writeHeaders(token, 2))
	assertAuthCode(t, response, 202, "")
	var submitted struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var unknown jobs.Job
	for {
		var err error
		unknown, err = jobService.Get(context.Background(), "admin", submitted.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if unknown.Status == "unknown" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bulk did not become unknown", unknown)
		}
		time.Sleep(time.Millisecond)
	}

	operationPath := "http://example.test/api/v1/operations/" + unknown.OperationID
	response = authRequest(t, handler, "GET", operationPath, "", writeHeaders(token, 2))
	assertAuthCode(t, response, 200, "")
	var operation struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
		t.Fatal(err)
	}
	if operation.Data.State != "unknown" {
		t.Fatal("operation did not retain unknown state", operation.Data)
	}

	path := "http://example.test/api/v1/operations/" + unknown.OperationID + "/reconcile"
	for _, body := range []string{`{"action":"verify"}`, `{"expected_version":"` + operation.Data.Version + `","action":"succeeded"}`, `{"expected_version":"` + operation.Data.Version + `","action":"verify","state":"succeeded"}`} {
		response = authRequest(t, handler, "POST", path, body, writeHeaders(token, 3))
		assertAuthCode(t, response, 400, "invalid_request")
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/operations/missing/reconcile", `{"expected_version":"`+operation.Data.Version+`","action":"verify"}`, writeHeaders(token, 3))
	assertAuthCode(t, response, 404, "not_found")
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+strings.Repeat("0", 64)+`","action":"verify"}`, writeHeaders(token, 3))
	assertAuthCode(t, response, 409, "stale_version")
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+operation.Data.Version+`","action":"confirm_applied"}`, writeHeaders(token, 4))
	assertAuthCode(t, response, 409, "unsupported_operation")
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+operation.Data.Version+`","action":"confirm_not_applied"}`, writeHeaders(token, 5))
	assertAuthCode(t, response, 200, "")
	if response.Header().Get("X-Request-ID") != fmt.Sprintf("%032x", 5) {
		t.Fatal("reconcile response omitted request identity")
	}
	var first struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || first.Data.State != "succeeded" {
		t.Fatal("reconciliation receipt was not successful", response.Body.String(), err)
	}
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+operation.Data.Version+`","action":"confirm_not_applied"}`, writeHeaders(token, 5))
	assertAuthCode(t, response, 200, "")
	var replay struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.ID != first.Data.ID || replay.Data.Version != first.Data.Version {
		t.Fatal("reconcile request did not replay", response.Body.String(), err)
	}
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+operation.Data.Version+`","action":"verify"}`, writeHeaders(token, 6))
	assertAuthCode(t, response, 409, "stale_version")
	response = authRequest(t, handler, "POST", path, `{"expected_version":"`+operation.Data.Version+`","action":"confirm_not_applied"}`, nil)
	assertAuthCode(t, response, 401, "unauthenticated")

	resolved, err := jobService.Get(context.Background(), "admin", unknown.ID)
	if err != nil || resolved.Status != "failed" {
		t.Fatal("job did not reflect durable no-apply evidence", resolved, err)
	}
}

func TestOperationHTTPReconcileRequiresCookieCSRF(t *testing.T) {
	handler, _, _ := taskRouterTest(t, nil)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := map[string]string{"Cookie": cookie.Name + "=" + cookie.Value, "X-Request-ID": fmt.Sprintf("%032x", 1), "Idempotency-Key": fmt.Sprintf("%032x", 1)}
	path := "http://example.test/api/v1/operations/missing/reconcile"
	body := `{"expected_version":"` + strings.Repeat("a", 64) + `","action":"verify"}`
	response := authRequest(t, handler, "POST", path, body, headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	response = authRequest(t, handler, "POST", path, body, headers)
	assertAuthCode(t, response, 404, "not_found")
}
