package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"

	"fls-go/internal/apitokens"
	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/bots"
	"fls-go/internal/chrootenv"
	"fls-go/internal/cleanup"
	"fls-go/internal/dependencies"
	"fls-go/internal/envmanage"
	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/logmanage"
	"fls-go/internal/notify"
	"fls-go/internal/onboarding"
	"fls-go/internal/onlinescripts"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/panelupdate"
	"fls-go/internal/proxies"
	"fls-go/internal/runner"
	"fls-go/internal/runtimecap"
	"fls-go/internal/scheduler"
	"fls-go/internal/servicecontrol"
	"fls-go/internal/serviceproxy"
	"fls-go/internal/subscriptions"
	"fls-go/internal/tasks"
	"fls-go/internal/webhooks"
	"github.com/go-chi/chi/v5"
)

type Services struct {
	Files          *files.Service
	Writer         *files.Writer
	Import         *files.ImportService
	Repo           *files.RepoService
	Tasks          *tasks.Service
	Runner         *runner.Service
	Webhooks       *webhooks.Service
	Jobs           *jobs.Service
	Scheduler      *scheduler.Runtime
	Onboarding     *onboarding.Service
	Proxies        *proxies.Service
	Notify         *notify.Service
	Bots           *bots.Service
	BotLLM         *bots.LLMService
	OnlineScripts  *onlinescripts.Service
	Subscriptions  *subscriptions.Service
	Dependencies   *dependencies.Service
	Chroot         *chrootenv.Manager
	Logs           *logmanage.Service
	Environment    *envmanage.Service
	PanelSettings  *panelsettings.Service
	Backup         *backupweb.Service
	Cleanup        *cleanup.Service
	ServiceControl *servicecontrol.Controller
	PanelUpdate    *panelupdate.Manager
	ServiceProxies *serviceproxy.Manager
	DataDir        string
	PanelAccess    *PanelAccess
	TrustedProxies []netip.Prefix
	APITokens      *apitokens.Service
}

func businessRequest(w http.ResponseWriter, r *http.Request) (operations.Request, bool) {
	session, ok := r.Context().Value(sessionKey{}).(auth.Session)
	if !ok {
		authError(w, auth.ErrUnauthenticated)
		return operations.Request{}, false
	}
	id, key := r.Header.Get("X-Request-ID"), r.Header.Get("Idempotency-Key")
	if len(r.Header.Values("X-Request-ID")) != 1 || len(r.Header.Values("Idempotency-Key")) != 1 || !operations.ValidRequestID(id) || !operations.ValidRequestID(key) {
		apiError(w, 400, "invalid_request_id", "Request identity and idempotency key are required")
		return operations.Request{}, false
	}
	w.Header().Set("X-Request-ID", id)
	return operations.Request{Principal: session.Subject, RequestID: id, Key: key}, true
}

func decodeBusiness(w http.ResponseWriter, r *http.Request, value any) bool {
	return decodeBusinessLimit(w, r, value, operations.MaxJSON)
}

func decodeBusinessLimit(w http.ResponseWriter, r *http.Request, value any, maxBytes int) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		apiError(w, 400, "invalid_request", "JSON content type required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(maxBytes))
	data, err := io.ReadAll(r.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apiError(w, 413, "body_too_large", "Request body exceeds limit")
		return false
	}
	if err != nil || operations.ValidateObjectLimit(data, maxBytes) != nil {
		apiError(w, 400, "invalid_request", "Invalid JSON object")
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(value); err != nil {
		apiError(w, 400, "invalid_request", "请求字段无效")
		return false
	}
	return true
}

func businessError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, runtimecap.ErrUnsupported):
		apiError(w, http.StatusUnprocessableEntity, "runtime_unsupported", runtimecap.ErrUnsupported.Error())
	case errors.Is(err, notify.ErrConfig):
		apiError(w, 400, "invalid_request", "Invalid notification configuration")
	case errors.Is(err, notify.ErrStale):
		apiError(w, 409, "stale_revision", "Notification revision changed")
	case errors.Is(err, notify.ErrReferenced):
		apiError(w, 409, "notification_referenced", "Notification is referenced by tasks or default policy")
	case errors.Is(err, notify.ErrAuthBound):
		apiError(w, 409, "auth_channel_protected", "Authentication notification requires the authentication configuration flow")
	case errors.Is(err, notify.ErrDisabled):
		apiError(w, 409, "notification_disabled", "Notification channel is disabled")
	case errors.Is(err, notify.ErrBotTarget):
		apiError(w, 409, "bot_target_unavailable", "Bot binding or configuration changed; select an enabled target explicitly")
	case errors.Is(err, proxies.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid proxy configuration")
	case errors.Is(err, proxies.ErrStale):
		apiError(w, 409, "stale_revision", "Proxy revision changed")
	case errors.Is(err, proxies.ErrReferenced):
		apiError(w, 409, "proxy_referenced", "Proxy is referenced by tasks")
	case errors.Is(err, proxies.ErrDisabled):
		apiError(w, 409, "proxy_disabled", "Selected proxy is disabled")
	case errors.Is(err, files.ErrTaskStale), errors.Is(err, files.ErrConfigUnset), errors.Is(err, files.ErrInvalid):
		fileWriteError(w, err)
	case errors.Is(err, runner.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid execution request")
	case errors.Is(err, runner.ErrStale):
		apiError(w, 409, "stale_revision", "Task revision changed")
	case errors.Is(err, runner.ErrBusy):
		apiError(w, 409, "resource_busy", "Task execution has not released its slot")
	case errors.Is(err, runner.ErrQueue):
		w.Header().Set("Retry-After", "5")
		apiError(w, 429, "queue_full", "Execution waiting queue is full")
	case errors.Is(err, runner.ErrClosed):
		apiError(w, 503, "service_stopping", "Runner is not accepting work")
	case errors.Is(err, runner.ErrUnsupported):
		apiError(w, 409, "unsupported_operation", "Task execution policy is not available")
	case errors.Is(err, runner.ErrLog):
		apiError(w, 409, "log_unavailable", "Execution log identity is unavailable or changed")
	case errors.Is(err, runner.ErrStopUnavailable):
		apiError(w, 409, "execution_unavailable", "Execution has no active process handle to stop")
	case errors.Is(err, tasks.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid task input or reference")
	case errors.Is(err, tasks.ErrStale):
		apiError(w, 409, "stale_revision", "Task revision changed")
	case errors.Is(err, tasks.ErrBusy):
		apiError(w, 409, "resource_busy", "Task execution has not released its slot")
	case errors.Is(err, tasks.ErrCollectionConflict):
		apiError(w, 409, "collection_conflict", "Task belongs to another collection")
	case errors.Is(err, envmanage.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid environment variable")
	case errors.Is(err, envmanage.ErrStale):
		apiError(w, 409, "stale_revision", "Environment variable revision changed")
	case errors.Is(err, envmanage.ErrExists):
		apiError(w, 409, "variable_exists", "Environment variable already exists")
	case errors.Is(err, envmanage.ErrGroupInvalid):
		apiError(w, 400, "invalid_request", "Invalid environment group")
	case errors.Is(err, envmanage.ErrGroupStale):
		apiError(w, 409, "stale_revision", "Environment group revision changed")
	case errors.Is(err, envmanage.ErrGroupExists):
		apiError(w, 409, "group_exists", "Environment group already exists")
	case errors.Is(err, panelsettings.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid panel settings")
	case errors.Is(err, panelsettings.ErrStale):
		apiError(w, 409, "stale_revision", "Panel settings revision changed")
	case errors.Is(err, tasks.ErrUnsupported), errors.Is(err, jobs.ErrUnsupported):
		apiError(w, 409, "unsupported_operation", "Requested action is not available")
	case errors.Is(err, jobs.ErrQueue):
		w.Header().Set("Retry-After", "5")
		apiError(w, 429, "queue_full", "任务队列已满，请稍后再试")
	case errors.Is(err, jobs.ErrClosed):
		w.Header().Set("Retry-After", "5")
		apiError(w, 503, "service_stopping", "Job service is not accepting work")
	default:
		operationError(w, err)
	}
}

func queryPage(w http.ResponseWriter, r *http.Request, allowed ...string) (int, int, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		apiError(w, 400, "invalid_request", "Invalid query parameters")
		return 0, 0, false
	}
	names := map[string]bool{"page": true, "page_size": true}
	for _, name := range allowed {
		names[name] = true
	}
	for name, values := range query {
		if !names[name] || len(values) != 1 {
			apiError(w, 400, "invalid_request", "Invalid query parameters")
			return 0, 0, false
		}
	}
	page, size := 1, 20
	if query.Has("page") {
		page, err = strconv.Atoi(query.Get("page"))
	}
	if err == nil && query.Has("page_size") {
		size, err = strconv.Atoi(query.Get("page_size"))
	}
	if err != nil || page < 1 || page > 1000000 || size < 1 || size > 100 {
		apiError(w, 400, "invalid_request", "Invalid pagination")
		return 0, 0, false
	}
	return page, size, true
}

func registerTasks(router chi.Router, service *tasks.Service, jobService *jobs.Service) {
	if service == nil {
		return
	}
	registerSchedulePreview(router, service)
	router.Get("/api/v1/settings/time", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		settings, err := service.ReadTimeSettings(r.Context())
		if err != nil {
			operationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
	})
	router.Get("/api/v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r, "q", "collection_id", "enabled")
		if !ok {
			return
		}
		query := r.URL.Query()
		var enabled *bool
		if query.Has("enabled") {
			value := query.Get("enabled")
			if value != "true" && value != "false" {
				apiError(w, 400, "invalid_request", "Invalid enabled filter")
				return
			}
			flag := value == "true"
			enabled = &flag
		}
		result, err := service.List(r.Context(), page, size, query.Get("q"), query.Get("collection_id"), enabled)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		result, err := service.Get(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	type edit struct {
		tasks.Input
		Revision     int64  `json:"revision"`
		Confirmation string `json:"confirmation_token"`
	}
	write := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			id := chi.URLParam(r, "id")
			var receipt operations.Receipt
			var err error
			switch action {
			case "create":
				var input struct {
					tasks.Input
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.Create(r.Context(), request, input.Input)
			case "update":
				var input edit
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.Update(r.Context(), request, id, input.Revision, input.Input)
			case "delete":
				var input struct {
					Revision     int64  `json:"revision"`
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.Delete(r.Context(), request, id, input.Revision)
			case "copy":
				var input struct {
					Revision     int64  `json:"revision"`
					Name         string `json:"name"`
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.Copy(r.Context(), request, id, input.Revision, input.Name)
			default:
				var input struct {
					Revision     int64  `json:"revision"`
					Enabled      *bool  `json:"enabled"`
					Pinned       *bool  `json:"pinned"`
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				value := input.Enabled
				if action == "pinned" {
					value = input.Pinned
				}
				if value == nil || action == "enabled" && input.Pinned != nil || action == "pinned" && input.Enabled != nil {
					apiError(w, 400, "invalid_request", "Explicit flag is required")
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.Flag(r.Context(), request, id, input.Revision, action, *value)
			}
			if err != nil {
				businessError(w, err)
				return
			}
			status := 200
			if action == "create" {
				status = 201
			}
			writeJSON(w, status, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
		}
	}
	router.Post("/api/v1/tasks", write("create"))
	router.Put("/api/v1/tasks/{id}", write("update"))
	router.Delete("/api/v1/tasks/{id}", write("delete"))
	router.Post("/api/v1/tasks/{id}/copy", write("copy"))
	router.Post("/api/v1/tasks/{id}/enabled", write("enabled"))
	router.Post("/api/v1/tasks/{id}/pinned", write("pinned"))
	router.Post("/api/v1/tasks/file-references", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			tasks.FileReferenceUpdateRequest
			Confirmation string `json:"confirmation_token"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		request.Confirmation = input.Confirmation
		receipt, err := service.UpdateFileReferences(r.Context(), request, input.FileReferenceUpdateRequest)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	if jobService == nil {
		return
	}
	router.Post("/api/v1/tasks/bulk", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			tasks.Bulk
			Confirmation string `json:"confirmation_token"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		intent, err := tasks.BulkIntent(input.Bulk)
		if err != nil {
			businessError(w, err)
			return
		}
		request.Intent = intent
		request.Confirmation = input.Confirmation
		result, err := jobService.Submit(r.Context(), request)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
	})
}

func registerJobs(router chi.Router, service *jobs.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r, "kind", "status")
		if !ok {
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		query := r.URL.Query()
		result, err := service.List(r.Context(), session.Subject, query.Get("kind"), query.Get("status"), page, size)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		session := r.Context().Value(sessionKey{}).(auth.Session)
		result, err := service.Get(r.Context(), session.Subject, chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Post("/api/v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Version string `json:"expected_version"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Cancel(r.Context(), request, chi.URLParam(r, "id"), input.Version)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
