package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTaskPreviewConfirmedCreateAndReplay(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := writeHeaders(token, 1)
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/operations/preview", `{"kind":"tasks.create","targets":[],"options":{"name":"Previewed task","command":"true","env":{"TOKEN":"synthetic-preview-private-value"}}}`, headers)
	assertAuthCode(t, response, 200, "")
	var preview struct {
		Data struct {
			Token   string         `json:"confirmation_token"`
			Hash    string         `json:"intent_hash"`
			Effects map[string]any `json:"effects"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil || preview.Data.Token == "" || len(preview.Data.Hash) != 64 || !strings.Contains(response.Body.String(), `"command":"true"`) || !strings.Contains(response.Body.String(), `"keys":["TOKEN"]`) || strings.Contains(response.Body.String(), "synthetic-preview-private-value") {
		t.Fatal(response.Body.String(), err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM tasks").Scan(&count); err != nil || count != 0 {
		t.Fatal("preview executed a task", count, err)
	}
	body := fmt.Sprintf(`{"name":"Previewed task","command":"true","env":{"TOKEN":"synthetic-preview-private-value"},"confirmation_token":%q}`, preview.Data.Token)
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, headers)
	assertAuthCode(t, response, 201, "")
	original, task := receiptTask(t, response.Body.Bytes())
	if task.ID == "" || original.IntentHash != preview.Data.Hash {
		t.Fatal("preview did not bind the executed intent", response.Body.String())
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, headers)
	assertAuthCode(t, response, 201, "")
	replay, _ := receiptTask(t, response.Body.Bytes())
	if replay.ID != original.ID {
		t.Fatal("confirmed request ran twice")
	}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", body, writeHeaders(token, 2))
	assertAuthCode(t, response, 409, "confirmation_required")
}

func TestTaskPreviewUsesSessionCSRFAndStrictBusinessJSON(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/operations/preview", `{"kind":"tasks.create","options":{"name":"n","command":"true"}}`, nil)
	assertAuthCode(t, response, 401, "unauthenticated")
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	headers := map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/operations/preview", `{"kind":"tasks.create","options":{"name":"n","command":"true"}}`, headers)
	assertAuthCode(t, response, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	for _, body := range []string{
		`{"kind":"tasks.create","options":{"name":"n","name":"m","command":"true"}}`,
		`{"kind":"tasks.create","options":{"name":"n","command":"true","unknown":true}}`,
		`{"kind":"tasks.create","options":{"name":"n","command":"true"}} {}`,
		`{"kind":"system.restart","options":{}}`,
	} {
		response = authRequest(t, handler, "POST", "http://example.test/api/v1/operations/preview", body, headers)
		if strings.Contains(body, "system.restart") {
			assertAuthCode(t, response, 409, "unsupported_operation")
		} else {
			assertAuthCode(t, response, 400, "invalid_request")
		}
	}
	var previews, tasks int
	if err := db.DB.QueryRow("SELECT count(*) FROM operation_confirmations").Scan(&previews); err != nil || previews != 0 {
		t.Fatal("invalid preview minted a token", previews, err)
	}
	if err := db.DB.QueryRow("SELECT count(*) FROM tasks").Scan(&tasks); err != nil || tasks != 0 {
		t.Fatal("preview endpoint wrote a task", tasks, err)
	}
}
