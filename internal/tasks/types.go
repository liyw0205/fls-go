package tasks

import (
	"errors"
	"time"
)

var (
	ErrInvalid     = errors.New("invalid task input or reference")
	ErrStale       = errors.New("task revision changed")
	ErrBusy        = errors.New("task execution has not released its slot")
	ErrUnsupported = errors.New("task action requires an unavailable scheduler or runner")
)

type Notify struct {
	Mode string   `json:"mode"`
	IDs  []string `json:"ids"`
}
type Delay struct {
	Mode    string `json:"mode"`
	Seconds int    `json:"seconds"`
}
type Retry struct {
	Attempts        int `json:"attempts"`
	IntervalSeconds int `json:"interval_seconds"`
}
type Input struct {
	Name         string              `json:"name"`
	Remark       string              `json:"remark"`
	Command      string              `json:"command"`
	Cron         string              `json:"cron"`
	ConfigPath   *string             `json:"config_path"`
	CollectionID *string             `json:"collection_id"`
	ProxyID      *string             `json:"proxy_id"`
	Enabled      *bool               `json:"enabled"`
	Pinned       *bool               `json:"pinned"`
	Env          *map[string]*string `json:"env,omitempty"`
	Notify       Notify              `json:"notify"`
	RandomDelay  Delay               `json:"random_delay"`
	Retry        Retry               `json:"retry"`
}
type Task struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Remark        string          `json:"remark"`
	Command       string          `json:"command"`
	Cron          string          `json:"cron"`
	ConfigPath    *string         `json:"config_path"`
	CollectionID  *string         `json:"collection_id"`
	ProxyID       *string         `json:"proxy_id"`
	Enabled       bool            `json:"enabled"`
	Pinned        bool            `json:"pinned"`
	EnvSet        map[string]bool `json:"env_set"`
	Notify        Notify          `json:"notify"`
	RandomDelay   Delay           `json:"random_delay"`
	Retry         Retry           `json:"retry"`
	RunCount      int64           `json:"run_count"`
	Revision      int64           `json:"revision"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	LastRunAt     *string         `json:"last_run_at"`
	LastRunStatus *string         `json:"last_run_status"`
	LastRunLogID  *string         `json:"last_run_log_id"`
}
type Page struct {
	Items    []Task `json:"items"`
	Page     int    `json:"page"`
	PageSize int    `json:"page_size"`
	Total    int    `json:"total"`
}
type BulkItem struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}
type Bulk struct {
	Action       string     `json:"action"`
	Items        []BulkItem `json:"items"`
	CollectionID *string    `json:"collection_id,omitempty"`
}

type OnlineTask struct {
	Name       string            `json:"name"`
	Cron       string            `json:"cron"`
	Command    string            `json:"command"`
	Remark     string            `json:"remark"`
	ConfigPath string            `json:"config_path"`
	Variables  map[string]string `json:"var"`
	Enabled    *bool             `json:"enabled,omitempty"`
}
