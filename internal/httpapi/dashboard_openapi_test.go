package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/runner"
)

func TestDashboardOpenAPIContract(t *testing.T) {
	documents := map[string]map[string]any{}
	for _, name := range []string{"dashboard-openapi.json", "runs-openapi.json", "scheduler-openapi.json"} {
		data, err := os.ReadFile("../../docs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
			t.Fatal("invalid dashboard dependency contract", name, err)
		}
		documents[name] = document
	}
	document := documents["dashboard-openapi.json"]
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if ref, ok := node["$ref"].(string); ok {
				file, pointer, ok := strings.Cut(ref, "#/")
				if !ok {
					t.Fatal("invalid dashboard reference", ref)
				}
				if file == "" {
					file = "dashboard-openapi.json"
				}
				var target any = documents[file]
				for _, name := range strings.Split(pointer, "/") {
					part, ok := target.(map[string]any)
					if !ok || part[name] == nil {
						t.Fatal("unresolved dashboard reference", ref)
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
	if document["info"].(map[string]any)["version"] != "1.0.0" || !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("dashboard version or authentication drift")
	}
	paths := document["paths"].(map[string]any)
	if len(paths) != 1 || len(paths["/dashboard"].(map[string]any)) != 1 {
		t.Fatal("dashboard must document only the implemented read endpoint")
	}
	read := paths["/dashboard"].(map[string]any)["get"].(map[string]any)
	if read["operationId"] != "readDashboard" || read["security"] != nil || read["parameters"] != nil || read["requestBody"] != nil {
		t.Fatal("dashboard read request shape drift")
	}
	responses := read["responses"].(map[string]any)
	for _, code := range []string{"200", "400", "401", "405", "503"} {
		if responses[code] == nil {
			t.Fatal("missing dashboard response", code)
		}
	}
	success := responses["200"].(map[string]any)
	if success["headers"].(map[string]any)["Cache-Control"].(map[string]any)["schema"].(map[string]any)["const"] != "no-store" {
		t.Fatal("dashboard cache contract drift")
	}
	envelope := success["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	if envelope["additionalProperties"] != false || !reflect.DeepEqual(envelope["required"], []any{"ok", "data"}) || envelope["properties"].(map[string]any)["ok"].(map[string]any)["const"] != true {
		t.Fatal("dashboard response envelope drift")
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	handler, _, _ := dashboardRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/dashboard", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var payload struct {
		Data dashboardData `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]any{
		"Dashboard": payload.Data, "TaskCounts": payload.Data.Tasks,
		"RunCounts": payload.Data.Runs, "StatusCounts": payload.Data.Runs.ByStatus,
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		schema := schemas[name].(map[string]any)
		properties := schema["properties"].(map[string]any)
		if schema["additionalProperties"] != false || len(properties) != len(fields) || len(schema["required"].([]any)) != len(fields) {
			t.Fatal("dashboard schema shape drift", name)
		}
		for _, field := range schema["required"].([]any) {
			if fields[field.(string)] == nil || properties[field.(string)] == nil {
				t.Fatal("dashboard field contract drift", name, field)
			}
		}
	}
	properties := schemas["Dashboard"].(map[string]any)["properties"].(map[string]any)
	recent := properties["recent_runs"].(map[string]any)
	if recent["type"] != "array" || recent["maxItems"] != float64(runner.DashboardRecentLimit) || recent["items"].(map[string]any)["$ref"] != "runs-openapi.json#/components/schemas/Run" || properties["scheduler"].(map[string]any)["$ref"] != "scheduler-openapi.json#/components/schemas/Snapshot" {
		t.Fatal("dashboard bound or reused evidence schema drift")
	}
}
