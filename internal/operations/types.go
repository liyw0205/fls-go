package operations

import (
	"encoding/json"
	"errors"
	"time"
)

const (
	MaxOperations = 4096
	MaxRequests   = 4096
	MaxEvents     = 128
	MaxJSON       = 1024 * 1024
)

var (
	ErrInvalid    = errors.New("invalid operation request")
	ErrConflict   = errors.New("operation request identity conflicts with the original intent")
	ErrNotFound   = errors.New("operation receipt not found")
	ErrStale      = errors.New("operation receipt version changed")
	ErrTransition = errors.New("operation state transition is not permitted")
	ErrCapacity   = errors.New("operation evidence capacity exhausted")
	ErrCorrupt    = errors.New("operation evidence requires maintenance")
)

type Intent struct {
	Kind         string            `json:"kind"`
	ResourceType string            `json:"resource_type"`
	ResourceID   string            `json:"resource_id"`
	Revisions    map[string]int64  `json:"revisions"`
	Versions     map[string]string `json:"versions"`
	Options      json.RawMessage   `json:"options"`
}

type Request struct {
	Principal    string
	RequestID    string
	Key          string
	Confirmation string
	Intent       Intent
}

type Event struct {
	Seq       int       `json:"seq"`
	Phase     string    `json:"phase"`
	State     string    `json:"state"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

type Receipt struct {
	ID           string          `json:"id"`
	RequestID    string          `json:"request_id"`
	Kind         string          `json:"kind"`
	ResourceType string          `json:"resource_type"`
	ResourceID   *string         `json:"resource_id"`
	IntentHash   string          `json:"intent_hash"`
	State        string          `json:"state"`
	Code         string          `json:"code"`
	Message      string          `json:"message"`
	Result       json.RawMessage `json:"result"`
	Version      string          `json:"version"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	Events       []Event         `json:"events"`
	key          string
}

type Claim struct {
	Receipt Receipt
	Owner   bool
}

type Change struct {
	State      string
	Phase      string
	Code       string
	Message    string
	Result     json.RawMessage
	ResourceID *string
}
