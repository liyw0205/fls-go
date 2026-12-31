package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

func previewTest(t *testing.T, s *Service, kind, id string, revision int64, options any) operations.Preview {
	t.Helper()
	data, _ := json.Marshal(options)
	in := operations.PreviewRequest{Kind: kind, Options: data}
	if id != "" {
		in.Targets = []string{id}
		in.Revisions = map[string]int64{id: revision}
	}
	p, err := s.ops.Preview(context.Background(), "admin", in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTaskPreviewMatchesAllActualDatabaseActions(t *testing.T) {
	for _, kind := range []string{"create", "update", "delete", "copy", "enabled", "pinned"} {
		t.Run(kind, func(t *testing.T) {
			s, db := fixture(t)
			if err := s.RegisterPreviews(false); err != nil {
				t.Fatal(err)
			}
			var task Task
			if kind != "create" {
				base := input()
				secret := map[string]*string{"TOKEN": envValue("synthetic-preview-private-value")}
				base.Env = &secret
				task, _ = created(t, s, 1, base)
			}
			in := input()
			private := map[string]*string{"TOKEN": envValue("synthetic-preview-private-value")}
			in.Env = &private
			var options any = in
			switch kind {
			case "delete":
				options = map[string]any{}
			case "copy":
				options = map[string]string{"name": "Preview copy"}
			case "enabled":
				options = map[string]bool{"enabled": false}
			case "pinned":
				options = map[string]bool{"pinned": true}
			}
			p := previewTest(t, s, "tasks."+kind, task.ID, task.Revision, options)
			data, _ := json.Marshal(p)
			if strings.Contains(string(data), *private["TOKEN"]) || len(p.Items) != 1 || !p.Items[0].CanApply {
				t.Fatal(string(data))
			}
			if (kind == "create" || kind == "update" || kind == "copy") && (!strings.Contains(string(data), `"command":"printf test"`) || !strings.Contains(string(data), `"keys":["TOKEN"]`)) {
				t.Fatal("preview omitted effective task details", string(data))
			}
			r := request(2)
			r.Confirmation = p.ConfirmationToken
			var receipt operations.Receipt
			var err error
			switch kind {
			case "create":
				receipt, err = s.Create(context.Background(), r, in)
			case "update":
				receipt, err = s.Update(context.Background(), r, task.ID, 1, in)
			case "delete":
				receipt, err = s.Delete(context.Background(), r, task.ID, 1)
			case "copy":
				receipt, err = s.Copy(context.Background(), r, task.ID, 1, "Preview copy")
			case "enabled":
				receipt, err = s.Flag(context.Background(), r, task.ID, 1, "enabled", false)
			case "pinned":
				receipt, err = s.Flag(context.Background(), r, task.ID, 1, "pinned", true)
			}
			if err != nil || receipt.State != "succeeded" || receipt.IntentHash != p.IntentHash {
				t.Fatal(receipt, err)
			}
			var consumed int
			if err = db.DB.QueryRow("SELECT count(*) FROM operation_confirmations WHERE operation_id=?", receipt.ID).Scan(&consumed); err != nil || consumed != 1 {
				t.Fatal(consumed, err)
			}
		})
	}
}

func TestTaskPreviewValidatesReferencesRevisionsAndInput(t *testing.T) {
	s, db := fixture(t)
	if err := s.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	task, _ := created(t, s, 1, input())
	for _, in := range []operations.PreviewRequest{
		{Kind: "tasks.create", Targets: []string{task.ID}, Options: json.RawMessage(`{"name":"Task","command":"true"}`)},
		{Kind: "tasks.create", Options: json.RawMessage(`{"name":"Task","command":"true","proxy_id":"missing"}`)},
		{Kind: "tasks.create", Options: json.RawMessage(`{"name":"Task","command":"true","unknown":true}`)},
		{Kind: "tasks.create", Options: json.RawMessage(`{"name":"Task","name":"Other","command":"true"}`)},
		{Kind: "tasks.delete", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 1}, Options: json.RawMessage(`{"unknown":true}`)},
		{Kind: "tasks.pinned", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 1}, Options: json.RawMessage(`{"pinned":null}`)},
		{Kind: "tasks.enabled", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 1}, Options: json.RawMessage(`{"enabled":true,"pinned":true}`)},
		{Kind: "tasks.copy", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 1, "other": 1}},
		{Kind: "tasks.delete", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 1}, Versions: map[string]string{"file": strings.Repeat("0", 64)}},
	} {
		if _, err := s.ops.Preview(context.Background(), "admin", in); !errors.Is(err, ErrInvalid) {
			t.Fatal(in, err)
		}
	}
	if _, err := s.ops.Preview(context.Background(), "admin", operations.PreviewRequest{Kind: "tasks.delete", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: 2}}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if _, err := s.ops.Preview(context.Background(), "admin", operations.PreviewRequest{Kind: "tasks.create", Options: json.RawMessage(`{"name":"Task","command":"true","cron":"bad cron"}`)}); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid cron preview accepted", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_confirmations").Scan(&count); err != nil || count != 0 {
		t.Fatal("invalid previews minted confirmations", count, err)
	}
	valid := previewTest(t, s, "tasks.create", "", 0, Input{Name: "Scheduled", Command: "true", Cron: "0 8 * * 0"})
	data, _ := json.Marshal(valid)
	if !strings.Contains(string(data), `"scheduler_apply":"scheduler_pending"`) || !strings.Contains(string(data), `"cron":"0 8 * * 0"`) {
		t.Fatal("scheduled preview did not report pending apply", string(data))
	}
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_confirmations").Scan(&count); err != nil || count != 1 {
		t.Fatal("valid preview confirmation missing", count, err)
	}
}

func TestTaskConfirmationRejectsChangedResourceAndRollsBackClaim(t *testing.T) {
	s, db := fixture(t)
	if err := s.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	task, _ := created(t, s, 1, input())
	p := previewTest(t, s, "tasks.delete", task.ID, 1, map[string]any{})
	if _, err := s.Flag(context.Background(), request(2), task.ID, 1, "pinned", true); err != nil {
		t.Fatal(err)
	}
	r := request(3)
	r.Confirmation = p.ConfirmationToken
	if _, err := s.Delete(context.Background(), r, task.ID, 1); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if _, err := s.ops.ByRequest(context.Background(), "admin", r.RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("stale action retained claim", err)
	}
	var count int
	db.DB.QueryRow("SELECT count(*) FROM operation_confirmations WHERE operation_id IS NOT NULL").Scan(&count)
	if count != 0 {
		t.Fatal("stale action consumed token")
	}
	if _, err := s.Get(context.Background(), task.ID); err != nil {
		t.Fatal(err)
	}
}

func TestTaskDeletePreviewRejectsActiveRunWithoutMintingToken(t *testing.T) {
	s, db := fixture(t)
	if err := s.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	task, _ := created(t, s, 1, input())
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,created_at) VALUES('run_preview_busy',?,'Snapshot','printf original','manual','running','2026-12-10T00:00:00Z')`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ops.Preview(context.Background(), "admin", operations.PreviewRequest{Kind: "tasks.delete", Targets: []string{task.ID}, Revisions: map[string]int64{task.ID: task.Revision}}); !errors.Is(err, ErrBusy) {
		t.Fatal("delete preview accepted an active run", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_confirmations").Scan(&count); err != nil || count != 0 {
		t.Fatal("busy task minted a confirmation", count, err)
	}
}

func TestTaskPreviewReferenceDisappearingDoesNotConsumeConfirmation(t *testing.T) {
	s, db := fixture(t)
	if err := s.RegisterPreviews(false); err != nil {
		t.Fatal(err)
	}
	add := func() {
		if _, err := db.DB.Exec("INSERT INTO collections(id,name,created_at,updated_at) VALUES('collection_ref','Reference','2026-12-10T00:00:00Z','2026-12-10T00:00:00Z')"); err != nil {
			t.Fatal(err)
		}
	}
	add()
	in := input()
	id := "collection_ref"
	in.CollectionID = &id
	p := previewTest(t, s, "tasks.create", "", 0, in)
	if _, err := db.DB.Exec("DELETE FROM collections WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	r := request(1)
	r.Confirmation = p.ConfirmationToken
	if _, err := s.Create(context.Background(), r, in); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	add()
	if _, err := s.Create(context.Background(), r, in); err != nil {
		t.Fatal("rollback consumed confirmation", err)
	}
}

func TestTaskBulkPreviewAndConfirmationUseRealBoundedExecutor(t *testing.T) {
	s, db := fixture(t)
	if err := s.RegisterPreviews(true); err != nil {
		t.Fatal(err)
	}
	task, _ := created(t, s, 1, input())
	executor, err := jobs.New(db, s.ops, jobs.Options{Workers: 1, Queue: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.Register("tasks.bulk", s.BulkHandler); err != nil {
		t.Fatal(err)
	}
	if err = executor.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = executor.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = executor.Stop(ctx)
		executor.Wait()
	})
	p, err := s.ops.Preview(context.Background(), "admin", operations.PreviewRequest{Kind: "tasks.bulk", Targets: []string{task.ID, task.ID, "missing"}, Revisions: map[string]int64{task.ID: 1, "missing": 1}, Options: json.RawMessage(`{"action":"pin"}`)})
	if err != nil || len(p.Items) != 2 || !p.Items[0].CanApply || p.Items[1].Code != "not_found" {
		t.Fatal(p, err)
	}
	intent, err := BulkIntent(Bulk{Action: "pin", Items: []BulkItem{{ID: task.ID, Revision: 1}, {ID: task.ID, Revision: 1}, {ID: "missing", Revision: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	r := request(2)
	r.Intent = intent
	r.Confirmation = p.ConfirmationToken
	first, err := executor.Submit(context.Background(), r)
	if err != nil || first.Operation.IntentHash != p.IntentHash {
		t.Fatal(first, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		job, err = executor.Get(context.Background(), "admin", first.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "partial" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.Status != "partial" {
		t.Fatal(job)
	}
	alias := r
	alias.RequestID = request(3).RequestID
	replay, err := executor.Submit(context.Background(), alias)
	if err != nil || replay.Job.ID != job.ID {
		t.Fatal(replay, err)
	}
	r.Key = request(4).Key
	r.RequestID = r.Key
	if _, err = executor.Submit(context.Background(), r); !errors.Is(err, operations.ErrConfirmation) {
		t.Fatal(err)
	}
	current, err := s.Get(context.Background(), task.ID)
	if err != nil || current.Revision != 2 || !current.Pinned {
		t.Fatal(current, err)
	}
}
