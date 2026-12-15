package httpapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/tasks"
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
	info := document["info"].(map[string]any)
	if info["version"] != "2.0.0" {
		t.Fatal("script API contract version drift")
	}
	description := info["description"].(string)
	if !strings.Contains(description, "asynchronous Git repository pull") || !strings.Contains(description, "multipart import") {
		t.Fatal("script import or repository contract description is stale")
	}
	paths := document["paths"].(map[string]any)
	if len(paths) != 15 || len(document["security"].([]any)) != 2 {
		t.Fatal("file route or authentication drift")
	}
	for _, path := range []string{"/scripts/change-preview", "/scripts/change", "/scripts/import", "/scripts/repo-pull", "/scripts/tree", "/scripts/file", "/scripts/directory", "/scripts/file/download", "/tasks/{id}/config-file", "/tasks/file-references", "/tasks/file-references/preview"} {
		methods := paths[path].(map[string]any)
		expected := 1
		if path == "/scripts/file" {
			expected = 3
		} else if path == "/tasks/{id}/config-file" {
			expected = 2
		}
		readMethod := methods["get"] != nil
		if path == "/scripts/directory" || path == "/scripts/change" || path == "/scripts/import" || path == "/scripts/repo-pull" || path == "/tasks/file-references" {
			readMethod = methods["post"] != nil
		} else if path == "/tasks/file-references/preview" {
			readMethod = methods["get"] != nil
		}
		if len(methods) != expected || !readMethod {
			t.Fatal("unimplemented write advertised", path)
		}
	}
	references := paths["/tasks/file-references"].(map[string]any)["post"].(map[string]any)
	if len(references["parameters"].([]any)) != 3 || references["requestBody"] == nil || references["responses"].(map[string]any)["200"] == nil {
		t.Fatal("explicit task reference update contract omitted")
	}
	for path, method := range map[string]string{"/scripts/file": "put", "/operations/preview": "post", "/operations/{id}/reconcile": "post", "/operations/{id}": "get", "/operations/by-request/{request_id}": "get"} {
		if paths[path].(map[string]any)[method] == nil {
			t.Fatal("implemented method omitted", path, method)
		}
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"TaskFileReferenceItem", "TaskFileReferencesUpdate", "TaskFileReferencesPreviewRequest"} {
		if schemas[name] == nil {
			t.Fatal("explicit task reference schema omitted", name)
		}
	}
	for name, value := range map[string]any{"ChangePreview": scriptChangePreview{}, "ChangeSnapshot": files.ChangeSnapshot{}, "ChangeResult": files.ChangeResult{Action: "rename", Path: "jobs", Destination: "renamed", ReferencesVersion: strings.Repeat("c", 64), Outcome: files.UpdateApplied, Version: strings.Repeat("a", 64)}, "FileReferencePreview": tasks.FileReferencePreview{}, "FileReferenceImpact": tasks.FileReferenceImpact{}, "FileRunImpact": tasks.FileRunImpact{}, "Entry": files.Entry{}, "Tree": files.Tree{}, "File": scriptFile{}, "RepoProgress": map[string]any{"phase": "cloning", "path": "jobs/repo", "completed": 0, "total": 1, "percent": 25}, "RepoResult": files.RepoResult{Path: "jobs/repo", SourceHost: "git.example.test", Ref: "main", Head: strings.Repeat("a", 40), Outcome: files.UpdateApplied}, "JobSubmission": jobs.Submission{Operation: operations.Receipt{}, Job: jobs.Job{}}, "TaskConfigFile": struct {
		scriptFile
		TaskID       string `json:"task_id"`
		TaskRevision int64  `json:"task_revision"`
	}{}, "Operation": operations.Receipt{}, "Event": operations.Event{}, "FilePreview": operations.Preview{}, "FileCreatePreview": operations.Preview{}, "DirectoryCreatePreview": operations.Preview{}, "ConfigPreview": operations.Preview{}, "DirectoryCreateResult": files.DirectoryCreateResult{}, "ReconcileResult": files.ReconcileResult{}} {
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
		if schema["additionalProperties"] != false || len(fields) != len(properties) {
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
	update := schemas["FileUpdate"].(map[string]any)
	if update["additionalProperties"] != false || len(update["required"].([]any)) != 3 || len(update["properties"].(map[string]any)) != 4 {
		t.Fatal("strict update input shape drift")
	}
	jobProperties := schemas["JobSubmission"].(map[string]any)["properties"].(map[string]any)["job"].(map[string]any)["properties"].(map[string]any)
	progress := jobProperties["progress"].(map[string]any)
	result := jobProperties["result"].(map[string]any)
	if progress["oneOf"] != nil || progress["anyOf"] == nil || result["oneOf"] != nil || result["anyOf"] == nil {
		t.Fatal("job data schema alternatives overlap or omit repository shapes")
	}
	if !strings.Contains(schemas["Path"].(map[string]any)["description"].(string), ".fls-repo-") {
		t.Fatal("internal repository staging paths are not documented as reserved")
	}
	write := paths["/scripts/file"].(map[string]any)["put"].(map[string]any)
	if len(write["parameters"].([]any)) != 3 || write["responses"].(map[string]any)["202"] == nil {
		t.Fatal("write identity or unknown contract omitted")
	}
	create := paths["/scripts/file"].(map[string]any)["post"].(map[string]any)
	createInput := schemas["FileCreate"].(map[string]any)
	if len(create["parameters"].([]any)) != 3 || create["responses"].(map[string]any)["202"] == nil || createInput["additionalProperties"] != false || len(createInput["required"].([]any)) != 2 || len(createInput["properties"].(map[string]any)) != 3 {
		t.Fatal("strict creation identity/input/unknown contract drift")
	}
	directory := paths["/scripts/directory"].(map[string]any)["post"].(map[string]any)
	directoryInput := schemas["DirectoryCreate"].(map[string]any)
	if len(directory["parameters"].([]any)) != 3 || directory["responses"].(map[string]any)["202"] == nil || directoryInput["additionalProperties"] != false || len(directoryInput["required"].([]any)) != 1 || len(directoryInput["properties"].(map[string]any)) != 2 {
		t.Fatal("strict directory creation identity/input/unknown contract drift")
	}
	encodedCreate, _ := json.Marshal(files.CreateFileResult{Path: "created.py", Kind: "file", Outcome: files.UpdateApplied, Version: strings.Repeat("a", 64)})
	var createFields map[string]any
	json.Unmarshal(encodedCreate, &createFields)
	if len(createFields) != len(schemas["CreateFileResult"].(map[string]any)["properties"].(map[string]any)) {
		t.Fatal("creation result fields drift")
	}
	configWrite := paths["/tasks/{id}/config-file"].(map[string]any)["put"].(map[string]any)
	configInput := schemas["ConfigUpdate"].(map[string]any)
	if len(configWrite["parameters"].([]any)) != 4 || configWrite["parameters"].([]any)[0].(map[string]any)["name"] != "id" || configWrite["responses"].(map[string]any)["202"] == nil || configInput["additionalProperties"] != false || len(configInput["required"].([]any)) != 3 || len(configInput["properties"].(map[string]any)) != 4 {
		t.Fatal("strict configuration write contract drift")
	}
	preview := paths["/operations/preview"].(map[string]any)["post"].(map[string]any)
	if preview["responses"].(map[string]any)["404"] == nil {
		t.Fatal("missing task configuration preview status omitted")
	}
	encoded, _ := json.Marshal(files.WriteResult{Path: "content", BeforeVersion: strings.Repeat("a", 64), AfterVersion: strings.Repeat("b", 64), Outcome: files.UpdateApplied})
	var resultFields map[string]any
	json.Unmarshal(encoded, &resultFields)
	if len(resultFields) != len(schemas["WriteResult"].(map[string]any)["properties"].(map[string]any)) {
		t.Fatal("write result fields drift")
	}
	encoded, _ = json.Marshal(files.WriteResult{Path: "content", BeforeVersion: strings.Repeat("a", 64), AfterVersion: strings.Repeat("b", 64), Outcome: files.UpdateApplied, TaskID: "task-config", TaskRevision: 1})
	json.Unmarshal(encoded, &resultFields)
	if len(resultFields) != len(schemas["ConfigWriteResult"].(map[string]any)["properties"].(map[string]any)) {
		t.Fatal("bound result fields drift")
	}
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
