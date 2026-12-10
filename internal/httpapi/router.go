package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
	"fls-go/internal/buildinfo"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/web"
)

type Health struct {
	buildinfo.Info
	InstanceID string `json:"instance_id"`
	StartedAt  string `json:"started_at"`
	Status     string `json:"status"`
}

func NewRouter(instanceID string, started time.Time, authenticationService *auth.Service, operationService *operations.Service, services ...Services) http.Handler {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
			next.ServeHTTP(w, r)
		})
	})
	router.Use(authentication(authenticationService))
	registerAuth(router, authenticationService)
	var jobService *jobs.Service
	if len(services) > 0 {
		jobService = services[0].Jobs
		registerTasks(router, services[0].Tasks, services[0].Jobs)
		registerJobs(router, services[0].Jobs)
	}
	registerOperations(router, operationService, jobService)
	health := Health{Info: buildinfo.Current(), InstanceID: instanceID, StartedAt: started.UTC().Format(time.RFC3339Nano), Status: "ok"}
	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"ok": true, "data": health})
	}
	router.Get("/healthz", healthHandler)
	router.Get("/api/v1/health", healthHandler)
	files := http.FileServer(http.FS(web.Assets()))
	static := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && (!strings.HasPrefix(r.URL.Path, "/assets/") || strings.Contains(r.URL.Path, "..")) {
			notFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}
	router.Get("/", static)
	router.Head("/", static)
	router.Get("/assets/*", static)
	router.Head("/assets/*", static)
	router.NotFound(notFound)
	router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 405, map[string]any{"ok": false, "error": map[string]string{"code": "method_not_allowed", "message": "Method not allowed"}})
	})
	return router
}

func notFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/healthz" {
		writeJSON(w, 404, map[string]any{"ok": false, "error": map[string]string{"code": "not_found", "message": "Not found"}})
		return
	}
	http.NotFound(w, r)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
