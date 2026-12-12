package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/tasks"
)

func TestCollectionsOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/collections-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" || document["info"].(map[string]any)["version"] != "1.0.0" {
		t.Fatal("invalid collection contract", err)
	}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if ref, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") {
					t.Fatal("invalid collection reference", ref)
				}
				var target any = document
				for _, name := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					part, ok := target.(map[string]any)
					if !ok || part[name] == nil {
						t.Fatal("unresolved collection reference", ref)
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
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("collection authentication contract drift")
	}
	paths := document["paths"].(map[string]any)
	if len(paths) != 2 {
		t.Fatal("unimplemented collection routes documented")
	}
	for path, id := range map[string]string{"/collections": "listCollections", "/collections/{id}": "readCollection"} {
		route := paths[path].(map[string]any)
		if len(route) != 1 || route["get"].(map[string]any)["operationId"] != id {
			t.Fatal("collection route contract drift", path)
		}
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{"Collection": tasks.Collection{}, "CollectionPage": tasks.CollectionPage{Items: []tasks.Collection{}}} {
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
			t.Fatal("collection schema fields drift", name)
		}
		for _, field := range schema["required"].([]any) {
			if fields[field.(string)] == nil || properties[field.(string)] == nil {
				t.Fatal("missing collection schema field", field)
			}
		}
	}
	page := schemas["CollectionPage"].(map[string]any)["properties"].(map[string]any)
	if page["items"].(map[string]any)["maxItems"] != float64(100) || page["items"].(map[string]any)["items"].(map[string]any)["$ref"] != "#/components/schemas/Collection" {
		t.Fatal("collection page bounds or record contract drift")
	}
}
