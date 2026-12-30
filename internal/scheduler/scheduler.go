// Package scheduler combines pure scheduling calculations with an optional
// runtime. Storage and execution are supplied through explicit callbacks.
package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	cron "github.com/robfig/cron/v3"
)

type Task struct {
	ID       string
	Name     string
	Cron     string
	Enabled  bool
	Revision int64
}

type Entry struct {
	TaskID       string    `json:"task_id"`
	TaskRevision int64     `json:"task_revision"`
	TaskName     string    `json:"task_name"`
	Cron         string    `json:"cron"`
	NextVirtual  time.Time `json:"next_virtual"`
	NextReal     time.Time `json:"next_real"`
}

type Plan struct {
	TaskCount      int
	ScheduledCount int
	Entries        []Entry
}

type Failure struct {
	TaskID   string `json:"task_id,omitempty"`
	TaskName string `json:"task_name,omitempty"`
	Code     string `json:"code"`
	Error    string `json:"error"`
}

type PlanError struct {
	Failures  []Failure
	Candidate Plan
}

func (e *PlanError) Error() string {
	if len(e.Failures) == 0 {
		return "调度计划校验失败"
	}
	parts := make([]string, 0, len(e.Failures))
	for _, failure := range e.Failures {
		id := failure.TaskID
		if id == "" {
			id = failure.TaskName
		}
		parts = append(parts, fmt.Sprintf("%s: %s", id, failure.Error))
	}
	return "调度计划校验失败：" + strings.Join(parts, "；")
}

// Validate checks a five- or six-field expression using the panel's weekday
// convention (Monday=0 ... Sunday=6). The returned schedule is intentionally
// private; callers should use Next so the legacy day intersection is kept.
func Validate(expr string, loc *time.Location) error {
	_, err := parse(expr, loc)
	return err
}

// Next returns the first matching panel time at or after now. Five fields are
// minute-precision and six fields add seconds. A panel schedule uses the old
// APScheduler weekday numbering (Monday=0), and restricted day-of-month and
// weekday fields are intersected rather than ORed.
func Next(expr string, now time.Time, loc *time.Location) (time.Time, error) {
	schedule, err := parse(expr, loc)
	if err != nil {
		return time.Time{}, err
	}
	if loc == nil {
		return time.Time{}, fmt.Errorf("scheduler location is nil")
	}
	now = now.In(loc)
	// robfig/cron's Next is strictly after its argument. Moving back one
	// nanosecond gives the APScheduler-compatible inclusive first candidate.
	candidate := schedule.spec.Next(now.Add(-time.Nanosecond))
	if candidate.IsZero() {
		return time.Time{}, fmt.Errorf("cron has no next fire time")
	}
	return candidate.In(loc), nil
}

// Preview returns the next `count` panel-time matches at or after now without
// touching the runtime. Callers use it to validate a draft expression with the
// same rules the dispatcher applies.
func Preview(expr string, now time.Time, loc *time.Location, count int) ([]time.Time, error) {
	if loc == nil {
		return nil, fmt.Errorf("scheduler location is nil")
	}
	if count < 1 || count > 20 {
		return nil, fmt.Errorf("preview count must be 1..20")
	}
	schedule, err := parse(expr, loc)
	if err != nil {
		return nil, err
	}
	cursor := now.In(loc)
	times := make([]time.Time, 0, count)
	for len(times) < count {
		// robfig/cron returns the first match strictly after its argument; step
		// back one nanosecond so an exact match counts, like Next does.
		candidate := schedule.spec.Next(cursor.Add(-time.Nanosecond))
		if candidate.IsZero() {
			return nil, fmt.Errorf("cron has no next fire time")
		}
		candidate = candidate.In(loc)
		times = append(times, candidate)
		// Advance past the matched second to avoid duplicating it.
		cursor = candidate.Add(time.Second)
	}
	return times, nil
}

func BuildPlan(tasks []Task, realNow time.Time, loc *time.Location, panelOffset time.Duration) (Plan, error) {
	if loc == nil {
		return Plan{}, fmt.Errorf("scheduler location is nil")
	}
	plan := Plan{TaskCount: len(tasks), Entries: make([]Entry, 0)}
	failures := make([]Failure, 0)
	seen := make(map[string]struct{}, len(tasks))
	nowVirtual := realNow.In(loc).Add(panelOffset)
	for _, task := range tasks {
		if task.ID == "" {
			failures = append(failures, Failure{TaskName: task.Name, Code: "missing_task_id", Error: "任务缺少 ID"})
			continue
		}
		if _, ok := seen[task.ID]; ok {
			failures = append(failures, Failure{TaskID: task.ID, TaskName: task.Name, Code: "duplicate_task_id", Error: "任务 ID 重复"})
			continue
		}
		seen[task.ID] = struct{}{}
		if !task.Enabled || strings.TrimSpace(task.Cron) == "" {
			continue
		}
		next, err := Next(task.Cron, nowVirtual, loc)
		if err != nil {
			failures = append(failures, Failure{TaskID: task.ID, TaskName: task.Name, Code: "invalid_cron", Error: err.Error()})
			continue
		}
		plan.Entries = append(plan.Entries, Entry{
			TaskID: task.ID, TaskRevision: task.Revision, TaskName: task.Name, Cron: strings.TrimSpace(task.Cron),
			NextVirtual: next, NextReal: next.Add(-panelOffset),
		})
	}
	if len(failures) != 0 {
		return Plan{}, &PlanError{Failures: failures, Candidate: Plan{TaskCount: len(tasks)}}
	}
	plan.ScheduledCount = len(plan.Entries)
	return plan, nil
}

type legacySchedule struct {
	spec *cron.SpecSchedule
}

func parse(expr string, loc *time.Location) (*legacySchedule, error) {
	if loc == nil {
		return nil, fmt.Errorf("scheduler location is nil")
	}
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 && len(fields) != 6 {
		return nil, fmt.Errorf("Cron 格式错误，仅支持 5 位或 6 位")
	}
	if len(fields) == 5 {
		fields = append([]string{"0"}, fields...)
	}
	dow, err := normalizeWeekdayField(fields[5])
	if err != nil {
		return nil, err
	}
	fields[5] = dow
	parser := cron.NewParser(cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	schedule, err := parser.Parse(strings.Join(fields, " "))
	if err != nil {
		return nil, err
	}
	spec, ok := schedule.(*cron.SpecSchedule)
	if !ok {
		return nil, fmt.Errorf("unsupported cron schedule")
	}
	// robfig/cron ORs restricted day-of-month and day-of-week fields, while
	// APScheduler matches every field. Its star bit selects AND semantics; keep
	// the actual day bitset intact and set only that semantic marker.
	starBit := uint64(1) << 63
	if spec.Dom&starBit == 0 && spec.Dow&starBit == 0 {
		spec.Dom |= starBit
	}
	spec.Location = loc
	return &legacySchedule{spec: spec}, nil
}

var legacyWeekdays = map[string]int{"mon": 0, "tue": 1, "wed": 2, "thu": 3, "fri": 4, "sat": 5, "sun": 6}

func normalizeWeekdayField(field string) (string, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(field)), ",")
	if len(parts) == 0 || field == "" {
		return "", fmt.Errorf("weekday field is empty")
	}
	values := make([]string, 0, 7)
	for _, part := range parts {
		if part == "" {
			return "", fmt.Errorf("invalid weekday field %q", field)
		}
		base, step, hasStep, err := splitStep(part)
		if err != nil {
			return "", err
		}
		if base == "*" {
			if !hasStep {
				values = append(values, "*")
				continue
			}
			for value := 0; value <= 6; value += step {
				values = append(values, strconv.Itoa(mapLegacyWeekday(value)))
			}
			continue
		}
		if strings.Contains(base, "-") {
			rangeParts := strings.Split(base, "-")
			if len(rangeParts) != 2 {
				return "", fmt.Errorf("invalid weekday range %q", part)
			}
			start, err := parseWeekday(rangeParts[0])
			if err != nil {
				return "", err
			}
			end, err := parseWeekday(rangeParts[1])
			if err != nil {
				return "", err
			}
			if start > end {
				return "", fmt.Errorf("weekday range must ascend: %q", part)
			}
			if !hasStep {
				step = 1
			}
			for value := start; value <= end; value += step {
				values = append(values, strconv.Itoa(mapLegacyWeekday(value)))
			}
			continue
		}
		value, err := parseWeekday(base)
		if err != nil {
			return "", err
		}
		if hasStep {
			for next := value; next <= 6; next += step {
				values = append(values, strconv.Itoa(mapLegacyWeekday(next)))
			}
			continue
		}
		values = append(values, strconv.Itoa(mapLegacyWeekday(value)))
	}
	if len(values) == 1 && values[0] == "*" {
		return "*", nil
	}
	return strings.Join(values, ","), nil
}

func splitStep(part string) (base string, step int, hasStep bool, err error) {
	pieces := strings.Split(part, "/")
	if len(pieces) > 2 {
		return "", 0, false, fmt.Errorf("invalid weekday step %q", part)
	}
	base = pieces[0]
	if len(pieces) == 1 {
		return base, 0, false, nil
	}
	step, err = strconv.Atoi(pieces[1])
	if err != nil || step < 1 {
		return "", 0, false, fmt.Errorf("invalid weekday step %q", part)
	}
	return base, step, true, nil
}

func parseWeekday(value string) (int, error) {
	if number, ok := legacyWeekdays[value]; ok {
		return number, nil
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < 0 || number > 6 {
		return 0, fmt.Errorf("invalid weekday %q; expected 0-6 or a weekday name", value)
	}
	return number, nil
}

func mapLegacyWeekday(value int) int { return (value + 1) % 7 }
