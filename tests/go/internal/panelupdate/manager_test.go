package panelupdate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/buildinfo"
	"fls-go/internal/serviceproxy"
	"fls-go/internal/store"
)

func TestInfoAndReleasesAndSourceValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/liyw0205/fls-go/releases" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "v0.1.1-dev.27", "body": "新功能：面板在线更新", "draft": false, "prerelease": true},
				{"tag_name": "v0.1.0-dev.26", "body": "旧版本", "draft": false, "prerelease": true},
				{"tag_name": "v0.1.0-dev.28-draft", "body": "草稿", "draft": true},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	oldAPI := githubAPIBase
	githubAPIBase = srv.URL
	defer func() { githubAPIBase = oldAPI }()

	dir := t.TempDir()
	m := New(dir, "/tmp/nonexistent-binary")
	info, err := m.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Current != buildinfo.Current().Version || info.Latest != "v0.1.1-dev.27" || !info.Available {
		t.Fatalf("unexpected info: %+v", info)
	}
	releases, err := m.Releases(context.Background())
	if err != nil || len(releases) != 2 {
		t.Fatalf("expected 2 non-draft releases: %d %v", len(releases), err)
	}
	if _, err := m.Start("bad-version", "direct"); err == nil {
		t.Fatal("invalid tag must be rejected")
	}
	if _, err := m.Start("v0.1.1-dev.27", "unknown-source"); err == nil {
		t.Fatal("unknown source must be rejected")
	}
	st := m.State()
	if st.Phase != "idle" {
		t.Fatalf("invalid start must not change state: %+v", st)
	}
	_ = os.WriteFile
	_ = strings.TrimSpace
	_ = filepath.Join
}

func TestPanelReleaseAndDownloadUseDirectFallbackWithWarning(t *testing.T) {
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
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "releases") {
			w.Write([]byte(`[{"tag_name":"v0.1.1-dev.27","draft":false}]`))
			return
		}
		w.Write([]byte("SHA256SUMS payload"))
	}))
	defer target.Close()
	id := "proxy_44444444444444444444444444444444"
	_, port, _ := strings.Cut(strings.TrimPrefix(proxy.URL, "http://"), ":")
	if _, err := db.DB.Exec(`INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,'test','http','127.0.0.1',?,'',NULL,'',1,1,?,?)`, id, port, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	pm := serviceproxy.New(db)
	if _, err := pm.Save(ctx, serviceproxy.Bindings{"panel_update": id}); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir(), "")
	m.SetProxyManager(pm)
	oldAPI := githubAPIBase
	githubAPIBase = target.URL
	defer func() { githubAPIBase = oldAPI }()
	info, err := m.Info(ctx)
	if err != nil || info.Latest != "v0.1.1-dev.27" || !strings.Contains(info.Warning, "直连") {
		t.Fatalf("release fallback failed: %+v %v", info, err)
	}
	body, err := m.downloadSmall(ctx, target.URL+"/SHA256SUMS")
	if err != nil || string(body) != "SHA256SUMS payload" || !strings.Contains(m.State().Warning, "直连") || proxyCalls != 2 {
		t.Fatalf("download fallback failed: %q %v state=%+v proxy=%d", body, err, m.State(), proxyCalls)
	}
}

func TestPanelBuiltinSourceTestAppliesPrefixOnceAndFallsBack(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pm := serviceproxy.New(db)
	if _, err := pm.Save(ctx, serviceproxy.Bindings{"panel_update": "builtin:gh-proxy"}); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir(), "")
	m.SetProxyManager(pm)
	m.cacheAt, m.cacheReleases = time.Now(), []Release{{Tag: "v0.1.1-dev.27"}}
	var urls []string
	m.downloadClient.Transport = roundTripperFuncUpdate(func(r *http.Request) (*http.Response, error) {
		urls = append(urls, r.URL.String())
		status, body := http.StatusBadGateway, "unavailable"
		if r.URL.Host == "github.com" {
			status, body = http.StatusOK, string([]byte{0x1f, 0x8b, 0, 0})
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	result, err := m.TestSource(ctx, "direct")
	if err != nil || !result.OK || !strings.Contains(result.Warning, "直连") || len(urls) != 2 || urls[0] != "https://gh-proxy.com/"+urls[1] {
		t.Fatalf("bound source test chain failed: %+v %v urls=%v", result, err, urls)
	}
}
