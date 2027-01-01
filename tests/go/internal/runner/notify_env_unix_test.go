//go:build linux || android

package runner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

// scriptNotifyQueue runs real notification delivery jobs for script fan-out.
func scriptNotifyQueue(t *testing.T, db *store.Store, receipts *operations.Service, service *notify.Service) *jobs.Service {
	t.Helper()
	ctx := context.Background()
	queue, err := jobs.New(db, receipts, jobs.Options{Workers: 2, Queue: 64, PerKindLimit: map[string]int{notify.ScriptKind: operations.MaxOperations}})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(notify.ScriptKind, service.DeliveryHandler); err != nil {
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

// notifyFixture wires the real notify service, its loopback endpoint and the
// generated compatibility directory into the Runner, exactly like the app.
func notifyFixture(t *testing.T) (*Service, *tasks.Service, *store.Store, *notify.Service, *jobs.Service, string) {
	t.Helper()
	s, db, taskService, root := serviceFixture(t, 2)
	notifications := notify.New(db, s.ops)
	s.notifications = notifications
	compat, err := notify.EnsureShimFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	queue := scriptNotifyQueue(t, db, s.ops, notifications)
	server, err := notifications.StartRunServer(queue)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	s.SetNotifyCompat(server.URL(), compat)
	return s, taskService, db, notifications, queue, root
}

// notifyWebhookChannel creates one enabled webhook channel and returns the
// bodies its receiver saw.
func notifyWebhookChannel(t *testing.T, notifications *notify.Service, requestID int) chan string {
	t.Helper()
	bodies := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case bodies <- string(body):
		default:
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	url := server.URL
	body := `{"title":"$title","content":"$content"}`
	if _, err := notifications.Write(context.Background(), runRequest(requestID), "", 0, notify.Input{Name: "Script hook", Channel: "webhook", Enabled: true, Fields: map[string]notify.Patch{
		"WEBHOOK_URL": {Mode: "replace", Value: &url}, "WEBHOOK_BODY": {Mode: "replace", Value: &body},
	}}); err != nil {
		t.Fatal(err)
	}
	return bodies
}

func TestRunInjectsNotificationCapabilityAndCompatPaths(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is unavailable")
	}
	s, taskService, _, notifications, _, root := notifyFixture(t)
	compat := filepath.Join(root, notify.ShimDirName)
	writeScript(t, root, "notify-env.sh", "#!/bin/sh\nprintf 'token=%s\\n' \"$FLS_NOTIFY_TOKEN\"\nprintf 'url=%s\\n' \"$FLS_NOTIFY_URL\"\nprintf 'pythonpath=%s\\n' \"$PYTHONPATH\"\nprintf 'node-path=%s\\n' \"$NODE_PATH\"\nprintf 'node-options=%s\\n' \"$NODE_OPTIONS\"\n")
	task := runTask(t, taskService, 7100, tasks.Input{Name: "Notify env", Command: "task notify-env.sh"})
	submission, err := s.Submit(context.Background(), runRequest(7101), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, submission.Run.ID)
	log := taskEnvironmentLog(t, s, finished)
	token := ""
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "token=") {
			token = strings.TrimPrefix(line, "token=")
		}
	}
	wantToken, err := notifications.RunToken("admin", finished.ID)
	if err != nil || finished.Status != "success" || token != wantToken {
		t.Fatalf("run token not bound to this run: status=%s err=%v log=%s", finished.Status, err, log)
	}
	for _, want := range []string{
		"url=http://127.0.0.1:",
		"pythonpath=" + compat,
		"node-path=" + compat,
		"node-options=--require=\"" + filepath.Join(compat, "notify-bootstrap.cjs") + "\"",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %q in log: %s", want, log)
		}
	}
	// The debug path is a real Run too and keeps the same capability.
	writeScript(t, root, "debug-token.sh", "#!/bin/sh\nprintf 'token=%s\\n' \"$FLS_NOTIFY_TOKEN\"\n")
	debug, err := s.SubmitDebug(context.Background(), runRequest(7102), "debug-token.sh")
	if err != nil {
		t.Fatal(err)
	}
	debugRun := awaitRun(t, s, debug.Run.ID)
	debugToken := ""
	for _, line := range strings.Split(taskEnvironmentLog(t, s, debugRun), "\n") {
		if strings.HasPrefix(line, "token=") {
			debugToken = strings.TrimPrefix(line, "token=")
		}
	}
	if want, err := notifications.RunToken("admin", debugRun.ID); err != nil || debugToken != want {
		t.Fatalf("debug token not bound: %q %v", debugToken, err)
	}
}

func TestTaskPythonNotifyShimDeliversThroughPanelChannels(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is unavailable")
	}
	s, taskService, db, notifications, queue, root := notifyFixture(t)
	bodies := notifyWebhookChannel(t, notifications, 7200)
	writeScript(t, root, "notify-shim.py", "from notify import send\nsend('Python title', 'Python body')\nprint('after-send')\n")
	task := runTask(t, taskService, 7300, tasks.Input{Name: "Py notify", Command: "task notify-shim.py"})
	submission, err := s.Submit(context.Background(), runRequest(7301), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, submission.Run.ID)
	log := taskEnvironmentLog(t, s, finished)
	if finished.Status != "success" || !strings.Contains(log, "after-send") {
		t.Fatalf("python shim task failed: %s", log)
	}
	if !strings.Contains(log, "[fls-go] notification queued") {
		t.Fatalf("shim did not report queued: %s", log)
	}
	select {
	case body := <-bodies:
		if !strings.Contains(body, "Python title") || !strings.Contains(body, "Python body") {
			t.Fatal("delivered body mismatch", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("webhook channel never received the script notification")
	}
	var jobID string
	if err := db.DB.QueryRow("SELECT id FROM jobs WHERE kind=? ORDER BY created_at DESC LIMIT 1", notify.ScriptKind).Scan(&jobID); err != nil {
		t.Fatal("no script notification job", err)
	}
	page, err := notifications.ListDeliveries(context.Background(), queue, "admin", 1, 20)
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("delivery record missing: %+v %v", page, err)
	}
	var linked string
	if err := db.DB.QueryRow("SELECT json_extract(input_json,'$.script.run_id') FROM jobs WHERE id=?", jobID).Scan(&linked); err != nil || linked != finished.ID {
		t.Fatalf("job not bound to the run: %q %v", linked, err)
	}
}

func tokenFromLog(log string) string {
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "token=") {
			return strings.TrimPrefix(line, "token=")
		}
	}
	return ""
}

func TestTaskNodeNotifyShimAndRepositoryCopyPrecedence(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is unavailable")
	}
	s, taskService, _, notifications, _, root := notifyFixture(t)
	bodies := notifyWebhookChannel(t, notifications, 7400)
	writeScript(t, root, "notify-shim.js", "const { sendNotify } = require('./sendNotify');\n(async () => { await sendNotify('Node title', 'Node body'); console.log('after-send'); })();\n")
	task := runTask(t, taskService, 7500, tasks.Input{Name: "Node notify", Command: "task notify-shim.js"})
	submission, err := s.Submit(context.Background(), runRequest(7501), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, submission.Run.ID)
	log := taskEnvironmentLog(t, s, finished)
	if finished.Status != "success" || !strings.Contains(log, "after-send") || !strings.Contains(log, "[fls-go] notification queued") {
		t.Fatalf("node shim task failed: %s", log)
	}
	select {
	case body := <-bodies:
		if !strings.Contains(body, "Node title") || !strings.Contains(body, "Node body") {
			t.Fatal("delivered body mismatch", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("webhook channel never received the node script notification")
	}
	// A repository shipping its own sendNotify.js keeps using it: the bootstrap
	// only resolves modules the repository itself cannot.
	writeScript(t, root, "sendNotify.js", "module.exports = { sendNotify: async (t, d) => console.log('LOCAL-' + t + ':' + d) };\n")
	writeScript(t, root, "local-notify.js", "const { sendNotify } = require('./sendNotify');\nsendNotify('T', 'D');\n")
	task = runTask(t, taskService, 7600, tasks.Input{Name: "Local notify", Command: "task local-notify.js"})
	submission, err = s.Submit(context.Background(), runRequest(7601), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished = awaitRun(t, s, submission.Run.ID)
	if log := taskEnvironmentLog(t, s, finished); !strings.Contains(log, "LOCAL-T:D") {
		t.Fatalf("repository sendNotify.js was overridden: %s", log)
	}
	// An existing NODE_OPTIONS and PYTHONPATH value stays in place, with the
	// compat directory prepended rather than replacing user settings.
	writeScript(t, root, "env-merge.sh", "#!/bin/sh\nprintf 'pythonpath=%s\\n' \"$PYTHONPATH\"\nprintf 'node-options=%s\\n' \"$NODE_OPTIONS\"\n")
	keep := "keep-value"
	env := map[string]*string{"PYTHONPATH": &keep, "NODE_OPTIONS": &keep}
	task = runTask(t, taskService, 7650, tasks.Input{Name: "Env merge", Command: "task env-merge.sh", Env: &env})
	submission, err = s.Submit(context.Background(), runRequest(7651), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished = awaitRun(t, s, submission.Run.ID)
	log = taskEnvironmentLog(t, s, finished)
	compat := filepath.Join(root, notify.ShimDirName)
	if !strings.Contains(log, "pythonpath="+compat+":"+keep) || !strings.Contains(log, "node-options=--require=\""+filepath.Join(compat, "notify-bootstrap.cjs")+"\" "+keep) {
		t.Fatalf("existing import paths were dropped: %s", log)
	}
}

func TestRetrySignsAFreshRunToken(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is unavailable")
	}
	s, taskService, _, notifications, _, root := notifyFixture(t)
	writeScript(t, root, "notify-token.sh", "#!/bin/sh\nprintf 'token=%s\\n' \"$FLS_NOTIFY_TOKEN\"\nif [ ! -f \"$MARKER\" ]; then : > \"$MARKER\"; exit 7; fi\n")
	marker := filepath.Join(root, "notify-retry-marker")
	env := map[string]*string{"MARKER": &marker}
	task := runTask(t, taskService, 7700, tasks.Input{Name: "Token retry", Command: "task notify-token.sh", Env: &env, Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 5}})
	s.retryWait = func(int) time.Duration { return 5 * time.Millisecond }
	submission, err := s.Submit(context.Background(), runRequest(7701), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	first := awaitRun(t, s, submission.Run.ID)
	if first.RetryRunID == nil {
		t.Fatal("no retry scheduled", first)
	}
	second := awaitRun(t, s, *first.RetryRunID)
	firstToken, secondToken := tokenFromLog(taskEnvironmentLog(t, s, first)), tokenFromLog(taskEnvironmentLog(t, s, second))
	if firstToken == "" || secondToken == "" || firstToken == secondToken {
		t.Fatalf("retry reused the old token: %q vs %q", firstToken, secondToken)
	}
	if want, err := notifications.RunToken("admin", second.ID); err != nil || secondToken != want {
		t.Fatalf("retry token not bound to the new run: %v", err)
	}
	if want, err := notifications.RunToken("admin", first.ID); err != nil || firstToken != want {
		t.Fatalf("parent token not bound to the parent run: %v", err)
	}
	// The old token is revoked once the parent released its slot, so a script
	// that outlived its run cannot keep sending.
	queue, err := notifications.StartRunServer(scriptNotifyQueue(t, s.database, s.ops, notifications))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.Close()
	request, _ := http.NewRequest("POST", "http://"+strings.TrimPrefix(queue.URL(), "http://"), strings.NewReader(`{"title":"Late","content":"After the run"}`))
	request.Header.Set("Authorization", "Bearer "+firstToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("released run token accepted: %d", response.StatusCode)
	}
}

func TestRunInjectsNotificationTokenWithoutShimDir(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is unavailable")
	}
	s, taskService, db, notifications, _, root := notifyFixture(t)
	// A runner wired without a compatibility directory still injects the
	// capability and leaves the import path variables alone.
	server, err := notifications.StartRunServer(scriptNotifyQueue(t, db, s.ops, notifications))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	s.SetNotifyCompat(server.URL(), "")
	writeScript(t, root, "token-only.sh", "#!/bin/sh\nprintf 'token=%s\\n' \"$FLS_NOTIFY_TOKEN\"\nprintf 'pythonpath=<%s>\\n' \"$PYTHONPATH\"\n")
	task := runTask(t, taskService, 7800, tasks.Input{Name: "Token only", Command: "task token-only.sh"})
	submission, err := s.Submit(context.Background(), runRequest(7801), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, submission.Run.ID)
	log := taskEnvironmentLog(t, s, finished)
	if want, err := notifications.RunToken("admin", finished.ID); err != nil || tokenFromLog(log) != want {
		t.Fatalf("token missing without shim directory: %s", log)
	}
	if !strings.Contains(log, "pythonpath=<>") {
		t.Fatalf("import path changed without shims: %s", log)
	}
}

func TestScriptNotificationEnvironmentIsNotPersisted(t *testing.T) {
	s, taskService, _, _, _, root := notifyFixture(t)
	writeScript(t, root, "token-print.sh", "#!/bin/sh\nprintf 'token=%s\\n' \"$FLS_NOTIFY_TOKEN\"\n")
	task := runTask(t, taskService, 7900, tasks.Input{Name: "Secret check", Command: "task token-print.sh"})
	submission, err := s.Submit(context.Background(), runRequest(7901), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, submission.Run.ID)
	token := tokenFromLog(taskEnvironmentLog(t, s, finished))
	if token == "" {
		t.Fatal("token missing")
	}
	receipt, err := s.ops.Get(context.Background(), "admin", submission.Operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(receipt.Result), token) || strings.Contains(string(receipt.Result), "FLS_NOTIFY") {
		t.Fatal("operation receipt leaked notification credentials")
	}
	var results []string
	rows, err := s.database.DB.Query("SELECT result_json FROM operations WHERE principal='admin'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			t.Fatal(err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if strings.Contains(result, token) {
			t.Fatal("operation result leaked the run token", result)
		}
	}
}
