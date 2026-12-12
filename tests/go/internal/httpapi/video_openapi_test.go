package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestVideoOpenAPIReferencesRoutesAndFields(t *testing.T) {
	data, err := os.ReadFile("../../docs/video-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document["openapi"] != "3.1.0" {
		t.Fatal("version")
	}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if reference, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(reference, "#/") {
					t.Fatal("external ref")
				}
				var target any = document
				for _, part := range strings.Split(reference[2:], "/") {
					mapping, ok := target.(map[string]any)
					if !ok || mapping[part] == nil {
						t.Fatal("unresolved ref", reference)
					}
					target = mapping[part]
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
	want := map[string][]string{"/video/sources": {"get"}, "/video/favorites": {"get", "post"}, "/video/favorites/{id}": {"get", "put", "delete"}}
	if len(paths) != len(want) {
		t.Fatal("path drift")
	}
	ids := map[string]bool{}
	for path, methods := range want {
		entry, ok := paths[path].(map[string]any)
		if !ok {
			t.Fatal(path)
		}
		for _, method := range methods {
			operation, ok := entry[method].(map[string]any)
			if !ok {
				t.Fatal(path, method)
			}
			id, _ := operation["operationId"].(string)
			if id == "" || ids[id] {
				t.Fatal("operationID")
			}
			ids[id] = true
		}
	}
	handler := videoRouterTest(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/video/sources", "", writeHeaders(token, 1001))
	assertAuthCode(t, response, 200, "")
	var body struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	source := schemas["Source"].(map[string]any)["properties"].(map[string]any)
	keys := func(value map[string]any) []string {
		names := []string{}
		for name := range value {
			names = append(names, name)
		}
		sort.Strings(names)
		return names
	}
	if len(body.Data.Items) != 1 || !reflect.DeepEqual(keys(source), keys(body.Data.Items[0])) {
		t.Fatal("source fields")
	}
	for name, schema := range source {
		if body.Data.Items[0][name] != schema.(map[string]any)["const"] {
			t.Fatal("source capabilities", name)
		}
	}
}
