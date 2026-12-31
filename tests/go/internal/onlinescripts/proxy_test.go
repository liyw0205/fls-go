package onlinescripts

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/serviceproxy"
	"fls-go/internal/store"
)

type onlineProxyTransport func(*http.Request) (*http.Response, error)

func (f onlineProxyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuiltinAcceleratorRefreshesDefaultCatalogAndDownloadsRawScript(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var urls []string
	client := &http.Client{Timeout: time.Second, Transport: onlineProxyTransport(func(r *http.Request) (*http.Response, error) {
		urls = append(urls, r.URL.String())
		body := "[]"
		if strings.Contains(r.URL.Path, "script.py") {
			body = "print('installed')"
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	s, err := New(db, client)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	m := serviceproxy.New(db)
	if _, err := m.Save(ctx, serviceproxy.Bindings{"online_scripts": "builtin:gh-proxy"}); err != nil {
		t.Fatal(err)
	}
	s.SetProxyManager(m)
	id := defaultSourceID
	change, err := s.Handler(ctx, jobs.Job{Kind: RefreshKind, ResourceType: "online_source", ResourceID: &id, Input: []byte(`{"source_id":"default"}`)}, nil)
	if err != nil || change.State != "succeeded" {
		t.Fatalf("default catalog refresh: %+v %v", change, err)
	}
	if err := s.SetRuntimeRoot(root); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(root, "test.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	link := "https://raw.githubusercontent.com/a/b/main/script.py"
	if err := s.downloadRaw(ctx, installInput{Link: link, LinkName: "script.py"}, s.scriptsRoot, "script.py", "test", log, nil); err != nil {
		t.Fatal(err)
	}
	if len(urls) != 2 || urls[0] != "https://gh-proxy.com/https://raw.githubusercontent.com/liyw0205/fls-scripts/main/index.json" || urls[1] != "https://gh-proxy.com/"+link {
		t.Fatalf("builtin was not applied to real requests: %v", urls)
	}
	content, err := s.scriptsRoot.ReadFile("script.py")
	if err != nil || string(content) != "print('installed')" {
		t.Fatalf("script not actually published: %q %v", content, err)
	}
	for _, entry := range s.installEnvWithProxy(ctx) {
		if strings.Contains(strings.ToUpper(entry), "_PROXY=") {
			t.Fatalf("URL prefix became a CONNECT proxy: %s", entry)
		}
	}
}

func TestUnavailableNetworkProxyRefreshesDirectAndRecordsWarning(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	proxyCalls := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyCalls++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	direct := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "[]") }))
	defer direct.Close()
	client := direct.Client()
	client.Timeout = time.Second
	s, err := New(db, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("UPDATE online_sources SET url=? WHERE id=?", direct.URL, defaultSourceID); err != nil {
		t.Fatal(err)
	}
	id := "proxy_33333333333333333333333333333333"
	_, port, _ := strings.Cut(strings.TrimPrefix(proxy.URL, "http://"), ":")
	if _, err := db.DB.Exec(`INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,'test','http','127.0.0.1',?,'',NULL,'',1,1,?,?)`, id, port, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	m := serviceproxy.New(db)
	if _, err := m.Save(ctx, serviceproxy.Bindings{"online_scripts": id}); err != nil {
		t.Fatal(err)
	}
	s.SetProxyManager(m)
	sourceID := defaultSourceID
	change, err := s.Handler(ctx, jobs.Job{Kind: RefreshKind, ResourceType: "online_source", ResourceID: &sourceID, Input: []byte(`{"source_id":"default"}`)}, nil)
	if err != nil || change.State != "succeeded" || proxyCalls != 1 {
		t.Fatalf("direct fallback: %+v %v proxyCalls=%d", change, err, proxyCalls)
	}
	catalog, err := s.List(ctx, 1, 20, "", "")
	if err != nil || !strings.Contains(catalog.Source.SyncMessage, "直连") {
		t.Fatalf("fallback warning not in visible sync state: %+v %v", catalog.Source, err)
	}
}
