package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
)

func writeCredentials(w http.ResponseWriter, r *http.Request, credentials auth.Credentials) {
	if credentials.Challenge != nil {
		writeJSON(w, 202, map[string]any{"ok": true, "data": map[string]any{"verification_required": true, "challenge": credentials.Challenge}})
		return
	}
	data := map[string]any{"session": credentials.Session}
	if credentials.Kind == "cookie" {
		cookie := &http.Cookie{Name: sessionCookie, Value: credentials.Token, Path: "/api/v1", HttpOnly: true, Secure: requestHTTPS(r), SameSite: http.SameSiteLaxMode}
		if credentials.Remember {
			cookie.Expires = credentials.Session.ExpiresAt
			cookie.MaxAge = 30 * 24 * 60 * 60
		}
		setSessionCookies(w, cookie)
	} else {
		data["session_token"] = credentials.Token
	}
	writeJSON(w, 200, map[string]any{"ok": true, "data": data})
}

func setSessionCookies(w http.ResponseWriter, cookie *http.Cookie) {
	// Disjoint paths send exactly one session credential to either endpoint family.
	for _, path := range []string{"/api/v1", "/log"} {
		copy := *cookie
		copy.Path = path
		http.SetCookie(w, &copy)
	}
}

func authChanged(w http.ResponseWriter, r *http.Request, kind string) {
	if kind == "cookie" {
		setSessionCookies(w, &http.Cookie{Name: sessionCookie, HttpOnly: true, Secure: requestHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: -1})
	}
	writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]bool{"revoked": true}})
}

func registerMFA(router chi.Router, service *auth.Service, attempt func(http.ResponseWriter, *http.Request) bool) {
	registerNotificationAuth(router, service, attempt)
	router.Post("/api/v1/auth/resend-code", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		var input struct {
			ID string `json:"challenge_id"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		kind, err := service.VerificationKind(r.Context(), input.ID)
		if err != nil {
			authError(w, err)
			return
		}
		if !sameOrigin(r, kind == "cookie") {
			apiError(w, 403, "csrf_failed", "Same-origin verification required")
			return
		}
		credentials, err := service.ResendCode(r.Context(), input.ID)
		if err != nil {
			authError(w, err)
			return
		}
		writeCredentials(w, r, credentials)
	})
	router.Post("/api/v1/auth/verify", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		var input struct {
			ID   string `json:"challenge_id"`
			Code string `json:"code"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		kind, err := service.VerificationKind(r.Context(), input.ID)
		if err != nil {
			authError(w, err)
			return
		}
		if !sameOrigin(r, kind == "cookie") {
			apiError(w, 403, "csrf_failed", "Same-origin verification required")
			return
		}
		credentials, err := service.Verify(r.Context(), input.ID, input.Code)
		if err != nil {
			authError(w, err)
			return
		}
		writeCredentials(w, r, credentials)
	})
	router.Get("/api/v1/settings/auth", func(w http.ResponseWriter, r *http.Request) {
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		state, err := service.AuthState(r.Context(), token, kind)
		if err != nil {
			authError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": state})
	})
	router.Post("/api/v1/settings/password", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			Current  string `json:"current_password"`
			Next     string `json:"new_password"`
			Code     string `json:"code"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := service.RotatePassword(r.Context(), token, kind, input.Current, input.Next, input.Code, input.Revision); err != nil {
			authError(w, err)
			return
		}
		authChanged(w, r, kind)
	})
	router.Post("/api/v1/settings/totp/enrollment", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			Current  string `json:"current_password"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		enrollment, err := service.EnrollTOTP(r.Context(), token, kind, input.Current, input.Revision)
		if err != nil {
			authError(w, err)
			return
		}
		writeJSON(w, 201, map[string]any{"ok": true, "data": enrollment})
	})
	router.Post("/api/v1/settings/totp/confirm", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			ID   string `json:"enrollment_id"`
			Code string `json:"code"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := service.ConfirmTOTP(r.Context(), token, kind, input.ID, input.Code); err != nil {
			authError(w, err)
			return
		}
		authChanged(w, r, kind)
	})
	router.Post("/api/v1/settings/totp/disable", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		var input struct {
			Current  string `json:"current_password"`
			Code     string `json:"code"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := service.DisableTOTP(r.Context(), token, kind, input.Current, input.Code, input.Revision); err != nil {
			authError(w, err)
			return
		}
		authChanged(w, r, kind)
	})
}
