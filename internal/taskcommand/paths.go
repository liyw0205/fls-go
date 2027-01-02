package taskcommand

import "strings"

type TaskPaths struct {
	Paths  []string
	Opaque bool
}

// Use the execution parser's task-line grammar. Other Shell lines and malformed
// task lines are opaque; no expansion, execution or command rewriting occurs.
func InspectTaskPaths(raw string) TaskPaths {
	result := TaskPaths{Paths: []string{}}
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !IsTaskLine(line) {
			result.Opaque = true
			continue
		}
		task, err := Parse(line)
		if err != nil {
			result.Opaque = true
			continue
		}
		result.Paths = append(result.Paths, task.Path)
	}
	return result
}
