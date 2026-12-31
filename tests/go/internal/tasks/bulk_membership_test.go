package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

func TestBulkMembershipIntentContract(t *testing.T) {
	for _, action := range []string{"move", "remove"} {
		t.Run(action, func(t *testing.T) {
			var input Bulk
			if err := json.Unmarshal([]byte(`{"action":"`+action+`","items":[{"id":"task_a","revision":1}],"collection_id":"collection_target"}`), &input); err != nil {
				t.Fatal(err)
			}
			intent, err := BulkIntent(input)
			if err != nil || !bytes.Contains(intent.Options, []byte(`"collection_id":"collection_target"`)) {
				t.Fatal("bulk membership intent unavailable or lost its target", intent, err)
			}
			first, err := operations.Digest("admin", intent)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(`{"action":"`+action+`","items":[{"id":"task_a","revision":1}],"collection_id":"collection_other"}`), &input); err != nil {
				t.Fatal(err)
			}
			intent, err = BulkIntent(input)
			if err != nil {
				t.Fatal(err)
			}
			second, err := operations.Digest("admin", intent)
			if err != nil || first == second {
				t.Fatal("membership confirmation does not bind its target", err)
			}
		})
	}
	for _, action := range []string{"enable", "disable", "pin", "unpin", "copy", "delete"} {
		input := Bulk{Action: action, Items: []BulkItem{{ID: "task_a", Revision: 1}}}
		intent, err := BulkIntent(input)
		want, _ := json.Marshal(input)
		if err != nil || !bytes.Equal(intent.Options, want) || bytes.Contains(intent.Options, []byte("collection_id")) {
			t.Fatal("legacy canonical job input changed", action, intent, err)
		}
	}
}

func membershipJob(t *testing.T, id, action, collectionID string, items ...BulkItem) jobs.Job {
	t.Helper()
	intent, err := BulkIntent(Bulk{Action: action, CollectionID: &collectionID, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	return jobs.Job{ID: id, Principal: "admin", Kind: "tasks.bulk", Input: intent.Options, Result: json.RawMessage(`{}`)}
}

func TestBulkMembershipIntentRejectsInvalidTargetsAndPreservesLegacyBytes(t *testing.T) {
	target := "collection_target"
	empty := ""
	item := BulkItem{ID: "task_a", Revision: 1}
	for _, in := range []Bulk{
		{Action: "move", Items: []BulkItem{item}},
		{Action: "remove", CollectionID: &empty, Items: []BulkItem{item}},
		{Action: "enable", CollectionID: &target, Items: []BulkItem{item}},
		{Action: "move", CollectionID: &target},
		{Action: "remove", CollectionID: &target, Items: make([]BulkItem, 101)},
		{Action: "move", CollectionID: &target, Items: []BulkItem{item, {ID: item.ID, Revision: 2}}},
	} {
		if _, err := BulkIntent(in); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid membership batch accepted", in, err)
		}
	}
	for _, action := range []string{"enable", "disable", "pin", "unpin", "copy", "delete"} {
		intent, err := BulkIntent(Bulk{Action: action, Items: []BulkItem{item}})
		want := fmt.Sprintf(`{"action":%q,"items":[{"id":"task_a","revision":1}]}`, action)
		if err != nil || string(intent.Options) != want {
			t.Fatal("legacy canonical bytes changed", intent, want, err)
		}
	}
}

func TestBulkMembershipMovesAcrossCollectionsAndRetainsTaskSecretsAndRuns(t *testing.T) {
	s, db := fixture(t)
	source, _ := createdCollection(t, s, 1)
	target, _ := createdCollection(t, s, 2)
	in := input()
	in.CollectionID = &source.ID
	secret := map[string]*string{"TOKEN": envValue("synthetic-membership-secret")}
	in.Env = &secret
	task, _ := created(t, s, 3, in)
	var cipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", task.ID).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,slot_released,created_at) VALUES('membership_run',?,'original','sleep 30','manual','unknown',0,'2026-12-12T00:00:00Z')`, task.ID); err != nil {
		t.Fatal(err)
	}
	reloads := &reloadCounter{}
	s.SetScheduler(reloads)
	job := membershipJob(t, "job_membership_move", "move", target.ID, BulkItem{ID: task.ID, Revision: 1})
	change, err := s.BulkHandler(t.Context(), job, func(json.RawMessage) error { return nil })
	result := reconcileBulkResult(t, change)
	if err != nil || change.State != "succeeded" || result.Applied != 1 || reloads.count != 1 {
		t.Fatal(change, reloads.count, err)
	}
	receipt, err := s.ops.ByRequest(t.Context(), "admin", result.Items[0].RequestID)
	if err != nil || receipt.Kind != "tasks.collection" || !validMembershipReceipt(receipt.Result, BulkItem{ID: task.ID, Revision: 1}, "move", target.ID) || bytes.Contains(receipt.Result, []byte(*secret["TOKEN"])) || bytes.Contains(receipt.Result, []byte(task.Command)) {
		t.Fatal("bad or leaking membership receipt", receipt, err)
	}
	current, err := s.Get(t.Context(), task.ID)
	if err != nil || current.Revision != 2 || current.CollectionID == nil || *current.CollectionID != target.ID || !current.UpdatedAt.After(task.UpdatedAt) {
		t.Fatal(current, err)
	}
	current.Revision, current.CollectionID, current.UpdatedAt, current.RunCount, current.LastRunAt, current.LastRunStatus, current.LastRunLogID = task.Revision, task.CollectionID, task.UpdatedAt, task.RunCount, task.LastRunAt, task.LastRunStatus, task.LastRunLogID
	if !reflect.DeepEqual(current, task) {
		t.Fatal("membership changed unrelated task fields", current, task)
	}
	for id, want := range map[string][2]int64{source.ID: {3, 0}, target.ID: {2, 1}} {
		collection, err := s.GetCollection(t.Context(), id)
		if err != nil || collection.Revision != want[0] || int64(collection.TaskCount) != want[1] {
			t.Fatal("collection revision/count drift", collection, err)
		}
	}
	var afterCipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", task.ID).Scan(&afterCipher); err != nil || !bytes.Equal(cipher, afterCipher) {
		t.Fatal("membership rewrote encrypted environment", err)
	}
	var runTask, status, command string
	var released, stopping bool
	if err := db.DB.QueryRow("SELECT task_id,status,command,slot_released,stop_requested FROM runs WHERE id='membership_run'").Scan(&runTask, &status, &command, &released, &stopping); err != nil || runTask != task.ID || status != "unknown" || command != "sleep 30" || released || stopping {
		t.Fatal("membership changed execution evidence", err)
	}
	replay, err := s.BulkHandler(t.Context(), job, func(json.RawMessage) error { return nil })
	if err != nil || !bytes.Equal(replay.Result, change.Result) || reloads.count != 1 {
		t.Fatal("replay mutated or replaced original result", replay, err)
	}
}

func TestBulkMembershipNoopsConflictsStaleAndMissingTargets(t *testing.T) {
	for _, mode := range []string{"move_noop", "remove", "remove_noop", "foreign", "stale", "missing_task", "missing_collection", "deleted_collection"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := fixture(t)
			target, _ := createdCollection(t, s, 1)
			other, _ := createdCollection(t, s, 2)
			in := input()
			if mode == "move_noop" || mode == "remove" {
				in.CollectionID = &target.ID
			} else if mode == "foreign" {
				in.CollectionID = &other.ID
			}
			task, _ := created(t, s, 3, in)
			action, wantCode, wantState := "remove", "", "unchanged"
			item := BulkItem{ID: task.ID, Revision: task.Revision}
			switch mode {
			case "move_noop":
				action = "move"
			case "remove":
				wantState = "removed"
			case "foreign":
				wantCode = "collection_conflict"
			case "stale":
				item.Revision, wantCode = 99, "stale_revision"
			case "missing_task":
				item.ID, wantCode = "missing", "not_found"
			case "missing_collection":
				target.ID, wantCode = "missing", "not_found"
			case "deleted_collection":
				if _, err := s.DeleteCollection(t.Context(), request(4), target.ID, 1); err != nil {
					t.Fatal(err)
				}
				wantCode = "not_found"
			}
			reloads := &reloadCounter{}
			s.SetScheduler(reloads)
			job := membershipJob(t, "job_membership_"+mode, action, target.ID, item)
			change, err := s.BulkHandler(t.Context(), job, func(json.RawMessage) error { return nil })
			result := reconcileBulkResult(t, change)
			if err != nil || len(result.Items) != 1 || result.Items[0].Code != wantCode {
				t.Fatal(change, err)
			}
			if wantCode != "" {
				if change.State != "failed" || result.Applied != 0 || result.Failed != 1 || reloads.count != 0 {
					t.Fatal(change, reloads.count)
				}
				if _, err := s.ops.ByRequest(t.Context(), "admin", result.Items[0].RequestID); !errors.Is(err, operations.ErrNotFound) {
					t.Fatal("failed transaction retained receipt", err)
				}
				return
			}
			receipt, err := s.ops.ByRequest(t.Context(), "admin", result.Items[0].RequestID)
			var membership taskMembershipResult
			if err != nil || json.Unmarshal(receipt.Result, &membership) != nil || membership.Member.State != wantState || !validMembershipReceipt(receipt.Result, item, action, target.ID) || result.Applied != 1 {
				t.Fatal("no-op must have its own durable success receipt", receipt, err)
			}
			wantRevision, wantReloads := int64(1), 0
			if mode == "remove" {
				wantRevision, wantReloads = 2, 1
			}
			current, err := s.Get(t.Context(), task.ID)
			if err != nil || current.Revision != wantRevision || reloads.count != wantReloads {
				t.Fatal(current, reloads.count, err)
			}
		})
	}
}

func TestBulkMembershipPartialRollbackCancellationAndDeletedTarget(t *testing.T) {
	for _, mode := range []string{"rollback", "cancel", "deleted_target"} {
		t.Run(mode, func(t *testing.T) {
			s, db := fixture(t)
			target, _ := createdCollection(t, s, 1)
			a, _ := created(t, s, 2, input())
			b, _ := created(t, s, 3, input())
			if mode == "rollback" {
				if _, err := db.DB.Exec(fmt.Sprintf(`CREATE TRIGGER reject_membership BEFORE UPDATE OF collection_id ON tasks WHEN NEW.id=%q BEGIN SELECT RAISE(ABORT,'injected rollback'); END`, b.ID)); err != nil {
					t.Fatal(err)
				}
			}
			reloads := &reloadCounter{}
			s.SetScheduler(reloads)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			job := membershipJob(t, "job_membership_partial", "move", target.ID, BulkItem{ID: a.ID, Revision: 1}, BulkItem{ID: b.ID, Revision: 1})
			updates := 0
			change, err := s.BulkHandler(ctx, job, func(json.RawMessage) error {
				updates++
				if updates == 1 {
					if mode == "cancel" {
						cancel()
						return context.Canceled
					}
					if mode == "deleted_target" {
						_, err := s.DeleteCollection(t.Context(), request(4), target.ID, 2)
						return err
					}
				}
				return nil
			})
			result := reconcileBulkResult(t, change)
			if err != nil || result.Applied != 1 || result.Items[0].State != "succeeded" {
				t.Fatal("partial job lost committed first item", change, err)
			}
			if mode == "cancel" && (!result.Cancelled || result.Unprocessed != 1 || change.State != "partial") || mode == "rollback" && (change.State != "unknown" || result.Items[1].State != "unknown") || mode == "deleted_target" && (change.State != "partial" || result.Items[1].Code != "not_found") {
				t.Fatal("wrong partial classification", change)
			}
			current, err := s.Get(t.Context(), b.ID)
			if err != nil || current.Revision != 1 || current.CollectionID != nil {
				t.Fatal("failed/unprocessed task changed", current, err)
			}
			if _, err := s.ops.ByRequest(t.Context(), "admin", bulkRequestID(job.ID, b.ID)); !errors.Is(err, operations.ErrNotFound) {
				t.Fatal("failed/unprocessed item has a receipt", err)
			}
			if mode != "deleted_target" {
				collection, err := s.GetCollection(t.Context(), target.ID)
				if err != nil || collection.Revision != 2 || collection.TaskCount != 1 || reloads.count != 1 {
					t.Fatal("rollback/no-op notified or changed collection", collection, reloads.count, err)
				}
			}
		})
	}
}

func TestBulkMembershipConcurrentMovesHaveOneRevisionWinner(t *testing.T) {
	s, _ := fixture(t)
	a, _ := createdCollection(t, s, 1)
	b, _ := createdCollection(t, s, 2)
	task, _ := created(t, s, 3, input())
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i, target := range []string{a.ID, b.ID} {
		wg.Go(func() {
			_, err := s.changeTaskMembership(t.Context(), request(4+i), BulkItem{ID: task.ID, Revision: 1}, "move", target)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	winners := 0
	for err := range errs {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	current, err := s.Get(t.Context(), task.ID)
	if err != nil || winners != 1 || current.Revision != 2 || current.CollectionID == nil {
		t.Fatal("concurrent move lost revision guard", current, winners, err)
	}
}

func TestBulkMembershipPreviewUsesTheSameMembershipCandidates(t *testing.T) {
	s, _ := fixture(t)
	target, _ := createdCollection(t, s, 1)
	other, _ := createdCollection(t, s, 2)
	in := input()
	in.CollectionID = &other.ID
	task, _ := created(t, s, 3, in)
	if err := s.RegisterPreviews(true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action, target, code string
		revision             int64
	}{
		{"move", target.ID, "", 1},
		{"remove", target.ID, "collection_conflict", 1},
		{"move", target.ID, "stale_revision", 99},
		{"move", "missing", "not_found", 1},
	} {
		options, _ := json.Marshal(map[string]string{"action": tc.action, "collection_id": tc.target})
		preview, err := s.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "tasks.bulk", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: tc.revision}, Options: options})
		if err != nil || len(preview.Items) != 1 || preview.Items[0].Code != tc.code || preview.Items[0].CanApply != (tc.code == "") || preview.Effects["collection_id"] != tc.target || preview.Effects["runs_retained"] != true {
			t.Fatal(preview, tc, err)
		}
	}
	current, err := s.Get(t.Context(), task.ID)
	if err != nil || current.Revision != 1 || current.CollectionID == nil || *current.CollectionID != other.ID {
		t.Fatal("preview changed task", current, err)
	}
}
