package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func collectionReceipt(t *testing.T, data []byte) (operations.Receipt, tasks.Collection) {
	t.Helper()
	var body struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Collection tasks.Collection `json:"collection"`
	}
	if err := json.Unmarshal(body.Data.Result, &result); err != nil {
		t.Fatal(err)
	}
	return body.Data, result.Collection
}

func TestCollectionWritesHTTPConfirmedCRUDMembersAndOriginalReceipts(t *testing.T) {
	for _, mode := range []string{"bearer", "cookie"} {
		t.Run(mode, func(t *testing.T) {
			handler, db, _ := taskRouterTest(t, nil)
			base := "http://example.test/api/v1/collections"
			for _, route := range []struct{ method, path string }{{"POST", base}, {"PUT", base + "/missing"}, {"DELETE", base + "/missing"}, {"POST", base + "/missing/members"}, {"DELETE", base + "/missing/members"}} {
				assertAuthCode(t, authRequest(t, handler, route.method, route.path, `{}`, nil), 401, "unauthenticated")
			}
			cookie, token, session := apiLoginTest(t, handler, mode)
			headers := func(n int) map[string]string {
				h := writeHeaders(token, n)
				if mode == "cookie" {
					delete(h, "Authorization")
					h["Cookie"], h["X-CSRF-Token"] = cookie.String(), session.CSRFToken
				}
				return h
			}
			if mode == "cookie" {
				for _, origin := range []string{"", "http://hostile.test"} {
					h := headers(1)
					h["Origin"] = origin
					assertAuthCode(t, authRequest(t, handler, "POST", base, `{"name":"Collection"}`, h), 403, "csrf_failed")
				}
				h := headers(1)
				delete(h, "X-CSRF-Token")
				assertAuthCode(t, authRequest(t, handler, "POST", base, `{"name":"Collection"}`, h), 403, "csrf_failed")
			}
			call := func(method, path, body string, n, status int, code string) *httptest.ResponseRecorder {
				t.Helper()
				r := authRequest(t, handler, method, path, body, headers(n))
				assertAuthCode(t, r, status, code)
				return r
			}
			encode := func(value any) string {
				t.Helper()
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			preview := func(kind, id string, revision int64, options any) operations.Preview {
				t.Helper()
				input := map[string]any{"kind": kind, "options": options}
				if id != "" {
					input["targets"], input["revisions"] = []string{id}, map[string]int64{id: revision}
				}
				response := call("POST", "http://example.test/api/v1/operations/preview", encode(input), 90, 200, "")
				var payload struct {
					Data operations.Preview `json:"data"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.ConfirmationToken == "" {
					t.Fatal("missing collection preview", response.Body.String(), err)
				}
				return payload.Data
			}
			p := preview("collections.create", "", 0, tasks.CollectionInput{Name: "Collection", Remark: "Initial"})
			r := call("POST", base, encode(map[string]any{"name": "Collection", "remark": "Initial", "confirmation_token": p.ConfirmationToken}), 1, 201, "")
			created, collection := collectionReceipt(t, r.Body.Bytes())
			if collection.Revision != 1 || created.IntentHash != p.IntentHash || r.Header().Get("X-Request-ID") != fmt.Sprintf("%032x", 1) {
				t.Fatal("collection create/preview drift", r.Body.String())
			}
			_, a := receiptTask(t, call("POST", "http://example.test/api/v1/tasks", `{"name":"A","command":"echo private-a","env":{"TOKEN":"synthetic-private"}}`, 2, 201, "").Body.Bytes())
			_, b := receiptTask(t, call("POST", "http://example.test/api/v1/tasks", `{"name":"B","command":"true"}`, 3, 201, "").Body.Bytes())
			_, foreign := collectionReceipt(t, call("POST", base, `{"name":"Foreign"}`, 4, 201, "").Body.Bytes())
			_, otherTask := receiptTask(t, call("POST", "http://example.test/api/v1/tasks", encode(map[string]any{"name": "Foreign task", "command": "true", "collection_id": foreign.ID}), 5, 201, "").Body.Bytes())
			path := base + "/" + collection.ID
			p = preview("collections.update", collection.ID, 1, tasks.CollectionInput{Name: "Renamed", Remark: "Updated"})
			_, updated := collectionReceipt(t, call("PUT", path, encode(map[string]any{"name": "Renamed", "remark": "Updated", "revision": 1, "confirmation_token": p.ConfirmationToken}), 6, 200, "").Body.Bytes())
			if updated.Name != "Renamed" || updated.Revision != 2 {
				t.Fatal(updated)
			}
			memberInput := func(ids []string, revisions map[string]int64, revision int64) map[string]any {
				return map[string]any{"task_ids": ids, "task_revisions": revisions, "revision": revision}
			}
			call("POST", path+"/members", encode(memberInput([]string{a.ID, otherTask.ID}, map[string]int64{a.ID: 1, otherTask.ID: 1}, 2)), 7, 409, "collection_conflict")
			call("GET", "http://example.test/api/v1/operations/by-request/"+fmt.Sprintf("%032x", 7), "", 90, 404, "not_found")
			input := tasks.CollectionMembers{TaskIDs: []string{b.ID, a.ID}, TaskRevisions: map[string]int64{a.ID: 1, b.ID: 1}}
			p = preview("collections.members.add", collection.ID, 2, input)
			body := memberInput(input.TaskIDs, input.TaskRevisions, 2)
			body["confirmation_token"] = p.ConfirmationToken
			original, added := collectionReceipt(t, call("POST", path+"/members", encode(body), 7, 200, "").Body.Bytes())
			if added.Revision != 4 || added.TaskCount != 2 || original.IntentHash != p.IntentHash || bytes.Contains(original.Result, []byte("private-a")) || bytes.Contains(original.Result, []byte("synthetic-private")) {
				t.Fatal("member transaction/preview leaked or drifted", original, added)
			}
			replay, _ := collectionReceipt(t, call("POST", path+"/members", encode(body), 7, 200, "").Body.Bytes())
			if replay.ID != original.ID || !bytes.Equal(replay.Result, original.Result) {
				t.Fatal("membership replay changed original result")
			}
			call("PUT", path, `{"name":"Stale","revision":2}`, 8, 409, "stale_revision")
			call("POST", path+"/members", encode(memberInput([]string{a.ID}, map[string]int64{a.ID: 1}, 4)), 8, 409, "stale_revision")
			call("DELETE", path+"/members", encode(memberInput([]string{otherTask.ID}, map[string]int64{otherTask.ID: 1}, 4)), 8, 409, "collection_conflict")
			input.TaskRevisions[a.ID], input.TaskRevisions[b.ID] = 2, 2
			p = preview("collections.members.remove", collection.ID, 4, input)
			body = memberInput(input.TaskIDs, input.TaskRevisions, 4)
			body["confirmation_token"] = p.ConfirmationToken
			_, removed := collectionReceipt(t, call("DELETE", path+"/members", encode(body), 8, 200, "").Body.Bytes())
			if removed.Revision != 6 || removed.TaskCount != 0 {
				t.Fatal(removed)
			}
			p = preview("collections.delete", collection.ID, 6, struct{}{})
			r = call("DELETE", path, encode(map[string]any{"revision": 6, "confirmation_token": p.ConfirmationToken}), 9, 200, "")
			deleted, _ := collectionReceipt(t, r.Body.Bytes())
			call("GET", path, "", 90, 404, "not_found")
			r = call("GET", "http://example.test/api/v1/operations/by-request/"+fmt.Sprintf("%032x", 7), "", 90, 200, "")
			replayed, historical := collectionReceipt(t, r.Body.Bytes())
			if replayed.ID != original.ID || historical.Revision != 4 || historical.TaskCount != 2 || !bytes.Equal(replayed.Result, original.Result) || deleted.IntentHash != p.IntentHash {
				t.Fatal("read-back replaced original membership with current state", r.Body.String())
			}
			var jobs int
			if err := db.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&jobs); err != nil || jobs != 0 {
				t.Fatal("atomic collection mutations created jobs", jobs, err)
			}
		})
	}
}

func TestCollectionWritesHTTPRejectMalformedRequestsWithoutReceipts(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	base := "http://example.test/api/v1/collections"
	for _, body := range []string{`{}`, `{"name":null}`, `{"name":""}`, `{"name":"n","extra":true}`, `{"name":"n","name":"other"}`, `{"name":"n"} {}`, `[]`, `{"name":"n","remark":12}`, `{"name":"` + strings.Repeat("x", 201) + `"}`} {
		assertAuthCode(t, authRequest(t, handler, "POST", base, body, writeHeaders(token, 1)), 400, "invalid_request")
	}
	for _, route := range []struct{ method, path, body string }{
		{"POST", base + "?", `{"name":"n"}`},
		{"PUT", base + "/missing", `{"name":"n"}`},
		{"DELETE", base + "/missing", `{"revision":0}`},
		{"POST", base + "/missing/members", `{"revision":1,"task_ids":[],"task_revisions":{}}`},
		{"DELETE", base + "/missing/members", `{"revision":1,"task_ids":["a","a"],"task_revisions":{"a":1}}`},
		{"POST", base + "/missing/members", `{"revision":1,"task_ids":["a"],"task_revisions":{"a":1,"b":1}}`},
	} {
		assertAuthCode(t, authRequest(t, handler, route.method, route.path, route.body, writeHeaders(token, 1)), 400, "invalid_request")
	}
	assertAuthCode(t, authRequest(t, handler, "POST", base, `{"name":"n"}`, map[string]string{"Authorization": "Bearer " + token}), 400, "invalid_request_id")
	h := writeHeaders(token, 1)
	h["Content-Type"] = "text/plain"
	assertAuthCode(t, authRequest(t, handler, "POST", base, `{"name":"n"}`, h), 400, "invalid_request")
	assertAuthCode(t, authRequest(t, handler, "POST", base, `{"name":"`+strings.Repeat("x", operations.MaxJSON)+`"}`, writeHeaders(token, 1)), 413, "body_too_large")
	for _, table := range []string{"collections", "operations", "operation_events", "operation_confirmations"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("invalid collection write retained business state", table, count, err)
		}
	}
}
