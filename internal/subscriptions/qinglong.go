package subscriptions

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"fls-go/internal/scheduler"
	"time"
)

// Qinglong repositories declare scheduled tasks in two ways that the panel also
// accepts: a tasks.json file (handled in pull.go) and declarations next to the
// scripts themselves - either a "sample_task.py"/"sample.js" file with parallel
// taskname/taskcron/taskcommand arrays, or a leading comment block in each
// script that carries name/cron lines. Qinglong and Quartz also write cron
// expressions with a Sunday-first weekday numbering, an optional trailing year
// and "?" placeholders, none of which the panel's scheduler understands, so the
// expressions are normalized before they reach a task.

var (
	qinglongNameKeys     = []string{"task_name", "taskname", "taskName", "任务名称"}
	qinglongCronKeys     = []string{"task_cron", "taskcron", "taskCron", "定时规则"}
	qinglongCommandKeys  = []string{"task_command", "taskcommand", "taskCommand", "task_script", "执行命令"}
	qinglongCategoryKeys = []string{"task_category", "taskcategory", "taskCategory", "任务分类"}
	declarationFile      = regexp.MustCompile(`(?i)^(sample[_-]?task|task[_-]?sample|sample|tasks?_?list)\.(py|js|mjs|cjs|ts|sh)$`)
	headerCommentLimit   = 64
)

// sanitizePanelCron makes a Qinglong-flavoured expression parseable by the
// panel scheduler without changing which days it means: a Quartz year field
// that matches every year is dropped and "?" becomes "*". Numeric weekdays are
// left untouched here because the panel's own convention is Monday=0 and existing
// subscriptions already rely on it.
func sanitizePanelCron(expr string) string {
	fields := strings.Fields(expr)
	if len(fields) == 7 && (fields[6] == "*" || fields[6] == "?") {
		fields = fields[:6]
	}
	for index := range fields {
		if fields[index] == "?" {
			fields[index] = "*"
		}
	}
	return strings.Join(fields, " ")
}

// normalizeRepositoryCron converts a cron expression that comes from repository
// content into the panel's convention. On top of sanitizePanelCron it remaps
// numeric weekdays: Qinglong and Quartz count Sunday as 0 (7 is also Sunday)
// while the panel counts Monday as 0. An expression that cannot be remapped
// safely is returned unchanged so the caller keeps its existing warning path.
func normalizeRepositoryCron(expr string) string {
	expr = sanitizePanelCron(expr)
	fields := strings.Fields(expr)
	if len(fields) != 5 && len(fields) != 6 {
		return expr
	}
	weekday := len(fields) - 1
	// A five-field expression has no seconds; the scheduler pads it itself, so
	// address the weekday position relative to the end instead of a fixed index.
	mapped, ok := remapWeekdayField(fields[weekday])
	if !ok {
		return expr
	}
	fields[weekday] = mapped
	return strings.Join(fields, " ")
}

var weekdayName = regexp.MustCompile(`(?i)^(mon|tue|wed|thu|fri|sat|sun)(-(mon|tue|wed|thu|fri|sat|sun))?(/[0-9]+)?$`)

// remapWeekdayField rewrites the day-of-week part of a cron expression. Ranges,
// lists and steps all use Qinglong numbering; names are already unambiguous and
// a bare "*" needs no change.
func remapWeekdayField(field string) (string, bool) {
	if field == "" || field == "*" {
		return field, true
	}
	if weekdayName.MatchString(field) {
		return field, true
	}
	values := make([]int, 0, 7)
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return field, false
		}
		step := 1
		if slash := strings.Index(part, "/"); slash >= 0 {
			number, err := strconv.Atoi(part[slash+1:])
			if err != nil || number < 1 {
				return field, false
			}
			step = number
			part = part[:slash]
		}
		if part == "*" {
			for value := 0; value <= 6; value += step {
				values = append(values, (value+6)%7)
			}
			continue
		}
		low, high := part, part
		if dash := strings.Index(part, "-"); dash > 0 {
			low, high = part[:dash], part[dash+1:]
		}
		start, err := standardWeekday(low)
		if err != nil {
			return field, false
		}
		end, err := standardWeekday(high)
		if err != nil {
			return field, false
		}
		if start <= end {
			for value := start; value <= end; value += step {
				values = append(values, (value+6)%7)
			}
			continue
		}
		// A wrapped range such as "6-1" (Saturday to Monday) keeps its order.
		cycle := []int{start}
		for value := start; value != end; {
			value = (value + 1) % 7
			cycle = append(cycle, value)
		}
		for index, value := range cycle {
			if index%step == 0 {
				values = append(values, (value+6)%7)
			}
		}
	}
	if len(values) == 0 {
		return field, false
	}
	seen := map[int]bool{}
	unique := make([]string, 0, 7)
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		unique = append(unique, strconv.Itoa(value))
	}
	if len(seen) == 7 {
		return "*", true
	}
	return strings.Join(unique, ","), true
}

// standardWeekday maps the Qinglong/Quartz numbering (0 and 7 are Sunday) onto
// 0=Sunday .. 6=Saturday so the later shift by six yields the panel's Monday=0.
func standardWeekday(value string) (int, error) {
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0, err
	}
	if number == 7 {
		return 0, nil
	}
	if number < 0 || number > 6 {
		return 0, fmt.Errorf("weekday %q is out of range", value)
	}
	return number, nil
}

// validRepositoryCron reports whether an expression is usable after the panel
// scheduler has applied its own rules.
func validRepositoryCron(expr string) bool {
	return expr != "" && scheduler.Validate(expr, time.UTC) == nil
}

// parseScriptHeader reads a leading comment block for "name:" and "cron:"
// declarations. Comment scanning stops at the first statement so a "cron:"
// string later in the file is never mistaken for a declaration.
func parseScriptHeader(data []byte) (string, string) {
	var name, cron, docstring string
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for index, raw := range lines {
		if index >= headerCommentLimit {
			break
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if docstring != "" {
			if end := strings.Index(line, docstring); end >= 0 {
				line = strings.TrimSpace(line[:end])
				docstring = ""
			} else {
				body := line
				line = ""
				if key, value, ok := splitDeclaration(body); ok {
					assign(&name, &cron, key, value)
				}
				continue
			}
		}
		block := false
		switch {
		case strings.HasPrefix(line, "#!") || strings.HasPrefix(line, "#"):
			line = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		case strings.HasPrefix(line, "//"):
			line = strings.TrimSpace(line[2:])
		case strings.HasPrefix(line, "/*"):
			line = strings.TrimSpace(strings.TrimPrefix(line, "/*"))
			block = true
		case strings.HasPrefix(line, "*"):
			line = strings.TrimSpace(strings.TrimPrefix(line, "*"))
			block = true
		case strings.HasPrefix(line, "*/"):
			block = true
			line = ""
		case strings.HasPrefix(line, `"""`), strings.HasPrefix(line, "'''"):
			docstring = line[:3]
			line = strings.TrimSpace(line[3:])
			if end := strings.Index(line, docstring); end >= 0 {
				line = strings.TrimSpace(line[:end])
				docstring = ""
			}
		default:
			// The first statement ends the declaration block.
			return name, cron
		}
		if key, value, ok := splitDeclaration(line); ok {
			assign(&name, &cron, key, value)
		}
		if block {
			if strings.Contains(line, "*/") {
				return name, cron
			}
			continue
		}
	}
	return name, cron
}

// splitDeclaration reads a "key: value" (also full-width "：") declaration line.
func splitDeclaration(line string) (string, string, bool) {
	line = strings.ReplaceAll(line, "：", ":")
	key, value, ok := strings.Cut(line, ":")
	if !ok {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(key)), value, true
}

func assign(name, cron *string, key, value string) {
	switch strings.TrimSpace(key) {
	case "name", "任务名称", "任务名", "task name":
		if *name == "" {
			*name = trimDeclarationValue(value)
		}
	case "cron", "定时规则", "crontab":
		if *cron == "" {
			*cron = trimDeclarationValue(value)
		}
	}
}

func trimDeclarationValue(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimSuffix(value, "*/")
	value = strings.Trim(value, "\"'")
	return strings.TrimSpace(value)
}

// parseQinglongDeclarations reads the parallel taskname/taskcron/taskcommand
// arrays Qinglong repositories ship (Python assignments or JS const/object
// forms). The result is aligned by index; missing entries fall back to the
// script file name and no schedule.
func parseQinglongDeclarations(data []byte, source string) []discoveredTask {
	text := string(data)
	names := extractStringArray(text, qinglongNameKeys)
	crons := extractStringArray(text, qinglongCronKeys)
	commands := extractStringArray(text, qinglongCommandKeys)
	categories := extractStringArray(text, qinglongCategoryKeys)
	if len(commands) == 0 {
		// Object-shaped declarations are already covered by the tasks.json reader.
		return nil
	}
	count := len(commands)
	if len(names) > count {
		count = len(names)
	}
	if count > 200 {
		count = 200
	}
	out := make([]discoveredTask, 0, count)
	for index := 0; index < count; index++ {
		command := declarationAt(commands, index)
		name := declarationAt(names, index)
		if command == "" && name == "" {
			continue
		}
		if command == "" {
			command = name
		}
		if name == "" {
			name = declarationLabel(command)
		}
		remark := declarationAt(categories, index)
		out = append(out, discoveredTask{
			Name:       name,
			Command:    command,
			Cron:       declarationAt(crons, index),
			Remark:     remark,
			SourceFile: source,
		})
	}
	return out
}

func declarationAt(values []string, index int) string {
	if index < 0 || index >= len(values) {
		return ""
	}
	return strings.TrimSpace(values[index])
}

// declarationLabel turns a Qinglong command such as "task jd_demo.js" or
// "checkin.py" into a readable task name.
func declarationLabel(command string) string {
	fields := strings.Fields(command)
	if len(fields) > 0 && fields[0] == "task" && len(fields) > 1 {
		fields = fields[1:]
	}
	base := strings.Join(fields, " ")
	if base == "" {
		base = command
	}
	if slash := strings.LastIndex(base, "/"); slash >= 0 {
		base = base[slash+1:]
	}
	if dot := strings.LastIndex(base, "."); dot > 0 {
		base = base[:dot]
	}
	return base
}

var (
	declarationPatterns  = map[string]*regexp.Regexp{}
	declarationPatternMu sync.Mutex
)

// declarationKeyPattern matches `key = [...]` and `key: value` assignments inside
// comments and code; the leading boundary avoids matching a longer identifier
// such as "my_task_cron".
func declarationKeyPattern(keys []string) *regexp.Regexp {
	name := strings.Join(keys, ",")
	declarationPatternMu.Lock()
	defer declarationPatternMu.Unlock()
	if pattern, ok := declarationPatterns[name]; ok {
		return pattern
	}
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, regexp.QuoteMeta(key))
	}
	pattern := regexp.MustCompile(`(?i)(?:^|[\s,;{])(` + strings.Join(parts, "|") + `)\s*(?:=|:)\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\[[^\]]*\]|[^\s,;}\n]+)`)
	declarationPatterns[name] = pattern
	return pattern
}

// extractStringArray collects the values assigned to any of the given keys.
// Bracketed arrays keep their order; a bare scalar counts as one value.
func extractStringArray(text string, keys []string) []string {
	pattern := declarationKeyPattern(keys)
	matches := pattern.FindAllStringSubmatch(text, -1)
	values := make([]string, 0, len(matches))
	for _, match := range matches {
		raw := strings.TrimSpace(match[2])
		if strings.HasPrefix(raw, "[") {
			values = append(values, splitQuotedList(raw)...)
			continue
		}
		values = append(values, strings.Trim(raw, "\"'"))
	}
	return values
}

// splitQuotedList splits a literal array body such as ["a", 'b', c] into its
// unquoted entries. Nested brackets (per-entry environment lists) are skipped.
func splitQuotedList(raw string) []string {
	body := strings.TrimSpace(raw)
	body = strings.TrimPrefix(body, "[")
	body = strings.TrimSuffix(body, "]")
	out := make([]string, 0, 4)
	depth := 0
	current := strings.Builder{}
	quote := byte(0)
	for index := 0; index < len(body); index++ {
		char := body[index]
		switch {
		case quote != 0:
			if char == quote {
				quote = 0
				continue
			}
			if char == '\\' && index+1 < len(body) {
				index++
				current.WriteByte(body[index])
				continue
			}
			current.WriteByte(char)
		case char == '\'' || char == '"':
			quote = char
		case char == '[' || char == '{':
			depth++
			current.WriteByte(char)
		case char == ']' || char == '}':
			depth--
			current.WriteByte(char)
		case char == ',' && depth == 0:
			out = append(out, strings.TrimSpace(current.String()))
			current.Reset()
		default:
			current.WriteByte(char)
		}
	}
	if tail := strings.TrimSpace(current.String()); tail != "" {
		out = append(out, tail)
	}
	for index, value := range out {
		out[index] = strings.Trim(strings.TrimSpace(value), "\"'")
	}
	return out
}
