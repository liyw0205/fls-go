// Package scheduler contains the pure scheduling calculations used by the
// task scheduler. It deliberately has no database or goroutine ownership so
// a candidate plan can be validated before an active plan is replaced.
package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	cron "github.com/robfig/cron/v3"
)

type Task struct {
	ID      string
	Name    string
	Cron    string
	Enabled bool
}

type Entry struct {
	TaskID      string
	TaskName    string
	Cron        string
	NextVirtual time.Time
	NextReal    time.Time
}

type Plan struct {
	TaskCount      int
	ScheduledCount int
	Entries        []Entry
}

type Failure struct {
	TaskID   string
	TaskName string
	Code     string
	Error    string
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
	cursor := now.Add(-time.Nanosecond)
	for attempts := 0; attempts < 100000; attempts++ {
		candidate := schedule.spec.Next(cursor)
		if candidate.IsZero() {
			return time.Time{}, fmt.Errorf("cron has no next fire time")
		}
		if schedule.matchesLegacyDays(candidate) {
			return candidate.In(loc), nil
		}
		cursor = candidate
	}
	return time.Time{}, fmt.Errorf("cron has no next fire time")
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
			TaskID: task.ID, TaskName: task.Name, Cron: strings.TrimSpace(task.Cron),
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
	spec.Location = loc
	return &legacySchedule{spec: spec}, nil
}

func (s *legacySchedule) matchesLegacyDays(value time.Time) bool {
	domMatch := s.spec.Dom&(uint64(1)<<uint(value.Day())) != 0
	dowMatch := s.spec.Dow&(uint64(1)<<uint(value.Weekday())) != 0
	if s.spec.Dom&(uint64(1)<<63) != 0 || s.spec.Dow&(uint64(1)<<63) != 0 {
		return domMatch && dowMatch
	}
	return domMatch && dowMatch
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
