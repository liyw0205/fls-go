package runner

import (
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// taskProcessPrefix mirrors the legacy task process name prefix.
const taskProcessPrefix = "fls-task-"

// taskDisplayName mirrors the legacy FLS_TASK_NAME fallback chain:
// task name, then the raw command, then the task identifier.
func taskDisplayName(name, raw, id string) string {
	if value := strings.TrimSpace(name); value != "" {
		return name
	}
	if value := strings.TrimSpace(raw); value != "" {
		return raw
	}
	return id
}

// safeProcessName mirrors the legacy safe_name + safe_process_name rules:
// strip, collapse whitespace, replace Windows-forbidden filename characters
// runs with one "_", and truncate the safe name to at most 80 characters.
func safeProcessName(name string) string {
	value := strings.TrimFunc(name, legacyNameSpace)
	var replaced []rune
	forbidden := false
	for _, character := range value {
		switch character {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			if !forbidden {
				replaced = append(replaced, '_')
			}
			forbidden = true
		default:
			replaced = append(replaced, character)
			forbidden = false
		}
	}
	value = strings.Join(strings.FieldsFunc(string(replaced), legacyNameSpace), " ")
	if utf8.RuneCountInString(value) > 80 {
		value = string([]rune(value)[:80])
	}
	if value == "" {
		value = "未命名任务"
	}
	return taskProcessPrefix + value
}

// Python str.strip and re's Unicode \s also recognize these four separators.
func legacyNameSpace(character rune) bool {
	return unicode.IsSpace(character) || character >= '\x1c' && character <= '\x1f'
}

// Debug scripts are taskless, even when the service itself was launched by a
// task or global environment entries contain the reserved task identity keys.
func withoutTaskEnvironment(environment []string) []string {
	result := make([]string, 0, len(environment))
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		switch environmentKey(key, runtime.GOOS) {
		case "FLS_TASK_ID", "FLS_TASK_NAME", "FLS_TASK_PROCESS_NAME":
			continue
		}
		result = append(result, entry)
	}
	return result
}

// taskProcessName derives FLS_TASK_PROCESS_NAME from the task display name,
// matching the legacy safe_process_name behavior and the 120 character limit.
func taskProcessName(name, raw, id string) string {
	value := safeProcessName(taskDisplayName(name, raw, id))
	if utf8.RuneCountInString(value) <= 120 {
		return value
	}
	return string([]rune(value)[:120])
}
