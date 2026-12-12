package runner

import (
	"context"
	"database/sql"
	"errors"

	"fls-go/internal/operations"
)

const DashboardRecentLimit = 10

type TaskCounts struct {
	Total    int `json:"total"`
	Enabled  int `json:"enabled"`
	Disabled int `json:"disabled"`
}

type RunCounts struct {
	Total    int            `json:"total"`
	Occupied int            `json:"occupied"`
	ByStatus map[string]int `json:"by_status"`
}

type Dashboard struct {
	Tasks      TaskCounts `json:"tasks"`
	Runs       RunCounts  `json:"runs"`
	RecentRuns []Run      `json:"recent_runs"`
}

// Task counts are shared like the task list; all Run evidence retains the
// immutable submission owner. Counts and recent records share one read snapshot.
func (s *Service) ReadDashboard(ctx context.Context, principal string) (Dashboard, error) {
	if !validResource(principal) {
		return Dashboard{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Dashboard{}, err
	}
	defer tx.Rollback()
	result := Dashboard{RecentRuns: []Run{}, Runs: RunCounts{ByStatus: map[string]int{
		"queued": 0, "retry_wait": 0, "delaying": 0, "starting": 0, "running": 0,
		"success": 0, "failed": 0, "timeout": 0, "stopped": 0, "start_failed": 0, "unknown": 0,
	}}}
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(enabled),0) FROM tasks`).Scan(&result.Tasks.Total, &result.Tasks.Enabled); err != nil {
		return Dashboard{}, err
	}
	result.Tasks.Disabled = result.Tasks.Total - result.Tasks.Enabled
	rows, err := tx.QueryContext(ctx, `SELECT r.status,count(*),sum(CASE WHEN r.slot_released=0 THEN 1 ELSE 0 END)`+historyFrom+`s.principal=? GROUP BY r.status`, principal)
	if err != nil {
		return Dashboard{}, err
	}
	for rows.Next() {
		var status string
		var count, occupied int
		if err := rows.Scan(&status, &count, &occupied); err != nil {
			rows.Close()
			return Dashboard{}, err
		}
		if _, ok := result.Runs.ByStatus[status]; !ok {
			rows.Close()
			return Dashboard{}, operations.ErrCorrupt
		}
		result.Runs.ByStatus[status] = count
		result.Runs.Total += count
		result.Runs.Occupied += occupied
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return Dashboard{}, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT "+runColumns+historyFrom+"s.principal=?"+historyOrder+" LIMIT ?", principal, DashboardRecentLimit)
	if err != nil {
		return Dashboard{}, err
	}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return Dashboard{}, err
		}
		result.RecentRuns = append(result.RecentRuns, run)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return Dashboard{}, err
	}
	if err := tx.Commit(); err != nil {
		return Dashboard{}, err
	}
	return result, nil
}
