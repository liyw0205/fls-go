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
	for _, path := range []string{"/setup", "/login", "/verify", "/service", "/operations", "/operations/op_" + strings.Repeat("a", 32), "/tasks", "/tasks/new", "/tasks/task_" + strings.Repeat("b", 32) + "/edit", "/subscriptions", "/tasks/" + strings.Repeat("b", 32) + "/edit", "/logs", "/settings", "/security"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != 200 || !strings.Contains(response.Body.String(), `id="app"`) || !strings.Contains(response.Header().Get("Content-Type"), "text/html") {
			t.Errorf("SPA %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	for _, path := range []string{"/unknown", "/assets/missing.js", "/operations/id/extra", "/.git/config", "/operations/", "/operations/id.js", "/operations/%6f%70_test", "/operations/id%2fextra", "/operations/%2e%2e", "/operations/" + strings.Repeat("a", 129), "/setup/extra", "/tasks/", "/tasks/new/extra", "/tasks/new/edit", "/tasks/task_" + strings.Repeat("b", 32), "/tasks/task_" + strings.Repeat("b", 32) + "/edit/extra", "/tasks/task_" + strings.Repeat("b", 31) + "/edit", "/tasks/task_" + strings.Repeat("B", 32) + "/edit", "/tasks/op_" + strings.Repeat("b", 32) + "/edit", "/tasks/%74ask_" + strings.Repeat("b", 32) + "/edit", "/tasks/task_" + strings.Repeat("b", 32) + "%2fedit", "/tasks/%2e%2e/edit"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != 404 || strings.Contains(response.Body.String(), `id="app"`) {
			t.Errorf("unregistered route fell back to SPA: %s %d", path, response.Code)
		}
	}
}

func TestLegacyPageRoutesRedirectOnlyToEquivalentPages(t *testing.T) {
	handler := NewRouter("legacy-pages", time.Now(), nil, nil)
	for _, item := range []struct{ source, target string }{
		{"/history?q=python&page=2", "/runs?q=python&page=2"},
		{"/env", "/environment"},
		{"/proxy", "/proxies"},
		{"/pull?p=jobs", "/scripts?p=jobs"},
		{"/deps", "/dependencies"},
		{"/notify", "/notifications"},
		{"/panel/status", "/service"},
		{"/config", "/settings"},
		{"/task/new", "/tasks/new"},
		{"/task/edit/" + strings.Repeat("a", 32), "/tasks/" + strings.Repeat("a", 32) + "/edit"},
		{"/task/config/task_" + strings.Repeat("b", 32), "/tasks/task_" + strings.Repeat("b", 32) + "/config"},
		{"/collection/new", "/collections"},
		{"/collection/edit/collection_" + strings.Repeat("c", 32), "/collections/collection_" + strings.Repeat("c", 32)},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, item.source, nil))
		if response.Code != http.StatusMovedPermanently || response.Header().Get("Location") != item.target {
			t.Errorf("legacy redirect %s: %d location=%q", item.source, response.Code, response.Header().Get("Location"))
		}
	}
	for _, path := range []string{"/task/edit/invalid", "/task/config/" + strings.Repeat("A", 32), "/collection/edit/invalid", "/backup", "/about", "/logout", "/api/task/action/run/id"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("non-equivalent or invalid legacy URL %s: status=%d location=%q", path, response.Code, response.Header().Get("Location"))
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/history", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Errorf("legacy page POST unexpectedly redirected: %d", response.Code)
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

func TestFLSIconAndLicenseAreEmbeddedAndPublic(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	for _, item := range []struct{ path, contentType, marker string }{
		{"/favicon.png", "image/png", "\x89PNG\r\n\x1a\n"},
		{"/FLS-ICON-LICENSE.txt", "text/plain", "Copyright (c) 2026 liyw0205"},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, item.path, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), item.contentType) || !strings.Contains(response.Body.String(), item.marker) {
			t.Errorf("embedded asset %s: %d %s", item.path, response.Code, response.Header().Get("Content-Type"))
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodHead, item.path, nil))
		if response.Code != http.StatusOK || response.Body.Len() != 0 {
			t.Errorf("asset HEAD %s: %d", item.path, response.Code)
		}
	}
	for _, path := range []string{"/favicon.png/extra", "/FLS-ICON-LICENSE.txt/extra", "/favicon-generated.png"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("unregistered asset %s: %d", path, response.Code)
		}
	}
}

func TestSPARoutesRespectHEADAndMethod(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	for _, path := range []string{"/", "/setup", "/login", "/verify", "/service", "/operations", "/operations/op_" + strings.Repeat("a", 32), "/tasks", "/tasks/new", "/tasks/task_" + strings.Repeat("b", 32) + "/edit", "/subscriptions", "/logs", "/settings", "/security"} {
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

func TestTaskSPAPathsDoNotChangeAPIAuthenticationOrJSONErrors(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	for _, path := range []string{"/api/v1/tasks", "/api/v1/tasks/new", "/api/v1/tasks/task_" + strings.Repeat("b", 32) + "/edit"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), `id="app"`) || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
			t.Errorf("task API must remain authenticated JSON: %s %d %s", path, response.Code, response.Body.String())
		}
	}
}

func TestScriptsAndTaskConfigSPAPaths(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	id := "task_" + strings.Repeat("a", 32)
	for _, path := range []string{"/scripts?path=example&file=example%2Fconfig.json", "/tasks/" + id + "/config", "/tasks/" + strings.Repeat("a", 32) + "/config"} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, path, nil))
			if method == http.MethodPut {
				if response.Code != http.StatusMethodNotAllowed || strings.Contains(response.Body.String(), `id="app"`) {
					t.Fatalf("file UI write became a shell: %s %d", path, response.Code)
				}
				continue
			}
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || method == http.MethodHead && response.Body.Len() != 0 {
				t.Fatalf("file UI shell: %s %s %d", method, path, response.Code)
			}
		}
	}
	for _, path := range []string{"/scripts/", "/scripts/file", "/%73cripts", "/tasks/invalid/config", "/tasks/" + id + "/config/extra", "/tasks/task_" + strings.Repeat("A", 32) + "/config", "/tasks/%74ask_" + strings.Repeat("a", 32) + "/config", "/tasks/" + id + "%2fconfig"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), `id="app"`) {
			t.Fatalf("invalid file UI path became a shell: %s %d", path, response.Code)
		}
	}
	for _, path := range []string{"/api/v1/scripts/tree", "/api/v1/scripts/file", "/api/v1/tasks/" + id + "/config-file"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), `id="app"`) {
			t.Fatalf("file API auth boundary: %s %d", path, response.Code)
		}
	}
}

func TestCollectionSPAPathAndAPIBoundaries(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	id := "collection_" + strings.Repeat("a", 32)
	for _, path := range []string{"/collections?q=example&page=2", "/collections/" + id + "?tab=add", "/collections/" + strings.Repeat("a", 32) + "?tab=add"} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, path, nil))
			if method == http.MethodPost {
				if response.Code != http.StatusMethodNotAllowed || strings.Contains(response.Body.String(), `id="app"`) {
					t.Fatalf("collection write became HTML: %s %d", path, response.Code)
				}
				continue
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || response.Header().Get("Cache-Control") != "no-cache" || method == http.MethodHead && response.Body.Len() != 0 || method == http.MethodGet && !strings.Contains(response.Body.String(), `id="app"`) {
				t.Fatalf("collection shell missing: %s %s %d", method, path, response.Code)
			}
		}
	}
	for _, path := range []string{"/collections/", "/collections/invalid", "/collections/" + id + "/edit", "/collections/collection_" + strings.Repeat("a", 31), "/collections/collection_" + strings.Repeat("A", 32), "/collections/%63ollection_" + strings.Repeat("a", 32), "/collections/" + id + "%2fextra", "/collections/%2e%2e"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), `id="app"`) {
			t.Fatalf("invalid collection became HTML: %s %d", path, response.Code)
		}
	}
	for _, path := range []string{"/api/v1/collections", "/api/v1/collections/" + id, "/api/v1/collections/" + id + "/members"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("Content-Type"), "application/json") || strings.Contains(response.Body.String(), `id="app"`) {
			t.Fatalf("collection API lost auth JSON boundary: %s %d", path, response.Code)
		}
	}
}

func TestRunHistorySPAPathAndAPIBoundaries(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, "/runs?q=history&source=manual&page=2", nil))
			if method == http.MethodPost {
				if response.Code != http.StatusMethodNotAllowed || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("history write must not serve a shell: %d %s", response.Code, response.Body.String())
				}
				return
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || response.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("history shell missing: %d %s", response.Code, response.Body.String())
			}
			if method == http.MethodGet && !strings.Contains(response.Body.String(), `id="app"`) || method == http.MethodHead && response.Body.Len() != 0 {
				t.Fatal("unexpected history shell body")
			}
		})
	}
	for _, path := range []string{"/runs/", "/runs/export", "/runs/run_invalid", "/%72uns", "/runs%2fextra"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), `id="app"`) {
				t.Fatalf("unregistered history path became a shell: %d", response.Code)
			}
		})
	}
	for _, path := range []string{"/api/v1/runs", "/api/v1/runs/export", "/api/v1/runs/run_" + strings.Repeat("a", 32)} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			if response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("Content-Type"), "application/json") || strings.Contains(response.Body.String(), `id="app"`) {
				t.Fatalf("history API lost its authenticated JSON boundary: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestRunDetailSPAPathAndAPIBoundaries(t *testing.T) {
	handler := NewRouter("spa", time.Now(), nil, nil)
	path := "/runs/run_" + strings.Repeat("a", 32)
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, path+"?return=%2Fruns%3Fpage%3D2", nil))
		if method == http.MethodPost {
			if response.Code != http.StatusMethodNotAllowed || strings.Contains(response.Body.String(), `id="app"`) {
				t.Fatal("detail write became HTML", response.Code)
			}
			continue
		}
		if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || response.Header().Get("Cache-Control") != "no-cache" || method == http.MethodHead && response.Body.Len() != 0 || method == http.MethodGet && !strings.Contains(response.Body.String(), `id="app"`) {
			t.Fatal("detail shell missing", method, response.Code)
		}
	}
	for _, invalid := range []string{path + "/", path + "/operation", "/runs/run_" + strings.Repeat("A", 32), "/runs/run_" + strings.Repeat("a", 31), "/runs/%72un_" + strings.Repeat("a", 32)} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, invalid, nil))
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), `id="app"`) {
			t.Fatal("invalid detail became HTML", invalid, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1"+path+"/operation", nil))
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("Content-Type"), "application/json") || strings.Contains(response.Body.String(), `id="app"`) {
		t.Fatal("original-operation API lost auth JSON boundary", response.Code)
	}
}
