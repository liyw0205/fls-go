package operations

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestArchivedOperationPreservesAliasesAndChargesNewMappings(t *testing.T) {
	s, db, _ := serviceTest(t)
	ctx := t.Context()
	now := time.Now().UTC()
	s.now = func() time.Time { return now.AddDate(0, 0, -40) }
	request := testRequest()
	original, err := s.Execute(ctx, request, func(context.Context, *sql.Tx) (Change, error) { return Change{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	s.now = time.Now
	if n, err := ArchiveExpired(ctx, db.DB, now.AddDate(0, 0, -30), now); err != nil || n != 1 {
		t.Fatal("eligible receipt not archived", n, err)
	}
	request.RequestID = strings.Repeat("a", 32)
	if replay := mustClaim(t, s, request); replay.Owner || replay.Receipt.ID != original.ID {
		t.Fatal("new alias re-executed archived operation", replay)
	}
	if found, err := s.ByRequest(ctx, request.Principal, request.RequestID); err != nil || found.RequestID != original.RequestID {
		t.Fatal("new alias lost the original identity", found, err)
	}
	if c, err := ReadCapacity(ctx, db.DB); err != nil || c.Archived != 1 || c.Operations != 0 || c.Requests != 1 {
		t.Fatal("new alias was not charged", c, err)
	}
	execTest(t, db.DB, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<4095)
INSERT INTO operation_requests SELECT 'admin',printf('%032x',x),?,0,? FROM n`, original.ID, now.Format(time.RFC3339Nano))
	if replay := mustClaim(t, s, request); replay.Owner || replay.Receipt.Version != original.Version {
		t.Fatal("full request quota interrupted alias replay", replay)
	}
	request.RequestID = strings.Repeat("b", 32)
	if _, err := s.Claim(ctx, request); !errors.Is(err, ErrCapacity) {
		t.Fatal("archived operation allowed unlimited aliases", err)
	}
	request.Key = strings.Repeat("c", 32)
	if _, err := s.Claim(ctx, request); !errors.Is(err, ErrCapacity) {
		t.Fatal("new operation admitted despite full request quota", err)
	}
}
