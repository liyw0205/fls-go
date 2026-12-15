package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/dependencies"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

func TestDependenciesOpenAPIContractMatchesRoutesAndModels(t *testing.T) {
	data, err := os.ReadFile("../../docs/dependencies-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid dependencies OpenAPI document", err)
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok || len(paths) != 5 {
		t.Fatal("dependencies OpenAPI route set drift")
	}
	want := map[string]string{
		"/runners": "listScriptRuntimes", "/dependencies/packages": "listPythonPackages",
		"/dependencies/install": "installPythonPackage", "/runners/install": "installScriptRuntime",
		"/dependencies/jobs/{id}/log": "readDependencyInstallLog",
	}
	for path, operationID := range want {
		route, ok := paths[path].(map[string]any)
		if !ok {
			t.Fatal("missing dependencies route", path)
		}
		method := "get"
		if strings.HasSuffix(path, "/install") {
			method = "post"
		}
		operation, ok := route[method].(map[string]any)
		if !ok || len(route) != 1 || operation["operationId"] != operationID {
			t.Fatal("dependencies route contract drift", path)
		}
		if method == "post" && operation["requestBody"].(map[string]any)["required"] != true {
			t.Fatal("write request body must be required", path)
		}
	}
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("dependencies authentication contract drift")
	}
	walkDependencyReferences(t, document, document)

	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{
		"Runtime": dependencies.Runtime{}, "Package": dependencies.Package{},
		"PackagePage": dependencies.PackagePage{}, "InstallLog": dependencies.InstallLog{},
		"Job": jobs.Job{}, "Operation": operations.Receipt{},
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
			t.Fatal("dependencies schema fields drift", name)
		}
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented dependencies field", name, field)
			}
		}
	}
}

func walkDependencyReferences(t *testing.T, root, value any) {
	t.Helper()
	switch node := value.(type) {
	case map[string]any:
		if reference, ok := node["$ref"].(string); ok {
			if !strings.HasPrefix(reference, "#/") {
				t.Fatal("nonlocal dependencies reference", reference)
			}
			var target any = root
			for _, key := range strings.Split(strings.TrimPrefix(reference, "#/"), "/") {
				part, ok := target.(map[string]any)
				if !ok || part[key] == nil {
					t.Fatal("unresolved dependencies reference", reference)
				}
				target = part[key]
			}
		}
		for _, child := range node {
			walkDependencyReferences(t, root, child)
		}
	case []any:
		for _, child := range node {
			walkDependencyReferences(t, root, child)
		}
	}
}
