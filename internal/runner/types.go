package runner

import (
	"errors"
	"time"

	"fls-go/internal/notify"
	"fls-go/internal/operations"
)

var (
	ErrInvalid         = errors.New("invalid run request")
	ErrStale           = errors.New("task revision changed")
	ErrBusy            = errors.New("task execution has not released its slot")
	ErrQueue           = errors.New("execution waiting queue is full")
	ErrClosed          = errors.New("runner is not accepting work")
	ErrUnsupported     = errors.New("task execution policy is not available")
	ErrLog             = errors.New("execution log identity is unavailable or changed")
	ErrStopUnavailable = errors.New("execution has no owned process handle to stop")
)

type Run struct {
	ID                   string     `json:"id"`
	TaskID               *string    `json:"task_id"`
	TaskName             string     `json:"task_name"`
	Command              string     `json:"command"`
	Source               string     `json:"source"`
	Status               string     `json:"status"`
	RetryAttempt         int        `json:"retry_attempt"`
	MaxRetries           int        `json:"max_retries"`
	TimeoutSeconds       *int64     `json:"timeout_seconds"`
	DelaySeconds         *int       `json:"delay_seconds"`
	RetryIntervalSeconds *int       `json:"retry_interval_seconds"`
	RetryOf              *string    `json:"retry_of"`
	RetryRunID           *string    `json:"retry_run_id"`
	ScheduledAt          *time.Time `json:"scheduled_at"`
	ScheduledVirtualAt   *time.Time `json:"scheduled_virtual_at"`
	StartedAt            *time.Time `json:"start_at"`
	EndedAt              *time.Time `json:"end_at"`
	DurationSeconds      *float64   `json:"duration_seconds"`
	ReturnCode           *int       `json:"return_code"`
	LogID                *string    `json:"log_id"`
	Message              string     `json:"message"`
	StopRequested        bool       `json:"stop_requested"`
	StopReason           string     `json:"stop_reason"`
	SlotReleased         bool       `json:"slot_released"`
	CreatedAt            time.Time  `json:"created_at"`
	LegacySourceID       *string    `json:"legacy_source_id,omitempty"`
}

type Submission struct {
	Operation operations.Receipt `json:"operation"`
	Run       Run                `json:"run"`
}

type StopSubmission struct {
	Operation operations.Receipt `json:"operation"`
	Run       Run                `json:"run"`
}

type Options struct {
	RuntimeRoot   string
	MaxActive     int
	MaxQueued     int
	Builder       Config
	Notifications *notify.Service
}
