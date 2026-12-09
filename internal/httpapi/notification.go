package httpapi

import (
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/notify"
	"github.com/go-chi/chi/v5"
)

func registerNotificationAuth(router chi.Router, service *auth.Service, attempt func(http.ResponseWriter, *http.Request) bool) {
	router.Put("/api/v1/settings/auth/notification", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			Current  string          `json:"current_admin_token"`
			Code     string          `json:"code"`
			Revision int64           `json:"revision"`
			Telegram notify.Telegram `json:"telegram"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := service.ConfigureNotification(r.Context(), token, kind, input.Current, input.Code, input.Revision, input.Telegram); err != nil {
			authError(w, err)
			return
		}
		authChanged(w, r, kind)
	})
	router.Post("/api/v1/settings/auth/notification/enrollment", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			Current  string `json:"current_admin_token"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		credentials, err := service.EnrollNotification(r.Context(), token, kind, input.Current, input.Revision)
		if err != nil {
			authError(w, err)
			return
		}
		writeCredentials(w, r, credentials)
	})
	router.Post("/api/v1/settings/auth/notification/confirm", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			ID   string `json:"challenge_id"`
			Code string `json:"code"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := service.ConfirmNotification(r.Context(), token, kind, input.ID, input.Code); err != nil {
			authError(w, err)
			return
		}
		authChanged(w, r, kind)
	})
	router.Post("/api/v1/settings/auth/notification/disable", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			Current  string `json:"current_admin_token"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := service.DisableNotification(r.Context(), token, kind, input.Current, input.Revision); err != nil {
			authError(w, err)
			return
		}
		authChanged(w, r, kind)
	})
}
