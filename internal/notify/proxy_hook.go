package notify

import (
	"context"
	"net/http"
	"net/url"
	"strings"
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
		if v, ok := ChannelProxy(r.Context()); ok {
			if v == "" {
				return nil, nil
			}
			scope = "channel:" + v
		} else if v, ok := r.Context().Value(telegramScopeKey{}).(string); ok && v != "" {
			scope = v
		}
		tr, err := fn(ctx, scope)
		if err != nil {
			if strings.HasPrefix(scope, "channel:") {
				// Per-channel proxy unavailable: degrade to direct connection.
				return nil, nil
			}
			return nil, err
		}
		if tr == nil || tr.Proxy == nil {
			return nil, nil
		}
		return tr.Proxy(r)
	}
}

type channelProxyKey struct{}

// WithChannelProxy binds one notification channel's own proxy to the send
// context. An empty id explicitly means a direct connection for that channel.
func WithChannelProxy(ctx context.Context, proxyID string) context.Context {
	return context.WithValue(ctx, channelProxyKey{}, proxyID)
}

// ChannelProxy returns the per-channel proxy decision carried by ctx.
func ChannelProxy(ctx context.Context) (string, bool) {
	value, ok := ctx.Value(channelProxyKey{}).(string)
	return value, ok
}

type telegramScopeKey struct{}

// WithTelegramScope tags a Telegram verification request with a proxy binding scope.
func WithTelegramScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, telegramScopeKey{}, scope)
}
