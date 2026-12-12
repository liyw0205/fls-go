package httpapi

import (
	"encoding/json"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestReadPanelTimeSettingsAuthenticationAndFields(t *testing.T) {
	handler, database, _ := taskRouterTest(t, nil)
	path := "http://example.test/api/v1/settings/time"
	assertAuthCode(t, authRequest(t, handler, http.MethodGet, path, "", nil), 401, "unauthenticated")
	if _, err := database.DB.Exec("UPDATE settings SET revision=9, value_json=?", `{"timezone_offset_hours":-5,"panel_time_offset_seconds":1234,"bot_token":"synthetic-secret"}`); err != nil {
		t.Fatal(err)
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, http.MethodGet, path, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || len(envelope) != 2 || envelope["ok"] == nil || envelope["data"] == nil {
		t.Fatal("unexpected time settings response envelope", err, response.Body.String())
	}
	var body struct {
		OK   bool                       `json:"ok"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || !body.OK {
		t.Fatal("invalid time settings response", err, response.Body.String())
	}
	wantFields := []string{"panel_time_offset_seconds", "revision", "timezone_offset_hours"}
	var fields []string
	for name := range body.Data {
		fields = append(fields, name)
	}
	sort.Strings(fields)
	if !reflect.DeepEqual(fields, wantFields) {
		t.Fatalf("unexpected response fields %v", fields)
	}
	var revision, hours, seconds int64
	if err := json.Unmarshal(body.Data["revision"], &revision); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body.Data["timezone_offset_hours"], &hours); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body.Data["panel_time_offset_seconds"], &seconds); err != nil {
		t.Fatal(err)
	}
	if revision != 9 || hours != -5 || seconds != 1234 || response.Body.String() == "" || strings.Contains(response.Body.String(), "synthetic-secret") {
		t.Fatal("time settings response leaked or changed values", response.Body.String())
	}
}

func TestReadPanelTimeSettingsRejectsCorruptPersistedValues(t *testing.T) {
	handler, database, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for _, raw := range []string{
		`{"timezone_offset_hours":null}`,
		`{"timezone_offset_hours":24}`,
		`{"timezone_offset_hours":-24}`,
		`{"timezone_offset_hours":"8"}`,
		`{"timezone_offset_hours":8.0}`,
		`{"panel_time_offset_seconds":1.5}`,
		`{"panel_time_offset_seconds":1e0}`,
		`{"panel_time_offset_seconds":null}`,
		`{"panel_time_offset_seconds":9223372037}`,
		`{"panel_time_offset_seconds":-9223372037}`,
		`{"timezone_offset_hours":8,"timezone_offset_hours":0}`,
		`{"panel_time_offset_seconds":0,"panel_time_offset_seconds":1}`,
	} {
		if _, err := database.DB.Exec("UPDATE settings SET value_json=?", raw); err != nil {
			t.Fatal(err)
		}
		response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/settings/time", "", map[string]string{"Authorization": "Bearer " + token})
		assertAuthCode(t, response, 503, "maintenance_required")
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body["data"] != nil || response.Header().Get("Retry-After") != "5" {
			t.Fatal("corrupt settings response exposes partial data or lacks retry header", err, response.Body.String())
		}
	}
}

func TestReadPanelTimeSettingsIsReadOnlyWithCookieAndBearer(t *testing.T) {
	handler, database, _ := taskRouterTest(t, nil)
	path := "http://example.test/api/v1/settings/time"
	var beforeRevision int64
	var beforeJSON string
	if err := database.DB.QueryRow("SELECT revision, value_json FROM settings WHERE singleton=1").Scan(&beforeRevision, &beforeJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("CREATE TRIGGER reject_time_settings_update BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT,'read-only check'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("CREATE TRIGGER reject_time_settings_delete BEFORE DELETE ON settings BEGIN SELECT RAISE(ABORT,'read-only check'); END"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"cookie", "bearer"} {
		t.Run(mode, func(t *testing.T) {
			cookie, token, session := apiLoginTest(t, handler, mode)
			headers := map[string]string{"Origin": ""}
			if mode == "cookie" {
				headers["Cookie"] = cookie.String()
			} else {
				headers["Authorization"] = "Bearer " + token
			}
			response := authRequest(t, handler, http.MethodGet, path, "", headers)
			assertAuthCode(t, response, 200, "")
			var body struct {
				OK   bool `json:"ok"`
				Data struct {
					Revision int64 `json:"revision"`
					Hours    int64 `json:"timezone_offset_hours"`
					Seconds  int64 `json:"panel_time_offset_seconds"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || !body.OK || body.Data.Revision != beforeRevision || body.Data.Hours != 8 || body.Data.Seconds != 0 {
				t.Fatal("time settings default response drift", err, response.Body.String())
			}
			if response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("Content-Security-Policy") == "" {
				t.Fatal("time settings bypassed router security headers", response.Header())
			}
			if mode == "cookie" {
				assertAuthCode(t, authRequest(t, handler, http.MethodPut, path, `{}`, headers), 403, "csrf_failed")
				headers["Origin"] = "http://example.test"
				headers["X-CSRF-Token"] = session.CSRFToken
			}
			for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				assertAuthCode(t, authRequest(t, handler, method, path, `{"timezone_offset_hours":0}`, headers), 405, "method_not_allowed")
			}
		})
	}
	var afterRevision int64
	var afterJSON string
	if err := database.DB.QueryRow("SELECT revision, value_json FROM settings WHERE singleton=1").Scan(&afterRevision, &afterJSON); err != nil || afterRevision != beforeRevision || afterJSON != beforeJSON {
		t.Fatal("time settings requests mutated persisted settings", afterRevision, afterJSON, err)
	}
	var operations, jobs, events int
	if err := database.DB.QueryRow("SELECT (SELECT count(*) FROM operations), (SELECT count(*) FROM jobs), (SELECT count(*) FROM operation_events)").Scan(&operations, &jobs, &events); err != nil || operations != 0 || jobs != 0 || events != 0 {
		t.Fatal("time settings requests created work or receipts", operations, jobs, events, err)
	}
}

func TestReadPanelTimeSettingsRejectsQueryParameters(t *testing.T) {
	handler, _, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for _, query := range []string{"page=1", "timezone_offset_hours=0", "revision=1&revision=2", "unknown", "bad=%zz", "a=1;b=2"} {
		t.Run(query, func(t *testing.T) {
			path := "http://example.test/api/v1/settings/time?" + query
			assertAuthCode(t, authRequest(t, handler, http.MethodGet, path, "", nil), 401, "unauthenticated")
			response := authRequest(t, handler, http.MethodGet, path, "", map[string]string{"Authorization": "Bearer " + token})
			assertAuthCode(t, response, 400, "invalid_request")
		})
	}
}
