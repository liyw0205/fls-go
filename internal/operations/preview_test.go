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

func testPreview(t *testing.T, s *Service) Preview {
	t.Helper()
	if err := s.RegisterPreview(testIntent().Kind, func(context.Context, *sql.Tx, PreviewRequest) (PreviewDetails, error) {
		return PreviewDetails{Intent: testIntent(), Items: []PreviewItem{{ID: "panel", Revision: 1, CanApply: true}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := s.Preview(context.Background(), "admin", PreviewRequest{Kind: testIntent().Kind})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func confirmationAction(ctx context.Context, tx *sql.Tx) (Change, error) {
	_, err := tx.ExecContext(ctx, "UPDATE settings SET revision=revision+1 WHERE singleton=1")
	return Change{Result: json.RawMessage(`{"applied":true}`)}, err
}

func TestConfirmationSingleConsumptionReplayAndProtectedEvidence(t *testing.T) {
	s, db, _ := serviceTest(t)
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	p := testPreview(t, s)
	if p.ExpiresAt.Sub(now) != 2*time.Minute || p.IntentHash == "" || p.ConfirmationToken == "" {
		t.Fatal(p)
	}
	r := testRequest()
	r.Confirmation = p.ConfirmationToken
	first, err := s.Execute(context.Background(), r, confirmationAction)
	if err != nil || first.IntentHash != p.IntentHash || first.State != "succeeded" {
		t.Fatal(first, err)
	}
	now = now.Add(3 * time.Minute)
	r.RequestID = strings.Repeat("3", 32)
	replay, err := s.Execute(context.Background(), r, confirmationAction)
	if err != nil || replay.ID != first.ID || replay.Version != first.Version {
		t.Fatal(replay, err)
	}
	r.RequestID = strings.Repeat("4", 32)
	r.Key = r.RequestID
	if _, err = s.Execute(context.Background(), r, confirmationAction); !errors.Is(err, ErrConfirmation) {
		t.Fatal(err)
	}
	var revision, operations, requests int
	db.DB.QueryRow("SELECT revision FROM settings").Scan(&revision)
	db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&operations)
	db.DB.QueryRow("SELECT count(*) FROM operation_requests").Scan(&requests)
	if revision != 2 || operations != 1 || requests != 2 {
		t.Fatal(revision, operations, requests)
	}
	for _, query := range []string{"UPDATE operation_confirmations SET operation_id=NULL", "UPDATE operation_confirmations SET intent_hash=printf('%064d',0)", "DELETE FROM operation_confirmations"} {
		if _, err = db.DB.Exec(query); err == nil {
			t.Fatal("consumed evidence changed", query)
		}
	}
}

func TestConfirmationRejectsExpiryTamperingSubjectIntentAndInstance(t *testing.T) {
	for _, mode := range []string{"expiry", "tamper", "subject", "intent", "instance", "missing", "oversized"} {
		t.Run(mode, func(t *testing.T) {
			s, db, _ := serviceTest(t)
			now := time.Now().UTC()
			s.now = func() time.Time { return now }
			p := testPreview(t, s)
			r := testRequest()
			r.Confirmation = p.ConfirmationToken
			switch mode {
			case "expiry":
				now = p.ExpiresAt
			case "tamper":
				parts := strings.Split(r.Confirmation, ".")
				parts[1] = "00" + parts[1][2:]
				r.Confirmation = strings.Join(parts, ".")
			case "subject":
				r.Principal = "other"
			case "intent":
				r.Intent.Options = json.RawMessage(`{"enabled":false}`)
			case "instance":
				other, _, _ := serviceTest(t)
				s.database = other.database
			case "missing":
				execTest(t, db.DB, "DELETE FROM operation_confirmations")
			case "oversized":
				r.Confirmation = strings.Repeat("0", 513)
			}
			if _, err := s.Execute(context.Background(), r, confirmationAction); !errors.Is(err, ErrConfirmation) {
				t.Fatal(mode, err)
			}
			var count, revision int
			db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count)
			db.DB.QueryRow("SELECT revision FROM settings").Scan(&revision)
			if count != 0 || revision != 1 {
				t.Fatal("invalid confirmation mutated state", count, revision)
			}
		})
	}
}

func TestConfirmationActionFailureRollsBackConsumption(t *testing.T) {
	s, db, _ := serviceTest(t)
	p := testPreview(t, s)
	r := testRequest()
	r.Confirmation = p.ConfirmationToken
	execTest(t, db.DB, "CREATE TRIGGER reject_confirmation_action BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT,'synthetic action failure'); END")
	if _, err := s.Execute(context.Background(), r, confirmationAction); err == nil {
		t.Fatal("action did not fail")
	}
	var count int
	db.DB.QueryRow("SELECT count(*) FROM operation_confirmations WHERE operation_id IS NOT NULL").Scan(&count)
	if count != 0 {
		t.Fatal("failed action consumed confirmation")
	}
	execTest(t, db.DB, "DROP TRIGGER reject_confirmation_action")
	if _, err := s.Execute(context.Background(), r, confirmationAction); err != nil {
		t.Fatal("same confirmation could not retry rolled-back action", err)
	}
}

func TestConcurrentConfirmationHasOneOwner(t *testing.T) {
	s, db, _ := serviceTest(t)
	p := testPreview(t, s)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := testRequest()
			r.Key = fmt.Sprintf("%032x", 100+i)
			r.RequestID = r.Key
			r.Confirmation = p.ConfirmationToken
			_, err := s.Execute(context.Background(), r, confirmationAction)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	winners := 0
	for err := range errs {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrConfirmation) {
			t.Fatal(err)
		}
	}
	var revision int
	db.DB.QueryRow("SELECT revision FROM settings").Scan(&revision)
	if winners != 1 || revision != 2 {
		t.Fatal(winners, revision)
	}
}

func TestConfirmationSurvivesRestartAndCannotAttachToEarlierOperation(t *testing.T) {
	s, db, root := serviceTest(t)
	p := testPreview(t, s)
	r := testRequest()
	first, err := s.Execute(context.Background(), r, confirmationAction)
	if err != nil {
		t.Fatal(err)
	}
	r.Confirmation = p.ConfirmationToken
	if _, err = s.Execute(context.Background(), r, confirmationAction); !errors.Is(err, ErrConfirmation) {
		t.Fatal("unused token attached to old operation", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	restarted := New(current)
	r.Key = strings.Repeat("5", 32)
	r.RequestID = r.Key
	second, err := restarted.Execute(context.Background(), r, confirmationAction)
	if err != nil || first.ID == second.ID {
		t.Fatal(second, err)
	}
}

func TestConfirmationCapacityAndUnconsumedExpiryCleanup(t *testing.T) {
	s, db, _ := serviceTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	s.now = func() time.Time { return now }
	p := testPreview(t, s)
	r := testRequest()
	r.Confirmation = p.ConfirmationToken
	if _, err := s.Execute(context.Background(), r, confirmationAction); err != nil {
		t.Fatal(err)
	}
	execTest(t, db.DB, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO operation_confirmations(id,principal,intent_hash,expires_at,created_at) SELECT printf('ffffffffffffffffffffffff%08x',x),'admin',?,?,? FROM n`, MaxConfirmations-1, p.IntentHash, now.Unix()+120, now.Unix())
	if _, err := s.Preview(context.Background(), "admin", PreviewRequest{Kind: testIntent().Kind}); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	now = now.Add(121 * time.Second)
	if _, err := s.Preview(context.Background(), "admin", PreviewRequest{Kind: testIntent().Kind}); err != nil {
		t.Fatal(err)
	}
	var count int
	db.DB.QueryRow("SELECT count(*) FROM operation_confirmations").Scan(&count)
	if count != 2 {
		t.Fatal(count)
	}
}

func TestPreviewPersistenceFailureReturnsNoConfirmation(t *testing.T) {
	s, db, _ := serviceTest(t)
	if err := s.RegisterPreview(testIntent().Kind, func(context.Context, *sql.Tx, PreviewRequest) (PreviewDetails, error) {
		return PreviewDetails{Intent: testIntent()}, nil
	}); err != nil {
		t.Fatal(err)
	}
	execTest(t, db.DB, "CREATE TRIGGER reject_confirmation_insert BEFORE INSERT ON operation_confirmations BEGIN SELECT RAISE(ABORT,'synthetic confirmation storage failure'); END")
	if preview, err := s.Preview(context.Background(), "admin", PreviewRequest{Kind: testIntent().Kind}); err == nil || preview.ConfirmationToken != "" {
		t.Fatal("failed persistence returned a usable token", preview, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_confirmations").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestPreviewRegistryRejectsUnavailableAndInvalidDeclarations(t *testing.T) {
	s, _, _ := serviceTest(t)
	if _, err := s.Preview(context.Background(), "admin", PreviewRequest{Kind: "system.restart"}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if err := s.RegisterPreview("invalid name", func(context.Context, *sql.Tx, PreviewRequest) (PreviewDetails, error) { return PreviewDetails{}, nil }); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := s.RegisterPreview("test.wrong", func(context.Context, *sql.Tx, PreviewRequest) (PreviewDetails, error) {
		return PreviewDetails{Intent: testIntent()}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Preview(context.Background(), "admin", PreviewRequest{Kind: "test.wrong"}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Preview(context.Background(), "", PreviewRequest{Kind: "test.wrong"}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
