package subscriptions

import (
	"strings"
	"testing"
	"time"

	"fls-go/internal/scheduler"
)

func TestSyncRootDeclarationSuppressesEarlierScannedScript(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "root scripts", map[string]string{
		"a.py":           "# name: Suppressed\n# cron: 0 9 * * 5",
		"b.py":           "# 任务名称：Root\n# 定时规则：0 9 * * 7",
		"sample_task.py": "task_name=['Declared']\ntask_command=['task -m 60 -l a.py now']\ntask_cron=['0 10 * * 1']",
	})
	item := f.create(f.input(fileURL(repo)))
	f.start()
	result := f.syncNow(item.ID)
	if result.Found != 2 || result.Created != 2 || result.Source != "qinglong" || f.taskByName("Root").Cron != "0 9 * * 6" || !strings.HasSuffix(f.taskByName("Declared").Command, "task -m 60 -l demo/a.py now") {
		t.Fatalf("duplicate declaration or incorrect path: %+v", result)
	}
}

func TestSyncHeaderCommentsAndCalendarIntersection(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "scripts", map[string]string{
		"scripts/nested/a.js":    "\ufeff/*\r\nname: Calendar\r\ncron: 0 8 1 * 1\r\n*/\r\nconsole.log('a')\n// cron: 0 8 * * 5",
		"scripts/nested/b.js":    "/* name: Sunday */\n/* cron: 0 9 * * 7 */\nconst foo = 1;",
		"scripts/nested/c.py":    "\"\"\"name: Mixed\ncron: 0 6 * * MON,5\"\"\"\nprint(1)",
		"scripts/nested/d.py":    "print(1)\n# cron: 0 8 * * 0\n",
		"scripts/nested/omit.js": "// name: ignored",
		"scripts/unrelated.py":   "pass",
	})
	in := f.input(fileURL(repo))
	in.Whitelist, in.Blacklist, in.Extensions = `^nested/`, `^nested/omit\.js$`, "js,py"
	item := f.create(in)
	f.start()
	result := f.syncNow(item.ID)
	if result.Found != 6 || result.Created != 4 || result.Skipped != 2 {
		t.Fatalf("filters: %+v", result)
	}
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, want := range map[string]time.Time{
		"Calendar": time.Date(2027, 2, 1, 8, 0, 0, 0, time.UTC),
		"Sunday":   time.Date(2027, 1, 3, 9, 0, 0, 0, time.UTC),
		"Mixed":    time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC),
	} {
		task := f.taskByName(name)
		next, err := scheduler.Next(task.Cron, start, time.UTC)
		if err != nil || !next.Equal(want) {
			t.Fatalf("%s (%q): got %v, want %v: %v", name, task.Cron, next, want, err)
		}
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "Calendar") || f.taskByName("d").Cron != "" {
		t.Fatalf("calendar warning: %+v", result)
	}
	if second := f.syncNow(item.ID); second.Unchanged != 4 || second.Created != 0 || len(f.managed(item.ID)) != 4 {
		t.Fatalf("duplicate: %+v", second)
	}
}

func TestSyncTaskListAnchorsAtItsOwnDirectory(t *testing.T) {
	for _, tt := range []struct{ name, dir string }{{"root", ""}, {"nested", "scripts/team/"}} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			repo := newRepo(t)
			files := map[string]string{
				"scripts/ignored.py":  "pass",
				tt.dir + "tasks.json": `[{"name":"Listed","command":"task work.py","config_path":"work.json"}]`,
				tt.dir + "work.py":    "# name: Not a second task",
			}
			if tt.dir == "" {
				files["scripts/tasks.json"] = `[{"name":"Lower priority","command":"task ignored.py"}]`
			}
			commitRepo(t, repo, "layout", files)
			item := f.create(f.input(fileURL(repo)))
			f.start()
			result := f.syncNow(item.ID)
			if result.Source != "tasks_json" || result.Created != 1 || result.Found != 1 {
				t.Fatalf("discovery: %+v", result)
			}
			task := f.taskByName("Listed")
			base := "demo/" + tt.dir
			if !strings.HasSuffix(task.Command, "task "+base+"work.py") || task.ConfigPath == nil || *task.ConfigPath != base+"work.json" || f.managed(item.ID)[0].SourceFile != base+"tasks.json" {
				t.Fatalf("anchoring: %+v", task)
			}
		})
	}
}
