package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/chrootenv"
)

func TestChrootEnvOpenAPIContractMatchesRoutesAndModels(t *testing.T) {
	data, err := os.ReadFile("../../docs/chroot-env-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil || document["openapi"] != "3.1.0" {
		t.Fatal("invalid chroot-env OpenAPI document", err)
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok || len(paths) != 2 {
		t.Fatal("chroot-env OpenAPI route set drift")
	}
	for path, pair := range map[string][2]string{
		"/chroot-env": {"get", "getChrootEnv"}, "/chroot-env/prepare": {"post", "prepareChrootEnv"},
	} {
		route, ok := paths[path].(map[string]any)
		if !ok || len(route) != 1 {
			t.Fatal("missing chroot-env route", path)
		}
		operation, ok := route[pair[0]].(map[string]any)
		if !ok || operation["operationId"] != pair[1] {
			t.Fatal("chroot-env route contract drift", path)
		}
		if pair[0] == "post" && operation["requestBody"].(map[string]any)["required"] != true {
			t.Fatal("write request body must be required", path)
		}
	}
	if !reflect.DeepEqual(document["security"], []any{map[string]any{"CookieSession": []any{}}, map[string]any{"BearerSession": []any{}}}) {
		t.Fatal("chroot-env authentication contract drift")
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	properties := schemas["ChrootEnvStatus"].(map[string]any)["properties"].(map[string]any)
	// Compare the declared JSON surface (omitempty drops empty values from a
	// sample marshal, so reflect on the tags instead of a marshaled object).
	statusType := reflect.TypeOf(chrootenv.Status{})
	if statusType.NumField() != len(properties) {
		t.Fatalf("chroot-env status schema field drift: go=%d doc=%d", statusType.NumField(), len(properties))
	}
	for index := range statusType.NumField() {
		name := strings.Split(statusType.Field(index).Tag.Get("json"), ",")[0]
		if properties[name] == nil {
			t.Fatal("undocumented chroot-env field", name)
		}
	}
}
