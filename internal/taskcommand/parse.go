package taskcommand

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrPath       = errors.New("task requires a script path")
	ErrTimeout    = errors.New("invalid task timeout")
	ErrAccounts   = errors.New("invalid task account selection")
	envName       = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*$`)
	timeoutFormat = regexp.MustCompile(`^([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?[smhd]?$`)
	accountRange  = regexp.MustCompile(`^([0-9]+|max)(?:[-~_]([0-9]+|max))?$`)
)

type Task struct {
	Path, Mode, Key string
	Args            []string
	Timeout         *time.Duration
	ShowLog         bool
	selectors       []string
}

// Parse consumes wrapper options before the path and mode immediately after
// it. The first -- ends wrapper parsing. No token undergoes shell expansion.
func Parse(line string) (Task, error) {
	var task Task
	parts, err := SplitWords(strings.TrimSpace(line))
	if err != nil {
		return task, err
	}
	if len(parts) < 2 || parts[0] != "task" {
		return task, ErrPath
	}
	parts = parts[1:]
	for len(parts) > 0 {
		option := parts[0]
		if option == "-l" {
			task.ShowLog = true
			parts = parts[1:]
			continue
		}
		if !strings.HasPrefix(option, "-m") && !strings.HasPrefix(option, "-lm") {
			break
		}
		if strings.HasPrefix(option, "-lm") {
			task.ShowLog = true
			option = "-" + option[2:]
		}
		duration := option[2:]
		parts = parts[1:]
		if duration == "" {
			if len(parts) == 0 {
				return task, ErrTimeout
			}
			duration, parts = parts[0], parts[1:]
		}
		d, err := parseTimeout(duration)
		if err != nil {
			return task, err
		}
		task.Timeout = &d
	}
	if len(parts) == 0 || parts[0] == "" || parts[0] == "--" {
		return task, ErrPath
	}
	task.Path, parts = parts[0], parts[1:]
	if i := slices.Index(parts, "--"); i >= 0 {
		task.Args, parts = parts[i+1:], parts[:i]
	}
	if len(parts) == 0 {
		return task, nil
	}
	switch parts[0] {
	case "now":
		task.Mode = "now"
		task.Args = slices.Concat(parts[1:], task.Args)
	case "conc", "desi":
		if len(parts) < 2 || !envName.MatchString(parts[1]) {
			return task, ErrAccounts
		}
		task.Mode, task.Key = parts[0], parts[1]
		for _, word := range parts[2:] {
			for _, selector := range strings.Fields(word) {
				if !accountRange.MatchString(selector) {
					return task, ErrAccounts
				}
				task.selectors = append(task.selectors, selector)
			}
		}
	default:
		task.Args = slices.Concat(parts, task.Args)
	}
	return task, nil
}

func parseTimeout(text string) (time.Duration, error) {
	if !timeoutFormat.MatchString(text) {
		return 0, ErrTimeout
	}
	unit := time.Second
	switch text[len(text)-1] {
	case 'm':
		unit = time.Minute
	case 'h':
		unit = time.Hour
	case 'd':
		unit = 24 * time.Hour
	}
	n, err := strconv.ParseFloat(strings.TrimRight(text, "smhd"), 64)
	ns := n * float64(unit)
	if err != nil || ns >= math.MaxInt64 {
		return 0, ErrTimeout
	}
	return time.Duration(math.Ceil(ns)), nil
}

// Accounts resolves one-based indices against the enabled snapshot. Validate
// endpoints before expanding ranges, including descending and max ranges.
func (t Task) Accounts(count int) ([]int, error) {
	if count < 1 {
		return nil, ErrAccounts
	}
	selectors := t.selectors
	if len(selectors) == 0 {
		selectors = []string{"1-max"}
	}
	index := func(raw string) int {
		if raw == "max" {
			return count
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n > count {
			return 0
		}
		return n
	}
	seen := make(map[int]bool)
	var result []int
	for _, selector := range selectors {
		match := accountRange.FindStringSubmatch(selector)
		from := index(match[1])
		to := from
		if match[2] != "" {
			to = index(match[2])
		}
		if from < 1 || to < 1 {
			return nil, ErrAccounts
		}
		step := 1
		if from > to {
			step = -1
		}
		for n := from; ; n += step {
			if !seen[n] {
				result = append(result, n)
				seen[n] = true
			}
			if n == to {
				break
			}
		}
	}
	return result, nil
}
