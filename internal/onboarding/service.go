package onboarding

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"fls-go/internal/bots"
	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrInvalid     = errors.New("invalid onboarding step")
	ErrUnavailable = errors.New("onboarding state requires maintenance")
)

type Step struct {
	Status                 string               `json:"status"`
	ConfigurationAvailable bool                 `json:"configuration_available"`
	Configuration          *notify.TestEvidence `json:"configuration,omitempty"`
}

type BotStep struct {
	Status                 string             `json:"status"`
	ConfigurationAvailable bool               `json:"configuration_available"`
	Configuration          *bots.TestEvidence `json:"configuration,omitempty"`
}

type State struct {
	Revision     int64   `json:"revision"`
	Notification Step    `json:"notification"`
	Bots         BotStep `json:"bots"`
	NextStep     string  `json:"next_step"`
	Complete     bool    `json:"complete"`
}

type Service struct {
	db     *sql.DB
	ops    *operations.Service
	notify *notify.Service
	jobs   *jobs.Service
	bots   *bots.Service
}

func New(database *store.Store, receipts *operations.Service, notifications *notify.Service, queue *jobs.Service, botService *bots.Service) *Service {
	return &Service{db: database.DB, ops: receipts, notify: notifications, jobs: queue, bots: botService}
}

func makeState(revision int64, notification, bots string) State {
	state := State{
		Revision:     revision,
		Notification: Step{Status: notification},
		Bots:         BotStep{Status: bots},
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

func (s *Service) read(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (State, error) {
	var revision int64
	var notification, botStatus string
	var channel, job, version sql.NullString
	var channelRevision sql.NullInt64
	var kind, binding, test, testVersion sql.NullString
	var botRevision sql.NullInt64
	if err := query.QueryRowContext(ctx, "SELECT revision,notification_state,bots_state,notification_channel_id,notification_channel_revision,notification_job_id,notification_job_version,bot_kind,bot_revision,bot_binding_id,bot_test_id,bot_test_version FROM onboarding_state WHERE singleton=1").Scan(&revision, &notification, &botStatus, &channel, &channelRevision, &job, &version, &kind, &botRevision, &binding, &test, &testVersion); err != nil {
		return State{}, err
	}
	if revision < 1 || !validStatus(notification) && notification != "configured" || !validStatus(botStatus) && botStatus != "configured" {
		return State{}, ErrUnavailable
	}
	state := makeState(revision, notification, botStatus)
	state.Notification.ConfigurationAvailable = s.notify != nil && s.jobs != nil
	state.Bots.ConfigurationAvailable = s.bots != nil && s.jobs != nil
	if notification == "configured" {
		evidence := notify.TestEvidence{ChannelID: channel.String, ChannelRevision: channelRevision.Int64, DeliveryID: job.String, DeliveryVersion: version.String}
		if !evidence.Valid() {
			return State{}, ErrUnavailable
		}
		state.Notification.Configuration = &evidence
	} else if channel.Valid || channelRevision.Valid || job.Valid || version.Valid {
		return State{}, ErrUnavailable
	}
	if botStatus == "configured" {
		evidence := bots.TestEvidence{Kind: kind.String, BotRevision: botRevision.Int64, BindingID: binding.String, TestID: test.String, TestVersion: testVersion.String}
		if !evidence.Valid() {
			return State{}, ErrUnavailable
		}
		state.Bots.Configuration = &evidence
	} else if kind.Valid || botRevision.Valid || binding.Valid || test.Valid || testVersion.Valid {
		return State{}, ErrUnavailable
	}
	return state, nil
}

func validStatus(value string) bool {
	return value == "pending" || value == "skipped" || value == "not_required"
}

func (s *Service) Get(ctx context.Context) (State, error) {
	return s.read(ctx, s.db)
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
		state, err := s.read(ctx, tx)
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
		state, err = s.read(ctx, tx)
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

func (s *Service) ConfigureNotification(ctx context.Context, request operations.Request, revision int64, evidence notify.TestEvidence) (operations.Receipt, error) {
	if revision < 1 || !evidence.Valid() || s.ops == nil {
		return operations.Receipt{}, ErrInvalid
	}
	if s.notify == nil || s.jobs == nil {
		return operations.Receipt{}, ErrUnavailable
	}
	options, _ := json.Marshal(evidence)
	request.Intent = operations.Intent{Kind: "onboarding.configure", ResourceType: "onboarding", ResourceID: "panel", Revisions: map[string]int64{"onboarding": revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		state, err := s.read(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if state.Revision != revision {
			return operations.Change{}, operations.ErrStale
		}
		if state.NextStep != "notification" || state.Notification.Status != "pending" {
			return operations.Change{}, ErrInvalid
		}
		if err = s.notify.ConfirmTestTx(ctx, tx, s.jobs, request.Principal, evidence); err != nil {
			return operations.Change{}, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE onboarding_state SET notification_state='configured',notification_channel_id=?,notification_channel_revision=?,notification_job_id=?,notification_job_version=?,revision=revision+1,updated_at=? WHERE singleton=1 AND revision=?", evidence.ChannelID, evidence.ChannelRevision, evidence.DeliveryID, evidence.DeliveryVersion, time.Now().UTC().Format(time.RFC3339Nano), revision)
		if err != nil {
			return operations.Change{}, err
		}
		state, err = s.read(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		result, err := json.Marshal(map[string]State{"onboarding": state})
		return operations.Change{Phase: "configure", Result: result, ResourceID: ptr("panel")}, err
	})
}

func ptr(value string) *string { return &value }

func (s *Service) ConfigureBots(ctx context.Context, request operations.Request, revision int64, evidence bots.TestEvidence) (operations.Receipt, error) {
	if revision < 1 || !evidence.Valid() || s.ops == nil {
		return operations.Receipt{}, ErrInvalid
	}
	if s.bots == nil || s.jobs == nil {
		return operations.Receipt{}, ErrUnavailable
	}
	options, _ := json.Marshal(evidence)
	request.Intent = operations.Intent{Kind: "onboarding.configure", ResourceType: "onboarding", ResourceID: "panel", Revisions: map[string]int64{"onboarding": revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		state, err := s.read(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if state.Revision != revision {
			return operations.Change{}, operations.ErrStale
		}
		if state.NextStep != "bots" || state.Bots.Status != "pending" {
			return operations.Change{}, ErrInvalid
		}
		if err = s.bots.ConfirmTestTx(ctx, tx, s.jobs, request.Principal, evidence); err != nil {
			return operations.Change{}, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE onboarding_state SET bots_state='configured',bot_kind=?,bot_revision=?,bot_binding_id=?,bot_test_id=?,bot_test_version=?,revision=revision+1,updated_at=? WHERE singleton=1 AND revision=?", evidence.Kind, evidence.BotRevision, evidence.BindingID, evidence.TestID, evidence.TestVersion, time.Now().UTC().Format(time.RFC3339Nano), revision)
		if err != nil {
			return operations.Change{}, err
		}
		state, err = s.read(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		result, err := json.Marshal(map[string]State{"onboarding": state})
		return operations.Change{Phase: "configure", Result: result, ResourceID: ptr("panel")}, err
	})
}
