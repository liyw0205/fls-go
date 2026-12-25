package httpapi

import (
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/proxies"
	"github.com/go-chi/chi/v5"
)

func registerProxies(router chi.Router, service *proxies.Service, queue *jobs.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/proxies", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r, "q")
		if !ok {
			return
		}
		service.EnsureBuiltinSeeds(r.Context())
		result, err := service.List(r.Context(), page, size, r.URL.Query().Get("q"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/proxies/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		result, err := service.Get(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	write := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			if r.URL.RawQuery != "" {
				apiError(w, 400, "invalid_request", "Query parameters are not supported")
				return
			}
			var receipt operations.Receipt
			var err error
			id := chi.URLParam(r, "id")
			switch action {
			case "create":
				var input proxies.Input
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Write(r.Context(), request, "", 0, input)
			case "update":
				var input struct {
					proxies.Input
					Revision int64 `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Write(r.Context(), request, id, input.Revision, input.Input)
			case "delete":
				var input struct {
					Revision int64 `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Delete(r.Context(), request, id, input.Revision)
			}
			if err != nil {
				businessError(w, err)
				return
			}
			status := 200
			if action == "create" {
				status = 201
			}
			writeJSON(w, status, map[string]any{"ok": true, "data": receipt})
		}
	}
	router.Post("/api/v1/proxies", write("create"))
	router.Put("/api/v1/proxies/{id}", write("update"))
	router.Delete("/api/v1/proxies/{id}", write("delete"))
	if queue == nil {
		return
	}
	router.Get("/api/v1/proxy-checks", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r)
		if !ok {
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		result, err := service.ListChecks(r.Context(), queue, session.Subject, page, size)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/proxy-checks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		result, err := service.GetCheck(r.Context(), queue, session.Subject, chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	check := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			if r.URL.RawQuery != "" {
				apiError(w, 400, "invalid_request", "Query parameters are not supported")
				return
			}
			var result jobs.Submission
			var err error
			switch action {
			case "saved":
				var input proxies.CheckInput
				if !decodeBusiness(w, r, &input) {
					return
				}
				result, err = service.SubmitCheck(r.Context(), request, queue, chi.URLParam(r, "id"), input)
			case "draft":
				var input proxies.DraftInput
				if !decodeBusiness(w, r, &input) {
					return
				}
				result, err = service.SubmitDraft(r.Context(), request, queue, input)
			case "retry":
				var input struct {
					Version  string `json:"expected_version"`
					Revision int64  `json:"proxy_revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				result, err = service.RetryCheck(r.Context(), request, queue, chi.URLParam(r, "id"), input.Version, input.Revision)
			}
			if err != nil {
				businessError(w, err)
				return
			}
			writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
		}
	}
	router.Post("/api/v1/proxies/{id}/checks", check("saved"))
	router.Post("/api/v1/proxy-checks", check("draft"))
	router.Post("/api/v1/proxy-checks/{id}/retry", check("retry"))
}
