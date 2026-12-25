package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/bots"
	"fls-go/internal/notify"
	"github.com/go-chi/chi/v5"
)

func llmError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, bots.ErrLLMInvalid):
		apiError(w, 400, "invalid_request", "Invalid LLM configuration")
	case errors.Is(err, bots.ErrLLMStale):
		apiError(w, 409, "stale_revision", "LLM configuration revision changed")
	case errors.Is(err, bots.ErrLLMNotConfigured):
		apiError(w, 409, "llm_not_configured", "LLM is not configured")
	case errors.Is(err, bots.ErrLLMUnavailable):
		apiError(w, 502, "llm_unavailable", "LLM service request failed")
	default:
		businessError(w, err)
	}
}

func registerBotLLM(router chi.Router, service *bots.LLMService) {
	if service == nil {
		return
	}
	router.Get("/api/v1/bot-llm", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		settings, err := service.Read(r.Context())
		if err != nil {
			llmError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
	})
	router.Put("/api/v1/bot-llm", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		if _, ok := businessRequest(w, r); !ok {
			return
		}
		var input struct {
			Revision int64        `json:"revision"`
			BaseURL  string       `json:"base_url"`
			Model    string       `json:"model"`
			APIKey   notify.Patch `json:"api_key"`
			Persona  *string      `json:"persona"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		settings, err := service.Write(r.Context(), bots.LLMSettingsInput{Revision: input.Revision, BaseURL: input.BaseURL, Model: input.Model, APIKey: input.APIKey, Persona: input.Persona})
		if err != nil {
			llmError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
	})
	router.Post("/api/v1/bot-llm/models", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		if _, ok := businessRequest(w, r); !ok {
			return
		}
		var input struct {
			BaseURL string `json:"base_url"`
			APIKey  string `json:"api_key"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		models, err := service.Models(r.Context(), input.BaseURL, input.APIKey)
		if err != nil {
			llmError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"models": models}})
	})
}
