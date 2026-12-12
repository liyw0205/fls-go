package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func TestCollectionsOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/collections-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" || document["info"].(map[string]any)["version"] != "1.1.0" {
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
	if len(paths) != 4 {
		t.Fatal("unimplemented collection routes documented")
	}
	for path, methods := range map[string]map[string]string{
		"/collections":              {"get": "listCollections", "post": "createCollection"},
		"/collections/{id}":         {"get": "readCollection", "put": "updateCollection", "delete": "deleteCollection"},
		"/collections/{id}/members": {"post": "addCollectionMembers", "delete": "removeCollectionMembers"},
		"/operations/preview":       {"post": "previewCollectionChange"},
	} {
		route := paths[path].(map[string]any)
		if len(route) != len(methods) {
			t.Fatal("collection route contract drift", path)
		}
		for method, id := range methods {
			action := route[method].(map[string]any)
			if action["operationId"] != id || action["responses"].(map[string]any)["default"] == nil {
				t.Fatal("collection method contract drift", path, method)
			}
			if method != "get" && action["requestBody"].(map[string]any)["required"] != true {
				t.Fatal("collection mutation body is not required", path, method)
			}
		}
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	id := "collection"
	for name, value := range map[string]any{"Collection": tasks.Collection{}, "CollectionPage": tasks.CollectionPage{Items: []tasks.Collection{}}, "CollectionMemberResult": tasks.CollectionMemberResult{}, "Operation": operations.Receipt{ResourceID: &id}} {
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
	membership := schemas["CollectionMembershipWrite"].(map[string]any)
	fields := membership["properties"].(map[string]any)
	ids := fields["task_ids"].(map[string]any)
	if ids["minItems"] != float64(1) || ids["maxItems"] != float64(100) || ids["uniqueItems"] != true || fields["task_revisions"].(map[string]any)["maxProperties"] != float64(100) {
		t.Fatal("atomic collection target bounds drift")
	}
	kinds := schemas["Operation"].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)["enum"]
	if !reflect.DeepEqual(kinds, []any{"collections.create", "collections.update", "collections.delete", "collections.members.add", "collections.members.remove"}) {
		t.Fatal("unimplemented collection operation advertised", kinds)
	}
}
