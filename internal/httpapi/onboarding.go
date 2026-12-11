package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/onboarding"
	"github.com/go-chi/chi/v5"
)

func onboardingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, onboarding.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid onboarding step")
	case errors.Is(err, onboarding.ErrUnavailable):
		apiError(w, 503, "maintenance_required", "Onboarding state requires maintenance")
	default:
		operationError(w, err)
	}
}

func registerOnboarding(router chi.Router, service *onboarding.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/onboarding", func(w http.ResponseWriter, r *http.Request) {
		state, err := service.Get(r.Context())
		if err != nil {
			onboardingError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": state})
	})
	router.Put("/api/v1/onboarding", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Step     string `json:"step"`
			Action   string `json:"action"`
			Revision int64  `json:"revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if input.Action != "skip" {
			onboardingError(w, onboarding.ErrInvalid)
			return
		}
		receipt, err := service.Skip(r.Context(), request, input.Step, input.Revision)
		if err != nil {
			onboardingError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
