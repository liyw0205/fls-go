package httpapi

import (
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/runner"
	"github.com/go-chi/chi/v5"
)

func runHistoryQuery(w http.ResponseWriter, r *http.Request, export bool) (runner.Query, int, int, bool) {
	page, size, ok := queryPage(w, r, "q", "task_id", "status", "source", "slot_released")
	if !ok {
		return runner.Query{}, 0, 0, false
	}
	values := r.URL.Query()
	if export && (values.Has("page") || values.Has("page_size")) {
		apiError(w, 400, "invalid_request", "CSV export does not accept pagination")
		return runner.Query{}, 0, 0, false
	}
	query := runner.Query{Text: values.Get("q"), TaskID: values.Get("task_id"), Status: values.Get("status"), Source: values.Get("source")}
	if values.Has("slot_released") {
		value := values.Get("slot_released")
		if value != "true" && value != "false" {
			apiError(w, 400, "invalid_request", "Invalid slot release filter")
			return runner.Query{}, 0, 0, false
		}
		flag := value == "true"
		query.SlotReleased = &flag
	}
	return query, page, size, true
}

func registerRunHistory(router chi.Router, service *runner.Service) {
	router.Get("/api/v1/runs", func(w http.ResponseWriter, r *http.Request) {
		query, page, size, ok := runHistoryQuery(w, r, false)
		if !ok {
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		result, err := service.List(r.Context(), session.Subject, query, page, size)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/runs/export", func(w http.ResponseWriter, r *http.Request) {
		query, _, _, ok := runHistoryQuery(w, r, true)
		if !ok {
			return
		}
		session := r.Context().Value(sessionKey{}).(auth.Session)
		export, err := service.OpenExport(r.Context(), session.Subject, query)
		if err != nil {
			businessError(w, err)
			return
		}
		defer export.Close()
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="fls-go-runs.csv"`)
		w.Header().Set("Cache-Control", "no-store")
		if err := export.WriteCSV(w); err != nil {
			// A streamed failure must not look like a successful shorter export.
			panic(http.ErrAbortHandler)
		}
	})
}
