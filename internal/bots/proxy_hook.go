package bots

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"fls-go/internal/notify"
)

type botProxyFunc func(ctx context.Context, scope string) (*http.Transport, error)

var botProxyHook struct {
	sync.RWMutex
	fn botProxyFunc
}

func SetProxyProvider(fn botProxyFunc) {
	botProxyHook.Lock()
	botProxyHook.fn = fn
	botProxyHook.Unlock()
}

func botProxyURLFunc() func(*http.Request) (*url.URL, error) {
	botProxyHook.RLock()
	fn := botProxyHook.fn
	botProxyHook.RUnlock()
	if fn == nil {
		return nil
	}
	return func(r *http.Request) (*url.URL, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		scope := "bots"
		if id, ok := notify.ChannelProxy(r.Context()); ok {
			if id == "" {
				return nil, nil
			}
			scope = "channel:" + id
		}
		t, err := fn(ctx, scope)
		if err != nil || t == nil || t.Proxy == nil {
			return nil, err
		}
		return t.Proxy(r)
	}
}
