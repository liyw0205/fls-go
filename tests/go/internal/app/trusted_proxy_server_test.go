package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func startTrustedProxyServer(t *testing.T, proxies []netip.Prefix) string {
	t.Helper()
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: directory, TrustedProxies: proxies}, slog.New(slog.NewJSONHandler(addressLog{ready}, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case address := <-ready:
		return address
	case err := <-done:
		t.Fatalf("startup failed: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("startup timeout")
	}
	return ""
}

func trustLoopbackPrefixes(t *testing.T) []netip.Prefix {
	t.Helper()
	prefix, err := netip.ParsePrefix("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	return []netip.Prefix{prefix.Masked()}
}

func TestServeTrustedProxyCookieEndToEnd(t *testing.T) {
	address := startTrustedProxyServer(t, trustLoopbackPrefixes(t))
	client := &http.Client{Timeout: 10 * time.Second}
	setup, err := http.NewRequest("POST", "http://"+address+"/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"12345678"}`))
	if err != nil {
		t.Fatal(err)
	}
	setup.Header.Set("Content-Type", "application/json")
	setup.Header.Set("Origin", "http://"+address)
	response, err := client.Do(setup)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("setup %d: %s", response.StatusCode, body)
	}

	login := func(origin string, forwarded string) *http.Response {
		t.Helper()
		request, err := http.NewRequest("POST", "http://"+address+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"12345678","remember":true}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", origin)
		if forwarded != "" {
			request.Header.Set("X-Forwarded-Proto", forwarded)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { response.Body.Close() })
		return response
	}
	response = login("https://"+address, "https")
	body, _ = io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("proxy login %d: %s", response.StatusCode, body)
	}
	cookies := response.Cookies()
	if len(cookies) != 2 {
		t.Fatalf("cookies %d", len(cookies))
	}
	for _, cookie := range cookies {
		if !cookie.Secure || !cookie.HttpOnly {
			t.Fatalf("proxy cookie not secure: %+v", cookie)
		}
	}
	// A client-forged protocol header cannot change the plain HTTP origin rule.
	response = login("http://"+address, "")
	body, _ = io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("plain login %d: %s", response.StatusCode, body)
	}
	for _, cookie := range response.Cookies() {
		if cookie.Secure {
			t.Fatalf("plain cookie unexpectedly secure: %+v", cookie)
		}
	}
	// Inside a trusted CIDR, multiple forwarded protocol values stay untrusted.
	request, err := http.NewRequest("POST", "http://"+address+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"12345678"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://"+address)
	request.Header.Add("X-Forwarded-Proto", "https")
	request.Header.Add("X-Forwarded-Proto", "https")
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "csrf_failed") {
		t.Fatalf("multiple forwarded protos accepted: %d %s", response.StatusCode, body)
	}
}

func TestServeUntrustedProxyHeaderStaysIgnored(t *testing.T) {
	address := startTrustedProxyServer(t, nil)
	client := &http.Client{Timeout: 10 * time.Second}
	setup, err := http.NewRequest("POST", "http://"+address+"/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"12345678"}`))
	if err != nil {
		t.Fatal(err)
	}
	setup.Header.Set("Content-Type", "application/json")
	setup.Header.Set("Origin", "http://"+address)
	response, err := client.Do(setup)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("setup %d", response.StatusCode)
	}
	request, err := http.NewRequest("POST", "http://"+address+"/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"12345678"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://"+address)
	request.Header.Set("X-Forwarded-Proto", "https")
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "csrf_failed") {
		t.Fatalf("forged forwarded proto accepted without --trusted-proxies: %d %s", response.StatusCode, body)
	}

	// A trusted loopback peer still cannot use the proxy path for manual setup.
	address = startTrustedProxyServer(t, trustLoopbackPrefixes(t))
	setup, err = http.NewRequest("POST", "http://"+address+"/api/v1/auth/setup", strings.NewReader(`{"username":"admin","password":"12345678"}`))
	if err != nil {
		t.Fatal(err)
	}
	setup.Header.Set("Content-Type", "application/json")
	setup.Header.Set("Origin", "https://"+address)
	setup.Header.Set("X-Forwarded-Proto", "https")
	response, err = client.Do(setup)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("setup through trusted proxy accepted: %d %s", response.StatusCode, body)
	}
}
