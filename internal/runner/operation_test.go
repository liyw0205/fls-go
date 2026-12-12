package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"fls-go/internal/operations"
)

func boundOperation(t *testing.T, s *Service, n int, source, kind, resource string) (string, operations.Receipt) {
	t.Helper()
	id, key := fmt.Sprintf("run_%032x", n), fmt.Sprintf("%032x", n)
	tx, err := s.database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	claim, err := s.ops.ClaimTx(context.Background(), tx, operations.Request{Principal: "admin", RequestID: key, Key: key, Intent: operations.Intent{Kind: kind, ResourceType: "run", ResourceID: resource, Options: json.RawMessage(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,created_at) VALUES(?,'Original','echo snapshot',?,'unknown',0,'2026-12-12T00:00:00Z')`, id, source); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_submissions VALUES(?,?,?)", "admin", claim.Receipt.ID, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id, claim.Receipt
}

func TestRunOriginalOperationPreservesReceiptAndReadOnlyEvidence(t *testing.T) {
	s, db := historyFixture(t)
	for n, source := range []string{"manual", "cron", "retry"} {
		kind := "tasks." + source
		if source == "manual" {
			kind = "tasks.run"
		}
		id, original := boundOperation(t, s, n+1, source, kind, fmt.Sprintf("run_%032x", n+1))
		for i := 0; i < 2; i++ {
			got, err := s.GetOperation(context.Background(), "admin", id)
			if err != nil || !reflect.DeepEqual(got, original) {
				t.Fatal("original receipt changed or was inferred from current unknown Run", got, original, err)
			}
		}
		if _, err := s.GetOperation(context.Background(), "other", id); !errors.Is(err, operations.ErrNotFound) {
			t.Fatal("original receipt crossed principals", err)
		}
	}
	for _, table := range []string{"runs", "run_submissions", "operations", "operation_requests"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 3 {
			t.Fatal("read created business evidence", table, count, err)
		}
	}
	var events int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_events").Scan(&events); err != nil || events != 6 {
		t.Fatal("read changed events", events, err)
	}
}

func TestRunOriginalOperationMissingInvalidAndCancellation(t *testing.T) {
	s, db := historyFixture(t)
	legacy := "run_00000000000000000000000000000001"
	missing := "run_00000000000000000000000000000002"
	if _, err := db.DB.Exec(`INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES(?,'Legacy','echo','manual','success','2026-12-12T00:00:00Z')`, legacy); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{legacy, missing} {
		if _, err := s.GetOperation(context.Background(), "admin", id); !errors.Is(err, operations.ErrNotFound) {
			t.Fatal("unbound receipt was guessed", id, err)
		}
	}
	for _, pair := range [][2]string{{"", missing}, {"admin", ""}, {"admin", "legacy"}, {"admin", "bad\n"}, {"admin", strings.Repeat("a", 201)}, {"admin", string([]byte{0xff})}} {
		if _, err := s.GetOperation(context.Background(), pair[0], pair[1]); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid identity accepted", pair, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.GetOperation(ctx, "admin", missing); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled read accepted", err)
	}
	if _, err := s.GetOperation(context.Background(), "admin", missing); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("read retained connection", err)
	}
}

func TestRunOriginalOperationDoesNotRewriteHistoricalResult(t *testing.T) {
	s, db := historyFixture(t)
	id, original := boundOperation(t, s, 1, "manual", "tasks.run", "run_00000000000000000000000000000001")
	run, err := s.Get(context.Background(), "admin", id)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"timeout_seconds", "delay_seconds", "stop_reason", "retry_of", "retry_run_id", "retry_interval_seconds", "scheduled_at", "scheduled_virtual_at"} {
		delete(fields, field)
	}
	if len(fields) != 17 {
		t.Fatal("historical fixture shape drift", len(fields))
	}
	result, err := json.Marshal(map[string]any{"run_id": id, "run": fields})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	original, err = s.ops.AdvanceTx(context.Background(), tx, "admin", original.ID, original.Version, operations.Change{State: "running", Phase: "execute", Result: result})
	if err != nil {
		t.Fatal(err)
	}
	original, err = s.ops.AdvanceTx(context.Background(), tx, "admin", original.ID, original.Version, operations.Change{State: "failed", Phase: "complete", Result: result})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetOperation(context.Background(), "admin", id)
	if err != nil || !reflect.DeepEqual(got, original) || string(got.Result) != string(result) {
		t.Fatal("historical operation was upgraded from current Run", got, err)
	}
}

func TestRunOriginalOperationRejectsCorruptBindingAndReceipt(t *testing.T) {
	for _, sample := range []struct{ source, kind, resource string }{
		{"manual", "tasks.stop", "run_00000000000000000000000000000001"},
		{"cron", "tasks.run", "run_00000000000000000000000000000001"},
		{"retry", "tasks.retry", "run_00000000000000000000000000000002"},
		{"manual", "tasks.run", ""},
	} {
		t.Run(sample.source+sample.kind+sample.resource, func(t *testing.T) {
			s, _ := historyFixture(t)
			id, _ := boundOperation(t, s, 1, sample.source, sample.kind, sample.resource)
			if _, err := s.GetOperation(context.Background(), "admin", id); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal("bad original binding accepted", err)
			}
		})
	}
	t.Run("missing original request", func(t *testing.T) {
		s, db := historyFixture(t)
		id, _ := boundOperation(t, s, 1, "manual", "tasks.run", "run_00000000000000000000000000000001")
		if _, err := db.DB.Exec("DROP TRIGGER operation_requests_no_delete"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.DB.Exec("DELETE FROM operation_requests"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetOperation(context.Background(), "admin", id); !errors.Is(err, operations.ErrCorrupt) {
			t.Fatal("corrupt receipt accepted", err)
		}
	})
	for _, sample := range []struct{ name, query string }{
		{"resource type", "UPDATE operations SET resource_type='task'"},
		{"invalid result", `UPDATE operations SET result_json='{"x":1,"x":2}'`},
		{"invalid time", "UPDATE operations SET updated_at='invalid'"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			s, db := historyFixture(t)
			id, _ := boundOperation(t, s, 1, "manual", "tasks.run", "run_00000000000000000000000000000001")
			if _, err := db.DB.Exec(sample.query); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetOperation(context.Background(), "admin", id); !errors.Is(err, operations.ErrCorrupt) {
				t.Fatal("corrupt receipt was accepted", err)
			}
		})
	}
}
