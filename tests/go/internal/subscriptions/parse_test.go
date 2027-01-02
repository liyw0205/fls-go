package subscriptions

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTasksJSONHandlesSupportedFormats(t *testing.T) {
	scriptsAbs := filepath.Join("/srv", "fls", "scripts")
	base := "demo/scripts"
	array := []byte(`[{"name":"Check A","command":"task a.py","cron":"0 6 * * *","remark":"first","config_path":"config.json"},{"name":"","command":"missing name"},{"name":"Check B","command":"task ./b.py --fast","schedule":"*/5 * * * *"}]`)
	items, err := parseTasksJSON(array, base, scriptsAbs)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 valid tasks, got %d: %+v", len(items), items)
	}
	first := items[0]
	if first.Name != "Check A" || first.Remark != "first" || first.Cron != "0 6 * * *" {
		t.Fatalf("unexpected first task: %+v", first)
	}
	wantPrefix := "cd '" + filepath.Join(scriptsAbs, filepath.FromSlash(base)) + "' || exit 1\n"
	if first.Command != wantPrefix+"task demo/scripts/a.py" {
		t.Fatalf("command = %q, want %q", first.Command, wantPrefix+"task demo/scripts/a.py")
	}
	if first.ConfigPath != "demo/scripts/config.json" || first.SourceFile != "demo/scripts/tasks.json" {
		t.Fatalf("unexpected paths: %+v", first)
	}
	if items[1].Cron != "*/5 * * * *" || !strings.HasSuffix(items[1].Command, "task demo/scripts/b.py --fast") {
		t.Fatalf("unexpected second task: %+v", items[1])
	}

	wrapped := []byte(`{"tasks":[{"name":"Root","command":"python3 root.py","config_path":"config.json"}]}`)
	rootItems, err := parseTasksJSON(wrapped, "", scriptsAbs)
	if err != nil || len(rootItems) != 1 {
		t.Fatalf("wrapped parse: %+v %v", rootItems, err)
	}
	if rootItems[0].SourceFile != "tasks.json" || rootItems[0].ConfigPath != "config.json" {
		t.Fatalf("root base paths: %+v", rootItems[0])
	}
	if rootItems[0].Command != "cd '"+scriptsAbs+"' || exit 1\npython3 root.py" {
		t.Fatalf("root command: %q", rootItems[0].Command)
	}

	legacy := []byte(`{"task_cron":[{"name":"Legacy","command":"node legacy.js","enabled":false}]}`)
	legacyItems, err := parseTasksJSON(legacy, base, scriptsAbs)
	if err != nil || len(legacyItems) != 1 || legacyItems[0].Name != "Legacy" {
		t.Fatalf("legacy parse: %+v %v", legacyItems, err)
	}
	if legacyItems[0].Enabled == nil || *legacyItems[0].Enabled {
		t.Fatalf("legacy enabled flag lost: %+v", legacyItems[0])
	}

	single := []byte(`{"task_cron":"python3 only.py"}`)
	singleItems, err := parseTasksJSON(single, base, scriptsAbs)
	if err != nil || len(singleItems) != 1 || !strings.HasSuffix(singleItems[0].Command, "python3 only.py") {
		t.Fatalf("string task_cron parse: %+v %v", singleItems, err)
	}

	if items, err := parseTasksJSON([]byte("  "), base, scriptsAbs); err != nil || len(items) != 0 {
		t.Fatalf("empty input should be ignored: %v", err)
	}
	if _, err := parseTasksJSON([]byte("not json"), base, scriptsAbs); err == nil {
		t.Fatal("invalid JSON should fail")
	}
	if _, err := parseTasksJSON([]byte(`{"tasks":"oops"}`), base, scriptsAbs); err == nil {
		t.Fatal("unexpected tasks scalar should fail")
	}
}

func TestPrefixTaskPathsLeavesPrefixedAndOtherLinesAlone(t *testing.T) {
	input := "cd checkbox || exit 1\ntask a.py\ntask ./tools/b.py --flag\ntask demo/scripts/done.py\npython3 c.py"
	got := prefixTaskPaths(input, "demo/scripts")
	want := "cd checkbox || exit 1\ntask demo/scripts/a.py\ntask demo/scripts/tools/b.py --flag\ntask demo/scripts/done.py\npython3 c.py"
	if got != want {
		t.Fatalf("prefixTaskPaths = %q, want %q", got, want)
	}
	if unchanged := prefixTaskPaths("python3 a.py", ""); unchanged != "python3 a.py" {
		t.Fatalf("empty base changed command: %q", unchanged)
	}
}

func TestScanRepositoryFiltersExtensionsAndSkippedDirectories(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("run.sh", "#!/bin/sh\n")
	write("sub/calc.py", "print(1)\n")
	write("notes.md", "# doc\n")
	write("node_modules/pkg/index.js", "module.exports = 1\n")
	write(".git/hooks/pre-commit.sh", "#!/bin/sh\n")
	write("docs/example.py", "print(1)\n")
	items, _, err := scanRepository(t.Context(), root, "demo/scripts", root, extensionSet("py,sh"))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 scripts, got %+v", items)
	}
	if items[0].Name != "run" || items[0].Command != "task demo/scripts/run.sh" || items[0].SourceFile != "demo/scripts/run.sh" {
		t.Fatalf("unexpected run task: %+v", items[0])
	}
	if items[1].Name != "calc" || items[1].Command != "task demo/scripts/sub/calc.py" || items[1].SourceFile != "demo/scripts/sub/calc.py" {
		t.Fatalf("unexpected calc task: %+v", items[1])
	}
}

func TestNormalizeExtensions(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", "py,sh,js"},
		{".PY, sh, py", "py,sh"},
		{" js ", "js"},
	} {
		got, err := NormalizeExtensions(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeExtensions(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"py,!bad", "x y", "abcdefghijklmn"} {
		if _, err := NormalizeExtensions(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("NormalizeExtensions(%q) accepted invalid input: %v", bad, err)
		}
	}
}
