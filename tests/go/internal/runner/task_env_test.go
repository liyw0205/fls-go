package runner

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTaskProcessNameMatchesLegacySafeName(t *testing.T) {
	for _, sample := range []struct {
		name, want string
	}{
		{"", "未命名任务"},
		{" \t\n\u3000", "未命名任务"},
		{`  a\/:*?"<>|b  `, "a_b"},
		{`a//b::c`, "a_b_c"},
		{" a\t \n\u00a0b\u3000c ", "a b c"},
		{"\x1c a\x1d\x1e b\x1f", "a b"},
		{"任务🙂/名字", "任务🙂_名字"},
		{strings.Repeat("界", 79) + "🙂tail", strings.Repeat("界", 79) + "🙂"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			got := safeProcessName(sample.name)
			if got != taskProcessPrefix+sample.want || !utf8.ValidString(got) || utf8.RuneCountInString(got) > len(taskProcessPrefix)+80 {
				t.Fatalf("safe process name = %q; want %q", got, taskProcessPrefix+sample.want)
			}
		})
	}
}

func TestTaskDisplayNameFallbackAndProcessName(t *testing.T) {
	for _, sample := range []struct {
		name, raw, id, display, process string
	}{
		{"  Task//name  ", "echo raw", "task_id", "  Task//name  ", "fls-task-Task_name"},
		{"", " echo   raw ", "task_id", " echo   raw ", "fls-task-echo raw"},
		{" \t", "", "task_id", "task_id", "fls-task-task_id"},
		{"", "", "", "", "fls-task-未命名任务"},
	} {
		if got := taskDisplayName(sample.name, sample.raw, sample.id); got != sample.display {
			t.Fatalf("display = %q; want %q", got, sample.display)
		}
		if got := taskProcessName(sample.name, sample.raw, sample.id); got != sample.process {
			t.Fatalf("process = %q; want %q", got, sample.process)
		}
	}
}

func TestWithoutTaskEnvironmentDoesNotMutateSnapshot(t *testing.T) {
	original := []string{"FLS_TASK_ID=parent", "KEEP=a=b", "FLS_TASK_NAME=parent", "FLS_TASK_PROCESS_NAME=parent", "FLS_TASK_ID=duplicate", "PYTHONUNBUFFERED=0"}
	snapshot := append([]string(nil), original...)
	got := withoutTaskEnvironment(original)
	want := []string{"KEEP=a=b", "PYTHONUNBUFFERED=0"}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(original, snapshot) {
		t.Fatalf("filtered environment = %v; original = %v", got, original)
	}
}
