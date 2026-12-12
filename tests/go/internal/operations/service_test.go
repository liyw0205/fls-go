package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/store"
)

func serviceTest(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db), db, root
}

func testRequest() Request {
	return Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32), Intent: testIntent()}
}

func mustClaim(t *testing.T, s *Service, request Request) Claim {
	t.Helper()
	claim, err := s.Claim(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func execTest(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestClaimReplayAliasAndIsolation(t *testing.T) {
	s, db, _ := serviceTest(t)
	request := testRequest()
	first := mustClaim(t, s, request)
	if !first.Owner || first.Receipt.State != "accepted" || len(first.Receipt.Events) != 2 || first.Receipt.RequestID != request.RequestID || !validHex(first.Receipt.Version, 64) || !strings.HasPrefix(first.Receipt.ID, "op_") {
		t.Fatal(first)
	}
	request.Intent.Options = json.RawMessage(`{"amount":1.0,"enabled":true}`)
	for _, id := range []string{request.RequestID, strings.Repeat("3", 32)} {
		request.RequestID = id
		replayed := mustClaim(t, s, request)
		if replayed.Owner || replayed.Receipt.ID != first.Receipt.ID || replayed.Receipt.Version != first.Receipt.Version || len(replayed.Receipt.Events) != 2 {
			t.Fatal("same intent executed again", replayed)
		}
		found, err := s.ByRequest(context.Background(), "admin", id)
		if err != nil || found.ID != first.Receipt.ID || found.RequestID != first.Receipt.RequestID {
			t.Fatal("alias lost the original request", found, err)
		}
	}
	request.Intent.Revisions["panel"] = 2
	if _, err := s.Claim(context.Background(), request); !errors.Is(err, ErrConflict) {
		t.Fatal("changed intent reused key", err)
	}
	request = testRequest()
	request.Key = strings.Repeat("4", 32)
	if _, err := s.Claim(context.Background(), request); !errors.Is(err, ErrConflict) {
		t.Fatal("request identity rebound to a different key", err)
	}
	request = testRequest()
	request.Principal = "other"
	other := mustClaim(t, s, request)
	if !other.Owner || other.Receipt.ID == first.Receipt.ID {
		t.Fatal("principal was not isolated")
	}
	if _, err := s.Get(context.Background(), "other", first.Receipt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("other principal read receipt", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_requests").Scan(&count); err != nil || count != 3 {
		t.Fatal("unexpected request mapping", count, err)
	}
}

func TestTransactionalActionOneWinnerAndOriginalSnapshot(t *testing.T) {
	s, db, _ := serviceTest(t)
	var calls int
	action := func(ctx context.Context, tx *sql.Tx) (Change, error) {
		calls++
		if _, err := tx.ExecContext(ctx, "UPDATE settings SET revision=revision+1"); err != nil {
			return Change{}, err
		}
		return Change{Result: json.RawMessage(`{"revision":2,"applied":true}`)}, nil
	}
	var wg sync.WaitGroup
	results := make(chan Receipt, 12)
	errorsCh := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receipt, err := s.Execute(context.Background(), testRequest(), action)
			results <- receipt
			errorsCh <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	var id string
	for receipt := range results {
		if id == "" {
			id = receipt.ID
		}
		if receipt.ID != id || receipt.State != "succeeded" || len(receipt.Events) != 4 {
			t.Fatal("concurrent action produced different receipts", receipt)
		}
	}
	var revision int
	if err := db.DB.QueryRow("SELECT revision FROM settings").Scan(&revision); err != nil || revision != 2 || calls != 1 {
		t.Fatal("action did not have one winner", revision, calls, err)
	}
	execTest(t, db.DB, "UPDATE settings SET revision=99")
	receipt, err := s.Execute(context.Background(), testRequest(), action)
	if err != nil || string(receipt.Result) != `{"revision":2,"applied":true}` || calls != 1 {
		t.Fatal("current state replaced original result", receipt, calls, err)
	}
}

func TestActionErrorAndCancellationRollBackAllEvidence(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelled), func(t *testing.T) {
			s, db, _ := serviceTest(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := s.Execute(ctx, testRequest(), func(ctx context.Context, tx *sql.Tx) (Change, error) {
				if _, err := tx.ExecContext(ctx, "UPDATE settings SET revision=50"); err != nil {
					return Change{}, err
				}
				if cancelled {
					cancel()
					return Change{Result: json.RawMessage(`{}`)}, nil
				}
				return Change{}, errors.New("synthetic transaction failure")
			})
			if err == nil {
				t.Fatal("failed callback committed")
			}
			var revision int
			if err := db.DB.QueryRow("SELECT revision FROM settings").Scan(&revision); err != nil || revision != 1 {
				t.Fatal("partial mutation committed", revision, err)
			}
			for _, table := range []string{"operations", "operation_requests", "operation_events"} {
				var count int
				if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
					t.Fatal("partial evidence survived", table, count, err)
				}
			}
			if !mustClaim(t, s, testRequest()).Owner {
				t.Fatal("rolled back identity cannot be used")
			}
		})
	}
}

func TestAdvanceVersionSingleWinnerAndTerminalImmutability(t *testing.T) {
	s, _, _ := serviceTest(t)
	receipt := mustClaim(t, s, testRequest()).Receipt
	if _, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: "succeeded", Phase: "skip"}); !errors.Is(err, ErrTransition) {
		t.Fatal("skipped execution evidence", err)
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: "running", Phase: "execute"})
			results <- err
		}()
	}
	winners, stale := 0, 0
	for i := 0; i < 2; i++ {
		if err := <-results; err == nil {
			winners++
		} else if errors.Is(err, ErrStale) {
			stale++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || stale != 1 {
		t.Fatal("version transition was not atomic", winners, stale)
	}
	running, err := s.Get(context.Background(), "admin", receipt.ID)
	if err != nil || running.Version == receipt.Version || len(running.Events) != 3 {
		t.Fatal(running, err)
	}
	finished, err := s.Advance(context.Background(), "admin", running.ID, running.Version, Change{State: "partial", Phase: "complete", Code: "partial_apply", Message: "One step remains", Result: json.RawMessage(`{"saved":true,"applied":false}`)})
	if err != nil || len(finished.Events) != 4 || finished.Version == running.Version {
		t.Fatal(finished, err)
	}
	if _, err := s.Advance(context.Background(), "admin", finished.ID, finished.Version, Change{State: "running", Phase: "repeat"}); !errors.Is(err, ErrTransition) {
		t.Fatal("terminal receipt executed again", err)
	}
}

func TestRecoveryKeepsUnknownWithoutAutomaticExecution(t *testing.T) {
	s, db, root := serviceTest(t)
	request := testRequest()
	accepted := mustClaim(t, s, request).Receipt
	request.RequestID, request.Key = strings.Repeat("3", 32), strings.Repeat("4", 32)
	running := mustClaim(t, s, request).Receipt
	if _, err := s.Advance(context.Background(), "admin", running.ID, running.Version, Change{State: "running", Phase: "execute", Result: json.RawMessage(`{"saved":true}`)}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = New(db)
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, old := range []Receipt{accepted, running} {
		receipt, err := s.Get(context.Background(), "admin", old.ID)
		if err != nil || receipt.State != "unknown" || receipt.Code != "restart_unknown" {
			t.Fatal("interrupted receipt was not unknown", receipt, err)
		}
		version, events := receipt.Version, len(receipt.Events)
		if err := s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		receipt, _ = s.Get(context.Background(), "admin", old.ID)
		if receipt.Version != version || len(receipt.Events) != events {
			t.Fatal("restart modified existing unknown evidence")
		}
	}
	calls := 0
	replayed, err := s.Execute(context.Background(), testRequest(), func(context.Context, *sql.Tx) (Change, error) {
		calls++
		return Change{}, nil
	})
	if err != nil || calls != 0 || replayed.State != "unknown" {
		t.Fatal("unknown was automatically re-executed", replayed, calls, err)
	}
	if _, err := s.Advance(context.Background(), "admin", replayed.ID, replayed.Version, Change{State: "succeeded", Phase: "guess"}); !errors.Is(err, ErrTransition) {
		t.Fatal("unknown became success without reconciliation", err)
	}
}

func TestEvidenceCapacityRejectsWithoutEviction(t *testing.T) {
	for _, aliases := range []bool{false, true} {
		t.Run(fmt.Sprint(aliases), func(t *testing.T) {
			s, db, _ := serviceTest(t)
			original := mustClaim(t, s, testRequest()).Receipt
			if aliases {
				execTest(t, db.DB, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<4095)
INSERT INTO operation_requests(principal,request_id,operation_id,original,created_at)
SELECT 'admin',printf('%032x',x),?,0,? FROM n`, original.ID, time.Now().UTC().Format(time.RFC3339Nano))
			} else {
				execTest(t, db.DB, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<4095)
INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,intent_hash,state,version,created_at,updated_at)
SELECT printf('protected_%04x',x),'protected',printf('%032x',x),'test','task',?,'unknown',?,?,? FROM n`, original.IntentHash, original.Version, original.CreatedAt.Format(time.RFC3339Nano), original.UpdatedAt.Format(time.RFC3339Nano))
			}
			if mustClaim(t, s, testRequest()).Owner {
				t.Fatal("full capacity prevented existing receipt replay")
			}
			request := testRequest()
			request.RequestID, request.Key = strings.Repeat("a", 32), strings.Repeat("b", 32)
			if _, err := s.Claim(context.Background(), request); !errors.Is(err, ErrCapacity) {
				t.Fatal("new effect admitted at evidence capacity", err)
			}
			found, err := s.ByRequest(context.Background(), "admin", original.RequestID)
			if err != nil || found.Version != original.Version || found.State != "accepted" {
				t.Fatal("protected evidence was evicted", found, err)
			}
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || aliases && count != 1 || !aliases && count != MaxOperations {
				t.Fatal("capacity refusal left partial receipt", count, err)
			}
		})
	}
}

func TestReadOnlyFailureInvalidResultsAndImmutableRequestMapping(t *testing.T) {
	s, db, _ := serviceTest(t)
	receipt := mustClaim(t, s, testRequest()).Receipt
	execTest(t, db.DB, "PRAGMA query_only=ON")
	request := testRequest()
	request.RequestID, request.Key = strings.Repeat("c", 32), strings.Repeat("d", 32)
	if _, err := s.Claim(context.Background(), request); err == nil {
		t.Fatal("read-only claim succeeded")
	}
	if _, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, Change{State: "running", Phase: "execute"}); err == nil {
		t.Fatal("read-only state change succeeded")
	}
	found, err := s.Get(context.Background(), "admin", receipt.ID)
	if err != nil || found.Version != receipt.Version || len(found.Events) != 2 {
		t.Fatal("write failure changed evidence", found, err)
	}
	execTest(t, db.DB, "PRAGMA query_only=OFF")
	for _, change := range []Change{{State: "running", Phase: "execute", Result: json.RawMessage(`[]`)}, {State: "running", Phase: "bad phase"}, {State: "running", Phase: "execute", Message: strings.Repeat("x", 2049)}} {
		if _, err := s.Advance(context.Background(), "admin", receipt.ID, receipt.Version, change); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid result or event admitted", err)
		}
	}
	for _, query := range []string{"DELETE FROM operation_requests", "UPDATE operation_requests SET request_id='" + strings.Repeat("e", 32) + "'", "DELETE FROM operations"} {
		if _, err := db.DB.Exec(query); err == nil {
			t.Fatal("request evidence was deleted or rebound", query)
		}
	}
}
