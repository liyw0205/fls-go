package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/runner"
)

func TestLogManagementSearchTailDeleteAndBusyGuard(t *testing.T) {
	command := "printf 'managed log line'"
	if runtime.GOOS == "windows" {
		command = "echo managed log line"
	}
	handler, service := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	response := authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", `{"name":"Log management task","command":"`+command+`"}`, writeHeaders(token, 401))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+task.ID+"/runs", `{"revision":1}`, writeHeaders(token, 402))
	assertAuthCode(t, response, 202, "")
	var submission struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submission); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !submission.Data.Run.SlotReleased {
		if time.Now().After(deadline) {
			t.Fatal("log management run did not finish")
		}
		time.Sleep(5 * time.Millisecond)
		run, err := service.Get(context.Background(), "admin", submission.Data.Run.ID)
		if err != nil {
			t.Fatal(err)
		}
		submission.Data.Run = run
	}
	logID := *submission.Data.Run.LogID
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/logs?q=management&page=1&page_size=20", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var listed struct {
		Data struct {
			Items []struct {
				ID        string `json:"id"`
				Version   string `json:"version"`
				Available bool   `json:"available"`
				Deletable bool   `json:"deletable"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil || listed.Data.Total != 1 || len(listed.Data.Items) != 1 {
		t.Fatal("log metadata search failed", response.Body, err)
	}
	item := listed.Data.Items[0]
	if item.ID != logID || !item.Available || !item.Deletable || len(item.Version) != 64 {
		t.Fatal("log metadata is not deletable or available", item)
	}
	response = authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/logs/"+logID+"/tail?lines=200", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), "managed log line") {
		t.Fatal("log tail omitted command output", response.Body)
	}
	deleteBody, _ := json.Marshal(map[string]string{"version": item.Version})
	deleteHeaders := writeHeaders(token, 403)
	deleteURL := "http://example.test/api/v1/logs/" + logID
	response = authRequest(t, handler, http.MethodDelete, deleteURL, string(deleteBody), deleteHeaders)
	assertAuthCode(t, response, 200, "")
	var deleted struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &deleted); err != nil || deleted.Data.Kind != "logs.delete" || deleted.Data.State != "succeeded" {
		t.Fatal("log deletion receipt missing", response.Body, err)
	}
	response = authRequest(t, handler, http.MethodDelete, deleteURL, string(deleteBody), deleteHeaders)
	assertAuthCode(t, response, 200, "")
	var replay struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &replay); err != nil || replay.Data.ID != deleted.Data.ID || replay.Data.State != "succeeded" {
		t.Fatal("log delete replay changed outcome", response.Body, err)
	}
	current, err := service.Get(context.Background(), "admin", submission.Data.Run.ID)
	if err != nil || current.LogID != nil {
		t.Fatal("deletion did not detach the history link", current.LogID, err)
	}

	longCommand := "while :; do sleep 1; done"
	if runtime.GOOS == "windows" {
		longCommand = "ping -t 127.0.0.1 > nul"
	}
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks", `{"name":"Active log task","command":"`+longCommand+`"}`, writeHeaders(token, 404))
	assertAuthCode(t, response, 201, "")
	_, activeTask := receiptTask(t, response.Body.Bytes())
	response = authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/tasks/"+activeTask.ID+"/runs", `{"revision":1}`, writeHeaders(token, 405))
	assertAuthCode(t, response, 202, "")
	var active struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &active); err != nil {
		t.Fatal(err)
	}
	response = authRequest(t, handler, http.MethodDelete, "http://example.test/api/v1/logs/"+*active.Data.Run.LogID, `{"version":"`+strings.Repeat("0", 64)+`"}`, writeHeaders(token, 406))
	assertAuthCode(t, response, 409, "log_busy")
	if _, err := service.Stop(context.Background(), operations.Request{Principal: "admin", RequestID: strings.Repeat("0", 32), Key: strings.Repeat("1", 32)}, active.Data.Run.ID); err != nil {
		t.Fatal("could not stop active log fixture", err)
	}
}

func TestLogRetentionPolicyUsesRevisionedOriginalReceipt(t *testing.T) {
	handler, _ := runsRouterFixture(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	url := "http://example.test/api/v1/logs/policy"
	response := authRequest(t, handler, http.MethodGet, url, "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, response, 200, "")
	var initial struct {
		Data struct {
			RetentionDays int     `json:"retention_days"`
			Revision      int64   `json:"revision"`
			UpdatedAt     *string `json:"updated_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &initial); err != nil || initial.Data.RetentionDays != 0 || initial.Data.Revision != 0 || initial.Data.UpdatedAt != nil {
		t.Fatal("new principal should have retention disabled", response.Body, err)
	}
	body := `{"retention_days":30,"revision":0}`
	headers := writeHeaders(token, 407)
	response = authRequest(t, handler, http.MethodPut, url, body, headers)
	assertAuthCode(t, response, 200, "")
	var updated struct {
		Data struct {
			Operation operations.Receipt `json:"operation"`
			Policy    struct {
				RetentionDays int   `json:"retention_days"`
				Revision      int64 `json:"revision"`
			} `json:"policy"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil || updated.Data.Operation.Kind != "logs.policy.update" || updated.Data.Operation.State != "succeeded" || updated.Data.Policy.RetentionDays != 30 || updated.Data.Policy.Revision != 1 {
		t.Fatal("retention policy write or receipt failed", response.Body, err)
	}
	receiptID := updated.Data.Operation.ID
	response = authRequest(t, handler, http.MethodPut, url, body, headers)
	assertAuthCode(t, response, 200, "")
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil || updated.Data.Operation.ID != receiptID {
		t.Fatal("retention policy replay changed the receipt", response.Body, err)
	}
	response = authRequest(t, handler, http.MethodPut, url, `{"retention_days":10,"revision":0}`, writeHeaders(token, 408))
	assertAuthCode(t, response, 409, "stale_revision")
}
