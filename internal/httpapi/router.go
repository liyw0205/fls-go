package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
	"fls-go/internal/buildinfo"
	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/logmanage"
	"fls-go/internal/notify"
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
	var notificationService *notify.Service
	if len(services) > 0 {
		notificationService = services[0].Notify
	}
	registerAuth(router, authenticationService, notificationService)
	var jobService *jobs.Service
	var fileWriter *files.Writer
	var logService *logmanage.Service
	if len(services) > 0 {
		jobService = services[0].Jobs
		fileWriter = services[0].Writer
		logService = services[0].Logs
		registerOnboarding(router, services[0].Onboarding)
		registerTasks(router, services[0].Tasks, services[0].Jobs)
		registerProxies(router, services[0].Proxies, services[0].Jobs)
		registerNotify(router, services[0].Notify, services[0].Jobs)
		registerBots(router, services[0].Bots, services[0].Jobs)
		registerCollections(router, services[0].Tasks)
		registerFiles(router, services[0].Files, services[0].Tasks)
		registerFileWrites(router, fileWriter, services[0].Tasks)
		registerScriptImport(router, services[0].Import, services[0].Jobs)
		registerScriptRepoPull(router, services[0].Repo, services[0].Jobs)
		registerOnlineScripts(router, services[0].OnlineScripts, services[0].Tasks, services[0].Jobs)
		registerDependencies(router, services[0].Dependencies, services[0].Jobs)
		registerRuns(router, services[0].Runner)
		registerLogManagement(router, logService)
		registerEnvironment(router, services[0].Environment)
		registerPanelSettings(router, services[0].PanelSettings)
		registerServiceControl(router, services[0].ServiceControl)
		registerDashboard(router, services[0].Runner, services[0].Scheduler)
		registerJobs(router, services[0].Jobs)
		registerVideo(router, services[0].Video)
	}
	registerOperations(router, operationService, jobService, fileWriter)
	if len(services) > 0 {
		registerScheduler(router, services[0].Scheduler, services[0].Jobs)
	}
	health := Health{Info: buildinfo.Current(), InstanceID: instanceID, StartedAt: started.UTC().Format(time.RFC3339Nano), Status: "ok"}
	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"ok": true, "data": health})
	}
	router.Get("/healthz", healthHandler)
	router.Get("/api/v1/health", healthHandler)
	files := http.FileServer(http.FS(web.Assets()))
	static := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawPath != "" || strings.Contains(r.URL.Path, "..") {
			notFound(w, r)
			return
		}
		if isSPAPath(r.URL.Path) {
			request := r.Clone(r.Context())
			request.URL.Path = "/"
			request.URL.RawPath = ""
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, request)
			return
		}
		if r.URL.Path != "/favicon.svg" && r.URL.Path != "/favicon.png" && r.URL.Path != "/FLS-ICON-LICENSE.txt" && !strings.HasPrefix(r.URL.Path, "/assets/") {
			notFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}
	for _, path := range []string{"/", "/setup", "/login", "/verify", "/onboarding", "/service", "/operations", "/operations/{id}", "/tasks", "/tasks/new", "/tasks/{id}/edit", "/tasks/{id}/config", "/scripts", "/online-scripts", "/dependencies", "/collections", "/collections/{id}", "/runs", "/runs/{id}", "/logs", "/environment", "/settings", "/security", "/videos", "/proxies", "/notifications", "/bots"} {
		router.Get(path, static)
		router.Head(path, static)
	}
	router.Get("/assets/*", static)
	router.Head("/assets/*", static)
	for _, path := range []string{"/favicon.svg", "/favicon.png", "/FLS-ICON-LICENSE.txt"} {
		router.Get(path, static)
		router.Head(path, static)
	}
	router.NotFound(notFound)
	router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 405, map[string]any{"ok": false, "error": map[string]string{"code": "method_not_allowed", "message": "Method not allowed"}})
	})
	return router
}

func isSPAPath(path string) bool {
	switch path {
	case "/", "/setup", "/login", "/verify", "/onboarding", "/service", "/operations", "/tasks", "/tasks/new", "/scripts", "/online-scripts", "/dependencies", "/collections", "/runs", "/logs", "/environment", "/settings", "/security", "/videos", "/proxies", "/notifications", "/bots":
		return true
	}
	if strings.HasPrefix(path, "/tasks/") && strings.HasSuffix(path, "/edit") {
		return isSPAResourceID(strings.TrimSuffix(strings.TrimPrefix(path, "/tasks/"), "/edit"), "task_")
	}
	if strings.HasPrefix(path, "/tasks/") && strings.HasSuffix(path, "/config") {
		return isSPAResourceID(strings.TrimSuffix(strings.TrimPrefix(path, "/tasks/"), "/config"), "task_")
	}
	if strings.HasPrefix(path, "/runs/") {
		return isSPAResourceID(strings.TrimPrefix(path, "/runs/"), "run_")
	}
	if strings.HasPrefix(path, "/collections/") {
		return isSPAResourceID(strings.TrimPrefix(path, "/collections/"), "collection_")
	}
	return strings.HasPrefix(path, "/operations/") && isSPAResourceID(strings.TrimPrefix(path, "/operations/"), "op_")
}

func isSPAResourceID(id, prefix string) bool {
	if (prefix == "task_" || prefix == "collection_") && len(id) == 32 {
		prefix = ""
	}
	if len(id) != len(prefix)+32 || !strings.HasPrefix(id, prefix) {
		return false
	}
	for _, character := range id[len(prefix):] {
		if !(character >= '0' && character <= '9' || character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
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
