package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/auth"
	"fls-go/internal/runner"
	"fls-go/internal/tasks"
	"fls-go/internal/webhooks"
)

// isWebhookTriggerPath matches exactly POST /api/v1/webhooks/<64 hex>.
func isWebhookTriggerPath(path string) bool {
	const prefix = "/api/v1/webhooks/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	token := path[len(prefix):]
	if len(token) != 64 {
		return false
	}
	for _, character := range token {
		if !(character >= '0' && character <= '9' || character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
}

func registerWebhooks(router chi.Router, service *webhooks.Service, authentication *auth.Service, taskService *tasks.Service, runnerService *runner.Service) {
	if service == nil {
		return
	}
	taskID := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		id := chi.URLParam(r, "id")
		if !isSPAResourceID(id, "task_") {
			apiError(w, 404, "not_found", "未找到该任务")
			return "", false
		}
		return id, true
	}
	router.Get("/api/v1/tasks/{id}/webhook", func(w http.ResponseWriter, r *http.Request) {
		if _, _, _, ok := requireSession(w, r, authentication); !ok {
			return
		}
		id, ok := taskID(w, r)
		if !ok {
			return
		}
		status, err := service.Status(r.Context(), id)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": status})
	})
	confirm := func(w http.ResponseWriter, r *http.Request) (string, string, string, bool) {
		_, token, kind, ok := requireSession(w, r, authentication)
		if !ok {
			return "", "", "", false
		}
		var input struct {
			Current  string `json:"current_password"`
			Revision int64  `json:"revision"`
		}
		if !decodeAuth(w, r, &input) {
			return "", "", "", false
		}
		id, valid := taskID(w, r)
		if !valid {
			return "", "", "", false
		}
		if err := authentication.ConfirmPassword(r.Context(), token, kind, input.Current, input.Revision); err != nil {
			authError(w, err)
			return "", "", "", false
		}
		return id, token, kind, true
	}
	router.Post("/api/v1/tasks/{id}/webhook", func(w http.ResponseWriter, r *http.Request) {
		id, _, _, ok := confirm(w, r)
		if !ok {
			return
		}
		token, err := service.Issue(r.Context(), id)
		if errors.Is(err, webhooks.ErrUnknown) {
			apiError(w, 404, "not_found", "未找到该任务")
			return
		}
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 201, map[string]any{"ok": true, "data": map[string]string{"token": token}})
	})
	router.Delete("/api/v1/tasks/{id}/webhook", func(w http.ResponseWriter, r *http.Request) {
		id, _, _, ok := confirm(w, r)
		if !ok {
			return
		}
		removed, err := service.Revoke(r.Context(), id)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]bool{"revoked": removed}})
	})
	router.Post("/api/v1/webhooks/{token}", func(w http.ResponseWriter, r *http.Request) {
		token := chi.URLParam(r, "token")
		if !webhooks.ValidToken(token) {
			apiError(w, 404, "webhook_unknown", "Webhook 不存在")
			return
		}
		// Bodies are accepted and ignored, but capped: a trigger carries no payload today.
		if r.ContentLength > 4096 {
			apiError(w, 413, "body_too_large", "触发请求体最多 4 KiB")
			return
		}
		if r.ContentLength > 0 {
			body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
			if err != nil || int64(len(body)) > 4096 {
				apiError(w, 413, "body_too_large", "触发请求体最多 4 KiB")
				return
			}
		}
		taskID, err := service.Resolve(r.Context(), token)
		if errors.Is(err, webhooks.ErrUnknown) {
			apiError(w, 404, "webhook_unknown", "Webhook 不存在")
			return
		}
		if errors.Is(err, webhooks.ErrLimited) {
			w.Header().Set("Retry-After", "60")
			apiError(w, 429, "webhook_rate_limited", "该 Webhook 触发过于频繁，请一分钟后重试")
			return
		}
		if err != nil {
			businessError(w, err)
			return
		}
		task, err := taskService.Get(r.Context(), taskID)
		if err != nil {
			// The task vanished between resolve and load; never leak its identity.
			apiError(w, 404, "webhook_unknown", "Webhook 不存在")
			return
		}
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			businessError(w, err)
			return
		}
		submission, err := runnerService.SubmitWebhook(r.Context(), task.ID, task.Revision, hex.EncodeToString(raw))
		if err != nil {
			businessError(w, err)
			return
		}
		if err := service.MarkUsed(r.Context(), taskID); err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "data": map[string]any{"run_id": submission.Run.ID, "status": submission.Run.Status}})
	})
}
