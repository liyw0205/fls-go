package operations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// CompleteRestore resolves a restore receipt after the service restarted into
// the restored database. Depending on backup contents and timing, the receipt
// row may be absent, running, or marked unknown by startup recovery. This makes
// the final outcome durable and queryable by the original request ID.
func (s *Service) CompleteRestore(ctx context.Context, principal, id, requestID, key string, intent Intent, change Change) (Receipt, error) {
	if !cleanText(principal, 200, false) || !ValidRequestID(requestID) || key != "" && !ValidRequestID(key) || !terminal(change.State) {
		return Receipt{}, ErrInvalid
	}
	digest, err := Digest(principal, intent)
	if err != nil {
		return Receipt{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	now := s.now().UTC()
	receipt, loadErr := s.load(ctx, tx, principal, "o.id", id)
	if errors.Is(loadErr, ErrNotFound) {
		randomKey := key
		if key == "" {
			var random [16]byte
			if _, err := rand.Read(random[:]); err != nil {
				return Receipt{}, err
			}
			randomKey = hex.EncodeToString(random[:])
		}
		receipt = Receipt{
			ID: id, RequestID: requestID, Kind: intent.Kind, ResourceType: intent.ResourceType, ResourceID: &intent.ResourceID,
			IntentHash: digest, State: "running", Result: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now, key: randomKey,
		}
		receipt.Events = []Event{{Seq: 1, Phase: "prepare", State: "prepared", CreatedAt: now}, {Seq: 2, Phase: "accept", State: "accepted", CreatedAt: now}, {Seq: 3, Phase: "apply_restart", State: "running", CreatedAt: now}}
		stamp(&receipt)
		_, err = tx.ExecContext(ctx, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, receipt.ID, principal, receipt.key, receipt.Kind, receipt.ResourceType, receipt.ResourceID, digest, "running", "{}", receipt.Version, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
		if err != nil {
			return Receipt{}, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO operation_requests(principal,request_id,operation_id,original,created_at) VALUES(?,?,?,1,?)", principal, requestID, id, now.Format(time.RFC3339Nano)); err != nil {
			return Receipt{}, err
		}
		for _, event := range receipt.Events {
			if err := appendEvent(ctx, tx, receipt.ID, event); err != nil {
				return Receipt{}, err
			}
		}
		receipt, err = s.load(ctx, tx, principal, "o.id", id)
		if err != nil {
			return Receipt{}, err
		}
	} else if loadErr != nil {
		return Receipt{}, loadErr
	} else {
		// The restored database predates this request: make sure the caller's
		// original request ID alias resolves to this receipt.
		var existing string
		aliasErr := tx.QueryRowContext(ctx, "SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?", principal, requestID).Scan(&existing)
		if errors.Is(aliasErr, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx, "INSERT INTO operation_requests(principal,request_id,operation_id,original,created_at) VALUES(?,?,?,0,?)", principal, requestID, id, now.Format(time.RFC3339Nano)); err != nil {
				return Receipt{}, err
			}
		} else if aliasErr == nil && existing != id {
			return Receipt{}, ErrConflict
		} else if aliasErr != nil {
			return Receipt{}, aliasErr
		}
		if receipt.State == "succeeded" || receipt.State == "failed" {
			return receipt, tx.Commit()
		}
	}
	// Allow running/unknown -> succeeded/failed completion for a verified restore.
	if receipt.State != "running" && receipt.State != "unknown" {
		return Receipt{}, ErrTransition
	}
	if change.Phase == "" {
		change.Phase = "reconcile"
	}
	if len(receipt.Events) >= MaxEvents {
		return Receipt{}, ErrCapacity
	}
	receipt.State, receipt.Code, receipt.Message = change.State, change.Code, change.Message
	receipt.UpdatedAt = s.now().UTC()
	event := Event{Seq: len(receipt.Events) + 1, Phase: change.Phase, State: change.State, Code: change.Code, Message: change.Message, CreatedAt: receipt.UpdatedAt}
	receipt.Events = append(receipt.Events, event)
	if resource := change.ResourceID; resource != nil {
		receipt.ResourceID = resource
	}
	receipt.Result = append(json.RawMessage(nil), change.Result...)
	previousVersion := receipt.Version
	stamp(&receipt)
	_, err = tx.ExecContext(ctx, "UPDATE operations SET state=?,code=?,message=?,result_json=?,resource_id=?,version=?,updated_at=? WHERE principal=? AND id=? AND version=?",
		receipt.State, receipt.Code, receipt.Message, string(receipt.Result), receipt.ResourceID, receipt.Version, receipt.UpdatedAt.Format(time.RFC3339Nano), principal, receipt.ID, previousVersion)
	if err != nil {
		return Receipt{}, err
	}
	if err := appendEvent(ctx, tx, receipt.ID, event); err != nil {
		return Receipt{}, err
	}
	final, err := s.load(ctx, tx, principal, "o.id", id)
	if err != nil {
		return Receipt{}, err
	}
	return final, tx.Commit()
}
