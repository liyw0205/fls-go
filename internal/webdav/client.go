// Package webdav is a minimal, stdlib-only WebDAV client for backup storage.
// It speaks only HTTP/PROPFIND/MKCOL; configuration persistence and secrets
// belong to the caller.
package webdav

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultTimeout  = 30 * time.Second
	maxListBodySize = 4 << 20 // 4 MiB cap on PROPFIND responses
)

// Sentinel errors. Callers compare with errors.Is.
var (
	ErrInvalid      = errors.New("webdav: invalid configuration or name")
	ErrNotFound     = errors.New("webdav: not found")
	ErrUnauthorized = errors.New("webdav: authentication failed")
	ErrUnsupported  = errors.New("webdav: server does not support the request")
	ErrTooLarge     = errors.New("webdav: response exceeds limit")
)

// Config describes a WebDAV location.
type Config struct {
	Endpoint  string // absolute http(s) URL, e.g. https://nas.example.com/dav
	Directory string // appended to the endpoint path, e.g. "backups/2026"; may be empty
	Username  string
	Password  string
	Timeout   time.Duration // 0 means the package default (30s)
}

// Validate rejects only genuinely dangerous configurations.
func (c Config) Validate() error {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return fmt.Errorf("%w: endpoint: %v", ErrInvalid, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: endpoint scheme must be http or https", ErrInvalid)
	}
	if u.Host == "" {
		return fmt.Errorf("%w: endpoint missing host", ErrInvalid)
	}
	if u.User != nil {
		return fmt.Errorf("%w: endpoint must not contain userinfo; use Username/Password", ErrInvalid)
	}
	if u.RawQuery != "" {
		return fmt.Errorf("%w: endpoint must not contain a query string", ErrInvalid)
	}
	if u.Fragment != "" {
		return fmt.Errorf("%w: endpoint must not contain a fragment", ErrInvalid)
	}
	if strings.ContainsRune(c.Directory, '\\') {
		return fmt.Errorf("%w: directory must not contain backslash", ErrInvalid)
	}
	for _, seg := range strings.Split(c.Directory, "/") {
		if seg == "." || seg == ".." || strings.HasPrefix(seg, "..") {
			return fmt.Errorf("%w: directory segment %q invalid", ErrInvalid, seg)
		}
	}
	for _, r := range c.Directory {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: directory contains control character", ErrInvalid)
		}
	}
	if len(c.Directory) > 1024 {
		return fmt.Errorf("%w: directory too long (max 1024 bytes)", ErrInvalid)
	}
	return nil
}

// ValidateName restricts names to safe backup archive names.
func ValidateName(name string) error {
	if name == "" || len(name) > 200 || !validName(name) {
		return fmt.Errorf("%w: name %q invalid", ErrInvalid, name)
	}
	return nil
}

func validName(name string) bool {
	for i := 0; i < len(name); i++ {
		b := name[i]
		alnum := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
		if i == 0 && !alnum {
			return false
		}
		if i > 0 && !alnum && b != '.' && b != '_' && b != '-' {
			return false
		}
	}
	return !strings.Contains(name, "..") && !strings.HasPrefix(name, ".")
}

// Client talks to one WebDAV directory.
type Client struct {
	base   string // encoded endpoint path + directory segments, no trailing slash
	cfg    Config
	client *http.Client
}

// New validates the config and returns a client. client may be nil.
func New(cfg Config, client *http.Client) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	u, _ := url.Parse(cfg.Endpoint)
	var parts []string
	if p := strings.Trim(u.Path, "/"); p != "" {
		// Endpoint path is kept verbatim (never re-encoded).
		parts = append(parts, strings.Split(p, "/")...)
	}
	if cfg.Directory != "" {
		for _, seg := range strings.Split(cfg.Directory, "/") {
			if seg != "" {
				parts = append(parts, url.PathEscape(seg))
			}
		}
	}
	hc := client
	if hc == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{base: strings.Join(parts, "/"), cfg: cfg, client: hc}, nil
}

func (c *Client) dirURL() string { return "/" + c.base }

func (c *Client) entryURL(name string) string {
	if c.base == "" {
		return "/" + url.PathEscape(name)
	}
	return "/" + c.base + "/" + url.PathEscape(name)
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	ref, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("webdav: bad path: %v", err)
	}
	u, _ := url.Parse(c.cfg.Endpoint)
	req, err := http.NewRequestWithContext(ctx, method, u.ResolveReference(ref).String(), body)
	if err != nil {
		return nil, err
	}
	if c.cfg.Username != "" || c.cfg.Password != "" {
		req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	}
	return req, nil
}

// statusErr carries a status code so callers can tolerate specific codes.
type statusErr struct {
	method, path string
	code         int
	snippet      string // truncated response body, never contains credentials
}

func (e *statusErr) Error() string {
	if e.snippet != "" {
		return fmt.Sprintf("webdav: %s %s failed: %d: %s", e.method, e.path, e.code, e.snippet)
	}
	return fmt.Sprintf("webdav: %s %s failed: %d", e.method, e.path, e.code)
}

func (e *statusErr) Unwrap() error {
	switch e.code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrUnauthorized
	case http.StatusNotFound, http.StatusGone:
		return ErrNotFound
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return ErrUnsupported
	}
	return nil
}

// readSnippet caps the error body so error strings stay displayable.
func readSnippet(r io.Reader) string {
	buf, _ := io.ReadAll(io.LimitReader(r, 200))
	return strings.TrimSpace(string(buf))
}

// do sends a request and returns the response only for accepted statuses.
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, hdrs map[string]string, ok map[int]bool) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if ok[resp.StatusCode] {
		return resp, nil
	}
	se := &statusErr{method: method, path: path, code: resp.StatusCode}
	if resp.Body != nil {
		se.snippet = readSnippet(resp.Body)
		resp.Body.Close()
	}
	return nil, se
}

// EnsureRoot creates the target directory with MKCOL. "Already exists"
// (405), missing parent (409) and redirects are tolerated: later operations
// reveal real problems.
func (c *Client) EnsureRoot(ctx context.Context) error {
	resp, err := c.do(ctx, "MKCOL", c.dirURL(), nil, nil, map[int]bool{
		http.StatusOK: true, http.StatusCreated: true, http.StatusNoContent: true,
	})
	if err == nil {
		resp.Body.Close()
		return nil
	}
	var se *statusErr
	if errors.As(err, &se) && (se.code == http.StatusMethodNotAllowed ||
		se.code == http.StatusConflict ||
		se.code == http.StatusMovedPermanently || se.code == http.StatusFound) {
		return nil
	}
	return err
}

// Put stores name. size >= 0 sets Content-Length; negative streams chunked.
// A 409 (missing parent) triggers one EnsureRoot + retry for seekable bodies.
func (c *Client) Put(ctx context.Context, name string, body io.Reader, size int64) error {
	return c.upload(ctx, name, body, size, false)
}

// PutNew asks WebDAV not to overwrite an existing archive on name collision.
func (c *Client) PutNew(ctx context.Context, name string, body io.Reader, size int64) error {
	return c.upload(ctx, name, body, size, true)
}

func (c *Client) upload(ctx context.Context, name string, body io.Reader, size int64, create bool) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	err := c.put(ctx, name, body, size, create)
	var se *statusErr
	if errors.As(err, &se) && se.code == http.StatusConflict {
		if rerr := c.EnsureRoot(ctx); rerr != nil {
			return fmt.Errorf("webdav: ensure root after 409: %v", rerr)
		}
		if s, ok := body.(io.Seeker); ok {
			if _, serr := s.Seek(0, io.SeekStart); serr == nil {
				return c.put(ctx, name, body, size, create)
			}
		}
	}
	return err
}

func (c *Client) put(ctx context.Context, name string, body io.Reader, size int64, create bool) error {
	req, err := c.newRequest(ctx, "PUT", c.entryURL(name), body)
	if err != nil {
		return err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if create {
		req.Header.Set("If-None-Match", "*")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated ||
		resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return &statusErr{method: "PUT", path: c.entryURL(name), code: resp.StatusCode}
}

// Get returns the body (caller must Close) and the declared length (-1 when
// unknown). A declared length beyond maxBytes aborts before handing out any
// body. 206 is rejected: this client never sends Range requests.
func (c *Client) Get(ctx context.Context, name string, maxBytes int64) (io.ReadCloser, int64, error) {
	resp, err := c.Download(ctx, name, maxBytes)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// Download also exposes validators returned alongside the exact bytes read.
func (c *Client) Download(ctx context.Context, name string, maxBytes int64) (*http.Response, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, "GET", c.entryURL(name), nil, nil, map[int]bool{http.StatusOK: true})
	if err != nil {
		return nil, err
	}
	declared := resp.ContentLength
	if maxBytes > 0 && declared > maxBytes {
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s: declared %d > limit %d", ErrTooLarge, name, declared, maxBytes)
	}
	return resp, nil
}

// Head returns metadata for name.
func (c *Client) Head(ctx context.Context, name string) (Entry, error) {
	if err := ValidateName(name); err != nil {
		return Entry{}, err
	}
	resp, err := c.do(ctx, "HEAD", c.entryURL(name), nil, nil, map[int]bool{http.StatusOK: true})
	if err != nil {
		return Entry{}, err
	}
	resp.Body.Close()
	e := Entry{Name: name}
	if n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil {
		e.Size = n
	}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		e.Modified = t.UTC()
	}
	return e, nil
}

// Delete removes name.
func (c *Client) Delete(ctx context.Context, name string) error {
	return c.DeleteVerified(ctx, name, nil)
}

// DeleteVerified binds deletion to the just-verified representation whenever
// the server returns a strong validator or a modification timestamp.
func (c *Client) DeleteVerified(ctx context.Context, name string, verified http.Header) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	conditions := map[string]string{}
	if etag := verified.Get("ETag"); strings.HasPrefix(etag, `"`) && strings.HasSuffix(etag, `"`) {
		conditions["If-Match"] = etag
	} else if modified := verified.Get("Last-Modified"); modified != "" {
		conditions["If-Unmodified-Since"] = modified
	}
	resp, err := c.do(ctx, "DELETE", c.entryURL(name), nil, conditions, map[int]bool{
		http.StatusOK: true, http.StatusNoContent: true, http.StatusResetContent: true,
	})
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// List issues PROPFIND Depth:1 and returns child entries (self excluded).
func (c *Client) List(ctx context.Context) ([]Entry, error) {
	const propfindBody = `<?xml version="1.0" encoding="utf-8" ?>` +
		`<propfind xmlns="DAV:"><prop><getcontentlength/><getlastmodified/><resourcetype/><displayname/></prop></propfind>`
	resp, err := c.do(ctx, "PROPFIND", c.dirURL(), strings.NewReader(propfindBody), map[string]string{
		"Depth":        "1",
		"Content-Type": "application/xml",
	}, map[int]bool{http.StatusMultiStatus: true, http.StatusOK: true})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListBodySize+1))
	if err != nil {
		return nil, fmt.Errorf("webdav: read PROPFIND response: %v", err)
	}
	if len(data) > maxListBodySize {
		return nil, fmt.Errorf("%w: PROPFIND response", ErrTooLarge)
	}
	return parseMultistatus(string(data), c.dirURL())
}

type multistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href     string     `xml:"href"`
	Propstat []propstat `xml:"propstat"`
}

type propstat struct {
	Status string   `xml:"status"`
	Prop   davProps `xml:"prop"`
}

type davProps struct {
	ContentLength string       `xml:"getcontentlength"`
	LastModified  string       `xml:"getlastmodified"`
	ResourceType  resourceType `xml:"resourcetype"`
	DisplayName   string       `xml:"displayname"`
}

type resourceType struct {
	Collection *struct{} `xml:"collection"`
}

// parseMultistatus maps hrefs to child entries relative to basePath.
func parseMultistatus(body, basePath string) ([]Entry, error) {
	var ms multistatus
	if err := xml.Unmarshal([]byte(body), &ms); err != nil {
		return nil, fmt.Errorf("webdav: parse multistatus: %v", err)
	}
	base := strings.Trim(basePath, "/")
	var out []Entry
	for _, r := range ms.Responses {
		href, err := url.PathUnescape(r.Href)
		if err != nil {
			href = r.Href
		}
		rel := strings.Trim(href, "/")
		if base != "" {
			if rel != base && !strings.HasPrefix(rel, base+"/") {
				continue
			}
			rel = strings.TrimPrefix(rel, base)
			rel = strings.Trim(rel, "/")
		}
		if rel == "" {
			continue // the directory itself
		}
		if strings.Contains(rel, "/") {
			continue // nested deeper than Depth:1
		}
		var props *davProps
		for i := range r.Propstat {
			if strings.Contains(r.Propstat[i].Status, "200") {
				props = &r.Propstat[i].Prop
				break
			}
		}
		if props == nil {
			continue // only 404 propstat: skip
		}
		e := Entry{Name: rel}
		if props.ResourceType.Collection != nil {
			e.IsDir = true
			e.Size = 0
		} else if n, err := strconv.ParseInt(strings.TrimSpace(props.ContentLength), 10, 64); err == nil {
			e.Size = n
		}
		if t, err := http.ParseTime(strings.TrimSpace(props.LastModified)); err == nil {
			e.Modified = t.UTC()
		}
		out = append(out, e)
	}
	return out, nil
}

// Entry is one child of the target directory.
type Entry struct {
	Name     string
	Size     int64
	Modified time.Time
	IsDir    bool
}
