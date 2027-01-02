package subscriptions

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"fls-go/internal/scheduler"
)

func TestNormalizeRepositoryCronMapsQinglongWeekdays(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		expected string
	}{
		{"daily unchanged", "0 0 8 * * *", "0 0 8 * * *"},
		{"five fields kept as written", "0 8 * * *", "0 8 * * *"},
		{"five fields sunday mapped", "0 8 * * 0", "0 8 * * 6"},
		{"standard sunday zero", "0 0 8 * * 0", "0 0 8 * * 6"},
		{"quartz sunday seven", "0 0 8 * * 7", "0 0 8 * * 6"},
		{"weekday range", "0 0 8 * * 1-5", "0 0 8 * * 0,1,2,3,4"},
		{"wrapped range", "0 0 8 * * 6-1", "0 0 8 * * 5,6,0"},
		{"step over week", "0 0 8 * * */2", "0 0 8 * * 6,1,3,5"},
		{"question in weekday", "0 0 1 * * ?", "0 0 1 * * *"},
		{"question in day of month", "0 10 1 ? * *", "0 10 1 * * *"},
		{"quartz year dropped", "0 0 2 1 * ? *", "0 0 2 1 * *"},
		{"names untouched", "0 30 3 ? * MON-FRI", "0 30 3 * * MON-FRI"},
		{"list of names", "0 0 5 * * SAT,SUN", "0 0 5 * * SAT,SUN"},
		{"whole week with Sunday aliases", "0 5 * * 0-7", "0 5 * * *"},
		{"mixed weekday list", "0 6 * * MON,5", "0 6 * * 0,4"},
		{"range ending on Sunday", "0 6 * * 5-7", "0 6 * * 4,5,6"},
		{"monday maps to panel zero", "0 0 8 * * 1", "0 0 8 * * 0"},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			got := normalizeRepositoryCron(item.input)
			if got != item.expected {
				t.Fatalf("normalizeRepositoryCron(%q) = %q, want %q", item.input, got, item.expected)
			}
			if err := scheduler.Validate(got, time.UTC); err != nil {
				t.Fatalf("normalized expression %q rejected by scheduler: %v", got, err)
			}
		})
	}
}

func TestSanitizePanelCronKeepsPanelWeekdays(t *testing.T) {
	// The subscription's own schedule keeps the panel's Monday=0 convention so
	// existing subscriptions do not silently move to another day.
	if got := sanitizePanelCron("0 0 8 * * 1"); got != "0 0 8 * * 1" {
		t.Fatalf("panel weekday was remapped: %q", got)
	}
	if got := sanitizePanelCron("0 0 1 * * ?"); got != "0 0 1 * * *" {
		t.Fatalf("question mark was kept: %q", got)
	}
	if got := sanitizePanelCron("0 0 2 1 * ? *"); got != "0 0 2 1 * *" {
		t.Fatalf("year field was kept: %q", got)
	}
	if got := sanitizePanelCron(""); got != "" {
		t.Fatalf("empty cron changed: %q", got)
	}
}

func TestParseScriptHeaderReadsLeadingCommentsOnly(t *testing.T) {
	python := "#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\n# 任务名称: 每日签到\n# 定时规则: 0 0 9 * * *\nimport os\n\nCRON = \"0 0 1 1 1 1\"\n"
	name, cron := parseScriptHeader([]byte(python))
	if name != "每日签到" || cron != "0 0 9 * * *" {
		t.Fatalf("python header: name=%q cron=%q", name, cron)
	}
	javascript := "/**\n * name: demo task\n * cron: 0 30 2 * * *\n */\nconst x = 1; // cron: 0 0 1 1 1\n"
	name, cron = parseScriptHeader([]byte(javascript))
	if name != "demo task" || cron != "0 30 2 * * *" {
		t.Fatalf("javascript header: name=%q cron=%q", name, cron)
	}
	plain := "print('no declarations here')\n# cron: 0 0 8 * * *\n"
	name, cron = parseScriptHeader([]byte(plain))
	if name != "" || cron != "" {
		t.Fatalf("declaration read from code region: name=%q cron=%q", name, cron)
	}
	docstring := strings.Repeat("'", 3) + "\n任务名称：文档串任务\n定时规则：0 15 7 * * *\n" + strings.Repeat("'", 3) + "\nprint(1)\n"
	name, cron = parseScriptHeader([]byte(docstring))
	if name != "文档串任务" || cron != "0 15 7 * * *" {
		t.Fatalf("docstring header: name=%q cron=%q", name, cron)
	}
	shebang := "#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\n# name: shebang task\n# cron: 0 0 6 * * *\nimport sys\n"
	name, cron = parseScriptHeader([]byte(shebang))
	if name != "shebang task" || cron != "0 0 6 * * *" {
		t.Fatalf("shebang header: name=%q cron=%q", name, cron)
	}
}

func TestParseQinglongDeclarationsAlignsParallelArrays(t *testing.T) {
	python := []byte("# sample_task.py\n" +
		"task_name = ['签到 A', '签到 B']\n" +
		"task_cron = ['0 0 8 * * 1', '0 30 9 * * *']\n" +
		"task_command = ['checkin_a.py', 'task checkin_b.py --fast']\n" +
		"task_category = ['daily', '']\n")
	tasks := parseQinglongDeclarations(python, "sample_task.py")
	if len(tasks) != 2 {
		t.Fatalf("python declarations: %+v", tasks)
	}
	if tasks[0].Name != "签到 A" || tasks[0].Command != "checkin_a.py" || tasks[0].Cron != "0 0 8 * * 1" || tasks[0].Remark != "daily" {
		t.Fatalf("first declared task: %+v", tasks[0])
	}
	if tasks[1].Name != "签到 B" || tasks[1].Command != "task checkin_b.py --fast" || tasks[1].Cron != "0 30 9 * * *" {
		t.Fatalf("second declared task: %+v", tasks[1])
	}

	javascript := []byte("const taskname = ['js task'];\nconst taskcron = ['0 0 6 * * 0'];\nconst taskcommand = ['run.js'];\n")
	tasks = parseQinglongDeclarations(javascript, "sample.js")
	if len(tasks) != 1 || tasks[0].Name != "js task" || tasks[0].Command != "run.js" || tasks[0].Cron != "0 0 6 * * 0" {
		t.Fatalf("javascript declarations: %+v", tasks)
	}

	// Commands fall back to the declared name, and names fall back to the script.
	sparse := []byte("taskcron = ['0 0 7 * * *']\ntaskcommand = ['only_script.py']\n")
	tasks = parseQinglongDeclarations(sparse, "sample_task.py")
	if len(tasks) != 1 || tasks[0].Name != "only_script" || tasks[0].Cron != "0 0 7 * * *" {
		t.Fatalf("sparse declarations: %+v", tasks)
	}
}

func TestDeclaredCommandAnchorsToTargetDirectory(t *testing.T) {
	if got := declaredCommand("./checkin.py", "demo", "/data/scripts"); got != "task demo/checkin.py" {
		t.Fatalf("bare script name: %q", got)
	}
	if got := declaredCommand("python3 run.py --all", "demo", "/data/scripts"); got != "cd '/data/scripts/demo' || exit 1\npython3 run.py --all" {
		t.Fatalf("command with arguments: %q", got)
	}
	if got := declaredCommand("  ", "demo", "/data/scripts"); got != "" {
		t.Fatalf("blank command: %q", got)
	}
}

func TestNormalizeInputAcceptsQinglongSubscriptionCron(t *testing.T) {
	input, err := normalizeInput(Input{
		Name: "demo", RepositoryURL: "https://example.test/r.git", TargetDir: "demo",
		Cron: "0 0 1 * * ?", Dependence: "notify|utils", Extensions: "py",
	})
	if err != nil {
		t.Fatalf("normalizeInput: %v", err)
	}
	if input.Cron != "0 0 1 * * *" {
		t.Fatalf("subscription cron: %q", input.Cron)
	}
	if input.Dependence != "notify|utils" {
		t.Fatalf("dependence kept: %q", input.Dependence)
	}
	if _, err := normalizeInput(Input{Name: "demo", RepositoryURL: "https://example.test/r.git", TargetDir: "demo", Dependence: "([unclosed"}); err != ErrInvalid {
		t.Fatalf("invalid dependence accepted: %v", err)
	}
}

func TestFilterLabelsMatchQinglongPathPatterns(t *testing.T) {
	scanned := discoveredTask{Name: "checkin_b", Command: "task demo/scripts/checkin_b.py", SourceFile: "demo/scripts/checkin_b.py"}
	labels := filterLabels(scanned, "demo/scripts")
	if !matchesFilter(labels, regexp.MustCompile(`^checkin_b\.py$`), nil) {
		t.Fatalf("anchored repository path did not match: %+v", labels)
	}
	if matchesFilter(labels, nil, regexp.MustCompile("checkin_b")) {
		t.Fatal("blacklist keyword did not match")
	}
	nested := discoveredTask{Name: "glados", Command: "task demo/scripts/GLaDOS/GLaDOS.py", SourceFile: "demo/scripts/GLaDOS/GLaDOS.py"}
	if !matchesPattern(filterLabels(nested, "demo/scripts"), regexp.MustCompile(`^(GLaDOS/GLaDOS)\.py$`)) {
		t.Fatalf("nested repository path did not match: %+v", filterLabels(nested, "demo/scripts"))
	}
	declared := discoveredTask{Name: "签到 A", Command: "task demo/scripts/checkin_a.py", SourceFile: "sample_task.py"}
	if !matchesPattern(filterLabels(declared, "demo/scripts"), regexp.MustCompile(`^checkin_a\.py$`)) {
		t.Fatalf("declared script path did not match: %+v", filterLabels(declared, "demo/scripts"))
	}
	// The task name is still matched so existing panel-style filters keep working.
	if !matchesFilter(labels, regexp.MustCompile("checkin"), nil) {
		t.Fatalf("name filter stopped matching: %+v", labels)
	}
}
