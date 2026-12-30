package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func schedulePreviewRequest(t *testing.T, handler http.Handler, token, query string) *httptest.ResponseRecorder {
	t.Helper()
	return authRequest(t, handler, "GET", "http://example.test/api/v1/schedule/preview"+query, "", map[string]string{"Authorization": "Bearer " + token})
}

func TestSchedulePreviewSuccessAndErrors(t *testing.T) {
	handler, _, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for _, row := range []struct {
		name   string
		query  string
		status int
		code   string
	}{
		{"missing cron", "", 400, "invalid_request"},
		{"invalid cron", "?cron=bad+cron", 400, "invalid_cron"},
		{"too many fields", "?cron=0+0+0+1+1+*+*", 400, "invalid_cron"},
		{"unknown query", "?cron=*+*+*+*+*&page=2", 400, "invalid_request"},
		{"duplicate query", "?cron=*+*+*+*+*&cron=*+*+*+*+*", 400, "invalid_request"},
		{"zero count", "?cron=*+*+*+*+*&count=0", 400, "invalid_request"},
		{"excess count", "?cron=*+*+*+*+*&count=21", 400, "invalid_request"},
		{"non numeric count", "?cron=*+*+*+*+*&count=abc", 400, "invalid_request"},
	} {
		t.Run(row.name, func(t *testing.T) {
			assertAuthCode(t, schedulePreviewRequest(t, handler, token, row.query), row.status, row.code)
		})
	}
	response := schedulePreviewRequest(t, handler, token, "?cron="+strings.ReplaceAll("0 8 * * *", " ", "+")+"&count=3")
	if response.Code != 200 {
		t.Fatalf("preview: %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Data struct {
			Cron                   string `json:"cron"`
			TimezoneOffsetHours    int64  `json:"timezone_offset_hours"`
			PanelTimeOffsetSeconds int64  `json:"panel_time_offset_seconds"`
			Next                   []struct {
				VirtualAt string `json:"virtual_at"`
				RealAt    string `json:"real_at"`
			} `json:"next"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Cron != "0 8 * * *" || len(body.Data.Next) != 3 || body.Data.TimezoneOffsetHours != 8 {
		t.Fatalf("unexpected preview: %+v", body.Data)
	}
	var previous time.Time
	for _, run := range body.Data.Next {
		virtual, err := time.Parse(time.RFC3339Nano, run.VirtualAt)
		if err != nil {
			t.Fatal(err)
		}
		real, err := time.Parse(time.RFC3339Nano, run.RealAt)
		if err != nil {
			t.Fatal(err)
		}
		if real.Sub(virtual) != -time.Duration(body.Data.PanelTimeOffsetSeconds)*time.Second {
			t.Fatalf("panel offset mismatch: %v %v", virtual, real)
		}
		if !previous.IsZero() && !virtual.After(previous) {
			t.Fatal("matches must be strictly increasing")
		}
		previous = virtual
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("preview must not be cached")
	}
}

func TestSchedulePreviewHonoursPanelOffset(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	if _, err := db.DB.Exec("UPDATE settings SET value_json=json_set(value_json,'$.timezone_offset_hours',0,'$.panel_time_offset_seconds',3600), revision=revision+1 WHERE singleton=1"); err != nil {
		t.Fatal(err)
	}
	response := schedulePreviewRequest(t, handler, token, "?cron="+strings.ReplaceAll("0 8 * * *", " ", "+")+"&count=1")
	if response.Code != 200 {
		t.Fatalf("preview: %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Data struct {
			TimezoneOffsetHours    int64 `json:"timezone_offset_hours"`
			PanelTimeOffsetSeconds int64 `json:"panel_time_offset_seconds"`
			Next                   []struct {
				VirtualAt string `json:"virtual_at"`
				RealAt    string `json:"real_at"`
			} `json:"next"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.TimezoneOffsetHours != 0 || body.Data.PanelTimeOffsetSeconds != 3600 || len(body.Data.Next) != 1 {
		t.Fatalf("offset not applied: %+v", body.Data)
	}
	virtual, _ := time.Parse(time.RFC3339Nano, body.Data.Next[0].VirtualAt)
	real, _ := time.Parse(time.RFC3339Nano, body.Data.Next[0].RealAt)
	if real.Sub(virtual) != -time.Hour {
		t.Fatalf("panel offset not reflected in real time: %v %v", virtual, real)
	}
}
