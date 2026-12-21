package httpapi

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/runner"
)

func TestRunOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/runs-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid execution contract", err)
	}
	if document["info"].(map[string]any)["version"] != "1.11.0" {
		t.Fatal("execution contract version drift")
	}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if reference, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(reference, "#/") {
					t.Fatal("nonlocal contract reference", reference)
				}
				var target any = document
				for _, name := range strings.Split(reference[2:], "/") {
					mapping, ok := target.(map[string]any)
					if !ok || mapping[name] == nil {
						t.Fatal("unresolved contract reference", reference)
					}
					target = mapping[name]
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
	want := map[string]string{"/runs": "get", "/log/{task_id}": "get", "/runs/export": "get", "/tasks/{id}/runs": "post", "/scripts/debug-runs": "post", "/scripts/debug-runs/{id}/log": "get", "/scripts/debug-runs/{id}/stop": "post", "/runs/{id}": "get", "/runs/{id}/operation": "get", "/runs/{id}/stop": "post", "/logs/{id}/download": "get"}
	if len(paths) != len(want) {
		t.Fatal("execution route drift")
	}
	ids := make(map[string]bool)
	for path, method := range want {
		entry, ok := paths[path].(map[string]any)
		fields := 1
		if strings.Contains(path, "{id}") || strings.Contains(path, "{task_id}") {
			fields++
		}
		if path == "/log/{task_id}" {
			fields++ // Compatibility path overrides the /api/v1 server base.
		}
		if !ok || len(entry) != fields {
			t.Fatal("execution path drift", path)
		}
		operation, ok := entry[method].(map[string]any)
		if !ok {
			t.Fatal("execution method drift", path, method)
		}
		id, _ := operation["operationId"].(string)
		if id == "" || ids[id] {
			t.Fatal("execution operation ID drift", path)
		}
		ids[id] = true
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	original := paths["/runs/{id}/operation"].(map[string]any)["get"].(map[string]any)
	originalResponse := original["responses"].(map[string]any)["200"].(map[string]any)
	if originalResponse["headers"].(map[string]any)["Cache-Control"].(map[string]any)["schema"].(map[string]any)["const"] != "no-store" || originalResponse["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["properties"].(map[string]any)["data"].(map[string]any)["$ref"] != "#/components/schemas/Operation" {
		t.Fatal("original operation response/cache contract drift")
	}
	status := schemas["Run"].(map[string]any)["properties"].(map[string]any)["status"].(map[string]any)["enum"].([]any)
	wantStatus := []string{"queued", "retry_wait", "delaying", "starting", "running", "success", "failed", "timeout", "stopped", "start_failed", "unknown"}
	if len(status) != len(wantStatus) {
		t.Fatal("run status contract drift")
	}
	for i, value := range wantStatus {
		if status[i] != value {
			t.Fatal("run status contract drift", status)
		}
	}
	admission := paths["/tasks/{id}/runs"].(map[string]any)["post"].(map[string]any)
	responses := admission["responses"].(map[string]any)
	if responses["429"].(map[string]any)["$ref"] != "#/components/responses/QueueFull" {
		t.Fatal("queue saturation response missing")
	}
	queueFull := document["components"].(map[string]any)["responses"].(map[string]any)["QueueFull"].(map[string]any)
	if queueFull["headers"].(map[string]any)["Retry-After"].(map[string]any)["schema"].(map[string]any)["const"] != "5" {
		t.Fatal("queue saturation retry hint drift")
	}
	errorProperties := queueFull["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["properties"].(map[string]any)["error"].(map[string]any)["properties"].(map[string]any)
	if errorProperties["code"].(map[string]any)["const"] != "queue_full" {
		t.Fatal("queue saturation code drift")
	}
	for name, value := range map[string]any{
		"Run": runner.Run{}, "RunPage": runner.Page{}, "Submission": runner.Submission{}, "StopSubmission": runner.StopSubmission{}, "Operation": operations.Receipt{},
		"RunResult":  map[string]any{"run_id": "run_00000000000000000000000000000000", "run": runner.Run{}},
		"StopResult": map[string]any{"run_id": "run_00000000000000000000000000000000", "stop_requested": true},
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
		properties := schema["properties"].(map[string]any)
		optional := 0
		if name == "Run" {
			optional = 1
		}
		if len(fields)+optional != len(properties) || len(fields) != len(schema["required"].([]any)) {
			t.Fatal("execution schema fields drift", name)
		}
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented execution field", name, field)
			}
		}
	}
	historical := schemas["HistoricalRunResult"].(map[string]any)["properties"].(map[string]any)["run"].(map[string]any)
	historicalFields := historical["properties"].(map[string]any)
	if len(historicalFields) != 23 || len(historical["required"].([]any)) != 17 || historicalFields["timeout_seconds"] == nil || historicalFields["stop_reason"] == nil || historicalFields["delay_seconds"] == nil || historicalFields["retry_of"] == nil || historicalFields["retry_run_id"] == nil || historicalFields["retry_interval_seconds"] == nil || historicalFields["scheduled_at"] != nil {
		t.Fatal("historical run result must preserve pre-timeout/pre-delay/pre-retry/pre-Cron shapes")
	}
	runProperties := schemas["Run"].(map[string]any)["properties"].(map[string]any)
	legacy := runProperties["legacy_source_id"].(map[string]any)
	if legacy["type"] != "string" || legacy["minLength"] != float64(1) || legacy["maxLength"] != float64(200) {
		t.Fatal("legacy source identity contract drift")
	}
	legacyID := "original-history-id"
	imported, err := json.Marshal(runner.Run{LegacySourceID: &legacyID})
	if err != nil || !strings.Contains(string(imported), `"legacy_source_id":"original-history-id"`) {
		t.Fatal("legacy identity was not serialized", err)
	}
	if !strings.Contains(string(data), `"tasks.cron"`) || !strings.Contains(string(data), `"cron"`) || runProperties["scheduled_at"] == nil || runProperties["scheduled_virtual_at"] == nil {
		t.Fatal("Cron Run identity and timing are not documented")
	}
	operationProperties := schemas["Operation"].(map[string]any)["properties"].(map[string]any)
	resultSchema := operationProperties["result"].(map[string]any)
	variants, ok := resultSchema["anyOf"].([]any)
	if !ok || len(variants) != 4 {
		t.Fatal("operation result must describe current/historical Runs, stop and empty results")
	}
	refs := map[string]bool{}
	allowsEmpty := false
	for _, variant := range variants {
		shape := variant.(map[string]any)
		if ref, ok := shape["$ref"].(string); ok {
			refs[ref] = true
		}
		if shape["type"] == "object" && shape["additionalProperties"] == false && shape["maxProperties"] == float64(0) {
			allowsEmpty = true
		}
	}
	if !refs["#/components/schemas/RunResult"] || !refs["#/components/schemas/HistoricalRunResult"] || !refs["#/components/schemas/StopResult"] || !allowsEmpty {
		t.Fatal("operation result variants drifted")
	}
	parameters := document["components"].(map[string]any)["parameters"].(map[string]any)
	for path, names := range map[string][]string{
		"/runs":        {"q", "task_id", "status", "source", "slot_released", "page", "page_size"},
		"/runs/export": {"q", "task_id", "status", "source", "slot_released"},
	} {
		operation := paths[path].(map[string]any)["get"].(map[string]any)
		items := operation["parameters"].([]any)
		if len(items) != len(names) {
			t.Fatal("history parameter count drift", path)
		}
		for i, item := range items {
			ref := item.(map[string]any)["$ref"].(string)
			parameter := parameters[strings.TrimPrefix(ref, "#/components/parameters/")].(map[string]any)
			if parameter["name"] != names[i] || parameter["in"] != "query" || parameter["required"] != false {
				t.Fatal("history parameter drift", path, parameter)
			}
		}
	}
	for name, field := range map[string]string{"RunStatus": "status", "RunSource": "source"} {
		filter := parameters[name].(map[string]any)["schema"].(map[string]any)["enum"].([]any)
		values := runProperties[field].(map[string]any)["enum"].([]any)
		if len(filter) != len(values)+1 || filter[0] != "" {
			t.Fatal("history filter enum drift", name, filter)
		}
		for i, value := range values {
			if filter[i+1] != value {
				t.Fatal("history filter enum drift", name, filter)
			}
		}
	}
	for _, bound := range []struct {
		name         string
		maximum, def float64
	}{{"Page", 1000000, 1}, {"PageSize", 100, 20}} {
		paging := parameters[bound.name].(map[string]any)["schema"].(map[string]any)
		if paging["minimum"] != float64(1) || paging["maximum"] != bound.maximum || paging["default"] != bound.def {
			t.Fatal("history paging bounds drift", bound.name, paging)
		}
	}
	export := paths["/runs/export"].(map[string]any)["get"].(map[string]any)
	columns := export["x-csv-columns"].([]any)
	handler, _ := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/runs/export", "", map[string]string{"Authorization": "Bearer " + token})
	rows, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
	if err != nil || response.Code != 200 || len(rows) != 1 || len(rows[0]) != len(columns) || len(columns) != len(schemas["Run"].(map[string]any)["required"].([]any)) {
		t.Fatal("CSV header/schema drift", response.Code, rows, err)
	}
	for i, field := range rows[0] {
		if columns[i] != field || runProperties[field] == nil {
			t.Fatal("CSV column contract drift", i, field)
		}
	}
	csvResponse := export["responses"].(map[string]any)["200"].(map[string]any)
	if csvResponse["content"].(map[string]any)["text/csv"] == nil {
		t.Fatal("CSV media contract missing")
	}
	for name, header := range csvResponse["headers"].(map[string]any) {
		value := header.(map[string]any)["schema"].(map[string]any)["const"]
		if value != response.Header().Get(name) {
			t.Fatal("CSV header contract drift", name, value, response.Header())
		}
	}
}
