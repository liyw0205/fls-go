package backupweb

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/serviceproxy"
	"fls-go/internal/store"
	"fls-go/internal/webdav"
)

const (
	webdavScope           = "backup"
	webdavDefaultTimeout  = 10 * time.Minute
	webdavProbeSize       = 64
	webdavMaxConfigField  = 1024
	webdavMaxUsernameSize = 200
)

var (
	ErrWebDAVNotConfigured = errors.New("webdav is not configured")
	ErrWebDAVStale         = errors.New("webdav config revision changed")
)

type WebDAVConfig struct {
	Endpoint    string      `json:"endpoint"`
	Directory   string      `json:"directory"`
	Username    string      `json:"username"`
	PasswordSet bool        `json:"password_set"`
	Enabled     bool        `json:"enabled"`
	Revision    int64       `json:"revision"`
	UpdatedAt   string      `json:"updated_at"`
	LastTest    *WebDAVTest `json:"last_test"`
}

type WebDAVTest struct {
	At        string `json:"at"`
	OK        bool   `json:"ok"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	LatencyMS int64  `json:"latency_ms"`
}

type WebDAVFile struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modified_at"`
}

type WebDAVConfigInput struct {
	Endpoint      string  `json:"endpoint"`
	Directory     string  `json:"directory"`
	Username      string  `json:"username"`
	Password      *string `json:"password"`
	ClearPassword bool    `json:"clear_password"`
	Enabled       bool    `json:"enabled"`
	Revision      int64   `json:"revision"`
}

type webdavStoredConfig struct {
	WebDAVConfig
	passwordCipher []byte
	lastTestRaw    string
}

// WebDAVService manages the optional WebDAV destination for local backups.
type WebDAVService struct {
	parent   *Service
	db       *store.Store
	pm       *serviceproxy.Manager
	now      func() time.Time
	schedule scheduleRuntime
}

// NewWebDAV creates a WebDAV service sharing the parent backup service's
// runtime root, operations receipts and restore staging.
func NewWebDAV(parent *Service, db *store.Store, pm *serviceproxy.Manager) *WebDAVService {
	return &WebDAVService{parent: parent, db: db, pm: pm, now: time.Now}
}

// AttachWebDAV attaches (once) a WebDAV service to s so HTTP registration can
// discover it without changing NewRouter or Services.
func (s *Service) AttachWebDAV(db *store.Store, pm *serviceproxy.Manager) *WebDAVService {
	s.webdavMu.Lock()
	defer s.webdavMu.Unlock()
	if s.webdav == nil {
		s.webdav = NewWebDAV(s, db, pm)
	}
	return s.webdav
}

// WebDAV returns the attached WebDAV service, or nil if AttachWebDAV was not called.
func (s *Service) WebDAV() *WebDAVService {
	s.webdavMu.Lock()
	defer s.webdavMu.Unlock()
	return s.webdav
}

func (w *WebDAVService) load(ctx context.Context) (webdavStoredConfig, error) {
	var out webdavStoredConfig
	var enabled int
	var lastTest string
	err := w.db.DB.QueryRowContext(ctx,
		`SELECT endpoint,directory,username,password_cipher,enabled,last_test_json,revision,updated_at FROM webdav_backups WHERE id=1`).
		Scan(&out.Endpoint, &out.Directory, &out.Username, &out.passwordCipher, &enabled, &lastTest, &out.Revision, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Enabled = enabled != 0
	out.PasswordSet = len(out.passwordCipher) > 0
	out.lastTestRaw = lastTest
	out.LastTest = parseWebDAVLastTest(lastTest)
	return out, nil
}

func parseWebDAVLastTest(raw string) *WebDAVTest {
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "{}" {
		return nil
	}
	var test WebDAVTest
	if err := json.Unmarshal([]byte(raw), &test); err != nil || test.At == "" || test.Code == "" {
		return nil
	}
	return &test
}

func (w *WebDAVService) password(stored webdavStoredConfig) (string, error) {
	if len(stored.passwordCipher) == 0 {
		return "", nil
	}
	plain, err := w.db.OpenSecret("webdav_backups", "1", "password", stored.passwordCipher)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (w *WebDAVService) GetConfig(ctx context.Context) (WebDAVConfig, error) {
	stored, err := w.load(ctx)
	return stored.WebDAVConfig, err
}

func validateWebDAVUsername(username string) error {
	if len(username) > webdavMaxUsernameSize {
		return webdav.ErrInvalid
	}
	for _, r := range username {
		if r < 0x20 || r == 0x7f {
			return webdav.ErrInvalid
		}
	}
	return nil
}

func validateWebDAVInput(input WebDAVConfigInput) error {
	if err := (webdav.Config{Endpoint: strings.TrimSpace(input.Endpoint), Directory: strings.TrimSpace(input.Directory)}).Validate(); err != nil {
		return err
	}
	return validateWebDAVUsername(input.Username)
}

// resolvePassword applies ClearPassword > non-empty Password > keep old rules.
func resolvePassword(input WebDAVConfigInput, old string) (string, bool, error) {
	if input.ClearPassword {
		return "", false, nil
	}
	if input.Password != nil && *input.Password != "" {
		if len(*input.Password) > webdavMaxConfigField || !utf8.ValidString(*input.Password) || strings.ContainsRune(*input.Password, 0) {
			return "", false, webdav.ErrInvalid
		}
		return *input.Password, true, nil
	}
	return old, old != "", nil
}

func (w *WebDAVService) SaveConfig(ctx context.Context, input WebDAVConfigInput) (WebDAVConfig, error) {
	input.Endpoint = strings.TrimSpace(input.Endpoint)
	input.Directory = strings.TrimSpace(input.Directory)
	if err := validateWebDAVInput(input); err != nil {
		return WebDAVConfig{}, err
	}
	stored, err := w.load(ctx)
	if err != nil {
		return WebDAVConfig{}, err
	}
	if !revisionMatches(stored.Revision, input.Revision) {
		return WebDAVConfig{}, ErrWebDAVStale
	}
	oldPassword, err := w.password(stored)
	if err != nil {
		return WebDAVConfig{}, err
	}
	password, passwordSet, err := resolvePassword(input, oldPassword)
	if err != nil {
		return WebDAVConfig{}, err
	}
	var cipher []byte
	if passwordSet {
		cipher, err = w.db.SealSecret("webdav_backups", "1", "password", []byte(password))
		if err != nil {
			return WebDAVConfig{}, err
		}
	}
	lastTest := stored.lastTestRaw
	if lastTest == "" {
		lastTest = "{}"
	}
	if stored.Endpoint != input.Endpoint || stored.Directory != input.Directory || stored.Username != input.Username {
		lastTest = "{}"
	}
	revision := stored.Revision + 1
	now := w.currentTime().UTC().Format(time.RFC3339Nano)
	enabled := 0
	if input.Enabled {
		enabled = 1
	}
	if _, err := w.db.DB.ExecContext(ctx, `INSERT INTO webdav_backups(id,endpoint,directory,username,password_cipher,enabled,last_test_json,revision,updated_at)
		VALUES(1,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET endpoint=excluded.endpoint,directory=excluded.directory,username=excluded.username,
		password_cipher=excluded.password_cipher,enabled=excluded.enabled,last_test_json=excluded.last_test_json,
		revision=excluded.revision,updated_at=excluded.updated_at`,
		input.Endpoint, input.Directory, input.Username, cipher, enabled, lastTest, revision, now); err != nil {
		return WebDAVConfig{}, err
	}
	return w.GetConfig(ctx)
}

// revisionMatches allows first-time saves with revision 0 or 1; afterwards the
// caller's revision must match the stored revision.
func revisionMatches(current, given int64) bool {
	if given == current {
		return true
	}
	return current == 0 && given == 1
}

type webdavTransport struct {
	pm    *serviceproxy.Manager
	scope string
}

func (t *webdavTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.pm == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	direct := &http.Client{Transport: http.DefaultTransport}
	resp, _, err := t.pm.Do(t.scope, direct, req)
	return resp, err
}

func (w *WebDAVService) newClient(ctx context.Context, cfg webdav.Config, timeout time.Duration) (*webdav.Client, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = timeout
	}
	hc := &http.Client{
		Transport:     &webdavTransport{pm: w.pm, scope: webdavScope},
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return webdav.New(cfg, hc)
}

func webdavTestResult(err error, elapsed time.Duration, now time.Time) WebDAVTest {
	test := WebDAVTest{At: now.UTC().Format(time.RFC3339Nano), LatencyMS: elapsed.Milliseconds()}
	switch {
	case err == nil:
		test.OK, test.Code, test.Message = true, "ok", "连接测试成功，探针读写正常"
	case errors.Is(err, webdav.ErrInvalid):
		test.Code, test.Message = "invalid_request", "WebDAV 地址、目录或配置格式不正确"
	case errors.Is(err, ErrWebDAVNotConfigured):
		test.Code, test.Message = "invalid_request", "请先填写 WebDAV 地址并保存或填写密码"
	case errors.Is(err, webdav.ErrUnauthorized):
		test.Code, test.Message = "auth_failed", "认证失败：用户名或密码错误，或账号无权限"
	case errors.Is(err, webdav.ErrNotFound):
		test.Code, test.Message = "not_found", "WebDAV 目录不存在（404），请检查地址与目录"
	case errors.Is(err, webdav.ErrUnsupported):
		test.Code, test.Message = "unsupported", "服务器不支持 WebDAV 所需的 PROPFIND/MKCOL 操作"
	case errors.Is(err, webdav.ErrTooLarge):
		test.Code, test.Message = "too_large", "WebDAV 返回内容超出大小限制"
	default:
		test.Code, test.Message = "unreachable", "无法连接 WebDAV 服务器：请检查网络、地址端口或代理设置"
	}
	return test
}

func (w *WebDAVService) Test(ctx context.Context, input *WebDAVConfigInput) (WebDAVTest, error) {
	stored, err := w.load(ctx)
	if err != nil {
		return WebDAVTest{}, err
	}
	var cfg webdav.Config
	if input != nil {
		if err := validateWebDAVInput(*input); err != nil {
			return webdavTestResult(err, 0, w.currentTime()), nil
		}
		oldPassword, err := w.password(stored)
		if err != nil {
			return WebDAVTest{}, err
		}
		password, _, err := resolvePassword(*input, oldPassword)
		if err != nil {
			return webdavTestResult(err, 0, w.currentTime()), nil
		}
		cfg = webdav.Config{Endpoint: strings.TrimSpace(input.Endpoint), Directory: strings.TrimSpace(input.Directory), Username: input.Username, Password: password}
	} else {
		if stored.Endpoint == "" {
			return webdavTestResult(ErrWebDAVNotConfigured, 0, w.currentTime()), nil
		}
		password, err := w.password(stored)
		if err != nil {
			return WebDAVTest{}, err
		}
		cfg = webdav.Config{Endpoint: stored.Endpoint, Directory: stored.Directory, Username: stored.Username, Password: password}
	}
	start := time.Now()
	probeName := "probe-" + randomHex(8)
	probe := make([]byte, webdavProbeSize)
	if _, err := rand.Read(probe); err != nil {
		return WebDAVTest{}, err
	}
	client, err := w.newClient(ctx, cfg, 2*time.Minute)
	if err != nil {
		return webdavTestResult(err, time.Since(start), w.currentTime()), nil
	}
	cleanupProbe := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = client.Delete(cleanupCtx, probeName)
	}
	err = client.EnsureRoot(ctx)
	if err == nil {
		_, err = client.List(ctx)
	}
	if err == nil {
		// Retry-safe seekable body in case Put receives a 409 and retries.
		err = client.Put(ctx, probeName, bytes.NewReader(probe), int64(len(probe)))
	}
	if err == nil {
		reader, _, getErr := client.Get(ctx, probeName, int64(webdavProbeSize*2))
		if getErr != nil {
			err = getErr
		} else {
			got, readErr := io.ReadAll(io.LimitReader(reader, int64(webdavProbeSize*2)))
			reader.Close()
			if readErr != nil {
				err = readErr
			} else if !bytes.Equal(got, probe) {
				err = errors.New("webdav probe mismatch")
			}
		}
	}
	// Always clean up the probe, even on partial failure.
	cleanupProbe()
	elapsed := time.Since(start)
	test := webdavTestResult(err, elapsed, w.currentTime())
	encoded, _ := json.Marshal(test)
	if input != nil {
		// Persist last_test (and bump revision when caller's revision matches).
		rev := stored.Revision
		if input.Revision == stored.Revision || stored.Revision == 0 && input.Revision == 1 {
			rev = stored.Revision + 1
		}
		if _, err := w.db.DB.ExecContext(ctx, `INSERT INTO webdav_backups(id,last_test_json,revision,updated_at) VALUES(1,?,?,?)
			ON CONFLICT(id) DO UPDATE SET last_test_json=excluded.last_test_json,revision=excluded.revision,updated_at=excluded.updated_at`,
			string(encoded), rev, test.At); err != nil {
			return WebDAVTest{}, err
		}
	} else {
		if _, err := w.db.DB.ExecContext(ctx, `UPDATE webdav_backups SET last_test_json=?, updated_at=? WHERE id=1`, string(encoded), test.At); err != nil {
			return WebDAVTest{}, err
		}
	}
	return test, nil
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

// storedClient builds a client from persisted settings; push/list/delete require
// a saved endpoint (and a saved password if the server needs auth).
func (w *WebDAVService) storedClient(ctx context.Context) (*webdav.Client, error) {
	stored, err := w.load(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(stored.Endpoint) == "" {
		return nil, ErrWebDAVNotConfigured
	}
	password, err := w.password(stored)
	if err != nil {
		return nil, err
	}
	return w.newClient(ctx, webdav.Config{
		Endpoint: stored.Endpoint, Directory: stored.Directory, Username: stored.Username, Password: password,
	}, webdavDefaultTimeout)
}

func webdavFileFromEntry(entry webdav.Entry) WebDAVFile {
	modified := ""
	if !entry.Modified.IsZero() {
		modified = entry.Modified.UTC().Format(time.RFC3339)
	}
	return WebDAVFile{Name: entry.Name, Size: entry.Size, ModifiedAt: modified}
}

func (w *WebDAVService) ListRemote(ctx context.Context) ([]WebDAVFile, error) {
	client, err := w.storedClient(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := client.List(ctx)
	if err != nil {
		if errors.Is(err, webdav.ErrNotFound) {
			return []WebDAVFile{}, nil
		}
		return nil, err
	}
	items := make([]WebDAVFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir || webdav.ValidateName(entry.Name) != nil || !store.ValidStoredBackupName(entry.Name) {
			continue
		}
		items = append(items, webdavFileFromEntry(entry))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name > items[j].Name })
	return items, nil
}

func (w *WebDAVService) Push(ctx context.Context, localName string) (WebDAVFile, error) {
	client, err := w.storedClient(ctx)
	if err != nil {
		return WebDAVFile{}, err
	}
	file, info, err := w.parent.OpenDownload(localName)
	if err != nil {
		return WebDAVFile{}, err
	}
	defer file.Close()
	if err := client.EnsureRoot(ctx); err != nil {
		return WebDAVFile{}, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return WebDAVFile{}, err
	}
	if err := client.Put(ctx, info.Name(), file, info.Size()); err != nil {
		return WebDAVFile{}, err
	}
	entry, err := client.Head(ctx, info.Name())
	if err != nil {
		return WebDAVFile{}, err
	}
	if entry.Size != info.Size() {
		return WebDAVFile{}, errors.New("webdav: uploaded size does not match local archive")
	}
	out := webdavFileFromEntry(entry)
	if out.ModifiedAt == "" {
		out.ModifiedAt = info.ModTime().UTC().Format(time.RFC3339)
	}
	return out, nil
}

func (w *WebDAVService) PushNew(ctx context.Context, contents []string) (store.BusinessBackupFile, WebDAVFile, error) {
	local, err := w.parent.Create(ctx, contents)
	if err != nil {
		return store.BusinessBackupFile{}, WebDAVFile{}, err
	}
	remote, err := w.Push(ctx, local.Name)
	if err != nil {
		return local, WebDAVFile{}, err
	}
	return local, remote, nil
}

func (w *WebDAVService) DeleteRemote(ctx context.Context, name string) error {
	if err := webdav.ValidateName(name); err != nil {
		return err
	}
	client, err := w.storedClient(ctx)
	if err != nil {
		return err
	}
	return client.Delete(ctx, name)
}

// RestoreFromWebDAV downloads a remote archive to a private temporary file and
// hands it to the existing staged restore pipeline. HTTP callers own Acquire()
// and long-deadline context handling.
func (w *WebDAVService) RestoreFromWebDAV(ctx context.Context, request operations.Request, remoteName string, contents []string) (operations.Receipt, error) {
	if err := webdav.ValidateName(remoteName); err != nil || !store.ValidStoredBackupName(remoteName) {
		return operations.Receipt{}, webdav.ErrInvalid
	}
	// Validate selection before downloading a large archive.
	if _, err := store.BackupSelection(contents); err != nil {
		return operations.Receipt{}, err
	}
	client, err := w.storedClient(ctx)
	if err != nil {
		return operations.Receipt{}, err
	}
	reader, _, err := client.Get(ctx, remoteName, MaxUploadBytes)
	if err != nil {
		return operations.Receipt{}, err
	}
	defer reader.Close()

	tmpDir := filepath.Join(w.parent.runtimeRoot, "backups", ".webdav-tmp")
	if err := os.MkdirAll(tmpDir, 0700); err != nil {
		return operations.Receipt{}, err
	}
	tmpFile, err := os.CreateTemp(tmpDir, "download-*.zip")
	if err != nil {
		return operations.Receipt{}, err
	}
	tmpName := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpName)
	}()
	if err := os.Chmod(tmpName, 0600); err != nil {
		return operations.Receipt{}, err
	}

	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmpFile, hash), io.LimitReader(reader, MaxUploadBytes+1))
	if err != nil {
		return operations.Receipt{}, err
	}
	if written > MaxUploadBytes {
		return operations.Receipt{}, webdav.ErrTooLarge
	}
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return operations.Receipt{}, err
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	// The remote list cannot tell the UI which categories contain files. An
	// all-checked restore means all available data, including sparse archives.
	if len(contents) == len(store.BackupContentCategories) {
		if manifest, err := store.ReadBusinessBackupManifest(tmpName); err == nil {
			contents = store.BackupContents(manifest)
		}
	}
	// s.parent.restore synchronously stages (copies) the archive into its own
	// stage directory before returning, so removing tmpFile afterwards is safe.
	return w.parent.restore(ctx, request, digest, nil, tmpFile, contents...)
}

// Acquire borrows the parent service's single backup operation slot.
func (w *WebDAVService) Acquire() (func(), error) { return w.parent.Acquire() }
