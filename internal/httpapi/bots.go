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
	router.Get("/ws", func(w http.ResponseWriter, r *http.Request) { service.ForKind("onebot-v11").ServeOneBot(w, r, queue) })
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
	supported := func(w http.ResponseWriter, r *http.Request) *bots.Service {
		adapter := service.ForKind(chi.URLParam(r, "kind"))
		if adapter == nil {
			apiError(w, 404, "bot_unavailable", "Bot adapter is not available")
			return nil
		}
		return adapter
	}
	router.Put("/api/v1/bots/{kind}", func(w http.ResponseWriter, r *http.Request) {
		adapter := supported(w, r)
		if adapter == nil {
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if chi.URLParam(r, "kind") == "onebot-v11" {
			var input struct {
				Revision int64        `json:"revision"`
				Enabled  *bool        `json:"enabled"`
				SelfID   *string      `json:"self_id"`
				Sources  []string     `json:"allowed_sources"`
				Users    []string     `json:"allowed_users"`
				Chats    []string     `json:"allowed_chats"`
				Admins   []string     `json:"admin_users"`
				Token    notify.Patch `json:"access_token"`
			}
			if r.URL.RawQuery != "" {
				botError(w, bots.ErrInvalid)
				return
			}
			if !decodeBusiness(w, r, &input) {
				return
			}
			if input.Enabled == nil || input.SelfID == nil || input.Sources == nil {
				botError(w, bots.ErrInvalid)
				return
			}
			receipt, err := adapter.Write(r.Context(), request, bots.Input{Revision: input.Revision, Enabled: *input.Enabled, Configuration: bots.Configuration{SelfID: *input.SelfID, Sources: input.Sources, Users: input.Users, Chats: input.Chats, AdminUsers: input.Admins}, Token: input.Token})
			if err != nil {
				botError(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
			return
		}
		if chi.URLParam(r, "kind") == "qq" {
			var input struct {
				Revision int64        `json:"revision"`
				Enabled  *bool        `json:"enabled"`
				AppID    *string      `json:"app_id"`
				Sandbox  *bool        `json:"sandbox"`
				Users    []string     `json:"allowed_users"`
				Chats    []string     `json:"allowed_chats"`
				Admins   []string     `json:"admin_users"`
				Secret   notify.Patch `json:"client_secret"`
			}
			if r.URL.RawQuery != "" {
				botError(w, bots.ErrInvalid)
				return
			}
			if !decodeBusiness(w, r, &input) {
				return
			}
			if input.Enabled == nil || input.AppID == nil || input.Sandbox == nil {
				botError(w, bots.ErrInvalid)
				return
			}
			receipt, err := adapter.Write(r.Context(), request, bots.Input{Revision: input.Revision, Enabled: *input.Enabled, Configuration: bots.Configuration{AppID: *input.AppID, Sandbox: input.Sandbox, Users: input.Users, Chats: input.Chats, AdminUsers: input.Admins}, Token: input.Secret})
			if err != nil {
				botError(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
			return
		}
		var input struct {
			Revision int64        `json:"revision"`
			Enabled  *bool        `json:"enabled"`
			APIBase  *string      `json:"api_base"`
			Users    []string     `json:"allowed_users"`
			Chats    []string     `json:"allowed_chats"`
			Admins   []string     `json:"admin_users"`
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
		receipt, err := adapter.Write(r.Context(), request, bots.Input{Revision: input.Revision, Enabled: *input.Enabled, Configuration: bots.Configuration{APIBase: *input.APIBase, Users: input.Users, Chats: input.Chats, AdminUsers: input.Admins}, Token: input.Token})
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/bots/{kind}/test", func(w http.ResponseWriter, r *http.Request) {
		adapter := supported(w, r)
		if adapter == nil {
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
		submission, err := adapter.Test(r.Context(), request, queue, input.Revision)
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
	router.Post("/api/v1/bots/{kind}/bindings", func(w http.ResponseWriter, r *http.Request) {
		adapter := supported(w, r)
		if adapter == nil {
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
		result, err := adapter.CreateBinding(r.Context(), request, input.Revision, input.User, input.Chat)
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
	})
	router.Delete("/api/v1/bots/{kind}/bindings/{id}", func(w http.ResponseWriter, r *http.Request) {
		adapter := supported(w, r)
		if adapter == nil {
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
		receipt, err := adapter.DeleteBinding(r.Context(), request, input.Revision, chi.URLParam(r, "id"))
		if err != nil {
			botError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
