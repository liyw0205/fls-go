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
type deliverySpec struct {
	Snapshot Snapshot `json:"snapshot"`
	RetryOf  string   `json:"retry_of"`
}
type Delivery struct {
	Job      jobs.Job `json:"job"`
	Snapshot Snapshot `json:"snapshot"`
	RetryOf  string   `json:"retry_of"`
}
type DeliveryPage struct {
	Items    []Delivery `json:"items"`
	Page     int        `json:"page"`
	PageSize int        `json:"page_size"`
	Total    int        `json:"total"`
}

func deliverySnapshot(c Channel) Snapshot { return Snapshot{c.ID, c.Name, c.Channel, c.Revision} }
func decodeDelivery(job jobs.Job) (deliverySpec, error) {
	var spec deliverySpec
	if job.Kind != DeliveryKind || job.ResourceType != "notification_delivery" || json.Unmarshal(job.Input, &spec) != nil || !channelID.MatchString(spec.Snapshot.ID) || spec.Snapshot.Revision < 1 || !validText(spec.Snapshot.Name, 200, false) || spec.Snapshot.Name == "" || job.ResourceID == nil || *job.ResourceID != spec.Snapshot.ID || spec.RetryOf != "" && !deliveryID.MatchString(spec.RetryOf) {
		return spec, operations.ErrCorrupt
	}
	if _, ok := definition(spec.Snapshot.Channel); !ok {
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
	return Delivery{job, spec.Snapshot, spec.RetryOf}, nil
}
func (s *Service) ListDeliveries(ctx context.Context, queue *jobs.Service, principal string, page, size int) (DeliveryPage, error) {
	result, err := queue.List(ctx, principal, DeliveryKind, "", page, size)
	if err != nil {
		return DeliveryPage{}, err
	}
	response := DeliveryPage{Items: []Delivery{}, Page: result.Page, PageSize: result.PageSize, Total: result.Total}
	for _, job := range result.Items {
		spec, err := decodeDelivery(job)
		if err != nil {
			return DeliveryPage{}, err
		}
		response.Items = append(response.Items, Delivery{job, spec.Snapshot, spec.RetryOf})
	}
	return response, nil
}
func (s *Service) Retry(ctx context.Context, request operations.Request, queue *jobs.Service, id, version string, revision int64) (jobs.Submission, error) {
	if !deliveryID.MatchString(id) || !deliveryVersion.MatchString(version) || revision < 1 {
		return jobs.Submission{}, ErrConfig
	}
	options, _ := json.Marshal(map[string]any{"retry_of": id, "channel_revision": revision})
	request.Intent = operations.Intent{Kind: DeliveryKind, ResourceType: "notification_delivery", Versions: map[string]string{"job": version}, Options: options}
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
		spec = deliverySpec{Snapshot: deliverySnapshot(c), RetryOf: id}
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
		data, err := json.Marshal(spec)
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
	if err := tx.Commit(); err != nil {
		return operations.Change{}, err
	}
	if ctx.Err() != nil {
		return finish("cancelled", "delivery_cancelled")
	}
	err = s.sender.Send(ctx, c.Channel, config, "FLS notification test", "Notification channel verification.")
	if err == nil {
		return finish("succeeded", "")
	}
	if errors.Is(err, ErrConfig) {
		return finish("failed", "channel_invalid")
	}
	if errors.Is(err, ErrFailed) {
		return finish("failed", "delivery_rejected")
	}
	return finish("unknown", "delivery_unknown")
}
