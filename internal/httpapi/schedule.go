package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/scheduler"
	"fls-go/internal/tasks"
)

type schedulePreview struct {
	Cron                   string    `json:"cron"`
	TimezoneOffsetHours    int64     `json:"timezone_offset_hours"`
	PanelTimeOffsetSeconds int64     `json:"panel_time_offset_seconds"`
	Next                   []nextRun `json:"next"`
}

type nextRun struct {
	VirtualAt string `json:"virtual_at"`
	RealAt    string `json:"real_at"`
}

// registerSchedulePreview exposes the same cron rules the dispatcher applies so
// task forms can validate a draft expression before saving. It never mutates
// the scheduler plan and never executes a task.
func registerSchedulePreview(router chi.Router, service *tasks.Service) {
	router.Get("/api/v1/schedule/preview", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		for name, values := range query {
			if name != "cron" && name != "count" || len(values) != 1 {
				apiError(w, 400, "invalid_request", "不支持该查询参数")
				return
			}
		}
		if !query.Has("cron") {
			apiError(w, 400, "invalid_request", "需要提供 cron 参数")
			return
		}
		expression := query.Get("cron")
		if len(expression) > 300 {
			apiError(w, 400, "invalid_cron", "定时规则不能超过 300 字节")
			return
		}
		count := 5
		if query.Has("count") {
			parsed, err := strconv.Atoi(query.Get("count"))
			if err != nil || parsed < 1 || parsed > 20 {
				apiError(w, 400, "invalid_request", "count 需为 1..20")
				return
			}
			count = parsed
		}
		settings, err := service.ReadTimeSettings(r.Context())
		if err != nil {
			operationError(w, err)
			return
		}
		location := time.FixedZone("UTC"+signedHours(settings.TimezoneOffsetHours), int(settings.TimezoneOffsetHours)*3600)
		offset := time.Duration(settings.PanelTimeOffsetSeconds) * time.Second
		now := time.Now().In(location).Add(offset)
		matches, err := scheduler.Preview(expression, now, location, count)
		if err != nil {
			apiError(w, 400, "invalid_cron", err.Error())
			return
		}
		preview := schedulePreview{
			Cron:                   expression,
			TimezoneOffsetHours:    settings.TimezoneOffsetHours,
			PanelTimeOffsetSeconds: settings.PanelTimeOffsetSeconds,
			Next:                   make([]nextRun, 0, len(matches)),
		}
		for _, match := range matches {
			preview.Next = append(preview.Next, nextRun{
				VirtualAt: match.Format(time.RFC3339Nano),
				RealAt:    match.Add(-offset).Format(time.RFC3339Nano),
			})
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"ok": true, "data": preview})
	})
}

// signedHours formats a UTC offset the way time.FixedZone expects.
func signedHours(hours int64) string {
	if hours < 0 {
		return "-" + strconv.FormatInt(-hours, 10)
	}
	return "+" + strconv.FormatInt(hours, 10)
}
