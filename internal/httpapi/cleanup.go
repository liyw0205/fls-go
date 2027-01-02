package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"fls-go/internal/cleanup"
	"github.com/go-chi/chi/v5"
)

func cleanupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, cleanup.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "保留天数必须在 0 到 3650 之间")
	case errors.Is(err, cleanup.ErrStale):
		apiError(w, http.StatusConflict, "stale_revision", "清理设置已被其他请求修改，请刷新后重试")
	case errors.Is(err, cleanup.ErrDisabled):
		apiError(w, http.StatusBadRequest, "cleanup_disabled", "请先设置大于 0 的保留天数并保存后再立即清理")
	default:
		apiError(w, http.StatusInternalServerError, "cleanup_failed", "清理操作失败")
	}
}

// RegisterCleanup mounts the history cleanup settings and manual run endpoints.
func RegisterCleanup(router chi.Router, service *cleanup.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/cleanup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := backupSession(w, r); !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		settings, err := service.Get(r.Context())
		if err != nil {
			cleanupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
	})
	router.Put("/api/v1/cleanup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		var input struct {
			HistoryDays int   `json:"history_days"`
			ReceiptDays *int  `json:"receipt_days"`
			Revision    int64 `json:"revision"`
		}
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		settings, err := service.SaveRetention(r.Context(), input.HistoryDays, input.ReceiptDays, input.Revision)
		if err != nil {
			cleanupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": settings})
	})
	router.Post("/api/v1/cleanup/run", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		var input struct{}
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		settings, err := service.Get(r.Context())
		if err != nil {
			cleanupError(w, err)
			return
		}
		if settings.HistoryDays <= 0 && settings.ReceiptDays <= 0 {
			cleanupError(w, cleanup.ErrDisabled)
			return
		}
		deadline := time.Now().Add(2 * time.Minute)
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(deadline)
		_ = controller.SetWriteDeadline(deadline.Add(10 * time.Second))
		ctx, cancel := context.WithDeadline(r.Context(), deadline)
		defer cancel()
		summary, err := service.RunNow(ctx)
		if err != nil {
			cleanupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": summary})
	})
}
