package httpapi

import (
	"encoding/json"
	"net/http"

	"fls-go/internal/envmanage"
	"github.com/go-chi/chi/v5"
)

func registerEnvironment(router chi.Router, service *envmanage.Service) {
	if service == nil {
		return
	}
	registerEnvironmentBatch(router, service)
	router.Get("/api/v1/environment", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		items, err := service.List(r.Context())
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}})
	})
	router.Put("/api/v1/environment/{key}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Value    *string         `json:"value"`
			Revision *int64          `json:"revision"`
			GroupID  json.RawMessage `json:"group_id"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if input.Value == nil || input.Revision == nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "Value and revision are required")
			return
		}
		writeInput := envmanage.Input{Value: *input.Value, Revision: *input.Revision}
		if len(input.GroupID) > 0 {
			var groupID *string
			if err := json.Unmarshal(input.GroupID, &groupID); err != nil {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid group_id")
				return
			}
			writeInput.SetGroup = true
			if groupID != nil {
				writeInput.GroupID = *groupID
			}
		}
		receipt, err := service.Write(r.Context(), request, chi.URLParam(r, "key"), writeInput)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Delete("/api/v1/environment/{key}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision int64 `json:"revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Delete(r.Context(), request, chi.URLParam(r, "key"), input.Revision)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
