package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRegisteredSPARoutesServeEmbeddedIndexOnly(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	for _, path := range []string{"/setup", "/login", "/verify", "/service", "/operations", "/operations/op_" + strings.Repeat("a", 32)} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != 200 || !strings.Contains(response.Body.String(), `id="app"`) || !strings.Contains(response.Header().Get("Content-Type"), "text/html") {
			t.Errorf("SPA %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	for _, path := range []string{"/tasks", "/unknown", "/assets/missing.js", "/operations/id/extra", "/.git/config", "/operations/", "/operations/id.js", "/operations/%6f%70_test", "/operations/id%2fextra", "/operations/%2e%2e", "/operations/" + strings.Repeat("a", 129), "/setup/extra"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != 404 || strings.Contains(response.Body.String(), `id="app"`) {
			t.Errorf("unregistered route fell back to SPA: %s %d", path, response.Code)
		}
	}
}

func TestFaviconServesAnEmbeddedIconNotTheApplicationShell(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `id="app"`) || !strings.Contains(response.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("favicon response: %d %s %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestSPARoutesRespectHEADAndMethod(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	for _, path := range []string{"/", "/setup", "/login", "/verify", "/service", "/operations", "/operations/op_" + strings.Repeat("a", 32)} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodHead, path, nil))
		if response.Code != 200 || response.Body.Len() != 0 || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || response.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("HEAD %s: %d %s", path, response.Code, response.Body.String())
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
		if response.Code != http.StatusMethodNotAllowed || strings.Contains(response.Body.String(), `id="app"`) {
			t.Errorf("POST SPA %s: %d", path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/missing", nil))
	if (response.Code != http.StatusUnauthorized && response.Code != http.StatusNotFound) || strings.Contains(response.Body.String(), `id="app"`) || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
		t.Errorf("missing API did not return JSON: %s", response.Header().Get("Content-Type"))
	}
}
