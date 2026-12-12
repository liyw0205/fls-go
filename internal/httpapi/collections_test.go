package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"fls-go/internal/tasks"
)

func TestCollectionsHTTPAuthenticationQueriesAndReadOnly(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	base := "http://example.test/api/v1/collections"
	at := "2026-12-12T00:00:00Z"
	if _, err := db.DB.Exec(`INSERT INTO collections(id,name,remark,created_at,updated_at) VALUES('legacy-collection','Synthetic collection','needle',?,?)`, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,collection_id,created_at,updated_at) VALUES('member','task','private command','legacy-collection',?,?)`, at, at); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{base, base + "/legacy-collection"} {
		assertAuthCode(t, authRequest(t, handler, "GET", path, "", nil), 401, "unauthenticated")
	}
	for _, mode := range []string{"bearer", "cookie"} {
		cookie, token, session := apiLoginTest(t, handler, mode)
		headers := map[string]string{"Authorization": "Bearer " + token}
		if mode == "cookie" {
			headers = map[string]string{"Cookie": cookie.String()}
		}
		response := authRequest(t, handler, "GET", base+"?q=needle&page=1&page_size=2", "", headers)
		assertAuthCode(t, response, 200, "")
		var page struct {
			Data tasks.CollectionPage `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.Data.Total != 1 || len(page.Data.Items) != 1 || page.Data.Items[0].TaskCount != 1 || page.Data.PageSize != 2 {
			t.Fatal("collection HTTP page drift", page, err, response.Body.String())
		}
		response = authRequest(t, handler, "GET", base+"/legacy-collection", "", headers)
		assertAuthCode(t, response, 200, "")
		var detail struct {
			Data tasks.Collection `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil || detail.Data != page.Data.Items[0] || strings.Contains(response.Body.String(), "private command") {
			t.Fatal("collection detail/count exposed member content", detail, err, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Request-ID") != "" {
			t.Fatal("collection read cache/identity drift", response.Header())
		}
		for _, query := range []string{"?page=0", "?page_size=101", "?q=one&q=two", "?principal=other", "?q=%zz", "?q=x;bad", "?q=%00", "?page=", "?q=" + strings.Repeat("x", 201)} {
			assertAuthCode(t, authRequest(t, handler, "GET", base+query, "", headers), 400, "invalid_request")
		}
		for _, query := range []string{"?", "?page=1", "?q=%zz"} {
			assertAuthCode(t, authRequest(t, handler, "GET", base+"/legacy-collection"+query, "", headers), 400, "invalid_request")
		}
		assertAuthCode(t, authRequest(t, handler, "GET", base+"/missing", "", headers), 404, "not_found")
		if mode == "cookie" {
			headers["Origin"], headers["X-CSRF-Token"] = "http://example.test", session.CSRFToken
		}
		for path, methods := range map[string][]string{base: {"PUT", "PATCH", "DELETE"}, base + "/legacy-collection": {"POST", "PATCH"}} {
			for _, method := range methods {
				assertAuthCode(t, authRequest(t, handler, method, path, `{}`, headers), 405, "method_not_allowed")
			}
		}
	}
	for _, table := range []string{"operations", "operation_events", "jobs"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("collection read created business work", table, count, err)
		}
	}
	var revision int
	var collection string
	if err := db.DB.QueryRow("SELECT revision,collection_id FROM tasks WHERE id='member'").Scan(&revision, &collection); err != nil || revision != 1 || collection != "legacy-collection" {
		t.Fatal("collection request changed membership", revision, collection, err)
	}
}

func TestCollectionsHTTPReadFailureRecovery(t *testing.T) {
	handler, db, _ := taskRouterTest(t, nil)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	headers := map[string]string{"Authorization": "Bearer " + token}
	at := "2026-12-12T00:00:00Z"
	if _, err := db.DB.Exec(`INSERT INTO collections(id,name,created_at,updated_at) VALUES('collection','Synthetic',?,?)`, at, at); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{"UPDATE collections SET updated_at='invalid'", "ALTER TABLE tasks RENAME TO collection_unavailable_tasks"} {
		if _, err := db.DB.Exec(mutation); err != nil {
			t.Fatal(err)
		}
		want := "maintenance_required"
		if strings.HasPrefix(mutation, "ALTER") {
			want = "storage_busy"
		}
		for _, path := range []string{"/api/v1/collections", "/api/v1/collections/collection"} {
			response := authRequest(t, handler, "GET", "http://example.test"+path, "", headers)
			assertAuthCode(t, response, http.StatusServiceUnavailable, want)
			if response.Header().Get("Retry-After") != "5" || response.Header().Get("Cache-Control") != "no-store" || strings.Contains(response.Body.String(), `"data"`) {
				t.Fatal("collection read failure looked like successful data", response.Header(), response.Body.String())
			}
		}
		if want == "maintenance_required" {
			if _, err := db.DB.Exec("UPDATE collections SET updated_at=?", at); err != nil {
				t.Fatal(err)
			}
		} else if _, err := db.DB.Exec("ALTER TABLE collection_unavailable_tasks RENAME TO tasks"); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/api/v1/collections", "/api/v1/collections/collection"} {
			assertAuthCode(t, authRequest(t, handler, "GET", "http://example.test"+path, "", headers), 200, "")
		}
	}
}
