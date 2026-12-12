package httpapi

import (
	"mime"
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/runner"
	"github.com/go-chi/chi/v5"
)

func registerRuns(router chi.Router, service *runner.Service) {
	if service == nil {
		return
	}
	registerRunHistory(router, service)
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
