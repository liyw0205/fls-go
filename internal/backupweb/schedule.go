package backupweb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
)

const WebDAVScheduleKind = "backups.webdav_auto"

type WebDAVScheduleInput struct {
	Enabled   bool   `json:"enabled"`
	DailyAt   string `json:"daily_at"`
	KeepCount int    `json:"keep_count"`
	Revision  int64  `json:"revision"`
}

type WebDAVSchedule struct {
	WebDAVScheduleInput
	Timezone   string                `json:"timezone"`
	LastResult *WebDAVScheduleResult `json:"last_result"`
}

type WebDAVScheduleResult struct {
	At      string `json:"at"`
	OK      bool   `json:"ok"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Name    string `json:"name"`
	JobID   string `json:"job_id,omitempty"`
}

type scheduleRuntime struct {
	queue         *jobs.Service
	clock         func(context.Context) (scheduler.Clock, error)
	notifications *notify.Service
}

func (w *WebDAVService) panelClock(ctx context.Context) (scheduler.Clock, error) {
	if w.schedule.clock != nil {
		return w.schedule.clock(ctx)
	}
	return scheduler.Clock{Location: time.Local}, nil
}

func (w *WebDAVService) currentTime() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *WebDAVService) GetSchedule(ctx context.Context) (WebDAVSchedule, error) {
	return w.getScheduleWithReader(ctx, w.db.DB)
}

func (w *WebDAVService) getScheduleWithReader(ctx context.Context, reader scheduleReader) (WebDAVSchedule, error) {
	clock, err := w.panelClock(ctx)
	if err != nil {
		return WebDAVSchedule{}, err
	}
	return w.readSchedule(ctx, reader, clock.Location.String())
}

type scheduleReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (w *WebDAVService) readSchedule(ctx context.Context, reader scheduleReader, timezone string) (WebDAVSchedule, error) {
	out := WebDAVSchedule{Timezone: timezone}
	var raw string
	err := reader.QueryRowContext(ctx, `SELECT enabled,daily_at,keep_count,revision,last_result FROM webdav_schedule WHERE id=1`).Scan(&out.Enabled, &out.DailyAt, &out.KeepCount, &out.Revision, &raw)
	if err == nil && raw != "{}" {
		err = json.Unmarshal([]byte(raw), &out.LastResult)
	}
	return out, err
}

func validateScheduleInput(input WebDAVScheduleInput) error {
	if _, err := time.Parse("15:04", input.DailyAt); err != nil || len(input.DailyAt) != 5 || input.KeepCount < 1 {
		return ErrInvalid
	}
	return nil
}

func (w *WebDAVService) updateScheduleTx(ctx context.Context, tx *sql.Tx, input WebDAVScheduleInput) error {
	if input.Enabled {
		var endpoint string
		err := tx.QueryRowContext(ctx, `SELECT endpoint FROM webdav_backups WHERE id=1`).Scan(&endpoint)
		if errors.Is(err, sql.ErrNoRows) || err == nil && endpoint == "" {
			return ErrWebDAVNotConfigured
		}
		if err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE webdav_schedule SET enabled=?,daily_at=?,keep_count=?,revision=revision+1 WHERE id=1 AND revision=?`, input.Enabled, input.DailyAt, input.KeepCount, input.Revision)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrWebDAVStale
	}
	return nil
}

func (w *WebDAVService) SaveSchedule(ctx context.Context, input WebDAVScheduleInput) (WebDAVSchedule, error) {
	if err := validateScheduleInput(input); err != nil {
		return WebDAVSchedule{}, err
	}
	tx, err := w.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return WebDAVSchedule{}, err
	}
	defer tx.Rollback()
	if err := w.updateScheduleTx(ctx, tx, input); err != nil {
		return WebDAVSchedule{}, err
	}
	saved, err := w.getScheduleWithReader(ctx, tx)
	if err != nil {
		return WebDAVSchedule{}, err
	}
	return saved, tx.Commit()
}

func (w *WebDAVService) SaveScheduleRequest(ctx context.Context, request operations.Request, input WebDAVScheduleInput) (WebDAVSchedule, operations.Receipt, error) {
	if err := validateScheduleInput(input); err != nil {
		return WebDAVSchedule{}, operations.Receipt{}, err
	}
	if w.parent == nil || w.parent.ops == nil {
		return WebDAVSchedule{}, operations.Receipt{}, operations.ErrInvalid
	}
	// The schedule projection and write share the same wall-clock seam; the
	// timezone is read from current panel settings but the instant is injected.
	clock, err := w.panelClock(ctx)
	if err != nil {
		return WebDAVSchedule{}, operations.Receipt{}, err
	}
	options, err := json.Marshal(input)
	if err != nil {
		return WebDAVSchedule{}, operations.Receipt{}, err
	}
	request.Intent = operations.Intent{Kind: "backups.webdav.schedule", ResourceType: "webdav_schedule", ResourceID: "1", Options: options}
	receipt, err := w.parent.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		if err := w.updateScheduleTx(ctx, tx, input); err != nil {
			return operations.Change{}, err
		}
		saved, err := w.readSchedule(ctx, tx, clock.Location.String())
		if err != nil {
			return operations.Change{}, err
		}
		result, err := json.Marshal(saved)
		if err != nil {
			return operations.Change{}, err
		}
		id := "1"
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
	if err != nil {
		return WebDAVSchedule{}, receipt, err
	}
	var saved WebDAVSchedule
	if err := json.Unmarshal(receipt.Result, &saved); err != nil || saved.Timezone == "" {
		return WebDAVSchedule{}, receipt, operations.ErrCorrupt
	}
	return saved, receipt, nil
}

func (w *WebDAVService) RegisterSchedule(queue *jobs.Service, clock func(context.Context) (scheduler.Clock, error), notifications *notify.Service) error {
	if err := queue.Register(WebDAVScheduleKind, w.runSchedule); err != nil {
		return err
	}
	w.schedule = scheduleRuntime{queue, clock, notifications}
	return nil
}

// Check immediately on restart, and more than once per minute to tolerate
// ordinary tick jitter. The job transaction owns the durable daily claim.
func (w *WebDAVService) StartSchedule(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			if err := w.ScheduleAt(ctx, w.currentTime()); err != nil && ctx.Err() == nil {
				slog.Warn("WebDAV automatic backup scheduling failed")
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

type scheduledInput struct {
	Day        string `json:"day"`
	Revision   int64  `json:"revision"`
	Connection int64  `json:"connection"`
}

func (w *WebDAVService) ScheduleAt(ctx context.Context, now time.Time) error {
	var input scheduledInput
	var dailyAt, lastDay, raw string
	var enabled bool
	err := w.db.DB.QueryRowContext(ctx, `SELECT enabled,daily_at,revision,last_day,last_result FROM webdav_schedule WHERE id=1`).Scan(&enabled, &dailyAt, &input.Revision, &lastDay, &raw)
	if err != nil {
		return err
	}
	var previous WebDAVScheduleResult
	if err := json.Unmarshal([]byte(raw), &previous); err != nil {
		return err
	}
	if previous.Code == "queued" {
		// Recovery marks interrupted jobs unknown. Never replay a possibly
		// completed upload, but do surface the interruption to the operator.
		job, err := w.schedule.queue.Get(ctx, "admin", previous.JobID)
		if err == nil && (job.Status == "queued" || job.Status == "running") {
			return nil
		}
		if err != nil && !errors.Is(err, operations.ErrNotFound) {
			return err
		}
		previous.Code, previous.Message = "interrupted", "备份中断，请检查远端文件后手动补备。"
		if err := w.finishSchedule(previous); err != nil {
			return err
		}
	}
	if !enabled {
		return nil
	}
	clock, err := w.panelClock(ctx)
	if err != nil {
		return err
	}
	panel := now.Add(clock.Offset).In(clock.Location)
	input.Day = panel.Format(time.DateOnly)
	if panel.Format("15:04") != dailyAt || input.Day <= lastDay {
		return nil
	}
	cfg, err := w.GetConfig(ctx)
	if err != nil || !cfg.Enabled || cfg.Endpoint == "" {
		return err
	}
	input.Connection = cfg.Revision
	options, _ := json.Marshal(input)
	request := operations.Request{Principal: "admin", RequestID: randomHex(16), Key: randomHex(16), Intent: operations.Intent{Kind: WebDAVScheduleKind, ResourceType: "webdav_schedule", Options: options}}
	_, err = w.schedule.queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, id string) (json.RawMessage, *string, error) {
		queued, _ := json.Marshal(WebDAVScheduleResult{At: w.currentTime().UTC().Format(time.RFC3339Nano), Code: "queued", Message: "自动备份已提交，等待核验。", JobID: id})
		result, err := tx.ExecContext(ctx, `UPDATE webdav_schedule SET last_day=?,last_result=? WHERE id=1 AND enabled=1 AND revision=? AND last_day<? AND last_result=?`, input.Day, string(queued), input.Revision, input.Day, raw)
		if err != nil {
			return nil, nil, err
		}
		if count, _ := result.RowsAffected(); count == 0 {
			return nil, nil, ErrWebDAVStale
		}
		return options, nil, nil
	})
	if errors.Is(err, ErrWebDAVStale) {
		return nil
	}
	return err
}

func (w *WebDAVService) runSchedule(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
	ctx, cancel := context.WithTimeout(ctx, webdavDefaultTimeout)
	defer cancel()
	var input scheduledInput
	if err := json.Unmarshal(job.Input, &input); err != nil {
		return operations.Change{}, err
	}
	result := w.uploadScheduled(ctx, input)
	result.JobID = job.ID
	if err := w.finishSchedule(result); err != nil {
		return operations.Change{}, err
	}
	state := "failed"
	if result.OK {
		state = "succeeded"
	} else if result.Code == "changed" {
		state = "cancelled"
	}
	encoded, _ := json.Marshal(result)
	return operations.Change{State: state, Code: result.Code, Message: result.Message, Result: encoded}, nil
}

func (w *WebDAVService) finishSchedule(result WebDAVScheduleResult) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := w.currentTime().UTC()
	result.At = now.Format(time.RFC3339Nano)
	encoded, _ := json.Marshal(result)
	tx, err := w.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	updated, err := tx.ExecContext(ctx, `UPDATE webdav_schedule SET last_result=? WHERE id=1 AND json_extract(last_result,'$.job_id')=? AND json_extract(last_result,'$.code')='queued'`, string(encoded), result.JobID)
	if err != nil {
		return err
	}
	n, _ := updated.RowsAffected()
	if n > 0 && !result.OK && result.Code != "changed" && w.schedule.notifications != nil {
		event := notify.SystemEvent{ID: randomHex(16), Type: "webdav_backup_failed"}
		if _, err := w.schedule.notifications.SystemEventTx(ctx, tx, "admin", event, "", "", now); err != nil {
			slog.Warn("WebDAV automatic backup notification unavailable")
		}
	}
	return tx.Commit()
}
