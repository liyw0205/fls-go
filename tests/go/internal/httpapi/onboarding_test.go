package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/bots"
	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/onboarding"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func onboardingRouterTest(t *testing.T) (http.Handler, *store.Store, *jobs.Service) {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	account, err := auth.New(context.Background(), database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = account.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	botService := bots.New(database, receipts)
	notifications := notify.New(database, receipts)
	queue, err := jobs.New(database, receipts, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = queue.Register(notify.DeliveryKind, notifications.DeliveryHandler); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"telegram", "qq", "onebot-v11"} {
		if err = queue.Register("bots."+kind+".test", botService.ForKind(kind).TestHandler); err != nil {
			t.Fatal(err)
		}
	}
	if err = queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Stop(context.Background()); queue.Wait() })
	return NewRouter("onboarding-test", time.Now(), account, receipts, Services{Onboarding: onboarding.New(database, receipts, notifications, queue, botService), Notify: notifications, Jobs: queue, Bots: botService}), database, queue
}

func TestOnboardingRequiresSessionAndSkipsWithReceipt(t *testing.T) {
	handler, _, _ := onboardingRouterTest(t)
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/onboarding", "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/onboarding", "", writeHeaders(token, 1001))
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"next_step":"notification"`) || !strings.Contains(response.Body.String(), `"notification":{"status":"pending","configuration_available":true}`) {
		t.Fatal("unexpected onboarding state", response.Body.String())
	}
	headers := writeHeaders(token, 1002)
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", `{"step":"notification","action":"skip","revision":1}`, headers)
	assertAuthCode(t, response, 200, "")
	var result struct {
		RequestID string             `json:"request_id"`
		Data      operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.RequestID != headers["X-Request-ID"] || result.Data.State != "succeeded" || !strings.Contains(string(result.Data.Result), `"next_step":"bots"`) {
		t.Fatal("skip receipt contract", result, err, response.Body.String())
	}
	lookup := authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+result.RequestID, "", writeHeaders(token, 1003))
	assertAuthCode(t, lookup, 200, "")
	spa := authRequest(t, handler, "GET", "http://example.test/onboarding", "", nil)
	if spa.Code != 200 || !strings.Contains(spa.Body.String(), `id="app"`) {
		t.Fatal("onboarding SPA route missing", spa.Code, spa.Body.String())
	}
}

func TestOnboardingRejectsInvalidAndOutOfOrderWrites(t *testing.T) {
	handler, _, _ := onboardingRouterTest(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for index, body := range []string{`{"step":"bots","action":"skip","revision":1}`, `{"step":"notification","action":"configure","revision":1}`, `{"step":"notification","action":"skip","revision":0}`, `{"step":"notification","action":"skip","revision":1,"secret":"not-accepted"}`, `{"step":"notification","action":"skip","revision":1,"configuration":null}`, `{"step":"notification","action":"configure","revision":1,"configuration":null}`, `{"step":"notification","action":"configure","revision":1,"configuration":{"channel_id":"missing","secret":"not-accepted"}}`} {
		response := authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", body, writeHeaders(token, 1100+index))
		assertAuthCode(t, response, 400, "invalid_request")
	}
}

func TestOnboardingConfigureHTTPRequiresTestEvidenceAndCookieCSRF(t *testing.T) {
	handler, database, queue := onboardingRouterTest(t)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("accepted")) }))
	defer server.Close()
	headers := writeHeaders("", 1200)
	delete(headers, "Authorization")
	headers["Cookie"] = cookie.String()
	headers["Origin"] = "http://example.test"
	headers["X-CSRF-Token"] = session.CSRFToken
	body := `{"step":"notification","action":"configure","revision":1,"configuration":{"channel_id":"missing","channel_revision":1,"delivery_id":"job_` + strings.Repeat("a", 32) + `","delivery_version":"` + strings.Repeat("b", 64) + `"}}`
	delete(headers, "X-CSRF-Token")
	response := authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", body, headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", body, headers)
	assertAuthCode(t, response, 404, "not_found")
	input, _ := json.Marshal(map[string]any{"name": "First", "channel": "webhook", "enabled": true, "fields": map[string]any{"WEBHOOK_URL": map[string]any{"mode": "replace", "value": server.URL}}})
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/notifications", string(input), headers)
	assertAuthCode(t, response, 201, "")
	var created struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	channel := *created.Data.ResourceID
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("c", 32), strings.Repeat("d", 32)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/notifications/"+channel+"/test", `{"revision":1}`, headers)
	assertAuthCode(t, response, 202, "")
	var submission struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		var err error
		job, err = queue.Get(context.Background(), session.Subject, submission.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "succeeded" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != "succeeded" {
		t.Fatal("test delivery did not succeed", job)
	}
	input, _ = json.Marshal(map[string]any{"step": "notification", "action": "configure", "revision": 1, "configuration": notify.TestEvidence{ChannelID: channel, ChannelRevision: 1, DeliveryID: job.ID, DeliveryVersion: job.Version}})
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("e", 32), strings.Repeat("f", 32)
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", string(input), headers)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"kind":"onboarding.configure"`) || !strings.Contains(response.Body.String(), `"status":"configured"`) || !strings.Contains(response.Body.String(), `"next_step":"bots"`) || strings.Contains(response.Body.String(), server.URL) {
		t.Fatal("configuration receipt contract", response.Body.String())
	}
	lookup := authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+headers["X-Request-ID"], "", headers)
	assertAuthCode(t, lookup, 200, "")
	if !strings.Contains(lookup.Body.String(), job.ID) {
		t.Fatal("original configuration proof missing")
	}
	var identityCalls atomic.Int32
	botServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identityCalls.Add(1)
		if r.URL.Path != "/bot123:abcdefghijklmnopqrst/getMe" {
			t.Error("unexpected identity request", r.URL.Path)
		}
		w.Write([]byte(`{"ok":true,"result":{"id":123,"is_bot":true,"first_name":"FLS","username":"fls_test_bot"}}`))
	}))
	defer botServer.Close()
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("1", 32), strings.Repeat("2", 32)
	input, _ = json.Marshal(map[string]any{"revision": 1, "enabled": true, "api_base": botServer.URL, "allowed_users": []string{"7"}, "allowed_chats": []string{"10"}, "bot_token": map[string]any{"mode": "replace", "value": "123:abcdefghijklmnopqrst"}})
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/bots/telegram", string(input), headers)
	assertAuthCode(t, response, 200, "")
	binding := "binding_" + strings.Repeat("a", 32)
	if _, err := database.DB.Exec("INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) SELECT ?,'telegram',epoch,?,'7','10','2026-12-14T00:00:00Z' FROM bots WHERE kind='telegram'", binding, session.Subject); err != nil {
		t.Fatal(err)
	}
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("3", 32), strings.Repeat("4", 32)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/bots/telegram/test", `{"revision":2}`, headers)
	assertAuthCode(t, response, 202, "")
	if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		job, err = queue.Get(context.Background(), session.Subject, submission.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "succeeded" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.Status != "succeeded" || identityCalls.Load() < 1 {
		t.Fatal("real Bot identity test failed", job)
	}
	evidence := bots.TestEvidence{Kind: "telegram", BotRevision: 2, BindingID: binding, TestID: job.ID, TestVersion: job.Version}
	input, _ = json.Marshal(map[string]any{"step": "bots", "action": "configure", "revision": 2, "configuration": evidence})
	headers["X-Request-ID"], headers["Idempotency-Key"] = strings.Repeat("5", 32), strings.Repeat("6", 32)
	delete(headers, "X-CSRF-Token")
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", string(input), headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"], headers["Origin"] = session.CSRFToken, "http://foreign.test"
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", string(input), headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["Origin"] = "http://example.test"
	beforeCalls := identityCalls.Load()
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", string(input), headers)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"complete":true`) || !strings.Contains(response.Body.String(), `"bots":{"status":"configured","configuration_available":true,"configuration":`) || strings.Contains(response.Body.String(), botServer.URL) {
		t.Fatal("Bot confirmation contract", response.Body.String())
	}
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", string(input), headers)
	assertAuthCode(t, response, 200, "")
	if identityCalls.Load() != beforeCalls {
		t.Fatal("confirmation or replay retested Bot")
	}
	lookup = authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+headers["X-Request-ID"], "", headers)
	assertAuthCode(t, lookup, 200, "")
	if !strings.Contains(lookup.Body.String(), binding) || !strings.Contains(lookup.Body.String(), job.ID) {
		t.Fatal("original Bot evidence missing")
	}
}
