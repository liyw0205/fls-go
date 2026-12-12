package httpapi

import (
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/runner"
	"fls-go/internal/scheduler"
	"github.com/go-chi/chi/v5"
)

type dashboardData struct {
	runner.Dashboard
	Scheduler scheduler.Snapshot `json:"scheduler"`
}

func registerDashboard(router chi.Router, service *runner.Service, runtime *scheduler.Runtime) {
	if service == nil || runtime == nil {
		return
	}
	router.Get("/api/v1/dashboard", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		data, err := service.ReadDashboard(r.Context(), session.Subject)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": dashboardData{Dashboard: data, Scheduler: runtime.Snapshot()}})
	})
}
