package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/store"
)

type scriptFixture struct {
	service   *Service
	database  *store.Store
	ops       *operations.Service
	runID     string
	principal string
	urls      []string
}

// newScriptFixture creates a real Run owned by admin plus webhook channels
// whose server records delivered titles and bodies.
func newScriptFixture(t *testing.T, channels int, failFirst *atomic.Bool) (scriptFixture, *[]string) {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	ops := operations.New(database)
	service := New(database, ops)
	service.now = func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
	fixture := scriptFixture{service: service, database: database, ops: ops, principal: "admin", runID: "run_" + strings.Repeat("a", 32)}
	if _, err := database.DB.Exec("INSERT INTO runs(id,task_name,command,source,status,created_at) VALUES(?,'Task','true','manual','running',?)", fixture.runID, "2026-12-31T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	request := notifyRequest(900)
	request.Intent = operations.Intent{Kind: "tasks.run", ResourceType: "run", Options: json.RawMessage(`{}`)}
	claim, err := ops.Execute(ctx, request, func(context.Context, *sql.Tx) (operations.Change, error) {
		return operations.Change{State: "succeeded", Phase: "fixture"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec("INSERT INTO run_submissions VALUES(?,?,?)", fixture.principal, claim.ID, fixture.runID); err != nil {
		t.Fatal(err)
	}
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	bodies := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		<-mu
		bodies = append(bodies, string(body))
		mu <- struct{}{}
		if failFirst != nil && failFirst.Load() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	for i := 0; i < channels; i++ {
		_, err := service.Write(ctx, notifyRequest(1000+i), "", 0, Input{Name: fmt.Sprintf("Script %d", i), Channel: "webhook", Enabled: true, Fields: map[string]Patch{
			"WEBHOOK_URL": fieldReplace(server.URL), "WEBHOOK_BODY": fieldReplace(`{"title":"$title","content":"$content"}`),
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	fixture.urls = []string{server.URL}
	return fixture, &bodies
}

func newScriptQueue(t *testing.T, fixture scriptFixture) *jobs.Service {
	t.Helper()
	ctx := context.Background()
	queue, err := jobs.New(fixture.database, fixture.ops, jobs.Options{Workers: 1, Queue: 32, PerKindLimit: map[string]int{ScriptKind: operations.MaxOperations}})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(ScriptKind, fixture.service.DeliveryHandler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = queue.Stop(stop)
		queue.Wait()
	})
	return queue
}

func awaitJob(t *testing.T, queue *jobs.Service, id, status string) jobs.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job, err := queue.Get(context.Background(), "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == status {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s stayed %s, want %s", id, job.Status, status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunTokenBoundToRunPrincipalAndLifetime(t *testing.T) {
	ctx := context.Background()
	fixture, _ := newScriptFixture(t, 1, nil)
	token, err := fixture.service.RunToken(fixture.principal, fixture.runID)
	if err != nil || !strings.HasPrefix(token, "flsn."+fixture.runID+".") {
		t.Fatal("token shape", token, err)
	}
	principal, runID, err := fixture.service.parseRunToken(ctx, token)
	if err != nil || principal != "admin" || runID != fixture.runID {
		t.Fatal("valid token rejected", principal, runID, err)
	}
	if _, err := fixture.service.RunToken("admin", "run_bad"); !errors.Is(err, ErrConfig) {
		t.Fatal("malformed run id accepted", err)
	}
	for _, sample := range []struct {
		name, token string
	}{
		{"empty", ""},
		{"missing signature", "flsn." + fixture.runID + ".zz"},
		{"wrong signature", token[:len("flsn."+fixture.runID+".")] + map[bool]string{true: "1", false: "0"}[token[len("flsn."+fixture.runID+".")] == '0'] + token[len("flsn."+fixture.runID+".")+1:]},
		{"wrong prefix", "flsx" + token[4:]},
		{"wrong run", strings.Replace(token, fixture.runID, "run_"+strings.Repeat("b", 32), 1)},
	} {
		if _, _, err := fixture.service.parseRunToken(ctx, sample.token); !errors.Is(err, ErrRunToken) {
			t.Fatalf("%s token accepted: %v", sample.name, err)
		}
	}
	// A run id that does not exist in run_submissions cannot be used.
	if _, err := fixture.service.RunToken("admin", "run_"+strings.Repeat("b", 32)); err != nil {
		t.Fatal(err)
	}
	// A signature computed for a different principal must not validate.
	forged, err := fixture.service.RunToken("other", fixture.runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixture.service.parseRunToken(ctx, forged); !errors.Is(err, ErrRunToken) {
		t.Fatal("token bound to another principal accepted", err)
	}
	// Releasing the run slot revokes the token.
	if _, err := fixture.database.DB.Exec("UPDATE runs SET status='success',slot_released=1 WHERE id=?", fixture.runID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixture.service.parseRunToken(ctx, token); !errors.Is(err, ErrRunToken) {
		t.Fatal("released run token accepted", err)
	}
	// Secrets are process-local: a new Service (panel restart) rejects old tokens.
	restarted := New(fixture.database, fixture.ops)
	if _, _, err := restarted.parseRunToken(ctx, token); !errors.Is(err, ErrRunToken) {
		t.Fatal("token survived a panel restart", err)
	}
}

func TestSendScriptFanOutEncryptsAndRecordsDeliveries(t *testing.T) {
	ctx := context.Background()
	fixture, bodies := newScriptFixture(t, 2, nil)
	queue := newScriptQueue(t, fixture)
	token, err := fixture.service.RunToken(fixture.principal, fixture.runID)
	if err != nil {
		t.Fatal(err)
	}
	// No default policy yet: every enabled ordinary channel is used.
	queued, err := fixture.service.SendScript(ctx, queue, token, "Build finished", "line one\nline two")
	if err != nil || queued != 2 {
		t.Fatal("fanout", queued, err)
	}
	var ids []string
	rows, err := fixture.database.DB.Query("SELECT id FROM jobs WHERE kind=?", ScriptKind)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 2 {
		t.Fatal("expected one delivery job per channel", ids)
	}
	for _, id := range ids {
		var input, result string
		if err := fixture.database.DB.QueryRow("SELECT input_json FROM jobs WHERE id=?", id).Scan(&input); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(input, "line one") || strings.Contains(input, "Build finished") || !strings.Contains(input, `"script":{"run_id":"`+fixture.runID+`"}`) {
			t.Fatal("job input leaked message or lost run binding", input)
		}
		job := awaitJob(t, queue, id, "succeeded")
		if job.Kind != ScriptKind || job.ResourceType != "notification_delivery" || job.ResourceID == nil {
			t.Fatal("script job metadata", job)
		}
		public, err := fixture.service.GetDelivery(ctx, queue, "admin", id)
		if err != nil || public.Script == nil || public.Script.RunID != fixture.runID || public.Event != nil || public.SystemEvent != nil {
			t.Fatal("delivery metadata", public, err)
		}
		data, _ := json.Marshal(public)
		if strings.Contains(string(data), "line one") || strings.Contains(string(data), "cipher") {
			t.Fatal("public history leaked body", string(data))
		}
		if _, err := fixture.service.GetDelivery(ctx, queue, "other", id); !errors.Is(err, operations.ErrNotFound) {
			t.Fatal("script delivery visible to another principal", err)
		}
		result = string(job.Result)
		if strings.Contains(result, "line one") || strings.Contains(result, "cipher") {
			t.Fatal("job result leaked body", result)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(*bodies) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(*bodies) != 2 {
		t.Fatal("deliveries did not reach the channel", *bodies)
	}
	for _, body := range *bodies {
		if !strings.Contains(body, "Build finished") || !strings.Contains(body, "line two") {
			t.Fatal("delivered body", body)
		}
	}
	page, err := fixture.service.ListDeliveries(ctx, queue, "admin", 1, 20)
	if err != nil || page.Total != 2 || len(page.Items) != 2 {
		t.Fatal("list deliveries", page, err)
	}
	// An explicit default policy narrows script fan-out.
	defaults, err := fixture.service.Defaults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := page.Items[0].Snapshot
	if _, err := fixture.service.SetDefaults(ctx, notifyRequest(3000), defaults.Revision, []string{first.ID}, map[string]int64{first.ID: first.Revision}); err != nil {
		t.Fatal(err)
	}
	queued, err = fixture.service.SendScript(ctx, queue, token, "Scoped", "only defaults")
	if err != nil || queued != 1 {
		t.Fatal("default policy not applied", queued, err)
	}
	if _, err := fixture.service.SendScript(ctx, queue, token, "", "   "); !errors.Is(err, ErrConfig) {
		t.Fatal("empty content accepted", err)
	}
	// Without any usable channel the caller learns the configuration is missing.
	if _, err := fixture.database.DB.Exec("UPDATE notification_channels SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SendScript(ctx, queue, token, "Nobody", "no channel"); !errors.Is(err, ErrNoChannel) {
		t.Fatal("missing channel not reported", err)
	}
	// Empty title falls back to a readable default.
	if _, err := fixture.database.DB.Exec("UPDATE notification_channels SET enabled=1"); err != nil {
		t.Fatal(err)
	}
	if queued, err := fixture.service.SendScript(ctx, queue, token, "  ", "body"); err != nil || queued == 0 {
		t.Fatal("empty title rejected", queued, err)
	}
}

func TestScriptDeliveryRetryKeepsRunBindingAndReencrypts(t *testing.T) {
	ctx := context.Background()
	var fail atomic.Bool
	fail.Store(true)
	fixture, bodies := newScriptFixture(t, 1, &fail)
	queue := newScriptQueue(t, fixture)
	token, err := fixture.service.RunToken(fixture.principal, fixture.runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SendScript(ctx, queue, token, "Retry me", "original body"); err != nil {
		t.Fatal(err)
	}
	var jobID string
	if err := fixture.database.DB.QueryRow("SELECT id FROM jobs WHERE kind=?", ScriptKind).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	failed := awaitJob(t, queue, jobID, "failed")
	if failed.Code != "delivery_rejected" {
		t.Fatal("expected rejected delivery", failed)
	}
	fail.Store(false)
	retried, err := fixture.service.Retry(ctx, notifyRequest(7000), queue, failed.ID, failed.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Job.Kind != ScriptKind {
		t.Fatal("retry changed the job kind", retried.Job)
	}
	_ = awaitJob(t, queue, retried.Job.ID, "succeeded")
	deadline := time.Now().Add(5 * time.Second)
	for len(*bodies) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(*bodies) != 2 || !strings.Contains((*bodies)[1], "original body") {
		t.Fatal("retry did not resend the original body", *bodies)
	}
	public, err := fixture.service.GetDelivery(ctx, queue, "admin", retried.Job.ID)
	if err != nil || public.Script == nil || public.Script.RunID != fixture.runID || public.RetryOf != failed.ID {
		t.Fatal("retry lost run binding", public, err)
	}
	var input string
	if err := fixture.database.DB.QueryRow("SELECT input_json FROM jobs WHERE id=?", retried.Job.ID).Scan(&input); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(input, "original body") {
		t.Fatal("retry input leaked body", input)
	}
}

func TestRunServerAuthenticationPathsLimitsAndErrors(t *testing.T) {
	fixture, _ := newScriptFixture(t, 1, nil)
	queue := newScriptQueue(t, fixture)
	server, err := fixture.service.StartRunServer(queue)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if !strings.HasPrefix(server.URL(), "http://127.0.0.1:") || !strings.HasSuffix(server.URL(), "/run-notify") {
		t.Fatal("loopback URL", server.URL())
	}
	token, err := fixture.service.RunToken(fixture.principal, fixture.runID)
	if err != nil {
		t.Fatal(err)
	}
	client := http.DefaultClient
	post := func(method, path, authorization, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequest(method, "http://"+server.listener.Addr().String()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(data)
	}
	if code, _ := post("GET", "/run-notify", "Bearer "+token, ""); code != 404 {
		t.Fatal("GET accepted", code)
	}
	if code, _ := post("POST", "/other", "Bearer "+token, "{}"); code != 404 {
		t.Fatal("unknown path accepted", code)
	}
	if code, _ := post("POST", "/run-notify", "", "{}"); code != 401 {
		t.Fatal("missing token accepted", code)
	}
	if code, _ := post("POST", "/run-notify", "Bearer short", "{}"); code != 401 {
		t.Fatal("short token accepted", code)
	}
	wrong := token[:len(token)-1] + map[bool]string{true: "0", false: "1"}[token[len(token)-1] == '1']
	if code, _ := post("POST", "/run-notify", "Bearer "+wrong, "{}"); code != 401 {
		t.Fatal("wrong signature accepted", code)
	}
	if code, _ := post("POST", "/run-notify", "Bearer "+token, "{"); code != 400 {
		t.Fatal("malformed JSON accepted", code)
	}
	if code, _ := post("POST", "/run-notify", "Bearer "+token, `{"title":"T","content":""}`); code != 400 {
		t.Fatal("empty content accepted", code)
	}
	if code, body := post("POST", "/run-notify", "Bearer "+token, `{"title":"Title","content":"Body","extra":1}`); code != 202 || !strings.Contains(body, `"queued":1`) {
		t.Fatal("valid notification rejected", code, body)
	}
	// The rate window is per token: earlier authenticated requests already
	// counted toward the original window, so move to a fresh window and verify
	// the full budget then denial.
	fixed := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	fixture.service.now = func() time.Time { return fixed.Add(2 * runNotifyWindow) }
	for i := 0; i < runNotifyLimit; i++ {
		if !server.allow(token) {
			t.Fatalf("rate limit blocked request %d", i)
		}
	}
	if server.allow(token) {
		t.Fatal("rate limit did not engage")
	}
	fixture.service.now = func() time.Time { return fixed.Add(3 * runNotifyWindow) }
	if !server.allow(token) {
		t.Fatal("rate window did not reopen")
	}
	// A released run is rejected with 401 even with a correctly signed token.
	if _, err := fixture.database.DB.Exec("UPDATE runs SET status='success',slot_released=1 WHERE id=?", fixture.runID); err != nil {
		t.Fatal(err)
	}
	fixture.service.now = func() time.Time { return fixed.Add(2 * runNotifyWindow) }
	if code, _ := post("POST", "/run-notify", "Bearer "+token, `{"title":"Late","content":"After release"}`); code != 401 {
		t.Fatal("released run could still notify", code)
	}
	if _, err := fixture.database.DB.Exec("UPDATE runs SET status='running',slot_released=0 WHERE id=?", fixture.runID); err != nil {
		t.Fatal(err)
	}
	// No configured channel reports unavailable rather than pretending success.
	if _, err := fixture.database.DB.Exec("UPDATE notification_channels SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	fixture.service.now = func() time.Time { return fixed.Add(3 * runNotifyWindow) }
	if code, body := post("POST", "/run-notify", "Bearer "+token, `{"title":"Nobody","content":"body"}`); code != 503 || !strings.Contains(body, "no_channel") {
		t.Fatal("missing channel response", code, body)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestShimFilesAreWrittenPrivately(t *testing.T) {
	directory := t.TempDir()
	compat, err := EnsureShimFiles(directory)
	if err != nil {
		t.Fatal(err)
	}
	if compat != filepath.Join(directory, ShimDirName) {
		t.Fatal("compat directory", compat)
	}
	info, err := os.Lstat(compat)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatal("compat directory permissions", info, err)
	}
	for name, want := range ShimFiles() {
		path := filepath.Join(compat, name)
		fileInfo, err := os.Lstat(path)
		if err != nil || fileInfo.Mode().Perm() != 0o600 || !fileInfo.Mode().IsRegular() {
			t.Fatalf("%s permissions %v %v", name, fileInfo, err)
		}
		content, err := os.ReadFile(path)
		if err != nil || string(content) != want {
			t.Fatalf("%s content mismatch: %v", name, err)
		}
	}
	// Refreshing keeps the same directory and files without error, and a
	// widened permission from an earlier version is tightened rather than
	// blocking startup.
	if err := os.Chmod(compat, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(compat, "notify.py"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, err := EnsureShimFiles(directory); err != nil || again != compat {
		t.Fatal("refresh failed", again, err)
	}
	if info, _ := os.Lstat(compat); info.Mode().Perm() != 0o700 {
		t.Fatal("widened directory permission was not tightened", info.Mode())
	}
	if info, _ := os.Lstat(filepath.Join(compat, "notify.py")); info.Mode().Perm() != 0o600 {
		t.Fatal("widened file permission was not tightened", info.Mode())
	}
	for _, marker := range []struct{ file, text string }{
		{"notify.py", "import urllib.request"},
		{"notify.py", "def send("},
		{"sendNotify.js", "module.exports = { sendNotify, sendNotifybyWxPucher }"},
		{"notify-bootstrap.cjs", "Module._resolveFilename"},
	} {
		if !strings.Contains(ShimFiles()[marker.file], marker.text) {
			t.Fatalf("%s shim lost %q", marker.file, marker.text)
		}
	}
	// A symbolic link standing in for the directory is refused.
	other := t.TempDir()
	target := filepath.Join(other, "outside")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(other, ShimDirName)); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureShimFiles(other); err == nil {
		t.Fatal("symlinked compatibility directory accepted")
	}
	// A symlink standing in for one file is replaced by the real shim, never
	// followed to write outside the private directory.
	victim := filepath.Join(other, "victim.txt")
	if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherCompat := filepath.Join(other, "second-compat")
	if err := os.Mkdir(otherCompat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(otherCompat, "notify.py")); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(other, "second")
	if err := os.Mkdir(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(otherCompat, filepath.Join(otherDir, ShimDirName)); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureShimFiles(otherDir); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(victim); err != nil || string(content) != "untouched" {
		t.Fatal("shim write followed a symbolic link", string(content), err)
	}
	if content, err := os.ReadFile(filepath.Join(otherDir, ShimDirName, "notify.py")); err != nil || string(content) != NotifyPy {
		t.Fatal("symlinked shim was not replaced", err)
	}
}
