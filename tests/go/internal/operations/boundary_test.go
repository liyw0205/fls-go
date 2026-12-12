package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestResourceBindingAndEveryTerminalState(t *testing.T) {
	for _, state := range []string{"succeeded", "failed", "partial", "cancelled", "rejected"} {
		t.Run(state, func(t *testing.T) {
			s, _, _ := serviceTest(t)
			request := testRequest()
			request.Intent.ResourceID = ""
			receipt := mustClaim(t, s, request).Receipt
			id := "new_resource"
			if state != "rejected" && state != "cancelled" {
				var err error
				receipt, err = s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: "running", Phase: "execute", ResourceID: &id})
				if err != nil || receipt.ResourceID == nil || *receipt.ResourceID != id {
					t.Fatal("first resource binding failed", err)
				}
				other := "different_resource"
				if _, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: state, Phase: "complete", ResourceID: &other}); !errors.Is(err, ErrInvalid) {
					t.Fatal("resource identity rebound", err)
				}
			}
			finished, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: state, Phase: "complete", ResourceID: &id})
			if err != nil || finished.State != state || finished.ResourceID == nil || *finished.ResourceID != id {
				t.Fatal("terminal state failed", finished, err)
			}
			if _, err := s.Advance(context.Background(), "admin", finished.ID, finished.Version, Change{State: "running", Phase: "repeat"}); !errors.Is(err, ErrTransition) {
				t.Fatal("terminal state reran", err)
			}
		})
	}
}

func TestEventBudgetReservesRecoveryEvidence(t *testing.T) {
	s, db, _ := serviceTest(t)
	receipt := mustClaim(t, s, testRequest()).Receipt
	execTest(t, db.DB, `WITH RECURSIVE n(x) AS (VALUES(3) UNION ALL SELECT x+1 FROM n WHERE x<127)
INSERT INTO operation_events SELECT ?,x,'progress','accepted','{}',? FROM n ORDER BY x`, receipt.ID, receipt.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
	if _, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: "running", Phase: "execute"}); !errors.Is(err, ErrCapacity) {
		t.Fatal("ordinary transition consumed recovery slot", err)
	}
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	unknown, err := s.Get(context.Background(), "admin", receipt.ID)
	if err != nil || unknown.State != "unknown" || len(unknown.Events) != MaxEvents || unknown.Events[MaxEvents-1].Phase != "recovery" {
		t.Fatal("recovery evidence was not reserved", unknown, err)
	}
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal("unknown recovery was not idempotent", err)
	}
}

func TestCorruptEvidenceIsBoundedAndRequiresMaintenance(t *testing.T) {
	for _, kind := range []string{"large_result", "duplicate_result", "large_event", "bad_event", "wrong_state", "bad_time", "no_events", "too_many_events"} {
		t.Run(kind, func(t *testing.T) {
			s, db, _ := serviceTest(t)
			receipt := mustClaim(t, s, testRequest()).Receipt
			switch kind {
			case "large_result":
				execTest(t, db.DB, "UPDATE operations SET result_json=?", `{"x":"`+strings.Repeat("a", MaxJSON)+`"}`)
			case "duplicate_result":
				execTest(t, db.DB, "UPDATE operations SET result_json=?", `{"x":1,"x":2}`)
			case "large_event", "bad_event":
				diagnostic := `{"message":"` + strings.Repeat("a", 13*1024) + `"}`
				if kind == "bad_event" {
					diagnostic = `{"message":"bad\nmessage"}`
				}
				execTest(t, db.DB, "INSERT INTO operation_events VALUES(?,3,'progress','accepted',?,?)", receipt.ID, diagnostic, receipt.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
			case "wrong_state":
				execTest(t, db.DB, "UPDATE operations SET state='running'")
			case "bad_time":
				execTest(t, db.DB, "UPDATE operations SET updated_at='not-a-time'")
			case "no_events":
				execTest(t, db.DB, "DROP TRIGGER operation_events_no_delete")
				execTest(t, db.DB, "DELETE FROM operation_events")
			case "too_many_events":
				execTest(t, db.DB, `WITH RECURSIVE n(x) AS (VALUES(3) UNION ALL SELECT x+1 FROM n WHERE x<129)
INSERT INTO operation_events SELECT ?,x,'progress','accepted','{}',? FROM n ORDER BY x`, receipt.ID, receipt.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
			}
			want := ErrCorrupt
			if kind == "too_many_events" {
				want = ErrCapacity
			}
			if _, err := s.Get(context.Background(), "admin", receipt.ID); !errors.Is(err, want) {
				t.Fatal("bad evidence not classified", kind, err)
			}
		})
	}
}

func TestPreparedRecoveryAndFailureRollBackAllTransitions(t *testing.T) {
	s, db, _ := serviceTest(t)
	first := mustClaim(t, s, testRequest()).Receipt
	request := testRequest()
	request.RequestID, request.Key = strings.Repeat("c", 32), strings.Repeat("d", 32)
	second := mustClaim(t, s, request).Receipt
	if first.ID > second.ID {
		first, second = second, first
	}
	execTest(t, db.DB, "UPDATE operations SET state='prepared',result_json=? WHERE id=?", string(json.RawMessage(`{"pending":true}`)), first.ID)
	execTest(t, db.DB, "INSERT INTO operation_events VALUES(?,3,'prepare','prepared','{}',?)", first.ID, first.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
	execTest(t, db.DB, "CREATE TRIGGER synthetic_recovery_failure BEFORE INSERT ON operation_events WHEN NEW.operation_id='"+second.ID+"' AND NEW.phase='recovery' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END")
	if err := s.Recover(context.Background()); err == nil {
		t.Fatal("failed recovery committed")
	}
	for _, old := range []Receipt{first, second} {
		found, err := s.Get(context.Background(), "admin", old.ID)
		if err != nil || found.Version != old.Version || found.State == "unknown" {
			t.Fatal("partial recovery committed", found, err)
		}
	}
	execTest(t, db.DB, "DROP TRIGGER synthetic_recovery_failure")
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	prepared, err := s.Get(context.Background(), "admin", first.ID)
	if err != nil || prepared.State != "unknown" || string(prepared.Result) != `{"pending":true}` || len(prepared.Events) != 4 {
		t.Fatal("prepared snapshot not preserved", prepared, err)
	}
}
