package onboarding

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrInvalid     = errors.New("invalid onboarding step")
	ErrUnavailable = errors.New("onboarding state requires maintenance")
)

type Step struct {
	Status                 string `json:"status"`
	ConfigurationAvailable bool   `json:"configuration_available"`
}

type State struct {
	Revision     int64  `json:"revision"`
	Notification Step   `json:"notification"`
	Bots         Step   `json:"bots"`
	NextStep     string `json:"next_step"`
	Complete     bool   `json:"complete"`
}

type Service struct {
	db  *sql.DB
	ops *operations.Service
}

func New(database *store.Store, receipts *operations.Service) *Service {
	return &Service{db: database.DB, ops: receipts}
}

func makeState(revision int64, notification, bots string) State {
	state := State{
		Revision:     revision,
		Notification: Step{Status: notification},
		Bots:         Step{Status: bots},
	}
	if notification == "pending" {
		state.NextStep = "notification"
	} else if bots == "pending" {
		state.NextStep = "bots"
	} else {
		state.Complete = true
	}
	return state
}

func read(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (State, error) {
	var revision int64
	var notification, bots string
	if err := query.QueryRowContext(ctx, "SELECT revision,notification_state,bots_state FROM onboarding_state WHERE singleton=1").Scan(&revision, &notification, &bots); err != nil {
		return State{}, err
	}
	if revision < 1 || !validStatus(notification) || !validStatus(bots) {
		return State{}, ErrUnavailable
	}
	return makeState(revision, notification, bots), nil
}

func validStatus(value string) bool {
	return value == "pending" || value == "skipped" || value == "not_required"
}

func (s *Service) Get(ctx context.Context) (State, error) {
	return read(ctx, s.db)
}

func (s *Service) Skip(ctx context.Context, request operations.Request, step string, revision int64) (operations.Receipt, error) {
	if step != "notification" && step != "bots" || revision < 1 || s.ops == nil {
		return operations.Receipt{}, ErrInvalid
	}
	options, _ := json.Marshal(struct {
		Step   string `json:"step"`
		Action string `json:"action"`
	}{Step: step, Action: "skip"})
	request.Intent = operations.Intent{
		Kind: "onboarding.skip", ResourceType: "onboarding", ResourceID: "panel",
		Revisions: map[string]int64{"onboarding": revision}, Options: options,
	}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		state, err := read(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if state.Revision != revision {
			return operations.Change{}, operations.ErrStale
		}
		status := state.Notification.Status
		column := "notification_state"
		if step == "bots" {
			status = state.Bots.Status
			column = "bots_state"
		}
		if state.NextStep != step || status != "pending" {
			return operations.Change{}, ErrInvalid
		}
		_, err = tx.ExecContext(ctx, "UPDATE onboarding_state SET "+column+"='skipped',revision=revision+1,updated_at=? WHERE singleton=1 AND revision=?", time.Now().UTC().Format(time.RFC3339Nano), revision)
		if err != nil {
			return operations.Change{}, err
		}
		state, err = read(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		result, err := json.Marshal(map[string]State{"onboarding": state})
		if err != nil {
			return operations.Change{}, err
		}
		return operations.Change{Phase: "skip", Result: result, ResourceID: ptr("panel")}, nil
	})
}

func ptr(value string) *string { return &value }
