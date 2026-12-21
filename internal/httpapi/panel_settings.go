package httpapi

import (
	"encoding/json"
	"net/http"

	"fls-go/internal/panelsettings"
	"github.com/go-chi/chi/v5"
)

func registerPanelSettings(router chi.Router, service *panelsettings.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/settings/panel", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		settings, err := service.List(r.Context())
		if err != nil {
			operationError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
	})
	router.Put("/api/v1/settings/panel", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision               *int64          `json:"revision"`
			TimezoneOffsetHours    *int64          `json:"timezone_offset_hours"`
			PanelTimeOffsetSeconds *int64          `json:"panel_time_offset_seconds"`
			TaskTimeoutSeconds     *int64          `json:"task_timeout_seconds"`
			RandomDelaySeconds     *int64          `json:"random_delay_seconds"`
			MaxActiveRuns          *int            `json:"max_active_runs"`
			MaxQueuedRuns          *int            `json:"max_queued_runs"`
			EnabledTypes           json.RawMessage `json:"enabled_types"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if input.Revision == nil || input.TimezoneOffsetHours == nil || input.PanelTimeOffsetSeconds == nil ||
			input.TaskTimeoutSeconds == nil || input.RandomDelaySeconds == nil || input.MaxActiveRuns == nil || input.MaxQueuedRuns == nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "All panel settings and revision are required")
			return
		}
		var enabledTypes map[string]bool
		if input.EnabledTypes != nil {
			var err error
			enabledTypes, err = panelsettings.ParseEnabledTypes(input.EnabledTypes)
			if err != nil {
				apiError(w, http.StatusBadRequest, "invalid_request", "A complete boolean script type policy is required")
				return
			}
		}
		receipt, err := service.Write(r.Context(), request, panelsettings.Input{
			Revision: *input.Revision, TimezoneOffsetHours: *input.TimezoneOffsetHours,
			PanelTimeOffsetSeconds: *input.PanelTimeOffsetSeconds, TaskTimeoutSeconds: *input.TaskTimeoutSeconds,
			RandomDelaySeconds: *input.RandomDelaySeconds, MaxActiveRuns: *input.MaxActiveRuns, MaxQueuedRuns: *input.MaxQueuedRuns,
			EnabledTypes: enabledTypes,
		})
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
}
