package httpapi

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestOnboardingOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/onboarding-openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	paths := document["paths"].(map[string]any)
	if len(paths) != 1 {
		t.Fatal("onboarding API paths drift")
	}
	path := paths["/onboarding"].(map[string]any)
	if len(path) != 2 || path["get"] == nil || path["put"] == nil {
		t.Fatal("onboarding API methods drift")
	}
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if reference, ok := node["$ref"].(string); ok {
				if !strings.HasPrefix(reference, "#/") {
					t.Fatalf("external reference: %s", reference)
				}
				var target any = document
				for _, part := range strings.Split(reference[2:], "/") {
					object, ok := target.(map[string]any)
					if !ok || object[part] == nil {
						t.Fatalf("unresolved reference: %s", reference)
					}
					target = object[part]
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
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	keys := func(value map[string]any) []string {
		result := make([]string, 0, len(value))
		for key := range value {
			result = append(result, key)
		}
		sort.Strings(result)
		return result
	}
	state := schemas["OnboardingState"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(state), []string{"bots", "complete", "next_step", "notification", "revision"}) {
		t.Fatal("onboarding response schema drift")
	}
	input := schemas["SkipOnboardingStep"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(input), []string{"action", "revision", "step"}) {
		t.Fatal("onboarding request schema drift")
	}
	configured := schemas["ConfigureNotificationStep"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(configured), []string{"action", "configuration", "revision", "step"}) {
		t.Fatal("notification confirmation schema drift")
	}
	evidence := schemas["NotificationConfiguration"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(evidence), []string{"channel_id", "channel_revision", "delivery_id", "delivery_version"}) {
		t.Fatal("confirmation evidence schema drift")
	}
	botInput := schemas["ConfigureBotStep"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(botInput), []string{"action", "configuration", "revision", "step"}) || botInput["step"].(map[string]any)["const"] != "bots" {
		t.Fatal("Bot confirmation request schema drift")
	}
	botEvidence := schemas["BotConfiguration"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(botEvidence), []string{"binding_id", "bot_revision", "kind", "test_id", "test_version"}) {
		t.Fatal("Bot confirmation evidence schema drift")
	}
	botStep := schemas["BotStep"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(keys(botStep), []string{"configuration", "configuration_available", "status"}) || botStep["configuration_available"].(map[string]any)["type"] != "boolean" {
		t.Fatal("Bot configured state schema drift")
	}
}
