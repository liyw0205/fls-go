package notify

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

// ScriptKind is the job kind produced by a script calling the Qinglong
// compatible notify.py / sendNotify.js shims during its own Run.
const ScriptKind = "notifications.script"

// ErrRunToken reports a malformed, expired, revoked or wrong-run token.
var ErrRunToken = errors.New("invalid or expired run notification token")

// ErrNoChannel reports that no usable notification channel is configured.
var ErrNoChannel = errors.New("no usable notification channel is configured")

var tokenSignature = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ScriptEvent binds a script notification to the Run that produced it.
type ScriptEvent struct {
	RunID string `json:"run_id"`
}

func validScriptEvent(event *ScriptEvent) bool {
	return event != nil && runID.MatchString(event.RunID)
}

// RunToken signs a capability for one Run. The token only authorises sending
// notifications for that Run; it carries no channel configuration and is never
// persisted. It stops being valid when the Run releases its slot or when the
// panel process restarts (a new signing secret is generated).
func (s *Service) RunToken(principal, runIDValue string) (string, error) {
	if principal == "" || len(principal) > 200 || !runID.MatchString(runIDValue) {
		return "", ErrConfig
	}
	mac := hmac.New(sha256.New, s.runSecret)
	mac.Write([]byte(principal))
	mac.Write([]byte{0})
	mac.Write([]byte(runIDValue))
	return "flsn." + runIDValue + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *Service) runPrincipal(ctx context.Context, runIDValue string) (string, string, error) {
	var principal string
	err := s.database.DB.QueryRowContext(ctx, `SELECT principal FROM run_submissions WHERE run_id=? ORDER BY principal LIMIT 1`, runIDValue).Scan(&principal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrRunToken
	}
	if err != nil {
		return "", "", err
	}
	return principal, runIDValue, nil
}

// parseRunToken verifies the token signature and expiry for the Run found in
// the database. A Run whose slot has been released can no longer send.
func (s *Service) parseRunToken(ctx context.Context, token string) (string, string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "flsn" || !runID.MatchString(parts[1]) || !tokenSignature.MatchString(parts[2]) {
		return "", "", ErrRunToken
	}
	principal, runIDValue, err := s.runPrincipal(ctx, parts[1])
	if err != nil {
		return "", "", err
	}
	expected := hmac.New(sha256.New, s.runSecret)
	expected.Write([]byte(principal))
	expected.Write([]byte{0})
	expected.Write([]byte(parts[1]))
	signature, err := hex.DecodeString(parts[2])
	if err != nil || !hmac.Equal(signature, expected.Sum(nil)) {
		return "", "", ErrRunToken
	}
	var released bool
	err = s.database.DB.QueryRowContext(ctx, `SELECT slot_released FROM runs WHERE id=?`, runIDValue).Scan(&released)
	if errors.Is(err, sql.ErrNoRows) || released {
		return "", "", ErrRunToken
	}
	if err != nil {
		return "", "", err
	}
	return principal, runIDValue, nil
}

// scriptChannels picks the channels used for a script-initiated notification:
// the panel defaults when the user configured them, otherwise every enabled
// ordinary channel. This mirrors Qinglong where notify.py pushes to all
// configured providers; a script call is explicit, so it is not governed by
// the task's terminal notification policy.
func (s *Service) scriptChannels(ctx context.Context, tx *sql.Tx) ([]Snapshot, error) {
	defaults, err := readDefaults(ctx, tx)
	if err != nil {
		return nil, err
	}
	if len(defaults.IDs) > 0 {
		channels := make([]Snapshot, 0, len(defaults.IDs))
		for _, id := range defaults.IDs {
			channel, _, err := s.load(ctx, tx, id)
			if errors.Is(err, operations.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if channel.AuthBound || !channel.Enabled {
				continue
			}
			channels = append(channels, deliverySnapshot(channel))
		}
		return channels, nil
	}
	var channels []Snapshot
	rows, err := tx.QueryContext(ctx, `SELECT id,name,channel,revision FROM notification_channels c
WHERE c.enabled=1 AND NOT EXISTS(SELECT 1 FROM auth_notification WHERE channel_id=c.id) ORDER BY c.id LIMIT 4097`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var channel Snapshot
		if err := rows.Scan(&channel.ID, &channel.Name, &channel.Channel, &channel.Revision); err != nil {
			return nil, err
		}
		if !validSnapshot(channel) {
			return nil, operations.ErrCorrupt
		}
		if len(channels) >= 4096 {
			return nil, operations.ErrCapacity
		}
		channels = append(channels, channel)
	}
	return channels, rows.Err()
}

func clampTitle(title string) string {
	title = strings.TrimSpace(prefix(cleanText(title), 200))
	if title == "" {
		return "FLS 脚本通知"
	}
	return title
}

func clampContent(content string) string {
	content = cleanText(content)
	if len(content) > 12000 {
		content = prefix(content, 12000)
	}
	return content
}

// SendScript creates one delivery job per selected channel for a script that
// called the compatibility shim. The message body is encrypted per Job; the
// public job input only carries the Run identity and channel snapshot.
func (s *Service) SendScript(ctx context.Context, queue *jobs.Service, token, title, content string) (int, error) {
	if queue == nil {
		return 0, ErrConfig
	}
	principal, runIDValue, err := s.parseRunToken(ctx, token)
	if err != nil {
		return 0, err
	}
	title, content = clampTitle(title), clampContent(content)
	if strings.TrimSpace(content) == "" {
		return 0, ErrConfig
	}
	readTx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	channels, err := s.scriptChannels(ctx, readTx)
	if err != nil {
		readTx.Rollback()
		return 0, err
	}
	if err := readTx.Commit(); err != nil {
		return 0, err
	}
	if len(channels) == 0 {
		return 0, ErrNoChannel
	}
	accepted := 0
	var firstErr error
	for _, snapshot := range channels {
		value := make([]byte, 16)
		if _, err := rand.Read(value); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		requestID := hex.EncodeToString(value)
		options, _ := json.Marshal(map[string]string{"run_id": runIDValue})
		request := operations.Request{
			Principal: principal, RequestID: requestID, Key: requestID,
			Intent: operations.Intent{Kind: ScriptKind, ResourceType: "notification_delivery", Options: options},
		}
		_, err := queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
			payload, err := json.Marshal(eventMessage{Title: title, Content: content})
			if err != nil {
				return nil, nil, err
			}
			cipher, err := s.database.SealSecret("notification_deliveries", jobID, "message", payload)
			if err != nil {
				return nil, nil, err
			}
			data, err := json.Marshal(deliverySpec{Snapshot: snapshot, Script: &ScriptEvent{RunID: runIDValue}, Cipher: cipher})
			if err != nil {
				return nil, nil, err
			}
			channel := snapshot.ID
			return data, &channel, nil
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		accepted++
	}
	if accepted > 0 {
		// A partial fan-out still delivered the script notification; reporting
		// the first channel failure would make the shim claim nothing was sent.
		return accepted, nil
	}
	return accepted, firstErr
}
