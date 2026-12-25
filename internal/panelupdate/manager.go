package panelupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fls-go/internal/serviceproxy"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

type Manager struct {
	mu            sync.Mutex
	state         State
	dataDir       string
	currentBin    string
	listenAddr    string
	customSources []string
	proxyMgr      *serviceproxy.Manager

	cacheMu       sync.Mutex
	cacheReleases []Release
	cacheAt       time.Time

	downloadClient *http.Client
}

func New(dataDir, currentBin string) *Manager {
	m := &Manager{
		dataDir:    dataDir,
		currentBin: currentBin,
		downloadClient: &http.Client{
			Timeout: 5 * time.Minute,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil {
					return errors.New("不允许的下载重定向")
				}
				return nil
			},
		},
	}
	m.downloadClient.Transport = roundTripperFuncUpdate(func(r *http.Request) (*http.Response, error) {
		if m.proxyMgr != nil {
			if c, err := m.proxyMgr.HTTPClient(r.Context(), "panel_update", 5*time.Minute); err == nil && c != nil && c.Transport != nil {
				return c.Transport.RoundTrip(r)
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	// Load saved custom mirror list.
	if raw, err := os.ReadFile(m.customSourcesFile()); err == nil {
		_ = json.Unmarshal(raw, &m.customSources)
	}
	// Restore last finished state if any.
	raw, err := os.ReadFile(m.stateFile())
	if err == nil {
		var s State
		if json.Unmarshal(raw, &s) == nil {
			if s.Phase == "downloading" || s.Phase == "verifying" || s.Phase == "restarting" {
				s.Phase = "failed"
				s.Error = "上次更新在完成前中断，请重试"
			}
			m.state = s
		}
	}
	return m
}

func (m *Manager) customSourcesFile() string {
	return filepath.Join(m.dataDir, "panel-update-sources.json")
}

func (m *Manager) stateFile() string {
	return filepath.Join(m.dataDir, "panel-update-state.json")
}

func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.state
	if s.Phase == "" {
		s.Phase = "idle"
	}
	return s
}

func (m *Manager) saveStateLocked() {
	s := m.state
	_ = writeJSONAtomic(m.stateFile(), s)
}

func (m *Manager) setPhase(phase, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Phase = phase
	m.state.ChangedAt = time.Now().UTC()
	m.state.Error = errMsg
	if phase == "succeeded" || phase == "failed" || phase == "rolled_back" {
		m.state.FinishedAt = time.Now().UTC()
	}
	m.saveStateLocked()
}

func (m *Manager) canSelfUpdate() bool {
	if m.currentBin == "" {
		return false
	}
	// Need write permission on the directory containing the binary (or manager-installed current dir).
	dir := filepath.Dir(m.currentBin)
	test := filepath.Join(dir, ".fls-go-write-probe")
	if err := os.WriteFile(test, []byte("x"), 0o600); err != nil {
		return false
	}
	_ = os.Remove(test)
	return true
}

var tagPattern = regexp.MustCompile(`^v0|[0-9].*`)

func validTag(tag string) bool {
	if len(tag) < 3 || len(tag) > 40 || !strings.HasPrefix(tag, "v") {
		return false
	}
	return tagPattern.MatchString(tag)
}

func semverParts(tag string) (nums [3]int, pre string) {
	v := strings.TrimPrefix(tag, "v")
	pre = ""
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx:]
		v = v[:idx]
	}
	fmt.Sscanf(v, "%d.%d.%d", &nums[0], &nums[1], &nums[2])
	return
}

func semverLess(a, b string) bool {
	na, pa := semverParts(a)
	nb, pb := semverParts(b)
	for i := 0; i < 3; i++ {
		if na[i] != nb[i] {
			return na[i] < nb[i]
		}
	}
	if pa == pb {
		return false
	}
	if pa == "" {
		return false // release > prerelease
	}
	if pb == "" {
		return true
	}
	// natural compare of -dev.N / -rc.N
	extractNum := func(s string) int {
		idx := strings.LastIndexByte(s, '.')
		if idx < 0 {
			return 0
		}
		n := 0
		fmt.Sscanf(s[idx+1:], "%d", &n)
		return n
	}
	return extractNum(pa) < extractNum(pb)
}

func (m *Manager) TestSource(ctx context.Context, sourceID string, customURL ...string) (SourceTestResult, error) {
	var cu string
	if len(customURL) > 0 {
		cu = customURL[0]
	}
	s, err := findSourceWithCustom(sourceID, cu)
	if err != nil {
		return SourceTestResult{}, err
	}
	releases, err := m.fetchReleases(ctx)
	if err != nil {
		return SourceTestResult{Source: s.ID, Error: err.Error()}, err
	}
	if len(releases) == 0 {
		return SourceTestResult{}, errors.New("没有可用版本")
	}
	rawURL := fmt.Sprintf("https://github.com/liyw0205/fls-go/releases/download/%s/%s", releases[0].Tag, assetName(releases[0].Tag))
	// When testing "direct" (the default bound-proxy test), also apply a bound
	// GitHub acceleration prefix so the result reflects real panel update downloads.
	if s.Base == "" {
		if prefix := m.gitPrefix(ctx); prefix != "" {
			rawURL = prefix + rawURL
		}
	}
	testURL := s.Base + rawURL
	if s.Base != "" && !strings.HasPrefix(s.Base, "https://") || !strings.HasPrefix(testURL, "https://") && !strings.HasPrefix(testURL, "http://") {
		return SourceTestResult{}, errors.New("下载源必须使用 HTTPS")
	}
	start := time.Now()
	ctxTimeout, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctxTimeout, http.MethodGet, testURL, nil)
	req.Header.Set("Range", "bytes=0-255")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := m.downloadClient.Do(req)
	if err != nil {
		return SourceTestResult{Source: s.ID, Latency: time.Since(start).Milliseconds(), Error: err.Error()}, nil
	}
	defer resp.Body.Close()
	buf := make([]byte, 4)
	_, err = io.ReadFull(resp.Body, buf)
	if err != nil {
		return SourceTestResult{Source: s.ID, Latency: time.Since(start).Milliseconds(), Error: "下载源响应无效"}, nil
	}
	latency := time.Since(start).Milliseconds()
	// Recognize gzip magic bytes (0x1f 0x8b) for tar.gz packages.
	if buf[0] != 0x1f || buf[1] != 0x8b {
		return SourceTestResult{Source: s.ID, Latency: latency, Error: "下载源未返回有效的程序包（可能返回了错误页）"}, nil
	}
	return SourceTestResult{Source: s.ID, OK: true, Latency: latency}, nil
}

// gitPrefix returns the GitHub URL acceleration prefix configured in Proxy
// Management for panel_update (empty when none or when a network proxy is bound).
func (m *Manager) gitPrefix(ctx context.Context) string {
	if m.proxyMgr == nil {
		return ""
	}
	prefix, err := m.proxyMgr.GitPrefix(ctx, "panel_update")
	if err != nil {
		return ""
	}
	return prefix
}

// downloadURLs builds the download candidate list: the bound panel_update proxy
// (GitHub prefix or HTTP/SOCKS via transport) first, then fallback mirrors/direct.
func (m *Manager) downloadURLs(ctx context.Context, s Source, rawURL string) []string {
	prefix := m.gitPrefix(ctx)
	out := make([]string, 0, 8)
	seen := map[string]bool{}
	add := func(u string) {
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	if prefix != "" {
		add(prefix + rawURL)
	}
	if s.Base != "" {
		add(s.Base + rawURL)
	}
	for _, cand := range sources {
		if cand.Base != "" {
			add(cand.Base + rawURL)
		}
	}
	add(rawURL)
	return out
}

func assetName(tag string) string {
	suffix := "linux_amd64.tar.gz"
	if runtime.GOOS == "windows" {
		suffix = "windows_amd64.zip"
	} else if runtime.GOARCH == "arm64" {
		suffix = "linux_arm64.tar.gz"
	}
	return fmt.Sprintf("fls-go_%s_%s", strings.TrimPrefix(tag, "v"), suffix)
}

func (m *Manager) Start(tag, sourceID string, customURL ...string) (State, error) {
	if !validTag(tag) {
		return State{}, errors.New("无效的版本号")
	}
	var cu string
	if len(customURL) > 0 {
		cu = customURL[0]
	}
	s, err := findSourceWithCustom(sourceID, cu)
	if err == nil && s.ID == "custom:"+s.Base {
		if saved, e := m.AddCustomSource(s.Base); e == nil {
			s = saved
		}
	}
	if err != nil {
		return State{}, err
	}
	if runtime.GOOS != "linux" {
		return State{}, errors.New("当前系统暂不支持面板在线更新，请使用一键安装脚本或手动更新")
	}
	m.mu.Lock()
	if m.state.Phase == "downloading" || m.state.Phase == "verifying" || m.state.Phase == "restarting" {
		st := m.state
		m.mu.Unlock()
		return st, nil
	}
	m.state = State{ID: fmt.Sprintf("%x", time.Now().UnixNano()), Phase: "downloading", Version: tag, Source: s.ID, StartedAt: time.Now().UTC(), ChangedAt: time.Now().UTC()}
	m.saveStateLocked()
	st := m.state
	m.mu.Unlock()

	go m.run(st.ID, tag, s)
	return st, nil
}

func (m *Manager) run(id, tag string, s Source) {
	dir := filepath.Join(m.dataDir, "panel-update", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		m.setPhase("failed", err.Error())
		return
	}
	archivePath := filepath.Join(dir, "package.tar.gz")

	// 1. Download SHA256SUMS (from official GitHub to verify authenticity).
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	sumsURL := "https://github.com/liyw0205/fls-go/releases/download/" + tag + "/SHA256SUMS"
	sumsURLs := m.downloadURLs(ctx, s, sumsURL)
	var sumsText []byte
	var lastErr error
	for _, u := range sumsURLs {
		sumsText, lastErr = m.downloadSmall(ctx, u)
		if lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		m.setPhase("failed", "获取校验文件失败（已尝试绑定代理与直连）："+lastErr.Error())
		return
	}
	lastErr = nil
	asset := assetName(tag)
	wantSHA := ""
	for _, line := range strings.Split(string(sumsText), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 2 && fields[1] == asset {
			wantSHA = fields[0]
		}
	}
	if len(wantSHA) != 64 {
		m.setPhase("failed", "官方校验清单中未找到对应安装包")
		return
	}

	// 2. Download archive via selected mirror (fallback to direct if mirror fails).
	rawURL := fmt.Sprintf("https://github.com/liyw0205/fls-go/releases/download/%s/%s", tag, asset)
	urls := m.downloadURLs(ctx, s, rawURL)
	for _, dlURL := range urls {
		lastErr = m.downloadFile(ctx, dlURL, archivePath, wantSHA)
		if lastErr == nil {
			break
		}
		m.setPhase("downloading", "下载源失败，正在切换备用源…")
	}
	if lastErr != nil {
		m.setPhase("failed", "下载更新包失败："+lastErr.Error())
		return
	}

	// 3. Extract fls-go binary.
	m.setPhase("verifying", "")
	exePath := filepath.Join(dir, "fls-go")
	if err := extractTarGzBinary(archivePath, asset, exePath); err != nil {
		m.setPhase("failed", "解压更新包失败："+err.Error())
		return
	}
	if err := os.Chmod(exePath, 0o755); err != nil {
		m.setPhase("failed", err.Error())
		return
	}
	// Run version check on extracted binary.
	out, err := exec.Command(exePath, "version").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != strings.TrimPrefix(tag, "v") {
		m.setPhase("failed", fmt.Sprintf("新版本程序自检失败（版本不匹配：%s）", strings.TrimSpace(string(out))))
		return
	}

	// 4. Copy self to helper and spawn it (detached) to replace & restart.
	m.mu.Lock()
	m.state.Bytes = m.state.Total
	m.state.Phase = "restarting"
	m.state.ChangedAt = time.Now().UTC()
	m.saveStateLocked()
	m.mu.Unlock()

	helper := filepath.Join(dir, "fls-go-helper")
	if err := copyFile(m.currentBin, helper, 0o755); err != nil {
		m.setPhase("failed", "准备更新助手失败："+err.Error())
		return
	}
	plan := map[string]any{
		"id": id, "dir": dir, "exe_path": m.currentBin, "staged": exePath,
		"state_file": m.stateFile(), "backup": m.currentBin + ".previous",
		"listen": m.listenAddr,
	}
	planBytes, _ := json.Marshal(plan)
	planPath := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(planPath, planBytes, 0o600); err != nil {
		m.setPhase("failed", err.Error())
		return
	}
	var cmd *exec.Cmd
	// On systemd systems run the helper in its own transient unit so `systemctl stop fls-go.service`
	// does not kill the helper along with the service cgroup.
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		if sr, err := exec.LookPath("systemd-run"); err == nil {
			unitName := "fls-go-update-" + id
			cmd = exec.Command(sr, "--no-block", "--collect", "--unit="+unitName, helper, "__panel-update-helper", planPath)
		}
	}
	if cmd == nil {
		cmd = exec.Command(helper, "__panel-update-helper", planPath)
		detachProcess(cmd)
	}
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		m.setPhase("failed", "无法启动更新助手："+err.Error())
		return
	}
	_ = cmd.Process.Release()

	// Gracefully shut down current process after a brief delay for HTTP response to flush.
	time.Sleep(500 * time.Millisecond)
	terminateSelf()
}

func (m *Manager) downloadSmall(ctx context.Context, u string) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := m.downloadClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func (m *Manager) downloadFile(ctx context.Context, u, path, wantSHA string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := m.downloadClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	total := resp.ContentLength
	if total <= 0 || total > 128<<20 {
		total = 0
	}
	m.mu.Lock()
	m.state.Bytes = 0
	m.state.Total = total
	m.mu.Unlock()

	h := sha256.New()
	buf := make([]byte, 64*1024)
	var written int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			h.Write(buf[:n])
			written += int64(n)
			m.mu.Lock()
			m.state.Bytes = written
			m.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	_ = f.Sync()
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, wantSHA) {
		return fmt.Errorf("SHA256 校验失败（%s）", got)
	}
	return nil
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	return errors.Join(err, closeErr)
}

var _ = bytes.NewBuffer

func (m *Manager) SetListenAddr(addr string) { m.listenAddr = addr }
func (m *Manager) ListenAddr() string        { return m.listenAddr }

func (m *Manager) AddCustomSource(raw string) (Source, error) {
	s, err := normalizeCustomSource(raw)
	if err != nil {
		return Source{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	found := false
	for _, c := range m.customSources {
		if c == s.Base {
			found = true
			break
		}
	}
	if !found && len(m.customSources) < 20 {
		m.customSources = append(m.customSources, s.Base)
		_ = writeJSONAtomic(m.customSourcesFile(), m.customSources)
	}
	return s, nil
}

func (m *Manager) CustomSources() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.customSources...)
}

func (m *Manager) SetProxyManager(pm *serviceproxy.Manager) { m.proxyMgr = pm }

type roundTripperFuncUpdate func(*http.Request) (*http.Response, error)

func (f roundTripperFuncUpdate) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
