package httpapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/files"
)

func TestScriptFileOpenAPIContractAndActualFields(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "scripts-openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document["openapi"] != "3.1.0" {
		t.Fatal("OpenAPI version drift")
	}
	paths := document["paths"].(map[string]any)
	if len(paths) != 4 || len(document["security"].([]any)) != 2 {
		t.Fatal("read route or authentication drift")
	}
	for _, path := range []string{"/scripts/tree", "/scripts/file", "/scripts/file/download", "/tasks/{id}/config-file"} {
		methods := paths[path].(map[string]any)
		if len(methods) != 1 || methods["get"] == nil {
			t.Fatal("unimplemented write advertised", path)
		}
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{"Entry": files.Entry{}, "Tree": files.Tree{}, "File": scriptFile{}, "TaskConfigFile": struct {
		scriptFile
		TaskID       string `json:"task_id"`
		TaskRevision int64  `json:"task_revision"`
	}{}} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		schema := schemas[name].(map[string]any)
		properties := schema["properties"].(map[string]any)
		if schema["additionalProperties"] != false || len(fields) != len(properties) || len(fields) != len(schema["required"].([]any)) {
			t.Fatal("actual schema shape differs", name, fields)
		}
		for _, field := range schema["required"].([]any) {
			if _, ok := fields[field.(string)]; !ok {
				t.Fatal("required field not actually serialized", name, field)
			}
		}
	}
	var visit func(any)
	visit = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if reference, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(reference, "#/") {
					t.Fatal("unexpected external schema", reference)
				}
				var target any = document
				for _, part := range strings.Split(reference[2:], "/") {
					object, ok := target.(map[string]any)
					if !ok || object[part] == nil {
						t.Fatal("broken reference", reference)
					}
					target = object[part]
				}
			}
			for _, child := range node {
				visit(child)
			}
		case []any:
			for _, child := range node {
				visit(child)
			}
		}
	}
	visit(document)
	parameters := paths["/scripts/file/download"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)
	if len(parameters) != 2 || parameters[1].(map[string]any)["required"] != true {
		t.Fatal("versioned download became optional")
	}
	responses := paths["/scripts/file/download"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
	for _, status := range []string{"200", "206", "304", "412", "416"} {
		if responses[status] == nil {
			t.Fatal("native download status omitted", status)
		}
	}
}
