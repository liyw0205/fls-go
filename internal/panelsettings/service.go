package panelsettings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

const (
	DefaultTimeoutSeconds int64 = 1800
	DefaultTimezoneHours  int64 = 8
	DefaultMaxActiveRuns        = 4
	DefaultMaxQueuedRuns        = 100
	MaxPanelOffsetSeconds int64 = 9223372036
	MaxTimeoutSeconds     int64 = 9223372036
	MaxActiveRuns               = 32
	MaxQueuedRuns               = 100
)

var (
	ErrInvalid = errors.New("invalid panel settings")
	ErrStale   = errors.New("panel settings revision changed")
)

type Settings struct {
	Revision               int64 `json:"revision"`
	TimezoneOffsetHours    int64 `json:"timezone_offset_hours"`
	PanelTimeOffsetSeconds int64 `json:"panel_time_offset_seconds"`
	TaskTimeoutSeconds     int64 `json:"task_timeout_seconds"`
	RandomDelaySeconds     int64 `json:"random_delay_seconds"`
	MaxActiveRuns          int   `json:"max_active_runs"`
	MaxQueuedRuns          int   `json:"max_queued_runs"`
}

type Input struct {
	Revision               int64 `json:"revision"`
	TimezoneOffsetHours    int64 `json:"timezone_offset_hours"`
	PanelTimeOffsetSeconds int64 `json:"panel_time_offset_seconds"`
	TaskTimeoutSeconds     int64 `json:"task_timeout_seconds"`
	RandomDelaySeconds     int64 `json:"random_delay_seconds"`
	MaxActiveRuns          int   `json:"max_active_runs"`
	MaxQueuedRuns          int   `json:"max_queued_runs"`
}

type CapacityController interface {
	SetCapacity(maxActive, maxQueued int) error
}

type SchedulerReloader interface{ RequestReload() }

type Service struct {
	database  *store.Store
	ops       *operations.Service
	runner    CapacityController
	scheduler SchedulerReloader
}

func New(database *store.Store, receipts *operations.Service, run CapacityController, scheduler SchedulerReloader) *Service {
	return &Service{database: database, ops: receipts, runner: run, scheduler: scheduler}
}

func Read(ctx context.Context, database *store.Store) (Settings, error) {
	tx, err := database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	settings, err := ReadTx(ctx, tx)
	if err != nil {
		return Settings{}, err
	}
	return settings, tx.Commit()
}

func ReadTx(ctx context.Context, tx *sql.Tx) (Settings, error) {
	var revision int64
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&revision, &raw); err != nil {
		return Settings{}, err
	}
	return Parse(raw, revision)
}

func ReadTimeoutTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	raw, err := readValueTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	return ParseTimeout(raw)
}

func ReadRandomDelayTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	raw, err := readValueTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	return ParseRandomDelay(raw)
}

func readValueTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
		return "", err
	}
	return raw, nil
}

func Parse(raw string, revision int64) (Settings, error) {
	values, err := parseObject(raw)
	if revision < 1 || err != nil {
		return Settings{}, operations.ErrCorrupt
	}
	settings := Settings{
		Revision: revision, TimezoneOffsetHours: DefaultTimezoneHours,
		TaskTimeoutSeconds: DefaultTimeoutSeconds, MaxActiveRuns: DefaultMaxActiveRuns,
		MaxQueuedRuns: DefaultMaxQueuedRuns,
	}
	for key, target := range map[string]*int64{
		"timezone_offset_hours":     &settings.TimezoneOffsetHours,
		"panel_time_offset_seconds": &settings.PanelTimeOffsetSeconds,
		"task_timeout_seconds":      &settings.TaskTimeoutSeconds,
		"random_delay_seconds":      &settings.RandomDelaySeconds,
	} {
		if rawValue, exists := values[key]; exists {
			var number *int64
			if err := json.Unmarshal(rawValue, &number); err != nil || number == nil {
				return Settings{}, operations.ErrCorrupt
			}
			*target = *number
		}
	}
	for key, target := range map[string]*int{
		"max_active_runs": &settings.MaxActiveRuns,
		"max_queued_runs": &settings.MaxQueuedRuns,
	} {
		if rawValue, exists := values[key]; exists {
			var number *int
			if err := json.Unmarshal(rawValue, &number); err != nil || number == nil {
				return Settings{}, operations.ErrCorrupt
			}
			*target = *number
		}
	}
	if !valid(settings.Input()) {
		return Settings{}, operations.ErrCorrupt
	}
	return settings, nil
}

func ParseTimeout(raw string) (int64, error) {
	values, err := parseObject(raw)
	if err != nil {
		return 0, err
	}
	seconds, err := int64Value(values, "task_timeout_seconds", DefaultTimeoutSeconds)
	if err != nil || seconds < 0 || seconds > MaxTimeoutSeconds {
		return 0, operations.ErrCorrupt
	}
	return seconds, nil
}

func ParseRandomDelay(raw string) (int64, error) {
	values, err := parseObject(raw)
	if err != nil {
		return 0, err
	}
	seconds, err := int64Value(values, "random_delay_seconds", 0)
	if err != nil || seconds < 0 || seconds > 120 {
		return 0, operations.ErrCorrupt
	}
	return seconds, nil
}

func ParseTimeOffsets(raw string) (int64, int64, error) {
	values, err := parseObject(raw)
	if err != nil {
		return 0, 0, err
	}
	hours, err := int64Value(values, "timezone_offset_hours", DefaultTimezoneHours)
	if err != nil || hours < -23 || hours > 23 {
		return 0, 0, operations.ErrCorrupt
	}
	seconds, err := int64Value(values, "panel_time_offset_seconds", 0)
	if err != nil || seconds < -MaxPanelOffsetSeconds || seconds > MaxPanelOffsetSeconds {
		return 0, 0, operations.ErrCorrupt
	}
	return hours, seconds, nil
}

func parseObject(raw string) (map[string]json.RawMessage, error) {
	if operations.ValidateObject([]byte(raw)) != nil {
		return nil, operations.ErrCorrupt
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, operations.ErrCorrupt
	}
	return values, nil
}

func int64Value(values map[string]json.RawMessage, key string, fallback int64) (int64, error) {
	rawValue, exists := values[key]
	if !exists {
		return fallback, nil
	}
	var value *int64
	if err := json.Unmarshal(rawValue, &value); err != nil || value == nil {
		return 0, operations.ErrCorrupt
	}
	return *value, nil
}

func valid(input Input) bool {
	return input.Revision >= 1 && input.TimezoneOffsetHours >= -23 && input.TimezoneOffsetHours <= 23 &&
		input.PanelTimeOffsetSeconds >= -MaxPanelOffsetSeconds && input.PanelTimeOffsetSeconds <= MaxPanelOffsetSeconds &&
		input.TaskTimeoutSeconds >= 0 && input.TaskTimeoutSeconds <= MaxTimeoutSeconds &&
		input.RandomDelaySeconds >= 0 && input.RandomDelaySeconds <= 120 &&
		input.MaxActiveRuns >= 1 && input.MaxActiveRuns <= MaxActiveRuns &&
		input.MaxQueuedRuns >= 1 && input.MaxQueuedRuns <= MaxQueuedRuns
}

func (s Settings) Input() Input {
	return Input{Revision: s.Revision, TimezoneOffsetHours: s.TimezoneOffsetHours,
		PanelTimeOffsetSeconds: s.PanelTimeOffsetSeconds, TaskTimeoutSeconds: s.TaskTimeoutSeconds,
		RandomDelaySeconds: s.RandomDelaySeconds, MaxActiveRuns: s.MaxActiveRuns, MaxQueuedRuns: s.MaxQueuedRuns}
}

func (s *Service) Initialize(ctx context.Context) error {
	settings, err := Read(ctx, s.database)
	if err != nil {
		return err
	}
	if s.runner != nil {
		return s.runner.SetCapacity(settings.MaxActiveRuns, settings.MaxQueuedRuns)
	}
	return nil
}

func (s *Service) List(ctx context.Context) (Settings, error) { return Read(ctx, s.database) }

func (s *Service) Write(ctx context.Context, request operations.Request, input Input) (operations.Receipt, error) {
	if !valid(input) || input.Revision == math.MaxInt64 {
		return operations.Receipt{}, ErrInvalid
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: "settings.panel.update", ResourceType: "settings", ResourceID: "panel",
		Revisions: map[string]int64{"panel": input.Revision}, Options: options}
	receipt, err := s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		var revision int64
		var raw string
		if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&revision, &raw); err != nil {
			return operations.Change{}, err
		}
		if revision != input.Revision {
			return operations.Change{}, ErrStale
		}
		if _, err := Parse(raw, revision); err != nil {
			return operations.Change{}, err
		}
		var values map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			return operations.Change{}, operations.ErrCorrupt
		}
		for key, value := range map[string]any{
			"timezone_offset_hours":     input.TimezoneOffsetHours,
			"panel_time_offset_seconds": input.PanelTimeOffsetSeconds,
			"task_timeout_seconds":      input.TaskTimeoutSeconds,
			"random_delay_seconds":      input.RandomDelaySeconds,
			"max_active_runs":           input.MaxActiveRuns,
			"max_queued_runs":           input.MaxQueuedRuns,
		} {
			encoded, err := json.Marshal(value)
			if err != nil {
				return operations.Change{}, err
			}
			values[key] = encoded
		}
		encoded, err := json.Marshal(values)
		if err != nil {
			return operations.Change{}, err
		}
		updated, err := tx.ExecContext(ctx, "UPDATE settings SET revision=revision+1,value_json=? WHERE singleton=1 AND revision=?", string(encoded), revision)
		if err != nil {
			return operations.Change{}, err
		}
		if changed, err := updated.RowsAffected(); err != nil || changed != 1 {
			return operations.Change{}, ErrStale
		}
		result, _ := json.Marshal(map[string]any{
			"settings": Settings{Revision: revision + 1, TimezoneOffsetHours: input.TimezoneOffsetHours,
				PanelTimeOffsetSeconds: input.PanelTimeOffsetSeconds, TaskTimeoutSeconds: input.TaskTimeoutSeconds,
				RandomDelaySeconds: input.RandomDelaySeconds, MaxActiveRuns: input.MaxActiveRuns, MaxQueuedRuns: input.MaxQueuedRuns},
			"scheduler_apply": map[string]string{"state": "pending", "code": "scheduler_pending"},
		})
		return operations.Change{ResourceID: stringPointer("panel"), Result: result}, nil
	})
	if err != nil {
		return receipt, err
	}
	// Replays reapply the latest stored values, not a stale request snapshot.
	applyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	current, err := Read(applyCtx, s.database)
	if err != nil {
		return receipt, err
	}
	if s.runner != nil {
		if err := s.runner.SetCapacity(current.MaxActiveRuns, current.MaxQueuedRuns); err != nil {
			return receipt, err
		}
	}
	if s.scheduler != nil {
		s.scheduler.RequestReload()
	}
	return receipt, nil
}

func stringPointer(value string) *string { return &value }
