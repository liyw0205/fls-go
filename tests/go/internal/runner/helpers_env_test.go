package runner

// envValue wraps a task environment literal for the patch-shaped tasks.Input.Env map.
func envValue(text string) *string { return &text }
