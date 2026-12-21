package httpapi

import (
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"fls-go/internal/auth"
	"fls-go/internal/files"
	"fls-go/internal/runner"
	"github.com/go-chi/chi/v5"
)

func registerRuns(router chi.Router, service *runner.Service) {
	if service == nil {
		return
	}
	registerRunHistory(router, service)
	// Legacy-compatible read-only log tail: GET /log/<task_id> returns the
	// bounded tail of the most recent principal-owned Run for that task.
	router.Get("/log/{task_id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		lines, ok := tailLogLines(w, r)
		if !ok {
			return
		}
		run, log, err := service.TailTaskLog(r.Context(), session.Subject, chi.URLParam(r, "task_id"), lines)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"run": run, "log": log}})
	})
	router.Get("/api/v1/runs/{id}/operation", func(w http.ResponseWriter, r *http.Request) {
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		receipt, err := service.GetOperation(r.Context(), session.Subject, chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": receipt})
	})
	registerScriptDebug(router, service)
	router.Post("/api/v1/tasks/{id}/runs", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct {
			Revision int64 `json:"revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		result, err := service.Submit(r.Context(), request, chi.URLParam(r, "id"), input.Revision)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
	})
	router.Get("/api/v1/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		run, err := service.Get(r.Context(), session.Subject, chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": run})
	})
	router.Post("/api/v1/runs/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct{}
		if !decodeBusiness(w, r, &input) {
			return
		}
		result, err := service.Stop(r.Context(), request, chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
	})
	router.Get("/api/v1/logs/{id}/download", func(w http.ResponseWriter, r *http.Request) {
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		id := chi.URLParam(r, "id")
		file, err := service.OpenLog(r.Context(), session.Subject, id)
		if err != nil {
			businessError(w, err)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			businessError(w, runner.ErrLog)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": id + ".log"}))
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, id+".log", info.ModTime(), file)
	})
}

func registerScriptDebug(router chi.Router, service *runner.Service) {
	router.Post("/api/v1/scripts/debug-runs", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct {
			Path string `json:"path"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if !files.ValidPath(input.Path) {
			apiError(w, 400, "invalid_request", "Invalid script path")
			return
		}
		submission, err := service.SubmitDebug(r.Context(), request, input.Path)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
	router.Get("/api/v1/scripts/debug-runs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		lines, ok := tailLogLines(w, r)
		if !ok {
			return
		}
		run, log, err := service.TailDebugLog(r.Context(), session.Subject, chi.URLParam(r, "id"), lines)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"run": run, "log": log}})
	})
	router.Post("/api/v1/scripts/debug-runs/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct{}
		if !decodeBusiness(w, r, &input) {
			return
		}
		submission, err := service.StopDebug(r.Context(), request, chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
}

// tailLogLines parses the optional bounded `lines` query parameter shared by
// the legacy-compatible task log tail and the script-debug log tail.
func tailLogLines(w http.ResponseWriter, r *http.Request) (int, bool) {
	lines := 400
	values, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil || r.URL.ForceQuery && r.URL.RawQuery == "" {
		apiError(w, 400, "invalid_request", "Invalid log tail query")
		return 0, false
	}
	if r.URL.RawQuery != "" {
		if len(values) != 1 || len(values["lines"]) != 1 {
			apiError(w, 400, "invalid_request", "Invalid log tail query")
			return 0, false
		}
		parsed, err := strconv.Atoi(values.Get("lines"))
		if err != nil || parsed < 1 || parsed > 1200 {
			apiError(w, 400, "invalid_request", "Invalid log tail size")
			return 0, false
		}
		lines = parsed
	}
	return lines, true
}
