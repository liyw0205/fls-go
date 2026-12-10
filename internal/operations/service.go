package operations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"fls-go/internal/store"
)

type Service struct {
	db        *sql.DB
	now       func() time.Time
	database  *store.Store
	previewMu sync.RWMutex
	previews  map[string]PreviewHandler
}

func New(database *store.Store) *Service {
	return &Service{db: database.DB, now: time.Now, database: database, previews: make(map[string]PreviewHandler)}
}

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Service) load(ctx context.Context, db reader, principal, predicate, value string) (Receipt, error) {
	var receipt Receipt
	var original, resource, result sql.NullString
	var created, updated string
	err := db.QueryRowContext(ctx, `SELECT o.id,r.request_id,o.idempotency_key,o.kind,o.resource_type,o.resource_id,
o.intent_hash,o.state,o.code,o.message,
CASE WHEN length(CAST(o.result_json AS BLOB)) <= ? THEN o.result_json ELSE NULL END,
o.version,o.created_at,o.updated_at
FROM operations o LEFT JOIN operation_requests r ON r.principal=o.principal AND r.operation_id=o.id AND r.original=1
WHERE o.principal=? AND `+predicate+`=?`, MaxJSON, principal, value).Scan(&receipt.ID, &original, &receipt.key, &receipt.Kind, &receipt.ResourceType, &resource, &receipt.IntentHash, &receipt.State, &receipt.Code, &receipt.Message, &result, &receipt.Version, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, ErrNotFound
	}
	if err != nil {
		return Receipt{}, err
	}
	if !original.Valid || !result.Valid || !ValidRequestID(original.String) || !validHex(receipt.IntentHash, 64) || !validHex(receipt.Version, 64) || !validState(receipt.State) || !namePattern.MatchString(receipt.Kind) || !namePattern.MatchString(receipt.ResourceType) || resource.Valid && !cleanText(resource.String, 200, false) {
		return Receipt{}, ErrCorrupt
	}
	receipt.RequestID = original.String
	if resource.Valid {
		receipt.ResourceID = &resource.String
	}
	receipt.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Receipt{}, ErrCorrupt
	}
	receipt.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Receipt{}, ErrCorrupt
	}
	object, err := canonicalJSON([]byte(result.String))
	if err != nil || object.Type != "object" || !cleanText(receipt.Code, 64, true) || !cleanText(receipt.Message, 2048, true) {
		return Receipt{}, ErrCorrupt
	}
	receipt.Result = json.RawMessage(result.String)
	rows, err := db.QueryContext(ctx, `SELECT seq,phase,state,
CASE WHEN length(CAST(diagnostic_json AS BLOB)) <= 12*1024 THEN diagnostic_json ELSE NULL END,created_at
FROM operation_events WHERE operation_id=? ORDER BY seq LIMIT ?`, receipt.ID, MaxEvents+1)
	if err != nil {
		return Receipt{}, err
	}
	defer rows.Close()
	receipt.Events = make([]Event, 0)
	for rows.Next() {
		var event Event
		var diagnostic sql.NullString
		var at string
		if err := rows.Scan(&event.Seq, &event.Phase, &event.State, &diagnostic, &at); err != nil {
			return Receipt{}, err
		}
		var details struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if !diagnostic.Valid {
			return Receipt{}, ErrCorrupt
		}
		object, err := canonicalJSON([]byte(diagnostic.String))
		if err != nil || object.Type != "object" || json.Unmarshal([]byte(diagnostic.String), &details) != nil || event.Seq != len(receipt.Events)+1 || !validState(event.State) || !namePattern.MatchString(event.Phase) || !cleanText(details.Code, 64, true) || !cleanText(details.Message, 2048, true) {
			return Receipt{}, ErrCorrupt
		}
		event.Code, event.Message = details.Code, details.Message
		event.CreatedAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return Receipt{}, ErrCorrupt
		}
		receipt.Events = append(receipt.Events, event)
	}
	if err := rows.Err(); err != nil {
		return Receipt{}, err
	}
	if len(receipt.Events) > MaxEvents {
		return Receipt{}, ErrCapacity
	}
	if len(receipt.Events) == 0 || receipt.Events[len(receipt.Events)-1].State != receipt.State {
		return Receipt{}, ErrCorrupt
	}
	return receipt, nil
}

func (s *Service) Get(ctx context.Context, principal, id string) (Receipt, error) {
	if !cleanText(principal, 200, false) || !cleanText(id, 200, false) {
		return Receipt{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	receipt, err := s.load(ctx, tx, principal, "o.id", id)
	if err != nil {
		return Receipt{}, err
	}
	return receipt, tx.Commit()
}

func (s *Service) ByRequest(ctx context.Context, principal, id string) (Receipt, error) {
	if !cleanText(principal, 200, false) || !ValidRequestID(id) {
		return Receipt{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	var operation string
	err = tx.QueryRowContext(ctx, "SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?", principal, id).Scan(&operation)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, ErrNotFound
	}
	if err != nil {
		return Receipt{}, err
	}
	receipt, err := s.load(ctx, tx, principal, "o.id", operation)
	if err != nil {
		return Receipt{}, err
	}
	return receipt, tx.Commit()
}

func (s *Service) alias(ctx context.Context, tx *sql.Tx, request Request, receipt Receipt, original bool) error {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?", request.Principal, request.RequestID).Scan(&id)
	if err == nil {
		if id != receipt.ID {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM operation_requests").Scan(&count); err != nil {
		return err
	}
	if count >= MaxRequests {
		return ErrCapacity
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO operation_requests(principal,request_id,operation_id,original,created_at) VALUES(?,?,?,?,?)", request.Principal, request.RequestID, receipt.ID, original, s.now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Service) claimIntent(ctx context.Context, tx *sql.Tx, request Request, digest string) (Claim, error) {
	var aliasID string
	err := tx.QueryRowContext(ctx, "SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?", request.Principal, request.RequestID).Scan(&aliasID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Claim{}, err
	}
	receipt, err := s.load(ctx, tx, request.Principal, "o.idempotency_key", request.Key)
	if err == nil {
		if receipt.IntentHash != digest || aliasID != "" && aliasID != receipt.ID {
			return Claim{}, ErrConflict
		}
		if err := s.alias(ctx, tx, request, receipt, false); err != nil {
			return Claim{}, err
		}
		return Claim{Receipt: receipt}, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Claim{}, err
	}
	if aliasID != "" {
		return Claim{}, ErrConflict
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM operations").Scan(&count); err != nil {
		return Claim{}, err
	}
	if count >= MaxOperations {
		return Claim{}, ErrCapacity
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Claim{}, err
	}
	now := s.now().UTC()
	receipt = Receipt{ID: "op_" + hex.EncodeToString(random[:]), RequestID: request.RequestID, Kind: request.Intent.Kind, ResourceType: request.Intent.ResourceType, IntentHash: digest, State: "accepted", Result: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now, key: request.Key}
	if request.Intent.ResourceID != "" {
		id := request.Intent.ResourceID
		receipt.ResourceID = &id
	}
	receipt.Events = []Event{{Seq: 1, Phase: "prepare", State: "prepared", CreatedAt: now}, {Seq: 2, Phase: "accept", State: "accepted", CreatedAt: now}}
	stamp(&receipt)
	_, err = tx.ExecContext(ctx, `INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,result_json,version,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,'accepted','{}',?,?,?)`, receipt.ID, request.Principal, request.Key, receipt.Kind, receipt.ResourceType, receipt.ResourceID, digest, receipt.Version, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		return Claim{}, err
	}
	if err := s.alias(ctx, tx, request, receipt, true); err != nil {
		return Claim{}, err
	}
	for _, event := range receipt.Events {
		if err := appendEvent(ctx, tx, receipt.ID, event); err != nil {
			return Claim{}, err
		}
	}
	return Claim{Receipt: receipt, Owner: true}, nil
}

func (s *Service) Claim(ctx context.Context, request Request) (Claim, error) {
	digest, err := requestDigest(request)
	if err != nil {
		return Claim{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Claim{}, err
	}
	defer tx.Rollback()
	claim, err := s.claim(ctx, tx, request, digest)
	if err != nil {
		return Claim{}, err
	}
	return claim, tx.Commit()
}

// ClaimTx joins a database-only action or job submission in its transaction.
func (s *Service) ClaimTx(ctx context.Context, tx *sql.Tx, request Request) (Claim, error) {
	digest, err := requestDigest(request)
	if err != nil {
		return Claim{}, err
	}
	return s.claim(ctx, tx, request, digest)
}

func requestDigest(request Request) (string, error) {
	if !ValidRequestID(request.RequestID) || !ValidRequestID(request.Key) {
		return "", ErrInvalid
	}
	return Digest(request.Principal, request.Intent)
}

func stamp(receipt *Receipt) {
	previous := receipt.Version
	receipt.Version = ""
	data, _ := json.Marshal(struct {
		Previous string
		Receipt  *Receipt
	}{previous, receipt})
	digest := sha256.Sum256(data)
	receipt.Version = hex.EncodeToString(digest[:])
}

func appendEvent(ctx context.Context, tx *sql.Tx, id string, event Event) error {
	diagnostic, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{event.Code, event.Message})
	_, err := tx.ExecContext(ctx, "INSERT INTO operation_events(operation_id,seq,phase,state,diagnostic_json,created_at) VALUES(?,?,?,?,?,?)", id, event.Seq, event.Phase, event.State, string(diagnostic), event.CreatedAt.Format(time.RFC3339Nano))
	return err
}

func validState(state string) bool {
	switch state {
	case "prepared", "accepted", "running", "succeeded", "failed", "cancelled", "partial", "unknown", "rejected":
		return true
	}
	return false
}

func permitted(from, to string) bool {
	if from == to && (from == "accepted" || from == "running") {
		return true
	}
	switch from {
	case "prepared":
		return to == "accepted" || to == "rejected" || to == "unknown"
	case "accepted":
		return to == "running" || to == "cancelled" || to == "rejected" || to == "unknown"
	case "running":
		return to == "succeeded" || to == "failed" || to == "cancelled" || to == "partial" || to == "unknown"
	}
	return false
}

func (s *Service) change(ctx context.Context, tx *sql.Tx, principal string, receipt Receipt, change Change, recovery bool) (Receipt, error) {
	return s.changeAllowed(ctx, tx, principal, receipt, change, recovery, false)
}

func (s *Service) changeAllowed(ctx context.Context, tx *sql.Tx, principal string, receipt Receipt, change Change, recovery, reconcile bool) (Receipt, error) {
	if !permitted(receipt.State, change.State) && !(reconcile && receipt.State == "unknown" && terminal(change.State) && change.Phase == "reconcile") {
		return Receipt{}, ErrTransition
	}
	if !namePattern.MatchString(change.Phase) || change.Code != "" && !namePattern.MatchString(change.Code) || !cleanText(change.Message, 2048, true) {
		return Receipt{}, ErrInvalid
	}
	limit := MaxEvents - 1
	if recovery {
		limit = MaxEvents
	}
	if len(receipt.Events) >= limit {
		return Receipt{}, ErrCapacity
	}
	if change.ResourceID != nil {
		if !cleanText(*change.ResourceID, 200, false) || receipt.ResourceID != nil && *receipt.ResourceID != *change.ResourceID {
			return Receipt{}, ErrInvalid
		}
		id := *change.ResourceID
		receipt.ResourceID = &id
	}
	if change.Result != nil {
		object, err := canonicalJSON(change.Result)
		if err != nil || object.Type != "object" {
			return Receipt{}, ErrInvalid
		}
		receipt.Result = append(json.RawMessage(nil), change.Result...)
	}
	previous := receipt.Version
	receipt.State, receipt.Code, receipt.Message = change.State, change.Code, change.Message
	receipt.UpdatedAt = s.now().UTC()
	event := Event{Seq: len(receipt.Events) + 1, Phase: change.Phase, State: change.State, Code: change.Code, Message: change.Message, CreatedAt: receipt.UpdatedAt}
	receipt.Events = append(receipt.Events, event)
	stamp(&receipt)
	result, err := tx.ExecContext(ctx, "UPDATE operations SET state=?,code=?,message=?,result_json=?,resource_id=?,version=?,updated_at=? WHERE principal=? AND id=? AND version=?", receipt.State, receipt.Code, receipt.Message, string(receipt.Result), receipt.ResourceID, receipt.Version, receipt.UpdatedAt.Format(time.RFC3339Nano), principal, receipt.ID, previous)
	if err != nil {
		return Receipt{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Receipt{}, err
	}
	if count != 1 {
		return Receipt{}, ErrStale
	}
	if err := appendEvent(ctx, tx, receipt.ID, event); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

func terminal(state string) bool {
	switch state {
	case "succeeded", "failed", "cancelled", "partial":
		return true
	default:
		return false
	}
}

func (s *Service) ReconcileTx(ctx context.Context, tx *sql.Tx, principal, id, version string, change Change) (Receipt, error) {
	if tx == nil || !cleanText(principal, 200, false) || !cleanText(id, 200, false) || !validHex(version, 64) || change.Phase != "reconcile" || !terminal(change.State) {
		return Receipt{}, ErrInvalid
	}
	receipt, err := s.load(ctx, tx, principal, "o.id", id)
	if err != nil {
		return Receipt{}, err
	}
	if receipt.Version != version {
		return Receipt{}, ErrStale
	}
	if receipt.State != "unknown" {
		return Receipt{}, ErrTransition
	}
	return s.changeAllowed(ctx, tx, principal, receipt, change, false, true)
}

func (s *Service) Advance(ctx context.Context, principal, id, version string, change Change) (Receipt, error) {
	if !cleanText(principal, 200, false) || !cleanText(id, 200, false) || !validHex(version, 64) {
		return Receipt{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	receipt, err := s.load(ctx, tx, principal, "o.id", id)
	if err != nil {
		return Receipt{}, err
	}
	if receipt.Version != version {
		return Receipt{}, ErrStale
	}
	receipt, err = s.change(ctx, tx, principal, receipt, change, false)
	if err != nil {
		return Receipt{}, err
	}
	return receipt, tx.Commit()
}

func (s *Service) AdvanceTx(ctx context.Context, tx *sql.Tx, principal, id, version string, change Change) (Receipt, error) {
	if !cleanText(principal, 200, false) || !cleanText(id, 200, false) || !validHex(version, 64) {
		return Receipt{}, ErrInvalid
	}
	receipt, err := s.load(ctx, tx, principal, "o.id", id)
	if err != nil {
		return Receipt{}, err
	}
	if receipt.Version != version {
		return Receipt{}, ErrStale
	}
	return s.change(ctx, tx, principal, receipt, change, false)
}

func (s *Service) GetTx(ctx context.Context, tx *sql.Tx, principal, id string) (Receipt, error) {
	return s.load(ctx, tx, principal, "o.id", id)
}

// Execute is for database-only actions. The callback must use this transaction;
// any callback error rolls back the mutation, receipt, and request aliases.
func (s *Service) Execute(ctx context.Context, request Request, action func(context.Context, *sql.Tx) (Change, error)) (Receipt, error) {
	digest, err := requestDigest(request)
	if err != nil || action == nil {
		return Receipt{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	claim, err := s.claim(ctx, tx, request, digest)
	if err != nil {
		return Receipt{}, err
	}
	if !claim.Owner {
		return claim.Receipt, tx.Commit()
	}
	receipt, err := s.change(ctx, tx, request.Principal, claim.Receipt, Change{State: "running", Phase: "execute"}, false)
	if err != nil {
		return Receipt{}, err
	}
	change, err := action(ctx, tx)
	if err != nil {
		return Receipt{}, err
	}
	if change.State == "" {
		change.State = "succeeded"
	}
	if change.Phase == "" {
		change.Phase = "complete"
	}
	if change.State != "succeeded" && change.State != "failed" && change.State != "partial" && change.State != "cancelled" {
		return Receipt{}, ErrInvalid
	}
	receipt, err = s.change(ctx, tx, request.Principal, receipt, change, false)
	if err != nil {
		return Receipt{}, err
	}
	return receipt, tx.Commit()
}

// The caller holds the instance lock and has not started workers or HTTP yet.
// Missing completion evidence becomes unknown, never an automatic re-execution.
func (s *Service) Recover(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.RecoverTx(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) RecoverTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT principal,id FROM operations WHERE state IN ('prepared','accepted','running') ORDER BY id LIMIT ?", MaxOperations+1)
	if err != nil {
		return err
	}
	type identity struct{ principal, id string }
	var pending []identity
	for rows.Next() {
		var item identity
		if err := rows.Scan(&item.principal, &item.id); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, item)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	if len(pending) > MaxOperations {
		return ErrCapacity
	}
	for _, item := range pending {
		receipt, err := s.load(ctx, tx, item.principal, "o.id", item.id)
		if err != nil {
			return err
		}
		if _, err := s.change(ctx, tx, item.principal, receipt, Change{State: "unknown", Phase: "recovery", Code: "restart_unknown", Message: "No durable completion evidence is available after restart"}, true); err != nil {
			return err
		}
	}
	return nil
}
