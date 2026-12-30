package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/apitokens"
	"fls-go/internal/auth"
)

// API tokens travel as Authorization: Bearer fls_<64 hex>, which keeps them
// distinguishable from session bearer tokens (bare 64 hex).
const apiTokenPrefix = "fls_"

type apiTokensKey struct{}

func withAPITokens(service *apitokens.Service) func(http.Handler) http.Handler {
	if service == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), apiTokensKey{}, service)))
		})
	}
}

// isAPIToken reports whether a bearer value has the long-lived token shape.
func isAPIToken(value string) bool {
	if !strings.HasPrefix(value, apiTokenPrefix) || len(value) != len(apiTokenPrefix)+64 {
		return false
	}
	for _, character := range value[len(apiTokenPrefix):] {
		if !(character >= '0' && character <= '9' || character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
}

// apiTokenAllowed keeps account and settings administration on real sessions.
func apiTokenAllowed(path string) bool {
	return !strings.HasPrefix(path, "/api/v1/auth/") && !strings.HasPrefix(path, "/api/v1/settings/")
}

func readOnlyMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// resolveAPIToken authenticates a long-lived token and enforces its scope.
func resolveAPIToken(w http.ResponseWriter, r *http.Request, value string) (auth.Session, bool) {
	service, _ := r.Context().Value(apiTokensKey{}).(*apitokens.Service)
	if service == nil {
		apiError(w, 401, "unauthenticated", "Authentication required")
		return auth.Session{}, false
	}
	if !apiTokenAllowed(r.URL.Path) {
		apiError(w, 403, "token_forbidden", "API 令牌不能用于账户或设置管理接口")
		return auth.Session{}, false
	}
	token, err := service.Resolve(r.Context(), strings.TrimPrefix(value, apiTokenPrefix))
	if errors.Is(err, apitokens.ErrDisabled) {
		apiError(w, 401, "unauthenticated", "Authentication required")
		return auth.Session{}, false
	}
	if err != nil {
		apiError(w, 503, "storage_busy", "Authentication storage unavailable")
		return auth.Session{}, false
	}
	if token.Scope == "read" && !readOnlyMethod(r.Method) {
		apiError(w, 403, "token_read_only", "该 API 令牌只读，不能执行写操作")
		return auth.Session{}, false
	}
	return auth.Session{Subject: "admin", Verification: "verified"}, true
}

func registerAPITokens(router chi.Router, service *apitokens.Service, authentication *auth.Service) {
	if service == nil {
		return
	}
	// Token management always requires a live browser/CLI session, never a token.
	session := func(w http.ResponseWriter, r *http.Request) (string, string, auth.Session, bool) {
		token, kind, err := requestCredential(r)
		if err != nil {
			authError(w, auth.ErrUnauthenticated)
			return "", "", auth.Session{}, false
		}
		if kind == "apitoken" {
			apiError(w, 403, "token_forbidden", "API 令牌不能管理 API 令牌")
			return "", "", auth.Session{}, false
		}
		if authentication == nil {
			authError(w, auth.ErrUnauthenticated)
			return "", "", auth.Session{}, false
		}
		current, err := authentication.Authenticate(r.Context(), token, kind)
		if err != nil {
			authError(w, err)
			return "", "", auth.Session{}, false
		}
		return token, kind, current, true
	}
	router.Get("/api/v1/settings/api-tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "不支持查询参数")
			return
		}
		if _, _, _, ok := session(w, r); !ok {
			return
		}
		tokens, err := service.List(r.Context())
		if err != nil {
			apiError(w, 503, "storage_busy", "API 令牌存储不可用")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"items": tokens, "max": apitokens.MaxTokens}})
	})
	router.Post("/api/v1/settings/api-tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "不支持查询参数")
			return
		}
		token, kind, _, ok := session(w, r)
		if !ok {
			return
		}
		var input struct {
			Name     string `json:"name"`
			Scope    string `json:"scope"`
			Current  string `json:"current_password"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return
		}
		if err := authentication.ConfirmPassword(r.Context(), token, kind, input.Current, input.Revision); err != nil {
			authError(w, err)
			return
		}
		issued, err := service.Create(r.Context(), input.Name, input.Scope)
		if errors.Is(err, apitokens.ErrInvalid) {
			apiError(w, 400, "invalid_request", "请输入 1–64 字符的名称，并选择 read 或 write 权限")
			return
		}
		if errors.Is(err, apitokens.ErrCapacity) {
			apiError(w, 409, "token_limit", "API 令牌数量已达上限，请先删除不用的令牌")
			return
		}
		if err != nil {
			apiError(w, 503, "storage_busy", "API 令牌存储不可用")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 201, map[string]any{"ok": true, "data": map[string]any{
			"token": issued.TokenValue, "record": issued.Token,
		}})
	})
	router.Delete("/api/v1/settings/api-tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "不支持查询参数")
			return
		}
		token, kind, _, ok := session(w, r)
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
		id := chi.URLParam(r, "id")
		if !apitokens.ValidID(id) {
			apiError(w, 404, "not_found", "API 令牌不存在")
			return
		}
		if err := authentication.ConfirmPassword(r.Context(), token, kind, input.Current, input.Revision); err != nil {
			authError(w, err)
			return
		}
		if err := service.Revoke(r.Context(), id); err != nil {
			if errors.Is(err, apitokens.ErrNotFound) {
				apiError(w, 404, "not_found", "API 令牌不存在")
				return
			}
			apiError(w, 503, "storage_busy", "API 令牌存储不可用")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]bool{"revoked": true}})
	})
}
