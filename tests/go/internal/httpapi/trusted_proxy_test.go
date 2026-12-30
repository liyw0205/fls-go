package httpapi

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/store"
)

func trustedPrefixes(t *testing.T, values ...string) []netip.Prefix {
	t.Helper()
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, prefix.Masked())
	}
	return result
}

func trustedProxyRouter(t *testing.T, setup bool, proxies []netip.Prefix) http.Handler {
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
	if setup {
		if err := service.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
			t.Fatal(err)
		}
	}
	return NewRouter("trusted-proxy-test", time.Now(), service, nil, Services{TrustedProxies: proxies})
}

// trustedProxyRequest sends a request with an explicit peer and optional
// listener identity. Unlike authRequest it never adds a default Origin, so
// header scenarios stay exact.
func trustedProxyRequest(t *testing.T, handler http.Handler, method, target, body, peer string, headers map[string][]string, listener string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if peer != "" {
		request.RemoteAddr = net.JoinHostPort(peer, "23456")
	}
	if listener != "" {
		request = request.WithContext(WithSetupListener(request.Context(), &net.TCPAddr{IP: net.ParseIP(listener), Port: 5700}))
		request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(listener), Port: 5700}))
	}
	request.Header.Set("Content-Type", "application/json")
	for key, values := range headers {
		for _, value := range values {
			request.Header.Add(key, value)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestTrustedProxiesAffectOnlyScheme(t *testing.T) {
	proxies := trustedPrefixes(t, "10.0.0.0/8", "2001:db8::/32")
	for _, row := range []struct {
		name     string
		peer     string
		proxies  []netip.Prefix
		tls      bool
		xfp      []string
		xff      string
		origin   string
		wantSame bool
	}{
		{name: "no proxies ignores forwarded https", peer: "10.1.2.3", xfp: []string{"https"}, origin: "http://example.test", wantSame: true},
		{name: "no proxies rejects https origin", peer: "10.1.2.3", xfp: []string{"https"}, origin: "https://example.test"},
		{name: "trusted proxy accepts https origin", peer: "10.1.2.3", proxies: proxies, xfp: []string{"https"}, origin: "https://example.test", wantSame: true},
		{name: "trusted proxy rejects http origin when forwarded https", peer: "10.1.2.3", proxies: proxies, xfp: []string{"https"}, origin: "http://example.test"},
		{name: "untrusted peer ignores forwarded https", peer: "192.0.2.5", proxies: proxies, xfp: []string{"https"}, origin: "http://example.test", wantSame: true},
		{name: "untrusted peer rejects https origin", peer: "192.0.2.5", proxies: proxies, xfp: []string{"https"}, origin: "https://example.test"},
		{name: "second trusted prefix matches", peer: "2001:db8::1", proxies: proxies, xfp: []string{"https"}, origin: "https://example.test", wantSame: true},
		{name: "ipv4 mapped peer matches ipv4 prefix", peer: "::ffff:10.1.2.3", proxies: proxies, xfp: []string{"https"}, origin: "https://example.test", wantSame: true},
		{name: "duplicate forwarded values rejected", peer: "10.1.2.3", proxies: proxies, xfp: []string{"https", "https"}, origin: "http://example.test", wantSame: true},
		{name: "combined forwarded value rejected", peer: "10.1.2.3", proxies: proxies, xfp: []string{"https,http"}, origin: "http://example.test", wantSame: true},
		{name: "uppercase forwarded value rejected", peer: "10.1.2.3", proxies: proxies, xfp: []string{"HTTPS"}, origin: "http://example.test", wantSame: true},
		{name: "empty forwarded value rejected", peer: "10.1.2.3", proxies: proxies, xfp: []string{""}, origin: "http://example.test", wantSame: true},
		{name: "forwarded http keeps plain scheme", peer: "10.1.2.3", proxies: proxies, xfp: []string{"http"}, origin: "http://example.test", wantSame: true},
		{name: "forwarded http cannot downgrade tls", peer: "10.1.2.3", proxies: proxies, tls: true, xfp: []string{"http"}, origin: "https://example.test", wantSame: true},
		{name: "tls request accepts https origin", peer: "192.0.2.5", tls: true, origin: "https://example.test", wantSame: true},
		{name: "host mismatch still rejected", peer: "10.1.2.3", proxies: proxies, xfp: []string{"https"}, origin: "https://hostile.test"},
		{name: "forwarded ip alone cannot change scheme", peer: "192.0.2.5", proxies: proxies, xff: "10.1.2.3", origin: "http://example.test", wantSame: true},
		{name: "forwarded ip cannot fake https origin", peer: "192.0.2.5", proxies: proxies, xff: "10.1.2.3", origin: "https://example.test"},
		{name: "trusted peer with forwarded ip still needs forwarded proto", peer: "10.1.2.3", proxies: proxies, xff: "192.0.2.5", origin: "http://example.test", wantSame: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := httptest.NewRequest("POST", "http://example.test/api/v1/tasks", nil)
			request.RemoteAddr = net.JoinHostPort(row.peer, "23456")
			request.Header.Set("Origin", row.origin)
			for _, value := range row.xfp {
				request.Header.Add("X-Forwarded-Proto", value)
			}
			if row.xff != "" {
				request.Header.Set("X-Forwarded-For", row.xff)
			}
			if row.tls {
				request.TLS = &tls.ConnectionState{}
			}
			if row.proxies != nil {
				request = request.WithContext(context.WithValue(request.Context(), trustedProxiesKey{}, row.proxies))
			}
			if got := sameOrigin(request, true); got != row.wantSame {
				t.Fatalf("sameOrigin = %v, want %v", got, row.wantSame)
			}
		})
	}
}

func TestTrustedProxyLoginCookieSecure(t *testing.T) {
	body := `{"username":"admin","password":"` + apiCredential + `","remember":true}`
	for _, row := range []struct {
		name      string
		proxies   []netip.Prefix
		peer      string
		origin    string
		xfp       []string
		xff       string
		wantCode  int
		wantError string
		secure    bool
	}{
		{name: "trusted proxy over plain http gets secure cookie", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "https://example.test", xfp: []string{"https"}, wantCode: 200, secure: true},
		{name: "trusted proxy ignores forwarded client ip", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "https://example.test", xfp: []string{"https"}, xff: "203.0.113.9", wantCode: 200, secure: true},
		{name: "untrusted peer forged https rejected", proxies: trustedPrefixes(t, "10.0.0.0/8"), peer: "127.0.0.1", origin: "https://example.test", xfp: []string{"https"}, wantCode: 403, wantError: "csrf_failed"},
		{name: "no proxies configured rejects forged https", peer: "127.0.0.1", origin: "https://example.test", xfp: []string{"https"}, wantCode: 403, wantError: "csrf_failed"},
		{name: "trusted proxy duplicate forwarded protos rejected", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "https://example.test", xfp: []string{"https", "https"}, wantCode: 403, wantError: "csrf_failed"},
		{name: "trusted proxy combined forwarded proto rejected", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "https://example.test", xfp: []string{"https,http"}, wantCode: 403, wantError: "csrf_failed"},
		{name: "trusted proxy must still present matching scheme", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "http://example.test", xfp: []string{"https"}, wantCode: 403, wantError: "csrf_failed"},
		{name: "trusted proxy without forwarded proto stays plain", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "http://example.test", wantCode: 200, secure: false},
		{name: "trusted proxy with forwarded http stays plain", proxies: trustedPrefixes(t, "127.0.0.0/8"), peer: "127.0.0.1", origin: "http://example.test", xfp: []string{"http"}, wantCode: 200, secure: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := trustedProxyRouter(t, true, row.proxies)
			headers := map[string][]string{"Origin": {row.origin}}
			if len(row.xfp) > 0 {
				headers["X-Forwarded-Proto"] = row.xfp
			}
			if row.xff != "" {
				headers["X-Forwarded-For"] = []string{row.xff}
			}
			response := trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", body, row.peer, headers, "")
			if response.Code != row.wantCode {
				t.Fatalf("status %d want %d: %s", response.Code, row.wantCode, response.Body.String())
			}
			if row.wantError != "" {
				if !strings.Contains(response.Body.String(), `"code":"`+row.wantError+`"`) {
					t.Fatalf("body %s", response.Body.String())
				}
				if len(response.Result().Cookies()) != 0 {
					t.Fatal("rejected login set cookies")
				}
				return
			}
			assertSessionCookies(t, response.Result().Cookies(), row.secure, 30*24*60*60)
		})
	}
}

func TestTrustedProxyLogoutAndRotationUseScheme(t *testing.T) {
	handler := trustedProxyRouter(t, true, trustedPrefixes(t, "127.0.0.0/8"))
	loginHeaders := map[string][]string{"Origin": {"https://example.test"}, "X-Forwarded-Proto": {"https"}}
	response := trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", `{"username":"admin","password":"`+apiCredential+`"}`, "127.0.0.1", loginHeaders, "")
	if response.Code != 200 {
		t.Fatalf("login %d %s", response.Code, response.Body.String())
	}
	cookies := response.Result().Cookies()
	assertSessionCookies(t, cookies, true, 0)
	var data struct {
		Session auth.Session `json:"session"`
	}
	mfaData(t, response, &data)
	headers := map[string][]string{
		"Cookie":            {cookies[0].String()},
		"X-CSRF-Token":      {data.Session.CSRFToken},
		"Origin":            {"https://example.test"},
		"X-Forwarded-Proto": {"https"},
	}
	response = trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/settings/password",
		`{"current_password":"`+apiCredential+`","new_password":"synthetic-next-proxy-credential","revision":1}`, "127.0.0.1", headers, "")
	if response.Code != 200 {
		t.Fatalf("rotate %d %s", response.Code, response.Body.String())
	}
	assertSessionCookies(t, response.Result().Cookies(), true, -1)

	handler = trustedProxyRouter(t, true, trustedPrefixes(t, "127.0.0.0/8"))
	response = trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", `{"username":"admin","password":"`+apiCredential+`"}`, "127.0.0.1", loginHeaders, "")
	if response.Code != 200 {
		t.Fatalf("login %d %s", response.Code, response.Body.String())
	}
	cookies = response.Result().Cookies()
	mfaData(t, response, &data)
	headers = map[string][]string{
		"Cookie":            {cookies[0].String()},
		"X-CSRF-Token":      {data.Session.CSRFToken},
		"Origin":            {"https://example.test"},
		"X-Forwarded-Proto": {"https"},
	}
	response = trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/logout", "", "127.0.0.1", headers, "")
	if response.Code != 200 {
		t.Fatalf("logout %d %s", response.Code, response.Body.String())
	}
	assertSessionCookies(t, response.Result().Cookies(), true, -1)
}

func TestTrustedProxiesKeepForwardedAddressUntrusted(t *testing.T) {
	handler := trustedProxyRouter(t, true, trustedPrefixes(t, "127.0.0.0/8"))
	for i := 0; i < 7; i++ {
		response := trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/login", `{}`,
			"127.0.0.1", map[string][]string{
				"Origin":            {"https://example.test"},
				"X-Forwarded-Proto": {"https"},
				"X-Forwarded-For":   {fmt.Sprintf("192.0.2.%d", i+1)},
			}, "")
		if i < 5 {
			assertAuthCode(t, response, 400, "invalid_request")
		} else {
			assertAuthCode(t, response, 429, "rate_limited")
		}
	}
}

func TestTrustedProxyDoesNotRelaxLocalSetup(t *testing.T) {
	handler := trustedProxyRouter(t, false, trustedPrefixes(t, "127.0.0.0/8"))
	response := trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup",
		`{"username":"admin","password":"12345678"}`, "127.0.0.1", map[string][]string{"Origin": {"http://example.test"}}, "127.0.0.1")
	assertAuthCode(t, response, 201, "")

	handler = trustedProxyRouter(t, false, trustedPrefixes(t, "127.0.0.0/8"))
	response = trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup",
		`{"username":"admin","password":"12345678"}`, "127.0.0.1", map[string][]string{
			"Origin":            {"https://example.test"},
			"X-Forwarded-Proto": {"https"},
		}, "127.0.0.1")
	if response.Code != 403 || !strings.Contains(response.Body.String(), `"local_setup_required"`) {
		t.Fatalf("setup accepted through trusted proxy: %d %s", response.Code, response.Body.String())
	}
	status := trustedProxyRequest(t, handler, "GET", "http://example.test/api/v1/auth/setup", "", "127.0.0.1", nil, "127.0.0.1")
	if !strings.Contains(status.Body.String(), `"required":true`) {
		t.Fatal("rejected setup mutated account")
	}
}

func TestTrustedProxySetupHeaderAloneRejected(t *testing.T) {
	handler := trustedProxyRouter(t, false, trustedPrefixes(t, "127.0.0.0/8"))
	response := trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup",
		`{"username":"admin","password":"12345678"}`, "127.0.0.1", map[string][]string{
			"Origin":            {"http://example.test"},
			"X-Forwarded-Proto": {"https"},
		}, "127.0.0.1")
	if response.Code != 403 {
		t.Fatalf("setup accepted with forwarded proto: %d %s", response.Code, response.Body.String())
	}
	status := trustedProxyRequest(t, handler, "GET", "http://example.test/api/v1/auth/setup", "", "127.0.0.1", nil, "127.0.0.1")
	if !strings.Contains(status.Body.String(), `"required":true`) {
		t.Fatal("rejected setup mutated account")
	}

	// A forwarded protocol header from a trusted proxy is itself enough to
	// keep local manual setup closed.
	handler = trustedProxyRouter(t, false, trustedPrefixes(t, "127.0.0.0/8"))
	response = trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup",
		`{"username":"admin","password":"12345678"}`, "127.0.0.1", map[string][]string{
			"Origin":            {"https://example.test"},
			"X-Forwarded-Proto": {"https"},
		}, "127.0.0.1")
	if response.Code != 403 || !strings.Contains(response.Body.String(), `"local_setup_required"`) {
		t.Fatalf("forced setup through trusted proxy accepted: %d %s", response.Code, response.Body.String())
	}
}

func TestTrustedProxyRouterIsPerRouter(t *testing.T) {
	// A router without trusted proxies must never learn them from a request.
	handler := trustedProxyRouter(t, true, nil)
	response := trustedProxyRequest(t, handler, "POST", "http://example.test/api/v1/auth/login",
		`{"username":"admin","password":"`+apiCredential+`"}`, "127.0.0.1",
		map[string][]string{"Origin": {"https://example.test"}, "X-Forwarded-Proto": {"https"}}, "")
	assertAuthCode(t, response, 403, "csrf_failed")
}
