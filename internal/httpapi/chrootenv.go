package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/chrootenv"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"github.com/go-chi/chi/v5"
)

// registerChrootEnv exposes the module-bundled Linux runtime environment:
// a status read and an install/rebuild job submission.
func registerChrootEnv(router chi.Router, manager *chrootenv.Manager, queue *jobs.Service) {
	if queue == nil {
		return
	}
	router.Get("/api/v1/chroot-env", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := r.Context().Value(sessionKey{}).(auth.Session); !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		status := chrootenv.Status{Configured: false, State: chrootenv.StateAbsent}
		if manager != nil {
			status = manager.Status()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": status})
	})
	router.Post("/api/v1/chroot-env/prepare", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Action string `json:"action"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if manager == nil || !manager.Configured() {
			apiError(w, http.StatusUnprocessableEntity, "chroot_not_configured", "当前面板没有启用 chroot 运行环境（仅原生 Android 模块会启用）")
			return
		}
		submission, err := manager.SubmitPrepare(r.Context(), queue, request, input.Action)
		if err != nil {
			chrootError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
}

func chrootError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, chrootenv.ErrModuleMissing):
		apiError(w, http.StatusUnprocessableEntity, "module_rootfs_missing", "模块内未随附 rootfs 归档，请升级模块后重试")
	case errors.Is(err, chrootenv.ErrBusy):
		apiError(w, http.StatusConflict, "prepare_active", "已有一个运行环境任务未结束")
	case errors.Is(err, chrootenv.ErrNotConfigured):
		apiError(w, http.StatusUnprocessableEntity, "chroot_not_configured", "当前面板没有启用 chroot 运行环境")
	case errors.Is(err, operations.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "运行环境请求无效")
	case errors.Is(err, jobs.ErrQueue), errors.Is(err, operations.ErrCapacity):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "queue_full", "Job capacity is currently occupied")
	case errors.Is(err, jobs.ErrClosed):
		apiError(w, http.StatusServiceUnavailable, "service_stopping", "Job service is stopping")
	default:
		businessError(w, err)
	}
}
