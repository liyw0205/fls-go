package serviceproxy

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Do performs a service request using its binding. Only GET/HEAD requests may
// retry directly: downloads are safe to retry, mutations are not. The supplied
// client retains the service's timeout, redirect and TLS policies. A warning is
// returned separately so callers can publish it without exposing proxy secrets.
func (m *Manager) Do(scope string, direct *http.Client, request *http.Request) (*http.Response, string, error) {
	s, err := m.spec(request.Context(), scope)
	if errors.Is(err, ErrProxyUnavailable) {
		response, err := direct.Do(request)
		return response, "绑定的代理不可用，已改为直连", err
	}
	if err != nil {
		return nil, "", err
	}
	prefix, err := m.GitPrefix(request.Context(), scope)
	if err != nil {
		return nil, "", err
	}
	client := *direct
	proxied := request
	accelerated := false
	if prefix != "" {
		if raw := githubURL(request.URL); raw != "" {
			u, err := url.Parse(prefix + raw)
			if err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") {
				proxied = request.Clone(request.Context())
				proxied.URL = u
				proxied.Host = ""
				accelerated = true
			}
		}
	} else if s != nil && s.Type != "github" {
		transport := transportForSpec(s)
		defer transport.CloseIdleConnections()
		client.Transport = transport
		accelerated = true
	}
	response, err := client.Do(proxied)
	if !accelerated || err == nil && response.StatusCode >= 200 && response.StatusCode < 300 ||
		request.Context().Err() != nil || (request.Method != http.MethodGet && request.Method != http.MethodHead) ||
		request.Body != nil && request.Body != http.NoBody {
		return response, "", err
	}
	if response != nil {
		response.Body.Close()
	}
	response, err = direct.Do(request)
	warning := "网络代理不可用，已改为直连"
	if prefix != "" {
		warning = "GitHub 加速源不可用，已改为直连"
	}
	return response, warning, err
}

// githubURL recognizes URLs supported by the prefix accelerators, including the
// jsDelivr GitHub catalog used by online scripts. Unrelated hosts stay unchanged.
func githubURL(u *url.URL) string {
	if u.Scheme != "https" {
		return ""
	}
	switch strings.ToLower(u.Host) {
	case "github.com", "raw.githubusercontent.com":
		return u.String()
	case "cdn.jsdelivr.net":
		parts := strings.SplitN(strings.TrimPrefix(u.Path, "/gh/"), "/", 3)
		if !strings.HasPrefix(u.Path, "/gh/") || len(parts) != 3 {
			return ""
		}
		repo, ref, ok := strings.Cut(parts[1], "@")
		if !ok || repo == "" || ref == "" {
			return ""
		}
		return "https://raw.githubusercontent.com/" + parts[0] + "/" + repo + "/" + ref + "/" + parts[2]
	}
	return ""
}
