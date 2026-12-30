package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

const EventKind = "notifications.event"

var runID = regexp.MustCompile(`^run_[a-f0-9]{32}$`)

type runChannel struct {
	Snapshot Snapshot `json:"snapshot"`
	LogMode  string   `json:"log_mode"`
}
type runPolicy struct {
	Mode     string       `json:"mode"`
	Revision int64        `json:"revision"`
	Channels []runChannel `json:"channels"`
}
type RunEvent struct {
	RunID        string `json:"run_id"`
	Status       string `json:"status"`
	RetryAttempt int    `json:"retry_attempt"`
}
type eventMessage struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

// CaptureRunTx binds only public channel metadata. Sending must still verify
// the original revision, never silently substitute a later configuration.
func (s *Service) CaptureRunTx(ctx context.Context, tx *sql.Tx, principal, id, raw string) error {
	var policy struct {
		Mode string   `json:"mode"`
		IDs  []string `json:"ids"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if operations.ValidateObject([]byte(raw)) != nil || decoder.Decode(&policy) != nil || len(policy.IDs) > 100 || policy.Mode != "none" && policy.Mode != "default" && policy.Mode != "custom" || policy.Mode != "custom" && len(policy.IDs) != 0 || policy.Mode == "custom" && len(policy.IDs) == 0 {
		return operations.ErrCorrupt
	}
	snapshot := runPolicy{Mode: policy.Mode, Channels: []runChannel{}}
	if policy.Mode == "default" {
		defaults, err := readDefaults(ctx, tx)
		if err != nil {
			return err
		}
		policy.IDs, snapshot.Revision = defaults.IDs, defaults.Revision
	}
	if len(policy.IDs) > 100 {
		return operations.ErrCapacity
	}
	sort.Strings(policy.IDs)
	for i, channel := range policy.IDs {
		if !channelID.MatchString(channel) || i > 0 && channel == policy.IDs[i-1] {
			return operations.ErrCorrupt
		}
		c, _, err := s.load(ctx, tx, channel)
		if err != nil {
			return err
		}
		if c.AuthBound {
			return ErrAuthBound
		}
		if !c.Enabled {
			return ErrDisabled
		}
		if err := s.validateBotTx(ctx, tx, principal, c); err != nil {
			return err
		}
		if c.LogMode != "full" && c.LogMode != "trimmed" {
			return operations.ErrCorrupt
		}
		snapshot.Channels = append(snapshot.Channels, runChannel{deliverySnapshot(c), c.LogMode})
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO run_notification_policies VALUES(?,?,?,?)", id, principal, string(data), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Service) CopyRunTx(ctx context.Context, tx *sql.Tx, principal, previous, next string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO run_notification_policies(run_id,principal,policy_json,created_at)
SELECT ?,principal,policy_json,? FROM run_notification_policies WHERE principal=? AND run_id=?`, next, time.Now().UTC().Format(time.RFC3339Nano), principal, previous)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return operations.ErrCorrupt
	}
	return nil
}

func cleanText(value string) string {
	value = strings.ToValidUTF8(value, "?")
	return strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\t' || r == 127 {
			return -1
		}
		return r
	}, value)
}

func prefix(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func suffix(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	start := len(value) - limit
	for start < len(value) && !utf8.RuneStart(value[start]) {
		start++
	}
	return value[start:]
}

// runStatusLabels turns internal run states into the short Chinese words the
// notification title shows; users never need to read machine statuses.
var runStatusLabels = map[string]string{
	"success": "成功", "failed": "失败", "start_failed": "启动失败",
	"timeout": "超时", "stopped": "已停止", "cancelled": "已取消", "unknown": "结果未知",
}

// CompleteRunTx creates immutable event evidence, not a second delivery state.
// A job claim later links to this evidence in its own transaction.
func (s *Service) CompleteRunTx(ctx context.Context, tx *sql.Tx, principal string, event RunEvent, title, code, log string) error {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT policy_json FROM run_notification_policies WHERE run_id=? AND principal=?", event.RunID, principal).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // Old runs did not capture a notification policy.
	}
	if err != nil {
		return err
	}
	var policy runPolicy
	if json.Unmarshal([]byte(raw), &policy) != nil || len(policy.Channels) > 100 {
		return operations.ErrCorrupt
	}
	title = prefix(strings.ReplaceAll(strings.ReplaceAll(cleanText(title), "\n", " "), "\t", " "), 200)
	if title == "" {
		title = "FLS task"
	}
	log = cleanText(log)
	for _, c := range policy.Channels {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM notification_events WHERE run_id=? AND channel_id=?)", event.RunID, c.Snapshot.ID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		id := hex.EncodeToString(random[:])
		body := log
		if c.LogMode == "trimmed" && len(body) > 4000 {
			body = prefix(body, 2000) + "\n[fls-go] log trimmed\n" + suffix(body, 1500)
		} else if len(body) > 10000 {
			body = prefix(body, 5000) + "\n[fls-go] log truncated\n" + suffix(body, 5000)
		}
		// 用户只需要任务名和结果：Run/Status/Retry 这些内部字段不再进入通知，
		// 中文状态并入标题，正文就是脚本输出（失败时最多加一行原因）。
		label := runStatusLabels[event.Status]
		if label == "" {
			label = event.Status
		}
		messageTitle := prefix(title+" · "+label, 200)
		content := body
		if event.Status != "success" && code != "" {
			content = "原因: " + prefix(cleanText(code), 300) + "\n\n" + body
		}
		plain, err := json.Marshal(eventMessage{messageTitle, content})
		if err != nil {
			return err
		}
		cipher, err := s.database.SealSecret("notification_events", id, "message", plain)
		if err != nil {
			return err
		}
		spec, err := json.Marshal(deliverySpec{Snapshot: c.Snapshot, Event: &event})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO notification_events VALUES(?,?,?,?,?,?,NULL,?)", id, principal, event.RunID, c.Snapshot.ID, string(spec), cipher, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) readMessage(resource, id string, cipher []byte) (eventMessage, error) {
	plain, err := s.database.OpenSecret(resource, id, "message", cipher)
	if err != nil {
		return eventMessage{}, operations.ErrCorrupt
	}
	var payload eventMessage
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	if operations.ValidateObject(plain) != nil || decoder.Decode(&payload) != nil || !validText(payload.Title, 200, false) || !validText(payload.Content, 12000, true) {
		return eventMessage{}, operations.ErrCorrupt
	}
	return payload, nil
}

func (s *Service) Dispatch(ctx context.Context, queue *jobs.Service) error {
	rows, err := s.database.DB.QueryContext(ctx, "SELECT id,principal FROM notification_events WHERE job_id IS NULL ORDER BY created_at,id LIMIT 20")
	if err != nil {
		return err
	}
	type pending struct{ id, principal string }
	var events []pending
	for rows.Next() {
		var event pending
		if err := rows.Scan(&event.id, &event.principal); err != nil {
			rows.Close()
			return err
		}
		events = append(events, event)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, event := range events {
		options, _ := json.Marshal(map[string]string{"event_id": event.id})
		request := operations.Request{Principal: event.principal, RequestID: event.id, Key: event.id, Intent: operations.Intent{Kind: EventKind, ResourceType: "notification_delivery", Options: options}}
		_, err := queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
			var raw string
			var cipher []byte
			if err := tx.QueryRowContext(ctx, "SELECT snapshot_json,payload_cipher FROM notification_events WHERE id=? AND principal=? AND job_id IS NULL", event.id, event.principal).Scan(&raw, &cipher); err != nil {
				return nil, nil, err
			}
			var spec deliverySpec
			if operations.ValidateObject([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &spec) != nil || !validSnapshot(spec.Snapshot) || !validEventSpec(spec) || spec.RetryOf != "" || len(spec.Cipher) != 0 {
				return nil, nil, operations.ErrCorrupt
			}
			payload, err := s.readMessage("notification_events", event.id, cipher)
			if err != nil {
				return nil, nil, err
			}
			plain, _ := json.Marshal(payload)
			spec.Cipher, err = s.database.SealSecret("notification_deliveries", jobID, "message", plain)
			if err != nil {
				return nil, nil, err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE notification_events SET job_id=? WHERE id=? AND job_id IS NULL", jobID, event.id); err != nil {
				return nil, nil, err
			}
			data, err := json.Marshal(spec)
			return data, &spec.Snapshot.ID, err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Unclaimed events are safe to claim after restart. Already claimed jobs are
// never resubmitted here, including unknown jobs recovered by the job service.
func (s *Service) RunDispatcher(ctx context.Context, queue *jobs.Service, report func(error)) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for {
		if err := s.Dispatch(ctx, queue); err != nil && ctx.Err() == nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
