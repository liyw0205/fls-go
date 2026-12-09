package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"github.com/go-chi/chi/v5"
)

func operationError(w http.ResponseWriter, err error) {
	status, code, message := 503, "storage_busy", "Operation storage unavailable"
	switch {
	case errors.Is(err, operations.ErrInvalid):
		status, code, message = 400, "invalid_request", "Invalid operation identity"
	case errors.Is(err, operations.ErrNotFound):
		status, code, message = 404, "not_found", "Operation receipt not found"
	case errors.Is(err, operations.ErrConflict):
		status, code, message = 409, "idempotency_conflict", "Request identity conflicts with the original intent"
	case errors.Is(err, operations.ErrStale):
		status, code, message = 409, "stale_version", "Operation receipt version changed"
	case errors.Is(err, operations.ErrTransition):
		status, code, message = 409, "unsupported_operation", "Operation state transition is not permitted"
	case errors.Is(err, operations.ErrCapacity), errors.Is(err, operations.ErrCorrupt):
		code, message = "maintenance_required", "Operation evidence requires maintenance"
	}
	if status == 503 {
		w.Header().Set("Retry-After", "5")
	}
	apiError(w, status, code, message)
}

func registerOperations(router chi.Router, service *operations.Service) {
	read := func(byRequest bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			session, ok := r.Context().Value(sessionKey{}).(auth.Session)
			if !ok {
				authError(w, auth.ErrUnauthenticated)
				return
			}
			if service == nil {
				operationError(w, errors.New("operation service unavailable"))
				return
			}
			var receipt operations.Receipt
			var err error
			requestID := ""
			if byRequest {
				requestID = chi.URLParam(r, "request_id")
				if !operations.ValidRequestID(requestID) {
					apiError(w, 400, "invalid_request_id", "Invalid request identity")
					return
				}
				receipt, err = service.ByRequest(r.Context(), session.Subject, requestID)
			} else {
				receipt, err = service.Get(r.Context(), session.Subject, chi.URLParam(r, "id"))
			}
			if err != nil {
				operationError(w, err)
				return
			}
			if requestID == "" {
				requestID = receipt.RequestID
			}
			w.Header().Set("X-Request-ID", requestID)
			writeJSON(w, 200, map[string]any{"ok": true, "request_id": requestID, "data": receipt})
		}
	}
	router.Get("/api/v1/operations/by-request/{request_id}", read(true))
	router.Get("/api/v1/operations/{id}", read(false))
}
