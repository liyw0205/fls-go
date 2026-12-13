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
	if err = queue.Register(bots.OneBotTestKind, service.ForKind("onebot-v11").TestHandler); err != nil {
		t.Fatal(err)
	}
	if err = queue.Register(bots.QQTestKind, func(_ context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
		if job.ResourceID == nil || *job.ResourceID != "qq" {
			t.Error("QQ test job misrouted")
		}
		return operations.Change{State: "succeeded", Phase: "test", Result: json.RawMessage(`{"kind":"qq","revision":2,"self_id":"qq-self","tested":true}`)}, nil
	}); err != nil {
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
	assertAuthCode(t, request("PUT", "bots/qq", body, 2022), 400, "invalid_request")
	assertAuthCode(t, request("POST", "bots/onebot-v11/test", `{"revision":1}`, 2023), 400, "invalid_request")
	assertAuthCode(t, request("GET", "bots?unexpected=1", "", 2024), 400, "invalid_request")
	response = request("GET", "bots", "", 2025)
	assertAuthCode(t, response, 200, "")
	var list struct {
		Data []bots.State `json:"data"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Data) != 3 || !list.Data[0].Configured || !list.Data[1].Available || list.Data[1].Configured || !list.Data[2].Available || list.Data[2].Configured {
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
	qqBody := `{"revision":1,"enabled":true,"app_id":"123456","sandbox":false,"allowed_users":["c2c:alice"],"allowed_chats":["c2c:alice"],"client_secret":{"mode":"replace","value":"qq-private-secret"}}`
	for i, bad := range []string{strings.Replace(qqBody, `"sandbox":false,`, "", 1), strings.Replace(qqBody, `"app_id":"123456"`, `"app_id":123456`, 1), strings.Replace(qqBody, `"c2c:alice"`, `"alice"`, 1), strings.Replace(qqBody, `"client_secret":`, `"bot_token":`, 1), strings.Replace(qqBody, `"sandbox":false`, `"sandbox":false,"api_base":"https://foreign.test"`, 1)} {
		assertAuthCode(t, request("PUT", "bots/qq", bad, 2100+i), 400, "invalid_request")
	}
	response = request("PUT", "bots/qq", qqBody, 2110)
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "qq-private-secret") || !strings.Contains(response.Body.String(), `"app_id":"123456"`) || !strings.Contains(response.Body.String(), `"sandbox":false`) {
		t.Fatal("QQ public state or secret", response.Body.String())
	}
	assertAuthCode(t, request("PUT", "bots/qq", qqBody, 2110), 200, "")
	assertAuthCode(t, request("PUT", "bots/qq", qqBody, 2111), 409, "stale_version")
	assertAuthCode(t, request("POST", "bots/qq/bindings", `{"revision":2,"user_id":"c2c:alice","chat_id":"group:alice"}`, 2112), 400, "invalid_request")
	assertAuthCode(t, request("POST", "bots/qq/bindings", `{"revision":2,"user_id":"c2c:other","chat_id":"c2c:other"}`, 2113), 409, "bot_identity_not_allowed")
	response = request("POST", "bots/qq/bindings", `{"revision":2,"user_id":"c2c:alice","chat_id":"c2c:alice"}`, 2114)
	assertAuthCode(t, response, 200, "")
	if err := json.Unmarshal(response.Body.Bytes(), &challenge); err != nil || len(challenge.Data.Code) != 32 || challenge.Data.Operation.ResourceID == nil || *challenge.Data.Operation.ResourceID != "qq" {
		t.Fatal("QQ binding route", err)
	}
	replay = request("POST", "bots/qq/bindings", `{"revision":2,"user_id":"c2c:alice","chat_id":"c2c:alice"}`, 2114)
	assertAuthCode(t, replay, 200, "")
	if strings.Contains(replay.Body.String(), challenge.Data.Code) {
		t.Fatal("QQ replay leaked code")
	}
	response = request("POST", "bots/qq/test", `{"revision":2}`, 2115)
	assertAuthCode(t, response, 202, "")
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil || submitted.Data.Job.Kind != bots.QQTestKind {
		t.Fatal("QQ test routing", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, err = queue.Get(ctx, "admin", submitted.Data.Job.ID)
		if err == nil && job.Status == "succeeded" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != "succeeded" {
		t.Fatal("QQ test job", job, err)
	}
	onebotBody := `{"revision":1,"enabled":true,"self_id":"600","allowed_sources":["127.0.0.1/32"],"allowed_users":["7"],"allowed_chats":["private:7","group:10"],"access_token":{"mode":"replace","value":"onebot-private-secret"}}`
	for i, bad := range []string{strings.Replace(onebotBody, `"self_id":"600"`, `"self_id":600`, 1), strings.Replace(onebotBody, `"allowed_sources":["127.0.0.1/32"],`, "", 1), strings.Replace(onebotBody, `"127.0.0.1/32"`, `"https://remote.test"`, 1), strings.Replace(onebotBody, `"private:7"`, `"7"`, 1), strings.Replace(onebotBody, `"access_token":`, `"bot_token":`, 1)} {
		assertAuthCode(t, request("PUT", "bots/onebot-v11", bad, 2200+i), 400, "invalid_request")
	}
	response = request("PUT", "bots/onebot-v11", onebotBody, 2210)
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "onebot-private-secret") || !strings.Contains(response.Body.String(), `"self_id":"600"`) || !strings.Contains(response.Body.String(), `"allowed_sources":["127.0.0.1/32"]`) {
		t.Fatal("OneBot public state", response.Body.String())
	}
	assertAuthCode(t, request("PUT", "bots/onebot-v11", onebotBody, 2210), 200, "")
	assertAuthCode(t, request("PUT", "bots/onebot-v11", onebotBody, 2211), 409, "stale_version")
	assertAuthCode(t, request("POST", "bots/onebot-v11/bindings", `{"revision":2,"user_id":"7","chat_id":"private:8"}`, 2212), 400, "invalid_request")
	response = request("POST", "bots/onebot-v11/bindings", `{"revision":2,"user_id":"7","chat_id":"private:7"}`, 2213)
	assertAuthCode(t, response, 200, "")
	if err := json.Unmarshal(response.Body.Bytes(), &challenge); err != nil || challenge.Data.Operation.ResourceID == nil || *challenge.Data.Operation.ResourceID != "onebot-v11" || len(challenge.Data.Code) != 32 {
		t.Fatal("OneBot binding", err)
	}
	replay = request("POST", "bots/onebot-v11/bindings", `{"revision":2,"user_id":"7","chat_id":"private:7"}`, 2213)
	assertAuthCode(t, replay, 200, "")
	if strings.Contains(replay.Body.String(), challenge.Data.Code) {
		t.Fatal("OneBot code in replay")
	}
	response = request("POST", "bots/onebot-v11/test", `{"revision":2}`, 2214)
	assertAuthCode(t, response, 202, "")
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil || submitted.Data.Job.Kind != bots.OneBotTestKind {
		t.Fatal("OneBot Job routing", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, err = queue.Get(ctx, "admin", submitted.Data.Job.ID)
		if err == nil && job.Status == "failed" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != "failed" || job.Code != "bot_not_connected" {
		t.Fatal("disconnected OneBot test pretended success", job, err)
	}
}
