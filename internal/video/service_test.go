package video

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestCanonicalURL(t *testing.T) {
	for _, value := range []string{"https://missav.ai/abc-123", "https://MISSAV.AI/zh/abc_123/", "https://missav.ai/a/b/c"} {
		t.Run(value, func(t *testing.T) {
			canonical, err := CanonicalURL(value)
			if err != nil || !strings.HasPrefix(canonical, "https://missav.ai/") || strings.HasSuffix(canonical, "/") {
				t.Fatal(canonical, err)
			}
		})
	}
	for _, value := range []string{"http://missav.ai/abc", "https://missav.ai.evil/abc", "https://evil.test/abc", "https://user:pass@missav.ai/abc", "https://missav.ai:443/abc", "https://missav.ai/abc?", "https://missav.ai/abc#", "https://missav.ai/abc?token=secret", "https://missav.ai/abc#token", "https://missav.ai/%2e%2e/abc", "https://missav.ai/a\\b", "https://missav.ai/", "https://missav.ai/a/../b", "https://missav.ai//abc", "https://missav.ai/a//", "https://missav.ai/LOGIN", "https://missav.ai/zh/search", "https://missav.ai/signin", "https://missav.ai/signup", "https://missav.ai/favorite/1", "https://missav.ai/a/b/c/d", "https://missav.ai/" + strings.Repeat("a", 181), "https://missav.ai/abc\n", "javascript:alert(1)"} {
		t.Run(value, func(t *testing.T) {
			if _, err := CanonicalURL(value); !errors.Is(err, ErrInvalid) {
				t.Fatal("unsafe link accepted", err)
			}
		})
	}
}

func TestTitles(t *testing.T) {
	for _, value := range []string{"中文标题", "  A title  ", strings.Repeat("😀", 200)} {
		if _, err := cleanTitle(value); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"", "  ", strings.Repeat("😀", 201), "a\nb", "a\u0085b", string([]byte{0xff})} {
		if _, err := cleanTitle(value); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid title", err)
		}
	}
}

func request(n int) operations.Request {
	return operations.Request{Principal: "admin", RequestID: fmt.Sprintf("%032x", n), Key: fmt.Sprintf("%032x", n)}
}
func decodeFavorite(t *testing.T, receipt operations.Receipt) Favorite {
	t.Helper()
	var result struct {
		Favorite Favorite `json:"favorite"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result.Favorite
}

func TestFavoriteAtomicReceiptsAndRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	service := New(database, operations.New(database))
	input := Input{SourceID: "missav", URL: "https://MISSAV.AI/zh/synthetic-title/", Title: " 中文标题 "}
	original, err := service.Create(ctx, request(1), input)
	if err != nil {
		t.Fatal(err)
	}
	favorite := decodeFavorite(t, original)
	if favorite.URL != "https://missav.ai/zh/synthetic-title" || favorite.Title != "中文标题" || favorite.Revision != 1 || original.State != "succeeded" {
		t.Fatal(favorite)
	}
	replayed, err := service.Create(ctx, request(1), input)
	if err != nil || replayed.ID != original.ID {
		t.Fatal("replay", err)
	}
	alias := request(2)
	alias.Key = request(1).Key
	replayed, err = service.Create(ctx, alias, input)
	if err != nil || replayed.ID != original.ID {
		t.Fatal("alias", err)
	}
	input.Title = "changed intent"
	if _, err = service.Create(ctx, request(1), input); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("intent conflict", err)
	}
	if _, err = service.Create(ctx, request(3), input); !errors.Is(err, ErrExists) {
		t.Fatal("duplicate", err)
	}
	if _, err = operations.New(database).ByRequest(ctx, "admin", request(3).RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("rejected mutation receipt persisted", err)
	}
	updated, err := service.Update(ctx, request(4), favorite.ID, 1, "new title")
	if err != nil {
		t.Fatal(err)
	}
	if decodeFavorite(t, updated).Revision != 2 {
		t.Fatal("revision")
	}
	if _, err = service.Update(ctx, request(5), favorite.ID, 1, "stale"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	other := request(6)
	other.Principal = "other"
	if _, err = service.Delete(ctx, other, favorite.ID, 2); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross principal", err)
	}
	if _, err = service.Get(ctx, "other", favorite.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal(err)
	}
	if page, err := service.List(ctx, "other", 1, 20, ""); err != nil || page.Total != 0 {
		t.Fatal(page, err)
	}
	if page, err := service.List(ctx, "admin", 1, 20, "new"); err != nil || page.Total != 1 {
		t.Fatal(page, err)
	}
	if page, err := service.List(ctx, "admin", 1, 20, "%"); err != nil || page.Total != 0 {
		t.Fatal("wildcard must be literal", page, err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	service = New(database, operations.New(database))
	current, err := service.Get(ctx, "admin", favorite.ID)
	if err != nil || current.Revision != 2 {
		t.Fatal(current, err)
	}
	originalRead, err := operations.New(database).ByRequest(ctx, "admin", request(1).RequestID)
	if err != nil || decodeFavorite(t, originalRead).Revision != 1 {
		t.Fatal("original snapshot changed", err)
	}
	deleted, err := service.Delete(ctx, request(7), favorite.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Get(ctx, "admin", favorite.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal(err)
	}
	replayed, err = service.Delete(ctx, request(7), favorite.ID, 2)
	if err != nil || replayed.ID != deleted.ID {
		t.Fatal("delete replay", err)
	}
	if _, err = service.Create(ctx, request(8), input); err != nil {
		t.Fatal("recreate", err)
	}
}

func TestFavoriteInvalidInputDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := New(database, operations.New(database))
	for _, input := range []Input{{"other", "https://missav.ai/example", "title"}, {"missav", "https://evil.test/example", "title"}, {"missav", "https://missav.ai/example", ""}} {
		if _, err := service.Create(ctx, request(1), input); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	for _, args := range []struct {
		page, size int
		q          string
	}{{0, 20, ""}, {1, 101, ""}, {1000001, 20, ""}, {1, 20, strings.Repeat("中", 67)}, {1, 20, "a\nb"}} {
		if _, err := service.List(ctx, "admin", args.page, args.size, args.q); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("invalid input created evidence", count, err)
	}
	sources := Sources()
	if len(sources) != 1 || sources[0].RemoteSync || sources[0].AccountMode != "external_only" {
		t.Fatal("unimplemented account capability advertised", sources)
	}
}
