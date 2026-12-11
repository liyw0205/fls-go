package httpapi

import (
	"net/http"

	"fls-go/internal/scheduler"
	"github.com/go-chi/chi/v5"
)

func registerScheduler(router chi.Router, service *scheduler.Runtime) {
	if service == nil {
		return
	}
	router.Get("/api/v1/scheduler", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": service.Snapshot()})
	})
}
