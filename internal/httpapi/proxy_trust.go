package httpapi

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

// proxyTrustState keeps bounded, non-secret observability for --trusted-proxies:
// only counts and the most recent decision (trusted bool + whether the direct
// peer was inside a configured CIDR). It never stores forwarding headers or
// client addresses, so the diagnostic endpoint cannot become an audit leak.
type proxyTrustState struct {
	mu               sync.Mutex
	configured       []netip.Prefix
	observed         bool
	lastAt           time.Time
	trusted          bool
	peerInCIDR       bool
	trustedCount     int64
	untrustedCount   int64
	forwardedSchemes int64
}

type proxyTrustSnapshot struct {
	ConfiguredCIDRs      []string `json:"configured_cidrs"`
	ConfiguredCount      int      `json:"configured_count"`
	TrustedRequests      int64    `json:"trusted_requests"`
	UntrustedRequests    int64    `json:"untrusted_requests"`
	LastObservedAt       string   `json:"last_observed_at,omitempty"`
	LastTrusted          bool     `json:"last_trusted"`
	LastPeerInCIDR       bool     `json:"last_peer_in_cidr"`
	LastForwardedSchemes int64    `json:"last_forwarded_scheme_count"`
}

func newProxyTrustState(prefixes []netip.Prefix) *proxyTrustState {
	state := &proxyTrustState{configured: append([]netip.Prefix{}, prefixes...)}
	return state
}

func (s *proxyTrustState) snapshot() proxyTrustSnapshot {
	result := proxyTrustSnapshot{ConfiguredCIDRs: make([]string, 0, len(s.configured)), ConfiguredCount: len(s.configured)}
	if s == nil {
		return result
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, prefix := range s.configured {
		result.ConfiguredCIDRs = append(result.ConfiguredCIDRs, prefix.String())
	}
	result.TrustedRequests = s.trustedCount
	result.UntrustedRequests = s.untrustedCount
	result.LastTrusted = s.trusted
	result.LastPeerInCIDR = s.peerInCIDR
	result.LastForwardedSchemes = s.forwardedSchemes
	if s.observed {
		result.LastObservedAt = s.lastAt.UTC().Format(time.RFC3339Nano)
	}
	return result
}

// observe records one request's scheme decision. It is called from the router
// middleware before handlers run so the most recent request is always visible.
func (s *proxyTrustState) observe(r *http.Request) {
	if s == nil {
		return
	}
	peer, err := netip.ParseAddr(requestPeer(r))
	peerInCIDR := false
	if err == nil {
		peer = peer.Unmap()
		for _, prefix := range s.configured {
			if prefix.Contains(peer) {
				peerInCIDR = true
				break
			}
		}
	}
	values := len(r.Header.Values("X-Forwarded-Proto"))
	trusted := requestHTTPS(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observed = true
	s.lastAt = time.Now()
	s.trusted = trusted
	s.peerInCIDR = peerInCIDR
	s.forwardedSchemes = int64(values)
	if trusted {
		s.trustedCount++
	} else {
		s.untrustedCount++
	}
}

// withProxyTrustObserver wires the state into the request context and records
// each request after the trusted-proxy and authentication layers attach it.
func withProxyTrustObserver(state *proxyTrustState) func(http.Handler) http.Handler {
	if state == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			state.observe(r)
			next.ServeHTTP(w, r)
		})
	}
}

func registerProxyTrustDiagnostics(router chi.Router, state *proxyTrustState) {
	router.Get("/api/v1/proxy-trust", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "不支持查询参数")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"ok": true, "data": state.snapshot()})
	})
}
