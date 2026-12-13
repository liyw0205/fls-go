package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/bots"
	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"github.com/go-chi/chi/v5"
)

func botError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, bots.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid bot input")
	case errors.Is(err, bots.ErrDisabled):
		apiError(w, 409, "bot_disabled", "Enable the bot before binding an identity")
	case errors.Is(err, bots.ErrBinding):
		apiError(w, 409, "bot_identity_not_allowed", "Both identity and chat must be explicitly allowed")
	default:
		businessError(w, err)
	}
}
func registerBots(router chi.Router, service *bots.Service, queue *jobs.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/bots", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			botError(w, bots.ErrInvalid)
			return
		}
		state, err := service.List(r.Context())
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": state})
	})
	supported := func(w http.ResponseWriter, r *http.Request) bool {
		if chi.URLParam(r, "kind") != "telegram" {
			apiError(w, 404, "bot_unavailable", "Bot adapter is not available")
			return false
		}
		return true
	}
	router.Put("/api/v1/bots/{kind}", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w, r) {
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision int64        `json:"revision"`
			Enabled  *bool        `json:"enabled"`
			APIBase  *string      `json:"api_base"`
			Users    []string     `json:"allowed_users"`
			Chats    []string     `json:"allowed_chats"`
			Token    notify.Patch `json:"bot_token"`
		}
		if r.URL.RawQuery != "" || !decodeBusiness(w, r, &input) {
			if r.URL.RawQuery != "" {
				botError(w, bots.ErrInvalid)
			}
			return
		}
		if input.Enabled == nil || input.APIBase == nil {
			botError(w, bots.ErrInvalid)
			return
		}
		receipt, err := service.Write(r.Context(), request, bots.Input{Revision: input.Revision, Enabled: *input.Enabled, Configuration: bots.Configuration{APIBase: *input.APIBase, Users: input.Users, Chats: input.Chats}, Token: input.Token})
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/bots/{kind}/test", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w, r) {
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision int64 `json:"revision"`
		}
		if r.URL.RawQuery != "" || !decodeBusiness(w, r, &input) {
			if r.URL.RawQuery != "" {
				botError(w, bots.ErrInvalid)
			}
			return
		}
		if queue == nil {
			apiError(w, 503, "jobs_unavailable", "Job service unavailable")
			return
		}
		submission, err := service.Test(r.Context(), request, queue, input.Revision)
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
	router.Post("/api/v1/bots/{kind}/bindings", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w, r) {
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision int64  `json:"revision"`
			User     string `json:"user_id"`
			Chat     string `json:"chat_id"`
		}
		if r.URL.RawQuery != "" || !decodeBusiness(w, r, &input) {
			if r.URL.RawQuery != "" {
				botError(w, bots.ErrInvalid)
			}
			return
		}
		result, err := service.CreateBinding(r.Context(), request, input.Revision, input.User, input.Chat)
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
	})
	router.Delete("/api/v1/bots/{kind}/bindings/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w, r) {
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision int64 `json:"revision"`
		}
		if r.URL.RawQuery != "" || !decodeBusiness(w, r, &input) {
			if r.URL.RawQuery != "" {
				botError(w, bots.ErrInvalid)
			}
			return
		}
		receipt, err := service.DeleteBinding(r.Context(), request, input.Revision, chi.URLParam(r, "id"))
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
