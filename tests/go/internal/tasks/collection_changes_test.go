package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"fls-go/internal/operations"
)

func createdCollection(t *testing.T, s *Service, n int) (Collection, operations.Receipt) {
	t.Helper()
	receipt, err := s.CreateCollection(t.Context(), request(n), CollectionInput{Name: "Synthetic collection", Remark: "remark"})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Collection Collection `json:"collection"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil || !strings.HasPrefix(result.Collection.ID, "collection_") {
		t.Fatal("missing collection receipt", receipt, err)
	}
	return result.Collection, receipt
}

func members(tasks ...Task) CollectionMembers {
	input := CollectionMembers{TaskIDs: []string{}, TaskRevisions: map[string]int64{}}
	for _, task := range tasks {
		input.TaskIDs = append(input.TaskIDs, task.ID)
		input.TaskRevisions[task.ID] = task.Revision
	}
	return input
}

func TestCollectionCRUDOriginalReceiptsAndStaleRevision(t *testing.T) {
	s, _ := fixture(t)
	collection, original := createdCollection(t, s, 1)
	if collection.Revision != 1 || collection.TaskCount != 0 {
		t.Fatal(collection)
	}
	input := CollectionInput{Name: strings.Repeat("合", 200), Remark: strings.Repeat("备", 2000)}
	receipt, err := s.UpdateCollection(t.Context(), request(2), collection.ID, 1, input)
	if err != nil || receipt.State != "succeeded" {
		t.Fatal(receipt, err)
	}
	current, err := s.GetCollection(t.Context(), collection.ID)
	if err != nil || current.Name != input.Name || current.Remark != input.Remark || current.Revision != 2 || !current.CreatedAt.Equal(collection.CreatedAt) {
		t.Fatal(current, err)
	}
	alias := request(1)
	alias.RequestID = request(3).RequestID
	replay, err := s.CreateCollection(t.Context(), alias, CollectionInput{Name: "Synthetic collection", Remark: "remark"})
	if err != nil || replay.ID != original.ID || !bytes.Equal(replay.Result, original.Result) {
		t.Fatal("collection replay changed historical result", replay, err)
	}
	if _, err := s.CreateCollection(t.Context(), request(1), CollectionInput{Name: "Different"}); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("changed create intent replayed", err)
	}
	if _, err := s.UpdateCollection(t.Context(), request(4), collection.ID, 1, CollectionInput{Name: "Stale"}); !errors.Is(err, ErrStale) {
		t.Fatal("stale collection update applied", err)
	}
	if _, err := s.DeleteCollection(t.Context(), request(5), collection.ID, 1); !errors.Is(err, ErrStale) {
		t.Fatal("stale collection delete applied", err)
	}
	deleted, err := s.DeleteCollection(t.Context(), request(5), collection.ID, 2)
	if err != nil || deleted.State != "succeeded" {
		t.Fatal(deleted, err)
	}
	if _, err := s.GetCollection(t.Context(), collection.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("collection deletion not visible", err)
	}
	replayed, err := s.DeleteCollection(t.Context(), request(5), collection.ID, 2)
	if err != nil || replayed.ID != deleted.ID || !bytes.Equal(replayed.Result, deleted.Result) {
		t.Fatal("deleted collection replay failed", replayed, err)
	}
	for _, bad := range []CollectionInput{{Name: ""}, {Name: strings.Repeat("x", 201)}, {Name: "bad\x00"}, {Name: string([]byte{0xff})}, {Name: "name", Remark: strings.Repeat("x", 2001)}} {
		if _, err := s.CreateCollection(t.Context(), request(10), bad); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid collection input accepted", err)
		}
	}
}

func TestCollectionMembersAreAtomicAndPreserveOtherOwnershipSecretsAndRuns(t *testing.T) {
	s, db := fixture(t)
	collection, _ := createdCollection(t, s, 1)
	other, _ := createdCollection(t, s, 2)
	in := input()
	secret := map[string]*string{"TOKEN": envValue("synthetic private environment")}
	in.Env = &secret
	a, _ := created(t, s, 3, in)
	b, _ := created(t, s, 4, input())
	foreignInput := input()
	foreignInput.CollectionID = &other.ID
	foreign, _ := created(t, s, 5, foreignInput)
	var cipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", a.ID).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	at := "2026-12-12T00:00:00Z"
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,slot_released,created_at) VALUES('unknown',?,'original','echo original','manual','unknown',0,?)`, a.ID, at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(6), collection.ID, 1, members(a, foreign), true); !errors.Is(err, ErrCollectionConflict) {
		t.Fatal("foreign member was moved implicitly", err)
	}
	current, err := s.Get(t.Context(), a.ID)
	if err != nil || current.CollectionID != nil || current.Revision != 1 {
		t.Fatal("failed membership partially applied", current, err)
	}
	receipt, err := s.ChangeCollectionMembers(t.Context(), request(6), collection.ID, 1, members(b, a), true)
	if err != nil || receipt.State != "succeeded" || bytes.Contains(receipt.Result, []byte(*secret["TOKEN"])) || bytes.Contains(receipt.Result, []byte(a.Command)) {
		t.Fatal("member transaction failed or leaked task content", receipt, err)
	}
	currentCollection, err := s.GetCollection(t.Context(), collection.ID)
	if err != nil || currentCollection.Revision != 3 || currentCollection.TaskCount != 2 {
		t.Fatal(currentCollection, err)
	}
	a, err = s.Get(t.Context(), a.ID)
	if err != nil || a.CollectionID == nil || *a.CollectionID != collection.ID || a.Revision != 2 {
		t.Fatal(a, err)
	}
	b, err = s.Get(t.Context(), b.ID)
	if err != nil || b.Revision != 2 {
		t.Fatal(b, err)
	}
	replayInput := members(a, b)
	replayInput.TaskRevisions[a.ID], replayInput.TaskRevisions[b.ID] = 1, 1
	replay, err := s.ChangeCollectionMembers(t.Context(), request(6), collection.ID, 1, replayInput, true)
	if err != nil || replay.ID != receipt.ID || !bytes.Equal(replay.Result, receipt.Result) {
		t.Fatal("member order or current state invalidated original replay", replay, err)
	}
	unchanged, err := s.ChangeCollectionMembers(t.Context(), request(7), collection.ID, 3, members(a, b), true)
	if err != nil || !bytes.Contains(unchanged.Result, []byte(`"applied":0`)) {
		t.Fatal(unchanged, err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(8), collection.ID, 3, members(foreign), false); !errors.Is(err, ErrCollectionConflict) {
		t.Fatal("remove erased foreign membership", err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(9), collection.ID, 3, members(a, b), false); err != nil {
		t.Fatal(err)
	}
	currentCollection, err = s.GetCollection(t.Context(), collection.ID)
	if err != nil || currentCollection.Revision != 5 || currentCollection.TaskCount != 0 {
		t.Fatal(currentCollection, err)
	}
	var currentCipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM task_env WHERE task_id=?", a.ID).Scan(&currentCipher); err != nil || !bytes.Equal(currentCipher, cipher) {
		t.Fatal("membership changed encrypted environment", err)
	}
	var status, command, runTask string
	var occupied, stopping bool
	if err := db.DB.QueryRow("SELECT task_id,status,command,slot_released,stop_requested FROM runs WHERE id='unknown'").Scan(&runTask, &status, &command, &occupied, &stopping); err != nil || runTask != a.ID || status != "unknown" || command != "echo original" || occupied || stopping {
		t.Fatal("membership changed unknown execution evidence", err)
	}
	foreignNow, err := s.Get(t.Context(), foreign.ID)
	if err != nil || foreignNow.CollectionID == nil || *foreignNow.CollectionID != other.ID || foreignNow.Revision != 1 {
		t.Fatal("foreign member changed", foreignNow, err)
	}
}

func TestCollectionMemberFailureRollsBackEverythingAndSameRequestCanRecover(t *testing.T) {
	s, db := fixture(t)
	collection, _ := createdCollection(t, s, 1)
	a, _ := created(t, s, 2, input())
	b, _ := created(t, s, 3, input())
	ids := []string{a.ID, b.ID}
	sort.Strings(ids)
	if _, err := db.DB.Exec(fmt.Sprintf(`CREATE TRIGGER synthetic_member_failure BEFORE UPDATE OF collection_id ON tasks WHEN NEW.id='%s' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`, ids[1])); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(4), collection.ID, 1, members(a, b), true); err == nil {
		t.Fatal("forced second-item failure was ignored")
	}
	for _, id := range ids {
		task, err := s.Get(t.Context(), id)
		if err != nil || task.CollectionID != nil || task.Revision != 1 {
			t.Fatal("partial membership survived rollback", task, err)
		}
	}
	current, err := s.GetCollection(t.Context(), collection.ID)
	if err != nil || current.Revision != 1 || current.TaskCount != 0 {
		t.Fatal("collection trigger survived transaction rollback", current, err)
	}
	if _, err := s.ops.ByRequest(t.Context(), "admin", request(4).RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("failed membership retained a success receipt", err)
	}
	if _, err := db.DB.Exec("DROP TRIGGER synthetic_member_failure"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(4), collection.ID, 1, members(a, b), true); err != nil {
		t.Fatal("same request did not recover after rollback", err)
	}
}

func TestConcurrentCollectionMemberChangesHaveOneWinnerWithoutLostMembers(t *testing.T) {
	s, _ := fixture(t)
	collection, _ := createdCollection(t, s, 1)
	tasks := make([]Task, 12)
	for i := range tasks {
		tasks[i], _ = created(t, s, i+2, input())
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(tasks))
	for i, task := range tasks {
		wg.Go(func() {
			_, err := s.ChangeCollectionMembers(t.Context(), request(100+i), collection.ID, 1, members(task), true)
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
	current, err := s.GetCollection(t.Context(), collection.ID)
	if err != nil || winners != 1 || current.Revision != 2 || current.TaskCount != 1 {
		t.Fatal("concurrent membership lost or overrode a winner", current, winners, err)
	}
}

func TestCollectionDeleteRetainsTasksAndExecutionAndRechecksAllWriters(t *testing.T) {
	s, db := fixture(t)
	collection, _ := createdCollection(t, s, 1)
	in := input()
	in.CollectionID = &collection.ID
	a, _ := created(t, s, 2, in)
	if _, err := s.DeleteCollection(t.Context(), request(3), collection.ID, 1); !errors.Is(err, ErrStale) {
		t.Fatal("task insertion did not invalidate collection revision", err)
	}
	current, err := s.GetCollection(t.Context(), collection.ID)
	if err != nil || current.Revision != 2 {
		t.Fatal(current, err)
	}
	at := "2026-12-12T00:00:00Z"
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,slot_released,created_at) VALUES('delaying',?,'Original','echo original','manual','delaying',0,?)`, a.ID, at); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.DeleteCollection(t.Context(), request(3), collection.ID, 2)
	if err != nil || !bytes.Contains(receipt.Result, []byte(`"detached":1`)) || !bytes.Contains(receipt.Result, []byte(`"tasks_retained":true`)) {
		t.Fatal(receipt, err)
	}
	after, err := s.Get(t.Context(), a.ID)
	if err != nil || after.CollectionID != nil || after.Revision != 2 || after.Command != a.Command || after.Enabled != a.Enabled || !after.UpdatedAt.After(a.UpdatedAt) {
		t.Fatal("collection deletion changed or lost task", after, err)
	}
	var taskID, status string
	var released bool
	if err := db.DB.QueryRow("SELECT task_id,status,slot_released FROM runs WHERE id='delaying'").Scan(&taskID, &status, &released); err != nil || taskID != a.ID || status != "delaying" || released {
		t.Fatal("collection deletion implicitly stopped or deleted execution", err)
	}
}

func TestCollectionPreviewBindsExactMemberIntentAndCurrentMembershipRevision(t *testing.T) {
	s, _ := fixture(t)
	if err := s.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	input := CollectionInput{Name: "Preview collection", Remark: "remark"}
	options, _ := json.Marshal(input)
	preview, err := s.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "collections.create", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	req := request(1)
	req.Confirmation = preview.ConfirmationToken
	receipt, err := s.CreateCollection(t.Context(), req, input)
	if err != nil || receipt.IntentHash != preview.IntentHash {
		t.Fatal("collection preview intent differed from mutation", receipt, err)
	}
	var result struct {
		Collection Collection `json:"collection"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil {
		t.Fatal(err)
	}
	collection := result.Collection
	a, _ := created(t, s, 2, inputTaskForCollectionPreview())
	memberInput := members(a)
	options, _ = json.Marshal(memberInput)
	preview, err = s.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "collections.members.add", Targets: []string{collection.ID}, Revisions: map[string]int64{collection.ID: 1}, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	effects, _ := json.Marshal(preview.Effects)
	if bytes.Contains(effects, []byte(a.Command)) || bytes.Contains(effects, []byte("synthetic-preview-secret")) {
		t.Fatal("collection preview exposed task content")
	}
	req = request(3)
	req.Confirmation = preview.ConfirmationToken
	memberReceipt, err := s.ChangeCollectionMembers(t.Context(), req, collection.ID, 1, memberInput, true)
	if err != nil || memberReceipt.IntentHash != preview.IntentHash {
		t.Fatal("member preview intent differed from mutation", memberReceipt, err)
	}
	deletion, err := s.ops.Preview(t.Context(), "admin", operations.PreviewRequest{Kind: "collections.delete", Targets: []string{collection.ID}, Revisions: map[string]int64{collection.ID: 2}})
	if err != nil {
		t.Fatal(err)
	}
	in := inputTaskForCollectionPreview()
	in.CollectionID = &collection.ID
	created(t, s, 4, in)
	req = request(5)
	req.Confirmation = deletion.ConfirmationToken
	if _, err := s.DeleteCollection(t.Context(), req, collection.ID, 2); !errors.Is(err, ErrStale) {
		t.Fatal("delete preview failed to detect another task writer", err)
	}
	current, err := s.GetCollection(t.Context(), collection.ID)
	if err != nil || current.TaskCount != 2 || current.Revision != 3 {
		t.Fatal("stale deletion changed ownership", current, err)
	}
}

func inputTaskForCollectionPreview() Input {
	values := map[string]*string{"TOKEN": envValue("synthetic-preview-secret")}
	return Input{Name: "Preview task", Command: "echo private-preview-command", Env: &values}
}

func TestCollectionMembersRejectMalformedAndMissingTargets(t *testing.T) {
	s, _ := fixture(t)
	collection, _ := createdCollection(t, s, 1)
	a, _ := created(t, s, 2, input())
	for _, bad := range []CollectionMembers{{}, {TaskIDs: []string{a.ID, a.ID}, TaskRevisions: map[string]int64{a.ID: 1}}, {TaskIDs: []string{a.ID}, TaskRevisions: map[string]int64{}}, {TaskIDs: []string{a.ID}, TaskRevisions: map[string]int64{a.ID: 0}}, {TaskIDs: []string{a.ID}, TaskRevisions: map[string]int64{a.ID: 1, "extra": 1}}, {TaskIDs: []string{"\x00"}, TaskRevisions: map[string]int64{"\x00": 1}}} {
		if _, err := s.ChangeCollectionMembers(t.Context(), request(3), collection.ID, 1, bad, true); !errors.Is(err, ErrInvalid) {
			t.Fatal("malformed member request accepted", err)
		}
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(3), collection.ID, 1, CollectionMembers{TaskIDs: []string{"missing"}, TaskRevisions: map[string]int64{"missing": 1}}, true); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("missing member invented", err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(3), "missing", 1, members(a), true); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("missing collection invented", err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(3), collection.ID, 0, members(a), true); !errors.Is(err, ErrInvalid) {
		t.Fatal("zero collection revision accepted", err)
	}
}
