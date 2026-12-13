package runner

import (
	"context"
	"database/sql"
	"io"

	"fls-go/internal/notify"
)

func (s *Service) notifyRunTx(ctx context.Context, tx *sql.Tx, principal string, run Run, log string) error {
	if s.notifications == nil {
		return nil
	}
	return s.notifications.CompleteRunTx(ctx, tx, principal, notify.RunEvent{RunID: run.ID, Status: run.Status, RetryAttempt: run.RetryAttempt}, run.TaskName, run.Message, log)
}

func (s *Service) notificationLog(active *activeRun) string {
	if s.notifications == nil || active.run.LogID == nil {
		return ""
	}
	file, err := s.OpenLog(context.Background(), active.principal, *active.run.LogID)
	if err != nil {
		return "[fls-go] log unavailable"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "[fls-go] log unavailable"
	}
	if info.Size() <= 12000 {
		data, err := io.ReadAll(io.LimitReader(file, 12000))
		if err == nil {
			return string(data)
		}
	} else {
		first := make([]byte, 5000)
		last := make([]byte, 5000)
		if _, err := file.ReadAt(first, 0); err == nil {
			if _, err := file.ReadAt(last, info.Size()-5000); err == nil {
				return string(first) + "\n[fls-go] log truncated\n" + string(last)
			}
		}
	}
	return "[fls-go] log unavailable"
}
