package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/apitokens"
	"fls-go/internal/auth"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

type tokenFixture struct {
	handler   http.Handler
	db        *store.Store
	tokens    *apitokens.Service
	session   string
	csrf      string
	readOnly  string
	readWrite string
}

func tokenRouterTest(t *testing.T) tokenFixture {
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
	if err := authentication.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(db)
	tokenService := apitokens.New(db)
	queue, err := jobs.New(db, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewRouter("api-token-test", time.Now(), authentication, receipts, Services{Tasks: tasks.New(db, receipts), Jobs: queue, APITokens: tokenService})
	// Management calls use a bearer session; token-shaped requests are separate.
	_, token, session := apiLoginTest(t, handler, "bearer")
	return tokenFixture{handler: handler, db: db, tokens: tokenService, session: token, csrf: session.CSRFToken}
}

// issue uses the real management endpoint so the bearer-session path stays covered.
func (f tokenFixture) issue(t *testing.T, name, scope string) (string, string, int) {
	t.Helper()
	response := authRequest(t, f.handler, "POST", "http://example.test/api/v1/settings/api-tokens",
		`{"name":"`+name+`","scope":"`+scope+`","current_password":"`+apiCredential+`","revision":1}`,
		map[string]string{"Authorization": "Bearer " + f.session})
	var body struct {
		Data struct {
			Token  string          `json:"token"`
			Record apitokens.Token `json:"record"`
		} `json:"data"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return body.Data.Token, body.Data.Record.ID, response.Code
}

func TestAPITokenLifecycleThroughHTTP(t *testing.T) {
	fixture := tokenRouterTest(t)
	value, id, code := fixture.issue(t, "deploy", "write")
	if code != 201 || len(value) != 64 || !strings.HasPrefix(id, "tok_") {
		t.Fatalf("issue: %d %q %q %s", code, value, id, value)
	}
	if value != "" && strings.Contains(fixture.mustList(t), value) {
		t.Fatal("list leaked the plaintext token")
	}
	// A token authenticates read endpoints.
	response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/tasks", "", map[string]string{"Authorization": "Bearer fls_" + value})
	assertAuthCode(t, response, 200, "")
	// And it cannot manage tokens or read account/settings endpoints.
	response = authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/settings/api-tokens", "", map[string]string{"Authorization": "Bearer fls_" + value})
	assertAuthCode(t, response, 403, "token_forbidden")
	response = authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/settings/auth", "", map[string]string{"Authorization": "Bearer fls_" + value})
	assertAuthCode(t, response, 403, "token_forbidden")
	response = authRequest(t, fixture.handler, "POST", "http://example.test/api/v1/auth/logout", "", map[string]string{"Authorization": "Bearer fls_" + value})
	assertAuthCode(t, response, 403, "token_forbidden")
	// Revoking via the session immediately stops the token.
	response = authRequest(t, fixture.handler, "DELETE", "http://example.test/api/v1/settings/api-tokens/"+id,
		`{"current_password":"`+apiCredential+`","revision":1}`, map[string]string{"Authorization": "Bearer " + fixture.session})
	assertAuthCode(t, response, 200, "")
	response = authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/tasks", "", map[string]string{"Authorization": "Bearer fls_" + value})
	assertAuthCode(t, response, 401, "unauthenticated")
}

func (f tokenFixture) mustList(t *testing.T) string {
	t.Helper()
	response := authRequest(t, f.handler, "GET", "http://example.test/api/v1/settings/api-tokens", "", map[string]string{"Authorization": "Bearer " + f.session})
	if response.Code != 200 {
		t.Fatalf("list: %d %s", response.Code, response.Body.String())
	}
	return response.Body.String()
}

func TestAPITokenScopeEnforcement(t *testing.T) {
	fixture := tokenRouterTest(t)
	readValue, _, code := fixture.issue(t, "read-only", "read")
	if code != 201 {
		t.Fatal("issue read token", code)
	}
	writeValue, _, code := fixture.issue(t, "read-write", "write")
	if code != 201 {
		t.Fatal("issue write token", code)
	}
	request := map[string]string{"Authorization": "Bearer fls_" + readValue}
	response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/tasks", "", request)
	assertAuthCode(t, response, 200, "")
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		response := authRequest(t, fixture.handler, method, "http://example.test/api/v1/tasks", `{}`, request)
		if response.Code != 403 || !strings.Contains(response.Body.String(), `"token_read_only"`) {
			t.Fatalf("%s with read token: %d %s", method, response.Code, response.Body.String())
		}
	}
	// A write token still requires a valid business request identity.
	writeRequest := map[string]string{"Authorization": "Bearer fls_" + writeValue, "Content-Type": "application/json"}
	response = authRequest(t, fixture.handler, "POST", "http://example.test/api/v1/tasks", `{}`, writeRequest)
	if response.Code != 400 || !strings.Contains(response.Body.String(), `"invalid_request_id"`) {
		t.Fatalf("write token without request identity: %d %s", response.Code, response.Body.String())
	}
}

func TestAPITokenRejectsForgedAndSessionShapedValues(t *testing.T) {
	fixture := tokenRouterTest(t)
	for _, value := range []string{
		"fls_" + strings.Repeat("0", 64),
		"fls_" + strings.Repeat("A", 64),
		"fls_" + strings.Repeat("f", 63),
		"fls_",
	} {
		response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/tasks", "", map[string]string{"Authorization": "Bearer " + value})
		assertAuthCode(t, response, 401, "unauthenticated")
	}
	// A bare 64-hex value is a session token shape and must not become an API token.
	response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/tasks", "", map[string]string{"Authorization": "Bearer " + strings.Repeat("a", 64)})
	assertAuthCode(t, response, 401, "unauthenticated")
}

func TestAPITokenManagementRequiresPasswordAndSession(t *testing.T) {
	fixture := tokenRouterTest(t)
	for _, row := range []struct {
		name, body string
		headers    map[string]string
		status     int
		code       string
	}{
		{"missing password", `{"name":"x","scope":"read","revision":1}`, map[string]string{"Authorization": "Bearer " + fixture.session}, 400, "invalid_request"},
		{"wrong password", `{"name":"x","scope":"read","current_password":"wrong-password","revision":1}`, map[string]string{"Authorization": "Bearer " + fixture.session}, 401, "unauthenticated"},
		{"stale revision", `{"name":"x","scope":"read","current_password":"` + apiCredential + `","revision":9}`, map[string]string{"Authorization": "Bearer " + fixture.session}, 409, "stale_revision"},
		{"bad scope", `{"name":"x","scope":"admin","current_password":"` + apiCredential + `","revision":1}`, map[string]string{"Authorization": "Bearer " + fixture.session}, 400, "invalid_request"},
		{"cookie without csrf", `{"name":"x","scope":"read","current_password":"` + apiCredential + `","revision":1}`, nil, 401, "unauthenticated"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := authRequest(t, fixture.handler, "POST", "http://example.test/api/v1/settings/api-tokens", row.body, row.headers)
			assertAuthCode(t, response, row.status, row.code)
		})
	}
	// Query parameters and unknown routes are rejected.
	response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/settings/api-tokens?page=1", "", map[string]string{"Authorization": "Bearer " + fixture.session})
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, fixture.handler, "DELETE", "http://example.test/api/v1/settings/api-tokens/tok_bad",
		`{"current_password":"`+apiCredential+`","revision":1}`, map[string]string{"Authorization": "Bearer " + fixture.session})
	assertAuthCode(t, response, 404, "not_found")
}

func TestAPITokenLoginAttemptsStillUseTheRealPeer(t *testing.T) {
	fixture := tokenRouterTest(t)
	value, _, code := fixture.issue(t, "rl", "write")
	if code != 201 {
		t.Fatal("issue")
	}
	// Public login ignores token credentials, so repeated forged attempts lock
	// the real TCP peer even when every request carries the token.
	var locked bool
	for index := 0; index < 8 && !locked; index++ {
		response := authRequest(t, fixture.handler, "POST", "http://example.test/api/v1/auth/login", `{}`,
			map[string]string{"Authorization": "Bearer fls_" + value, "X-Forwarded-For": "203.0.113.9"})
		switch response.Code {
		case 400:
		case 429:
			if !strings.Contains(response.Body.String(), `"rate_limited"`) && !strings.Contains(response.Body.String(), `"login_locked"`) {
				t.Fatalf("unexpected limiter code: %s", response.Body.String())
			}
			locked = true
		default:
			t.Fatalf("token changed login handling: %d %s", response.Code, response.Body.String())
		}
	}
	if !locked {
		t.Fatal("forged forwarded headers skipped the real peer limiter")
	}
	// Token-authenticated API access is unaffected by the login lock.
	response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/tasks", "", map[string]string{"Authorization": "Bearer fls_" + value})
	assertAuthCode(t, response, 200, "")
}

func TestAPITokenListShape(t *testing.T) {
	fixture := tokenRouterTest(t)
	response := authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/settings/api-tokens", "", map[string]string{"Authorization": "Bearer " + fixture.session})
	if response.Code != 200 {
		t.Fatalf("list: %d", response.Code)
	}
	var body struct {
		Data struct {
			Items []apitokens.Token `json:"items"`
			Max   int               `json:"max"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Max != apitokens.MaxTokens || len(body.Data.Items) != 0 {
		t.Fatalf("empty list shape: %+v", body.Data)
	}
	if _, _, code := fixture.issue(t, "one", "read"); code != 201 {
		t.Fatal("issue")
	}
	response = authRequest(t, fixture.handler, "GET", "http://example.test/api/v1/settings/api-tokens", "", map[string]string{"Authorization": "Bearer " + fixture.session})
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Data.Items) != 1 {
		t.Fatalf("populated list: %v %+v", err, body.Data)
	}
	if body.Data.Items[0].LastUsedAt != "" || body.Data.Items[0].UseCount != 0 {
		t.Fatal("unused token must not claim usage")
	}
}
