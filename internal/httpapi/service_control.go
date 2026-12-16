package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/operations"
	"fls-go/internal/servicecontrol"
)

func serviceControlError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, servicecontrol.ErrInstanceChange):
		apiError(w, http.StatusConflict, "service_instance_changed", "服务实例已变化，请刷新后重试")
	case errors.Is(err, servicecontrol.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "仅支持 stop 或 restart")
	case errors.Is(err, servicecontrol.ErrBusy):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusConflict, "service_control_busy", "已有服务控制请求正在处理")
	case errors.Is(err, servicecontrol.ErrUnavailable):
		apiError(w, http.StatusConflict, "service_control_unsupported", "当前服务未由可控的系统服务管理器托管")
	case errors.Is(err, operations.ErrConflict):
		apiError(w, http.StatusConflict, "idempotency_conflict", "请求标识与原控制意图不匹配")
	case errors.Is(err, operations.ErrCapacity), errors.Is(err, operations.ErrCorrupt):
		apiError(w, http.StatusServiceUnavailable, "maintenance_required", "服务控制记录需要维护")
	default:
		operationError(w, err)
	}
}

func registerServiceControl(router interfaceRouter, controller *servicecontrol.Controller) {
	if controller == nil {
		return
	}
	router.Get("/api/v1/service/control", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不接受查询参数")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
			"available": controller.Available(), "mode": controller.Mode(), "instance_id": controller.InstanceID(),
		}})
	})
	router.Post("/api/v1/service/control", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不接受查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Action     string `json:"action"`
			InstanceID string `json:"instance_id"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := controller.Submit(r.Context(), request, input.Action, input.InstanceID)
		if err != nil {
			serviceControlError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}

// interfaceRouter is the subset of chi.Router used by service registration.
type interfaceRouter interface {
	Get(string, http.HandlerFunc)
	Post(string, http.HandlerFunc)
}
