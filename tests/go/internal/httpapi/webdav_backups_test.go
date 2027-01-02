package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

// webdavStub is an in-memory WebDAV server for the HTTP contract tests.
type webdavStub struct {
	mu       sync.Mutex
	files    map[string][]byte
	dirs     map[string]bool
	username string
	password string
	server   *httptest.Server
}

func newWebDAVStub(t *testing.T, username, password string) *webdavStub {
	t.Helper()
	s := &webdavStub{files: map[string][]byte{}, dirs: map[string]bool{"/dav": true, "/dav/dest": true}, username: username, password: password}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

func (s *webdavStub) serve(w http.ResponseWriter, r *http.Request) {
	if s.username != "" || s.password != "" {
		user, pass, ok := r.BasicAuth()
		if !ok || user != s.username || pass != s.password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	switch r.Method {
	case "MKCOL":
		s.mu.Lock()
		if s.dirs[r.URL.Path] {
			w.WriteHeader(http.StatusMethodNotAllowed)
		} else {
			s.dirs[r.URL.Path] = true
			w.WriteHeader(http.StatusCreated)
		}
		s.mu.Unlock()
	case "PUT":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.mu.Lock()
		s.files[r.URL.Path] = body
		s.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	case "GET":
		s.mu.Lock()
		content, ok := s.files[r.URL.Path]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", itoa(len(content)))
		_, _ = w.Write(content)
	case "HEAD":
		s.mu.Lock()
		content, ok := s.files[r.URL.Path]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", itoa(len(content)))
		w.WriteHeader(http.StatusOK)
	case "DELETE":
		s.mu.Lock()
		_, ok := s.files[r.URL.Path]
		delete(s.files, r.URL.Path)
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		dir := strings.TrimSuffix(r.URL.Path, "/")
		s.mu.Lock()
		exists := s.dirs[dir]
		var names []string
		if exists {
			for file := range s.files {
				if strings.HasPrefix(file, dir+"/") && !strings.Contains(strings.TrimPrefix(file, dir+"/"), "/") {
					names = append(names, strings.TrimPrefix(file, dir+"/"))
				}
			}
		}
		s.mu.Unlock()
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(207)
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
		b.WriteString("<D:response><D:href>" + dir + "/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
		for _, name := range names {
			b.WriteString("<D:response><D:href>" + dir + "/" + name + "</D:href><D:propstat><D:prop><D:resourcetype/><D:getcontentlength>" + itoa(len(s.files[dir+"/"+name])) + "</D:getcontentlength><D:getlastmodified>" + time.Now().UTC().Format(http.TimeFormat) + "</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
		}
		b.WriteString("</D:multistatus>")
		_, _ = w.Write([]byte(b.String()))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

type webdavHTTPFixture struct {
	handler  http.Handler
	service  *backupweb.Service
	database *store.Store
	root     string
	remote   *webdavStub
}

func newWebDAVHTTPFixture(t *testing.T) webdavHTTPFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	account, err := auth.New(ctx, database, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.SetupAccount(ctx, "admin", apiCredential); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	for _, dir := range []string{"scripts", "log"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "backup-test.py"), []byte("print('ok')"), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := backupweb.New(root, receipts)
	if err != nil {
		t.Fatal(err)
	}
	service.AttachWebDAV(database, nil)
	t.Cleanup(service.Close)
	return webdavHTTPFixture{
		handler: NewRouter("webdav-test", time.Now(), account, receipts, Services{Backup: service}),
		service: service, database: database, root: root,
		remote: newWebDAVStub(t, "alice", "synthetic-webdav-password"),
	}
}

func TestWebDAVBackupHTTPRequiresSessionAndCSRF(t *testing.T) {
	f := newWebDAVHTTPFixture(t)
	base := "http://example.test/api/v1/backups/webdav"

	// 未认证一律 401。
	for _, request := range []struct{ method, path, body string }{
		{"GET", base, ""},
		{"GET", base + "/schedule", ""},
		{"PUT", base + "/schedule", `{}`},
		{"PUT", base, `{"endpoint":"https://dav.test","revision":0}`},
		{"GET", base + "/files", ""},
		{"POST", base + "/test", `{}`},
		{"POST", base + "/push", `{"create":true,"contents":["scripts"]}`},
		{"POST", base + "/restore", `{"name":"backup-20260101-000000-00000000.zip","contents":["scripts"]}`},
		{"POST", base + "/delete", `{"name":"backup-20260101-000000-00000000.zip"}`},
	} {
		response := authRequest(t, f.handler, request.method, request.path, request.body, nil)
		assertAuthCode(t, response, http.StatusUnauthorized, "")
	}

	// Cookie 会话的写请求必须带 CSRF；缺少时直接 403，Bearer 才免 CSRF。
	cookie, _, _ := apiLoginTest(t, f.handler, "cookie")
	missing := authRequest(t, f.handler, "PUT", base, `{"endpoint":"https://dav.test","revision":0}`, map[string]string{"Cookie": cookie.String(), "Origin": "http://example.test", "X-Request-ID": strings.Repeat("a", 32), "Idempotency-Key": strings.Repeat("b", 32)})
	if missing.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF accepted: %d %s", missing.Code, missing.Body)
	}
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	// GET 配置无需 CSRF。
	read := map[string]string{"Authorization": "Bearer " + token}
	initial := authRequest(t, f.handler, "GET", base, "", read)
	assertAuthCode(t, initial, http.StatusOK, "")
	var initialBody struct {
		Data backupweb.WebDAVConfig `json:"data"`
	}
	if err := json.Unmarshal(initial.Body.Bytes(), &initialBody); err != nil || initialBody.Data.PasswordSet || initialBody.Data.Revision != 0 {
		t.Fatalf("unexpected initial config response: %s", initial.Body)
	}
}

func TestWebDAVBackupHTTPPushListAndRestore(t *testing.T) {
	f := newWebDAVHTTPFixture(t)
	_, token, _ := apiLoginTest(t, f.handler, "bearer")
	base := "http://example.test/api/v1/backups/webdav"
	save := `{"endpoint":"` + f.remote.server.URL + `/dav","directory":"dest","username":"alice","password":"synthetic-webdav-password","enabled":true,"revision":0}`
	response := authRequest(t, f.handler, "PUT", base, save, writeHeaders(token, 3001))
	assertAuthCode(t, response, http.StatusOK, "")
	const plan = `{"enabled":true,"daily_at":"22:45","keep_count":4,"revision":0}`
	scheduleHeaders := writeHeaders(token, 3051)
	scheduleWrite := authRequest(t, f.handler, "PUT", base+"/schedule", plan, scheduleHeaders)
	assertAuthCode(t, scheduleWrite, 200, "")
	scheduleReplay := authRequest(t, f.handler, "PUT", base+"/schedule", plan, scheduleHeaders)
	assertAuthCode(t, scheduleReplay, 200, "")
	if scheduleReplay.Body.String() != scheduleWrite.Body.String() {
		t.Fatal("schedule replay changed original receipt")
	}
	assertAuthCode(t, authRequest(t, f.handler, "PUT", base+"/schedule", plan, writeHeaders(token, 3052)), 409, "")
	schedule := authRequest(t, f.handler, "GET", base+"/schedule", "", map[string]string{"Authorization": "Bearer " + token})
	assertAuthCode(t, schedule, 200, "")
	if !strings.Contains(schedule.Body.String(), `"daily_at":"22:45"`) || !strings.Contains(schedule.Body.String(), `"keep_count":4`) || schedule.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(schedule.Body.String())
	}
	if !strings.Contains(scheduleWrite.Body.String(), `"receipt":{"id":"op_`) {
		t.Fatal("schedule response omitted the original receipt", scheduleWrite.Body.String())
	}
	var config struct {
		Data backupweb.WebDAVConfig `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil || !config.Data.PasswordSet || config.Data.Revision != 1 || strings.Contains(response.Body.String(), "synthetic-webdav-password") {
		t.Fatalf("unexpected save response: %s (%v)", response.Body, err)
	}
	// 重复的旧 revision 被拒绝为 stale_revision。
	stale := authRequest(t, f.handler, "PUT", base, strings.Replace(save, `"revision":0`, `"revision":0`, 1), writeHeaders(token, 3002))
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale revision accepted: %d %s", stale.Code, stale.Body)
	}

	// 测试连接：密码错误时仍然 200，但 data.ok=false。
	wrong := `{"endpoint":"` + f.remote.server.URL + `/dav","directory":"dest","username":"alice","password":"wrong","enabled":true,"revision":1}`
	testResponse := authRequest(t, f.handler, "POST", base+"/test", wrong, writeHeaders(token, 3003))
	assertAuthCode(t, testResponse, http.StatusOK, "")
	var testBody struct {
		Data backupweb.WebDAVTest `json:"data"`
	}
	if err := json.Unmarshal(testResponse.Body.Bytes(), &testBody); err != nil || testBody.Data.OK || testBody.Data.Code != "auth_failed" {
		t.Fatalf("wrong password not classified: %s", testResponse.Body)
	}
	// 空对象测试已保存配置（会带上正确密码）。
	testSaved := authRequest(t, f.handler, "POST", base+"/test", `{}`, writeHeaders(token, 3004))
	assertAuthCode(t, testSaved, http.StatusOK, "")
	if err := json.Unmarshal(testSaved.Body.Bytes(), &testBody); err != nil || !testBody.Data.OK {
		t.Fatalf("saved config test failed: %s", testSaved.Body)
	}

	// 新建并推送。
	push := authRequest(t, f.handler, "POST", base+"/push", `{"create":true,"contents":["scripts"]}`, writeHeaders(token, 3005))
	assertAuthCode(t, push, http.StatusCreated, "")
	var pushBody struct {
		Data struct {
			File  backupweb.WebDAVFile      `json:"file"`
			Local *store.BusinessBackupFile `json:"local"`
		} `json:"data"`
	}
	if err := json.Unmarshal(push.Body.Bytes(), &pushBody); err != nil || pushBody.Data.File.Name == "" || pushBody.Data.Local == nil || pushBody.Data.File.Size != pushBody.Data.Local.Size {
		t.Fatalf("unexpected push response: %s", push.Body)
	}
	archive := pushBody.Data.File.Name

	// 远端列表。
	list := authRequest(t, f.handler, "GET", base+"/files", "", readHeaders(token))
	assertAuthCode(t, list, http.StatusOK, "")
	if !strings.Contains(list.Body.String(), archive) {
		t.Fatalf("remote list missing archive: %s", list.Body)
	}

	// 从 WebDAV 恢复：路由必须命中 webdav/restore 而不是 /backups/{name}/restore。
	restoreURL := base + "/restore"
	body, _ := json.Marshal(map[string]any{"name": archive, "contents": []string{"scripts"}})
	restore := authRequest(t, f.handler, "POST", restoreURL, string(body), writeHeaders(token, 3006))
	assertAuthCode(t, restore, http.StatusAccepted, "")
	var receipt struct {
		Data operations.Receipt `json:"data"`
	}
	if err := json.Unmarshal(restore.Body.Bytes(), &receipt); err != nil || receipt.Data.State != "running" || receipt.Data.Code != "restore_restart" {
		t.Fatalf("restore receipt unexpected: %s", restore.Body)
	}
	if pending, err := store.LoadPendingBusinessRestore(context.Background(), f.root); err != nil || pending == nil {
		t.Fatalf("restore not staged: %+v (%v)", pending, err)
	}

	// 删除远端文件。
	del := authRequest(t, f.handler, "POST", base+"/delete", `{"name":"`+archive+`"}`, writeHeaders(token, 3007))
	assertAuthCode(t, del, http.StatusOK, "")
	// 本地副本仍在，且再次恢复找不到远端文件返回 404。
	missing := authRequest(t, f.handler, "POST", base+"/restore", `{"name":"backup-20260101-000000-00000000.zip","contents":["scripts"]}`, writeHeaders(token, 3008))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing remote archive not 404: %d %s", missing.Code, missing.Body)
	}
}

func readHeaders(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}
