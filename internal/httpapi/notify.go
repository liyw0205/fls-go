package httpapi

import (
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"github.com/go-chi/chi/v5"
)

func registerNotify(router chi.Router, service *notify.Service, queue *jobs.Service) {
	if service == nil {
		return
	}
	noQuery := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.RawQuery != "" {
			apiError(w, 400, "invalid_request", "不支持查询参数")
			return false
		}
		return true
	}
	respond := func(w http.ResponseWriter, data any, err error) {
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": data})
	}
	router.Get("/api/v1/notifications/schema", func(w http.ResponseWriter, r *http.Request) {
		if noQuery(w, r) {
			respond(w, notify.Schema(), nil)
		}
	})
	router.Post("/api/v1/notifications/page-open", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok || !noQuery(w, r) {
			return
		}
		var input struct {
			Page string `json:"page"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.PageOpen(r.Context(), request, input.Page, requestPeer(r), r.UserAgent())
		respond(w, receipt, err)
	})
	router.Get("/api/v1/notifications/defaults", func(w http.ResponseWriter, r *http.Request) {
		if !noQuery(w, r) {
			return
		}
		result, err := service.Defaults(r.Context())
		respond(w, result, err)
	})
	router.Put("/api/v1/notifications/defaults", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok || !noQuery(w, r) {
			return
		}
		var input struct {
			Revision  int64            `json:"revision"`
			IDs       []string         `json:"ids"`
			Revisions map[string]int64 `json:"revisions"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.SetDefaults(r.Context(), request, input.Revision, input.IDs, input.Revisions)
		respond(w, receipt, err)
	})
	router.Get("/api/v1/notifications", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r, "q")
		if !ok {
			return
		}
		result, err := service.List(r.Context(), page, size, r.URL.Query().Get("q"))
		respond(w, result, err)
	})
	router.Get("/api/v1/notifications/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !noQuery(w, r) {
			return
		}
		result, err := service.Get(r.Context(), chi.URLParam(r, "id"))
		respond(w, result, err)
	})
	router.Get("/api/v1/notifications/{id}/validate", func(w http.ResponseWriter, r *http.Request) {
		if !noQuery(w, r) {
			return
		}
		result, err := service.ValidateChannel(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, result, nil)
	})
	write := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok || !noQuery(w, r) {
				return
			}
			var receipt operations.Receipt
			var err error
			if action == "delete" {
				var input struct {
					Revision int64 `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Delete(r.Context(), request, chi.URLParam(r, "id"), input.Revision)
			} else {
				var input struct {
					notify.Input
					Revision int64 `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				id := chi.URLParam(r, "id")
				if action == "create" {
					id = ""
					if input.Revision != 0 {
						businessError(w, notify.ErrConfig)
						return
					}
				}
				receipt, err = service.Write(r.Context(), request, id, input.Revision, input.Input)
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
	router.Post("/api/v1/notifications", write("create"))
	router.Put("/api/v1/notifications/{id}", write("update"))
	router.Delete("/api/v1/notifications/{id}", write("delete"))
	if queue == nil {
		return
	}
	router.Get("/api/v1/notification-deliveries", func(w http.ResponseWriter, r *http.Request) {
		page, size, ok := queryPage(w, r)
		if !ok {
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		result, err := service.ListDeliveries(r.Context(), queue, session.Subject, page, size)
		respond(w, result, err)
	})
	router.Get("/api/v1/notification-deliveries/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !noQuery(w, r) {
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		result, err := service.GetDelivery(r.Context(), queue, session.Subject, chi.URLParam(r, "id"))
		respond(w, result, err)
	})
	submit := func(retry bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok || !noQuery(w, r) {
				return
			}
			var result jobs.Submission
			var err error
			if retry {
				var input struct {
					Version  string `json:"expected_version"`
					Revision int64  `json:"channel_revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				result, err = service.Retry(r.Context(), request, queue, chi.URLParam(r, "id"), input.Version, input.Revision)
			} else {
				var input struct {
					Revision int64 `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				result, err = service.Test(r.Context(), request, queue, chi.URLParam(r, "id"), input.Revision)
			}
			if err != nil {
				businessError(w, err)
				return
			}
			writeJSON(w, 202, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
		}
	}
	router.Post("/api/v1/notifications/{id}/test", submit(false))
	router.Post("/api/v1/notification-deliveries/{id}/retry", submit(true))
}
