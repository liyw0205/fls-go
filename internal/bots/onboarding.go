package bots

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"regexp"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
)

var testID = regexp.MustCompile(`^job_[a-f0-9]{32}$`)
var testVersion = regexp.MustCompile(`^[a-f0-9]{64}$`)

type TestEvidence struct {
	Kind        string `json:"kind"`
	BotRevision int64  `json:"bot_revision"`
	BindingID   string `json:"binding_id"`
	TestID      string `json:"test_id"`
	TestVersion string `json:"test_version"`
}

func (e TestEvidence) Valid() bool {
	return (e.Kind == "telegram" || e.Kind == "qq" || e.Kind == "onebot-v11") && e.BotRevision > 0 && bindingID.MatchString(e.BindingID) && testID.MatchString(e.TestID) && testVersion.MatchString(e.TestVersion)
}

// Use the original identity test and current authorization in the caller's transaction; never send.
func (s *Service) ConfirmTestTx(ctx context.Context, tx *sql.Tx, queue *jobs.Service, principal string, evidence TestEvidence) error {
	if !evidence.Valid() || queue == nil {
		return ErrInvalid
	}
	adapter := s.ForKind(evidence.Kind)
	if adapter == nil {
		return ErrInvalid
	}
	state, _, _, err := adapter.notificationBinding(ctx, tx, principal, notify.BotTarget{Kind: evidence.Kind, BindingID: evidence.BindingID, Revision: evidence.BotRevision})
	if err != nil {
		return err
	}
	job, err := queue.GetTx(ctx, tx, principal, evidence.TestID)
	if err != nil {
		return err
	}
	if job.Version != evidence.TestVersion {
		return operations.ErrStale
	}
	if job.Kind != adapter.testKind() || job.ResourceType != "bot_test" || job.ResourceID == nil || *job.ResourceID != evidence.Kind || job.Status != "succeeded" || job.Code != "" || job.CancelRequested {
		return operations.ErrTransition
	}
	var input struct {
		Revision int64 `json:"revision"`
	}
	var result struct {
		Kind     string `json:"kind"`
		Revision int64  `json:"revision"`
		SelfID   string `json:"self_id"`
		Tested   bool   `json:"tested"`
	}
	for _, value := range []struct {
		data   json.RawMessage
		target any
	}{{job.Input, &input}, {job.Result, &result}} {
		decoder := json.NewDecoder(bytes.NewReader(value.data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(value.target) != nil {
			return operations.ErrCorrupt
		}
	}
	validSelf := validID(result.SelfID, true)
	if evidence.Kind == "qq" {
		validSelf = qqOpenID.MatchString(result.SelfID)
	}
	if input.Revision != evidence.BotRevision || result.Revision != input.Revision || result.Kind != evidence.Kind || !result.Tested || !validSelf || evidence.Kind == "onebot-v11" && result.SelfID != state.SelfID {
		return operations.ErrCorrupt
	}
	return nil
}
