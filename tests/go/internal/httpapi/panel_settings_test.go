package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/store"
)

type panelSettingsCapacity struct {
	calls     int
	maxActive int
	maxQueued int
}

func (c *panelSettingsCapacity) SetCapacity(maxActive, maxQueued int) error {
	c.calls++
	c.maxActive, c.maxQueued = maxActive, maxQueued
	return nil
}

type panelSettingsReload struct{ calls int }

func (r *panelSettingsReload) RequestReload() { r.calls++ }

func TestPanelSettingsWritePersistsWithCASAndReappliesLatestRuntimeValues(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	account, err := auth.New(context.Background(), db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	capacity, reload := &panelSettingsCapacity{}, &panelSettingsReload{}
	service := panelsettings.New(db, receipts, capacity, reload)
	if err := service.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler := NewRouter("panel-settings-test", time.Now(), account, receipts, Services{PanelSettings: service})
	_, token, _ := apiLoginTest(t, handler, "bearer")

	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/settings/panel", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, http.StatusOK, "")
	var current struct {
		Data panelsettings.Settings `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &current); err != nil || current.Data.Revision != 1 || current.Data.TimezoneOffsetHours != 8 || current.Data.TaskTimeoutSeconds != 1800 || current.Data.MaxActiveRuns != 4 || current.Data.MaxQueuedRuns != 100 || current.Data.EnabledTypes["py"] != true || current.Data.EnabledTypes["ps1"] != false {
		t.Fatalf("unexpected defaults: %s (%v)", response.Body.String(), err)
	}

	body := `{"revision":1,"timezone_offset_hours":-5,"panel_time_offset_seconds":90,"task_timeout_seconds":0,"random_delay_seconds":15,"max_active_runs":2,"max_queued_runs":8,"enabled_types":{"py":true,"sh":true,"js":true,"ts":true,"ps1":true,"bat":true,"php":true,"rb":true,"pl":true,"lua":true,"jar":true}}`
	headers := writeHeaders(token, 971)
	if runtime.GOOS != "windows" {
		response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", body, writeHeaders(token, 970))
		assertAuthCode(t, response, 422, "runtime_unsupported")
		body = strings.Replace(body, `"ps1":true,"bat":true`, `"ps1":false,"bat":false`, 1)
	}
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", body, headers)
	assertAuthCode(t, response, http.StatusOK, "")
	first := response.Body.String()
	var envelope struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.Kind != "settings.panel.update" || envelope.Data.State != "succeeded" {
		t.Fatalf("invalid update receipt: %s (%v)", first, err)
	}
	if capacity.calls != 2 || capacity.maxActive != 2 || capacity.maxQueued != 8 || reload.calls != 1 {
		t.Fatalf("settings were not applied once: capacity=%#v reloads=%d", capacity, reload.calls)
	}

	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", body, headers)
	assertAuthCode(t, response, http.StatusOK, "")
	if response.Body.String() != first || capacity.calls != 3 || reload.calls != 2 || capacity.maxActive != 2 || capacity.maxQueued != 8 {
		t.Fatal("idempotent replay changed the receipt or failed to reapply current runtime values")
	}

	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/settings/panel", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, http.StatusOK, "")
	if err := json.Unmarshal(response.Body.Bytes(), &current); err != nil || current.Data.Revision != 2 || current.Data.TimezoneOffsetHours != -5 || current.Data.PanelTimeOffsetSeconds != 90 || current.Data.RandomDelaySeconds != 15 || current.Data.MaxActiveRuns != 2 || current.Data.MaxQueuedRuns != 8 || current.Data.EnabledTypes["ps1"] != (runtime.GOOS == "windows") || current.Data.EnabledTypes["bat"] != (runtime.GOOS == "windows") {
		t.Fatalf("saved settings were not returned: %s (%v)", response.Body.String(), err)
	}

	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", `{"revision":1,"timezone_offset_hours":0,"panel_time_offset_seconds":0,"task_timeout_seconds":1800,"random_delay_seconds":0,"max_active_runs":4,"max_queued_runs":100}`, writeHeaders(token, 972))
	assertAuthCode(t, response, http.StatusConflict, "stale_revision")
	if capacity.calls != 3 || reload.calls != 2 {
		t.Fatal("stale write changed runtime settings")
	}
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", `{"revision":2,"timezone_offset_hours":-5,"panel_time_offset_seconds":90,"task_timeout_seconds":0,"random_delay_seconds":121,"max_active_runs":2,"max_queued_runs":8}`, writeHeaders(token, 973))
	assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", `{"revision":2,"timezone_offset_hours":-5,"panel_time_offset_seconds":90,"task_timeout_seconds":0,"random_delay_seconds":15,"max_active_runs":2,"max_queued_runs":8,"enabled_types":{"py":false}}`, writeHeaders(token, 974))
	assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
	if capacity.calls != 3 || reload.calls != 2 {
		t.Fatal("invalid settings changed runtime policy")
	}
}

func TestPanelSettingsLegacyDefaultsExposeSafeTaskTypes(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settings, err := panelsettings.Read(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"py", "sh", "js", "ts", "php", "rb", "pl", "lua", "jar"} {
		if !settings.EnabledTypes[kind] {
			t.Fatalf("legacy default unexpectedly disables %s: %#v", kind, settings.EnabledTypes)
		}
	}
	for _, kind := range []string{"ps1", "bat"} {
		if settings.EnabledTypes[kind] {
			t.Fatalf("legacy default unexpectedly enables %s", kind)
		}
	}
}
