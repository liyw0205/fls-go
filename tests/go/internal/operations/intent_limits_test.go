package operations

import (
	"bytes"
	"testing"
)

func TestValidateObjectLimitKeepsGenericLimitAndStrictParsing(t *testing.T) {
	data := append([]byte(`{"text":"`), bytes.Repeat([]byte{'x'}, MaxJSON)...)
	data = append(data, []byte(`"}`)...)
	if ValidateObject(data) == nil || ValidateObjectLimit(data, len(data)) != nil || ValidateObjectLimit(data, len(data)-1) == nil {
		t.Fatal("action-specific limit changed generic JSON bounds")
	}
	for _, bad := range [][]byte{[]byte(`{"x":1,"x":2}`), []byte(`{} {}`), []byte(`[]`), []byte(`{"x":{ "a":1,"a":2}}`), []byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}} {
		if ValidateObjectLimit(bad, 16*MaxJSON) == nil {
			t.Fatalf("non-strict JSON accepted: %q", bad)
		}
	}
}
