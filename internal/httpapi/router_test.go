package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fls-go/internal/buildinfo"
	"fls-go/internal/scheduler"
	"github.com/go-chi/chi/v5"
)

func TestHealthAndEmbeddedAssets(t *testing.T) {
	handler := NewRouter("test-instance", time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), nil, nil)
	for _, path := range []string{"/healthz", "/api/v1/health"} {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		var response struct {
			OK   bool   `json:"ok"`
			Data Health `json:"data"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if r.Code != 200 || !response.OK || response.Data.InstanceID != "test-instance" || response.Data.Version != buildinfo.Current().Version {
			t.Fatalf("health: %d %s", r.Code, r.Body.String())
		}
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("health can be cached")
		}
	}
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/", nil))
	if r.Code != 200 || !strings.Contains(r.Body.String(), "id=\"app\"") || !strings.Contains(r.Body.String(), "/assets/") {
		t.Fatalf("index: %d %s", r.Code, r.Body.String())
	}
	if !strings.Contains(r.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatal("missing CSP")
	}
}

func TestMissingAndUnsupportedMethods(t *testing.T) {
	handler := NewRouter("test", time.Now(), nil, nil)
	for _, path := range []string{"/assets/missing.js", "/tasks/missing", "/.git/config"} {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		if r.Code != 404 {
			t.Errorf("%s: %d", path, r.Code)
		}
		if strings.HasPrefix(path, "/api/") && !strings.Contains(r.Body.String(), "not_found") {
			t.Fatal("API fallback is not JSON")
		}
	}
	for _, path := range []string{"/", "/healthz", "/api/v1/health"} {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodPost, path, nil))
		if r.Code != 405 {
			t.Errorf("POST %s: %d", path, r.Code)
		}
	}
}

func TestRealHTTP(t *testing.T) {
	server := httptest.NewServer(NewRouter("isolation", time.Now(), nil, nil))
	defer server.Close()
	response, err := http.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 || !strings.Contains(string(data), "isolation") {
		t.Fatalf("real HTTP: %s %v", data, err)
	}
}

func TestSchedulerStatusExposesActivePlanAndDiagnostics(t *testing.T) {
	service, err := scheduler.NewRuntime(func(context.Context) ([]scheduler.Task, error) {
		return []scheduler.Task{{ID: "task_00000000000000000000000000000001", Name: "morning", Cron: "0 8 * * *", Enabled: true}}, nil
	}, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	registerScheduler(router, service, nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/scheduler", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"ready"`) || !strings.Contains(response.Body.String(), `"scheduled_count":1`) {
		t.Fatalf("scheduler status: %d %s", response.Code, response.Body.String())
	}
}
