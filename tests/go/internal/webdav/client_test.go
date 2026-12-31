package webdav

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testUser = "fls-user"
	testPass = "fls-secret-password-unique-42"
)

// fakeDAV is an in-memory WebDAV server storing objects under one directory.
type fakeDAV struct {
	t        *testing.T
	objects  map[string][]byte // encoded full path -> content
	modTime  map[string]time.Time
	authOK   bool
	requests []string // "METHOD path" log
	// overrides for fault injection
	propfindStatus  int
	propfindBodyFn  func() string
	mkcolFail409    atomic.Bool
	getExtraHeaders map[string]string
}

func newFakeDAV(t *testing.T) *fakeDAV {
	return &fakeDAV{t: t, objects: map[string][]byte{}, modTime: map[string]time.Time{}}
}

func (f *fakeDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	// Basic auth check (required whenever configured on the client side).
	if f.authOK {
		user, pass, ok := r.BasicAuth()
		if !ok || user != testUser || pass != testPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="dav"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	switch r.Method {
	case "MKCOL":
		if f.mkcolFail409.Load() {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.objects[r.URL.Path] = nil // mark directory
		w.WriteHeader(http.StatusCreated)
	case "PUT":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		// Parent must exist for 409-retry testing.
		parent := parentPath(r.URL.Path)
		_, parentExists := f.objects[parent]
		if parent != "/" && !parentExists {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.objects[r.URL.Path] = body
		f.modTime[r.URL.Path] = time.Now().UTC()
		w.WriteHeader(http.StatusCreated)
	case "GET":
		b, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if isDir(f.objects, r.URL.Path) {
			http.Error(w, "is a collection", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Header().Set("Last-Modified", time.Date(2026, 12, 31, 7, 14, 19, 0, time.UTC).Format(http.TimeFormat))
		w.Write(b)
	case "HEAD":
		b, ok := f.objects[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Header().Set("Last-Modified", time.Date(2026, 12, 31, 7, 14, 19, 0, time.UTC).Format(http.TimeFormat))
	case "DELETE":
		if _, ok := f.objects[r.URL.Path]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		if f.propfindStatus != 0 {
			w.WriteHeader(f.propfindStatus)
			return
		}
		if f.propfindBodyFn != nil {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			w.Write([]byte(f.propfindBodyFn()))
			return
		}
		if !isDir(f.objects, r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		w.Write([]byte(f.multistatus(r.URL.Path)))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func isDir(objects map[string][]byte, p string) bool {
	prefix := p
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if _, ok := objects[p]; ok && objects[p] == nil {
		return true
	}
	for k := range objects {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func parentPath(p string) string {
	i := strings.LastIndex(strings.TrimSuffix(p, "/"), "/")
	if i <= 0 {
		return "/"
	}
	return p[:i]
}

// multistatus emits real XML: self + direct children (with percent-encoded
// hrefs) + one nested grandchild (Depth:1 servers usually exclude it, but we
// include it to verify the client skips it) + one 404-only propstat entry.
func (f *fakeDAV) multistatus(dir string) string {
	type child struct {
		href  string
		size  int64
		isDir bool
		name  string
	}
	var children []child
	for path := range f.objects {
		if path == dir || !strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/") {
			continue
		}
		rel := strings.Trim(strings.TrimPrefix(path, dir), "/")
		if strings.Contains(rel, "/") {
			// Grandchild: emit anyway to test client-side skipping.
			seg := strings.SplitN(rel, "/", 2)[0]
			children = append(children, child{href: dir + "/" + seg + "/", isDir: true, name: seg})
			continue
		}
		children = append(children, child{
			href: dir + "/" + rel,
			size: int64(len(f.objects[path])),
			name: rel,
		})
	}
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	sb.WriteString(`<d:multistatus xmlns:d="DAV:">`)
	sb.WriteString(fmt.Sprintf(`<d:response><d:href>%s/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, dir))
	for _, c := range children {
		rt := "<d:resourcetype/>"
		hrefSuffix := ""
		if c.isDir {
			rt = "<d:resourcetype><d:collection/></d:resourcetype>"
			hrefSuffix = "/"
		}
		mod := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).Format(http.TimeFormat)
		sb.WriteString(fmt.Sprintf(
			`<d:response><d:href>%s%s</d:href><d:propstat><d:prop><d:getcontentlength>%d</d:getcontentlength><d:getlastmodified>%s</d:getlastmodified><d:resourcetype>%s</d:resourcetype><d:displayname>%s</d:displayname></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`,
			c.href, hrefSuffix, c.size, mod, rt, c.name))
	}
	// Entry whose only propstat is 404 — must be skipped by the client.
	sb.WriteString(`<d:response><d:href>` + dir + `/ghost.tar.gz</d:href><d:propstat><d:prop><d:getcontentlength>5</d:getcontentlength></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>`)
	sb.WriteString(`</d:multistatus>`)
	return sb.String()
}

func newTestClient(t *testing.T, f *fakeDAV, endpoint string, dir string) *Client {
	t.Helper()
	if endpoint == "" {
		endpoint = serverURL(t, f)
	}
	c, err := New(Config{
		Endpoint:  endpoint,
		Directory: dir,
		Username:  testUser,
		Password:  testPass,
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func serverURL(t *testing.T, f *fakeDAV) string {
	t.Helper()
	f.authOK = true
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestConfigValidate(t *testing.T) {
	valid := []Config{
		{Endpoint: "https://nas.example.com/dav"},
		{Endpoint: "http://127.0.0.1:8080/dav", Directory: ""},
		{Endpoint: "https://dav.jianguoyun.com/dav/fls", Directory: "backups/2026"},
		{Endpoint: "https://x.example.com", Directory: "a b/中文"},
	}
	for i, c := range valid {
		if err := c.Validate(); err != nil {
			t.Errorf("case %d: unexpected error: %v", i, err)
		}
	}
	invalid := map[string]Config{
		"userinf":       {Endpoint: "https://user:pass@nas.example.com/dav"},
		"query":         {Endpoint: "https://nas.example.com/dav?x=1"},
		"fragment":      {Endpoint: "https://nas.example.com/dav#frag"},
		"scheme-dav":    {Endpoint: "dav://nas.example.com/dav"},
		"scheme-file":   {Endpoint: "file:///tmp"},
		"scheme-webdav": {Endpoint: "webdav://nas.example.com"},
		"no-host":       {Endpoint: "https:///dav"},
		"unparsable":    {Endpoint: "ht tp://x"},
		"backslash":     {Endpoint: "https://x.example.com", Directory: `a\b`},
		"dotdot":        {Endpoint: "https://x.example.com", Directory: "a/../b"},
		"dotdot-prefix": {Endpoint: "https://x.example.com", Directory: "..x"},
		"dot":           {Endpoint: "https://x.example.com", Directory: "a/./b"},
		"ctl-char":      {Endpoint: "https://x.example.com", Directory: "a\x01b"},
		"del-char":      {Endpoint: "https://x.example.com", Directory: "a\x7fb"},
		"too-long":      {Endpoint: "https://x.example.com", Directory: strings.Repeat("a", 1025)},
	}
	for name, c := range invalid {
		if err := c.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestValidateName(t *testing.T) {
	for _, n := range []string{"a", "backup-2026.tar.zst", "A9_x.y-z", strings.Repeat("a", 200)} {
		if err := ValidateName(n); err != nil {
			t.Errorf("%q: unexpected error: %v", n, err)
		}
	}
	for _, n := range []string{
		"", ".hidden", "..", "a/b", "a..b..c", "a/b/c",
		strings.Repeat("a", 201), "no space", "中文名", "-lead", "_lead",
	} {
		if err := ValidateName(n); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: want ErrInvalid, got %v", n, err)
		}
	}
}

// urlAssembly checks the request path received by the server: endpoint path
// + directory + filename, percent-encoded once, decoded back exactly.
func TestURLAssembly(t *testing.T) {
	f := newFakeDAV(t)
	f.objects["/dav"] = nil
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := New(Config{Endpoint: srv.URL + "/dav", Directory: "a/b", Username: testUser, Password: testPass}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// ValidateName restricts real uploads to archive names, so the
	// space/Chinese encoding is checked on the URL builder directly and a
	// valid name is pushed through the wire.
	name := "back up 测试.tar.zst"
	if got := c.entryURL(name); got != "/dav/a/b/"+url.PathEscape(name) {
		t.Fatalf("entryURL = %q", got)
	}
	ctx := context.Background()
	name = "backup-2026.tar.zst"
	body := bytes.NewReader([]byte("hello"))
	if err := c.Put(ctx, name, body, 5); err != nil {
		t.Fatalf("Put: %v", err)
	}
	wantPath := "/dav/a/b/" + url.PathEscape(name)
	got := ""
	for _, r := range f.requests {
		if strings.HasPrefix(r, "PUT ") {
			got = strings.TrimPrefix(r, "PUT ")
		}
	}
	if got != wantPath {
		t.Fatalf("server saw path %q, want %q", got, wantPath)
	}
	// Object must be stored under the decoded (single-encoding) path.
	decoded, err := url.PathUnescape(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.objects[decoded]; !ok {
		t.Fatalf("object not stored under decoded path %q; have %v", decoded, keys(f.objects))
	}
	if string(f.objects[decoded]) != "hello" {
		t.Fatalf("stored body %q", f.objects[decoded])
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestFullFlow(t *testing.T) {
	f := newFakeDAV(t)
	f.objects["/dav"] = nil
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL+"/dav", "")
	ctx := context.Background()

	if err := c.EnsureRoot(ctx); err != nil {
		t.Fatalf("EnsureRoot: %v", err)
	}
	data := []byte("archive-bytes-0123456789")
	if err := c.Put(ctx, "backup.tar.zst", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	h, err := c.Head(ctx, "backup.tar.zst")
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if h.Name != "backup.tar.zst" || h.Size != int64(len(data)) {
		t.Fatalf("Head entry %+v", h)
	}
	want := time.Date(2026, 12, 31, 7, 14, 19, 0, time.UTC)
	if !h.Modified.Equal(want) {
		t.Fatalf("Modified = %v, want %v", h.Modified, want)
	}

	r, size, err := c.Get(ctx, "backup.tar.zst", 1<<20)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || size != int64(len(data)) || !bytes.Equal(got, data) {
		t.Fatalf("Get: size=%d err=%v body=%q", size, err, got)
	}

	entries, err := c.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var names []string
	var dirSeen bool
	for _, e := range entries {
		names = append(names, e.Name)
		if e.IsDir {
			dirSeen = true
		}
	}
	// Only the file remains a direct child (the root is excluded, ghost is
	// 404-only, nested dirs are skipped).
	if len(names) != 1 || names[0] != "backup.tar.zst" || dirSeen {
		t.Fatalf("List = %+v", entries)
	}
	if entries[0].Size != int64(len(data)) || entries[0].Modified.IsZero() {
		t.Fatalf("entry meta %+v", entries[0])
	}

	if err := c.Delete(ctx, "backup.tar.zst"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := c.Head(ctx, "backup.tar.zst"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestListEdgeCases(t *testing.T) {
	// Percent-encoded hrefs, collection detection, nested skip, 404 propstat.
	f := newFakeDAV(t)
	f.propfindBodyFn = func() string {
		return `<?xml version="1.0" encoding="utf-8"?>` +
			`<d:multistatus xmlns:d="DAV:">` +
			`<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
			// percent-encoded file name: "back up.tar" -> back%20up.tar
			`<d:response><d:href>/dav/back%20up.tar</d:href><d:propstat><d:prop><d:getcontentlength>10</d:getcontentlength><d:getlastmodified>Mon, 31 Dec 2026 07:14:19 GMT</d:getlastmodified><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
			`<d:response><d:href>/dav/sub/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
			// nested grandchild: must be skipped
			`<d:response><d:href>/dav/sub/deep.tar</d:href><d:propstat><d:prop><d:getcontentlength>99</d:getcontentlength><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
			// 404-only propstat: skipped
			`<d:response><d:href>/dav/ghost</d:href><d:propstat><d:prop><d:getcontentlength>1</d:getcontentlength></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>` +
			`</d:multistatus>`
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL+"/dav", "")
	entries, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %+v", entries)
	}
	if entries[0].Name != "back up.tar" || entries[0].IsDir || entries[0].Size != 10 {
		t.Fatalf("entry 0 = %+v", entries[0])
	}
	if !entries[0].Modified.Equal(time.Date(2026, 12, 31, 7, 14, 19, 0, time.UTC)) {
		t.Fatalf("modified = %v", entries[0].Modified)
	}
	if entries[1].Name != "sub" || !entries[1].IsDir || entries[1].Size != 0 {
		t.Fatalf("entry 1 = %+v", entries[1])
	}
}

func TestAuthFailure(t *testing.T) {
	f := newFakeDAV(t)
	srv := httptest.NewServer(f)
	f.authOK = true
	t.Cleanup(srv.Close)
	c, err := New(Config{Endpoint: srv.URL, Username: testUser, Password: "wrong-" + testPass}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.EnsureRoot(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("EnsureRoot: want ErrUnauthorized, got %v", err)
	}
	if _, _, err := c.Get(ctx, "x.tar", 100); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Get: want ErrUnauthorized, got %v", err)
	}
}

func TestNotFound(t *testing.T) {
	f := newFakeDAV(t)
	f.objects["/dav"] = nil
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL+"/dav", "")
	ctx := context.Background()
	if _, err := c.Head(ctx, "missing.tar"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Head: want ErrNotFound, got %v", err)
	}
	if err := c.Delete(ctx, "missing.tar"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete: want ErrNotFound, got %v", err)
	}
}

func TestPropfindUnsupported(t *testing.T) {
	f := newFakeDAV(t)
	f.propfindStatus = http.StatusMethodNotAllowed
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL+"/dav", "")
	if _, err := c.List(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
}

func TestGetTooLarge(t *testing.T) {
	f := newFakeDAV(t)
	f.objects["/big.tar"] = bytes.Repeat([]byte("x"), 100)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL, "")
	r, size, err := c.Get(context.Background(), "big.tar", 50)
	if err == nil || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got err=%v", err)
	}
	if r != nil {
		r.Close()
		t.Fatal("reader must be nil on ErrTooLarge")
	}
	if size != 0 {
		t.Fatalf("size = %d, want 0", size)
	}
}

func TestPutRetryAfterConflict(t *testing.T) {
	f := newFakeDAV(t)
	// Parent directory "/backup" does not exist yet -> first PUT gets 409,
	// EnsureRoot creates it, retry succeeds.
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL, "backup")
	data := []byte("payload")
	if err := c.Put(context.Background(), "b.tar", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got, ok := f.objects["/backup/b.tar"]; !ok || !bytes.Equal(got, data) {
		t.Fatalf("stored = %q (ok=%v)", got, ok)
	}
	mkcols := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, "MKCOL") {
			mkcols++
		}
	}
	if mkcols != 1 {
		t.Fatalf("MKCOL count = %d, want 1", mkcols)
	}
}

func TestListTooLarge(t *testing.T) {
	f := newFakeDAV(t)
	f.propfindBodyFn = func() string {
		return `<multistatus>` + strings.Repeat("<a>padding</a>", 4<<19) + `</multistatus>`
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newTestClient(t, f, srv.URL, "")
	_, err := c.List(context.Background())
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}

func TestErrorsNeverLeakPassword(t *testing.T) {
	unique := "S3cret-Passw0rd-XYZZY"
	f := newFakeDAV(t)
	f.authOK = true
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := New(Config{Endpoint: srv.URL, Directory: "d", Username: "u", Password: unique}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var errs []error
	errs = append(errs, c.EnsureRoot(ctx)) // 401 (auth enabled below)
	_, h1 := c.Head(ctx, "nope.tar")       // 401
	errs = append(errs, h1)
	errs = append(errs, c.Delete(ctx, "nope.tar")) // 401
	errs = append(errs, c.Put(ctx, "x.tar", strings.NewReader("p"), 1))
	_, l1 := c.List(ctx) // 401
	errs = append(errs, l1)
	errs = append(errs, c.EnsureRoot(ctx))
	_, h2 := c.Head(ctx, "nope.tar")
	errs = append(errs, h2)
	errs = append(errs, c.Delete(ctx, "nope.tar"))
	_, l2 := c.List(ctx)
	errs = append(errs, l2)
	errs = append(errs, ValidateName("../evil"))
	_, cerr := New(Config{Endpoint: "https://u:" + unique + "@x/y", Password: unique}, nil)
	errs = append(errs, cerr)
	_, _, gerr := c.Get(ctx, "nope.tar", 10)
	errs = append(errs, gerr)
	for i, e := range errs {
		if e == nil {
			t.Errorf("case %d: expected an error, got nil", i)
			continue
		}
		if strings.Contains(e.Error(), unique) {
			t.Errorf("case %d: error leaks password: %v", i, e)
		}
	}
}

func TestGetRejectsPartialContent(t *testing.T) {
	// 206 must be an error: this client never sends Range.
	w := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-6/100")
		w.Header().Set("Content-Length", "7")
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("partial"))
	})
	srv2 := httptest.NewServer(w)
	t.Cleanup(srv2.Close)
	c2, err := New(Config{Endpoint: srv2.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := c2.Get(context.Background(), "p.tar", 100)
	if err == nil || r != nil {
		t.Fatalf("206 must error; err=%v", err)
	}
}
