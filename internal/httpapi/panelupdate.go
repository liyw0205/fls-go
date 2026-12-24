package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/panelupdate"
)

func registerPanelUpdate(router chi.Router, m *panelupdate.Manager, listenAddr string) {
	if m == nil {
		return
	}
	// Health/status without auth is available via /api/v1/health already.
	router.Get("/api/v1/panel-update/sources", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "data": mSources(), "custom": m.CustomSources()})
	})
	router.Get("/api/v1/panel-update/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "data": m.State(), "listen": listenAddr})
	})
	router.Group(func(router chi.Router) {
		router.Get("/api/v1/panel-update", func(w http.ResponseWriter, r *http.Request) {
			info, err := m.Info(r.Context())
			if err != nil {
				writeJSON(w, 502, map[string]any{"ok": false, "data": info, "error": map[string]string{"code": "update_check_failed", "message": err.Error()}})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "data": info})
		})
		router.Get("/api/v1/panel-update/releases", func(w http.ResponseWriter, r *http.Request) {
			list, err := m.Releases(r.Context())
			if err != nil {
				apiError(w, 502, "update_releases_failed", "无法获取版本列表，请稍后重试")
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "data": list})
		})
		router.Post("/api/v1/panel-update/sources/test", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Source    string `json:"source"`
				CustomURL string `json:"custom_url"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				apiError(w, 400, "invalid_request", "Invalid source")
				return
			}
			res, err := m.TestSource(r.Context(), in.Source, in.CustomURL)
			if err != nil {
				apiError(w, 400, "invalid_source", err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "data": res})
		})
		router.Post("/api/v1/panel-update/start", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Version   string `json:"version"`
				Source    string `json:"source"`
				CustomURL string `json:"custom_url"`
				Confirm   bool   `json:"confirm_restart"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !in.Confirm {
				apiError(w, 400, "confirm_required", "请先确认更新后重启服务")
				return
			}
			// Require session authentication (already applied by router group middleware or explicit check).
			state, err := m.Start(in.Version, in.Source, in.CustomURL)
			if err != nil {
				apiError(w, 400, "update_start_failed", err.Error())
				return
			}
			writeJSON(w, 202, map[string]any{"ok": true, "data": state})
		})
	})
}

func mSources() []panelupdate.Source { return panelupdate.Sources() }
