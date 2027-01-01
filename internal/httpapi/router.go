package httpapi

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/apitokens"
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
	var trustedProxies []netip.Prefix
	if len(services) > 0 {
		trustedProxies = services[0].TrustedProxies
	}
	router.Use(withTrustedProxies(trustedProxies))
	proxyTrust := newProxyTrustState(trustedProxies)
	router.Use(withProxyTrustObserver(proxyTrust))
	var tokenService *apitokens.Service
	if len(services) > 0 {
		tokenService = services[0].APITokens
	}
	router.Use(withAPITokens(tokenService))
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
	registerAPITokens(router, tokenService, authenticationService)
	registerProxyTrustDiagnostics(router, proxyTrust)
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
		registerBotLLM(router, services[0].BotLLM)
		registerCollections(router, services[0].Tasks)
		registerFiles(router, services[0].Files, services[0].Tasks)
		registerFileWrites(router, fileWriter, services[0].Tasks)
		registerScriptImport(router, services[0].Import, services[0].Jobs)
		registerScriptRepoPull(router, services[0].Repo, services[0].Jobs)
		registerOnlineScripts(router, services[0].OnlineScripts, services[0].Tasks, services[0].Jobs)
		registerSubscriptions(router, services[0].Subscriptions, services[0].Jobs)
		registerDependencies(router, services[0].Dependencies, services[0].Jobs)
		registerChrootEnv(router, services[0].Chroot, services[0].Jobs)
		registerRuns(router, services[0].Runner)
		registerWebhooks(router, services[0].Webhooks, authenticationService, services[0].Tasks, services[0].Runner)
		registerLogManagement(router, logService)
		registerEnvironment(router, services[0].Environment)
		registerPanelSettings(router, services[0].PanelSettings)
		registerBackup(router, services[0].Backup)
		RegisterCleanup(router, services[0].Cleanup)
		registerServiceControl(router, services[0].ServiceControl)
		registerPanelUpdate(router, services[0].PanelUpdate, listenAddrFromServices(services))
		registerServiceProxies(router, services[0].ServiceProxies)
		registerDashboard(router, services[0].Runner, services[0].Scheduler)
		registerSystemInfo(router, started, services[0].DataDir, services[0].PanelAccess)
		registerJobs(router, services[0].Jobs)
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
	registerLegacyPageRedirects(router)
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
	for _, path := range []string{"/", "/setup", "/login", "/verify", "/onboarding", "/service", "/operations", "/operations/{id}", "/tasks", "/tasks/new", "/tasks/{id}/edit", "/tasks/{id}/config", "/scripts", "/online-scripts", "/subscriptions", "/dependencies", "/collections", "/collections/{id}", "/runs", "/runs/{id}", "/logs", "/environment", "/settings", "/security", "/proxies", "/notifications", "/bots", "/backups"} {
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

var legacyTaskID = regexp.MustCompile(`^(?:task_)?[a-f0-9]{32}$`)
var legacyCollectionID = regexp.MustCompile(`^(?:collection_)?[a-f0-9]{32}$`)

// Legacy redirects cover only stable page URLs with a clear current equivalent.
// Old API routes are intentionally not aliased because their contracts differ.
func registerLegacyPageRedirects(router chi.Router) {
	aliases := map[string]string{
		"/history":      "/runs",
		"/env":          "/environment",
		"/proxy":        "/proxies",
		"/pull":         "/scripts",
		"/deps":         "/dependencies",
		"/notify":       "/notifications",
		"/panel/status": "/service",
		"/config":       "/settings",
	}
	redirect := func(target func(*http.Request) (string, bool)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			location, ok := target(r)
			if !ok {
				notFound(w, r)
				return
			}
			http.Redirect(w, r, location, http.StatusMovedPermanently)
		}
	}
	for source, destination := range aliases {
		target := destination
		handler := redirect(func(r *http.Request) (string, bool) {
			return target + rawQuerySuffix(r), true
		})
		router.Get(source, handler)
		router.Head(source, handler)
	}
	router.Get("/task/new", redirect(func(r *http.Request) (string, bool) {
		return "/tasks/new" + rawQuerySuffix(r), true
	}))
	router.Head("/task/new", redirect(func(r *http.Request) (string, bool) {
		return "/tasks/new" + rawQuerySuffix(r), true
	}))
	for _, suffix := range []string{"edit", "config"} {
		legacySuffix := suffix
		currentSuffix := suffix
		handler := redirect(func(r *http.Request) (string, bool) {
			id := chi.URLParam(r, "id")
			if !legacyTaskID.MatchString(id) {
				return "", false
			}
			return "/tasks/" + id + "/" + currentSuffix + rawQuerySuffix(r), true
		})
		router.Get("/task/"+legacySuffix+"/{id}", handler)
		router.Head("/task/"+legacySuffix+"/{id}", handler)
	}
	router.Get("/collection/new", redirect(func(r *http.Request) (string, bool) {
		return "/collections" + rawQuerySuffix(r), true
	}))
	router.Head("/collection/new", redirect(func(r *http.Request) (string, bool) {
		return "/collections" + rawQuerySuffix(r), true
	}))
	handler := redirect(func(r *http.Request) (string, bool) {
		id := chi.URLParam(r, "id")
		if !legacyCollectionID.MatchString(id) {
			return "", false
		}
		return "/collections/" + id + rawQuerySuffix(r), true
	})
	router.Get("/collection/edit/{id}", handler)
	router.Head("/collection/edit/{id}", handler)
}

func rawQuerySuffix(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return ""
	}
	return "?" + r.URL.RawQuery
}

func isSPAPath(path string) bool {
	switch path {
	case "/", "/setup", "/login", "/verify", "/onboarding", "/service", "/operations", "/tasks", "/tasks/new", "/scripts", "/online-scripts", "/subscriptions", "/dependencies", "/collections", "/runs", "/logs", "/environment", "/settings", "/security", "/proxies", "/notifications", "/bots", "/backups":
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

func listenAddrFromServices(s []Services) string {
	if len(s) > 0 && s[0].PanelUpdate != nil {
		return s[0].PanelUpdate.ListenAddr()
	}
	return ""
}
