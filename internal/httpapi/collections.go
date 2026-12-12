package httpapi

import (
	"net/http"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
	"github.com/go-chi/chi/v5"
)

func registerCollections(router chi.Router, service *tasks.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/collections", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		page, size, ok := queryPage(w, r, "q")
		if !ok {
			return
		}
		data, err := service.ListCollections(r.Context(), page, size, r.URL.Query().Get("q"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
	})
	router.Get("/api/v1/collections/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		data, err := service.GetCollection(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
	})
	write := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" || r.URL.ForceQuery {
				apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
				return
			}
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			id := chi.URLParam(r, "id")
			var receipt operations.Receipt
			var err error
			switch action {
			case "create":
				var input struct {
					tasks.CollectionInput
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.CreateCollection(r.Context(), request, input.CollectionInput)
			case "update":
				var input struct {
					tasks.CollectionInput
					Revision     int64  `json:"revision"`
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.UpdateCollection(r.Context(), request, id, input.Revision, input.CollectionInput)
			case "delete":
				var input struct {
					Revision     int64  `json:"revision"`
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.DeleteCollection(r.Context(), request, id, input.Revision)
			case "add", "remove":
				var input struct {
					tasks.CollectionMembers
					Revision     int64  `json:"revision"`
					Confirmation string `json:"confirmation_token"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				request.Confirmation = input.Confirmation
				receipt, err = service.ChangeCollectionMembers(r.Context(), request, id, input.Revision, input.CollectionMembers, action == "add")
			}
			if err != nil {
				businessError(w, err)
				return
			}
			status := http.StatusOK
			if action == "create" {
				status = http.StatusCreated
			}
			writeJSON(w, status, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
		}
	}
	router.Post("/api/v1/collections", write("create"))
	router.Put("/api/v1/collections/{id}", write("update"))
	router.Delete("/api/v1/collections/{id}", write("delete"))
	router.Post("/api/v1/collections/{id}/members", write("add"))
	router.Delete("/api/v1/collections/{id}/members", write("remove"))
}
