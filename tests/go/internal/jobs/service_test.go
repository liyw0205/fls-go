package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func fixture(t *testing.T, options Options, handler Handler) (*Service, *store.Store) {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(db, operations.New(db), options)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Register("test.work", handler); err != nil {
		t.Fatal(err)
	}
	if err = s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
		s.Wait()
		db.Close()
	})
	return s, db
}

func request(n int) operations.Request {
	key := fmt.Sprintf("%032x", n)
	return operations.Request{Principal: "admin", RequestID: key, Key: key, Intent: operations.Intent{Kind: "test.work", ResourceType: "job", Options: json.RawMessage(`{}`)}}
}

func submit(t *testing.T, s *Service, n int) Submission {
	t.Helper()
	result, err := s.Submit(context.Background(), request(n))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func await(t *testing.T, s *Service, id, status string) Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err := s.Get(context.Background(), "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == status {
			return job
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("job did not reach", status)
	return Job{}
}

func TestSubmissionSingleWinnerAliasesAndIsolation(t *testing.T) {
	var calls atomic.Int32
	s, _ := fixture(t, Options{}, func(ctx context.Context, _ Job, progress Progress) (operations.Change, error) {
		calls.Add(1)
		if err := progress(json.RawMessage(`{"processed":1}`)); err != nil {
			return operations.Change{}, err
		}
		return operations.Change{State: "succeeded", Result: json.RawMessage(`{"applied":true}`)}, nil
	})
	var wg sync.WaitGroup
	results := make(chan Submission, 16)
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.Submit(context.Background(), request(1))
			results <- result
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var id string
	for result := range results {
		if id == "" {
			id = result.Job.ID
		}
		if result.Job.ID != id || result.Operation.ResourceID == nil || *result.Operation.ResourceID != id {
			t.Fatal("submission split", result)
		}
	}
	job := await(t, s, id, "succeeded")
	if calls.Load() != 1 || string(job.Progress) != `{"processed":1}` || string(job.Result) != `{"applied":true}` {
		t.Fatal(job, calls.Load())
	}
	alias := request(1)
	alias.RequestID = request(2).RequestID
	result, err := s.Submit(context.Background(), alias)
	if err != nil || result.Job.ID != id || result.Operation.RequestID != request(1).RequestID {
		t.Fatal("alias lost original", result, err)
	}
	alias.Intent.Options = json.RawMessage(`{"different":true}`)
	if _, err = s.Submit(context.Background(), alias); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("changed intent reused key", err)
	}
	if _, err = s.Get(context.Background(), "other", id); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross-principal read", err)
	}
	page, err := s.List(context.Background(), "other", "", "", 1, 10)
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		t.Fatal(page, err)
	}
	page, err = s.List(context.Background(), "admin", "test.work", "succeeded", 1, 10)
	if err != nil || page.Total != 1 || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	data, _ := json.Marshal(job)
	if strings.Contains(string(data), "principal") || strings.Contains(string(data), "input") {
		t.Fatal("private metadata leaked")
	}
}

func TestQueueCapacityIncludesDurableDequeuedWork(t *testing.T) {
	started := make(chan struct{}, 1)
	s, db := fixture(t, Options{Workers: 1, Queue: 1}, func(ctx context.Context, _ Job, _ Progress) (operations.Change, error) {
		started <- struct{}{}
		<-ctx.Done()
		return operations.Change{State: "cancelled"}, nil
	})
	submit(t, s, 1)
	<-started
	// Simulate a worker that dequeued an ID but is waiting to claim it.
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := db.DB.Exec(`INSERT INTO jobs(id,kind,operation_id,resource_type,status,version,created_at,updated_at,principal) VALUES('waiting','test.work',NULL,'job','queued',?, ?, ?, 'admin')`, strings.Repeat("a", 64), time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Unlock()
	_, err = s.Submit(context.Background(), request(2))
	s.mu.Lock()
	if !errors.Is(err, ErrQueue) {
		t.Fatal("durable queued work exceeded capacity", err)
	}
	var count int
	if err = db.DB.QueryRow("SELECT count(*) FROM operation_requests WHERE request_id=?", request(2).RequestID).Scan(&count); err != nil || count != 0 {
		t.Fatal("capacity rejection left evidence", count, err)
	}
	if _, err = db.DB.Exec("DELETE FROM jobs WHERE id='waiting'"); err != nil {
		t.Fatal(err)
	}
}

func TestJobEvidenceRejectsOversizedProgress(t *testing.T) {
	s, db := fixture(t, Options{}, func(context.Context, Job, Progress) (operations.Change, error) {
		return operations.Change{State: "succeeded"}, nil
	})
	job := await(t, s, submit(t, s, 1).Job.ID, "succeeded")
	value := `{"oversized":"` + strings.Repeat("x", operations.MaxJSON) + `"}`
	if _, err := db.DB.Exec("UPDATE jobs SET progress_json=? WHERE id=?", value, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), "admin", job.ID); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("oversized progress was hidden as null", err)
	}
}

func TestQueuedAndRunningCancellationWithIndependentReceipts(t *testing.T) {
	started := make(chan struct{}, 1)
	s, _ := fixture(t, Options{Workers: 1, Queue: 2}, func(ctx context.Context, _ Job, _ Progress) (operations.Change, error) {
		started <- struct{}{}
		<-ctx.Done()
		return operations.Change{State: "cancelled"}, nil
	})
	first := submit(t, s, 1)
	<-started
	second := submit(t, s, 2)
	for i, job := range []Job{second.Job, await(t, s, first.Job.ID, "running")} {
		req := request(10 + i)
		receipt, err := s.Cancel(context.Background(), req, job.ID, job.Version)
		if err != nil || receipt.State != "succeeded" || receipt.ID == job.OperationID {
			t.Fatal(receipt, err)
		}
		again, err := s.Cancel(context.Background(), req, job.ID, job.Version)
		if err != nil || again.ID != receipt.ID {
			t.Fatal("cancel did not replay", again, err)
		}
		await(t, s, job.ID, "cancelled")
	}
	if len(started) != 0 {
		t.Fatal("queued cancellation executed handler")
	}
}

func TestRetentionAndAtomicSubmissionFailure(t *testing.T) {
	t.Run("kind-specific limit", func(t *testing.T) {
		limits := map[string]int{"test.work": 2}
		s, db := fixture(t, Options{PerKindLimit: limits}, func(context.Context, Job, Progress) (operations.Change, error) {
			return operations.Change{State: "succeeded"}, nil
		})
		limits["test.work"] = 100
		for i := 1; i <= 2; i++ {
			await(t, s, submit(t, s, i).Job.ID, "succeeded")
		}
		if _, err := s.Submit(context.Background(), request(3)); !errors.Is(err, operations.ErrCapacity) {
			t.Fatal("kind limit ignored or externally mutated", err)
		}
		if _, err := s.Submit(context.Background(), request(1)); err != nil {
			t.Fatal("kind limit blocked replay", err)
		}
		for _, limit := range []int{0, operations.MaxOperations + 1} {
			if _, err := New(db, operations.New(db), Options{PerKindLimit: map[string]int{"test.work": limit}}); !errors.Is(err, operations.ErrInvalid) {
				t.Fatal("invalid kind limit accepted", err)
			}
		}
	})
	s, db := fixture(t, Options{}, func(context.Context, Job, Progress) (operations.Change, error) {
		return operations.Change{State: "succeeded"}, nil
	})
	for i := 1; i <= MaxPerKind; i++ {
		await(t, s, submit(t, s, i).Job.ID, "succeeded")
	}
	if _, err := s.Submit(context.Background(), request(101)); !errors.Is(err, operations.ErrCapacity) {
		t.Fatal("retention cap ignored", err)
	}
	if _, err := s.Submit(context.Background(), request(1)); err != nil {
		t.Fatal("capacity blocked replay", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != MaxPerKind {
		t.Fatal(count, err)
	}
	other, otherDB := fixture(t, Options{}, func(context.Context, Job, Progress) (operations.Change, error) {
		return operations.Change{State: "succeeded"}, nil
	})
	if _, err := otherDB.DB.Exec("CREATE TRIGGER reject_job BEFORE INSERT ON job_submissions BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Submit(context.Background(), request(1)); err == nil {
		t.Fatal("accepted failed submission")
	}
	for _, table := range []string{"jobs", "operations", "operation_requests", "operation_events"} {
		if err := otherDB.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("partial submission", table, count, err)
		}
	}
}

func TestAdmissionBindsPrivateInputRollsBackAndSkipsReplays(t *testing.T) {
	s, db := fixture(t, Options{}, func(context.Context, Job, Progress) (operations.Change, error) {
		return operations.Change{State: "succeeded"}, nil
	})
	ctx := context.Background()
	if _, err := db.DB.Exec("CREATE TABLE admission_effect(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	admit := func(ctx context.Context, tx *sql.Tx, id string) (json.RawMessage, *string, error) {
		calls++
		if _, err := tx.ExecContext(ctx, "INSERT INTO admission_effect VALUES(?)", id); err != nil {
			return nil, nil, err
		}
		resource := "proxy-bound"
		return json.RawMessage(`{"private":"ciphertext"}`), &resource, nil
	}
	if _, err := db.DB.Exec("CREATE TRIGGER fail_admission BEFORE INSERT ON job_submissions BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitWithAdmission(ctx, request(1), admit); err == nil {
		t.Fatal("submission failure ignored")
	}
	for _, table := range []string{"admission_effect", "jobs", "operations", "operation_requests"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("partial admission", table, count, err)
		}
	}
	if _, err := db.DB.Exec("DROP TRIGGER fail_admission"); err != nil {
		t.Fatal(err)
	}
	created, err := s.SubmitWithAdmission(ctx, request(1), admit)
	if err != nil || created.Job.ResourceID == nil || *created.Job.ResourceID != "proxy-bound" || string(created.Job.Input) != `{"private":"ciphertext"}` {
		t.Fatal(created, err)
	}
	await(t, s, created.Job.ID, "succeeded")
	if replay, err := s.SubmitWithAdmission(ctx, request(1), admit); err != nil || replay.Job.ID != created.Job.ID || calls != 2 {
		t.Fatal("admission ran on replay", calls, err)
	}
	invalid := func(context.Context, *sql.Tx, string) (json.RawMessage, *string, error) {
		resource := "bad\nresource"
		return json.RawMessage(`{}`), &resource, nil
	}
	if _, err := s.SubmitWithAdmission(ctx, request(2), invalid); !errors.Is(err, operations.ErrInvalid) {
		t.Fatal("invalid resource persisted", err)
	}
	if _, err := operations.New(db).ByRequest(ctx, "admin", request(2).RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("invalid admission receipt", err)
	}
}

func TestUnknownExecutorAndTerminalPersistenceFailure(t *testing.T) {
	for _, mode := range []string{"panic", "error", "invalid", "storage"} {
		t.Run(mode, func(t *testing.T) {
			finish := make(chan struct{})
			s, db := fixture(t, Options{Workers: 1}, func(context.Context, Job, Progress) (operations.Change, error) {
				<-finish
				switch mode {
				case "panic":
					panic("private details")
				case "error":
					return operations.Change{}, errors.New("private details")
				case "invalid":
					return operations.Change{State: "running"}, nil
				}
				return operations.Change{State: "succeeded"}, nil
			})
			job := await(t, s, submit(t, s, 1).Job.ID, "running")
			if mode == "storage" {
				if _, err := db.DB.Exec("CREATE TRIGGER reject_completion BEFORE UPDATE OF status ON jobs WHEN NEW.status='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"); err != nil {
					t.Fatal(err)
				}
			}
			close(finish)
			if mode != "storage" {
				await(t, s, job.ID, "unknown")
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				s.mu.Lock()
				fault := s.fault
				s.mu.Unlock()
				if fault != nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
			s.mu.Lock()
			fault := s.fault
			s.mu.Unlock()
			if fault == nil {
				t.Fatal("terminal failure not surfaced")
			}
			if _, err := s.Submit(context.Background(), request(2)); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal(err)
			}
			current, err := s.Get(context.Background(), "admin", job.ID)
			if err != nil || current.Status != "running" {
				t.Fatal("invented completion", current, err)
			}
		})
	}
}

func TestStopTimeoutDoesNotClaimWorkerExit(t *testing.T) {
	release := make(chan struct{})
	s, _ := fixture(t, Options{Workers: 1}, func(context.Context, Job, Progress) (operations.Change, error) {
		<-release
		return operations.Change{State: "succeeded"}, nil
	})
	defer close(release)
	await(t, s, submit(t, s, 1).Job.ID, "running")
	second := submit(t, s, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown claimed worker exit", err)
	}
	await(t, s, second.Job.ID, "cancelled")
	if _, err := s.Submit(context.Background(), request(3)); !errors.Is(err, ErrClosed) {
		t.Fatal("accepted after shutdown", err)
	}
	select {
	case <-s.done:
		t.Fatal("worker still active")
	default:
	}
}

func TestRestartMarksIncompleteJobAndOriginalOperationUnknown(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old, err := New(db, operations.New(db), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Register("test.work", func(context.Context, Job, Progress) (operations.Change, error) {
		t.Fatal("unexpected execution")
		return operations.Change{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Durable queued state as left by a process crash before workers ran.
	old.started = true
	result := submit(t, old, 1)
	next, err := New(db, operations.New(db), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	job, err := next.Get(context.Background(), "admin", result.Job.ID)
	if err != nil || job.Status != "unknown" || job.Version == result.Job.Version {
		t.Fatal(job, err)
	}
	receipt, err := next.ops.ByRequest(context.Background(), "admin", request(1).RequestID)
	if err != nil || receipt.State != "unknown" || receipt.Code != "restart_unknown" {
		t.Fatal(receipt, err)
	}
	if err = next.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = next.Register("test.work", func(context.Context, Job, Progress) (operations.Change, error) {
		t.Fatal("unknown re-executed")
		return operations.Change{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = next.Start(); err != nil {
		t.Fatal(err)
	}
	defer next.Stop(context.Background())
	replay, err := next.Submit(context.Background(), request(1))
	if err != nil || replay.Job.Status != "unknown" {
		t.Fatal(replay, err)
	}
}

func TestWorkerConcurrencyAndRealQueueBound(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	defer close(release)
	var active, maximum atomic.Int32
	s, db := fixture(t, Options{Workers: 2, Queue: 1}, func(ctx context.Context, _ Job, _ Progress) (operations.Change, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for {
			old := maximum.Load()
			if old >= n || maximum.CompareAndSwap(old, n) {
				break
			}
		}
		started <- struct{}{}
		select {
		case <-release:
			return operations.Change{State: "succeeded"}, nil
		case <-ctx.Done():
			return operations.Change{State: "cancelled"}, nil
		}
	})
	submit(t, s, 1)
	<-started
	submit(t, s, 2)
	<-started
	third := submit(t, s, 3)
	if _, err := s.Submit(context.Background(), request(4)); !errors.Is(err, ErrQueue) {
		t.Fatal("queue exceeded bound", err)
	}
	if maximum.Load() != 2 {
		t.Fatal("worker count not enforced", maximum.Load())
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 3 {
		t.Fatal("queue rejection left an operation", count, err)
	}
	if err := s.Register("test.late", func(context.Context, Job, Progress) (operations.Change, error) { return operations.Change{}, nil }); err == nil {
		t.Fatal("registered after start")
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	await(t, s, third.Job.ID, "cancelled")
	if active.Load() != 0 {
		t.Fatal("stop returned before worker exit")
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal("repeated shutdown failed", err)
	}
}

func TestCancelledSubmissionContextAndQueryDoNotCancelWork(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	s, _ := fixture(t, Options{Workers: 1}, func(ctx context.Context, _ Job, _ Progress) (operations.Change, error) {
		started <- struct{}{}
		select {
		case <-release:
			return operations.Change{State: "succeeded"}, nil
		case <-ctx.Done():
			return operations.Change{State: "cancelled"}, nil
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	result, err := s.Submit(ctx, request(1))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	<-started
	if _, err = s.Get(ctx, "admin", result.Job.ID); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled query did not cancel itself", err)
	}
	job := await(t, s, result.Job.ID, "running")
	if job.CancelRequested {
		t.Fatal("caller cancellation cancelled job")
	}
}

func TestCorruptJobEvidenceAndImmutableSubmission(t *testing.T) {
	for _, query := range []string{
		"UPDATE jobs SET result_json='{\"duplicate\":1,\"duplicate\":2}'",
		"UPDATE jobs SET status='invalid'",
		"UPDATE jobs SET code='INVALID'",
		"UPDATE jobs SET message=char(10)",
		"UPDATE jobs SET updated_at='invalid'",
	} {
		t.Run(query, func(t *testing.T) {
			s, db := fixture(t, Options{}, func(context.Context, Job, Progress) (operations.Change, error) {
				return operations.Change{State: "succeeded"}, nil
			})
			job := await(t, s, submit(t, s, 1).Job.ID, "succeeded")
			if _, err := db.DB.Exec(query); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Get(context.Background(), "admin", job.ID); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal("invalid evidence returned", err)
			}
		})
	}
}
