package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"fls-go/internal/logmanage"
	"fls-go/internal/operations"
)

func TestLogsOpenAPIContractMatchesRoutesAndModels(t *testing.T) {
	data, err := os.ReadFile("../../docs/logs-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid logs OpenAPI document", err)
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok || len(paths) != 4 {
		t.Fatal("logs OpenAPI route set drift")
	}
	want := map[string]map[string]string{
		"/logs":           {"get": "listManagedLogs"},
		"/logs/{id}/tail": {"get": "readManagedLogTail"},
		"/logs/{id}":      {"delete": "deleteManagedLog"},
		"/logs/policy":    {"get": "getLogRetentionPolicy", "put": "updateLogRetentionPolicy"},
	}
	for path, methods := range want {
		route, ok := paths[path].(map[string]any)
		if !ok || len(route) != len(methods) {
			t.Fatal("missing logs route", path)
		}
		for method, operationID := range methods {
			operation, ok := route[method].(map[string]any)
			if !ok || operation["operationId"] != operationID {
				t.Fatal("logs route contract drift", path, method)
			}
			if method == "put" || method == "delete" {
				if operation["requestBody"].(map[string]any)["required"] != true {
					t.Fatal("write request body must be required", path)
				}
			}
		}
	}
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("logs authentication contract drift")
	}
	walkDependencyReferences(t, document, document)

	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{
		"LogEntry": logmanage.Entry{}, "LogPage": logmanage.Page{}, "LogTail": logmanage.Tail{},
		"LogPolicy": logmanage.Policy{}, "Operation": operations.Receipt{},
	} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		schema := schemas[name].(map[string]any)
		properties := schema["properties"].(map[string]any)
		if len(fields) != len(properties) {
			t.Fatal("logs schema fields drift", name)
		}
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented logs field", name, field)
			}
		}
	}
}
