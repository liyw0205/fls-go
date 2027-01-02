package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"fls-go/internal/operations"
)

func receiptRequest(n int) operations.Request {
	return operations.Request{Principal: "admin", Key: fmt.Sprintf("%032x", n), RequestID: fmt.Sprintf("%032x", 10000+n), Intent: operations.Intent{Kind: "settings.save", ResourceType: "settings"}}
}

func TestReceiptMaintenanceAtCapacity(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	s := operations.New(f.db)
	request := receiptRequest(1)
	var calls int
	action := func(context.Context, *sql.Tx) (operations.Change, error) {
		calls++
		return operations.Change{Result: []byte(`{"saved":true}`)}, nil
	}
	original, err := s.Execute(ctx, request, action)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`UPDATE operations SET updated_at=? WHERE id=?`, f.oldAt, original.ID); err != nil {
		t.Fatal(err)
	}
	// Fill both quotas with protected evidence. Only the first receipt can be archived.
	if _, err := f.db.DB.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<4095)
INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,version,created_at,updated_at)
SELECT printf('protected_%04x',x),'protected',printf('%032x',x),'test','task',?,'unknown',?,?,? FROM n`, original.IntentHash, original.Version, f.oldAt, f.oldAt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.DB.Exec(`INSERT INTO operation_requests SELECT principal,idempotency_key,id,1,created_at FROM operations WHERE principal='protected'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, receiptRequest(2)); !errors.Is(err, operations.ErrCapacity) {
		t.Fatal("new work admitted while full", err)
	}
	days := 30
	settings, err := f.svc.SaveRetention(ctx, 0, &days, 0)
	if err != nil || settings.Capacity.Operations != 4096 || settings.Capacity.Requests != 4096 || settings.Capacity.Archived != 0 {
		t.Fatal("maintenance unavailable while full", settings, err)
	}
	result, err := f.svc.RunNow(ctx)
	if err != nil || result.ReceiptsArchived != 1 {
		t.Fatal("expected one recovered slot", result, err)
	}
	if again, err := f.svc.RunNow(ctx); err != nil || again.ReceiptsArchived != 0 {
		t.Fatal("receipt counted twice", again, err)
	}
	if next, err := s.Claim(ctx, receiptRequest(2)); err != nil || !next.Owner {
		t.Fatal("reclaimed capacity unavailable", next, err)
	}
	if _, err := s.Claim(ctx, receiptRequest(3)); !errors.Is(err, operations.ErrCapacity) {
		t.Fatal("reclaimed more than one slot", err)
	}
	replay, err := s.Execute(ctx, request, action)
	if err != nil || calls != 1 || replay.Version != original.Version || string(replay.Result) != `{"saved":true}` || len(replay.Events) != 4 {
		t.Fatal("replayed effect or lost receipt", replay, calls, err)
	}
	if found, err := s.ByRequest(ctx, request.Principal, request.RequestID); err != nil || found.ID != original.ID {
		t.Fatal("lost request identity", found, err)
	}
	request.Intent.Kind = "settings.reset"
	if _, err := s.Execute(ctx, request, action); !errors.Is(err, operations.ErrConflict) || calls != 1 {
		t.Fatal("changed intent accepted", err)
	}
	for _, query := range []string{`DELETE FROM operation_events WHERE operation_id=?`, `DELETE FROM operation_requests WHERE operation_id=?`, `UPDATE operations SET archived_at=NULL WHERE id=?`} {
		if _, err := f.db.DB.Exec(query, original.ID); err == nil {
			t.Fatal("archive bypassed immutable evidence", query)
		}
	}
	assertFKClean(t, f.db)
}

func TestReceiptRetentionKeepsReferencedAndUncertainEvidence(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	s := operations.New(f.db)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	states := []string{"succeeded", "failed", "partial", "cancelled", "accepted", "running", "unknown", "recent", "alias", "confirmation", "run", "job", "job_submission", "script", "reconciled"}
	for i, name := range states {
		request := receiptRequest(i + 1)
		claim, err := s.Claim(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		op := claim.Receipt
		advance := func(state string) {
			t.Helper()
			op, err = s.Advance(ctx, request.Principal, op.ID, op.Version, operations.Change{State: state, Phase: "execute"})
			if err != nil {
				t.Fatal(err)
			}
		}
		if name != "accepted" {
			advance("running")
		}
		switch name {
		case "accepted", "running":
		case "failed", "partial", "cancelled", "unknown":
			advance(name)
		case "reconciled":
			advance("unknown")
			tx, err := f.db.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReconcileTx(ctx, tx, request.Principal, op.ID, op.Version, operations.Change{State: "succeeded", Phase: "reconcile"}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		default:
			advance("succeeded")
		}
		if name != "recent" {
			exec(`UPDATE operations SET updated_at=? WHERE id=?`, f.oldAt, op.ID)
		}
		switch name {
		case "alias":
			request.RequestID = strings.Repeat("a", 32)
			if replay, err := s.Claim(ctx, request); err != nil || replay.Owner {
				t.Fatal("alias", replay, err)
			}
		case "confirmation":
			exec(`INSERT INTO operation_confirmations VALUES(?,'admin',?,120,0,?)`, strings.Repeat("f", 32), op.IntentHash, op.ID)
		case "run":
			f.run(t, "kept_run", "success", 1, f.oldAt)
			exec(`INSERT INTO run_submissions VALUES('admin',?,'kept_run')`, op.ID)
		case "job":
			f.job(t, "kept_job", "succeeded", f.oldAt, false)
			exec(`UPDATE jobs SET operation_id=? WHERE id='kept_job'`, op.ID)
		case "job_submission":
			f.job(t, "submitted_job", "succeeded", f.oldAt, false)
			exec(`INSERT INTO job_submissions VALUES('admin',?,'submitted_job')`, op.ID)
		case "script":
			exec(`INSERT INTO script_creates(operation_id,principal,path,content_sha256,size,phase) VALUES(?,'admin','script',?,0,'reserved')`, op.ID, op.IntentHash)
		}
	}
	days := 7
	settings, err := f.svc.SaveRetention(ctx, 0, &days, 0)
	if err != nil {
		t.Fatal(err)
	}
	if updated, err := f.svc.Save(ctx, 0, settings.Revision); err != nil || updated.ReceiptDays != days {
		t.Fatal("old client reset receipt retention", updated, err)
	}
	if result, err := f.svc.RunNow(ctx); err != nil || result.ReceiptsArchived != 1 || result.JobsDeleted+result.RunsDeleted+result.LogsDeleted != 0 {
		t.Fatal("protected evidence was swept", result, err)
	}
	settings, err = f.svc.Get(ctx)
	if err != nil || settings.LastResult == nil || settings.LastResult.ReceiptsArchived != 1 || settings.Capacity.Archived != 1 || settings.Capacity.Operations != int64(len(states)-1) || settings.Capacity.Requests != int64(len(states)) {
		t.Fatal("wrong maintenance summary or usage", settings, err)
	}
	for i, name := range states {
		var archived bool
		if err := f.db.DB.QueryRow(`SELECT archived_at IS NOT NULL FROM operations WHERE idempotency_key=?`, receiptRequest(i+1).Key).Scan(&archived); err != nil || archived != (name == "succeeded") {
			t.Fatal("incorrect eligibility", name, archived, err)
		}
	}
	if alias, err := s.ByRequest(ctx, "admin", strings.Repeat("a", 32)); err != nil || alias.State != "succeeded" {
		t.Fatal("lost alias", alias, err)
	}
	assertFKClean(t, f.db)
}
