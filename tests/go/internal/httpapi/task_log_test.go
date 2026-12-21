package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"fls-go/internal/runner"
)

func TestTaskLogCompatibilityAuthenticationAndTail(t *testing.T) {
	handler, service := runsRouterFixture(t)
	response := authRequest(t, handler, http.MethodGet, "http://example.test/log/task_"+strings.Repeat("a", 32), "", nil)
	assertAuthCode(t, response, 401, "")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", `{"name":"Task log","command":"printf 'first\\nlast\\n'"}`, writeHeaders(token, 980))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	path := "http://example.test/log/" + task.ID
	response = authRequest(t, handler, http.MethodGet, path, "", headers)
	assertAuthCode(t, response, 404, "not_found")
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/runs", `{"revision":1}`, writeHeaders(token, 981))
	assertAuthCode(t, response, 202, "")
	var submitted struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, err := service.Get(context.Background(), "admin", submitted.Data.Run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.SlotReleased {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish", run)
		}
		time.Sleep(10 * time.Millisecond)
	}
	response = authRequest(t, handler, http.MethodGet, path+"?lines=1", "", headers)
	assertAuthCode(t, response, 200, "")
	var tail struct {
		Data struct {
			Run runner.Run `json:"run"`
			Log string     `json:"log"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &tail); err != nil {
		t.Fatal(err)
	}
	if tail.Data.Run.ID != submitted.Data.Run.ID || strings.Contains(tail.Data.Log, "\n") || tail.Data.Log == "" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid tail", response.Body.String())
	}
	for _, query := range []string{"?", "?lines=0", "?lines=1201", "?lines=x", "?lines=1&lines=2", "?unknown=1", "?lines=1&unknown=1", "?lines=%zz"} {
		response = authRequest(t, handler, http.MethodGet, path+query, "", headers)
		assertAuthCode(t, response, 400, "invalid_request")
	}
	if _, _, err := service.TailTaskLog(context.Background(), "another-user", task.ID, 400); err == nil {
		t.Fatal("another principal could read task log")
	}
}
