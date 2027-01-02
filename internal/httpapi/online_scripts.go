package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/onlinescripts"
	"fls-go/internal/operations"
	"fls-go/internal/tasks"
	"github.com/go-chi/chi/v5"
)

func registerOnlineScripts(router chi.Router, service *onlinescripts.Service, taskService *tasks.Service, queue *jobs.Service) {
	if service == nil || queue == nil {
		return
	}
	router.Get("/api/v1/online-scripts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		page, size, ok := queryPage(w, r, "q", "category")
		if !ok {
			return
		}
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		if service.ShouldAutoRefresh(r.Context()) {
			autoRefreshOnce.Do(func() {
				go func() {
					time.Sleep(1500 * time.Millisecond)
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					reqID := uuidForAutoRefresh()
					opsReq := operations.Request{RequestID: reqID, Key: reqID, Principal: session.Subject}
					_, _ = service.Submit(ctx, queue, opsReq)
				}()
			})
		}
		query := r.URL.Query()
		result, err := service.List(r.Context(), page, size, query.Get("q"), query.Get("category"))
		if err != nil {
			onlineScriptError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
	if taskService != nil {
		router.Post("/api/v1/online-scripts/tasks/import", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" || r.URL.ForceQuery {
				apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
				return
			}
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			var input struct {
				ScriptID string `json:"script_id"`
				Version  string `json:"expected_version"`
				Indexes  []int  `json:"task_indexes"`
				Enabled  bool   `json:"enabled"`
			}
			if !decodeBusiness(w, r, &input) {
				return
			}
			receipt, err := service.ImportTasks(r.Context(), taskService, request, input.ScriptID, input.Version, input.Indexes, input.Enabled)
			if err != nil {
				onlineScriptError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
		})
	}
	router.Post("/api/v1/online-scripts/install", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			ScriptID       string `json:"script_id"`
			CatalogVersion string `json:"catalog_version"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		submission, err := service.SubmitInstall(r.Context(), queue, request, input.ScriptID, input.CatalogVersion)
		if err != nil {
			onlineScriptError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
	router.Get("/api/v1/online-scripts/installs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		query := r.URL.Query()
		if r.URL.ForceQuery || len(query) > 1 || len(query["lines"]) > 1 || len(query) == 1 && !query.Has("lines") {
			apiError(w, http.StatusBadRequest, "invalid_request", "Invalid install log query")
			return
		}
		lines := 200
		if raw := query.Get("lines"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > 1200 {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid install log line limit")
				return
			}
			lines = value
		}
		result, err := service.TailInstallLog(r.Context(), session.Subject, chi.URLParam(r, "id"), lines)
		if err != nil {
			onlineScriptError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
	router.Post("/api/v1/online-scripts/refresh", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct{}
		if !decodeBusiness(w, r, &input) {
			return
		}
		submission, err := service.Submit(r.Context(), queue, request)
		if err != nil {
			onlineScriptError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
	router.Get("/api/v1/online-scripts/source", func(w http.ResponseWriter, r *http.Request) {
		u, err := service.SourceURL(r.Context())
		if err != nil {
			apiError(w, 500, "source_failed", "读取在线脚本源失败")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{
			"url": u, "presets": onlinescripts.PresetSources(), "custom": service.CustomSources(r.Context()),
		}})
	})
	router.Put("/api/v1/online-scripts/source", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query not supported")
			return
		}
		var in struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiError(w, 400, "invalid_request", "无效请求")
			return
		}
		reqID := uuidForAutoRefresh()
		session := r.Context().Value(sessionKey{}).(auth.Session)
		request := operations.Request{RequestID: reqID, Key: reqID, Principal: session.Subject}
		if r.Header.Get("X-Request-ID") != "" || r.Header.Get("Idempotency-Key") != "" {
			var ok bool
			request, ok = businessRequest(w, r)
			if !ok {
				return
			}
		}
		if _, err := service.SetSourceURL(r.Context(), in.URL); err != nil {
			onlineScriptError(w, err)
			return
		}
		submission, err := service.Submit(r.Context(), queue, request)
		if err != nil {
			onlineScriptError(w, err)
			return
		}
		u, _ := service.SourceURL(r.Context())
		writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"submission": submission, "url": u}})
	})
	router.Post("/api/v1/online-scripts/sources", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query not supported")
			return
		}
		var in struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiError(w, 400, "invalid_request", "无效请求")
			return
		}
		list, err := service.SaveCustomSource(r.Context(), in.Name, in.URL)
		if err != nil {
			apiError(w, 400, "invalid_source", "源名称需 1-40 字，地址需为有效的 https:// URL（无查询参数）")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": list})
	})
	router.Delete("/api/v1/online-scripts/sources", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiError(w, 400, "invalid_request", "无效请求")
			return
		}
		list, err := service.DeleteCustomSource(r.Context(), strings.TrimSpace(in.URL))
		if err != nil {
			apiError(w, 500, "delete_failed", "删除失败")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": list})
	})
}

var autoRefreshOnce sync.Once

func uuidForAutoRefresh() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func onlineScriptError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, onlinescripts.ErrInvalid), errors.Is(err, operations.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "Invalid online script request")
	case errors.Is(err, onlinescripts.ErrBusy):
		apiError(w, http.StatusConflict, "refresh_active", "The online script source is already refreshing")
	case errors.Is(err, onlinescripts.ErrInstallStale):
		apiError(w, http.StatusConflict, "stale_version", "The online script catalog changed; reload it before installing")
	case errors.Is(err, onlinescripts.ErrInstallActive):
		apiError(w, http.StatusConflict, "install_active", "An install for this target is already active")
	case errors.Is(err, tasks.ErrOnlineVersion):
		apiError(w, http.StatusConflict, "stale_version", "The online script changed; reload the catalog before importing tasks")
	case errors.Is(err, jobs.ErrQueue), errors.Is(err, operations.ErrCapacity):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "queue_full", "任务队列已满，请稍后再试")
	case errors.Is(err, jobs.ErrClosed):
		apiError(w, http.StatusServiceUnavailable, "service_stopping", "后台任务服务正在停止")
	default:
		businessError(w, err)
	}
}
