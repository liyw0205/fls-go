package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func accountContract(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document["openapi"] != "3.1.0" {
		t.Fatal("account contract must use OpenAPI 3.1")
	}
	return document
}

func TestAccountOpenAPIReferencesAndRoutes(t *testing.T) {
	document := accountContract(t)
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if reference, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(reference, "#/") {
					t.Fatalf("nonlocal contract reference: %s", reference)
				}
				var target any = document
				for _, name := range strings.Split(reference[2:], "/") {
					part, ok := target.(map[string]any)
					if !ok || part[name] == nil {
						t.Fatalf("unresolved reference: %s", reference)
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
	paths := document["paths"].(map[string]any)
	want := map[string][]string{
		"/auth/setup": {"get", "post"}, "/auth/login": {"post"}, "/auth/verify": {"post"},
		"/auth/resend-code": {"post"}, "/auth/session": {"get"}, "/auth/logout": {"post"},
		"/settings/auth": {"get"}, "/settings/password": {"post"},
	}
	if len(paths) != len(want) {
		t.Fatal("authentication subset route drift")
	}
	ids := make(map[string]bool)
	for path, methods := range want {
		entry, ok := paths[path].(map[string]any)
		if !ok || len(entry) != len(methods) {
			t.Fatal("contract route drift", path)
		}
		for _, method := range methods {
			operation, ok := entry[method].(map[string]any)
			if !ok {
				t.Fatal("missing contract method", path, method)
			}
			id, _ := operation["operationId"].(string)
			if id == "" || ids[id] {
				t.Fatal("invalid operation ID", path, method)
			}
			ids[id] = true
		}
	}
}

func TestAccountOpenAPIFieldsMatchHTTP(t *testing.T) {
	document := accountContract(t)
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	fields := func(value map[string]any) []string {
		var names []string
		for name := range value {
			names = append(names, name)
		}
		sort.Strings(names)
		return names
	}
	check := func(name string, body []byte) {
		t.Helper()
		var response struct {
			OK   bool           `json:"ok"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &response); err != nil || !response.OK {
			t.Fatal("invalid response", err)
		}
		schema := schemas[name].(map[string]any)
		if !reflect.DeepEqual(fields(response.Data), fields(schema["properties"].(map[string]any))) {
			t.Fatal("response fields drift", name)
		}
		for _, required := range schema["required"].([]any) {
			if _, ok := response.Data[required.(string)]; !ok {
				t.Fatal("missing required response field", name, required)
			}
		}
	}
	for name, expected := range map[string][]string{
		"AccountCredentials": {"password", "username"},
		"LoginRequest":       {"mode", "password", "remember", "username"},
		"PasswordChange":     {"code", "current_password", "new_password", "revision"},
	} {
		schema := schemas[name].(map[string]any)
		if schema["additionalProperties"] != false || !reflect.DeepEqual(fields(schema["properties"].(map[string]any)), expected) {
			t.Fatal("request fields drift", name)
		}
	}
	handler, _ := authRouterTest(t, false)
	w := authRequest(t, handler, "GET", "http://example.test/api/v1/auth/setup", "", nil)
	assertAuthCode(t, w, 200, "")
	check("SetupStatus", w.Body.Bytes())
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/auth/setup", `{"username":"admin","password":"`+apiCredential+`"}`, nil)
	assertAuthCode(t, w, 201, "")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	w = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, w, 200, "")
	check("Session", w.Body.Bytes())
	w = authRequest(t, handler, "GET", "http://example.test/api/v1/settings/auth", "", headers)
	assertAuthCode(t, w, 200, "")
	check("AuthState", w.Body.Bytes())
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/settings/password", `{"current_password":"`+apiCredential+`","new_password":"new-password","revision":1}`, headers)
	assertAuthCode(t, w, 200, "")
	w = authRequest(t, handler, "GET", "http://example.test/api/v1/auth/session", "", headers)
	assertAuthCode(t, w, 401, "unauthenticated")
}
