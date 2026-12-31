package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
	"fls-go/internal/notify"
)

const sessionCookie = "fls_session"

type sessionKey struct{}
type setupListenerKey struct{}
type trustedProxiesKey struct{}

// Connected sockets lose wildcard bind information; keep the actual listener for setup.
func WithSetupListener(ctx context.Context, address net.Addr) context.Context {
	return context.WithValue(ctx, setupListenerKey{}, address)
}

// withTrustedProxies attaches the explicitly trusted reverse proxy CIDRs so
// scheme decisions can consult the direct TCP peer without trusting any
// forwarded address.
func withTrustedProxies(prefixes []netip.Prefix) func(http.Handler) http.Handler {
	if len(prefixes) == 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), trustedProxiesKey{}, prefixes)))
		})
	}
}

// requestHTTPS reports whether the browser reached the panel over HTTPS,
// either on this connection or through an explicitly trusted reverse proxy
// that sent X-Forwarded-Proto: https on a plain HTTP connection.
func requestHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	prefixes, _ := r.Context().Value(trustedProxiesKey{}).([]netip.Prefix)
	if len(prefixes) == 0 {
		return false
	}
	peer, err := netip.ParseAddr(requestPeer(r))
	if err != nil {
		return false
	}
	peer = peer.Unmap()
	trusted := false
	for _, prefix := range prefixes {
		if prefix.Contains(peer) {
			trusted = true
			break
		}
	}
	if !trusted {
		return false
	}
	values := r.Header.Values("X-Forwarded-Proto")
	return len(values) == 1 && values[0] == "https"
}

func authError(w http.ResponseWriter, err error) {
	status, code, message := 503, "storage_busy", "Authentication storage unavailable"
	var cooldown *auth.CooldownError
	var locked *auth.LoginLockedError
	switch {
	case errors.Is(err, auth.ErrInitialized):
		status, code, message = 409, "already_initialized", "Already initialized"
	case errors.Is(err, auth.ErrSetupRequired):
		status, code, message = 409, "setup_required", "Setup required"
	case errors.Is(err, auth.ErrMigrationRequired):
		status, code, message = 409, "credentials_migration_required", "Migrate account credentials locally before logging in"
	case errors.Is(err, auth.ErrInvalid):
		status, code, message = 400, "invalid_request", "Invalid authentication input"
	case errors.Is(err, auth.ErrUnauthenticated):
		status, code, message = 401, "unauthenticated", "Authentication required"
	case errors.Is(err, auth.ErrExpired):
		status, code, message = 401, "session_expired", "Session expired"
	case errors.As(err, &locked):
		status, code, message = 429, "login_locked", "Too many failed logins; login temporarily locked"
	case errors.Is(err, auth.ErrBusy):
		status, code, message = 429, "rate_limited", "Authentication capacity reached"
	case errors.Is(err, auth.ErrStale):
		status, code, message = 409, "stale_revision", "Authentication settings changed"
	case errors.Is(err, auth.ErrCode):
		status, code, message = 400, "invalid_code", "Invalid or reused verification code"
	case errors.Is(err, auth.ErrChallenge):
		status, code, message = 401, "invalid_challenge", "Verification challenge unavailable"
	case errors.Is(err, auth.ErrChallengeExpired):
		status, code, message = 410, "challenge_expired", "Verification challenge expired"
	case errors.Is(err, auth.ErrChallengeAttempts):
		status, code, message = 429, "verification_attempts_exhausted", "Verification attempts exhausted"
	case errors.Is(err, auth.ErrTOTPEnabled):
		status, code, message = 409, "totp_already_enabled", "TOTP already enabled"
	case errors.Is(err, auth.ErrTOTPDisabled):
		status, code, message = 409, "verification_not_configured", "TOTP not configured"
	case errors.Is(err, auth.ErrNotificationConfig):
		status, code, message = 409, "verification_not_configured", "Notification verification is not configured"
	case errors.Is(err, auth.ErrNotificationEnabled):
		status, code, message = 409, "notification_already_enabled", "Notification verification already enabled"
	case errors.Is(err, auth.ErrDeliveryFailed):
		status, code, message = 502, "notification_failed", "Verification notification was rejected"
	case errors.Is(err, auth.ErrDeliveryUnknown):
		code, message = "notification_unknown", "Verification notification delivery is unknown"
	case errors.Is(err, auth.ErrResendLimit):
		status, code, message = 429, "send_attempts_exhausted", "Verification notification send budget exhausted"
	case errors.As(err, &cooldown):
		status, code, message = 429, "resend_cooldown", "Verification notification cooldown"
	case errors.Is(err, auth.ErrFactor):
		code, message = "maintenance_required", "Verification storage requires maintenance"
	case errors.Is(err, auth.ErrCredentialHash):
		code, message = "maintenance_required", "Credential storage requires maintenance"
	}
	if status == 429 || status == 503 {
		w.Header().Set("Retry-After", "5")
	}
	if cooldown != nil {
		w.Header().Set("Retry-After", strconv.Itoa(cooldown.Seconds))
	}
	if locked != nil {
		w.Header().Set("Retry-After", strconv.Itoa(locked.Seconds))
	}
	apiError(w, status, code, message)
}

func apiError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": map[string]string{"code": code, "message": message}})
}

func decodeAuth(w http.ResponseWriter, r *http.Request, value any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		apiError(w, 400, "invalid_request", "JSON content type required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err = decoder.Decode(value)
	if err == nil {
		var extra any
		err = decoder.Decode(&extra)
		if errors.Is(err, io.EOF) {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apiError(w, 413, "body_too_large", "Authentication body exceeds 16 KiB")
	} else {
		apiError(w, 400, "invalid_request", "Invalid JSON request")
	}
	return false
}

func sameOrigin(r *http.Request, required bool) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return !required
	}
	if len(r.Header.Values("Origin")) != 1 {
		return false
	}
	u, err := url.Parse(origin)
	scheme := "http"
	if requestHTTPS(r) {
		scheme = "https"
	}
	return err == nil && u.Scheme == scheme && strings.EqualFold(u.Host, r.Host) && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

func localSetup(r *http.Request) bool {
	listener, ok := r.Context().Value(setupListenerKey{}).(net.Addr)
	if !ok {
		return false
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	for _, address := range []string{listener.String(), local.String(), r.RemoteAddr} {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return false
		}
	}
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Real-IP"} {
		if len(r.Header.Values(name)) != 0 {
			return false
		}
	}
	// A trusted reverse proxy's forwarded protocol must not make manual local
	// setup reachable through that proxy. Without TLS and without trusted
	// proxies this is unchanged from the previous behavior.
	if r.TLS == nil && requestHTTPS(r) {
		return false
	}
	return true
}

func requestCredential(r *http.Request) (string, string, error) {
	if values, present := r.Header["Authorization"]; present {
		if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") || strings.ContainsAny(values[0][7:], " \t\r\n") {
			return "", "", auth.ErrUnauthenticated
		}
		value := values[0][7:]
		if isAPIToken(value) {
			return value, "apitoken", nil
		}
		return value, "bearer", nil
	}
	var token string
	count := 0
	for _, cookie := range r.Cookies() {
		if cookie.Name == sessionCookie {
			token = cookie.Value
			count++
		}
	}
	if count != 1 {
		return "", "", auth.ErrUnauthenticated
	}
	return token, "cookie", nil
}

func requireSession(w http.ResponseWriter, r *http.Request, service *auth.Service) (auth.Session, string, string, bool) {
	token, kind, err := requestCredential(r)
	if err != nil {
		authError(w, auth.ErrUnauthenticated)
		return auth.Session{}, "", "", false
	}
	if kind == "apitoken" {
		session, ok := resolveAPIToken(w, r, token)
		return session, token, kind, ok
	}
	if service == nil {
		authError(w, auth.ErrUnauthenticated)
		return auth.Session{}, "", "", false
	}
	session, err := service.Authenticate(r.Context(), token, kind)
	if err != nil {
		authError(w, err)
		return auth.Session{}, "", "", false
	}
	if kind == "cookie" && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		csrf := r.Header.Get("X-CSRF-Token")
		if !sameOrigin(r, true) || len(r.Header.Values("X-CSRF-Token")) != 1 || len(csrf) != 64 || subtle.ConstantTimeCompare([]byte(csrf), []byte(session.CSRFToken)) != 1 {
			apiError(w, 403, "csrf_failed", "Same-origin CSRF validation required")
			return auth.Session{}, "", "", false
		}
	}
	return session, token, kind, true
}

func authentication(service *auth.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (!strings.HasPrefix(r.URL.Path, "/api/v1/") && !strings.HasPrefix(r.URL.Path, "/log/")) || r.URL.Path == "/api/v1/health" {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			requestContext := r.Context()
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			r = r.WithContext(ctx)
			switch r.URL.Path {
			case "/api/v1/auth/setup", "/api/v1/auth/login", "/api/v1/auth/verify", "/api/v1/auth/resend-code", "/api/v1/auth/session", "/api/v1/auth/logout":
			default:
				if r.Method == http.MethodPost && isWebhookTriggerPath(r.URL.Path) {
					// Public bearer-token trigger; the handler validates the
					// token shape, the digest lookup and a per-token rate limit.
					break
				}
				session, _, _, ok := requireSession(w, r, service)
				if !ok {
					return
				}
				if longBackupRequest(r) || r.Method == http.MethodPost && (r.URL.Path == "/api/v1/bot-llm/models" || r.URL.Path == "/api/v1/cleanup/run") {
					// Authenticate within five seconds; the handler sets its own deadline.
					cancel()
					r = r.WithContext(requestContext)
				}
				r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, session))
			}
			next.ServeHTTP(w, r)
		})
	}
}

func requestPeer(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		if ip := net.ParseIP(peer); ip != nil {
			return ip.String()
		}
	}
	return "unknown"
}

func registerAuth(router chi.Router, service *auth.Service, events *notify.Service) {
	available := func(w http.ResponseWriter) bool {
		if service == nil {
			authError(w, errors.New("authentication unavailable"))
			return false
		}
		return true
	}
	attempt := func(w http.ResponseWriter, r *http.Request) bool {
		if !available(w) {
			return false
		}
		allowed, retry := service.AllowAttempt(requestPeer(r))
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			apiError(w, 429, "rate_limited", "Too many authentication attempts")
		}
		return allowed
	}
	router.Get("/api/v1/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		if !available(w) {
			return
		}
		status, err := service.Status(r.Context())
		if err != nil {
			authError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": status})
	})
	router.Post("/api/v1/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		var input struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if !sameOrigin(r, true) {
			apiError(w, 403, "csrf_failed", "Same-origin request required")
			return
		}
		if !localSetup(r) {
			apiError(w, 403, "local_setup_required", "To create the account manually, start FLS Go with --local and open the panel on that device")
			return
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		err := service.SetupAccount(r.Context(), input.Username, input.Password)
		if errors.Is(err, auth.ErrInitialized) && localSetup(r) {
			err = service.ReplaceInitialAccount(r.Context(), input.Username, input.Password)
		}
		if err != nil {
			authError(w, err)
			return
		}
		writeJSON(w, 201, map[string]any{"ok": true, "data": map[string]bool{"initialized": true}})
	})
	router.Post("/api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if !attempt(w, r) {
			return
		}
		var input struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Remember bool   `json:"remember"`
			Mode     string `json:"mode"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if input.Mode == "" {
			input.Mode = "cookie"
		}
		if !sameOrigin(r, input.Mode == "cookie") {
			apiError(w, 403, "csrf_failed", "Same-origin login required")
			return
		}
		credentials, err := service.LoginAccountFrom(r.Context(), input.Username, input.Password, input.Remember, input.Mode, requestPeer(r), r.UserAgent(), events)
		if err != nil {
			authError(w, err)
			return
		}
		writeCredentials(w, r, credentials)
	})
	router.Get("/api/v1/auth/session", func(w http.ResponseWriter, r *http.Request) {
		session, _, _, ok := requireSession(w, r, service)
		if ok {
			writeJSON(w, 200, map[string]any{"ok": true, "data": session})
		}
	})
	router.Post("/api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		_, token, kind, ok := requireSession(w, r, service)
		if !ok {
			return
		}
		if err := service.Logout(r.Context(), token, kind); err != nil {
			authError(w, err)
			return
		}
		if kind == "cookie" {
			setSessionCookies(w, &http.Cookie{Name: sessionCookie, HttpOnly: true, Secure: requestHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: -1})
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]bool{"revoked": true}})
	})
	registerMFA(router, service, attempt)
}
