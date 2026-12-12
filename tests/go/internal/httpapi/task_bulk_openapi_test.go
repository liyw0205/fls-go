package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func TestTaskBulkOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/task-bulk-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" || document["info"].(map[string]any)["version"] != "1.0.0" {
		t.Fatal("invalid task bulk contract", err)
	}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if ref, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") {
					t.Fatal("nonlocal task bulk reference", ref)
				}
				var target any = document
				for _, key := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					part, ok := target.(map[string]any)
					if !ok || part[key] == nil {
						t.Fatal("unresolved task bulk reference", ref)
					}
					target = part[key]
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
		t.Fatal("bulk authentication drift")
	}
	paths := document["paths"].(map[string]any)
	if len(paths) != 2 {
		t.Fatal("unimplemented routes advertised")
	}
	for path, id := range map[string]string{"/tasks/bulk": "submitTaskBulk", "/operations/preview": "previewTaskBulk"} {
		route := paths[path].(map[string]any)
		action := route["post"].(map[string]any)
		if len(route) != 1 || action["operationId"] != id || action["requestBody"].(map[string]any)["required"] != true || action["responses"].(map[string]any)["default"] == nil {
			t.Fatal("bulk route contract drift", path)
		}
		parameters := action["parameters"].([]any)
		want := 2
		if path == "/tasks/bulk" {
			want = 4
		}
		if len(parameters) != want {
			t.Fatal("bulk transport header drift", path)
		}
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	target := "collection_target"
	for name, value := range map[string]any{
		"BulkItem": tasks.BulkItem{}, "MembershipMember": tasks.CollectionMemberResult{},
		"Job": jobs.Job{}, "Submission": jobs.Submission{}, "Event": operations.Event{}, "Operation": operations.Receipt{},
		"Preview": operations.Preview{}, "PreviewItem": operations.PreviewItem{Code: "collection_conflict"},
		"BulkWrite": tasks.Bulk{CollectionID: &target},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if name == "BulkWrite" {
			fields["confirmation_token"] = json.RawMessage(`null`)
		}
		schema := schemas[name].(map[string]any)
		properties := schema["properties"].(map[string]any)
		if schema["additionalProperties"] != false || len(fields) != len(properties) {
			t.Fatal("bulk schema fields drift", name)
		}
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented bulk field", name, field)
			}
		}
		for _, field := range schema["required"].([]any) {
			if fields[field.(string)] == nil {
				t.Fatal("required bulk field drift", name, field)
			}
		}
	}
	if !reflect.DeepEqual(schemas["Action"].(map[string]any)["enum"], []any{"enable", "disable", "pin", "unpin", "copy", "delete", "move", "remove"}) {
		t.Fatal("bulk action set drift")
	}
	for _, name := range []string{"BulkWrite", "BulkOptions"} {
		condition := schemas[name].(map[string]any)["allOf"].([]any)[0].(map[string]any)
		then := condition["then"].(map[string]any)
		if !reflect.DeepEqual(then["required"], []any{"collection_id"}) || then["properties"].(map[string]any)["collection_id"].(map[string]any)["$ref"] != "#/components/schemas/ID" {
			t.Fatal("membership target requirement drift", name)
		}
	}
	items := schemas["BulkWrite"].(map[string]any)["properties"].(map[string]any)["items"].(map[string]any)
	if items["minItems"] != float64(1) || items["maxItems"] != float64(100) || items["uniqueItems"] != nil {
		t.Fatal("batch bounds/deduplication drift")
	}
	preview := schemas["PreviewRequest"].(map[string]any)["properties"].(map[string]any)
	if preview["versions"].(map[string]any)["maxProperties"] != float64(0) || preview["targets"].(map[string]any)["maxItems"] != float64(100) {
		t.Fatal("preview limits drift")
	}
	for _, name := range []string{"PreviewItem", "BulkItemResult"} {
		codes := schemas[name].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)["enum"].([]any)
		found := false
		for _, code := range codes {
			found = found || code == "collection_conflict"
		}
		if !found {
			t.Fatal("membership error missing from contract", name)
		}
	}
}
