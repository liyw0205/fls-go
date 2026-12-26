package serviceproxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"fls-go/internal/store"
)

func insertRequestProxy(t *testing.T, db *store.Store, typ, address string) string {
	t.Helper()
	id := "proxy_22222222222222222222222222222222"
	host, port, prefix := "", any(nil), ""
	if typ == "github" {
		prefix = address
	} else {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		host, port = u.Hostname(), u.Port()
	}
	_, err := db.DB.Exec(`INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,?,?,?,?,'',NULL,?,1,1,?,?)`, id, "test", typ, host, port, prefix, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestNetworkProxyFailureRetriesDirectGETButNotPOST(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	proxyCalls, directCalls := 0, 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls++
		if !r.URL.IsAbs() {
			t.Errorf("request did not use HTTP proxy: %s", r.URL)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directCalls++
		fmt.Fprint(w, "direct payload")
	}))
	defer target.Close()
	m := New(db)
	id := insertRequestProxy(t, db, "http", proxy.URL)
	if _, err := m.Save(ctx, Bindings{"panel_update": id}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		request, _ := http.NewRequestWithContext(ctx, method, target.URL, nil)
		response, warning, err := m.Do("panel_update", target.Client(), request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if method == http.MethodGet && (string(body) != "direct payload" || !strings.Contains(warning, "直连")) {
			t.Fatalf("GET did not fall back with warning: %q %q", body, warning)
		}
		if method == http.MethodPost && (response.StatusCode != http.StatusBadGateway || warning != "") {
			t.Fatalf("unsafe POST was retried: %d %q", response.StatusCode, warning)
		}
	}
	if proxyCalls != 2 || directCalls != 1 {
		t.Fatalf("unexpected request chain: proxy=%d direct=%d", proxyCalls, directCalls)
	}
}

type requestTransport func(*http.Request) (*http.Response, error)

func (f requestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitPrefixUsesURLRewriteAndDirectFallback(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var paths []string
	prefix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.RequestURI)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer prefix.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "original") }))
	defer target.Close()
	targetURL, _ := url.Parse(target.URL)
	var directURLs []string
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: time.Second, Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "github.com" || r.URL.Hostname() == "raw.githubusercontent.com" || r.URL.Hostname() == "cdn.jsdelivr.net" || r.URL.Hostname() == "example.com" {
			directURLs = append(directURLs, r.URL.String())
			r = r.Clone(r.Context())
			u := *r.URL
			u.Scheme, u.Host = targetURL.Scheme, targetURL.Host
			r.URL = &u
		}
		return transport.RoundTrip(r)
	})}
	m := New(db)
	id := insertRequestProxy(t, db, "github", prefix.URL+"/")
	if _, err := m.Save(ctx, Bindings{"online_scripts": id}); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"https://github.com/a/b/releases/download/v1/file", "https://raw.githubusercontent.com/a/b/main/script.py", "https://cdn.jsdelivr.net/gh/a/b@main/index.json", "https://example.com/unrelated"} {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		response, warning, err := m.Do("online_scripts", client, request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if raw != "https://example.com/unrelated" && !strings.Contains(warning, "加速源不可用") {
			t.Fatalf("accelerator failure not reported for %s: %q", raw, warning)
		}
	}
	if len(paths) != 3 || paths[0] != "/https://github.com/a/b/releases/download/v1/file" || paths[1] != "/https://raw.githubusercontent.com/a/b/main/script.py" || paths[2] != "/https://raw.githubusercontent.com/a/b/main/index.json" {
		t.Fatalf("prefix was not a URL rewrite: %v", paths)
	}
	if len(directURLs) != 4 || directURLs[2] != "https://cdn.jsdelivr.net/gh/a/b@main/index.json" {
		t.Fatalf("fallback did not preserve original URL: %v", directURLs)
	}
}
