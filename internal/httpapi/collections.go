package httpapi

import (
	"net/http"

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
}
