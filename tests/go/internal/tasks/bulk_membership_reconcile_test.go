package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"fls-go/internal/operations"
)

func TestBulkMembershipReconcileUsesDurableReceiptsAfterResourcesDisappear(t *testing.T) {
	for _, action := range []string{"move", "remove"} {
		t.Run(action, func(t *testing.T) {
			s, db := fixture(t)
			target, _ := createdCollection(t, s, 1)
			in := input()
			if action == "remove" {
				in.CollectionID = &target.ID
			}
			a, _ := created(t, s, 2, in)
			b, _ := created(t, s, 3, in)
			if _, err := db.DB.Exec(fmt.Sprintf(`CREATE TRIGGER reject_membership_reconcile BEFORE UPDATE OF collection_id ON tasks WHEN NEW.id=%q BEGIN SELECT RAISE(ABORT,'injected'); END`, b.ID)); err != nil {
				t.Fatal(err)
			}
			reloads := &reloadCounter{}
			s.SetScheduler(reloads)
			job := membershipJob(t, "job_membership_evidence", action, target.ID, BulkItem{ID: a.ID, Revision: 1}, BulkItem{ID: b.ID, Revision: 1})
			interrupted, err := s.BulkHandler(t.Context(), job, func(json.RawMessage) error { return nil })
			if err != nil || interrupted.State != "unknown" || reloads.count != 1 {
				t.Fatal(interrupted, reloads.count, err)
			}
			job.Result = interrupted.Result
			if _, err := db.DB.Exec("DROP TRIGGER reject_membership_reconcile"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Delete(t.Context(), request(4), a.ID, 2); err != nil {
				t.Fatal(err)
			}
			collection, err := s.GetCollection(t.Context(), target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.DeleteCollection(t.Context(), request(5), target.ID, collection.Revision); err != nil {
				t.Fatal(err)
			}
			beforeReloads := reloads.count
			current, err := s.Get(t.Context(), b.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, reconcileAction := range []string{"confirm_applied", "confirm_not_applied", "verify"} {
				tx, err := db.DB.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				change, err := s.ReconcileBulk(t.Context(), tx, job, reconcileAction)
				tx.Rollback()
				if reconcileAction != "verify" {
					if !errors.Is(err, operations.ErrTransition) {
						t.Fatal("confirmation contradicted partial evidence", change, err)
					}
					continue
				}
				result := reconcileBulkResult(t, change)
				if err != nil || change.State != "partial" || result.Applied != 1 || result.Failed != 1 || result.Items[0].State != "succeeded" || result.Items[1].Code != "not_applied" {
					t.Fatal("current resources replaced historical evidence", change, err)
				}
			}
			after, err := s.Get(t.Context(), b.ID)
			if err != nil || after.Revision != current.Revision || after.CollectionID != nil || reloads.count != beforeReloads {
				t.Fatal("reconcile reran uncommitted membership", after, err)
			}
		})
	}
}

func TestBulkMembershipProgressFailureKeepsOriginalTransactionEvidence(t *testing.T) {
	s, db := fixture(t)
	target, _ := createdCollection(t, s, 1)
	a, _ := created(t, s, 2, input())
	b, _ := created(t, s, 3, input())
	job := membershipJob(t, "job_membership_progress", "move", target.ID, BulkItem{ID: a.ID, Revision: 1}, BulkItem{ID: b.ID, Revision: 1})
	lost := errors.New("injected progress storage failure")
	if _, err := s.BulkHandler(t.Context(), job, func(json.RawMessage) error { return lost }); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	tx, err := db.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	change, err := s.ReconcileBulk(t.Context(), tx, job, "verify")
	tx.Rollback()
	result := reconcileBulkResult(t, change)
	if err != nil || result.Applied != 1 || result.Items[1].Code != "not_applied" || change.State != "partial" {
		t.Fatal("lost progress hid committed transaction", change, err)
	}
}

func TestBulkMembershipReconcileRejectsDifferentTargetActionAndCorruptResult(t *testing.T) {
	for _, mode := range []string{"target", "action", "corrupt", "missing_receipt"} {
		t.Run(mode, func(t *testing.T) {
			s, db := fixture(t)
			target, _ := createdCollection(t, s, 1)
			other, _ := createdCollection(t, s, 2)
			task, _ := created(t, s, 3, input())
			item := BulkItem{ID: task.ID, Revision: 1}
			job := membershipJob(t, "job_membership_bad_evidence", "move", target.ID, item)
			change, err := s.BulkHandler(t.Context(), job, func(json.RawMessage) error { return nil })
			if err != nil || change.State != "succeeded" {
				t.Fatal(change, err)
			}
			job.Result = change.Result
			row := reconcileBulkResult(t, change).Items[0]
			switch mode {
			case "target":
				job.Input = membershipJob(t, job.ID, "move", other.ID, item).Input
			case "action":
				job.Input = membershipJob(t, job.ID, "remove", target.ID, item).Input
			case "corrupt":
				_, err = db.DB.Exec("UPDATE operations SET result_json=? WHERE id=?", `{"member":{"id":"wrong","revision":2,"collection_id":"wrong","state":"moved"},"previous_collection_id":null}`, row.OperationID)
			case "missing_receipt":
				job.ID += "_missing"
				prior := reconcileBulkResult(t, change)
				prior.Items[0].RequestID = bulkRequestID(job.ID, task.ID)
				job.Result, err = json.Marshal(prior)
			}
			if err != nil {
				t.Fatal(err)
			}
			tx, err := db.DB.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.ReconcileBulk(t.Context(), tx, job, "verify")
			tx.Rollback()
			if !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal("contradictory evidence accepted", mode, err)
			}
		})
	}
}

func TestBulkMembershipReceiptValidationFailsClosed(t *testing.T) {
	item := BulkItem{ID: "task_a", Revision: 1}
	for _, tc := range []struct{ action, data string }{
		{"move", `{"member":{"id":"task_a","revision":2,"collection_id":"collection_a","state":"moved"},"previous_collection_id":null}`},
		{"move", `{"member":{"id":"task_a","revision":1,"collection_id":"collection_a","state":"unchanged"},"previous_collection_id":"collection_a"}`},
		{"remove", `{"member":{"id":"task_a","revision":2,"collection_id":null,"state":"removed"},"previous_collection_id":"collection_a"}`},
		{"remove", `{"member":{"id":"task_a","revision":1,"collection_id":null,"state":"unchanged"},"previous_collection_id":null}`},
	} {
		if !validMembershipReceipt(json.RawMessage(tc.data), item, tc.action, "collection_a") {
			t.Fatal("valid membership receipt rejected", tc)
		}
	}
	for _, data := range []string{
		`{}`, `null`, `{"member":null,"previous_collection_id":null}`,
		`{"member":{"id":"task_a","revision":2,"collection_id":"collection_a","state":"moved"}}`,
		`{"member":{"id":"task_a","revision":2,"state":"removed"},"previous_collection_id":"collection_a"}`,
		`{"member":{"id":"task_a","revision":2,"collection_id":"collection_a","state":"moved","secret":"hidden"},"previous_collection_id":null}`,
		`{"member":{"id":"task_a","revision":2,"revision":3,"collection_id":"collection_a","state":"moved"},"previous_collection_id":null}`,
		`{"member":{"id":"task_a","revision":2,"collection_id":"collection_other","state":"moved"},"previous_collection_id":null}`,
		`{"member":{"id":"task_a","revision":3,"collection_id":"collection_a","state":"moved"},"previous_collection_id":null}`,
		`{"member":{"id":"task_a","revision":1,"collection_id":"collection_a","state":"unchanged"},"previous_collection_id":null}`,
		`{"member":{"id":"task_a","revision":2,"collection_id":null,"state":"removed"},"previous_collection_id":"collection_other"}`,
	} {
		for _, action := range []string{"move", "remove"} {
			if validMembershipReceipt(json.RawMessage(data), item, action, "collection_a") {
				t.Fatal("malformed receipt accepted", action, data)
			}
		}
	}
}
