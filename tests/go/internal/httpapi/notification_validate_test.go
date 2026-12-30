package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func validationRouterTest(t *testing.T) (handler http.Handler, channelID string) {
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
	ops := operations.New(db)
	notification := notify.New(db, ops)
	created, err := notification.Write(context.Background(), operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 32), Key: strings.Repeat("b", 32)}, "", 0, notify.Input{
		Name: "Hook", Channel: "webhook", Enabled: true, LogMode: "full",
		Fields: map[string]notify.Patch{"WEBHOOK_URL": {Mode: "replace", Value: ptr("http://127.0.0.1/hook?private=secret-token")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter("validation-test", time.Now(), authentication, ops, Services{Notify: notification}), ptrID(created)
}

func ptr(value string) *string { return &value }

func ptrID(receipt operations.Receipt) string {
	if receipt.ResourceID == nil {
		panic("missing resource id")
	}
	return *receipt.ResourceID
}

func TestNotificationValidationEndpoint(t *testing.T) {
	handler, channelID := validationRouterTest(t)
	response := authRequest(t, handler, "GET", "http://example.test/api/v1/notifications/"+channelID+"/validate", "", nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/notifications/"+channelID+"/validate", "", headers)
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "secret-token") {
		t.Fatalf("validation leaked the configured URL: %s", response.Body.String())
	}
	var body struct {
		Data notify.ChannelValidation `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Data.Valid || body.Data.Channel != "webhook" || len(body.Data.Issues) != 0 {
		t.Fatalf("unexpected validation: %+v", body.Data)
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/notifications/"+channelID+"/validate?x=1", "", headers)
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/notifications/notify_missing/validate", "", headers)
	if response.Code != 404 && response.Code != 400 {
		t.Fatalf("missing channel: %d %s", response.Code, response.Body.String())
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/notifications/"+channelID+"/validate", "", headers)
	if response.Code != 405 {
		t.Fatalf("write method accepted: %d", response.Code)
	}
}
