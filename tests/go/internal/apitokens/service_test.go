package apitokens

import (
	"context"
	"strings"
	"testing"

	"fls-go/internal/store"
)

func openTest(t *testing.T) *Service {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db)
}

func TestCreateListResolveRevoke(t *testing.T) {
	service := openTest(t)
	issued, err := service.Create(context.Background(), "deploy script", "write")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(issued.ID, "tok_") || len(issued.ID) != 36 || len(issued.TokenValue) != 64 {
		t.Fatalf("unexpected token identity: %+v", issued)
	}
	if issued.TokenValue != strings.ToLower(issued.TokenValue) {
		t.Fatal("token must be lowercase hex")
	}
	// The digest is all that is stored; the plaintext never round-trips.
	var hash string
	if err := service.database.DB.QueryRow("SELECT token_hash FROM api_tokens WHERE id=?", issued.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash != digest(issued.TokenValue) || strings.Contains(hash, issued.TokenValue) {
		t.Fatal("storage must hold only the digest")
	}
	list, err := service.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	if list[0].Scope != "write" || list[0].Name != "deploy script" || list[0].LastUsedAt != "" || list[0].UseCount != 0 {
		t.Fatalf("unexpected record: %+v", list[0])
	}
	token, err := service.Resolve(context.Background(), issued.TokenValue)
	if err != nil || token.ID != issued.ID || token.Scope != "write" {
		t.Fatalf("resolve: %+v %v", token, err)
	}
	list, _ = service.List(context.Background())
	if list[0].UseCount != 1 || list[0].LastUsedAt == "" {
		t.Fatalf("usage not recorded: %+v", list[0])
	}
	if err := service.Revoke(context.Background(), issued.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Resolve(context.Background(), issued.TokenValue); err != ErrDisabled {
		t.Fatalf("revoked token still resolves: %v", err)
	}
	if err := service.Revoke(context.Background(), issued.ID); err != ErrNotFound {
		t.Fatalf("second revoke: %v", err)
	}
}

func TestRejectMalformedAndUnknownTokens(t *testing.T) {
	service := openTest(t)
	for _, value := range []string{"", "abc", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("g", 64), strings.Repeat("A", 64), strings.Repeat("a", 64)} {
		if _, err := service.Resolve(context.Background(), value); err != ErrDisabled {
			t.Fatalf("accepted %q: %v", value, err)
		}
	}
	if err := service.Revoke(context.Background(), "tok_invalid"); err != ErrInvalid {
		t.Fatalf("invalid id: %v", err)
	}
	if err := service.Revoke(context.Background(), "tok_"+strings.Repeat("0", 32)); err != ErrNotFound {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestValidateNamesScopesAndCapacity(t *testing.T) {
	service := openTest(t)
	for _, row := range []struct{ name, scope string }{
		{"", "read"}, {"   ", "read"}, {strings.Repeat("长", 65), "read"}, {"bad\u0000name", "read"}, {"nl\nname", "read"},
		{"ok", ""}, {"ok", "admin"}, {"ok", "READ"},
	} {
		if _, err := service.Create(context.Background(), row.name, row.scope); err != ErrInvalid {
			t.Fatalf("accepted name=%q scope=%q: %v", row.name, row.scope, err)
		}
	}
	if issued, err := service.Create(context.Background(), "  典型 名字  ", "read"); err != nil || issued.Name != "典型 名字" {
		t.Fatalf("trim or unicode name: %+v %v", issued, err)
	}
	for index := 1; index < MaxTokens; index++ {
		if _, err := service.Create(context.Background(), "bulk", "read"); err != nil {
			t.Fatalf("create %d: %v", index, err)
		}
	}
	if _, err := service.Create(context.Background(), "overflow", "read"); err != ErrCapacity {
		t.Fatalf("capacity: %v", err)
	}
}
