package tasks

import (
	"context"
	"fmt"
	"time"

	"fls-go/internal/panelsettings"
	"fls-go/internal/scheduler"
)

type TimeSettings struct {
	Revision               int64 `json:"revision"`
	TimezoneOffsetHours    int64 `json:"timezone_offset_hours"`
	PanelTimeOffsetSeconds int64 `json:"panel_time_offset_seconds"`
}

func (s *Service) ReadTimeSettings(ctx context.Context) (TimeSettings, error) {
	var settings TimeSettings
	var raw string
	err := s.database.DB.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&settings.Revision, &raw)
	if err != nil {
		return TimeSettings{}, err
	}
	settings.TimezoneOffsetHours, settings.PanelTimeOffsetSeconds, err = panelsettings.ParseTimeOffsets(raw)
	if err != nil {
		return TimeSettings{}, err
	}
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
	return panelsettings.ParseTimeOffsets(raw)
}
