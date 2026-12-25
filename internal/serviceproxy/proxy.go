// Package serviceproxy binds saved proxies to non-task services (panel update,
// online scripts, notifications and bots) and provides configured HTTP clients.
package serviceproxy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fls-go/internal/store"
)

const SettingKey = "proxy_bindings"

var ErrProxyUnavailable = errors.New("绑定的代理不存在或已停用")

// Bindings maps scope names to proxy IDs (empty string means direct connection).
type Bindings map[string]string

var Scopes = []string{"panel_update", "online_scripts", "bots", "auth_telegram"}

type Manager struct {
	db *store.Store
	mu sync.Mutex
}

func New(db *store.Store) *Manager { return &Manager{db: db} }

func validScope(s string) bool {
	for _, v := range Scopes {
		if v == s {
			return true
		}
	}
	return false
}

func (m *Manager) Read(ctx context.Context) (Bindings, error) {
	var raw string
	err := m.db.DB.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw)
	if err != nil {
		return Bindings{}, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		return Bindings{}, err
	}
	out := Bindings{}
	if b, ok := all[SettingKey]; ok {
		_ = json.Unmarshal(b, &out)
	}
	for k := range out {
		if !validScope(k) {
			delete(out, k)
		}
	}
	return out, nil
}

// Save validates and persists the bindings into the existing settings JSON.
func (m *Manager) Save(ctx context.Context, next Bindings) (Bindings, error) {
	clean := Bindings{}
	for k, id := range next {
		if !validScope(k) {
			continue
		}
		if id == "" {
			continue
		}
		if !regexpProxyID(id) {
			return nil, errors.New("代理 ID 格式不正确")
		}
		var enabled bool
		var typ string
		if err := m.db.DB.QueryRowContext(ctx, "SELECT enabled,type FROM proxies WHERE id=?", id).Scan(&enabled, &typ); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errors.New("选择的代理不存在")
			}
			return nil, err
		}
		if !enabled {
			return nil, errors.New("所选代理已停用，请先启用该代理")
		}
		if typ == "github" && (k == "bots" || k == "auth_telegram") {
			return nil, ErrProxyUnavailable
		}
		clean[k] = id
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var raw string
	var rev int64
	if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&rev, &raw); err != nil {
		return nil, err
	}
	var all map[string]any
	if err := json.Unmarshal([]byte(raw), &all); err != nil || all == nil {
		all = map[string]any{}
	}
	if len(clean) > 0 {
		all[SettingKey] = clean
	} else {
		delete(all, SettingKey)
	}
	data, _ := json.Marshal(all)
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json=?, revision=? WHERE singleton=1", string(data), rev+1); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return clean, nil
}

func regexpProxyID(id string) bool {
	id = strings.TrimPrefix(id, "proxy_")
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// proxySpec describes a proxy to build a transport or URL for.
type proxySpec struct {
	ID     string
	Type   string
	Host   string
	Port   sql.NullInt64
	User   string
	Pass   string
	GitURL string
}

func (m *Manager) spec(ctx context.Context, scope string) (*proxySpec, error) {
	bindings, err := m.Read(ctx)
	if err != nil {
		return nil, err
	}
	id := bindings[scope]
	if id == "" {
		return nil, nil
	}
	return m.proxySpec(ctx, id)
}

func (m *Manager) proxySpec(ctx context.Context, id string) (*proxySpec, error) {
	var s proxySpec
	var cipher []byte
	var enabled bool
	if err := m.db.DB.QueryRowContext(ctx, "SELECT id,type,host,port,username,password_cipher,url,enabled FROM proxies WHERE id=?", id).
		Scan(&s.ID, &s.Type, &s.Host, &s.Port, &s.User, &cipher, &s.GitURL, &enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrProxyUnavailable
		}
		return nil, err
	}
	if !enabled {
		return nil, ErrProxyUnavailable
	}
	if len(cipher) > 0 {
		plain, err := m.db.OpenSecret("proxies", id, "password", cipher)
		if err != nil || !utf8.Valid(plain) {
			return nil, ErrProxyUnavailable
		}
		s.Pass = string(plain)
	}
	return &s, nil
}

// HTTPClient returns an *http.Client configured with the proxy bound to scope
// (or a plain direct client if none is bound).
func (m *Manager) HTTPClient(ctx context.Context, scope string, timeout time.Duration) (*http.Client, error) {
	s, err := m.spec(ctx, scope)
	if err != nil {
		return nil, err
	}
	return m.clientForSpec(s, timeout), nil
}

// SenderTransport resolves both fixed service bindings and individual channels.
func (m *Manager) SenderTransport(ctx context.Context, scope string) (*http.Transport, error) {
	var s *proxySpec
	var err error
	if id, ok := strings.CutPrefix(scope, "channel:"); ok {
		s, err = m.proxySpec(ctx, id)
		if errors.Is(err, ErrProxyUnavailable) {
			// Channel-bound proxy was disabled or deleted: fall back to direct.
			return transportForSpec(nil), nil
		}
	} else {
		s, err = m.spec(ctx, scope)
	}
	if err != nil {
		return nil, err
	}
	if s != nil && s.Type == "github" {
		return nil, ErrProxyUnavailable
	}
	return transportForSpec(s), nil
}

func transportForSpec(s *proxySpec) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if s != nil {
		if s.Type == "github" {
			// GitHub prefix proxies are URL rewrites, not HTTP CONNECT proxies.
			// Leave transport direct; callers rewriting URLs use GitPrefix.
		} else {
			scheme := s.Type
			if scheme == "socks4" {
				scheme = "socks5"
			}
			u := &url.URL{Scheme: scheme, Host: net.JoinHostPort(strings.Trim(s.Host, "[]"), strconv.FormatInt(s.Port.Int64, 10))}
			if s.User != "" || s.Pass != "" {
				u.User = url.UserPassword(s.User, s.Pass)
			}
			transport.Proxy = http.ProxyURL(u)
		}
	}
	return transport
}

func (m *Manager) clientForSpec(s *proxySpec, timeout time.Duration) *http.Client {
	transport := transportForSpec(s)
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// GitPrefix returns the GitHub acceleration prefix (like https://gh.llkk.cc/) if
// the proxy bound to scope is of type "github"; otherwise "".
func (m *Manager) GitPrefix(ctx context.Context, scope string) (string, error) {
	s, err := m.spec(ctx, scope)
	if err != nil {
		return "", err
	}
	if s != nil && s.Type == "github" {
		return strings.TrimRight(s.GitURL, "/") + "/", nil
	}
	return "", nil
}
