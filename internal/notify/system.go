package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"fls-go/internal/operations"
)

type SystemEvent struct {
	ID   string `json:"event_id"`
	Type string `json:"type"`
	Page string `json:"page,omitempty"`
}

var systemEventID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func validPage(page string) bool {
	switch page {
	case "dashboard", "onboarding", "service", "operations", "operation", "tasks", "task-new", "task-edit", "task-config", "scripts", "collections", "collection", "runs", "run", "proxies", "notifications", "bots":
		return true
	}
	return false
}

func validSystemEvent(event *SystemEvent) bool {
	return event != nil && systemEventID.MatchString(event.ID) &&
		(event.Type == "page_open" && validPage(event.Page) || (event.Type == "login_locked" || event.Type == "webdav_backup_failed") && event.Page == "")
}

func (s *Service) PageOpen(ctx context.Context, request operations.Request, page, peer, agent string) (operations.Receipt, error) {
	if !validPage(page) || s.ops == nil {
		return operations.Receipt{}, ErrConfig
	}
	options, _ := json.Marshal(map[string]string{"page": page})
	request.Intent = operations.Intent{Kind: "notifications.page_open", ResourceType: "notification_event", Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		event := SystemEvent{ID: request.RequestID, Type: "page_open", Page: page}
		count, err := s.SystemEventTx(ctx, tx, request.Principal, event, peer, agent, s.now())
		if err != nil {
			return operations.Change{}, err
		}
		result, err := json.Marshal(map[string]any{"system_event": event, "channel_count": count})
		return operations.Change{Phase: "page_open", Result: result, ResourceID: &event.ID}, err
	})
}

func systemField(value string, limit int) string {
	return prefix(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, cleanText(value)), limit)
}

// System events use all enabled ordinary channels, not the task default policy.
// The caller commits its state transition and encrypted event evidence together.
func (s *Service) SystemEventTx(ctx context.Context, tx *sql.Tx, principal string, event SystemEvent, peer, agent string, at time.Time) (int, error) {
	if !validSystemEvent(&event) || principal == "" {
		return 0, ErrConfig
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,channel,revision FROM notification_channels c
WHERE enabled=1 AND NOT EXISTS(SELECT 1 FROM auth_notification WHERE channel_id=c.id) ORDER BY id`)
	if err != nil {
		return 0, err
	}
	var channels []Snapshot
	for rows.Next() {
		var channel Snapshot
		if err := rows.Scan(&channel.ID, &channel.Name, &channel.Channel, &channel.Revision); err != nil {
			rows.Close()
			return 0, err
		}
		if !validSnapshot(channel) {
			rows.Close()
			return 0, operations.ErrCorrupt
		}
		if len(channels) >= 4096 {
			rows.Close()
			return 0, operations.ErrCapacity
		}
		channels = append(channels, channel)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM notification_events WHERE job_id IS NULL").Scan(&pending); err != nil {
		return 0, err
	}
	if len(channels) > 0 && pending > 4096-len(channels) {
		return 0, operations.ErrCapacity
	}
	title := "FLS panel opened"
	content := fmt.Sprintf("Time: %s\nIP: %s\nUser-Agent: %s\n", at.UTC().Format(time.RFC3339Nano), systemField(peer, 128), systemField(agent, 1000))
	if event.Type == "page_open" {
		content += "Page: " + event.Page
	} else if event.Type == "webdav_backup_failed" {
		title = "WebDAV 自动备份失败"
		content = fmt.Sprintf("时间 %s\n请在数据备份页面查看最近结果，检查 WebDAV 连接后手动补备。", at.UTC().Format(time.RFC3339))
	} else {
		title = "FLS login failure alert"
		content += "Failed attempts: 3\nLogin locked: 300 seconds"
	}
	plain, err := json.Marshal(eventMessage{title, content})
	if err != nil {
		return 0, err
	}
	for _, channel := range channels {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return 0, err
		}
		id := hex.EncodeToString(random[:])
		cipher, err := s.database.SealSecret("notification_events", id, "message", plain)
		if err != nil {
			return 0, err
		}
		spec, err := json.Marshal(deliverySpec{Snapshot: channel, SystemEvent: &event})
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO notification_events VALUES(?,?,NULL,?,?,?,NULL,?)", id, principal, channel.ID, string(spec), cipher, at.UTC().Format(time.RFC3339Nano)); err != nil {
			return 0, err
		}
	}
	return len(channels), nil
}
