package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

func TestRunOriginalOperationHTTP(t *testing.T) {
	handler, _ := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", `{"name":"Original receipt","command":"echo original"}`, writeHeaders(token, 601))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/runs", `{"revision":1}`, writeHeaders(token, 602))
	assertAuthCode(t, response, 202, "")
	var submission struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil {
		t.Fatal(err)
	}
	path := "http://example.test/api/v1/runs/" + submission.Data.Run.ID + "/operation"
	headers := map[string]string{"Authorization": "Bearer " + token}
	response = authRequest(t, handler, http.MethodGet, path, "", headers)
	assertAuthCode(t, response, 200, "")
	var body struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Data.ID != submission.Data.Operation.ID || body.Data.Kind != "tasks.run" || body.Data.ResourceID == nil || *body.Data.ResourceID != submission.Data.Run.ID || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("original operation HTTP identity/cache drift", response.Body, err)
	}
	for _, suffix := range []string{"?unknown=1", "?q=", "?q=1&q=2", "?%zz"} {
		response = authRequest(t, handler, http.MethodGet, path+suffix, "", headers)
		assertAuthCode(t, response, 400, "invalid_request")
	}
	response = authRequest(t, handler, http.MethodGet, path, "", nil)
	assertAuthCode(t, response, 401, "")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/run_00000000000000000000000000000000/operation", "", headers)
	assertAuthCode(t, response, 404, "not_found")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/missing/operation", "", headers)
	assertAuthCode(t, response, 400, "invalid_request")
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/bad%09id/operation", "", headers)
	assertAuthCode(t, response, 400, "invalid_request")
	cookie, _, _ := apiLoginTest(t, handler, "cookie")
	response = authRequest(t, handler, http.MethodGet, path, "", map[string]string{"Cookie": cookie.String()})
	assertAuthCode(t, response, 200, "")
}

func TestRunOriginalOperationHTTPCorruptEvidence(t *testing.T) {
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
	if err := authentication.SetupAccount(t.Context(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(db)
	service, err := runner.NewService(db, ops, runner.Options{RuntimeRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close(context.Background()); service.Wait() })
	id := "run_00000000000000000000000000000001"
	tx, err := db.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	claim, err := ops.ClaimTx(t.Context(), tx, operations.Request{Principal: "admin", RequestID: "00000000000000000000000000000001", Key: "00000000000000000000000000000001", Intent: operations.Intent{Kind: "tasks.stop", ResourceType: "run", ResourceID: id, Options: json.RawMessage(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES(?,'Corrupt','echo','manual','unknown','2026-12-12T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_submissions VALUES('admin',?,?)", claim.Receipt.ID, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	handler := NewRouter("original-fault", time.Now(), authentication, ops, Services{Runner: service})
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/"+id+"/operation", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 503, "maintenance_required")
	if response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatal("corrupt binding became HTML", response.Header())
	}
}
