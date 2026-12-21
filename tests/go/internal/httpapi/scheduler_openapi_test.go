package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/scheduler"
	"fls-go/internal/tasks"
)

func TestSchedulerOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/scheduler-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid scheduler contract", err)
	}
	if document["info"].(map[string]any)["version"] != "1.2.0" {
		t.Fatal("scheduler contract version must include panel settings")
	}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if ref, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") {
					t.Fatal("nonlocal scheduler reference", ref)
				}
				var target any = document
				for _, name := range strings.Split(ref[2:], "/") {
					part, ok := target.(map[string]any)
					if !ok || part[name] == nil {
						t.Fatal("unresolved scheduler reference", ref)
					}
					target = part[name]
				}
			}
			for _, child := range node {
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(document)
	paths := document["paths"].(map[string]any)
	if len(paths) != 4 || len(document["security"].([]any)) != 2 {
		t.Fatal("scheduler routes or authentication drift")
	}
	for path, method := range map[string]string{"/settings/time": "get", "/scheduler": "get", "/scheduler/reload": "post"} {
		entry := paths[path].(map[string]any)
		if len(entry) != 1 || entry[method].(map[string]any)["operationId"] == "" {
			t.Fatal("scheduler route drift", path)
		}
	}
	panelPath := paths["/settings/panel"].(map[string]any)
	if len(panelPath) != 2 || panelPath["get"].(map[string]any)["operationId"] != "readPanelSettings" || panelPath["put"].(map[string]any)["operationId"] != "writePanelSettings" {
		t.Fatal("panel settings route contract drift")
	}
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("scheduler authentication transport contract drift")
	}
	timeRead := paths["/settings/time"].(map[string]any)["get"].(map[string]any)
	if timeRead["security"] != nil || timeRead["parameters"] != nil || timeRead["requestBody"] != nil {
		t.Fatal("time settings read must inherit authentication without request fields")
	}
	timeResponse := timeRead["responses"].(map[string]any)["200"].(map[string]any)
	if timeResponse["headers"].(map[string]any)["Cache-Control"].(map[string]any)["schema"].(map[string]any)["const"] != "no-store" {
		t.Fatal("time settings response cache contract drift")
	}
	timeEnvelope := timeResponse["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	timeEnvelopeProperties := timeEnvelope["properties"].(map[string]any)
	if timeEnvelope["additionalProperties"] != false || !reflect.DeepEqual(timeEnvelope["required"], []any{"ok", "data"}) || len(timeEnvelopeProperties) != 2 || timeEnvelopeProperties["ok"].(map[string]any)["const"] != true || timeEnvelopeProperties["data"].(map[string]any)["$ref"] != "#/components/schemas/TimeSettings" {
		t.Fatal("time settings response envelope contract drift")
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{
		"Snapshot": scheduler.Snapshot{}, "Entry": scheduler.Entry{}, "Dispatch": scheduler.Dispatch{},
		"Failure": scheduler.Failure{TaskID: "id", TaskName: "name"}, "Submission": jobs.Submission{}, "Job": jobs.Job{}, "Operation": operations.Receipt{},
		"TimeSettings":  tasks.TimeSettings{},
		"PanelSettings": panelsettings.Settings{}, "PanelSettingsInput": panelsettings.Input{EnabledTypes: map[string]bool{"py": true}},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		schema := schemas[name].(map[string]any)
		if name == "PanelSettingsInput" {
			properties := schema["properties"].(map[string]any)
			if schema["additionalProperties"] != false || properties["enabled_types"] == nil || len(properties) != len(fields) {
				t.Fatal("panel settings input schema mismatch")
			}
			continue
		}
		properties := schema["properties"].(map[string]any)
		if len(fields) != len(properties) || schema["additionalProperties"] != false {
			t.Fatal("scheduler schema field drift", name)
		}
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented scheduler field", name, field)
			}
		}
		for _, field := range schema["required"].([]any) {
			if _, ok := fields[field.(string)]; !ok {
				t.Fatal("required scheduler field drift", name, field)
			}
		}
	}
	timeSettings := schemas["TimeSettings"].(map[string]any)
	if !reflect.DeepEqual(timeSettings["required"], []any{"revision", "timezone_offset_hours", "panel_time_offset_seconds"}) {
		t.Fatal("time settings required fields drift")
	}
	timeProperties := timeSettings["properties"].(map[string]any)
	for field, bounds := range map[string][2]float64{
		"timezone_offset_hours":     {-23, 23},
		"panel_time_offset_seconds": {-9223372036, 9223372036},
	} {
		property := timeProperties[field].(map[string]any)
		if property["type"] != "integer" || property["minimum"] != bounds[0] || property["maximum"] != bounds[1] {
			t.Fatal("time settings integer bounds drift", field)
		}
	}
	if property := timeProperties["revision"].(map[string]any); property["type"] != "integer" || property["minimum"] != float64(1) {
		t.Fatal("time settings revision contract drift")
	}
	input := schemas["ReloadInput"].(map[string]any)
	if !reflect.DeepEqual(input["required"], []any{"expected_config_revision"}) || len(input["properties"].(map[string]any)) != 1 || input["additionalProperties"] != false {
		t.Fatal("scheduler reload input drift")
	}
	jobProperties := schemas["Job"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(jobProperties["status"].(map[string]any)["enum"], []any{"queued", "running", "succeeded", "failed", "partial", "cancelled", "unknown"}) || !reflect.DeepEqual(jobProperties["progress"].(map[string]any)["type"], []any{"object", "null"}) {
		t.Fatal("job queue/progress contract drift")
	}

	runtime, err := scheduler.NewRuntime(func(context.Context) ([]scheduler.Task, error) {
		return []scheduler.Task{{ID: "task_" + strings.Repeat("1", 32), Cron: "0 8 * * *", Enabled: true, Revision: 1}}, nil
	}, time.UTC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler, database, jobService := taskRouterTest(t, nil, runtime)
	for _, method := range []string{"GET", "POST"} {
		path := "/api/v1/scheduler"
		if method == "POST" {
			path += "/reload"
		}
		assertAuthCode(t, authRequest(t, handler, method, "http://example.test"+path, "", nil), 401, "unauthenticated")
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/scheduler", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var read struct {
		Data scheduler.Snapshot `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil || !reflect.DeepEqual(read.Data, runtime.Snapshot()) {
		t.Fatal("scheduler HTTP snapshot drift", err, response.Body.String())
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/scheduler/reload", `{"expected_config_revision":1}`, writeHeaders(token, 991))
	assertAuthCode(t, response, 202, "")
	var admitted struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &admitted); err != nil || admitted.Data.Job.Status != "queued" || string(admitted.Data.Job.Progress) != "null" {
		t.Fatal("reload must return the queued claim with null progress", err, response.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		job, err := jobService.Get(context.Background(), "admin", admitted.Data.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "succeeded" {
			var result scheduler.Snapshot
			if err := json.Unmarshal(job.Result, &result); err != nil || !reflect.DeepEqual(result, runtime.Snapshot()) {
				t.Fatal("reload result must be the applied snapshot", err, job)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reload did not complete", job)
		}
		time.Sleep(time.Millisecond)
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/scheduler/reload", `{"expected_config_revision":1}`, writeHeaders(token, 991))
	assertAuthCode(t, response, 202, "")
	var replay struct {
		Data jobs.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.Job.ID != admitted.Data.Job.ID || replay.Data.Operation.ID != admitted.Data.Operation.ID {
		t.Fatal("reload replay queued another job", err, response.Body.String())
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(replay.Data.Operation.Result, &result); err != nil || len(result) != 3 || result["job_id"] == nil || result["status"] == nil || result["result"] == nil {
		t.Fatal("Operation must wrap job result, not expose the bare snapshot", err, string(replay.Data.Operation.Result))
	}
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 1 {
		t.Fatal("reload replay persisted duplicate work", err, count)
	}
}
