package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"fls-go/internal/auth"
	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"github.com/go-chi/chi/v5"
)

func logManagementError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, logmanage.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "Invalid log request")
	case errors.Is(err, logmanage.ErrNotFound):
		apiError(w, http.StatusNotFound, "not_found", "Log not found")
	case errors.Is(err, logmanage.ErrBusy):
		apiError(w, http.StatusConflict, "log_busy", "Log belongs to an operation that may still be running")
	case errors.Is(err, logmanage.ErrStale):
		apiError(w, http.StatusConflict, "stale_version", "Log changed or no longer matches the cleanup policy")
	case errors.Is(err, logmanage.ErrUnsafe), errors.Is(err, logmanage.ErrImmutable), errors.Is(err, runner.ErrLog):
		apiError(w, http.StatusConflict, "log_unavailable", "Log identity cannot be safely changed or read")
	case errors.Is(err, operations.ErrConflict):
		apiError(w, http.StatusConflict, "idempotency_conflict", "Request identity conflicts with the original intent")
	case errors.Is(err, operations.ErrStale):
		apiError(w, http.StatusConflict, "stale_revision", "Log policy revision changed")
	default:
		operationError(w, err)
	}
}

func registerLogManagement(router chi.Router, service *logmanage.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/logs", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r, "q")
		if !ok {
			return
		}
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		result, err := service.List(r.Context(), session.Subject, r.URL.Query().Get("q"), page, size)
		if err != nil {
			logManagementError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/logs/policy", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "Log policy does not accept query parameters")
			return
		}
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		policy, err := service.GetPolicy(r.Context(), session.Subject)
		if err != nil {
			logManagementError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": policy})
	})
	router.Put("/api/v1/logs/policy", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "Log policy does not accept query parameters")
			return
		}
		var input struct {
			RetentionDays int   `json:"retention_days"`
			Revision      int64 `json:"revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, policy, err := service.SetPolicy(r.Context(), request, input.RetentionDays, input.Revision)
		if err != nil {
			logManagementError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"operation": receipt, "policy": policy}})
	})
	router.Get("/api/v1/logs/{id}/tail", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.ForceQuery || len(r.URL.Query()) > 1 || len(r.URL.Query()["lines"]) > 1 || len(r.URL.Query()) == 1 && !r.URL.Query().Has("lines") {
			apiError(w, http.StatusBadRequest, "invalid_request", "Invalid log tail query")
			return
		}
		lines := 200
		if raw := r.URL.Query().Get("lines"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > 1200 {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid log line limit")
				return
			}
			lines = value
		}
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		result, err := service.Tail(r.Context(), session.Subject, chi.URLParam(r, "id"), lines)
		if err != nil {
			logManagementError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
	router.Delete("/api/v1/logs/{id}", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "Log deletion does not accept query parameters")
			return
		}
		var input struct {
			Version string `json:"version"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Delete(r.Context(), request, chi.URLParam(r, "id"), input.Version)
		if err != nil {
			logManagementError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
