package httpapi

import (
	"errors"
	"net/http"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/subscriptions"
	"github.com/go-chi/chi/v5"
)

func registerSubscriptions(router chi.Router, service *subscriptions.Service, queue *jobs.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		page, size, ok := queryPage(w, r)
		if !ok {
			return
		}
		result, err := service.List(r.Context(), page, size)
		if err != nil {
			subscriptionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
	router.Post("/api/v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input subscriptions.Input
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Create(r.Context(), request, input)
		if err != nil {
			subscriptionError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Get("/api/v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		item, err := service.Get(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			subscriptionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": item})
	})
	router.Put("/api/v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			subscriptions.Input
			Revision int64 `json:"revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Update(r.Context(), request, chi.URLParam(r, "id"), input.Revision, input.Input)
		if err != nil {
			subscriptionError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Delete("/api/v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision int64 `json:"revision"`
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			subscriptionError(w, subscriptions.ErrInvalid)
			return
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Delete(r.Context(), request, chi.URLParam(r, "id"), input.Revision)
		if err != nil {
			subscriptionError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Get("/api/v1/subscriptions/{id}/tasks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		items, err := service.ListManagedTasks(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			subscriptionError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items, "total": len(items)}})
	})
	if queue != nil {
		router.Post("/api/v1/subscriptions/{id}/sync", func(w http.ResponseWriter, r *http.Request) {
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
			submission, err := service.SubmitSync(r.Context(), request, chi.URLParam(r, "id"), time.Time{})
			if err != nil {
				subscriptionError(w, err)
				return
			}
			w.Header().Set("X-Request-ID", request.RequestID)
			writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
		})
	}
}

func subscriptionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, subscriptions.ErrInvalid), errors.Is(err, operations.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "订阅配置无效")
	case errors.Is(err, subscriptions.ErrStale):
		apiError(w, http.StatusConflict, "stale_revision", "订阅已被修改，请刷新后重试")
	case errors.Is(err, subscriptions.ErrTarget):
		apiError(w, http.StatusConflict, "target_exists", "订阅目标目录已被占用")
	case errors.Is(err, subscriptions.ErrActive):
		apiError(w, http.StatusConflict, "sync_active", "该订阅正在同步")
	case errors.Is(err, subscriptions.ErrNotFound), errors.Is(err, operations.ErrNotFound):
		apiError(w, http.StatusNotFound, "not_found", "订阅不存在")
	case errors.Is(err, subscriptions.ErrBusy), errors.Is(err, operations.ErrCapacity):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "sync_capacity", "同步任务容量已满，请稍后再试")
	case errors.Is(err, jobs.ErrQueue):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "queue_full", "任务队列已满，请稍后再试")
	case errors.Is(err, jobs.ErrClosed):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusServiceUnavailable, "service_stopping", "后台任务服务正在停止")
	default:
		businessError(w, err)
	}
}
