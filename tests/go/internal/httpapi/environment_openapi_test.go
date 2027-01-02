package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"fls-go/internal/envmanage"
	"fls-go/internal/operations"
)

func TestEnvironmentOpenAPIContractMatchesRoutesAndModels(t *testing.T) {
	data, err := os.ReadFile("../../docs/environment-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid environment OpenAPI document", err)
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		t.Fatal("environment OpenAPI route set drift")
	}
	for path, methods := range map[string]map[string]string{
		"/environment":                {"get": "listGlobalEnvironment"},
		"/environment/{key}":          {"put": "writeGlobalEnvironment", "delete": "deleteGlobalEnvironment"},
		"/environment-accounts":       {"get": "listEnvironmentAccounts", "post": "createEnvironmentAccount"},
		"/environment-accounts/{id}":  {"patch": "updateEnvironmentAccount"},
		"/environment-groups":         {"get": "listEnvironmentGroups", "post": "createEnvironmentGroup"},
		"/environment-groups/{id}":    {"put": "updateEnvironmentGroup", "delete": "deleteEnvironmentGroup"},
		"/environment-import":         {"post": "importEnvironmentVariables"},
		"/environment-import/preview": {"post": "previewEnvironmentImport"},
		"/environment-batch":          {"post": "batchEnvironmentVariables"},
		"/environment-export":         {"post": "recordEnvironmentExport", "get": "downloadEnvironmentExport"},
	} {
		route, ok := paths[path].(map[string]any)
		extra := 0
		if path == "/environment/{key}" || path == "/environment-groups/{id}" || path == "/environment-accounts/{id}" {
			extra = 1
			if _, ok := route["parameters"]; !ok {
				t.Fatal("environment path parameter missing", path)
			}
		}
		if !ok || len(route) < len(methods)+extra {
			t.Fatal("missing environment route", path)
		}
		for method, id := range methods {
			operation, ok := route[method].(map[string]any)
			if !ok || operation["operationId"] != id {
				t.Fatal("environment route contract drift", path, method)
			}
			if method == "put" || method == "delete" || method == "post" || method == "patch" {
				if operation["requestBody"].(map[string]any)["required"] != true {
					t.Fatal("environment write body must be required", path)
				}
			}
		}
	}
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("environment authentication contract drift")
	}
	walkDependencyReferences(t, document, document)
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{
		"EnvironmentVariable": envmanage.Variable{},
		"EnvironmentGroup":    envmanage.Group{},
		"ImportResult":        envmanage.ImportResult{},
		"Operation":           operations.Receipt{},
	} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		properties := schemas[name].(map[string]any)["properties"].(map[string]any)
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented environment field", name, field)
			}
		}
	}
}
