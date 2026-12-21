package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"fls-go/internal/auth"
)

func mfaRequests(t *testing.T, handler http.Handler) func(string, string, any, map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	peer := 0
	return func(method, path string, input any, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		peer++
		var body []byte
		if input != nil {
			var err error
			body, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(method, "http://example.test/api/v1/"+path, strings.NewReader(string(body)))
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", peer)
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Content-Type", "application/json")
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
}

func mfaData(t *testing.T, w *httptest.ResponseRecorder, value any) {
	t.Helper()
	var result struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(result.Data, value); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialRotationHTTPAndCookieClearing(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	request := mfaRequests(t, handler)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}
	w := request("GET", "settings/auth", nil, headers)
	assertAuthCode(t, w, 200, "")
	var state auth.AuthState
	mfaData(t, w, &state)
	if state.Revision != 1 || state.TOTPEnabled || strings.Contains(w.Body.String(), apiCredential) {
		t.Fatal("invalid auth state", state)
	}
	input := map[string]any{"current_password": apiCredential, "new_password": "synthetic-next-http-credential", "revision": 1}
	w = request("POST", "settings/password", input, map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, w, 403, "csrf_failed")
	input["revision"] = 2
	w = request("POST", "settings/password", input, headers)
	assertAuthCode(t, w, 409, "stale_revision")
	input["revision"] = 1
	w = request("POST", "settings/password", input, headers)
	assertAuthCode(t, w, 200, "")
	cookies := w.Result().Cookies()
	assertSessionCookies(t, cookies, false, -1)
	if strings.Contains(w.Body.String(), input["new_password"].(string)) {
		t.Fatal("rotation did not safely clear cookie")
	}
	w = request("GET", "auth/session", nil, headers)
	assertAuthCode(t, w, 401, "unauthenticated")
	w = request("POST", "auth/login", map[string]any{"username": "admin", "password": apiCredential}, nil)
	assertAuthCode(t, w, 401, "unauthenticated")
	w = request("POST", "auth/login", map[string]any{"username": "admin", "password": input["new_password"]}, nil)
	assertAuthCode(t, w, 200, "")
}

func TestTOTPCookieChallengeHTTPDoesNotGrantSession(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	request := mfaRequests(t, handler)
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}
	w := request("POST", "settings/totp/enrollment", map[string]any{"current_password": apiCredential, "revision": 1}, headers)
	assertAuthCode(t, w, 201, "")
	var enrollment auth.Enrollment
	mfaData(t, w, &enrollment)
	if len(enrollment.Secret) != 52 || !strings.HasPrefix(enrollment.URI, "otpauth://totp/") {
		t.Fatal("invalid enrollment")
	}
	code, err := totp.GenerateCode(enrollment.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w = request("POST", "settings/totp/confirm", map[string]string{"enrollment_id": enrollment.ID, "code": code}, headers)
	assertAuthCode(t, w, 200, "")
	assertSessionCookies(t, w.Result().Cookies(), false, -1)
	if strings.Contains(w.Body.String(), enrollment.Secret) {
		t.Fatal("confirmation leaked secret")
	}
	w = request("GET", "auth/session", nil, headers)
	assertAuthCode(t, w, 401, "unauthenticated")
	w = request("POST", "auth/login", map[string]any{"username": "admin", "password": apiCredential, "remember": true}, nil)
	assertAuthCode(t, w, 202, "")
	if len(w.Result().Cookies()) != 0 || strings.Contains(w.Body.String(), "session_token") || strings.Contains(w.Body.String(), "csrf_token") {
		t.Fatal("pending challenge granted a session")
	}
	var challenge struct {
		Required  bool           `json:"verification_required"`
		Challenge auth.Challenge `json:"challenge"`
	}
	mfaData(t, w, &challenge)
	if !challenge.Required || challenge.Challenge.Method != "totp" || len(challenge.Challenge.ID) != 64 {
		t.Fatal("missing challenge")
	}
	input := map[string]string{"challenge_id": challenge.Challenge.ID, "code": code}
	w = request("POST", "auth/verify", input, map[string]string{"Origin": "http://hostile.test"})
	assertAuthCode(t, w, 403, "csrf_failed")
	w = request("POST", "auth/verify", input, map[string]string{"Origin": ""})
	assertAuthCode(t, w, 403, "csrf_failed")
	input["code"], err = totp.GenerateCode(enrollment.Secret, time.Now().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	w = request("POST", "auth/verify", input, nil)
	assertAuthCode(t, w, 200, "")
	cookies := w.Result().Cookies()
	assertSessionCookies(t, cookies, false, 30*24*60*60)
	if strings.Contains(w.Body.String(), cookies[0].Value) {
		t.Fatal("incorrect verified cookie")
	}
	var data struct {
		Session auth.Session `json:"session"`
	}
	mfaData(t, w, &data)
	if data.Session.Verification != "verified" {
		t.Fatal("MFA not represented")
	}
	w = request("GET", "auth/session", nil, map[string]string{"Cookie": cookies[0].String()})
	assertAuthCode(t, w, 200, "")
	w = request("POST", "auth/verify", input, nil)
	assertAuthCode(t, w, 401, "invalid_challenge")
}

func TestMFAPublicVerificationAndProtectedSettingsBoundaries(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	request := mfaRequests(t, handler)
	for _, path := range []string{"settings/auth", "settings/password", "settings/totp/enrollment", "settings/totp/confirm", "settings/totp/disable"} {
		method := "POST"
		if path == "settings/auth" {
			method = "GET"
		}
		w := request(method, path, map[string]any{}, nil)
		assertAuthCode(t, w, 401, "unauthenticated")
	}
	w := request("POST", "auth/verify", map[string]string{"challenge_id": strings.Repeat("a", 64), "code": "123456"}, nil)
	assertAuthCode(t, w, 401, "invalid_challenge")
	w = request("POST", "auth/verify", map[string]string{"challenge_id": "bad", "unexpected": "field"}, nil)
	assertAuthCode(t, w, 400, "invalid_request")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token, "Origin": ""}
	w = request("POST", "settings/password", map[string]any{"current_password": apiCredential, "new_password": "synthetic-new-bearer-credential", "revision": 1}, headers)
	assertAuthCode(t, w, 200, "")
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("bearer rotation set cookie")
	}
	w = request("GET", "auth/session", nil, headers)
	assertAuthCode(t, w, 401, "unauthenticated")
}

func TestTOTPBearerVerificationKeepsOriginalTransport(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	request := mfaRequests(t, handler)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	w := request("POST", "settings/totp/enrollment", map[string]any{"current_password": apiCredential, "revision": 1}, headers)
	assertAuthCode(t, w, 201, "")
	var enrollment auth.Enrollment
	mfaData(t, w, &enrollment)
	code, err := totp.GenerateCode(enrollment.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w = request("POST", "settings/totp/confirm", map[string]string{"enrollment_id": enrollment.ID, "code": code}, headers)
	assertAuthCode(t, w, 200, "")
	w = request("POST", "auth/login", map[string]any{"username": "admin", "password": apiCredential, "mode": "bearer"}, map[string]string{"Origin": ""})
	assertAuthCode(t, w, 202, "")
	var pending struct {
		Challenge auth.Challenge `json:"challenge"`
	}
	mfaData(t, w, &pending)
	code, err = totp.GenerateCode(enrollment.Secret, time.Now().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"challenge_id": pending.Challenge.ID, "code": code, "mode": "cookie"}
	w = request("POST", "auth/verify", input, nil)
	assertAuthCode(t, w, 400, "invalid_request")
	delete(input, "mode")
	w = request("POST", "auth/verify", input, map[string]string{"Origin": ""})
	assertAuthCode(t, w, 200, "")
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("bearer verification granted cookie")
	}
	var verified struct {
		Token string `json:"session_token"`
	}
	mfaData(t, w, &verified)
	if len(verified.Token) != 64 {
		t.Fatal("missing bearer token")
	}
	w = request("GET", "auth/session", nil, map[string]string{"Cookie": sessionCookie + "=" + verified.Token})
	assertAuthCode(t, w, 401, "unauthenticated")
	w = request("GET", "auth/session", nil, map[string]string{"Authorization": "Bearer " + verified.Token})
	assertAuthCode(t, w, 200, "")
}
