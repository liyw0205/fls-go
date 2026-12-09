package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func operationRouterTest(t *testing.T) (http.Handler, *operations.Service, *store.Store) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	authentication, err := auth.New(context.Background(), db, root)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, err := os.ReadFile(filepath.Join(root, store.BootstrapFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.Setup(context.Background(), strings.TrimSpace(string(bootstrap)), apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	return NewRouter("operation-test", time.Now(), authentication, receipts), receipts, db
}

func operationRequestTest() operations.Request {
	return operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32), Intent: operations.Intent{Kind: "settings.update", ResourceType: "settings", ResourceID: "panel", Options: json.RawMessage(`{"amount":1}`)}}
}

func TestOperationHTTPOriginalSnapshotAliasesAndCookieBearer(t *testing.T) {
	handler, receipts, db := operationRouterTest(t)
	request := operationRequestTest()
	receipt, err := receipts.Execute(context.Background(), request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		_, err := tx.ExecContext(ctx, "UPDATE settings SET revision=2")
		return operations.Change{Result: json.RawMessage(`{"revision":2}`)}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	request.RequestID = strings.Repeat("3", 32)
	if claim, err := receipts.Claim(context.Background(), request); err != nil || claim.Owner {
		t.Fatal("repeat created another operation", err)
	}
	if _, err := db.DB.Exec("UPDATE settings SET revision=99"); err != nil {
		t.Fatal(err)
	}
	cookie, _, _ := apiLoginTest(t, handler, "cookie")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for _, headers := range []map[string]string{{"Cookie": cookie.Name + "=" + cookie.Value}, {"Authorization": "Bearer " + token}} {
		for _, path := range []string{"operations/" + receipt.ID, "operations/by-request/" + receipt.RequestID, "operations/by-request/" + request.RequestID} {
			response := authRequest(t, handler, "GET", "http://example.test/api/v1/"+path, "", headers)
			assertAuthCode(t, response, 200, "")
			var body struct {
				RequestID string             `json:"request_id"`
				Data      operations.Receipt `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Data.ID != receipt.ID || body.Data.State != "succeeded" || body.Data.Version != receipt.Version || len(body.Data.Events) != 4 || string(body.Data.Result) != `{"revision":2}` {
				t.Fatal("query did not return original evidence", response.Body.String(), err)
			}
			if body.Data.RequestID != receipt.RequestID || response.Header().Get("X-Request-ID") != body.RequestID || strings.Contains(response.Body.String(), "idempotency_key") || strings.Contains(response.Body.String(), `"principal"`) {
				t.Fatal("request metadata contract changed", response.Body.String())
			}
		}
	}
	var events int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_events").Scan(&events); err != nil || events != 4 {
		t.Fatal("read request had side effects", events, err)
	}
}

func TestOperationHTTPUnknownAndPrincipalIsolation(t *testing.T) {
	handler, receipts, _ := operationRouterTest(t)
	claim, err := receipts.Claim(context.Background(), operationRequestTest())
	if err != nil {
		t.Fatal(err)
	}
	if err := receipts.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := operationRequestTest()
	request.Principal, request.RequestID = "other", strings.Repeat("f", 32)
	other, err := receipts.Claim(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/operations/"+claim.Receipt.ID, "", headers)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"state":"unknown"`) || !strings.Contains(response.Body.String(), `"code":"restart_unknown"`) {
		t.Fatal("unknown was not observable", response.Body.String())
	}
	for _, path := range []string{"operations/" + other.Receipt.ID, "operations/by-request/" + request.RequestID, "operations/missing", "operations/by-request/" + strings.Repeat("e", 32)} {
		response := authRequest(t, handler, "GET", "http://example.test/api/v1/"+path, "", headers)
		assertAuthCode(t, response, 404, "not_found")
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+strings.Repeat("A", 32), "", headers)
	assertAuthCode(t, response, 400, "invalid_request_id")
}

func TestOperationHTTPAuthenticationAndStorageFailure(t *testing.T) {
	handler, receipts, db := operationRouterTest(t)
	claim, err := receipts.Claim(context.Background(), operationRequestTest())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"operations/" + claim.Receipt.ID, "operations/by-request/" + claim.Receipt.RequestID} {
		response := authRequest(t, handler, "GET", "http://example.test/api/v1/"+path, "", nil)
		assertAuthCode(t, response, 401, "unauthenticated")
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	if _, err := db.DB.Exec("DROP TABLE operation_requests"); err != nil {
		t.Fatal(err)
	}
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/operations/"+claim.Receipt.ID, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 503, "storage_busy")
	if response.Header().Get("Retry-After") != "5" || strings.Contains(response.Body.String(), "operation_requests") {
		t.Fatal("storage internals leaked", response.Body.String())
	}
}
