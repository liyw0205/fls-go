package proxies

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

func request(n int) operations.Request {
	return operations.Request{Principal: "admin", RequestID: fmt.Sprintf("%032x", n), Key: fmt.Sprintf("%032x", n)}
}
func decode(t *testing.T, receipt operations.Receipt) Proxy {
	t.Helper()
	var result struct {
		Proxy Proxy `json:"proxy"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result.Proxy
}

func TestProxySecretsRevisionsReceiptsAndRollback(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ops := operations.New(database)
	service := New(database, ops)
	port, password := 8080, "secret:@/%?#"
	input := Input{Name: "Proxy", Type: "http", Host: "127.0.0.1", Port: &port, Username: "user:@/", PasswordMode: "replace", Password: &password, Enabled: true}
	created, err := service.Write(ctx, request(1), "", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	proxy := decode(t, created)
	if !proxy.PasswordSet || proxy.Revision != 1 || strings.Contains(string(created.Result), password) {
		t.Fatal("secret or revision", proxy)
	}
	var cipher []byte
	if err := database.DB.QueryRow("SELECT password_cipher FROM proxies WHERE id=?", proxy.ID).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	plain, err := database.OpenSecret("proxies", proxy.ID, "password", cipher)
	if err != nil || string(plain) != password {
		t.Fatal("cipher binding", err)
	}
	replayed, err := service.Write(ctx, request(1), "", 0, input)
	if err != nil || replayed.ID != created.ID {
		t.Fatal("create replay", err)
	}
	other := password + "changed"
	input.Password = &other
	if _, err = service.Write(ctx, request(1), "", 0, input); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("changed secret replay", err)
	}
	input.PasswordMode, input.Password = "keep", nil
	input.Host = "::1"
	updated, err := service.Write(ctx, request(2), proxy.ID, 1, input)
	if err != nil || !decode(t, updated).PasswordSet {
		t.Fatal("keep", err)
	}
	tx, err := database.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"http_proxy": "wrong", "NO_PROXY": "*"}
	if err := Inject(ctx, tx, database, proxy.ID, values); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if values["HTTP_PROXY"] != "http://user%3A%40%2F:secret%3A%40%2F%25%3F%23@[::1]:8080" || values["NO_PROXY"] != "" || values["all_proxy"] != values["HTTP_PROXY"] {
		t.Fatal("proxy URL or bypass", values)
	}
	if _, err = service.Write(ctx, request(3), proxy.ID, 1, input); !errors.Is(err, ErrStale) {
		t.Fatal("stale", err)
	}
	if _, err = ops.ByRequest(ctx, "admin", request(3).RequestID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("rejected request persisted", err)
	}
	if _, err := database.DB.Exec(`CREATE TRIGGER fail_proxy_receipt BEFORE INSERT ON operation_events BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	input.PasswordMode = "clear"
	if _, err = service.Write(ctx, request(4), proxy.ID, 2, input); err == nil {
		t.Fatal("receipt failure ignored")
	}
	if current, err := service.Get(ctx, proxy.ID); err != nil || current.Revision != 2 || !current.PasswordSet {
		t.Fatal("mutation escaped rollback", current, err)
	}
	if _, err := database.DB.Exec("DROP TRIGGER fail_proxy_receipt"); err != nil {
		t.Fatal(err)
	}
	cleared, err := service.Write(ctx, request(4), proxy.ID, 2, input)
	if err != nil || decode(t, cleared).PasswordSet {
		t.Fatal("clear", err)
	}
	// Seed a real FK without importing tasks -> files -> proxies back into
	// the in-package proxy tests. This test exercises the proxy deletion guard.
	if _, err := database.DB.ExecContext(ctx, `INSERT INTO tasks(id,name,command,proxy_id,created_at,updated_at)
		VALUES('task_00000000000000000000000000000005','Bound','true',?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`, proxy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Delete(ctx, request(6), proxy.ID, 3); !errors.Is(err, ErrReferenced) {
		t.Fatal("bound deletion", err)
	}
	if result, err := service.List(ctx, 1, 20, "proxy"); err != nil || result.Total != 1 || result.Items[0].TaskCount != 1 {
		t.Fatal(result, err)
	}
	if _, err := database.DB.Exec("UPDATE tasks SET proxy_id=NULL"); err != nil {
		t.Fatal(err)
	}
	deleted, err := service.Delete(ctx, request(6), proxy.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := service.Delete(ctx, request(6), proxy.ID, 3); err != nil || replay.ID != deleted.ID {
		t.Fatal("delete replay", err)
	}
	if original, err := service.Write(ctx, request(1), "", 0, Input{Name: "Proxy", Type: "http", Host: "127.0.0.1", Port: &port, Username: "user:@/", PasswordMode: "replace", Password: &password, Enabled: true}); err != nil || original.ID != created.ID || !decode(t, original).PasswordSet {
		t.Fatal("original snapshot after deletion", err)
	}
	for _, invalid := range []Input{
		{Name: "Bad", Type: "http", Host: "user:pass@host", Port: &port},
		{Name: "Bad", Type: "http", Host: "host", Port: &port, PasswordMode: "keep", Password: &password},
		{Name: "Bad", Type: "github", URL: "https://user:pass@prefix.invalid"},
		{Name: "Bad", Type: "github", URL: "https://prefix.invalid/?token=value"},
	} {
		if _, err := service.Write(ctx, request(7), "", 0, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid config accepted", err)
		}
	}
}
