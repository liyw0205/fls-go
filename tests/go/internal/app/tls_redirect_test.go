package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTLSRedirectHandler(t *testing.T) {
	cases := []struct {
		name     string
		host     string
		target   string
		tlsPort  int
		want     string
		wantCode int
	}{
		{"plain host default port", "panel.example", "/", 443, "https://panel.example/", 308},
		{"non standard port", "panel.example", "/tasks?page=2", 5700, "https://panel.example:5700/tasks?page=2", 308},
		{"host with port", "127.0.0.1:8080", "/healthz", 5700, "https://127.0.0.1:5700/healthz", 308},
		{"ipv6 literal", "[::1]:8080", "/x", 5700, "https://[::1]:5700/x", 308},
		{"reject evil host", "bad host!", "/", 5700, "", 400},
		{"reject proxy userinfo", "evil:pass@github.com", "/", 443, "", 400},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			target := "/"
			if testCase.target != "" {
				target = testCase.target
			}
			request, err := http.NewRequest("GET", "http://placeholder.local"+target, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Host = testCase.host
			recorder := &statusRecorder{headerMap: http.Header{}}
			tlsRedirectHandler(testCase.tlsPort).ServeHTTP(recorder, request)
			if recorder.code != testCase.wantCode {
				t.Fatalf("code %d want %d", recorder.code, testCase.wantCode)
			}
			if got := recorder.headerMap.Get("Location"); got != testCase.want {
				t.Fatalf("Location %q want %q", got, testCase.want)
			}
			if len(recorder.cookies) > 0 {
				t.Fatal("the redirect must never set cookies")
			}
		})
	}
}

type statusRecorder struct {
	code      int
	headerMap http.Header
	cookies   []*http.Cookie
	body      strings.Builder
}

func (r *statusRecorder) Header() http.Header { return r.headerMap }
func (r *statusRecorder) Write(data []byte) (int, error) {
	return r.body.Write(data)
}
func (r *statusRecorder) WriteHeader(code int)          { r.code = code }
func (r *statusRecorder) SetCookie(cookie *http.Cookie) { r.cookies = append(r.cookies, cookie) }

type dualLog struct {
	mu       sync.Mutex
	listen   chan string
	redirect chan string
}

func (log *dualLog) Write(data []byte) (int, error) {
	var record struct {
		Message string `json:"msg"`
		Address string `json:"address"`
	}
	if err := json.Unmarshal(data, &record); err == nil && record.Address != "" {
		switch record.Message {
		case "listening":
			select {
			case log.listen <- record.Address:
			default:
			}
		case "redirect listening":
			select {
			case log.redirect <- record.Address:
			default:
			}
		}
	}
	return len(data), nil
}

func TestServeHTTPSRedirectListener(t *testing.T) {
	cert := newTLSTestCert(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &dualLog{listen: make(chan string, 1), redirect: make(chan string, 1)}
	done := make(chan error, 1)
	cfg := Config{ManualSetup: true, Listen: "127.0.0.1:0", DataDir: directory, TLSCert: cert.CertPath, TLSKey: cert.KeyPath, TLSRedirect: "0"}
	cfg.resolvedRedirect = ":0"
	go func() {
		done <- Run(ctx, cfg, slog.New(slog.NewJSONHandler(logs, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	var secure, redirect string
	for _, pair := range []struct {
		target *string
		ch     chan string
	}{{&secure, logs.listen}, {&redirect, logs.redirect}} {
		select {
		case *pair.target = <-pair.ch:
		case err := <-done:
			t.Fatalf("startup failed: %v", err)
		case <-time.After(15 * time.Second):
			t.Fatal("startup timeout")
		}
	}
	plain := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := plain.Get("http://" + redirect + "/tasks?page=2&x=%C3%A4")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusPermanentRedirect {
		t.Fatalf("redirect status %d: %s", response.StatusCode, body)
	}
	want := "https://" + secure + "/tasks?page=2&x=%C3%A4"
	if got := response.Header.Get("Location"); got != want {
		t.Fatalf("Location %q want %q", got, want)
	}
	// And the TLS side really serves the panel.
	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: cert.Pool}}
	defer transport.CloseIdleConnections()
	secureClient := &http.Client{Timeout: 10 * time.Second, Transport: transport}
	health, err := secureClient.Get("https://" + secure + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	health.Body.Close()
	if health.StatusCode != 200 {
		t.Fatalf("secure health: %d", health.StatusCode)
	}
}

func TestConfigTLSRedirectRequiresTLS(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLS_GO_DATA_DIR", root)
	t.Setenv("FLS_GO_LISTEN", "")
	if _, err := ParseConfig([]string{"--tls-redirect", "8080"}); err == nil {
		t.Fatal("tls-redirect accepted without certificate material")
	}
	cert := newTLSTestCert(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	cfg, err := ParseConfig([]string{"--tls-cert", cert.CertPath, "--tls-key", cert.KeyPath, "--tls-redirect", "8080"})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.RedirectAddress(); got != "0.0.0.0:8080" {
		t.Fatalf("redirect address %q", got)
	}
	if _, err := ParseConfig([]string{"--tls-cert", filepath.Join(root, "none.crt"), "--tls-key", filepath.Join(root, "none.key"), "--tls-redirect", "bogus"}); err == nil {
		t.Fatal("invalid redirect accepted")
	}
}

func TestRedirectHostValidation(t *testing.T) {
	if !validHostname("panel.example") || validHostname("bad host") || validHostname("") {
		t.Fatal("host shape validation")
	}
	_ = os.Stdout
}
