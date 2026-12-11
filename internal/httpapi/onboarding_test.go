package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/onboarding"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func onboardingRouterTest(t *testing.T) http.Handler {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	account, err := auth.New(context.Background(), database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = account.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	return NewRouter("onboarding-test", time.Now(), account, receipts, Services{Onboarding: onboarding.New(database, receipts)})
}

func TestOnboardingRequiresSessionAndSkipsWithReceipt(t *testing.T) {
	handler := onboardingRouterTest(t)
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/onboarding", "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/onboarding", "", writeHeaders(token, 1001))
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"next_step":"notification"`) || !strings.Contains(response.Body.String(), `"configuration_available":false`) {
		t.Fatal("unexpected onboarding state", response.Body.String())
	}
	headers := writeHeaders(token, 1002)
	response = authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", `{"step":"notification","action":"skip","revision":1}`, headers)
	assertAuthCode(t, response, 200, "")
	var result struct {
		RequestID string             `json:"request_id"`
		Data      operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.RequestID != headers["X-Request-ID"] || result.Data.State != "succeeded" || !strings.Contains(string(result.Data.Result), `"next_step":"bots"`) {
		t.Fatal("skip receipt contract", result, err, response.Body.String())
	}
	lookup := authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+result.RequestID, "", writeHeaders(token, 1003))
	assertAuthCode(t, lookup, 200, "")
	spa := authRequest(t, handler, "GET", "http://example.test/onboarding", "", nil)
	if spa.Code != 200 || !strings.Contains(spa.Body.String(), `id="app"`) {
		t.Fatal("onboarding SPA route missing", spa.Code, spa.Body.String())
	}
}

func TestOnboardingRejectsInvalidAndOutOfOrderWrites(t *testing.T) {
	handler := onboardingRouterTest(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for index, body := range []string{`{"step":"bots","action":"skip","revision":1}`, `{"step":"notification","action":"configure","revision":1}`, `{"step":"notification","action":"skip","revision":0}`, `{"step":"notification","action":"skip","revision":1,"secret":"not-accepted"}`} {
		response := authRequest(t, handler, "PUT", "http://example.test/api/v1/onboarding", body, writeHeaders(token, 1100+index))
		assertAuthCode(t, response, 400, "invalid_request")
	}
}
