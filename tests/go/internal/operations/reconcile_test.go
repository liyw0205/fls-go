package operations

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestUnknownOnlyChangesThroughVersionedReconciliation(t *testing.T) {
	s, _, _ := serviceTest(t)
	claim := mustClaim(t, s, testRequest())
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	unknown, err := s.Get(context.Background(), "admin", claim.Receipt.ID)
	if err != nil || unknown.State != "unknown" {
		t.Fatal(unknown, err)
	}
	if _, err = s.Advance(context.Background(), "admin", unknown.ID, unknown.Version, Change{State: "succeeded", Phase: "reconcile"}); !errors.Is(err, ErrTransition) {
		t.Fatalf("ordinary advance resolved unknown: %v", err)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := s.ReconcileTx(context.Background(), tx, "admin", unknown.ID, unknown.Version, Change{State: "succeeded", Phase: "reconcile", Result: json.RawMessage(`{"verified":true}`)})
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if resolved.State != "succeeded" || resolved.Events[len(resolved.Events)-1].Phase != "reconcile" {
		t.Fatal(resolved)
	}
	if _, err = s.ReconcileTx(context.Background(), nil, "admin", resolved.ID, resolved.Version, Change{State: "failed", Phase: "reconcile"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("resolved operation accepted another reconcile: %v", err)
	}
}
