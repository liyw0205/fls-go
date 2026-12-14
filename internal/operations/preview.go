package operations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const MaxConfirmations = 4096

var (
	ErrUnsupported  = errors.New("operation preview is not available")
	ErrConfirmation = errors.New("operation confirmation is invalid, expired, or already consumed")
)

type PreviewRequest struct {
	Kind      string            `json:"kind"`
	Targets   []string          `json:"targets"`
	Revisions map[string]int64  `json:"revisions"`
	Versions  map[string]string `json:"versions"`
	Options   json.RawMessage   `json:"options"`
	// Principal is populated by Service.Preview and is not accepted from JSON.
	// Handlers that inspect durable records can use it for subject isolation.
	Principal string `json:"-"`
}

type PreviewItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	CanApply bool   `json:"can_apply"`
	Code     string `json:"code,omitempty"`
}

type PreviewDetails struct {
	Intent  Intent
	Items   []PreviewItem
	Effects map[string]any
}

type PreviewHandler func(context.Context, *sql.Tx, PreviewRequest) (PreviewDetails, error)

type Preview struct {
	Kind              string         `json:"kind"`
	Items             []PreviewItem  `json:"items"`
	Effects           map[string]any `json:"effects"`
	IntentHash        string         `json:"intent_hash"`
	ConfirmationToken string         `json:"confirmation_token"`
	ExpiresAt         time.Time      `json:"expires_at"`
}

type confirmationPayload struct {
	Hash    string `json:"hash"`
	Expires int64  `json:"expires"`
}

func (s *Service) RegisterPreview(kind string, handler PreviewHandler) error {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	if !namePattern.MatchString(kind) || handler == nil || s.previews[kind] != nil {
		return ErrInvalid
	}
	s.previews[kind] = handler
	return nil
}

func (s *Service) Preview(ctx context.Context, principal string, request PreviewRequest) (Preview, error) {
	if !cleanText(principal, 200, false) || !namePattern.MatchString(request.Kind) || len(request.Targets) > 100 || len(request.Revisions) > 100 || len(request.Versions) > 100 {
		return Preview{}, ErrInvalid
	}
	request.Principal = principal
	s.previewMu.RLock()
	handler := s.previews[request.Kind]
	s.previewMu.RUnlock()
	if handler == nil {
		return Preview{}, ErrUnsupported
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Preview{}, err
	}
	defer tx.Rollback()
	details, err := handler(ctx, tx, request)
	if err != nil {
		return Preview{}, err
	}
	if details.Intent.Kind != request.Kind || len(details.Items) > 100 {
		return Preview{}, ErrInvalid
	}
	digest, err := Digest(principal, details.Intent)
	if err != nil {
		return Preview{}, err
	}
	now := s.now().UTC().Unix()
	if _, err = tx.ExecContext(ctx, "DELETE FROM operation_confirmations WHERE operation_id IS NULL AND expires_at<=?", now); err != nil {
		return Preview{}, err
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM operation_confirmations").Scan(&count); err != nil {
		return Preview{}, err
	}
	if count >= MaxConfirmations {
		return Preview{}, ErrCapacity
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return Preview{}, err
	}
	id := hex.EncodeToString(random[:])
	expires := now + 120
	data, _ := json.Marshal(confirmationPayload{Hash: digest, Expires: expires})
	cipher, err := s.database.SealSecret("operation_confirmations", id, principal, data)
	if err != nil {
		return Preview{}, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO operation_confirmations(id,principal,intent_hash,expires_at,created_at) VALUES(?,?,?,?,?)", id, principal, digest, expires, now); err != nil {
		return Preview{}, err
	}
	preview := Preview{Kind: request.Kind, Items: details.Items, Effects: details.Effects, IntentHash: digest, ConfirmationToken: id + "." + hex.EncodeToString(cipher), ExpiresAt: time.Unix(expires, 0).UTC()}
	return preview, tx.Commit()
}

func (s *Service) claim(ctx context.Context, tx *sql.Tx, request Request, digest string) (Claim, error) {
	claim, err := s.claimIntent(ctx, tx, request, digest)
	if err != nil || request.Confirmation == "" {
		return claim, err
	}
	if len(request.Confirmation) > 512 {
		return Claim{}, ErrConfirmation
	}
	id, encoded, ok := strings.Cut(request.Confirmation, ".")
	if !ok || !ValidRequestID(id) {
		return Claim{}, ErrConfirmation
	}
	cipher, err := hex.DecodeString(encoded)
	if err != nil {
		return Claim{}, ErrConfirmation
	}
	plain, err := s.database.OpenSecret("operation_confirmations", id, request.Principal, cipher)
	if err != nil {
		return Claim{}, ErrConfirmation
	}
	var payload confirmationPayload
	if json.Unmarshal(plain, &payload) != nil || payload.Hash != digest {
		return Claim{}, ErrConfirmation
	}
	var principal, hash string
	var expires int64
	var operation sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT principal,intent_hash,expires_at,operation_id FROM operation_confirmations WHERE id=?", id).Scan(&principal, &hash, &expires, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, ErrConfirmation
	}
	if err != nil {
		return Claim{}, err
	}
	if principal != request.Principal || hash != digest || expires != payload.Expires {
		return Claim{}, ErrConfirmation
	}
	if operation.Valid {
		if operation.String != claim.Receipt.ID {
			return Claim{}, ErrConfirmation
		}
		return claim, nil
	}
	if !claim.Owner || expires <= s.now().UTC().Unix() {
		return Claim{}, ErrConfirmation
	}
	result, err := tx.ExecContext(ctx, "UPDATE operation_confirmations SET operation_id=? WHERE id=? AND operation_id IS NULL", claim.Receipt.ID, id)
	if err != nil {
		return Claim{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Claim{}, err
	}
	if n != 1 {
		return Claim{}, ErrConfirmation
	}
	return claim, nil
}
