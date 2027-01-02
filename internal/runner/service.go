package runner

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fls-go/internal/files"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/runtimecap"
	"fls-go/internal/store"
	"fls-go/internal/taskcommand"
)

type Service struct {
	database         *store.Store
	ops              *operations.Service
	builder          *Builder
	logs             *os.Root
	notifications    *notify.Service
	notifyCompat     notifyCompat
	session          string
	maxActive        int
	extraSlots       int // concurrent account workers beyond each Run's first slot
	maxQueued        int
	mu               sync.Mutex
	active           map[string]*activeRun
	queue            []*activeRun
	started, closing bool
	rootClosed       bool
	fault            error
	persistentFault  error
	releaseFaults    map[string]bool
	pickDelay        func(int) (int, error)
	retryWait        func(int) time.Duration
	recheckInterval  time.Duration
	wg               sync.WaitGroup
	done             chan struct{}
}

type activeRun struct {
	run                             Run
	principal, operationID, logPath string
	env                             []string
	accounts                        *accountSelection
	extraSlots                      int
	commandTimeout                  time.Duration
	execution                       *Execution
	released                        bool
	stopRequested                   bool
	stopSignalSent                  bool
	stopReason                      string
	queued                          bool
	workerDone                      chan struct{}
	recovering                      bool
	cancel                          chan struct{}
	cancelCode                      string
	preparing, externallyCompleted  bool
	retryCancelled                  bool
	delayLimit                      int
	enabledTypes                    map[string]bool
}

func NewService(database *store.Store, receipts *operations.Service, options Options) (*Service, error) {
	if database == nil || database.DB == nil || receipts == nil || options.RuntimeRoot == "" {
		return nil, ErrInvalid
	}
	if options.MaxActive == 0 {
		options.MaxActive = panelsettings.DefaultMaxActiveRuns
	}
	if options.MaxActive < 1 || options.MaxActive > panelsettings.MaxActiveRuns {
		return nil, ErrInvalid
	}
	if options.MaxQueued == 0 {
		options.MaxQueued = panelsettings.DefaultMaxQueuedRuns
	}
	if options.MaxQueued < 1 || options.MaxQueued > panelsettings.MaxQueuedRuns {
		return nil, ErrInvalid
	}
	root, err := os.OpenRoot(options.RuntimeRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, name := range []string{"scripts", "log"} {
		if err := root.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !privateDirectory(info) {
			return nil, store.ErrUnsafePath
		}
	}
	options.Builder.ScriptRoot = filepath.Join(root.Name(), "scripts")
	builder, err := New(options.Builder)
	if err != nil {
		return nil, err
	}
	logs, err := root.OpenRoot("log")
	if err != nil {
		return nil, err
	}
	session, err := randomID("")
	if err != nil {
		logs.Close()
		return nil, err
	}
	return &Service{database: database, ops: receipts, builder: builder, logs: logs, notifications: options.Notifications, session: session, maxActive: options.MaxActive, maxQueued: options.MaxQueued, active: make(map[string]*activeRun), releaseFaults: make(map[string]bool), pickDelay: randomDelay, retryWait: func(seconds int) time.Duration { return time.Duration(seconds) * time.Second }, recheckInterval: time.Second, done: make(chan struct{})}, nil
}

// SetCapacity changes admission limits without interrupting occupied Runs.
func (s *Service) SetCapacity(maxActive, maxQueued int) error {
	if maxActive < 1 || maxActive > panelsettings.MaxActiveRuns || maxQueued < 1 || maxQueued > panelsettings.MaxQueuedRuns {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxActive, s.maxQueued = maxActive, maxQueued
	if !s.started || s.closing {
		return nil
	}
	if err := s.dispatchQueued(); err != nil {
		if s.persistentFault == nil {
			s.persistentFault = err
		}
		s.refreshFault()
		return err
	}
	return nil
}

func randomID(prefix string) (string, error) {
	var bytes [16]byte
	_, err := rand.Read(bytes[:])
	return prefix + hex.EncodeToString(bytes[:]), err
}

func validResource(value string) bool {
	return value != "" && len(value) <= 200 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n\t")
}

// Start must run under the instance lock, after ordinary operation recovery.
// Previous occupied runs are unknown, never restarted or signalled by PID.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closing {
		return ErrClosed
	}
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE runs SET status='unknown',message='restart_unknown' WHERE slot_released=0`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT principal,operation_id FROM run_submissions JOIN runs ON runs.id=run_id WHERE slot_released=0 LIMIT 100001`)
	if err != nil {
		return err
	}
	type owner struct{ principal, operation string }
	var owners []owner
	for rows.Next() {
		var item owner
		if err := rows.Scan(&item.principal, &item.operation); err != nil {
			rows.Close()
			return err
		}
		owners = append(owners, item)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if len(owners) > 100000 {
		return operations.ErrCapacity
	}
	for _, item := range owners {
		receipt, err := s.ops.GetTx(ctx, tx, item.principal, item.operation)
		if err != nil {
			return err
		}
		if receipt.State == "accepted" || receipt.State == "running" {
			if _, err := s.ops.AdvanceTx(ctx, tx, item.principal, item.operation, receipt.Version, operations.Change{State: "unknown", Phase: "recovery", Code: "restart_unknown", Message: "重启后无法核实执行完成状态"}); err != nil {
				return err
			}
		} else if receipt.State != "unknown" {
			return operations.ErrCorrupt
		}
		if s.notifications != nil {
			var id string
			if err := tx.QueryRowContext(ctx, "SELECT run_id FROM run_submissions WHERE principal=? AND operation_id=?", item.principal, item.operation).Scan(&id); err != nil {
				return err
			}
			run, err := s.loadRun(ctx, tx, item.principal, id)
			if err != nil {
				return err
			}
			if err := s.notifyRunTx(ctx, tx, item.principal, run, ""); err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.started = true
	return nil
}

func (s *Service) Submit(ctx context.Context, request operations.Request, taskID string, revision int64) (Submission, error) {
	return s.submit(ctx, request, taskID, revision, nil, "")
}

// SubmitDebug runs one existing script through the normal Runner lifecycle,
// without manufacturing a task or inheriting task-only policies.
func (s *Service) SubmitDebug(ctx context.Context, request operations.Request, scriptPath string) (Submission, error) {
	if !files.ValidPath(scriptPath) {
		return Submission{}, ErrInvalid
	}
	return s.submit(ctx, request, "", 0, nil, scriptPath)
}

func (s *Service) submit(ctx context.Context, request operations.Request, taskID string, revision int64, fire *Scheduled, debugPath string) (Submission, error) {
	debug := debugPath != ""
	if debug {
		if !files.ValidPath(debugPath) {
			return Submission{}, ErrInvalid
		}
		options, _ := json.Marshal(map[string]string{"path": debugPath})
		request.Intent = operations.Intent{Kind: "scripts.debug", ResourceType: "run", Options: options}
	} else {
		if !validResource(taskID) || revision < 1 {
			return Submission{}, ErrInvalid
		}
		options, _ := json.Marshal(map[string]string{"task_id": taskID})
		request.Intent = operations.Intent{Kind: "tasks.run", ResourceType: "run", Revisions: map[string]int64{taskID: revision}, Options: options}
		if fire != nil {
			options, _ = json.Marshal(fire)
			request.Intent = operations.Intent{Kind: "tasks.cron", ResourceType: "run", Revisions: map[string]int64{taskID: revision}, Options: options}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.closing {
		return Submission{}, ErrClosed
	}
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return Submission{}, err
	}
	defer tx.Rollback()
	if fire != nil {
		prior, exists, err := s.scheduledReplay(ctx, tx, request.Principal, taskID, fire.At)
		if err != nil {
			return Submission{}, err
		}
		if exists {
			return prior, tx.Commit()
		}
	}
	claim, err := s.ops.ClaimTx(ctx, tx, request)
	if err != nil {
		return Submission{}, err
	}
	if !claim.Owner {
		var id string
		if err = tx.QueryRowContext(ctx, "SELECT run_id FROM run_submissions WHERE principal=? AND operation_id=?", request.Principal, claim.Receipt.ID).Scan(&id); err != nil {
			return Submission{}, operations.ErrCorrupt
		}
		run, err := s.loadRun(ctx, tx, request.Principal, id)
		if err != nil {
			return Submission{}, err
		}
		return Submission{Operation: claim.Receipt, Run: run}, tx.Commit()
	}
	if debug {
		if err := runtimecap.CheckType(filepath.Ext(debugPath)); err != nil {
			return Submission{}, err
		}
	}
	if s.fault != nil {
		return Submission{}, operations.ErrCorrupt
	}
	var name, raw string
	var maxRetries, interval int
	var timeout int64
	var delayLimit, delaySeconds int
	var env []string
	accounts := &accountSelection{}
	var commandTimeout time.Duration
	var notificationPolicy string
	enabledTypes, err := panelsettings.ReadEnabledTypesTx(ctx, tx)
	if err != nil {
		return Submission{}, err
	}
	if debug {
		name = "Script debug: " + filepath.Base(debugPath)
		for len(name) > 200 {
			_, size := utf8.DecodeLastRuneInString(name)
			name = name[:len(name)-size]
		}
		raw = "task \"" + debugPath + "\""
		timeout, err = s.timeoutPolicy(ctx, tx)
		if err != nil {
			return Submission{}, err
		}
		env, err = s.environment(ctx, tx, "", "", accounts)
		if err != nil {
			return Submission{}, err
		}
		env = overlayEnvironment(withoutTaskEnvironment(env), map[string]string{
			"FLS_SCRIPT_DEBUG_ID":   request.RequestID,
			"FLS_SCRIPT_DEBUG_FILE": filepath.Join(s.builder.root, filepath.FromSlash(debugPath)),
			"PYTHONUNBUFFERED":      "1",
		})
	} else {
		var notify, delay, retry, cron string
		var enabled bool
		var current int64
		var proxy sql.NullString
		err = tx.QueryRowContext(ctx, "SELECT name,command,revision,proxy_id,notify_json,delay_json,retry_json,cron,enabled FROM tasks WHERE id=?", taskID).Scan(&name, &raw, &current, &proxy, &notify, &delay, &retry, &cron, &enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return Submission{}, operations.ErrNotFound
		}
		if err != nil {
			return Submission{}, err
		}
		notificationPolicy = notify
		if current != revision {
			return Submission{}, ErrStale
		}
		if fire != nil && (!enabled || strings.TrimSpace(cron) != fire.Cron) {
			return Submission{}, ErrScheduleChanged
		}
		var policies struct {
			notify struct{ Mode string }
		}
		if json.Unmarshal([]byte(notify), &policies.notify) != nil {
			return Submission{}, operations.ErrCorrupt
		}
		maxRetries, interval, err = retryPolicy(retry)
		if err != nil {
			return Submission{}, err
		}
		if policies.notify.Mode != "none" && s.notifications == nil {
			return Submission{}, ErrUnsupported
		}
		timeout, err = s.timeoutPolicy(ctx, tx)
		if err != nil {
			return Submission{}, err
		}
		delayLimit, err = s.delayLimit(ctx, tx, delay)
		if err != nil {
			return Submission{}, err
		}
		if line := strings.TrimSpace(raw); taskcommand.IsTaskLine(line) && !strings.ContainsAny(line, "\r\n") {
			// Syntax errors still use the normal start_failed diagnostic path.
			if task, parseErr := taskcommand.Parse(line); parseErr == nil {
				if task.Mode != "" {
					delayLimit = 0
				}
				if task.Key != "" {
					accounts.task = task
				}
				if d := task.Timeout; d != nil && *d > 0 && (timeout == 0 || *d < time.Duration(timeout)*time.Second) {
					commandTimeout = *d
					timeout = int64((*d-1)/time.Second) + 1
					if timeout > maxTimeoutSeconds {
						return Submission{}, ErrInvalid
					}
				}
			}
		}
		if delayLimit > 0 {
			delaySeconds, err = s.pickDelay(delayLimit)
			if err != nil {
				return Submission{}, err
			}
		}
		env, err = s.environment(ctx, tx, taskID, proxy.String, accounts)
		if err != nil {
			return Submission{}, err
		}
		// Apply reserved task identity and unbuffered Python output after all
		// environment layers, matching the legacy runner's accepted snapshot.
		env = overlayEnvironment(env, map[string]string{
			"FLS_TASK_ID":           taskID,
			"FLS_TASK_NAME":         taskDisplayName(name, raw, taskID),
			"FLS_TASK_PROCESS_NAME": taskProcessName(name, raw, taskID),
			"PYTHONUNBUFFERED":      "1",
		})
	}
	var cancelled []func()
	queuedCount := len(s.queue)
	for _, previous := range s.active {
		if fire != nil || previous.run.TaskID == nil || *previous.run.TaskID != taskID || previous.run.Source != "retry" || previous.preparing || previous.execution != nil || previous.stopRequested {
			continue
		}
		finish, err := s.cancelPendingTx(ctx, tx, previous, "task_superseded_before_start")
		if err != nil {
			return Submission{}, err
		}
		if finish != nil {
			cancelled = append(cancelled, finish)
			if previous.queued {
				queuedCount--
			}
		}
	}
	var busy bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM runs WHERE task_id=? AND slot_released=0)", taskID).Scan(&busy); err != nil {
		return Submission{}, err
	}
	if busy {
		return Submission{}, ErrBusy
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM runs WHERE slot_released=0 AND status NOT IN ('queued','retry_wait')").Scan(&count); err != nil {
		return Submission{}, err
	}
	queued := count+s.extraSlots >= s.maxActive || queuedCount > 0
	if queued && queuedCount >= s.maxQueued {
		return Submission{}, ErrQueue
	}
	id, err := randomID("run_")
	if err != nil {
		return Submission{}, err
	}
	env, err = s.withRunNotification(env, request.Principal, id)
	if err != nil {
		return Submission{}, err
	}
	// Never let a selector override a task identity, proxy or notification token.
	if accounts.task.Key != "" && environmentValue(env, accounts.task.Key) != accounts.firstValue() {
		return Submission{}, ErrInvalid
	}
	if accounts.task.Key == "" && len(accounts.defaults) == 0 {
		accounts = nil
	}
	logID, err := randomID("log_")
	if err != nil {
		return Submission{}, err
	}
	now := time.Now().UTC()
	var taskValue any
	var taskPointer *string
	var intervalPointer *int
	if !debug {
		taskValue, taskPointer, intervalPointer = taskID, &taskID, &interval
	}
	run := Run{ID: id, TaskID: taskPointer, TaskName: name, Command: raw, Source: "manual", Status: "starting", MaxRetries: maxRetries, TimeoutSeconds: &timeout, DelaySeconds: &delaySeconds, LogID: &logID, CreatedAt: now}
	if intervalPointer != nil {
		run.RetryIntervalSeconds = intervalPointer
	}
	if debug {
		run.Source = "debug"
	} else if fire != nil {
		run.Source = "cron"
	}
	if fire != nil {
		run.Source = "cron"
		at, virtual := fire.At.UTC(), fire.Virtual
		run.ScheduledAt, run.ScheduledVirtualAt = &at, &virtual
	}
	if delaySeconds > 0 {
		run.Status = "delaying"
	}
	if queued {
		run.Status = "queued"
	}
	logPath := logID + ".log"
	if _, err = tx.ExecContext(ctx, "INSERT INTO logs(id,relative_path,source,resource_type,resource_id,created_at,updated_at) VALUES(?,?,'task','run',?,?,?)", logID, logPath, id, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		return Submission{}, err
	}
	var virtualValue any
	if run.ScheduledVirtualAt != nil {
		virtualValue = run.ScheduledVirtualAt.Format(time.RFC3339Nano)
	}
	var intervalValue any
	if intervalPointer != nil {
		intervalValue = interval
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO runs(id,task_id,task_name,command,source,status,max_retries,retry_interval_seconds,timeout_seconds,delay_seconds,scheduled_at,scheduled_virtual_at,log_id,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)", id, taskValue, name, raw, run.Source, run.Status, maxRetries, intervalValue, timeout, delaySeconds, timeValue(run.ScheduledAt), virtualValue, logID, now.Format(time.RFC3339Nano)); err != nil {
		return Submission{}, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO run_submissions VALUES(?,?,?)", request.Principal, claim.Receipt.ID, id); err != nil {
		return Submission{}, err
	}
	if s.notifications != nil && !debug {
		if err := s.notifications.CaptureRunTx(ctx, tx, request.Principal, id, notificationPolicy); err != nil {
			return Submission{}, err
		}
	}
	if fire != nil {
		if _, err := tx.ExecContext(ctx, "INSERT INTO run_schedules VALUES(?,?,?)", taskID, fire.At.UTC().Format(time.RFC3339Nano), id); err != nil {
			return Submission{}, err
		}
	}
	receipt, err := s.ops.AdvanceTx(ctx, tx, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "accepted", Phase: "admission", ResourceID: &id, Result: runResult(run)})
	if err != nil {
		return Submission{}, err
	}
	if err = tx.Commit(); err != nil {
		return Submission{}, err
	}
	for _, finish := range cancelled {
		finish()
	}
	snapshot := run
	logSnapshot := logID
	snapshot.LogID = &logSnapshot
	if !debug {
		taskSnapshot := taskID
		snapshot.TaskID = &taskSnapshot
	}
	timeoutSnapshot := timeout
	snapshot.TimeoutSeconds = &timeoutSnapshot
	delaySnapshot := delaySeconds
	snapshot.DelaySeconds = &delaySnapshot
	if intervalPointer != nil {
		intervalSnapshot := interval
		snapshot.RetryIntervalSeconds = &intervalSnapshot
	}
	if run.ScheduledAt != nil {
		at, virtual := *run.ScheduledAt, *run.ScheduledVirtualAt
		snapshot.ScheduledAt, snapshot.ScheduledVirtualAt = &at, &virtual
	}
	active := &activeRun{run: snapshot, principal: request.Principal, operationID: receipt.ID, logPath: logPath, env: env, queued: queued, workerDone: make(chan struct{}), cancel: make(chan struct{}), delayLimit: delayLimit, enabledTypes: enabledTypes}
	active.accounts, active.commandTimeout = accounts, commandTimeout
	s.active[id] = active
	s.wg.Add(1)
	if queued {
		s.queue = append(s.queue, active)
	} else {
		s.reserveAccounts(active, count)
		go s.execute(active)
	}
	if len(cancelled) > 0 {
		if err := s.dispatchQueued(); err != nil {
			s.persistentFault = err
			s.refreshFault()
		}
	}
	return Submission{Operation: receipt, Run: run}, nil
}

// Stop persists an idempotent stop request for one live Run before signalling
// only the process handle owned by this service instance.
func (s *Service) Stop(ctx context.Context, request operations.Request, id string) (StopSubmission, error) {
	if !validResource(id) {
		return StopSubmission{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"run_id": id})
	request.Intent = operations.Intent{Kind: "tasks.stop", ResourceType: "run", ResourceID: id, Options: options}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.closing {
		return StopSubmission{}, ErrClosed
	}
	tx, err := s.database.DB.BeginTx(ctx, nil)
	if err != nil {
		return StopSubmission{}, err
	}
	defer tx.Rollback()
	current, err := s.loadRun(ctx, tx, request.Principal, id)
	if err != nil {
		return StopSubmission{}, err
	}
	claim, err := s.ops.ClaimTx(ctx, tx, request)
	if err != nil {
		return StopSubmission{}, err
	}
	if !claim.Owner {
		if claim.Receipt.Kind != "tasks.stop" || claim.Receipt.ResourceType != "run" || claim.Receipt.ResourceID == nil || *claim.Receipt.ResourceID != id {
			return StopSubmission{}, operations.ErrConflict
		}
		return StopSubmission{Operation: claim.Receipt, Run: current}, tx.Commit()
	}
	active := s.active[id]
	if active == nil || active.recovering || current.SlotReleased || active.stopRequested && active.execution == nil {
		return StopSubmission{}, ErrStopUnavailable
	}
	retry := active.execution != nil && active.execution.StopRetryAvailable()
	if (active.stopSignalSent || current.Status == "unknown") && !retry {
		return StopSubmission{}, ErrStopUnavailable
	}
	if active.execution != nil {
		if active.execution.completed() && !retry {
			return StopSubmission{}, ErrStopUnavailable
		}
	}
	update, err := tx.ExecContext(ctx, "UPDATE runs SET stop_requested=1,stop_reason=CASE WHEN stop_reason='' THEN 'stop_requested' ELSE stop_reason END WHERE id=? AND slot_released=0", id)
	if err != nil {
		return StopSubmission{}, err
	}
	if count, err := update.RowsAffected(); err != nil || count != 1 {
		return StopSubmission{}, ErrStopUnavailable
	}
	current.StopRequested = true
	if current.StopReason == "" {
		current.StopReason = "stop_requested"
	}
	receipt, err := s.ops.AdvanceTx(ctx, tx, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "running", Phase: "request"})
	if err != nil {
		return StopSubmission{}, err
	}
	result, _ := json.Marshal(map[string]any{"run_id": id, "stop_requested": true})
	receipt, err = s.ops.AdvanceTx(ctx, tx, request.Principal, receipt.ID, receipt.Version, operations.Change{State: "succeeded", Phase: "complete", Result: result})
	if err != nil {
		return StopSubmission{}, err
	}
	if err := tx.Commit(); err != nil {
		return StopSubmission{}, err
	}
	active.stopRequested = true
	active.retryCancelled = true
	s.cancelDelay(active)
	if active.stopReason == "" {
		active.stopReason = current.StopReason
	}
	if active.queued {
		s.removeQueued(active)
		go s.cancelQueued(active)
	} else if active.execution != nil {
		active.stopSignalSent = active.execution.Interrupt(5*time.Second) == nil || active.stopSignalSent
		if active.execution.completed() || retry && active.execution.releasePending() {
			active.recovering = true
			s.wg.Add(1)
			go s.recoverRelease(active)
		}
	}
	return StopSubmission{Operation: receipt, Run: current}, nil
}

func (s *Service) StopDebug(ctx context.Context, request operations.Request, id string) (StopSubmission, error) {
	run, err := s.Get(ctx, request.Principal, id)
	if err != nil {
		return StopSubmission{}, err
	}
	if run.Source != "debug" {
		return StopSubmission{}, ErrInvalid
	}
	return s.Stop(ctx, request, id)
}

func runResult(run Run) json.RawMessage {
	result, _ := json.Marshal(map[string]any{"run_id": run.ID, "run": run})
	return result
}
