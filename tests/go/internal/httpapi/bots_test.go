package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/bots"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestTelegramHTTPConfigurationBindingAndOriginalReceipts(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(database)
	service := bots.New(database, ops)
	queue, err := jobs.New(database, ops, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = queue.Register(bots.TestKind, service.TestHandler); err != nil {
		t.Fatal(err)
	}
	if err = queue.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { queue.Stop(ctx); queue.Wait() }()
	handler := NewRouter("bots-http", time.Now(), account, ops, Services{Bots: service, Jobs: queue})
	assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/bots", "", nil), 401, "unauthenticated")
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot123:abcdefghijklmnopqrst/getMe" {
			t.Error("unexpected protocol method")
			w.WriteHeader(400)
			return
		}
		calls.Add(1)
		fmt.Fprint(w, `{"ok":true,"result":{"id":123,"is_bot":true,"first_name":"FLS","username":"fls_test_bot"}}`)
	}))
	defer server.Close()
	body := fmt.Sprintf(`{"revision":1,"enabled":true,"api_base":%q,"allowed_users":["7"],"allowed_chats":["10"],"bot_token":{"mode":"replace","value":"123:abcdefghijklmnopqrst"}}`, server.URL)
	request := func(method, suffix, body string, n int) *httptest.ResponseRecorder {
		return authRequest(t, handler, method, "http://example.test/api/v1/"+suffix, body, writeHeaders(token, n))
	}
	bad := []string{
		`{}`, strings.Replace(body, `"enabled":true,`, "", 1), strings.Replace(body, `"enabled":true`, `"enabled":null`, 1),
		strings.Replace(body, `"allowed_users":["7"]`, `"allowed_users":null`, 1),
		strings.Replace(body, `"allowed_chats":["10"]`, `"allowed_chats":["10","10"]`, 1),
		strings.Replace(body, fmt.Sprintf(`"api_base":%q`, server.URL), `"api_base":null`, 1),
		strings.Replace(body, `"revision":1`, `"revision":1,"revision":2`, 1),
		strings.Replace(body, `"enabled":true`, `"enabled":true,"unexpected":true`, 1),
		strings.Replace(body, `"mode":"replace"`, `"mode":"keep"`, 1),
	}
	for i, value := range bad {
		assertAuthCode(t, request("PUT", "bots/telegram", value, 2000+i), 400, "invalid_request")
	}
	headers := writeHeaders("", 2020)
	delete(headers, "Authorization")
	headers["Cookie"] = cookie.String()
	headers["Origin"] = "http://example.test"
	assertAuthCode(t, authRequest(t, handler, "PUT", "http://example.test/api/v1/bots/telegram", body, headers), 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	response := authRequest(t, handler, "PUT", "http://example.test/api/v1/bots/telegram", body, headers)
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "abcdefghijklmnopqrst") {
		t.Fatal("token exposed")
	}
	var saved struct {
		Data operations.Receipt `json:"data"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &saved); err != nil || saved.Data.Kind != "bots.configure" || saved.Data.ResourceID == nil || *saved.Data.ResourceID != "telegram" {
		t.Fatal("configuration receipt", err)
	}
	assertAuthCode(t, authRequest(t, handler, "PUT", "http://example.test/api/v1/bots/telegram", body, headers), 200, "")
	assertAuthCode(t, request("PUT", "bots/telegram", body, 2021), 409, "stale_version")
	assertAuthCode(t, request("PUT", "bots/qq", body, 2022), 404, "bot_unavailable")
	assertAuthCode(t, request("POST", "bots/onebot-v11/test", `{"revision":2}`, 2023), 404, "bot_unavailable")
	assertAuthCode(t, request("GET", "bots?unexpected=1", "", 2024), 400, "invalid_request")
	response = request("GET", "bots", "", 2025)
	assertAuthCode(t, response, 200, "")
	var list struct {
		Data []bots.State `json:"data"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Data) != 3 || !list.Data[0].Configured || list.Data[1].Available || list.Data[2].Available {
		t.Fatal("capability list", err)
	}
	response = request("POST", "bots/telegram/test", `{"revision":2}`, 2030)
	assertAuthCode(t, response, 202, "")
	var submitted struct {
		Data jobs.Submission `json:"data"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		job, err = queue.Get(ctx, "admin", submitted.Data.Job.ID)
		if err == nil && job.Status == "succeeded" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != "succeeded" || calls.Load() != 1 {
		t.Fatal("actual getMe job", job.Status, job.Code, calls.Load(), err)
	}
	assertAuthCode(t, request("POST", "bots/telegram/test", `{"revision":2}`, 2030), 202, "")
	if calls.Load() != 1 {
		t.Fatal("original test resent")
	}
	response = request("POST", "bots/telegram/bindings", `{"revision":2,"user_id":"7","chat_id":"10"}`, 2040)
	assertAuthCode(t, response, 200, "")
	var challenge struct {
		Data bots.Challenge `json:"data"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &challenge); err != nil || len(challenge.Data.Code) != 32 {
		t.Fatal("binding code", err)
	}
	replay := request("POST", "bots/telegram/bindings", `{"revision":2,"user_id":"7","chat_id":"10"}`, 2040)
	assertAuthCode(t, replay, 200, "")
	if strings.Contains(replay.Body.String(), challenge.Data.Code) {
		t.Fatal("replay redisclosed code")
	}
	lookup := request("GET", "operations/by-request/"+challenge.Data.Operation.RequestID, "", 2041)
	assertAuthCode(t, lookup, 200, "")
	if strings.Contains(lookup.Body.String(), challenge.Data.Code) {
		t.Fatal("receipt exposed code")
	}
	assertAuthCode(t, request("POST", "bots/telegram/bindings", `{"revision":2,"user_id":"8","chat_id":"10"}`, 2042), 409, "bot_identity_not_allowed")
	assertAuthCode(t, request("DELETE", "bots/telegram/bindings/binding_"+strings.Repeat("a", 32), `{"revision":2}`, 2043), 404, "not_found")
	response = authRequest(t, handler, "GET", "http://example.test/bots", "", nil)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || !strings.Contains(response.Body.String(), `id="app"`) {
		t.Fatal("Bot SPA entry does not follow the existing document contract")
	}
}
