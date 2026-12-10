package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/store"
)

const apiCredential = "synthetic-http-admin-credential"

func authRouterTest(t *testing.T, setup bool) (http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	service, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := "admin"
	if setup {
		if err := service.SetupAccount(context.Background(), bootstrap, apiCredential); err != nil {
			t.Fatal(err)
		}
	}
	return NewRouter("auth-test", time.Now(), service, nil), bootstrap
}

func authRequest(t *testing.T, handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.RemoteAddr = "127.0.0.1:23456"
	request = request.WithContext(WithSetupListener(request.Context(), &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5700}))
	request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5700}))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "http://example.test")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func assertAuthCode(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || code != "" && !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("wanted %d %s, got %d %s", status, code, response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("authentication response can be cached")
	}
}

func apiLoginTest(t *testing.T, handler http.Handler, mode string) (*http.Cookie, string, auth.Session) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"username": "admin", "password": apiCredential, "mode": mode})
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", string(body), nil)
	assertAuthCode(t, response, 200, "")
	var result struct {
		Data struct {
			Token   string       `json:"session_token"`
			Session auth.Session `json:"session"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	if mode == "cookie" {
		cookies := response.Result().Cookies()
		if len(cookies) != 1 || result.Data.Token != "" || strings.Contains(response.Body.String(), cookies[0].Value) {
			t.Fatal("cookie token leaked into JSON")
		}
		cookie = cookies[0]
	}
	return cookie, result.Data.Token, result.Data.Session
}

func TestSetupHTTPPublicStatusAndSingleUse(t *testing.T) {
	handler, bootstrap := authRouterTest(t, false)
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/setup", "", nil)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"bootstrap_ready":false`) || !strings.Contains(response.Body.String(), `"flow_version":2`) {
		t.Fatal("incorrect account flow")
	}
	body, _ := json.Marshal(map[string]string{"username": bootstrap, "password": apiCredential})
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup", string(body), nil)
	assertAuthCode(t, response, 201, "")
	if strings.Contains(response.Body.String(), apiCredential) || len(response.Result().Cookies()) != 0 {
		t.Fatal("setup exposed credentials or implicitly logged in")
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup", string(body), nil)
	assertAuthCode(t, response, 409, "already_initialized")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/setup", "", nil)
	if !strings.Contains(response.Body.String(), `"required":false`) || !strings.Contains(response.Body.String(), `"bootstrap_ready":false`) {
		t.Fatal("setup still open")
	}
}

func TestCookieSessionCSRFOriginAndLogout(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	if !cookie.HttpOnly || cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/api/v1" || cookie.MaxAge != 0 || !cookie.Expires.IsZero() {
		t.Fatal("incorrect cookie policy", cookie)
	}
	headers := map[string]string{"Cookie": cookie.String()}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), session.CSRFToken) || strings.Contains(response.Body.String(), cookie.Value) || session.Verification != "not_configured" {
		t.Fatal("invalid session representation")
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/logout", "", headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	headers["Origin"] = "http://hostile.test"
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/logout", "", headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["Origin"] = ""
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/logout", "", headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["Origin"] = "http://example.test"
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/logout", "", headers)
	assertAuthCode(t, response, 200, "")
	if cookies := response.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge != -1 {
		t.Fatal("cookie not cleared")
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, response, 401, "unauthenticated")
}

func TestBearerDoesNotFallbackToCookieOrAcceptURLToken(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	cookie, _, _ := apiLoginTest(t, handler, "cookie")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for _, headers := range []map[string]string{
		{"Cookie": cookie.String(), "Authorization": "Bearer invalid"},
		{"Authorization": "Bearer " + cookie.Value},
		{"Cookie": sessionCookie + "=" + token},
		{"Cookie": sessionCookie + "=" + cookie.Value + "; " + sessionCookie + "=" + cookie.Value},
	} {
		response := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
		assertAuthCode(t, response, 401, "unauthenticated")
	}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session?token="+token, "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	headers := map[string]string{"Authorization": "Bearer " + token, "Origin": ""}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/logout", "", headers)
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, response, 401, "unauthenticated")
}

func TestBusinessBoundaryAndPublicHealth(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	for _, method := range []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"} {
		response := authRequest(t, handler, method, "http://example.test/api/v1/tasks", "", nil)
		assertAuthCode(t, response, 401, "unauthenticated")
	}
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/tasks", "", map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, response, 404, "not_found")
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", "", map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, response, 403, "csrf_failed")
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", "", map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken})
	assertAuthCode(t, response, 404, "not_found")
	for _, path := range []string{"/healthz", "/api/v1/health", "/"} {
		response := authRequest(t, handler, "GET", "http://example.test"+path, "", nil)
		if response.Code != 200 {
			t.Fatal("public diagnostics broken", path, response.Code)
		}
	}
}

func TestStrictAuthJSONAndLoginOrigin(t *testing.T) {
	for _, scenario := range []struct {
		name, body string
		headers    map[string]string
		status     int
		code       string
	}{
		{"form", "admin_token=123", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, 400, "invalid_request"},
		{"unknown", `{"username":"admin","password":"` + apiCredential + `","unexpected":true}`, nil, 400, "invalid_request"},
		{"trailing", `{}` + `{}`, nil, 400, "invalid_request"},
		{"array", `[]`, nil, 400, "invalid_request"},
		{"oversize", `{"username":"admin","password":"` + strings.Repeat("a", 17*1024) + `"}`, nil, 413, "body_too_large"},
		{"missing-origin", `{"username":"admin","password":"` + apiCredential + `"}`, map[string]string{"Origin": ""}, 403, "csrf_failed"},
		{"null-origin", `{"username":"admin","password":"` + apiCredential + `"}`, map[string]string{"Origin": "null"}, 403, "csrf_failed"},
		{"cross-site", `{"username":"admin","password":"` + apiCredential + `"}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403, "csrf_failed"},
		{"proxy-forgery", `{"username":"admin","password":"` + apiCredential + `"}`, map[string]string{"Origin": "https://example.test", "X-Forwarded-Proto": "https"}, 403, "csrf_failed"},
		{"unknown-mode", `{"username":"admin","password":"` + apiCredential + `","mode":"unknown"}`, nil, 400, "invalid_request"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			handler, _ := authRouterTest(t, true)
			response := authRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", scenario.body, scenario.headers)
			assertAuthCode(t, response, scenario.status, scenario.code)
		})
	}
}

func TestHTTPSRememberCookieIsSecure(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	response := authRequest(t, handler, "POST", "https://example.test/api/v1/auth/login", `{"username":"admin","password":"`+apiCredential+`","remember":true}`, map[string]string{"Origin": "https://example.test"})
	assertAuthCode(t, response, 200, "")
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].MaxAge != 30*24*60*60 || cookies[0].Expires.IsZero() {
		t.Fatal("insecure remember cookie")
	}
}

func TestHTTPLoginRateLimitIgnoresForwardedPeer(t *testing.T) {
	handler, _ := authRouterTest(t, false)
	for i := 0; i < 7; i++ {
		response := authRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", `{}`, map[string]string{"X-Forwarded-For": fmt.Sprintf("192.0.2.%d", i+1)})
		if i < 5 {
			assertAuthCode(t, response, 400, "invalid_request")
		} else {
			assertAuthCode(t, response, 429, "rate_limited")
			if response.Header().Get("Retry-After") == "" {
				t.Fatal("missing retry time")
			}
		}
	}
}

func TestRealHTTPBearerFlow(t *testing.T) {
	handler, bootstrap := authRouterTest(t, false)
	server := httptest.NewUnstartedServer(handler)
	server.Config.BaseContext = func(listener net.Listener) context.Context {
		return WithSetupListener(context.Background(), listener.Addr())
	}
	server.Start()
	defer server.Close()
	post := func(path, body string) *http.Response {
		t.Helper()
		request, _ := http.NewRequest("POST", server.URL+path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", server.URL)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { response.Body.Close() })
		return response
	}
	response := post("/api/v1/auth/setup", `{"username":"`+bootstrap+`","password":"`+apiCredential+`"}`)
	if response.StatusCode != 201 {
		t.Fatal("real setup", response.StatusCode)
	}
	response = post("/api/v1/auth/login", `{"username":"admin","password":"`+apiCredential+`","mode":"bearer"}`)
	var result struct {
		Data struct {
			Token string `json:"session_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || len(result.Data.Token) != 64 {
		t.Fatal("real login", response.StatusCode, err)
	}
	request, _ := http.NewRequest("GET", server.URL+"/api/v1/auth/session", nil)
	request.Header.Set("Authorization", "Bearer "+result.Data.Token)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("real session", response.StatusCode)
	}
}

func TestOriginAndAuthorizationRejectAmbiguousHeaders(t *testing.T) {
	request := httptest.NewRequest("POST", "http://example.test/api/v1/auth/logout", nil)
	request.Header.Set("Origin", "http://example.test")
	if !sameOrigin(request, true) {
		t.Fatal("valid origin rejected")
	}
	request.Header.Add("Origin", "http://hostile.test")
	if sameOrigin(request, true) {
		t.Fatal("ambiguous origin accepted")
	}
	for _, origin := range []string{"http://example.test/path", "http://example.test?query", "http://user@example.test", "http://example.test#fragment", "https://example.test", "http://hostile.test"} {
		request.Header.Set("Origin", origin)
		if sameOrigin(request, true) {
			t.Fatal("invalid origin accepted", origin)
		}
	}
	request.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 64))
	request.Header.Add("Authorization", "Bearer "+strings.Repeat("b", 64))
	if _, _, err := requestCredential(request); err == nil {
		t.Fatal("ambiguous bearer accepted")
	}
}

func TestGETLogoutCannotRevokeSession(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	cookie, _, _ := apiLoginTest(t, handler, "cookie")
	headers := map[string]string{"Cookie": cookie.String()}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/logout", "", headers)
	assertAuthCode(t, response, 405, "method_not_allowed")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, response, 200, "")
}
