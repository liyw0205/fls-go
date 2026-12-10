package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func reconciliationFixture(t *testing.T, handler Handler, reconciler Reconciler) *Service {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(db, operations.New(db), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Register("test.work", handler); err != nil {
		t.Fatal(err)
	}
	if reconciler != nil {
		if err = s.RegisterReconciler("test.work", reconciler); err != nil {
			t.Fatal(err)
		}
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
		_ = db.Close()
	})
	return s
}

func reconcileRequest(n int) operations.Request {
	key := fmt.Sprintf("%032x", n)
	return operations.Request{Principal: "admin", RequestID: key, Key: key}
}

func TestReconcileUsesRegisteredEvidenceAndIdempotentRequest(t *testing.T) {
	s := reconciliationFixture(t,
		func(context.Context, Job, Progress) (operations.Change, error) {
			return operations.Change{State: "unknown", Code: "executor_unknown", Message: "Evidence was interrupted"}, nil
		},
		func(_ context.Context, _ *sql.Tx, _ Job, action string) (operations.Change, error) {
			if action != "verify" {
				return operations.Change{}, operations.ErrUnsupported
			}
			return operations.Change{State: "succeeded", Result: json.RawMessage(`{"verified":true}`)}, nil
		},
	)
	initial := submit(t, s, 1)
	unknown := await(t, s, initial.Job.ID, "unknown")
	original, err := s.ops.Get(context.Background(), "admin", unknown.OperationID)
	if err != nil {
		t.Fatal(err)
	}

	wrong := reconcileRequest(2)
	if _, err := s.Reconcile(context.Background(), wrong, unknown.OperationID, original.Version, "confirm_applied"); !errors.Is(err, operations.ErrUnsupported) {
		t.Fatalf("unregistered action was accepted: %v", err)
	}
	if _, err := s.Reconcile(context.Background(), wrong, unknown.OperationID, strings.Repeat("0", 64), "verify"); !errors.Is(err, operations.ErrStale) {
		t.Fatalf("stale job version was accepted: %v", err)
	}

	request := reconcileRequest(3)
	foreign := reconcileRequest(3)
	foreign.Principal = "other"
	if _, err := s.Reconcile(context.Background(), foreign, unknown.OperationID, original.Version, "verify"); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("another principal reconciled the operation: %v", err)
	}
	first, err := s.Reconcile(context.Background(), request, unknown.OperationID, original.Version, "verify")
	if err != nil || first.State != "succeeded" || first.Code != "" {
		t.Fatalf("reconciliation receipt: %#v %v", first, err)
	}
	resolved, err := s.Get(context.Background(), "admin", unknown.ID)
	if err != nil || resolved.Status != "succeeded" || string(resolved.Result) != `{"verified":true}` {
		t.Fatalf("job was not reconciled: %#v %v", resolved, err)
	}
	operation, err := s.ops.Get(context.Background(), "admin", unknown.OperationID)
	if err != nil || operation.State != "succeeded" || operation.Events[len(operation.Events)-1].Phase != "reconcile" {
		t.Fatalf("operation evidence was not appended: %#v %v", operation, err)
	}

	replay, err := s.Reconcile(context.Background(), request, unknown.OperationID, original.Version, "verify")
	if err != nil || replay.ID != first.ID || replay.Version != first.Version {
		t.Fatalf("reconcile request did not replay: %#v %v", replay, err)
	}
	newKey := reconcileRequest(4)
	if _, err := s.Reconcile(context.Background(), newKey, unknown.OperationID, original.Version, "verify"); !errors.Is(err, operations.ErrStale) {
		t.Fatalf("new key bypassed the expected version: %v", err)
	}
}

func TestReconcileRejectsActiveJobAndUnknownWithoutReconciler(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	s := reconciliationFixture(t,
		func(ctx context.Context, _ Job, _ Progress) (operations.Change, error) {
			started <- struct{}{}
			select {
			case <-release:
				return operations.Change{State: "unknown", Code: "executor_unknown", Message: "Synthetic uncertainty"}, nil
			case <-ctx.Done():
				return operations.Change{State: "unknown", Code: "executor_unknown", Message: "Synthetic uncertainty"}, nil
			}
		}, nil,
	)
	initial := submit(t, s, 1)
	<-started
	active, err := s.Get(context.Background(), "admin", initial.Job.ID)
	if err != nil || active.Status != "running" {
		t.Fatalf("job did not start: %#v %v", active, err)
	}
	original, err := s.ops.Get(context.Background(), "admin", active.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Reconcile(context.Background(), reconcileRequest(2), active.OperationID, original.Version, "verify"); !errors.Is(err, operations.ErrTransition) {
		t.Fatalf("active job was reconciled: %v", err)
	}
	close(release)
	unknown := await(t, s, active.ID, "unknown")
	original, err = s.ops.Get(context.Background(), "admin", unknown.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Reconcile(context.Background(), reconcileRequest(3), unknown.OperationID, original.Version, "verify"); !errors.Is(err, operations.ErrUnsupported) {
		t.Fatalf("unregistered operation was reconciled: %v", err)
	}
}

func TestReconcileRollsBackJobOriginalAndNewReceiptTogether(t *testing.T) {
	s := reconciliationFixture(t,
		func(context.Context, Job, Progress) (operations.Change, error) {
			return operations.Change{State: "unknown"}, nil
		},
		func(context.Context, *sql.Tx, Job, string) (operations.Change, error) {
			return operations.Change{State: "succeeded", Result: json.RawMessage(`{"verified":true}`)}, nil
		},
	)
	initial := submit(t, s, 1)
	unknown := await(t, s, initial.Job.ID, "unknown")
	original, err := s.ops.Get(context.Background(), "admin", unknown.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("CREATE TRIGGER reject_reconciled_job BEFORE UPDATE ON jobs WHEN NEW.status='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic reconciliation failure'); END"); err != nil {
		t.Fatal(err)
	}
	request := reconcileRequest(2)
	if _, err = s.Reconcile(context.Background(), request, original.ID, original.Version, "verify"); err == nil {
		t.Fatal("job storage failure was accepted")
	}
	current, err := s.Get(context.Background(), "admin", unknown.ID)
	if err != nil || current.Status != "unknown" || current.Version != unknown.Version {
		t.Fatal("job escaped transaction rollback", current, err)
	}
	retained, err := s.ops.Get(context.Background(), "admin", original.ID)
	if err != nil || retained.State != "unknown" || retained.Version != original.Version || len(retained.Events) != len(original.Events) {
		t.Fatal("original operation escaped transaction rollback", retained, err)
	}
	if _, err = s.ops.ByRequest(context.Background(), "admin", request.RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("new reconcile receipt escaped transaction rollback", err)
	}
	if _, err = s.db.Exec("DROP TRIGGER reject_reconciled_job"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Reconcile(context.Background(), request, original.ID, original.Version, "verify"); err != nil {
		t.Fatal("rolled-back request identity could not be reused", err)
	}
}
