package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/envmanage"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func environmentRouterFixture(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	authentication, err := auth.New(context.Background(), db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	return NewRouter("environment-test", time.Now(), authentication, operations.New(db), Services{Environment: envmanage.New(db, operations.New(db))}), db
}

func TestEnvironmentAccountRoundTripAndLegacyWrite(t *testing.T) {
	handler, _ := environmentRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	const base = "http://example.test/api/v1/environment"
	read := map[string]string{"Authorization": "Bearer " + token}
	assertAuthCode(t, authRequest(t, handler, "PUT", base+"/A", `{"value":"first","revision":0}`, writeHeaders(token, 1)), 200, "")
	created := authRequest(t, handler, "POST", base+"-accounts", `{"key":"A","value":"second-account"}`, writeHeaders(token, 2))
	assertAuthCode(t, created, 200, "")
	var response struct {
		Data struct {
			ResourceID string `json:"resource_id"`
		}
	}
	if err := json.Unmarshal(created.Body.Bytes(), &response); err != nil || response.Data.ResourceID == "" || strings.Contains(created.Body.String(), "second-account") {
		t.Fatal(created.Body.String())
	}
	assertAuthCode(t, authRequest(t, handler, "PUT", base+"/A", `{"value":"changed","revision":1}`, writeHeaders(token, 3)), 200, "")
	assertAuthCode(t, authRequest(t, handler, "PATCH", base+"-accounts/"+response.Data.ResourceID, `{"revision":1,"enabled":false,"position":3}`, writeHeaders(token, 4)), 200, "")
	for suffix, want := range map[string]int{"": 1, "-accounts": 2} {
		list := authRequest(t, handler, "GET", base+suffix, "", read)
		assertAuthCode(t, list, 200, "")
		if strings.Count(list.Body.String(), `"key":"A"`) != want || strings.Contains(list.Body.String(), "second-account") {
			t.Fatal(list.Body.String())
		}
	}
	download := authRequest(t, handler, "GET", base+"-export?accounts=true", "", read)
	assertAuthCode(t, download, 200, "")
	var items []struct {
		Value    string
		Enabled  bool
		Position int
	}
	if err := json.Unmarshal(download.Body.Bytes(), &items); err != nil || len(items) != 2 || items[0].Value != "changed" || items[1].Value != "second-account" || items[1].Enabled || items[1].Position != 3 {
		t.Fatal("unexpected account export", err)
	}
}

func TestEnvironmentPreviewAndBatchThroughHTTP(t *testing.T) {
	handler, _ := environmentRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	const base = "http://example.test/api/v1/environment"
	const body = `{"text":"TOKEN=synthetic-value","conflict":"skip"}`
	read := map[string]string{"Authorization": "Bearer " + token}
	preview := authRequest(t, handler, "POST", base+"-import/preview", body, read)
	assertAuthCode(t, preview, 200, "")
	if preview.Header().Get("Cache-Control") != "no-store" || strings.Contains(preview.Body.String(), "synthetic-value") || !strings.Contains(preview.Body.String(), `"created":1`) {
		t.Fatal("unexpected preview", preview.Body.String())
	}
	if strings.Contains(authRequest(t, handler, "GET", base, "", read).Body.String(), "TOKEN") {
		t.Fatal("preview wrote a variable")
	}
	assertAuthCode(t, authRequest(t, handler, "POST", base+"-import", body, writeHeaders(token, 801)), 200, "")
	var list struct {
		Data struct{ Items []struct{ ID string } }
	}
	response := authRequest(t, handler, "GET", base, "", read)
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || len(list.Data.Items) != 1 || list.Data.Items[0].ID == "" {
		t.Fatal("missing identity", response.Body.String())
	}
	remove := `{"action":"delete","items":[{"id":"` + list.Data.Items[0].ID + `","revision":1}]}`
	for range 2 {
		assertAuthCode(t, authRequest(t, handler, "POST", base+"-batch", remove, writeHeaders(token, 802)), 200, "")
	}
	if strings.Contains(authRequest(t, handler, "GET", base, "", read).Body.String(), "TOKEN") {
		t.Fatal("batch did not remove variable")
	}
}

func TestEnvironmentManagementDoesNotExposeValuesAndUsesRevisions(t *testing.T) {
	handler, db := environmentRouterFixture(t)
	assertAuthCode(t, authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment", "", nil), 401, "")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("unexpected empty environment response: %s", response.Body.String())
	}
	secret := "synthetic-environment-secret"
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR", `{"value":"`+secret+`","revision":0}`, writeHeaders(token, 901))
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), secret) || !strings.Contains(response.Body.String(), `"kind":"environment.create"`) {
		t.Fatal("environment value leaked or create receipt missing", response.Body.String())
	}
	original := response.Body.String()
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR", `{"value":"`+secret+`","revision":0}`, writeHeaders(token, 901))
	assertAuthCode(t, response, 200, "")
	if response.Body.String() != original {
		t.Fatal("create replay changed original receipt")
	}
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR", `{"value":"different","revision":0}`, writeHeaders(token, 901))
	assertAuthCode(t, response, 409, "idempotency_conflict")
	var cipher []byte
	if err := db.DB.QueryRow("SELECT value_cipher FROM environment WHERE key='FLAVOR'").Scan(&cipher); err != nil || strings.Contains(string(cipher), secret) {
		t.Fatal("environment value was not encrypted", err)
	}
	plain, err := db.OpenSecret("environment", "FLAVOR", "value", cipher)
	if err != nil || string(plain) != secret {
		t.Fatal("new ciphertext cannot be read by the runner context", err)
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), secret) || !strings.Contains(response.Body.String(), `"key":"FLAVOR"`) {
		t.Fatal("environment list leaked value or omitted key", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR", `{"value":"changed","revision":0}`, writeHeaders(token, 902))
	assertAuthCode(t, response, 409, "variable_exists")
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR?x=1", `{"value":"changed","revision":1}`, writeHeaders(token, 903))
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR", `{"value":"changed"}`, writeHeaders(token, 904))
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment/FLAVOR", `{"value":"changed","revision":1}`, writeHeaders(token, 905))
	assertAuthCode(t, response, 200, "")
	var updated struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil || updated.Data.Kind != "environment.update" || updated.Data.ResourceID == nil || *updated.Data.ResourceID != "FLAVOR" {
		t.Fatal("environment update receipt invalid", response.Body.String(), err)
	}
	response = authRequest(t, handler, http.MethodDelete, "http://example.test/api/v1/environment/FLAVOR", `{"revision":1}`, writeHeaders(token, 906))
	assertAuthCode(t, response, 409, "stale_revision")
	response = authRequest(t, handler, http.MethodDelete, "http://example.test/api/v1/environment/FLAVOR", `{"revision":2}`, writeHeaders(token, 907))
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), secret) || strings.Contains(response.Body.String(), "changed") {
		t.Fatal("environment delete receipt leaked value", response.Body.String())
	}
	original = response.Body.String()
	response = authRequest(t, handler, http.MethodDelete, "http://example.test/api/v1/environment/FLAVOR", `{"revision":2}`, writeHeaders(token, 907))
	assertAuthCode(t, response, 200, "")
	if response.Body.String() != original {
		t.Fatal("delete replay changed original receipt")
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/operations/by-request/"+writeHeaders(token, 901)["X-Request-ID"], "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), secret) {
		t.Fatal("original request lookup exposed environment value")
	}
	assertAuthCode(t, authRequest(t, handler, "PUT", "http://example.test/api/v1/environment/FLAVOR", `{"value":"recreated","revision":0}`, writeHeaders(token, 908)), 200, "")
	assertAuthCode(t, authRequest(t, handler, "DELETE", "http://example.test/api/v1/environment/FLAVOR", `{"revision":1}`, writeHeaders(token, 909)), 409, "stale_revision")
}

func TestEnvironmentRejectsMalformedWritesWithoutCreatingVariables(t *testing.T) {
	handler, _ := environmentRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for i, body := range []string{`{}`, `{"revision":0}`, `{"value":null,"revision":0}`, `{"value":"","revision":null}`, `{"value":"","revision":-1}`, `{"value":"\u0000","revision":0}`, `{"value":"","revision":0,"extra":1}`, `{"value":"a","value":"b","revision":0}`, `{"value":"` + strings.Repeat("x", 16385) + `","revision":0}`} {
		assertAuthCode(t, authRequest(t, handler, "PUT", "http://example.test/api/v1/environment/KEY", body, writeHeaders(token, 920+i)), 400, "invalid_request")
	}
	for i, suffix := range []string{"?", "?x=1"} {
		assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/environment"+suffix, "", map[string]string{"Authorization": "Bearer " + token}), 400, "invalid_request")
		assertAuthCode(t, authRequest(t, handler, "DELETE", "http://example.test/api/v1/environment/KEY"+suffix, `{"revision":1}`, writeHeaders(token, 940+i)), 400, "invalid_request")
	}
	longKey := strings.Repeat("K", 200)
	assertAuthCode(t, authRequest(t, handler, "PUT", "http://example.test/api/v1/environment/"+longKey, `{"value":"","revision":0}`, writeHeaders(token, 950)), 200, "")
}

func TestEnvironmentBatchGroupsImportExport(t *testing.T) {
	handler, _ := environmentRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	authHeaders := map[string]string{"Authorization": "Bearer " + token}
	assertAuthCode(t, authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment-groups", "", authHeaders), 200, "")
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/environment-groups", `{"name":"core","prefix":"APP_","remark":"main","revision":0}`, writeHeaders(token, 1001))
	assertAuthCode(t, response, 200, "")
	var groupOp struct {
		Data struct {
			Result struct {
				Group struct {
					ID       string `json:"id"`
					Name     string `json:"name"`
					Revision int64  `json:"revision"`
				} `json:"group"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &groupOp); err != nil || !strings.HasPrefix(groupOp.Data.Result.Group.ID, "envgrp_") {
		t.Fatal("group creation receipt invalid", response.Body.String(), err)
	}
	groupID := groupOp.Data.Result.Group.ID
	assertAuthCode(t, authRequest(t, handler, http.MethodPut, "http://example.test/api/v1/environment-groups/"+groupID, `{"name":"core2","prefix":"APP_","remark":"","revision":1}`, writeHeaders(token, 1002)), 200, "")
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/environment-import", `{"text":"APP_SECRET = s3cr3t # note\nAPP_EMPTY=\n","group_id":"`+groupID+`"}`, writeHeaders(token, 1003)), 200, "")

	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment", "", authHeaders)
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "s3cr3t") || !strings.Contains(response.Body.String(), `"group_id":"`+groupID+`"`) {
		t.Fatal("environment list leaked value or omitted group", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/environment-import", `{"text":"APP_SECRET=other\nNEW=1\n","conflict":"skip","group_id":"`+groupID+`"}`, writeHeaders(token, 1004))
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"skipped":1`) || !strings.Contains(response.Body.String(), `"created":1`) || strings.Contains(response.Body.String(), "s3cr3t") || strings.Contains(response.Body.String(), "other") {
		t.Fatal("skip import receipt invalid", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/environment-import", `{"items":[{"key":"APP_SECRET","value":"updated-value"}],"conflict":"overwrite"}`, writeHeaders(token, 1005))
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "updated-value") {
		t.Fatal("overwrite import receipt leaked value", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/environment-export", `{"group_id":"`+groupID+`","include_values":true}`, writeHeaders(token, 1006))
	assertAuthCode(t, response, 200, "")
	if strings.Contains(response.Body.String(), "updated-value") {
		t.Fatal("export receipt leaked plaintext", response.Body.String())
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment-export?group_id="+groupID+"&include_values=true", "", authHeaders)
	if response.Code != 200 || !strings.Contains(response.Body.String(), "APP_SECRET=updated-value") {
		t.Fatal("export did not return decrypted value", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(response.Header().Get("Content-Type"), "text/plain") {
		t.Fatal("export headers invalid", response.Header())
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment-export?include_values=false", "", authHeaders)
	if response.Code != 200 || strings.Contains(response.Body.String(), "updated") || !strings.Contains(response.Body.String(), "APP_SECRET=\n") {
		t.Fatal("template export leaked values", response.Body.String())
	}
	assertAuthCode(t, authRequest(t, handler, http.MethodDelete, "http://example.test/api/v1/environment-groups/"+groupID, `{"revision":2}`, writeHeaders(token, 1007)), 200, "")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/environment", "", authHeaders)
	if strings.Contains(response.Body.String(), groupID) || !strings.Contains(response.Body.String(), "APP_SECRET") {
		t.Fatal("deleting group should clear group_id and retain variables", response.Body.String())
	}
}
