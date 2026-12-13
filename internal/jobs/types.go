package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
)

const MaxPerKind = 100

var (
	ErrQueue       = errors.New("job queue is full")
	ErrClosed      = errors.New("job service is not accepting work")
	ErrUnsupported = errors.New("job action is not registered")
)

type Job struct {
	ID              string          `json:"id"`
	Kind            string          `json:"kind"`
	OperationID     string          `json:"operation_id"`
	Status          string          `json:"status"`
	ResourceType    string          `json:"resource_type"`
	ResourceID      *string         `json:"resource_id"`
	Progress        json.RawMessage `json:"progress"`
	Result          json.RawMessage `json:"result"`
	Code            string          `json:"code"`
	Message         string          `json:"message"`
	CancelRequested bool            `json:"cancel_requested"`
	Version         string          `json:"version"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	Principal       string          `json:"-"`
	Input           json.RawMessage `json:"-"`
}

type Submission struct {
	Operation operations.Receipt `json:"operation"`
	Job       Job                `json:"job"`
}

type Page struct {
	Items    []Job `json:"items"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
	Total    int   `json:"total"`
}

type Progress func(json.RawMessage) error
type Handler func(context.Context, Job, Progress) (operations.Change, error)
type Admission func(context.Context, *sql.Tx, string) (json.RawMessage, *string, error)
type Reconciler func(context.Context, *sql.Tx, Job, string) (operations.Change, error)
type Options struct {
	Workers, Queue int
	PerKindLimit   map[string]int
}
