package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"fls-go/internal/bots"
	"fls-go/internal/notify"
	"fls-go/internal/onboarding"
	"fls-go/internal/operations"
	"github.com/go-chi/chi/v5"
)

func onboardingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, onboarding.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid onboarding step")
	case errors.Is(err, onboarding.ErrUnavailable):
		apiError(w, 503, "maintenance_required", "Onboarding state requires maintenance")
	default:
		businessError(w, err)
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
			Step          string          `json:"step"`
			Action        string          `json:"action"`
			Revision      int64           `json:"revision"`
			Configuration json.RawMessage `json:"configuration"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		var receipt operations.Receipt
		var err error
		switch {
		case input.Action == "skip" && len(input.Configuration) == 0:
			receipt, err = service.Skip(r.Context(), request, input.Step, input.Revision)
		case input.Action == "configure" && input.Step == "notification" && len(input.Configuration) > 0:
			var evidence notify.TestEvidence
			decoder := json.NewDecoder(bytes.NewReader(input.Configuration))
			decoder.DisallowUnknownFields()
			if operations.ValidateObject(input.Configuration) != nil || decoder.Decode(&evidence) != nil {
				onboardingError(w, onboarding.ErrInvalid)
				return
			}
			receipt, err = service.ConfigureNotification(r.Context(), request, input.Revision, evidence)
		case input.Action == "configure" && input.Step == "bots" && len(input.Configuration) > 0:
			var evidence bots.TestEvidence
			decoder := json.NewDecoder(bytes.NewReader(input.Configuration))
			decoder.DisallowUnknownFields()
			if operations.ValidateObject(input.Configuration) != nil || decoder.Decode(&evidence) != nil {
				onboardingError(w, onboarding.ErrInvalid)
				return
			}
			receipt, err = service.ConfigureBots(r.Context(), request, input.Revision, evidence)
		default:
			onboardingError(w, onboarding.ErrInvalid)
			return
		}
		if err != nil {
			onboardingError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
