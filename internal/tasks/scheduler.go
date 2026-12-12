package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
)

// Saved panel time changes wall-clock scheduling, never process timeouts.
func (s *Service) SchedulerClock(ctx context.Context) (scheduler.Clock, error) {
	var raw string
	if err := s.database.DB.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
		return scheduler.Clock{}, err
	}
	var values map[string]json.RawMessage
	if operations.ValidateObject([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &values) != nil {
		return scheduler.Clock{}, operations.ErrCorrupt
	}
	hours, seconds := int64(8), int64(0)
	for key, dst := range map[string]*int64{"timezone_offset_hours": &hours, "panel_time_offset_seconds": &seconds} {
		if value, exists := values[key]; exists {
			var number *int64
			if json.Unmarshal(value, &number) != nil || number == nil {
				return scheduler.Clock{}, operations.ErrCorrupt
			}
			*dst = *number
		}
	}
	if hours < -23 || hours > 23 || seconds < -9223372036 || seconds > 9223372036 {
		return scheduler.Clock{}, operations.ErrCorrupt
	}
	return scheduler.Clock{Location: time.FixedZone(fmt.Sprintf("UTC%+d", hours), int(hours)*3600), Offset: time.Duration(seconds) * time.Second}, nil
}
