package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

const DeliveryKind = "notifications.test"

var deliveryID = regexp.MustCompile(`^job_[a-f0-9]{32}$`)
var deliveryVersion = regexp.MustCompile(`^[a-f0-9]{64}$`)

type Snapshot struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Channel  string `json:"channel"`
	Revision int64  `json:"revision"`
}
type TestEvidence struct {
	ChannelID       string `json:"channel_id"`
	ChannelRevision int64  `json:"channel_revision"`
	DeliveryID      string `json:"delivery_id"`
	DeliveryVersion string `json:"delivery_version"`
}

func (e TestEvidence) Valid() bool {
	return channelID.MatchString(e.ChannelID) && e.ChannelRevision > 0 && deliveryID.MatchString(e.DeliveryID) && deliveryVersion.MatchString(e.DeliveryVersion)
}

// Confirmation uses the original successful test, not a current channel or event delivery alone.
func (s *Service) ConfirmTestTx(ctx context.Context, tx *sql.Tx, queue *jobs.Service, principal string, evidence TestEvidence) error {
	if !evidence.Valid() || queue == nil {
		return ErrConfig
	}
	c, _, err := s.load(ctx, tx, evidence.ChannelID)
	if err != nil {
		return err
	}
	if c.AuthBound {
		return ErrAuthBound
	}
	if !c.Enabled {
		return ErrDisabled
	}
	if c.Revision != evidence.ChannelRevision {
		return ErrStale
	}
	if err := s.validateBotTx(ctx, tx, principal, c); err != nil {
		return err
	}
	job, err := queue.GetTx(ctx, tx, principal, evidence.DeliveryID)
	if err != nil {
		return err
	}
	if job.Version != evidence.DeliveryVersion {
		return operations.ErrStale
	}
	spec, err := decodeDelivery(job)
	if err != nil {
		return err
	}
	if job.Kind != DeliveryKind || job.Status != "succeeded" || job.Code != "" || spec.Snapshot != deliverySnapshot(c) {
		return operations.ErrTransition
	}
	var result deliverySpec
	if json.Unmarshal(job.Result, &result) != nil || result.Snapshot != spec.Snapshot || result.RetryOf != spec.RetryOf || result.Event != nil || result.SystemEvent != nil || len(result.Cipher) != 0 {
		return operations.ErrCorrupt
	}
	return nil
}

type deliverySpec struct {
	Snapshot    Snapshot     `json:"snapshot"`
	RetryOf     string       `json:"retry_of"`
	Event       *RunEvent    `json:"event,omitempty"`
	SystemEvent *SystemEvent `json:"system_event,omitempty"`
	Script      *ScriptEvent `json:"script,omitempty"`
	Cipher      []byte       `json:"cipher,omitempty"`
}
type Delivery struct {
	Job         jobs.Job     `json:"job"`
	Snapshot    Snapshot     `json:"snapshot"`
	RetryOf     string       `json:"retry_of"`
	Event       *RunEvent    `json:"event,omitempty"`
	SystemEvent *SystemEvent `json:"system_event,omitempty"`
	Script      *ScriptEvent `json:"script,omitempty"`
}
type DeliveryPage struct {
	Items    []Delivery `json:"items"`
	Page     int        `json:"page"`
	PageSize int        `json:"page_size"`
	Total    int        `json:"total"`
	Pending  int        `json:"pending_count,omitempty"`
}

func deliverySnapshot(c Channel) Snapshot { return Snapshot{c.ID, c.Name, c.Channel, c.Revision} }
func validSnapshot(snapshot Snapshot) bool {
	_, ok := definition(snapshot.Channel)
	return ok && channelID.MatchString(snapshot.ID) && snapshot.Revision >= 1 && validText(snapshot.Name, 200, false) && snapshot.Name != ""
}

func validEventSpec(spec deliverySpec) bool {
	kinds := 0
	for _, present := range []bool{spec.Event != nil, spec.SystemEvent != nil, spec.Script != nil} {
		if present {
			kinds++
		}
	}
	if kinds != 1 {
		return false
	}
	if spec.SystemEvent != nil {
		return validSystemEvent(spec.SystemEvent)
	}
	if spec.Script != nil {
		return validScriptEvent(spec.Script)
	}
	event := spec.Event
	return runID.MatchString(event.RunID) && event.RetryAttempt >= 0 && event.RetryAttempt <= 5 &&
		(event.Status == "success" || event.Status == "failed" || event.Status == "start_failed" || event.Status == "timeout" || event.Status == "stopped" || event.Status == "unknown")
}

func decodeDelivery(job jobs.Job) (deliverySpec, error) {
	var spec deliverySpec
	if job.Kind != DeliveryKind && job.Kind != EventKind && job.Kind != ScriptKind || job.ResourceType != "notification_delivery" || json.Unmarshal(job.Input, &spec) != nil || !validSnapshot(spec.Snapshot) || job.ResourceID == nil || *job.ResourceID != spec.Snapshot.ID || spec.RetryOf != "" && !deliveryID.MatchString(spec.RetryOf) {
		return spec, operations.ErrCorrupt
	}
	if job.Kind == DeliveryKind && (spec.Event != nil || spec.SystemEvent != nil || spec.Script != nil || len(spec.Cipher) != 0) ||
		(job.Kind == EventKind || job.Kind == ScriptKind) && (!validEventSpec(spec) || len(spec.Cipher) < 29) {
		return spec, operations.ErrCorrupt
	}
	return spec, nil
}
func (s *Service) Test(ctx context.Context, request operations.Request, queue *jobs.Service, id string, revision int64) (jobs.Submission, error) {
	if !channelID.MatchString(id) || revision < 1 {
		return jobs.Submission{}, ErrConfig
	}
	options, _ := json.Marshal(map[string]any{"channel_id": id, "revision": revision})
	request.Intent = operations.Intent{Kind: DeliveryKind, ResourceType: "notification_delivery", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
		c, _, err := s.load(ctx, tx, id)
		if err != nil {
			return nil, nil, err
		}
		if c.AuthBound {
			return nil, nil, ErrAuthBound
		}
		if c.Revision != revision {
			return nil, nil, ErrStale
		}
		if !c.Enabled {
			return nil, nil, ErrDisabled
		}
		if err := s.validateBotTx(ctx, tx, request.Principal, c); err != nil {
			return nil, nil, err
		}
		data, err := json.Marshal(deliverySpec{Snapshot: deliverySnapshot(c)})
		return data, &id, err
	})
}
func (s *Service) GetDelivery(ctx context.Context, queue *jobs.Service, principal, id string) (Delivery, error) {
	if !deliveryID.MatchString(id) {
		return Delivery{}, ErrConfig
	}
	job, err := queue.Get(ctx, principal, id)
	if err != nil {
		return Delivery{}, err
	}
	spec, err := decodeDelivery(job)
	if err != nil {
		return Delivery{}, err
	}
	return Delivery{job, spec.Snapshot, spec.RetryOf, spec.Event, spec.SystemEvent, spec.Script}, nil
}
func (s *Service) ListDeliveries(ctx context.Context, queue *jobs.Service, principal string, page, size int) (DeliveryPage, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return DeliveryPage{}, ErrConfig
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DeliveryPage{}, err
	}
	defer tx.Rollback()
	response := DeliveryPage{Items: []Delivery{}, Page: page, PageSize: size}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM notification_events WHERE principal=? AND job_id IS NULL", principal).Scan(&response.Pending); err != nil {
		return DeliveryPage{}, err
	}
	where := "principal=? AND kind IN (?,?,?)"
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE "+where, principal, DeliveryKind, EventKind, ScriptKind).Scan(&response.Total); err != nil {
		return DeliveryPage{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM jobs WHERE "+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", principal, DeliveryKind, EventKind, ScriptKind, size, (page-1)*size)
	if err != nil {
		return DeliveryPage{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return DeliveryPage{}, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return DeliveryPage{}, err
	}
	for _, id := range ids {
		job, err := queue.GetTx(ctx, tx, principal, id)
		if err != nil {
			return DeliveryPage{}, err
		}
		spec, err := decodeDelivery(job)
		if err != nil {
			return DeliveryPage{}, err
		}
		response.Items = append(response.Items, Delivery{job, spec.Snapshot, spec.RetryOf, spec.Event, spec.SystemEvent, spec.Script})
	}
	return response, tx.Commit()
}
func (s *Service) Retry(ctx context.Context, request operations.Request, queue *jobs.Service, id, version string, revision int64) (jobs.Submission, error) {
	if !deliveryID.MatchString(id) || !deliveryVersion.MatchString(version) || revision < 1 {
		return jobs.Submission{}, ErrConfig
	}
	options, _ := json.Marshal(map[string]any{"retry_of": id, "channel_revision": revision})
	previous, err := queue.Get(ctx, request.Principal, id)
	if err != nil {
		return jobs.Submission{}, err
	}
	if _, err := decodeDelivery(previous); err != nil {
		return jobs.Submission{}, err
	}
	request.Intent = operations.Intent{Kind: previous.Kind, ResourceType: "notification_delivery", Versions: map[string]string{"job": version}, Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
		job, err := queue.GetTx(ctx, tx, request.Principal, id)
		if err != nil {
			return nil, nil, err
		}
		if job.Version != version {
			return nil, nil, operations.ErrStale
		}
		if job.Status != "failed" && job.Status != "unknown" && job.Status != "cancelled" {
			return nil, nil, operations.ErrTransition
		}
		spec, err := decodeDelivery(job)
		if err != nil {
			return nil, nil, err
		}
		c, _, err := s.load(ctx, tx, spec.Snapshot.ID)
		if err != nil {
			return nil, nil, err
		}
		if c.AuthBound {
			return nil, nil, ErrAuthBound
		}
		if c.Revision != revision {
			return nil, nil, ErrStale
		}
		if !c.Enabled {
			return nil, nil, ErrDisabled
		}
		if err := s.validateBotTx(ctx, tx, request.Principal, c); err != nil {
			return nil, nil, err
		}
		if job.Kind == EventKind || job.Kind == ScriptKind {
			payload, err := s.readMessage("notification_deliveries", job.ID, spec.Cipher)
			if err != nil {
				return nil, nil, err
			}
			plain, _ := json.Marshal(payload)
			spec.Cipher, err = s.database.SealSecret("notification_deliveries", jobID, "message", plain)
			if err != nil {
				return nil, nil, err
			}
		}
		spec.Snapshot, spec.RetryOf = deliverySnapshot(c), id
		data, err := json.Marshal(spec)
		return data, &c.ID, err
	})
}
func (s *Service) DeliveryHandler(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
	spec, err := decodeDelivery(job)
	if err != nil {
		return operations.Change{}, err
	}
	finish := func(state, code string) (operations.Change, error) {
		metadata := spec
		metadata.Cipher = nil
		data, err := json.Marshal(metadata)
		return operations.Change{State: state, Code: code, Result: data}, err
	}
	if ctx.Err() != nil {
		return finish("cancelled", "delivery_cancelled")
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return operations.Change{}, err
	}
	defer tx.Rollback()
	c, config, err := s.load(ctx, tx, spec.Snapshot.ID)
	if errors.Is(err, operations.ErrNotFound) {
		return finish("failed", "channel_missing")
	}
	if err != nil {
		return operations.Change{}, err
	}
	if c.Revision != spec.Snapshot.Revision {
		return finish("failed", "channel_changed")
	}
	if deliverySnapshot(c) != spec.Snapshot {
		return operations.Change{}, operations.ErrCorrupt
	}
	if c.AuthBound {
		return finish("failed", "auth_channel_protected")
	}
	if !c.Enabled {
		return finish("failed", "channel_disabled")
	}
	if err := s.validateBotTx(ctx, tx, job.Principal, c); err != nil {
		if errors.Is(err, ErrBotTarget) || errors.Is(err, ErrConfig) {
			return finish("failed", "bot_target_unavailable")
		}
		return operations.Change{}, err
	}
	if err := tx.Commit(); err != nil {
		return operations.Change{}, err
	}
	if ctx.Err() != nil {
		return finish("cancelled", "delivery_cancelled")
	}
	payload := eventMessage{"FLS notification test", "Notification channel verification."}
	if job.Kind == EventKind || job.Kind == ScriptKind {
		payload, err = s.readMessage("notification_deliveries", job.ID, spec.Cipher)
		if err != nil {
			return operations.Change{}, err
		}
	}
	sendCtx := WithChannelProxy(ctx, c.ProxyID)
	if c.Channel == "bot" {
		target, targetErr := botTarget(c.Fields)
		if targetErr != nil {
			return finish("failed", "channel_invalid")
		}
		err = s.bots.SendNotification(sendCtx, job.Principal, target, botMessage(payload.Title, payload.Content))
	} else {
		err = s.sender.Send(sendCtx, c.Channel, config, payload.Title, payload.Content)
	}
	if err == nil {
		return finish("succeeded", "")
	}
	if errors.Is(err, ErrConfig) {
		return finish("failed", "channel_invalid")
	}
	if errors.Is(err, ErrBotTarget) {
		return finish("failed", "bot_target_unavailable")
	}
	if errors.Is(err, ErrFailed) {
		return finish("failed", "delivery_rejected")
	}
	return finish("unknown", "delivery_unknown")
}
