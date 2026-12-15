package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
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
	if err := json.Unmarshal(response.Body.Bytes(), &current); err != nil || current.Data != (panelsettings.Settings{Revision: 1, TimezoneOffsetHours: 8, TaskTimeoutSeconds: 1800, MaxActiveRuns: 4, MaxQueuedRuns: 100}) {
		t.Fatalf("unexpected defaults: %s (%v)", response.Body.String(), err)
	}

	body := `{"revision":1,"timezone_offset_hours":-5,"panel_time_offset_seconds":90,"task_timeout_seconds":0,"random_delay_seconds":15,"max_active_runs":2,"max_queued_runs":8}`
	headers := writeHeaders(token, 971)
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
	if err := json.Unmarshal(response.Body.Bytes(), &current); err != nil || current.Data != (panelsettings.Settings{Revision: 2, TimezoneOffsetHours: -5, PanelTimeOffsetSeconds: 90, RandomDelaySeconds: 15, MaxActiveRuns: 2, MaxQueuedRuns: 8}) {
		t.Fatalf("saved settings were not returned: %s (%v)", response.Body.String(), err)
	}

	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", `{"revision":1,"timezone_offset_hours":0,"panel_time_offset_seconds":0,"task_timeout_seconds":1800,"random_delay_seconds":0,"max_active_runs":4,"max_queued_runs":100}`, writeHeaders(token, 972))
	assertAuthCode(t, response, http.StatusConflict, "stale_revision")
	if capacity.calls != 3 || reload.calls != 2 {
		t.Fatal("stale write changed runtime settings")
	}
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/settings/panel", `{"revision":2,"timezone_offset_hours":-5,"panel_time_offset_seconds":90,"task_timeout_seconds":0,"random_delay_seconds":121,"max_active_runs":2,"max_queued_runs":8}`, writeHeaders(token, 973))
	assertAuthCode(t, response, http.StatusBadRequest, "invalid_request")
	if capacity.calls != 3 || reload.calls != 2 {
		t.Fatal("invalid settings changed runtime policy")
	}
}
