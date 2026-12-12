package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func dashboardRouterFixture(t *testing.T) (http.Handler, *store.Store, *scheduler.Runtime) {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	authentication, err := auth.New(t.Context(), database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.SetupAccount(t.Context(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(database)
	service, err := runner.NewService(database, ops, runner.Options{RuntimeRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close(context.Background()); service.Wait() })
	taskService := tasks.New(database, ops)
	runtime, err := scheduler.NewRuntime(taskService.SchedulerTasks, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	return NewRouter("dashboard-test", time.Now(), authentication, ops, Services{Tasks: taskService, Runner: service, Scheduler: runtime}), database, runtime
}

func TestDashboardHTTPAuthenticationValidationAndReadOnlyFields(t *testing.T) {
	handler, database, runtime := dashboardRouterFixture(t)
	path := "http://example.test/api/v1/dashboard"
	assertAuthCode(t, authRequest(t, handler, "GET", path, "", nil), 401, "unauthenticated")
	for _, mode := range []string{"bearer", "cookie"} {
		cookie, token, session := apiLoginTest(t, handler, mode)
		headers := map[string]string{"Authorization": "Bearer " + token}
		if mode == "cookie" {
			headers = map[string]string{"Cookie": cookie.String()}
		}
		response := authRequest(t, handler, "GET", path, "", headers)
		assertAuthCode(t, response, 200, "")
		var envelope struct {
			OK   bool          `json:"ok"`
			Data dashboardData `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK || envelope.Data.Tasks != (runner.TaskCounts{}) || envelope.Data.Runs.Total != 0 || len(envelope.Data.Runs.ByStatus) != 11 || envelope.Data.RecentRuns == nil || !reflect.DeepEqual(envelope.Data.Scheduler, runtime.Snapshot()) {
			t.Fatal("dashboard empty response drift", err, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Content-Security-Policy") == "" || response.Header().Get("X-Request-ID") != "" {
			t.Fatal("dashboard response security/identity headers drift", response.Header())
		}
		for _, query := range []string{"?", "?page=1", "?principal=other", "?q=x&q=y", "?q=%zz", "?q=x;bad", "?%00"} {
			assertAuthCode(t, authRequest(t, handler, "GET", path+query, "", headers), 400, "invalid_request")
		}
		if mode == "cookie" {
			headers["Origin"] = "http://example.test"
			headers["X-CSRF-Token"] = session.CSRFToken
		}
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			assertAuthCode(t, authRequest(t, handler, method, path, `{}`, headers), 405, "method_not_allowed")
		}
	}
	for _, table := range []string{"tasks", "runs", "operations", "operation_events", "jobs"} {
		var count int
		if err := database.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("dashboard request mutated business storage", table, count, err)
		}
	}
}

func TestDashboardHTTPRetainsDegradedPlanAndRecoversStoredReadFailure(t *testing.T) {
	handler, database, runtime := dashboardRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	at := "2026-12-12T00:00:00Z"
	if _, err := database.DB.Exec(`INSERT INTO tasks(id,name,command,cron,created_at,updated_at) VALUES('task_fixture','scheduled','echo','0 8 * * *',?,?)`, at, at); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	ready := runtime.Snapshot()
	if _, err := database.DB.Exec("UPDATE tasks SET cron='bad cron',revision=revision+1 WHERE id='task_fixture'"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(t.Context()); err == nil {
		t.Fatal("invalid dashboard schedule fixture applied")
	}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", headers)
	assertAuthCode(t, response, 200, "")
	var envelope struct {
		Data dashboardData `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.Tasks.Total != 1 || envelope.Data.Scheduler.State != "degraded" || len(envelope.Data.Scheduler.Failures) != 1 || !reflect.DeepEqual(envelope.Data.Scheduler.Entries, ready.Entries) || envelope.Data.Scheduler.Revision != ready.Revision {
		t.Fatal("dashboard discarded previous plan or disguised degraded state", err, response.Body.String())
	}
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i, principal := range []string{"admin", "other"} {
		id, op, key := fmt.Sprintf("run_%032x", i+1), fmt.Sprintf("op_%032x", i+1), fmt.Sprintf("%032x", i+1)
		if _, err := tx.Exec(`INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,version,created_at,updated_at) VALUES(?,?,?,'tasks.run','run',?,?,'succeeded',?,?,?)`, op, principal, key, id, strings.Repeat("a", 64), strings.Repeat("a", 64), at, at); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,created_at) VALUES(?,'snapshot',?,'manual','unknown',0,?)`, id, principal+"-fixture", at); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO run_submissions VALUES(?,?,?)", principal, op, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec("UPDATE runs SET start_at='invalid' WHERE command='admin-fixture'"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		response = authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", headers)
		assertAuthCode(t, response, 503, "maintenance_required")
		if strings.Contains(response.Body.String(), `"data"`) || response.Header().Get("Retry-After") != "5" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("failed dashboard read returned partial success or lacked retry/cache headers", response.Body.String(), response.Header())
		}
		assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/scheduler", "", headers), 200, "")
	}
	if _, err := database.DB.Exec("UPDATE runs SET start_at=NULL WHERE command='admin-fixture'"); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", headers)
	assertAuthCode(t, response, 200, "")
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.Runs.Total != 1 || envelope.Data.Runs.Occupied != 1 || len(envelope.Data.RecentRuns) != 1 || envelope.Data.RecentRuns[0].ReturnCode != nil || strings.Contains(response.Body.String(), "other-fixture") {
		t.Fatal("dashboard failed to recover or crossed principals", err, response.Body.String())
	}
	if _, err := database.DB.Exec("UPDATE tasks SET cron='0 8 * * *',revision=revision+1"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", headers)
	assertAuthCode(t, response, 200, "")
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.Scheduler.State != "ready" || len(envelope.Data.Scheduler.Failures) != 0 || envelope.Data.Scheduler.Entries[0].TaskRevision != 3 {
		t.Fatal("dashboard scheduler failed to recover", err, response.Body.String())
	}
	if _, err := database.DB.Exec("ALTER TABLE runs RENAME TO dashboard_unavailable_runs"); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", headers)
	assertAuthCode(t, response, 503, "storage_busy")
	if response.Header().Get("Retry-After") != "5" || strings.Contains(response.Body.String(), `"data"`) {
		t.Fatal("unavailable storage returned partial success", response.Header(), response.Body.String())
	}
	assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/scheduler", "", headers), 200, "")
	if _, err := database.DB.Exec("ALTER TABLE dashboard_unavailable_runs RENAME TO runs"); err != nil {
		t.Fatal(err)
	}
	assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", headers), 200, "")
}
