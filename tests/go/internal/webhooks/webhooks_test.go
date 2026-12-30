package webhooks

import (
	"context"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func fixture(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ops := operations.New(db)
	service := New(db)
	receipt, err := tasks.New(db, ops).Create(context.Background(), operations.Request{Principal: "admin", RequestID: "0123456789abcdef0123456789abcdef", Key: "0123456789abcdef0123456789abcdef"}, tasks.Input{Name: "Hooked", Command: "true"})
	if err != nil {
		t.Fatal(err)
	}
	var taskID string
	_ = receipt
	if err := db.DB.QueryRow("SELECT id FROM tasks ORDER BY created_at DESC LIMIT 1").Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	return db, service, taskID
}

func TestIssueResolveRotateRevokeAndCascade(t *testing.T) {
	db, service, taskID := fixture(t)
	if status, err := service.Status(context.Background(), taskID); err != nil || status.Configured {
		t.Fatal("fresh task configured", status, err)
	}
	token, err := service.Issue(context.Background(), taskID)
	if err != nil || !tokenShape.MatchString(token) {
		t.Fatal("issue", token, err)
	}
	resolved, err := service.Resolve(context.Background(), token)
	if err != nil || resolved != taskID {
		t.Fatal("resolve", resolved, err)
	}
	if err := service.MarkUsed(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	status, err := service.Status(context.Background(), taskID)
	if err != nil || !status.Configured || status.TriggerCount != 1 || status.LastUsedAt == "" {
		t.Fatal("status after use", status, err)
	}
	if _, err := service.Issue(context.Background(), "00000000000000000000000000000000"); err != ErrUnknown {
		t.Fatal("issue accepted an unknown task", err)
	}
	second, err := service.Issue(context.Background(), taskID)
	if err != nil || second == token {
		t.Fatal("rotate", second, err)
	}
	if _, err := service.Resolve(context.Background(), token); err != ErrUnknown {
		t.Fatal("old token still resolves")
	}
	// The task row owns the webhook; deleting the task cascades the token away.
	if _, err := db.DB.Exec("DELETE FROM tasks WHERE id=?", taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Resolve(context.Background(), second); err != ErrUnknown {
		t.Fatal("orphan webhook survived task deletion")
	}
	if ok, err := service.Revoke(context.Background(), taskID); err != nil || ok {
		t.Fatal("revoke after cascade", ok, err)
	}
}

func TestRateWindowBurstAndRecovery(t *testing.T) {
	_, service, taskID := fixture(t)
	token, err := service.Issue(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < rateLimitBurst; attempt++ {
		if _, err := service.Resolve(context.Background(), token); err != nil {
			t.Fatalf("attempt %d limited too early: %v", attempt, err)
		}
	}
	if _, err := service.Resolve(context.Background(), token); err != ErrLimited {
		t.Fatal("burst not limited", err)
	}
	// Time travel: rewind the window to prove recovery without waiting a minute.
	service.mu.Lock()
	for key := range service.windows {
		service.windows[key] = rateWindow{since: service.now().Add(-2 * rateLimitWindow), count: 1}
	}
	service.mu.Unlock()
	if _, err := service.Resolve(context.Background(), token); err != nil {
		t.Fatal("window did not recover", err)
	}
}
