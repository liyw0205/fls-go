package operations

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func testIntent() Intent {
	return Intent{Kind: "settings.update", ResourceType: "settings", ResourceID: "panel", Revisions: map[string]int64{"panel": 1}, Options: json.RawMessage(`{"enabled":true,"amount":1}`)}
}

func TestIntentCanonicalOrderAndExactNumbers(t *testing.T) {
	base := testIntent()
	base.Options = json.RawMessage(`{"nested":{"b":null,"a":[true,"value"]},"number":1}`)
	want, err := Digest("admin", base)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{`{"number":1.0,"nested":{"a":[true,"value"],"b":null}}`, `{"number":10e-1,"nested":{"a":[true,"value"],"b":null}}`} {
		base.Options = json.RawMessage(data)
		if got, err := Digest("admin", base); err != nil || got != want {
			t.Fatal("equivalent JSON did not normalize", got, err)
		}
	}
	for _, data := range []string{`{"number":"1","nested":{"a":[true,"value"],"b":null}}`, `{"number":true,"nested":{"a":[true,"value"],"b":null}}`, `{"number":1,"nested":{"a":["value",true],"b":null}}`} {
		base.Options = json.RawMessage(data)
		if got, err := Digest("admin", base); err != nil || got == want {
			t.Fatal("different JSON collapsed", got, err)
		}
	}
	base.Options = json.RawMessage(`{"number":9007199254740992}`)
	first, _ := Digest("admin", base)
	base.Options = json.RawMessage(`{"number":9007199254740993}`)
	second, _ := Digest("admin", base)
	if first == second {
		t.Fatal("large integers lost precision")
	}
}

func TestIntentBindsPrincipalResourcesAndVersions(t *testing.T) {
	want, err := Digest("admin", testIntent())
	if err != nil || !validHex(want, 64) {
		t.Fatal(want, err)
	}
	for _, change := range []func(*Intent){
		func(i *Intent) { i.Kind = "settings.create" },
		func(i *Intent) { i.ResourceType = "task" },
		func(i *Intent) { i.ResourceID = "other" },
		func(i *Intent) { i.Revisions["panel"] = 2 },
		func(i *Intent) { i.Versions = map[string]string{"file": strings.Repeat("a", 64)} },
	} {
		intent := testIntent()
		change(&intent)
		if got, err := Digest("admin", intent); err != nil || got == want {
			t.Fatal("intent component not bound", got, err)
		}
	}
	if got, err := Digest("other", testIntent()); err != nil || got == want {
		t.Fatal("principal not bound", got, err)
	}
	empty := Intent{Kind: "create", ResourceType: "task"}
	first, _ := Digest("admin", empty)
	empty.Options = json.RawMessage(`{}`)
	empty.Revisions = map[string]int64{}
	empty.Versions = map[string]string{}
	if got, err := Digest("admin", empty); err != nil || got != first {
		t.Fatal("empty defaults are not stable", got, err)
	}
}

func TestIntentRejectsAmbiguousAndUnboundedJSON(t *testing.T) {
	for _, data := range []string{`[]`, `null`, `{"x":1,"x":2}`, `{"x":1,"\u0078":2}`, `{"a":{"x":1,"x":2}}`, `{"x":1} {}`, `{"x":1e1000000}`, `{"x":1e-1000000}`, `{"x":` + strings.Repeat("1", 129) + `}`, `{"x":` + strings.Repeat("[", 34) + `0` + strings.Repeat("]", 34) + `}`, `{"x":[` + strings.Repeat("0,", 10000) + `0]}`, `{"x":"` + strings.Repeat("a", MaxJSON) + `"}`, "{\"x\":\"\xff\"}"} {
		intent := testIntent()
		intent.Options = json.RawMessage(data)
		if _, err := Digest("admin", intent); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid JSON accepted", len(data), err)
		}
	}
	for _, value := range []string{"", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32), strings.Repeat("z", 32), strings.Repeat("0", 31) + "\n"} {
		if ValidRequestID(value) {
			t.Fatal("invalid request identity accepted", value)
		}
	}
	for _, change := range []func(*Intent){
		func(i *Intent) { i.Kind = "" },
		func(i *Intent) { i.ResourceType = "Task" },
		func(i *Intent) { i.ResourceID = "bad\x00id" },
		func(i *Intent) { i.Revisions["panel"] = -1 },
		func(i *Intent) { i.Versions = map[string]string{"file": "bad"} },
	} {
		intent := testIntent()
		change(&intent)
		if _, err := Digest("admin", intent); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid intent accepted", err)
		}
	}
}
