package httpapi

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

func TestRunHistoryHTTPAuthenticationValidationAndDeletion(t *testing.T) {
	handler, service := runsRouterFixture(t)
	for _, path := range []string{"/api/v1/runs", "/api/v1/runs/export"} {
		assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test"+path, "", nil), 401, "unauthenticated")
	}
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	assertAuthCode(t, authRequest(t, handler, http.MethodGet, "http://example.test/api/v1/runs/missing", "", headers), 400, "invalid_request")
	for _, query := range []string{"page=0", "page=1000001", "page_size=101", "q=" + strings.Repeat("x", 201), "q=%00", "q=%FF", "status=made_up", "source=made_up", "task_id=%00", "slot_released=1", "slot_released=", "q=x&q=y", "extra=1", "q=%zz", "page=1;status=success"} {
		for _, path := range []string{"/api/v1/runs", "/api/v1/runs/export"} {
			assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test"+path+"?"+query, "", headers), 400, "invalid_request")
		}
	}
	for _, query := range []string{"page=1", "page_size=20"} {
		assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/runs/export?"+query, "", headers), 400, "invalid_request")
	}
	response := authRequest(t, handler, "POST", "http://example.test/api/v1/tasks", `{"name":"=history,\"name\"","command":"echo history-fixture"}`, writeHeaders(token, 9901))
	assertAuthCode(t, response, 201, "")
	_, task := receiptTask(t, response.Body.Bytes())
	response = authRequest(t, handler, "POST", "http://example.test/api/v1/tasks/"+task.ID+"/runs", `{"revision":1}`, writeHeaders(token, 9902))
	assertAuthCode(t, response, 202, "")
	var submitted struct {
		Data runner.Submission `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, err := service.Get(t.Context(), "admin", submitted.Data.Run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.SlotReleased {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("history HTTP fixture did not finish", run)
		}
		time.Sleep(5 * time.Millisecond)
	}
	response = authRequest(t, handler, "DELETE", "http://example.test/api/v1/tasks/"+task.ID, `{"revision":1}`, writeHeaders(token, 9903))
	assertAuthCode(t, response, 200, "")
	cookie, _, _ := apiLoginTest(t, handler, "cookie")
	for _, transport := range []map[string]string{headers, {"Cookie": cookie.String()}} {
		response = authRequest(t, handler, "GET", "http://example.test/api/v1/runs?q=history-fixture&source=manual&status=success&slot_released=true", "", transport)
		assertAuthCode(t, response, 200, "")
		var payload struct {
			Data runner.Page `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.Total != 1 || len(payload.Data.Items) != 1 || payload.Data.Items[0].ID != submitted.Data.Run.ID || payload.Data.Items[0].TaskID != nil || payload.Data.Items[0].TaskName != task.Name || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("history lost deleted task snapshot", err, response.Body.String())
		}
		response = authRequest(t, handler, "GET", "http://example.test/api/v1/runs/export?q=history-fixture&source=manual&status=success&slot_released=true", "", transport)
		if response.Code != 200 || response.Header().Get("Content-Type") != "text/csv; charset=utf-8" || !strings.Contains(response.Header().Get("Content-Disposition"), "attachment") || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("CSV response headers drift", response.Code, response.Header())
		}
		rows, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
		if err != nil || len(rows) != 2 || len(rows[0]) != 25 || rows[1][0] != submitted.Data.Run.ID || rows[1][1] != "" || rows[1][2] != "'"+task.Name {
			t.Fatal("CSV filters/snapshot/formula drift", rows, err)
		}
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/runs?task_id=missing", "", headers)
	assertAuthCode(t, response, 200, "")
	if !strings.Contains(response.Body.String(), `"items":[]`) || !strings.Contains(response.Body.String(), `"total":0`) {
		t.Fatal("empty history is not a JSON page", response.Body.String())
	}
	response = authRequest(t, handler, "GET", "http://example.test/api/v1/runs/export?task_id=missing", "", headers)
	rows, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
	if response.Code != 200 || err != nil || len(rows) != 1 || len(rows[0]) != 25 {
		t.Fatal("empty CSV must still contain a header", response.Code, rows, err)
	}
	assertAuthCode(t, authRequest(t, handler, http.MethodPost, "http://example.test/api/v1/runs/export", "", headers), 405, "method_not_allowed")
}

func TestRunHistoryHTTPExportFaultsNeverLookSuccessful(t *testing.T) {
	for _, midstream := range []bool{false, true} {
		t.Run(fmt.Sprintf("midstream=%t", midstream), func(t *testing.T) {
			root := t.TempDir()
			database, err := store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { database.Close() })
			authentication, err := auth.New(t.Context(), database, root)
			if err != nil {
				t.Fatal(err)
			}
			if err := authentication.SetupAccount(t.Context(), "admin", apiCredential); err != nil {
				t.Fatal(err)
			}
			ops := operations.New(database)
			service, err := runner.NewService(database, ops, runner.Options{RuntimeRoot: root})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { service.Close(context.Background()); service.Wait() })
			tx, err := database.DB.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			count := 1
			if midstream {
				count = 2
			}
			for i := 1; i <= count; i++ {
				id, op := fmt.Sprintf("run_%032x", i), fmt.Sprintf("op_%032x", i)
				at := fmt.Sprintf("2026-12-12T00:00:0%dZ", i)
				if _, err := tx.Exec(`INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,version,created_at,updated_at) VALUES(?,'admin',?,'tasks.run','run',?,?,'succeeded',?,?,?)`, op, fmt.Sprintf("%032x", i), id, strings.Repeat("a", 64), strings.Repeat("a", 64), at, at); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,created_at) VALUES(?,'fault fixture',?,'manual','success',1,?)`, id, strings.Repeat("x", 32768), at); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec("INSERT INTO run_submissions VALUES('admin',?,?)", op, id); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec("UPDATE runs SET start_at='invalid' WHERE id=?", fmt.Sprintf("run_%032x", 1)); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			handler := NewRouter("history-fault", time.Now(), authentication, ops, Services{Runner: service})
			_, token, _ := apiLoginTest(t, handler, "bearer")
			headers := map[string]string{"Authorization": "Bearer " + token}
			assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test/api/v1/runs", "", headers), 503, "maintenance_required")
			if !midstream {
				response := authRequest(t, handler, "GET", "http://example.test/api/v1/runs/export", "", headers)
				assertAuthCode(t, response, 503, "maintenance_required")
				if response.Header().Get("Content-Type") != "application/json; charset=utf-8" || response.Header().Get("Content-Disposition") != "" {
					t.Fatal("first-record fault was turned into CSV", response.Header())
				}
			} else {
				response := httptest.NewRecorder()
				request := httptest.NewRequest("GET", "http://example.test/api/v1/runs/export", nil)
				request.Header.Set("Authorization", "Bearer "+token)
				func() {
					defer func() {
						if value := recover(); value != http.ErrAbortHandler {
							t.Fatal("midstream fault did not abort HTTP", value)
						}
					}()
					handler.ServeHTTP(response, request)
				}()
				if response.Code != 200 || !strings.HasPrefix(response.Body.String(), "id,task_id,task_name,") {
					t.Fatal("fixture failed before streaming started", response.Code, response.Header())
				}
				server := httptest.NewServer(handler)
				t.Cleanup(server.Close)
				request, err := http.NewRequest("GET", server.URL+"/api/v1/runs/export", nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+token)
				client := server.Client()
				client.Timeout = 5 * time.Second
				transfer, err := client.Do(request)
				if err != nil {
					t.Fatal("fixture did not transfer CSV headers", err)
				}
				data, readErr := io.ReadAll(transfer.Body)
				transfer.Body.Close()
				if transfer.StatusCode != 200 || readErr == nil || !strings.HasPrefix(string(data), "id,task_id,task_name,") {
					t.Fatal("truncated network download looked successful", transfer.StatusCode, readErr, len(data))
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if _, err := database.DB.ExecContext(ctx, "UPDATE runs SET start_at=NULL"); err != nil {
				t.Fatal("failed export retained its transaction", err)
			}
			response := authRequest(t, handler, "GET", "http://example.test/api/v1/runs/export", "", headers)
			rows, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
			if response.Code != 200 || err != nil || len(rows) != count+1 {
				t.Fatal("export failed to recover after repair", response.Code, err, len(rows))
			}
		})
	}
}
