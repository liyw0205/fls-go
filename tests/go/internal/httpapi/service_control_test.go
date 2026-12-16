package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/servicecontrol"
	"fls-go/internal/store"
)

func TestServiceControlHTTPBindsInstanceAndAuthenticatedOperations(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := auth.New(context.Background(), db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	requested := make(chan string, 2)
	controller := servicecontrol.New(operations.New(db), "0123456789abcdef0123456789abcdef", "systemd", func(action string) {
		requested <- action
	})
	handler := NewRouter("0123456789abcdef0123456789abcdef", time.Now(), account, operations.New(db), Services{ServiceControl: controller})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/service/control", "", headers)
	assertAuthCode(t, response, http.StatusOK, "")
	if !strings.Contains(response.Body.String(), `"available":true`) || !strings.Contains(response.Body.String(), `"mode":"systemd"`) {
		t.Fatal("service control state missing", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/service/control", `{"action":"restart","instance_id":"ffffffffffffffffffffffffffffffff"}`, writeHeaders(token, 971))
	assertAuthCode(t, response, http.StatusConflict, "service_instance_changed")
	select {
	case action := <-requested:
		t.Fatal("changed instance triggered service control", action)
	default:
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/service/control", `{"action":"restart","instance_id":"0123456789abcdef0123456789abcdef"}`, writeHeaders(token, 972))
	assertAuthCode(t, response, http.StatusAccepted, "")
	var result struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Data.Kind != "service.control" || result.Data.State != "accepted" {
		t.Fatalf("service control receipt invalid: %s (%v)", response.Body.String(), err)
	}
	select {
	case action := <-requested:
		if action != "restart" {
			t.Fatal("unexpected service callback", action)
		}
	case <-time.After(time.Second):
		t.Fatal("system service callback not requested")
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/service/control", `{"action":"restart","instance_id":"0123456789abcdef0123456789abcdef"}`, writeHeaders(token, 972))
	assertAuthCode(t, response, http.StatusAccepted, "")
	select {
	case action := <-requested:
		t.Fatal("idempotent replay requested service control again", action)
	default:
	}
}
