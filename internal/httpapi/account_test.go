package httpapi

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccountSetupRequiresLocalListenerPeerAndOrigin(t *testing.T) {
	for _, row := range []struct{ listener, peer, origin, forwarded string }{
		{"0.0.0.0", "127.0.0.1", "http://example.test", ""},
		{"127.0.0.1", "192.0.2.1", "http://example.test", ""},
		{"127.0.0.1", "127.0.0.1", "", ""},
		{"127.0.0.1", "127.0.0.1", "http://hostile.test", ""},
		{"127.0.0.1", "127.0.0.1", "http://example.test", "127.0.0.1"},
	} {
		handler, _ := authRouterTest(t, false)
		r := httptest.NewRequest("POST", "http://example.test/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"12345678"}`))
		r = r.WithContext(WithSetupListener(r.Context(), &net.TCPAddr{IP: net.ParseIP(row.listener), Port: 5700}))
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(row.listener), Port: 5700}))
		r.RemoteAddr = net.JoinHostPort(row.peer, "23456")
		r.Header.Set("Origin", row.origin)
		r.Header.Set("Content-Type", "application/json")
		if row.forwarded != "" {
			r.Header.Set("X-Forwarded-For", row.forwarded)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("nonlocal setup accepted", w.Code, w.Body.String())
		}
		status := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/setup", "", nil)
		if !strings.Contains(status.Body.String(), `"required":true`) {
			t.Fatal("rejected setup mutated account")
		}
	}
}

func TestAccountHTTPRejectsOldCredentialFieldsAndAcceptsUnicodePassword(t *testing.T) {
	handler, _ := authRouterTest(t, false)
	w := authRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup", `{"bootstrap_token":"old","admin_token":"synthetic-admin-token"}`, nil)
	assertAuthCode(t, w, 400, "invalid_request")
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup", `{"username":"Admin.User","password":"密码密码密码密码"}`, nil)
	assertAuthCode(t, w, 201, "")
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", `{"admin_token":"密码密码密码密码"}`, nil)
	assertAuthCode(t, w, 400, "invalid_request")
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", `{"username":"Admin.User","password":"密码密码密码密码","mode":"bearer"}`, nil)
	assertAuthCode(t, w, 200, "")
	if strings.Contains(w.Body.String(), "密码") {
		t.Fatal("password returned")
	}
}
