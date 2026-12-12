package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
)

type TimeSettings struct {
	Revision               int64 `json:"revision"`
	TimezoneOffsetHours    int64 `json:"timezone_offset_hours"`
	PanelTimeOffsetSeconds int64 `json:"panel_time_offset_seconds"`
}

func (s *Service) ReadTimeSettings(ctx context.Context) (TimeSettings, error) {
	var raw string
	var settings TimeSettings
	if err := s.database.DB.QueryRowContext(ctx, "SELECT revision, value_json FROM settings WHERE singleton=1").Scan(&settings.Revision, &raw); err != nil {
		return TimeSettings{}, err
	}
	hours, seconds, err := parsePanelTimeOffsets(raw)
	if err != nil {
		return TimeSettings{}, err
	}
	settings.TimezoneOffsetHours = hours
	settings.PanelTimeOffsetSeconds = seconds
	return settings, nil
}

// Saved panel time changes wall-clock scheduling, never process timeouts.
func (s *Service) SchedulerClock(ctx context.Context) (scheduler.Clock, error) {
	settings, err := s.ReadTimeSettings(ctx)
	if err != nil {
		return scheduler.Clock{}, err
	}
	hours, seconds := settings.TimezoneOffsetHours, settings.PanelTimeOffsetSeconds
	return scheduler.Clock{Location: time.FixedZone(fmt.Sprintf("UTC%+d", hours), int(hours)*3600), Offset: time.Duration(seconds) * time.Second}, nil
}

func parsePanelTimeOffsets(raw string) (int64, int64, error) {
	var values map[string]json.RawMessage
	if operations.ValidateObject([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &values) != nil {
		return 0, 0, operations.ErrCorrupt
	}
	hours, seconds := int64(8), int64(0)
	for key, dst := range map[string]*int64{"timezone_offset_hours": &hours, "panel_time_offset_seconds": &seconds} {
		if value, exists := values[key]; exists {
			var number *int64
			if json.Unmarshal(value, &number) != nil || number == nil {
				return 0, 0, operations.ErrCorrupt
			}
			*dst = *number
		}
	}
	if hours < -23 || hours > 23 || seconds < -9223372036 || seconds > 9223372036 {
		return 0, 0, operations.ErrCorrupt
	}
	return hours, seconds, nil
}
