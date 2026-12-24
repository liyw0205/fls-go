package panelupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"fls-go/internal/buildinfo"
)

var (
	sources = []Source{
		{ID: "direct", Name: "GitHub 直连", Base: ""},
		{ID: "gh-proxy", Name: "gh-proxy.com 加速", Base: "https://gh-proxy.com/"},
		{ID: "ghfast", Name: "ghfast.top 加速", Base: "https://ghfast.top/"},
		{ID: "ghproxy-net", Name: "ghproxy.net 加速", Base: "https://ghproxy.net/"},
		{ID: "ghproxy-icu", Name: "ghproxy.icu 加速", Base: "https://ghproxy.icu/"},
	}
	sourceByID = func() map[string]Source {
		m := map[string]Source{}
		for _, s := range sources {
			m[s.ID] = s
		}
		return m
	}()
)

func Sources() []Source {
	out := make([]Source, len(sources))
	copy(out, sources)
	return out
}

func findSourceWithCustom(id, customURL string) (Source, error) {
	if strings.HasPrefix(id, "custom:") {
		raw := strings.TrimSpace(strings.TrimPrefix(id, "custom:"))
		if raw == "" {
			raw = strings.TrimSpace(customURL)
		}
		return normalizeCustomSource(raw)
	}
	if id == "" {
		return sources[0], nil
	}
	s, ok := sourceByID[id]
	if !ok {
		return Source{}, errors.New("未知的下载源")
	}
	return s, nil
}

func normalizeCustomSource(raw string) (Source, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Source{}, errors.New("请输入加速源地址")
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && (strings.HasPrefix(u.Host, "127.") || strings.HasPrefix(u.Host, "localhost")))) {
		return Source{}, errors.New("加速源地址无效，必须是 https:// 开头的网址")
	}
	clean := u.Scheme + "://" + u.Host + "/"
	if u.Path != "" && u.Path != "/" {
		clean = u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/") + "/"
	}
	return Source{ID: "custom:" + clean, Name: "自定义加速源 (" + u.Host + ")", Base: clean}, nil
}

func findSource(id string) (Source, error) { return findSourceWithCustom(id, "") }

var githubAPIBase = "https://api.github.com"

func githubAPIClient() *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("redirect limit exceeded")
			}
			if req.URL.Scheme != "https" {
				return errors.New("https required")
			}
			return nil
		},
	}
}

type githubReleaseRaw struct {
	TagName     string `json:"tag_name"`
	Body        string `json:"body"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
}

func (m *Manager) fetchReleases(ctx context.Context) ([]Release, error) {
	m.cacheMu.Lock()
	if time.Since(m.cacheAt) < 5*time.Minute && len(m.cacheReleases) > 0 {
		out := append([]Release(nil), m.cacheReleases...)
		m.cacheMu.Unlock()
		return out, nil
	}
	m.cacheMu.Unlock()

	client := githubAPIClient()
	if m.proxyMgr != nil {
		if c, err := m.proxyMgr.HTTPClient(ctx, "panel_update", 25*time.Second); err == nil && c != nil {
			c.CheckRedirect = client.CheckRedirect
			client = c
		}
	}
	releases := make([]Release, 0, 100)
	for page := 1; page <= 1 && len(releases) < 100; page++ {
		u := fmt.Sprintf("%s/repos/liyw0205/fls-go/releases?per_page=20&page=%d", githubAPIBase, page)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "fls-go-panel-updater")
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("无法连接 GitHub 获取版本列表：%w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("获取版本列表失败（HTTP %d）", resp.StatusCode)
		}
		var raw []githubReleaseRaw
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, errors.New("GitHub 返回的版本数据格式不正确")
		}
		for _, item := range raw {
			if item.Draft || !validTag(item.TagName) {
				continue
			}
			releases = append(releases, Release{
				Tag: item.TagName, Body: item.Body, Prerelease: item.Prerelease,
				PublishedAt: item.PublishedAt, HTMLURL: item.HTMLURL,
			})
		}
		if len(raw) < 20 {
			break
		}
	}
	sort.SliceStable(releases, func(i, j int) bool {
		return semverLess(releases[j].Tag, releases[i].Tag)
	})
	if len(releases) > 100 {
		releases = releases[:100]
	}
	m.cacheMu.Lock()
	m.cacheReleases = releases
	m.cacheAt = time.Now()
	m.cacheMu.Unlock()
	return releases, nil
}

func (m *Manager) Info(ctx context.Context) (Info, error) {
	info := Info{Current: buildinfo.Current().Version, CurrentTag: "v" + buildinfo.Current().Version}
	releases, err := m.fetchReleases(ctx)
	if err != nil {
		info.Reason = err.Error()
		return info, err
	}
	if len(releases) > 0 {
		info.Latest = releases[0].Tag
		info.Available = semverLess(info.CurrentTag, releases[0].Tag)
		info.Installable = m.canSelfUpdate()
		if !info.Installable {
			info.Reason = "当前安装位置不支持自动替换程序文件"
		}
	}
	return info, nil
}

func (m *Manager) Releases(ctx context.Context) ([]Release, error) {
	return m.fetchReleases(ctx)
}

var _ = url.PathEscape
var _ sync.Mutex
