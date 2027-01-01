package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/subscriptions"
)

func TestSubscriptionsOpenAPIContractMatchesRoutesAndModels(t *testing.T) {
	data, err := os.ReadFile("../../docs/subscriptions-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid subscriptions OpenAPI document", err)
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok || len(paths) != 4 {
		t.Fatal("subscriptions OpenAPI route set drift")
	}
	for path, methods := range map[string]map[string]string{
		"/subscriptions":            {"get": "listSubscriptions", "post": "createSubscription"},
		"/subscriptions/{id}":       {"get": "getSubscription", "put": "updateSubscription", "delete": "deleteSubscription"},
		"/subscriptions/{id}/tasks": {"get": "listSubscriptionTasks"},
		"/subscriptions/{id}/sync":  {"post": "syncSubscription"},
	} {
		route, ok := paths[path].(map[string]any)
		extra := 0
		if strings.HasPrefix(path, "/subscriptions/{id}") {
			extra = 1
			if _, ok := route["parameters"]; !ok {
				t.Fatal("subscription path parameter missing", path)
			}
		}
		if !ok || len(route) != len(methods)+extra {
			t.Fatal("missing subscription route", path)
		}
		for method, id := range methods {
			operation, ok := route[method].(map[string]any)
			if !ok || operation["operationId"] != id {
				t.Fatal("subscription route contract drift", path, method)
			}
			if method == "post" || method == "put" || method == "delete" {
				if operation["requestBody"].(map[string]any)["required"] != true {
					t.Fatal("subscription write body must be required", path)
				}
			}
		}
	}
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("subscription authentication contract drift")
	}
	walkDependencyReferences(t, document, document)
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	// SubscriptionUpdate must cover every input field plus revision.
	update := schemas["SubscriptionUpdate"].(map[string]any)
	updateRequired := update["allOf"].([]any)[1].(map[string]any)["required"].([]any)
	if len(updateRequired) != 1 || updateRequired[0] != "revision" {
		t.Fatal("subscription update must require revision only")
	}
	inputFields := map[string]json.RawMessage{}
	encodedInput, err := json.Marshal(subscriptions.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encodedInput, &inputFields); err != nil {
		t.Fatal(err)
	}
	inputProperties := schemas["SubscriptionInput"].(map[string]any)["properties"].(map[string]any)
	if len(inputFields) != len(inputProperties) {
		t.Fatal("subscription input schema fields drift", len(inputFields), len(inputProperties))
	}
	for field := range inputFields {
		if inputProperties[field] == nil {
			t.Fatal("undocumented subscription input field", field)
		}
	}
	for name, value := range map[string]any{
		"Subscription":     subscriptions.Subscription{},
		"SubscriptionPage": subscriptions.Page{},
		"ManagedTask":      subscriptions.ManagedTask{},
		"ManagedTaskList":  map[string]any{"items": []subscriptions.ManagedTask{}, "total": 0},
		"Operation":        operations.Receipt{},
	} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		schema, ok := schemas[name].(map[string]any)
		if !ok {
			t.Fatal("missing subscription schema", name)
		}
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatal("missing subscription schema properties", name)
		}
		if len(fields) != len(properties) {
			t.Fatal("subscription schema fields drift", name, len(fields), len(properties))
		}
		for field := range fields {
			if properties[field] == nil {
				t.Fatal("undocumented subscription field", name, field)
			}
		}
	}
}
