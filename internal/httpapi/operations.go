package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/runtimecap"
	"github.com/go-chi/chi/v5"
)

func operationError(w http.ResponseWriter, err error) {
	status, code, message := 503, "storage_busy", "Operation storage unavailable"
	switch {
	case errors.Is(err, runtimecap.ErrUnsupported):
		status, code, message = 422, "runtime_unsupported", runtimecap.ErrUnsupported.Error()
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
	case errors.Is(err, operations.ErrUnsupported):
		status, code, message = 409, "unsupported_operation", "Operation preview is not available"
	case errors.Is(err, operations.ErrConfirmation):
		status, code, message = 409, "confirmation_required", "A matching unexpired confirmation is required"
	case errors.Is(err, operations.ErrCapacity), errors.Is(err, operations.ErrCorrupt):
		code, message = "maintenance_required", "Operation evidence requires maintenance"
	}
	if status == 503 {
		w.Header().Set("Retry-After", "5")
	}
	apiError(w, status, code, message)
}

func registerOperations(router chi.Router, service *operations.Service, jobService *jobs.Service, fileWriter *files.Writer) {
	router.Post("/api/v1/operations/preview", func(w http.ResponseWriter, r *http.Request) {
		if service == nil {
			operationError(w, errors.New("operation service unavailable"))
			return
		}
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		var input operations.PreviewRequest
		if !decodeBusiness(w, r, &input) {
			return
		}
		preview, err := service.Preview(r.Context(), session.Subject, input)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": preview})
	})
	if jobService != nil || fileWriter != nil {
		router.Post("/api/v1/operations/{id}/reconcile", func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			if _, ok := fileQuery(w, r); !ok {
				return
			}
			var input struct {
				ExpectedVersion string `json:"expected_version"`
				Action          string `json:"action"`
			}
			if !decodeBusiness(w, r, &input) {
				return
			}
			if service == nil {
				operationError(w, operations.ErrUnsupported)
				return
			}
			original, err := service.Get(r.Context(), request.Principal, chi.URLParam(r, "id"))
			if err != nil {
				operationError(w, err)
				return
			}
			if (original.Kind == "scripts.create" || original.Kind == "scripts.directory.create" || original.Kind == "scripts.change" || original.Kind == "scripts.update" || original.Kind == "tasks.config.update") && fileWriter != nil {
				receipt, err := fileWriter.Reconcile(r.Context(), request, original.ID, input.ExpectedVersion, input.Action)
				fileWriteResponse(w, request.RequestID, receipt, err)
				return
			}
			if jobService == nil {
				operationError(w, operations.ErrUnsupported)
				return
			}
			receipt, err := jobService.Reconcile(r.Context(), request, original.ID, input.ExpectedVersion, input.Action)
			if err != nil {
				businessError(w, err)
				return
			}
			w.Header().Set("X-Request-ID", request.RequestID)
			writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
		})
	}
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
