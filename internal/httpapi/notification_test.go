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
	"fls-go/internal/notify"
	"fls-go/internal/store"
)

func notificationRouterTest(t *testing.T, reply string) (http.Handler, *store.Store, string, <-chan string) {
	t.Helper()
	codes := make(chan string, 10)
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.ChatID != "-12345" || !strings.Contains(r.URL.Path, "/sendMessage") {
			t.Error("bad Telegram request")
		}
		parts := strings.Split(input.Text, "code: ")
		if len(parts) != 2 || len(parts[1]) < 6 {
			t.Error("missing code")
			return
		}
		codes <- parts[1][:6]
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(reply))
	}))
	t.Cleanup(bot.Close)
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	// Use the same public setup flow as other HTTP fixtures.
	value, err := os.ReadFile(filepath.Join(root, store.BootstrapFile))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Setup(context.Background(), strings.TrimSpace(string(value)), apiCredential); err != nil {
		t.Fatal(err)
	}
	return NewRouter("notification-test", time.Now(), s, nil), db, bot.URL, codes
}

func configureNotificationHTTP(t *testing.T, handler http.Handler, base string) (*http.Cookie, auth.Session) {
	t.Helper()
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	request := mfaRequests(t, handler)
	input := map[string]any{"current_admin_token": apiCredential, "revision": 1, "telegram": notify.Telegram{APIBase: base, ChatID: "-12345", BotToken: "12345:synthetic_test_bot_token_123456"}}
	w := request("PUT", "settings/auth/notification", input, map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken})
	assertAuthCode(t, w, 200, "")
	if strings.Contains(w.Body.String(), "synthetic_test_bot") || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal("configuration exposed secret or retained cookie")
	}
	cookie, _, session = apiLoginTest(t, handler, "cookie")
	return cookie, session
}

func notificationChallengeHTTP(t *testing.T, w *httptest.ResponseRecorder) auth.Challenge {
	t.Helper()
	assertAuthCode(t, w, 202, "")
	var data struct {
		Challenge auth.Challenge `json:"challenge"`
	}
	mfaData(t, w, &data)
	if data.Challenge.Method != "notification" || data.Challenge.ResendAt == nil || strings.Contains(w.Body.String(), "session_token") || strings.Contains(w.Body.String(), "csrf_token") || len(w.Result().Cookies()) != 0 {
		t.Fatal("notification challenge granted session")
	}
	return data.Challenge
}

func resetNotificationCooldownTest(t *testing.T, db *store.Store) {
	t.Helper()
	if _, err := db.DB.Exec("UPDATE auth_notification SET next_send_at=0"); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationCookieEnrollmentLoginResendAndDisableHTTP(t *testing.T) {
	handler, db, base, codes := notificationRouterTest(t, `{"ok":true,"result":{"message_id":1}}`)
	cookie, session := configureNotificationHTTP(t, handler, base)
	headers := map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}
	request := mfaRequests(t, handler)
	w := request("POST", "settings/auth/notification/enrollment", map[string]any{"current_admin_token": apiCredential, "revision": 2}, headers)
	enrollment := notificationChallengeHTTP(t, w)
	code := <-codes
	if enrollment.Delivery != "sent" {
		t.Fatal("delivery not confirmed")
	}
	w = request("POST", "auth/verify", map[string]string{"challenge_id": enrollment.ID, "code": code}, nil)
	assertAuthCode(t, w, 401, "invalid_challenge")
	w = request("POST", "settings/auth/notification/confirm", map[string]string{"challenge_id": enrollment.ID, "code": code}, headers)
	assertAuthCode(t, w, 200, "")
	w = request("POST", "auth/login", map[string]any{"admin_token": apiCredential}, nil)
	assertAuthCode(t, w, 429, "resend_cooldown")
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("missing cooldown")
	}
	resetNotificationCooldownTest(t, db)
	w = request("POST", "auth/login", map[string]any{"admin_token": apiCredential, "remember": true}, nil)
	challenge := notificationChallengeHTTP(t, w)
	oldCode := <-codes
	w = request("POST", "auth/resend-code", map[string]string{"challenge_id": challenge.ID}, map[string]string{"Origin": "http://hostile.test"})
	assertAuthCode(t, w, 403, "csrf_failed")
	w = request("POST", "auth/resend-code", map[string]string{"challenge_id": challenge.ID}, map[string]string{"Origin": ""})
	assertAuthCode(t, w, 403, "csrf_failed")
	w = request("POST", "auth/resend-code", map[string]string{"challenge_id": challenge.ID}, nil)
	assertAuthCode(t, w, 429, "resend_cooldown")
	resetNotificationCooldownTest(t, db)
	w = request("POST", "auth/resend-code", map[string]string{"challenge_id": challenge.ID}, nil)
	resent := notificationChallengeHTTP(t, w)
	code = <-codes
	if resent.ID != challenge.ID || !resent.ExpiresAt.Equal(challenge.ExpiresAt) || code == oldCode {
		t.Fatal("resend changed challenge or reused code")
	}
	w = request("POST", "auth/verify", map[string]string{"challenge_id": challenge.ID, "code": oldCode}, nil)
	assertAuthCode(t, w, 400, "invalid_code")
	w = request("POST", "auth/verify", map[string]string{"challenge_id": challenge.ID, "code": code}, nil)
	assertAuthCode(t, w, 200, "")
	newCookies := w.Result().Cookies()
	if len(newCookies) != 1 || newCookies[0].MaxAge != 30*24*60*60 {
		t.Fatal("remember mode lost")
	}
	cookie = newCookies[0]
	var data struct {
		Session auth.Session `json:"session"`
	}
	mfaData(t, w, &data)
	headers = map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": data.Session.CSRFToken}
	w = request("GET", "settings/auth", nil, headers)
	assertAuthCode(t, w, 200, "")
	if !strings.Contains(w.Body.String(), `"notification_enabled":true`) || strings.Contains(w.Body.String(), "synthetic_test_bot") {
		t.Fatal("wrong notification state")
	}
	w = request("POST", "settings/auth/notification/disable", map[string]any{"current_admin_token": apiCredential, "revision": 3}, map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, w, 403, "csrf_failed")
	w = request("POST", "settings/auth/notification/disable", map[string]any{"current_admin_token": apiCredential, "revision": 3}, headers)
	assertAuthCode(t, w, 200, "")
	w = request("GET", "auth/session", nil, headers)
	assertAuthCode(t, w, 401, "unauthenticated")
}

func TestNotificationFailedAndUnknownEnrollmentHTTP(t *testing.T) {
	for _, row := range []struct {
		reply, status, code string
		http                int
	}{{`{"ok":false}`, "failed", "notification_failed", 502}, {`not-json`, "unknown", "notification_unknown", 503}} {
		t.Run(row.status, func(t *testing.T) {
			handler, _, base, codes := notificationRouterTest(t, row.reply)
			cookie, session := configureNotificationHTTP(t, handler, base)
			request := mfaRequests(t, handler)
			headers := map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}
			w := request("POST", "settings/auth/notification/enrollment", map[string]any{"current_admin_token": apiCredential, "revision": 2}, headers)
			challenge := notificationChallengeHTTP(t, w)
			code := <-codes
			if challenge.Delivery != row.status {
				t.Fatal("fake delivery success")
			}
			w = request("POST", "settings/auth/notification/confirm", map[string]string{"challenge_id": challenge.ID, "code": code}, headers)
			assertAuthCode(t, w, row.http, row.code)
			w = request("GET", "settings/auth", nil, headers)
			assertAuthCode(t, w, 200, "")
			if !strings.Contains(w.Body.String(), `"notification_enabled":false`) {
				t.Fatal("failed notification enabled")
			}
		})
	}
}

func TestNotificationConfigurationAuthenticationAndJSONBoundary(t *testing.T) {
	handler, _, base, _ := notificationRouterTest(t, `{"ok":true,"result":{"message_id":1}}`)
	request := mfaRequests(t, handler)
	input := map[string]any{"current_admin_token": apiCredential, "revision": 1, "telegram": notify.Telegram{APIBase: base, ChatID: "-12345", BotToken: "12345:synthetic_test_bot_token_123456"}}
	w := request("PUT", "settings/auth/notification", input, nil)
	assertAuthCode(t, w, 401, "unauthenticated")
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := map[string]string{"Cookie": cookie.String(), "X-CSRF-Token": session.CSRFToken}
	w = request("PUT", "settings/auth/notification", input, map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, w, 403, "csrf_failed")
	input["revision"] = 2
	w = request("PUT", "settings/auth/notification", input, headers)
	assertAuthCode(t, w, 409, "stale_revision")
	input["revision"] = 1
	input["unknown"] = "extra"
	w = request("PUT", "settings/auth/notification", input, headers)
	assertAuthCode(t, w, 400, "invalid_request")
	delete(input, "unknown")
	input["telegram"] = map[string]string{"api_base": "http://example.test", "chat_id": "-12345", "bot_token": "12345:synthetic_test_bot_token_123456"}
	w = request("PUT", "settings/auth/notification", input, headers)
	assertAuthCode(t, w, 400, "invalid_request")
	w = request("POST", "auth/resend-code", map[string]string{"challenge_id": strings.Repeat("a", 64), "mode": "bearer"}, nil)
	assertAuthCode(t, w, 400, "invalid_request")
	w = request("POST", "auth/resend-code", map[string]string{"challenge_id": "bad"}, nil)
	assertAuthCode(t, w, 401, "invalid_challenge")
}
