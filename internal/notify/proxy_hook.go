package notify

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type proxyProviderFunc func(ctx context.Context, scope string) (*http.Transport, error)

var proxyHook struct {
	sync.RWMutex
	fn proxyProviderFunc
}

func SetProxyProvider(fn proxyProviderFunc) {
	proxyHook.Lock()
	proxyHook.fn = fn
	proxyHook.Unlock()
}

func proxyFuncFor(defaultScope string) func(*http.Request) (*url.URL, error) {
	proxyHook.RLock()
	fn := proxyHook.fn
	proxyHook.RUnlock()
	if fn == nil {
		return nil
	}
	return func(r *http.Request) (*url.URL, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		scope := defaultScope
		if v, ok := r.Context().Value(telegramScopeKey{}).(string); ok && v != "" {
			scope = v
		}
		tr, err := fn(ctx, scope)
		if err != nil || tr == nil || tr.Proxy == nil {
			return nil, err
		}
		return tr.Proxy(r)
	}
}

func applyProxyToSender(s *ChannelSender) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	proxyHook.RLock()
	hasHook := proxyHook.fn != nil
	proxyHook.RUnlock()
	if hasHook {
		transport.Proxy = proxyFuncFor("notify")
	}
	s.client = &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s.telegram = NewTelegramSender()
}

func applyProxyToTelegram(ts *TelegramSender) {
	if ts == nil || ts.client == nil {
		return
	}
	if tr, ok := ts.client.Transport.(*http.Transport); ok {
		c := tr.Clone()
		c.Proxy = proxyFuncFor("notify")
		ts.client.Transport = c
	}
}

type telegramScopeKey struct{}

// WithTelegramScope tags a Telegram verification request with a proxy binding scope.
func WithTelegramScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, telegramScopeKey{}, scope)
}
