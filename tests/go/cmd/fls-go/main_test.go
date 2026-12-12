package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestVersionCLI(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run(context.Background(), []string{"version", "--json"}, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	var value map[string]any
	if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["version"] == "" {
		t.Fatal(out.String(), err)
	}
	for _, args := range [][]string{{"unknown"}, {"version", "--garbage"}, {"serve", "--unknown"}} {
		if code := run(context.Background(), args, &out, &stderr); code != 2 {
			t.Errorf("%q: %d", args, code)
		}
	}
}
