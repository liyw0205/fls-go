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
	"fls-go/internal/store"
	"fls-go/internal/video"
)

func videoRouterTest(t *testing.T) http.Handler {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	account, err := auth.New(context.Background(), database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = account.SetupAccount(context.Background(), "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	ops := operations.New(database)
	return NewRouter("video-test", time.Now(), account, ops, Services{Video: video.New(database, ops)})
}

func TestVideoCookieAndBearerContract(t *testing.T) {
	handler := videoRouterTest(t)
	for _, path := range []string{"/api/v1/video/sources", "/api/v1/video/favorites"} {
		w := authRequest(t, handler, "GET", "http://example.test"+path, "", nil)
		assertAuthCode(t, w, 401, "unauthenticated")
	}
	cookie, _, session := apiLoginTest(t, handler, "cookie")
	_, token, _ := apiLoginTest(t, handler, "bearer")
	w := authRequest(t, handler, "GET", "http://example.test/api/v1/video/sources", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, w, 200, "")
	if !strings.Contains(w.Body.String(), `"remote_sync":false`) {
		t.Fatal("source capability drift")
	}
	headers := writeHeaders(token, 801)
	body := `{"source_id":"missav","url":"https://missav.ai/synthetic-cookie-page","title":"面板收藏"}`
	delete(headers, "Authorization")
	headers["Cookie"] = cookie.String()
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/video/favorites", body, headers)
	assertAuthCode(t, w, 403, "csrf_failed")
	headers["X-CSRF-Token"] = session.CSRFToken
	w = authRequest(t, handler, "POST", "http://example.test/api/v1/video/favorites", body, headers)
	assertAuthCode(t, w, 201, "")
	var result struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	var favorite struct {
		Favorite video.Favorite `json:"favorite"`
	}
	if err := json.Unmarshal(result.Data.Result, &favorite); err != nil {
		t.Fatal(err)
	}
	id := favorite.Favorite.ID
	w = authRequest(t, handler, "PUT", "http://example.test/api/v1/video/favorites/"+id, `{"title":"edited","revision":1}`, writeHeaders(token, 802))
	assertAuthCode(t, w, 200, "")
	w = authRequest(t, handler, "DELETE", "http://example.test/api/v1/video/favorites/"+id, `{"revision":1}`, writeHeaders(token, 803))
	assertAuthCode(t, w, 409, "stale_revision")
	w = authRequest(t, handler, "GET", "http://example.test/api/v1/video/favorites?page=1&page_size=20&q=edited", "", writeHeaders(token, 804))
	assertAuthCode(t, w, 200, "")
	if !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatal(w.Body.String())
	}
	w = authRequest(t, handler, "DELETE", "http://example.test/api/v1/video/favorites/"+id, `{"revision":2}`, writeHeaders(token, 805))
	assertAuthCode(t, w, 200, "")
	w = authRequest(t, handler, "GET", "http://example.test/api/v1/operations/by-request/"+headers["X-Request-ID"], "", writeHeaders(token, 806))
	assertAuthCode(t, w, 200, "")
	if !strings.Contains(w.Body.String(), `"revision":1`) {
		t.Fatal("original result drift")
	}
}

func TestVideoStrictInputsAndSPA(t *testing.T) {
	handler := videoRouterTest(t)
	_, token, _ := apiLoginTest(t, handler, "bearer")
	for _, body := range []string{`{"source_id":"missav","url":"https://missav.ai/test","title":"ok","password":"secret"}`, `{"source_id":"missav","url":"https://evil.test/test","title":"ok"}`, `{"source_id":"missav","url":"https://missav.ai/login","title":"ok"}`, `{"source_id":"missav","url":"https://missav.ai/test","title":"first","title":"second"}`} {
		w := authRequest(t, handler, "POST", "http://example.test/api/v1/video/favorites", body, writeHeaders(token, 901))
		assertAuthCode(t, w, 400, "invalid_request")
	}
	w := authRequest(t, handler, "POST", "http://example.test/api/v1/video/favorites", `{}`, map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, w, 400, "invalid_request_id")
	for _, query := range []string{"page=0", "page_size=101", "q=a&q=b", "unknown=yes"} {
		w = authRequest(t, handler, "GET", "http://example.test/api/v1/video/favorites?"+query, "", writeHeaders(token, 902))
		assertAuthCode(t, w, 400, "invalid_request")
	}
	w = authRequest(t, handler, "GET", "http://example.test/videos", "", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<html") {
		t.Fatal("SPA path missing", w.Code)
	}
}
