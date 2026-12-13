package jobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

type Service struct {
	db               *sql.DB
	ops              *operations.Service
	mu               sync.Mutex
	queue            chan string
	handlers         map[string]Handler
	reconcilers      map[string]Reconciler
	active           map[string]context.CancelFunc
	workers          int
	limits           map[string]int
	started, closing bool
	fault            error
	stopErr          error
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{}
	wg               sync.WaitGroup
}

func New(database *store.Store, receipts *operations.Service, options Options) (*Service, error) {
	if options.Workers == 0 {
		options.Workers = 2
	}
	if options.Queue == 0 {
		options.Queue = 100
	}
	if options.Workers < 1 || options.Workers > 32 || options.Queue < 1 || options.Queue > 1000 || receipts == nil || database == nil || database.DB == nil {
		return nil, operations.ErrInvalid
	}
	ctx, cancel := context.WithCancel(context.Background())
	limits := make(map[string]int, len(options.PerKindLimit))
	for kind, limit := range options.PerKindLimit {
		if _, err := operations.Digest("admin", operations.Intent{Kind: kind, ResourceType: "job"}); err != nil || limit < 1 || limit > operations.MaxOperations {
			cancel()
			return nil, operations.ErrInvalid
		}
		limits[kind] = limit
	}
	return &Service{db: database.DB, ops: receipts, workers: options.Workers, limits: limits, queue: make(chan string, options.Queue), handlers: make(map[string]Handler), reconcilers: make(map[string]Reconciler), active: make(map[string]context.CancelFunc), ctx: ctx, cancel: cancel, done: make(chan struct{})}, nil
}

func (s *Service) Register(kind string, handler Handler) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closing || handler == nil || s.handlers[kind] != nil {
		return operations.ErrInvalid
	}
	if _, err := operations.Digest("admin", operations.Intent{Kind: kind, ResourceType: "job"}); err != nil {
		return err
	}
	s.handlers[kind] = handler
	return nil
}

func (s *Service) RegisterReconciler(kind string, reconciler Reconciler) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closing || s.handlers[kind] == nil || reconciler == nil || s.reconcilers[kind] != nil {
		return operations.ErrInvalid
	}
	s.reconcilers[kind] = reconciler
	return nil
}

func (s *Service) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closing {
		return ErrClosed
	}
	s.started = true
	s.wg.Add(s.workers)
	for i := 0; i < s.workers; i++ {
		go s.worker()
	}
	go func() { s.wg.Wait(); close(s.done) }()
	return nil
}

func stamp(job *Job) {
	previous := job.Version
	job.Version = ""
	data, _ := json.Marshal(struct {
		Previous string
		Job      *Job
	}{previous, job})
	digest := sha256.Sum256(data)
	job.Version = hex.EncodeToString(digest[:])
}

// GetTx reads the job and its original receipt in the caller's transaction.
func (s *Service) GetTx(ctx context.Context, tx *sql.Tx, principal, id string) (Job, error) {
	return s.load(ctx, tx, principal, id)
}

func (s *Service) load(ctx context.Context, tx *sql.Tx, principal, id string) (Job, error) {
	var job Job
	var operation, resource, progress, result, input sql.NullString
	var created, updated string
	var progressTooLarge bool
	err := tx.QueryRowContext(ctx, `SELECT id,kind,operation_id,status,resource_type,resource_id,
CASE WHEN length(CAST(progress_json AS BLOB))<=? THEN progress_json ELSE NULL END,
CASE WHEN length(CAST(result_json AS BLOB))<=? THEN result_json ELSE NULL END,
CASE WHEN length(CAST(input_json AS BLOB))<=? THEN input_json ELSE NULL END,
coalesce(length(CAST(progress_json AS BLOB))>?,0),
code,message,cancel_requested,version,created_at,updated_at FROM jobs WHERE principal=? AND id=?`, operations.MaxJSON, operations.MaxJSON, operations.MaxJSON, operations.MaxJSON, principal, id).Scan(&job.ID, &job.Kind, &operation, &job.Status, &job.ResourceType, &resource, &progress, &result, &input, &progressTooLarge, &job.Code, &job.Message, &job.CancelRequested, &job.Version, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, operations.ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	if !operation.Valid || !result.Valid || !input.Valid || progressTooLarge || operations.ValidateObject([]byte(result.String)) != nil || operations.ValidateObject([]byte(input.String)) != nil || progress.Valid && operations.ValidateObject([]byte(progress.String)) != nil {
		return Job{}, operations.ErrCorrupt
	}
	if _, err := operations.Digest(principal, operations.Intent{Kind: job.Kind, ResourceType: job.ResourceType, ResourceID: resource.String}); err != nil || !metadata(job.Code, job.Message) {
		return Job{}, operations.ErrCorrupt
	}
	if len(job.Version) != 64 || !validStatus(job.Status) {
		return Job{}, operations.ErrCorrupt
	}
	for _, c := range job.Version {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return Job{}, operations.ErrCorrupt
		}
	}
	job.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Job{}, operations.ErrCorrupt
	}
	job.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Job{}, operations.ErrCorrupt
	}
	job.Principal, job.OperationID = principal, operation.String
	job.Result, job.Input = json.RawMessage(result.String), json.RawMessage(input.String)
	if resource.Valid {
		job.ResourceID = &resource.String
	}
	if progress.Valid {
		job.Progress = json.RawMessage(progress.String)
	}
	var mapped string
	if err = tx.QueryRowContext(ctx, "SELECT operation_id FROM job_submissions WHERE principal=? AND job_id=?", principal, id).Scan(&mapped); err != nil || mapped != job.OperationID {
		return Job{}, operations.ErrCorrupt
	}
	receipt, err := s.ops.GetTx(ctx, tx, principal, job.OperationID)
	if err != nil || receipt.Kind != job.Kind || receipt.ResourceType != job.ResourceType || receipt.ResourceID == nil || *receipt.ResourceID != job.ID || receipt.State != operationState(job.Status) {
		return Job{}, operations.ErrCorrupt
	}
	return job, nil
}

func metadata(code, message string) bool {
	if len(message) > 2048 || !utf8.ValidString(message) || strings.ContainsFunc(message, func(c rune) bool { return c < 32 || c == 127 }) {
		return false
	}
	if code == "" {
		return true
	}
	_, err := operations.Digest("admin", operations.Intent{Kind: code, ResourceType: "job"})
	return err == nil
}

func operationState(status string) string {
	if status == "queued" {
		return "accepted"
	}
	return status
}

func validStatus(status string) bool {
	switch status {
	case "queued", "running", "succeeded", "failed", "cancelled", "partial", "unknown":
		return true
	}
	return false
}

func (s *Service) Get(ctx context.Context, principal, id string) (Job, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	job, err := s.load(ctx, tx, principal, id)
	if err != nil {
		return Job{}, err
	}
	return job, tx.Commit()
}

func (s *Service) List(ctx context.Context, principal, kind, status string, page, size int) (Page, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 || len(kind) > 64 || status != "" && !validStatus(status) {
		return Page{}, operations.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: make([]Job, 0), Page: page, PageSize: size}
	where := "principal=? AND (?='' OR kind=?) AND (?='' OR status=?)"
	args := []any{principal, kind, kind, status, status}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE "+where, args...).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM jobs WHERE "+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		return Page{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return Page{}, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return Page{}, err
	}
	for _, id := range ids {
		job, err := s.load(ctx, tx, principal, id)
		if err != nil {
			return Page{}, err
		}
		result.Items = append(result.Items, job)
	}
	return result, tx.Commit()
}

func (s *Service) Submit(ctx context.Context, request operations.Request) (Submission, error) {
	return s.SubmitWithAdmission(ctx, request, nil)
}

// Admission binds domain input in the job transaction; original replays skip it.
func (s *Service) SubmitWithAdmission(ctx context.Context, request operations.Request, admit Admission) (Submission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.closing {
		return Submission{}, ErrClosed
	}
	if s.fault != nil {
		return Submission{}, operations.ErrCorrupt
	}
	if s.handlers[request.Intent.Kind] == nil {
		return Submission{}, ErrUnsupported
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Submission{}, err
	}
	defer tx.Rollback()
	claim, err := s.ops.ClaimTx(ctx, tx, request)
	if err != nil {
		return Submission{}, err
	}
	if !claim.Owner {
		var id string
		if err = tx.QueryRowContext(ctx, "SELECT job_id FROM job_submissions WHERE principal=? AND operation_id=?", request.Principal, claim.Receipt.ID).Scan(&id); err != nil {
			return Submission{}, operations.ErrCorrupt
		}
		job, err := s.load(ctx, tx, request.Principal, id)
		if err != nil {
			return Submission{}, err
		}
		return Submission{Operation: claim.Receipt, Job: job}, tx.Commit()
	}
	var queued int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE status='queued'").Scan(&queued); err != nil {
		return Submission{}, err
	}
	if queued >= cap(s.queue) || len(s.queue) >= cap(s.queue) {
		return Submission{}, ErrQueue
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE kind=?", request.Intent.Kind).Scan(&count); err != nil {
		return Submission{}, err
	}
	limit := s.limits[request.Intent.Kind]
	if limit == 0 {
		limit = MaxPerKind
	}
	if count >= limit {
		return Submission{}, operations.ErrCapacity
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return Submission{}, err
	}
	input := request.Intent.Options
	id := "job_" + hex.EncodeToString(random[:])
	var resourceID *string
	if admit != nil {
		input, resourceID, err = admit(ctx, tx, id)
		if err != nil {
			return Submission{}, err
		}
		if resourceID != nil {
			if *resourceID == "" {
				return Submission{}, operations.ErrInvalid
			}
			if _, err := operations.Digest(request.Principal, operations.Intent{Kind: request.Intent.Kind, ResourceType: request.Intent.ResourceType, ResourceID: *resourceID}); err != nil {
				return Submission{}, err
			}
			value := *resourceID
			resourceID = &value
		}
	}
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	if operations.ValidateObject(input) != nil {
		return Submission{}, operations.ErrInvalid
	}
	now := time.Now().UTC()
	job := Job{ID: id, Kind: request.Intent.Kind, OperationID: claim.Receipt.ID, Principal: request.Principal, Status: "queued", ResourceType: request.Intent.ResourceType, ResourceID: resourceID, Input: append(json.RawMessage(nil), input...), Result: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now}
	stamp(&job)
	_, err = tx.ExecContext(ctx, `INSERT INTO jobs(id,kind,operation_id,resource_type,resource_id,status,result_json,version,created_at,updated_at,principal,input_json) VALUES(?,?,?,?,?,'queued','{}',?,?,?,?,?)`, job.ID, job.Kind, job.OperationID, job.ResourceType, job.ResourceID, job.Version, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), job.Principal, string(job.Input))
	if err != nil {
		return Submission{}, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO job_submissions VALUES(?,?,?)", job.Principal, job.OperationID, job.ID); err != nil {
		return Submission{}, err
	}
	result, _ := json.Marshal(map[string]string{"job_id": job.ID})
	receipt, err := s.ops.AdvanceTx(ctx, tx, request.Principal, claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "accepted", Phase: "queue", ResourceID: &job.ID, Result: result})
	if err != nil {
		return Submission{}, err
	}
	if err = tx.Commit(); err != nil {
		return Submission{}, err
	}
	s.queue <- job.ID
	return Submission{Operation: receipt, Job: job}, nil
}

func (s *Service) Reconcile(ctx context.Context, request operations.Request, operationID, expectedVersion, action string) (operations.Receipt, error) {
	if action != "verify" && action != "confirm_applied" && action != "confirm_not_applied" {
		return operations.Receipt{}, operations.ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"action": action})
	request.Intent = operations.Intent{Kind: "operations.reconcile", ResourceType: "operation", ResourceID: operationID, Versions: map[string]string{"operation": expectedVersion}, Options: options}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.closing {
		return operations.Receipt{}, ErrClosed
	}
	if s.fault != nil {
		return operations.Receipt{}, operations.ErrCorrupt
	}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		var jobID string
		err := tx.QueryRowContext(ctx, "SELECT job_id FROM job_submissions WHERE principal=? AND operation_id=?", request.Principal, operationID).Scan(&jobID)
		if errors.Is(err, sql.ErrNoRows) {
			return operations.Change{}, operations.ErrNotFound
		}
		if err != nil {
			return operations.Change{}, err
		}
		job, err := s.load(ctx, tx, request.Principal, jobID)
		if err != nil {
			return operations.Change{}, err
		}
		operation, err := s.ops.GetTx(ctx, tx, request.Principal, operationID)
		if err != nil {
			return operations.Change{}, err
		}
		if operation.Version != expectedVersion {
			return operations.Change{}, operations.ErrStale
		}
		if job.Status != "unknown" || operation.State != "unknown" || s.active[jobID] != nil {
			return operations.Change{}, operations.ErrTransition
		}
		reconciler := s.reconcilers[job.Kind]
		if reconciler == nil {
			return operations.Change{}, operations.ErrUnsupported
		}
		change, err := reconciler(ctx, tx, job, action)
		if err != nil {
			return operations.Change{}, err
		}
		if !terminalStatus(change.State) || change.Result != nil && operations.ValidateObject(change.Result) != nil || !metadata(change.Code, change.Message) {
			return operations.Change{}, operations.ErrInvalid
		}
		job.Status, job.Code, job.Message = change.State, change.Code, change.Message
		if change.Result != nil {
			job.Result = append(json.RawMessage(nil), change.Result...)
		}
		snapshot, _ := json.Marshal(map[string]any{"job_id": job.ID, "status": job.Status, "result": job.Result})
		if _, err = s.ops.ReconcileTx(ctx, tx, request.Principal, operationID, expectedVersion, operations.Change{State: job.Status, Phase: "reconcile", Code: job.Code, Message: job.Message, Result: snapshot}); err != nil {
			return operations.Change{}, err
		}
		if err = s.save(ctx, tx, job); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"operation_id": operationID, "job_id": job.ID, "status": job.Status, "result": job.Result})
		return operations.Change{Result: result}, nil
	})
}

func terminalStatus(state string) bool {
	switch state {
	case "succeeded", "failed", "cancelled", "partial":
		return true
	default:
		return false
	}
}

func (s *Service) save(ctx context.Context, tx *sql.Tx, job Job) error {
	previous := job.Version
	job.UpdatedAt = time.Now().UTC()
	stamp(&job)
	var progress any
	if job.Progress != nil {
		progress = string(job.Progress)
	}
	result, err := tx.ExecContext(ctx, "UPDATE jobs SET status=?,result_json=?,progress_json=?,code=?,message=?,cancel_requested=?,version=?,updated_at=? WHERE principal=? AND id=? AND version=?", job.Status, string(job.Result), progress, job.Code, job.Message, job.CancelRequested, job.Version, job.UpdatedAt.Format(time.RFC3339Nano), job.Principal, job.ID, previous)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return operations.ErrStale
	}
	return nil
}

func (s *Service) transition(ctx context.Context, tx *sql.Tx, job Job, state, phase string, result, progress json.RawMessage, code, message string) error {
	if result != nil && operations.ValidateObject(result) != nil || progress != nil && operations.ValidateObject(progress) != nil {
		return operations.ErrInvalid
	}
	receipt, err := s.ops.GetTx(ctx, tx, job.Principal, job.OperationID)
	if err != nil {
		return err
	}
	job.Status, job.Code, job.Message = state, code, message
	if result != nil {
		job.Result = result
	}
	if progress != nil {
		job.Progress = progress
	}
	snapshot, _ := json.Marshal(map[string]any{"job_id": job.ID, "status": job.Status, "result": job.Result})
	if _, err = s.ops.AdvanceTx(ctx, tx, job.Principal, job.OperationID, receipt.Version, operations.Change{State: operationState(state), Phase: phase, Result: snapshot, Code: code, Message: message}); err != nil {
		return err
	}
	return s.save(ctx, tx, job)
}

func (s *Service) Cancel(ctx context.Context, request operations.Request, id, version string) (operations.Receipt, error) {
	request.Intent = operations.Intent{Kind: "jobs.cancel", ResourceType: "job", ResourceID: id, Versions: map[string]string{"job": version}}
	s.mu.Lock()
	defer s.mu.Unlock()
	receipt, err := s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		job, err := s.load(ctx, tx, request.Principal, id)
		if err != nil {
			return operations.Change{}, err
		}
		if job.Version != version {
			return operations.Change{}, operations.ErrStale
		}
		if job.Status != "queued" && job.Status != "running" {
			return operations.Change{}, operations.ErrTransition
		}
		job.CancelRequested = true
		if job.Status == "queued" {
			err = s.transition(ctx, tx, job, "cancelled", "cancel", nil, nil, "cancelled_before_start", "Job cancelled before execution")
		} else {
			err = s.save(ctx, tx, job)
		}
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"job_id": id, "cancel_requested": true})
		return operations.Change{Result: result}, nil
	})
	if err == nil {
		if cancel := s.active[id]; cancel != nil {
			cancel()
		}
	}
	return receipt, err
}

func (s *Service) Recover(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return ErrClosed
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.ops.RecoverTx(ctx, tx); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE jobs SET status='unknown',code='restart_unknown',message='Completion evidence is unavailable after restart',version=lower(hex(randomblob(32))),updated_at=? WHERE status NOT IN ('succeeded','failed','cancelled','partial','unknown')`, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT principal,id FROM jobs ORDER BY id LIMIT ?", operations.MaxOperations+1)
	if err != nil {
		return err
	}
	type identity struct{ principal, id string }
	var items []identity
	for rows.Next() {
		var item identity
		if err = rows.Scan(&item.principal, &item.id); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if len(items) > operations.MaxOperations {
		return operations.ErrCapacity
	}
	for _, item := range items {
		if _, err = s.load(ctx, tx, item.principal, item.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.closing = true
		s.cancel()
		s.mu.Unlock()
		return nil
	}
	if !s.closing {
		s.closing = true
		s.cancel()
		durable, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		tx, err := s.db.BeginTx(durable, nil)
		if err == nil {
			rows, queryErr := tx.QueryContext(durable, "SELECT principal,id FROM jobs WHERE status='queued' LIMIT ?", cap(s.queue)+1)
			type item struct{ principal, id string }
			var items []item
			if queryErr == nil {
				for rows.Next() {
					var row item
					if queryErr = rows.Scan(&row.principal, &row.id); queryErr != nil {
						break
					}
					items = append(items, row)
				}
				queryErr = errors.Join(queryErr, rows.Err(), rows.Close())
			}
			if queryErr == nil && len(items) > cap(s.queue) {
				queryErr = operations.ErrCapacity
			}
			for _, row := range items {
				if queryErr != nil {
					break
				}
				job, loadErr := s.load(durable, tx, row.principal, row.id)
				queryErr = loadErr
				if queryErr == nil {
					job.CancelRequested = true
					queryErr = s.transition(durable, tx, job, "cancelled", "shutdown", nil, nil, "shutdown_cancelled", "Job cancelled before execution during shutdown")
				}
			}
			if queryErr == nil {
				queryErr = tx.Commit()
			}
			tx.Rollback()
			err = queryErr
		}
		s.stopErr = err
		cancel()
		close(s.queue)
	}
	s.mu.Unlock()
	select {
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return errors.Join(s.stopErr, s.fault)
	case <-ctx.Done():
		return fmt.Errorf("job workers have not exited: %w", ctx.Err())
	}
}

func (s *Service) Wait() { <-s.done }
