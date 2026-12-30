package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
	"fls-go/internal/webhooks"
)

func webhookRouterFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX runner fixture")
	}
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
	if err := authentication.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(db)
	service, err := runner.NewService(db, ops, runner.Options{RuntimeRoot: root, MaxActive: 4, MaxQueued: 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	logs, err := logmanage.New(db, ops, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Close(); err != nil {
			t.Error(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := service.Close(ctx); err != nil {
			t.Error(err)
		}
		service.Wait()
	})
	handler := NewRouter("webhook-test", time.Now(), authentication, ops, Services{Tasks: tasks.New(db, ops), Runner: service, Logs: logs, Webhooks: webhooks.New(db)})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	return handler, token
}

func webhookCreateTask(t *testing.T, handler http.Handler, token, name string, n int) tasks.Task {
	t.Helper()
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", fmt.Sprintf(`{"name":%q,"command":"true"}`, name), writeHeaders(token, n))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	return task
}

func TestWebhookIssueTriggerRotateRevokeThroughHTTP(t *testing.T) {
	handler, token := webhookRouterFixture(t)
	task := webhookCreateTask(t, handler, token, "Webhook target", 301)

	// No webhook yet.
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var status struct {
		Data struct {
			Configured bool `json:"configured"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || status.Data.Configured {
		t.Fatal("fresh task must report no webhook", response.Body.String())
	}

	// Issue requires the password confirmation.
	bad := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", `{"current_password":"wrong-credential","revision":1}`, writeHeaders(token, 302))
	assertAuthCode(t, bad, 401, "unauthenticated")
	issued := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", `{"current_password":"synthetic-http-admin-credential","revision":1}`, writeHeaders(token, 303))
	assertAuthCode(t, issued, 201, "")
	var tokenBody struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(issued.Body.Bytes(), &tokenBody); err != nil || len(tokenBody.Data.Token) != 64 {
		t.Fatal("issue must return a 64 hex token", issued.Body.String())
	}
	first := tokenBody.Data.Token

	// The public trigger runs the task without any session and reports the run.
	trigger := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+first, `{"event":"push"}`, map[string]string{"Content-Type": "application/json"})
	assertAuthCode(t, trigger, 202, "")
	var runBody struct {
		Data struct {
			RunID  string `json:"run_id"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(trigger.Body.Bytes(), &runBody); err != nil || runBody.Data.RunID == "" {
		t.Fatal("trigger must queue a run", trigger.Body.String())
	}
	// The run is visible to the admin and carries manual lifecycle semantics.
	admin := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+runBody.Data.RunID, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, admin, 200, "")
	if !strings.Contains(admin.Body.String(), `"source":"manual"`) {
		t.Fatal("webhook run must reuse the manual lifecycle", admin.Body.String())
	}

	// Status now reports usage.
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", "", map[string]string{"Authorization": "Bearer " + token})
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Data.Configured {
		t.Fatal("configured flag lost")
	}

	// Rotation invalidates the previous token immediately.
	rotated := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", `{"current_password":"synthetic-http-admin-credential","revision":1}`, writeHeaders(token, 304))
	assertAuthCode(t, rotated, 201, "")
	var secondBody struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rotated.Body.Bytes(), &secondBody); err != nil || secondBody.Data.Token == first {
		t.Fatal("rotation must yield a different token", rotated.Body.String())
	}
	stale := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+first, "", map[string]string{"Content-Type": "application/json"})
	assertAuthCode(t, stale, 404, "webhook_unknown")
	fresh := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+secondBody.Data.Token, "", map[string]string{"Content-Type": "application/json"})
	assertAuthCode(t, fresh, 202, "")

	// Revoking kills resolution for the live token.
	revoked := authRequest(t, handler, http.MethodDelete, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", `{"current_password":"synthetic-http-admin-credential","revision":1}`, writeHeaders(token, 305))
	assertAuthCode(t, revoked, 200, "")
	after := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+secondBody.Data.Token, "", map[string]string{"Content-Type": "application/json"})
	assertAuthCode(t, after, 404, "webhook_unknown")
}

func TestWebhookRateLimitAndUnknownTokens(t *testing.T) {
	handler, token := webhookRouterFixture(t)
	task := webhookCreateTask(t, handler, token, "Rate limited", 401)
	issued := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/webhook", `{"current_password":"synthetic-http-admin-credential","revision":1}`, writeHeaders(token, 402))
	var tokenBody struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(issued.Body.Bytes(), &tokenBody); err != nil {
		t.Fatal(err)
	}
	// Six accepted triggers: the runner may answer 409 resource_busy when the
	// previous webhook run still holds the task slot; either way the limiter
	// charged the token, so the seventh request must be rate limited.
	for attempt := 1; attempt <= 6; attempt++ {
		response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+tokenBody.Data.Token, "", map[string]string{"Content-Type": "application/json"})
		if response.Code != 202 && response.Code != 409 {
			t.Fatalf("attempt %d rejected by the limiter too early: %d %s", attempt, response.Code, response.Body.String())
		}
	}
	limited := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+tokenBody.Data.Token, "", map[string]string{"Content-Type": "application/json"})
	assertAuthCode(t, limited, 429, "webhook_rate_limited")
	if limited.Header().Get("Retry-After") != "60" {
		t.Fatal("rate reply missing retry hint")
	}
	// Unknown full-shape tokens answer 404; malformed paths never reach the
	// public exemption and stay behind the session gate (401).
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/short", "", map[string]string{"Content-Type": "application/json"}), 401, "unauthenticated")
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+strings.Repeat("f", 64), "", map[string]string{"Content-Type": "application/json"}), 404, "webhook_unknown")
	// GET must not trigger, and the public route accepts no other shape.
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/webhooks/"+tokenBody.Data.Token, "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
}

func TestWebhookTriggerNeedsNoSessionButAdminRoutesDo(t *testing.T) {
	handler, _ := webhookRouterFixture(t)
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/webhooks/"+strings.Repeat("a", 64), "", map[string]string{"Content-Type": "application/json"})
	assertAuthCode(t, response, 404, "webhook_unknown")
	// Admin management stays behind the session gate.
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/tasks/"+strings.Repeat("b", 32)+"/webhook", "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
}

// chi route pattern guard: the trigger path only matches the exact shape.
func TestIsWebhookTriggerPathShape(t *testing.T) {
	router := chi.NewRouter()
	router.Post("/api/v1/webhooks/{token}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	if !isWebhookTriggerPath("/api/v1/webhooks/" + strings.Repeat("0", 64)) {
		t.Fatal("canonical trigger rejected")
	}
	for _, path := range []string{"/api/v1/webhooks", "/api/v1/webhooks/", "/api/v1/webhooks/" + strings.Repeat("0", 63), "/api/v1/webhooks/" + strings.Repeat("A", 64), "/api/v1/webhooks/../x"} {
		if isWebhookTriggerPath(path) {
			t.Fatal("loose trigger path accepted:", path)
		}
	}
}
