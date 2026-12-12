package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

func reconcileBulkResult(t *testing.T, change operations.Change) bulkResult {
	t.Helper()
	var result bulkResult
	if err := json.Unmarshal(change.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestReconcileBulkUsesOriginalReceiptsNotCurrentTaskState(t *testing.T) {
	s, db := fixture(t)
	a, _ := created(t, s, 1, input())
	b, _ := created(t, s, 2, input())
	jobID := "job_reconcile_evidence"
	intent, err := BulkIntent(Bulk{Action: "disable", Items: []BulkItem{{ID: a.ID, Revision: 1}, {ID: b.ID, Revision: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	key := bulkRequestID(jobID, a.ID)
	if _, err = db.DB.Exec("CREATE TRIGGER reject_bulk_item BEFORE UPDATE ON tasks WHEN OLD.id='" + b.ID + "' BEGIN SELECT RAISE(ABORT,'synthetic interrupted transaction'); END"); err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{ID: jobID, Kind: "tasks.bulk", Principal: "admin", Input: intent.Options, Result: json.RawMessage(`{}`)}
	interrupted, err := s.BulkHandler(context.Background(), job, func(json.RawMessage) error { return nil })
	if err != nil || interrupted.State != "unknown" {
		t.Fatal("transaction failure did not produce unknown", interrupted, err)
	}
	job.Result = interrupted.Result
	if _, err = db.DB.Exec("DROP TRIGGER reject_bulk_item"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = db.DB.QueryRow("SELECT count(*) FROM operation_requests WHERE request_id=?", bulkRequestID(jobID, b.ID)).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed item leaked a transaction receipt", count, err)
	}
	if _, err = s.Flag(context.Background(), request(3), a.ID, 2, "pinned", true); err != nil {
		t.Fatal(err)
	}

	for _, action := range []string{"confirm_applied", "confirm_not_applied"} {
		tx, txErr := db.DB.BeginTx(context.Background(), nil)
		if txErr != nil {
			t.Fatal(txErr)
		}
		_, err = s.ReconcileBulk(context.Background(), tx, job, action)
		tx.Rollback()
		if !errors.Is(err, operations.ErrTransition) {
			t.Fatalf("mixed durable evidence accepted %s: %v", action, err)
		}
	}

	tx, err := db.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	change, err := s.ReconcileBulk(context.Background(), tx, job, "verify")
	tx.Rollback()
	if err != nil || change.State != "partial" {
		t.Fatalf("verify did not derive a partial result: %#v %v", change, err)
	}
	result := reconcileBulkResult(t, change)
	if result.Applied != 1 || result.Failed != 1 || result.Unprocessed != 0 || result.Items[0].OperationID == "" || result.Items[0].RequestID != key || result.Items[1].Code != "not_applied" {
		t.Fatalf("unexpected receipt-derived result: %#v", result)
	}
	current, err := s.Get(context.Background(), a.ID)
	if err != nil || current.Revision != 3 || current.Enabled || !current.Pinned {
		t.Fatalf("reconciliation changed or substituted current task state: %#v %v", current, err)
	}
	current, err = s.Get(context.Background(), b.ID)
	if err != nil || current.Revision != 1 || !current.Enabled {
		t.Fatalf("unprocessed item was automatically retried: %#v %v", current, err)
	}
}

func TestReconcileBulkRejectsReceiptForDifferentIntent(t *testing.T) {
	s, db := fixture(t)
	task, _ := created(t, s, 1, input())
	jobID := "job_reconcile_corrupt"
	intent, err := BulkIntent(Bulk{Action: "disable", Items: []BulkItem{{ID: task.ID, Revision: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	key := bulkRequestID(jobID, task.ID)
	if _, err = s.Flag(context.Background(), operations.Request{Principal: "admin", RequestID: key, Key: key}, task.ID, 1, "pinned", true); err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{ID: jobID, Kind: "tasks.bulk", Principal: "admin", Input: intent.Options, Result: json.RawMessage(`{}`)}
	tx, err := db.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ReconcileBulk(context.Background(), tx, job, "verify")
	tx.Rollback()
	if !errors.Is(err, operations.ErrCorrupt) {
		t.Fatalf("mismatched operation receipt did not fail closed: %v", err)
	}
}

func TestReconcileBulkRejectsMalformedPriorResult(t *testing.T) {
	s, db := fixture(t)
	task, _ := created(t, s, 1, input())
	jobID := "job_reconcile_bad_result"
	intent, err := BulkIntent(Bulk{Action: "disable", Items: []BulkItem{{ID: task.ID, Revision: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, previous := range []string{
		`{"total":1,"failed":1,"items":[{"id":"` + task.ID + `","state":"unknown","request_id":"wrong","code":"storage_busy"}]}`,
		`{"untrusted":true}`,
		`{"total":0}`,
	} {
		job := jobs.Job{ID: jobID, Kind: "tasks.bulk", Principal: "admin", Input: intent.Options, Result: json.RawMessage(previous)}
		tx, err := db.DB.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ReconcileBulk(context.Background(), tx, job, "verify")
		tx.Rollback()
		if !errors.Is(err, operations.ErrCorrupt) {
			t.Fatalf("malformed prior item evidence was accepted (%s): %v", previous, err)
		}
	}
}

func TestReconcileBulkAllRegisteredActions(t *testing.T) {
	for _, action := range []string{"enable", "disable", "pin", "unpin", "copy", "delete"} {
		t.Run(action, func(t *testing.T) {
			s, db := fixture(t)
			task, _ := created(t, s, 1, input())
			intent, err := BulkIntent(Bulk{Action: action, Items: []BulkItem{{ID: task.ID, Revision: 1}}})
			if err != nil {
				t.Fatal(err)
			}
			job := jobs.Job{ID: "job_reconcile_" + action, Kind: "tasks.bulk", Principal: "admin", Input: intent.Options}
			completed, err := s.BulkHandler(context.Background(), job, func(json.RawMessage) error { return nil })
			if err != nil || completed.State != "succeeded" {
				t.Fatal(completed, err)
			}
			job.Result = completed.Result
			tx, err := db.DB.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			verified, err := s.ReconcileBulk(context.Background(), tx, job, "confirm_applied")
			tx.Rollback()
			if err != nil || verified.State != "succeeded" || reconcileBulkResult(t, verified).Applied != 1 {
				t.Fatal("registered action receipt did not verify", action, verified, err)
			}
		})
	}
}
