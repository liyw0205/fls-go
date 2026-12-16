//go:build !windows

package manager

func (m *Manager) scheduleReplacement(Options) (Result, bool, error) {
	return Result{}, false, nil
}

func RunUpdateHelper(string) int { return 4 }

func (m *Manager) cleanupReplacement(*Installation, string) {}
