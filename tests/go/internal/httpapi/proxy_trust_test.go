package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestProxyTrustDiagnosticsReflectDecisions(t *testing.T) {
	prefix, err := netip.ParsePrefix("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	state := newProxyTrustState([]netip.Prefix{prefix})
	router := withTrustedProxies([]netip.Prefix{prefix})(withProxyTrustObserver(state)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
	send := func(peer string, forwarded ...string) {
		t.Helper()
		request := httptest.NewRequest("GET", "http://example.test/api/v1/tasks", nil)
		request.RemoteAddr = peer + ":1234"
		for _, value := range forwarded {
			request.Header.Add("X-Forwarded-Proto", value)
		}
		router.ServeHTTP(httptest.NewRecorder(), request)
	}
	send("10.0.0.2", "https")
	first := state.snapshot()
	if first.ConfiguredCount != 1 || first.ConfiguredCIDRs[0] != "10.0.0.0/8" {
		t.Fatalf("configured CIDRs: %+v", first)
	}
	if !first.LastTrusted || !first.LastPeerInCIDR || first.TrustedRequests != 1 || first.LastForwardedSchemes != 1 || first.LastObservedAt == "" {
		t.Fatalf("trusted decision not recorded: %+v", first)
	}
	send("10.0.0.2", "https", "https")
	second := state.snapshot()
	if second.LastTrusted || !second.LastPeerInCIDR || second.LastForwardedSchemes != 2 || second.UntrustedRequests != 1 {
		t.Fatalf("duplicate forwarded value wrongly trusted: %+v", second)
	}
	send("192.0.2.5", "https")
	third := state.snapshot()
	if third.LastTrusted || third.LastPeerInCIDR || third.TrustedRequests != 1 {
		t.Fatalf("untrusted peer decision: %+v", third)
	}
	// Snapshots must not contain forwarded headers or client addresses.
	text := third.ConfiguredCIDRs[0]
	if strings.Contains(text, "https") {
		t.Fatal("diagnostics leaked header content")
	}
}

func TestProxyTrustDiagnosticsEmptyConfiguration(t *testing.T) {
	state := newProxyTrustState(nil)
	snapshot := state.snapshot()
	if snapshot.ConfiguredCount != 0 || len(snapshot.ConfiguredCIDRs) != 0 || snapshot.LastTrusted {
		t.Fatalf("empty configuration: %+v", snapshot)
	}
	request := httptest.NewRequest("GET", "http://example.test/api/v1/tasks", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	request.Header.Set("X-Forwarded-Proto", "https")
	state.observe(request)
	snapshot = state.snapshot()
	if snapshot.LastTrusted || snapshot.TrustedRequests != 0 || snapshot.LastForwardedSchemes != 1 {
		t.Fatalf("forged header trusted without configuration: %+v", snapshot)
	}
}

func TestProxyTrustDiagnosticsEndpointRequiresSessionAndQueryIsRejected(t *testing.T) {
	handler, _ := authRouterTest(t, true)
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/proxy-trust", "", nil)
	if response.Code != 401 {
		t.Fatalf("anonymous diagnostics: %d %s", response.Code, response.Body.String())
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/proxy-trust", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	for _, key := range []string{"configured_cidrs", "configured_count", "trusted_requests", "untrusted_requests", "last_trusted", "last_peer_in_cidr", "last_forwarded_scheme_count"} {
		if !strings.Contains(response.Body.String(), `"`+key+`"`) {
			t.Fatalf("missing diagnostic field %s: %s", key, response.Body.String())
		}
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/proxy-trust?x=1", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 400, "invalid_request")
}
