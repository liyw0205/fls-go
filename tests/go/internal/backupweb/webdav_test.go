package backupweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/webdav"
)

// fakeDAV is a minimal in-memory WebDAV server: enough of PROPFIND/MKCOL/
// PUT/GET/HEAD/DELETE for the backup client, plus Basic authentication.
type fakeDAV struct {
	mu         sync.Mutex
	files      map[string][]byte
	modified   map[string]time.Time
	dirs       map[string]bool
	username   string
	password   string
	mkcol      int
	failPut    bool
	corruptPut bool
	closed     bool
	server     *httptest.Server
}

func newFakeDAV(t *testing.T, username, password string) *fakeDAV {
	t.Helper()
	dav := &fakeDAV{files: map[string][]byte{}, modified: map[string]time.Time{}, dirs: map[string]bool{"/dav": true, "/dav/backups": true}, username: username, password: password}
	dav.server = httptest.NewServer(http.HandlerFunc(dav.serve))
	t.Cleanup(dav.server.Close)
	return dav
}

func (d *fakeDAV) serve(w http.ResponseWriter, r *http.Request) {
	if d.username != "" || d.password != "" {
		user, pass, ok := r.BasicAuth()
		if !ok || user != d.username || pass != d.password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	path := r.URL.Path
	switch r.Method {
	case "MKCOL":
		d.mu.Lock()
		if d.dirs[path] {
			w.WriteHeader(http.StatusMethodNotAllowed)
		} else {
			d.dirs[path] = true
			d.mkcol++
			w.WriteHeader(http.StatusCreated)
		}
		d.mu.Unlock()
	case "PUT":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.failPut {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !d.dirs[filepathDir(path)] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if d.corruptPut && len(body) > 0 {
			body[0] ^= 1
		}
		d.files[path] = body
		d.modified[path] = time.Now().UTC()
		w.WriteHeader(http.StatusCreated)
	case "GET":
		d.mu.Lock()
		content, ok := d.files[path]
		modified := d.modified[path]
		d.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.Header().Set("Last-Modified", modified.UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
	case "HEAD":
		d.mu.Lock()
		content, ok := d.files[path]
		modified := d.modified[path]
		d.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.Header().Set("Last-Modified", modified.UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	case "DELETE":
		d.mu.Lock()
		_, ok := d.files[path]
		delete(d.files, path)
		d.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		dir := strings.TrimSuffix(path, "/")
		d.mu.Lock()
		exists := d.dirs[dir]
		type item struct {
			name     string
			size     int
			modified time.Time
			isDir    bool
		}
		var entries []item
		entries = append(entries, item{name: "", isDir: true})
		if exists {
			for file, content := range d.files {
				if filepathDir(file) == dir && strings.HasPrefix(file, dir+"/") && !strings.Contains(strings.TrimPrefix(file, dir+"/"), "/") {
					entries = append(entries, item{name: strings.TrimPrefix(file, dir+"/"), size: len(content), modified: d.modified[file]})
				}
			}
			for sub := range d.dirs {
				if sub != dir && filepathDir(sub) == dir && strings.HasPrefix(sub, dir+"/") && !strings.Contains(strings.TrimPrefix(sub, dir+"/"), "/") {
					entries = append(entries, item{name: strings.TrimPrefix(sub, dir+"/"), isDir: true})
				}
			}
		}
		d.mu.Unlock()
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(207)
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
		for _, e := range entries {
			href := path
			if e.name != "" {
				href = dir + "/" + e.name
			}
			b.WriteString("<D:response><D:href>" + href + "</D:href><D:propstat><D:prop>")
			if e.isDir {
				b.WriteString("<D:resourcetype><D:collection/></D:resourcetype>")
			} else {
				b.WriteString("<D:resourcetype/>")
				b.WriteString(fmt.Sprintf("<D:getcontentlength>%d</D:getcontentlength>", e.size))
				b.WriteString("<D:getlastmodified>" + e.modified.UTC().Format(http.TimeFormat) + "</D:getlastmodified>")
			}
			b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
		}
		b.WriteString("</D:multistatus>")
		_, _ = w.Write([]byte(b.String()))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func filepathDir(path string) string {
	dir := path
	if idx := strings.LastIndex(path, "/"); idx >= 0 {
		dir = path[:idx]
	}
	if dir == "" {
		return "/"
	}
	return dir
}

// storedFixture builds a backup service over a real store with one seeded archive.
func storedFixture(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, dir := range []string{"scripts", "log"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "scripts", "x.py"), []byte("print('x')"), 0600); err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	service, err := New(root, receipts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	return service, database, root
}

func TestWebDAVConfigPasswordSemanticsAndRevision(t *testing.T) {
	service, database, _ := storedFixture(t)
	dav := service.AttachWebDAV(database, nil)
	ctx := context.Background()

	initial, err := dav.GetConfig(ctx)
	if err != nil || initial.Endpoint != "" || initial.PasswordSet || initial.Revision != 0 || initial.LastTest != nil {
		t.Fatalf("unexpected initial config: %+v (%v)", initial, err)
	}

	password := "synthetic-webdav-password"
	saved, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: "https://dav.example.test/dav", Directory: "fls", Username: "alice", Password: &password, Enabled: true, Revision: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.PasswordSet || saved.Revision != 1 || saved.Endpoint != "https://dav.example.test/dav" {
		t.Fatalf("save did not persist: %+v", saved)
	}
	encodedBytes, _ := json.Marshal(saved)
	encoded := string(encodedBytes)
	if strings.Contains(encoded, password) {
		t.Fatalf("config echoed the password: %s", encoded)
	}
	if _, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: "https://dav.example.test/dav", Revision: 99}); !errors.Is(err, ErrWebDAVStale) {
		t.Fatalf("stale revision accepted: %v", err)
	}
	// 省略密码字段或传空字符串都保持原密码。
	kept, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: "https://dav.example.test/dav", Directory: "fls2", Username: "alice", Enabled: true, Revision: 1})
	if err != nil || !kept.PasswordSet || kept.Revision != 2 {
		t.Fatalf("empty password did not keep stored secret: %+v (%v)", kept, err)
	}
	empty := ""
	keptAgain, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: "https://dav.example.test/dav2", Directory: "fls2", Username: "alice", Password: &empty, Enabled: true, Revision: 2})
	if err != nil || !keptAgain.PasswordSet {
		t.Fatalf("empty string password did not keep stored secret: %+v (%v)", keptAgain, err)
	}
	// clear_password 才真正清空。
	cleared, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: "https://dav.example.test/dav2", Directory: "fls2", Username: "alice", Enabled: true, ClearPassword: true, Revision: 3})
	if err != nil || cleared.PasswordSet {
		t.Fatalf("clear_password did not clear: %+v (%v)", cleared, err)
	}
	if _, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: "ftp://dav.example.test/dav", Revision: cleared.Revision}); !errors.Is(err, webdav.ErrInvalid) {
		t.Fatalf("non-http endpoint accepted: %v", err)
	}
}

func TestWebDAVPushListAndRestoreLoop(t *testing.T) {
	service, database, root := storedFixture(t)
	dav := service.AttachWebDAV(database, nil)
	ctx := context.Background()
	remote := newFakeDAV(t, "alice", "synthetic-webdav-password")
	password := "synthetic-webdav-password"
	cfg, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: remote.server.URL + "/dav", Directory: "backups", Username: "alice", Password: &password, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	// 测试连接成功后会写入 last_test，并清理探针。
	result, err := dav.Test(ctx, nil)
	if err != nil || !result.OK || result.Code != "ok" {
		t.Fatalf("connection test failed: %+v (%v)", result, err)
	}
	if got, err := dav.GetConfig(ctx); err != nil || got.LastTest == nil || !got.LastTest.OK {
		t.Fatalf("last test not persisted: %+v (%v)", got.LastTest, err)
	}
	remote.mu.Lock()
	probes := 0
	for p := range remote.files {
		if strings.Contains(filepath.Base(p), "probe-") {
			probes++
		}
	}
	remote.mu.Unlock()
	if probes != 0 {
		t.Fatalf("probe file was not removed: %d left", probes)
	}

	// 验证失败的测试返回 ok=false 且密码错误分类正确。
	bad := "wrong-password"
	failing, err := dav.Test(ctx, &WebDAVConfigInput{Endpoint: remote.server.URL + "/dav", Directory: "backups", Username: "alice", Password: &bad, Enabled: true})
	if err != nil || failing.OK || failing.Code != "auth_failed" {
		t.Fatalf("wrong password test not classified: %+v (%v)", failing, err)
	}
	_ = cfg

	// 新建并推送：本地保留一份，远端出现同名同大小归档。
	local, remoteFile, err := dav.PushNew(ctx, []string{"scripts"})
	if err != nil {
		t.Fatal(err)
	}
	if local.Size <= 0 || remoteFile.Name != local.Name || remoteFile.Size != local.Size {
		t.Fatalf("push mismatch: %+v / %+v", local, remoteFile)
	}
	remote.mu.Lock()
	stored := remote.files["/dav/backups/"+local.Name]
	remote.mu.Unlock()
	if int64(len(stored)) != local.Size {
		t.Fatalf("remote bytes differ: %d != %d", len(stored), local.Size)
	}

	// 远端列表只返回合法归档；放一个不规则名文件应被过滤。
	remote.mu.Lock()
	remote.files["/dav/backups/notes.txt"] = []byte("x")
	remote.mu.Unlock()
	items, err := dav.ListRemote(ctx)
	if err != nil || len(items) != 1 || items[0].Name != local.Name {
		t.Fatalf("remote list unexpected: %+v (%v)", items, err)
	}

	// 直接从 WebDAV 恢复：回到待重启状态，暂存标记已写，本地临时下载文件被清理。
	receipt, err := dav.RestoreFromWebDAV(ctx, operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 31) + "1", Key: strings.Repeat("b", 31) + "1"}, local.Name, []string{"scripts"})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "running" || receipt.Code != "restore_restart" {
		t.Fatalf("restore receipt unexpected: %+v", receipt)
	}
	if pending, err := store.LoadPendingBusinessRestore(ctx, root); err != nil || pending == nil {
		t.Fatalf("restore was not staged: %+v (%v)", pending, err)
	}
	tmpDir := filepath.Join(root, "backups", ".webdav-tmp")
	if entries, err := os.ReadDir(tmpDir); err == nil && len(entries) != 0 {
		t.Fatalf("temporary download was not removed: %v", entries)
	}

	// 删除远端文件，本地归档仍在。
	if err := dav.DeleteRemote(ctx, local.Name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.OpenDownload(local.Name); err != nil {
		t.Fatalf("local backup disappeared: %v", err)
	}
	remote.mu.Lock()
	_, still := remote.files["/dav/backups/"+local.Name]
	remote.mu.Unlock()
	if still {
		t.Fatal("remote delete did not remove the file")
	}
}

func TestWebDAVRequiresConfigurationAndRejectsBadNames(t *testing.T) {
	service, database, _ := storedFixture(t)
	dav := service.AttachWebDAV(database, nil)
	ctx := context.Background()
	if _, err := dav.ListRemote(ctx); !errors.Is(err, ErrWebDAVNotConfigured) {
		t.Fatalf("unconfigured list accepted: %v", err)
	}
	if _, err := dav.Push(ctx, "backup-20260101-000000-00000000.zip"); !errors.Is(err, ErrWebDAVNotConfigured) {
		t.Fatalf("unconfigured push accepted: %v", err)
	}
	if err := dav.DeleteRemote(ctx, "../escape.zip"); err == nil {
		t.Fatal("path traversal name accepted")
	}
	if err := dav.DeleteRemote(ctx, ".hidden.zip"); err == nil {
		t.Fatal("dot prefixed name accepted")
	}
	// 配置后远端不存在返回空列表而不是错误。
	remote := newFakeDAV(t, "", "")
	if _, err := dav.SaveConfig(ctx, WebDAVConfigInput{Endpoint: remote.server.URL + "/dav", Directory: "missing", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	items, err := dav.ListRemote(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("missing directory should list empty: %+v (%v)", items, err)
	}
}
