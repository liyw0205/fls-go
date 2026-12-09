package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestVersionAndUnsupportedCommands(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run([]string{"version", "--json"}, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	var value map[string]any
	if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["version"] == "" {
		t.Fatal(out.String(), err)
	}
	for _, action := range []string{"service"} {
		if code := run([]string{action}, &out, &stderr); code != 4 {
			t.Errorf("%s claimed availability: %d", action, code)
		}
	}
	for _, action := range []string{"install", "update", "uninstall"} {
		if code := run([]string{action}, &out, &stderr); code != 2 {
			t.Errorf("%s accepted missing input or confirmation: %d", action, code)
		}
	}
	if code := run([]string{"version", "--invalid"}, &out, &stderr); code != 2 {
		t.Fatal("accepted invalid argument")
	}
}

func TestManagementJSONFailures(t *testing.T) {
	for _, item := range []struct {
		args  []string
		code  int
		state string
	}{
		{[]string{"install", "--unknown", "--json"}, 2, "failed"},
		{[]string{"install", "--package-dir", "synthetic", "--system", "--json"}, 4, "unsupported"},
		{[]string{"update", "--package-dir", "synthetic", "--json"}, 2, "failed"},
		{[]string{"service", "start", "--json"}, 4, "unsupported"},
	} {
		var out, stderr bytes.Buffer
		if code := run(item.args, &out, &stderr); code != item.code {
			t.Fatal(item, code, stderr.String())
		}
		var value map[string]any
		if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["state"] != item.state || value["action"] != item.args[0] {
			t.Fatal(out.String(), err)
		}
	}
}
