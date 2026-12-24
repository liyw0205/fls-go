package panelupdate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/buildinfo"
)

func TestInfoAndReleasesAndSourceValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/liyw0205/fls-go/releases" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "v0.1.0-dev.27", "body": "新功能：面板在线更新", "draft": false, "prerelease": true},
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
	if info.Current != buildinfo.Current().Version || info.Latest != "v0.1.0-dev.27" || !info.Available {
		t.Fatalf("unexpected info: %+v", info)
	}
	releases, err := m.Releases(context.Background())
	if err != nil || len(releases) != 2 {
		t.Fatalf("expected 2 non-draft releases: %d %v", len(releases), err)
	}
	if _, err := m.Start("bad-version", "direct"); err == nil {
		t.Fatal("invalid tag must be rejected")
	}
	if _, err := m.Start("v0.1.0-dev.27", "unknown-source"); err == nil {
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
