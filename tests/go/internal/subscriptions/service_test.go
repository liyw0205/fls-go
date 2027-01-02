package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

type fixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	dataDir  string
	receipts *operations.Service
	tasks    *tasks.Service
	queue    *jobs.Service
	service  *Service
	seq      int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	receipts := operations.New(database)
	taskService := tasks.New(database, receipts)
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 4})
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(database, receipts, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	service.SetTaskService(taskService)
	service.SetQueue(queue)
	if err := queue.Register(SyncKind, service.Handler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = queue.Stop(stopCtx)
	})
	return &fixture{t: t, ctx: ctx, database: database, dataDir: dataDir, receipts: receipts, tasks: taskService, queue: queue, service: service}
}

func (f *fixture) start() {
	if err := f.queue.Start(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) request() operations.Request {
	f.seq++
	id := fmt.Sprintf("%032x", f.seq)
	return operations.Request{Principal: "admin", RequestID: id, Key: id}
}

func (f *fixture) input(repositoryURL string) Input {
	return Input{Name: "Demo Repo", RepositoryURL: repositoryURL, TargetDir: "demo", Extensions: "py,sh", UseTaskJSON: true, AutoAdd: true, AutoRemove: true, Enabled: true, TaskEnabled: true}
}

func (f *fixture) create(input Input) Subscription {
	f.t.Helper()
	receipt, err := f.service.Create(f.ctx, f.request(), input)
	if err != nil {
		f.t.Fatalf("create subscription: %v", err)
	}
	var result struct {
		Subscription Subscription `json:"subscription"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Subscription.ID == "" {
		f.t.Fatalf("decode create receipt %s: %v", receipt.Result, err)
	}
	return result.Subscription
}

func (f *fixture) get(id string) Subscription {
	f.t.Helper()
	item, err := f.service.Get(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return item
}

func (f *fixture) managed(id string) []ManagedTask {
	f.t.Helper()
	items, err := f.service.ListManagedTasks(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return items
}

func (f *fixture) waitJob(principal, id string) jobs.Job {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		job, err := f.queue.Get(f.ctx, principal, id)
		if err != nil {
			f.t.Fatal(err)
		}
		switch job.Status {
		case "succeeded", "failed", "cancelled", "partial", "unknown", "rejected":
			return job
		}
		time.Sleep(15 * time.Millisecond)
	}
	f.t.Fatalf("job %s did not finish", id)
	return jobs.Job{}
}

func (f *fixture) syncNow(id string) SyncResult {
	f.t.Helper()
	submission, err := f.service.SubmitSync(f.ctx, f.request(), id, time.Time{})
	if err != nil {
		f.t.Fatalf("submit sync: %v", err)
	}
	job := f.waitJob("admin", submission.Job.ID)
	if job.Status != "succeeded" {
		f.t.Fatalf("sync job %s: %s %s", job.Status, job.Code, job.Message)
	}
	var result SyncResult
	if err := json.Unmarshal(job.Result, &result); err != nil {
		f.t.Fatalf("decode sync result %s: %v", job.Result, err)
	}
	return result
}

func (f *fixture) taskByName(name string) tasks.Task {
	f.t.Helper()
	page, err := f.tasks.List(f.ctx, 1, 100, "", "", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Name == name {
			return item
		}
	}
	f.t.Fatalf("task %q not found among %d tasks", name, page.Total)
	return tasks.Task{}
}

func fileURL(dir string) string {
	return "file://" + dir
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	globalConfig := filepath.Join(filepath.Dir(dir), "git-global.config")
	if err := os.WriteFile(globalConfig, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+globalConfig, "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeRepoFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "init", "-q", "-b", "main")
	return dir
}

func commitRepo(t *testing.T, dir, message string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		writeRepoFile(t, dir, name, body)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", message)
}

func ptr(value string) *string { return &value }

func TestSubscriptionCRUDValidationAndRevisionChecks(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{"scripts/a.py": "print(1)\n"})
	input := f.input(fileURL(repo))
	input.Cron = "0 3 * * *"
	item := f.create(input)
	if !idPattern.MatchString(item.ID) || item.Revision != 1 || item.Extensions != "py,sh" || item.NextRunAt == nil || item.CreatedAt == "" {
		t.Fatalf("unexpected created subscription: %+v", item)
	}
	if item.TargetDir != "demo" || !item.Enabled || !item.AutoAdd || !item.TaskEnabled {
		t.Fatalf("created fields lost: %+v", item)
	}

	duplicate := f.input(fileURL(repo))
	duplicate.Name = "Another"
	if _, err := f.service.Create(f.ctx, f.request(), duplicate); !errors.Is(err, ErrTarget) {
		t.Fatalf("duplicate target error = %v, want ErrTarget", err)
	}

	invalid := []struct {
		name string
		edit func(*Input)
	}{
		{"empty name", func(in *Input) { in.Name = "  " }},
		{"dot target", func(in *Input) { in.TargetDir = "." }},
		{"parent target", func(in *Input) { in.TargetDir = ".." }},
		{"ftp url", func(in *Input) { in.RepositoryURL = "ftp://example.test/repo" }},
		{"userinfo url", func(in *Input) { in.RepositoryURL = "https://user@example.test/repo" }},
		{"bad cron", func(in *Input) { in.Cron = "every minute" }},
		{"bad extension", func(in *Input) { in.Extensions = "py,!!" }},
		{"bad whitelist", func(in *Input) { in.Whitelist = "(" }},
		{"missing collection", func(in *Input) { in.CollectionID = ptr("col_00000000000000000000000000000000") }},
		{"malformed collection", func(in *Input) { in.CollectionID = ptr("bad id") }},
	}
	for _, tc := range invalid {
		candidate := f.input(fileURL(repo))
		candidate.TargetDir = "invalid"
		tc.edit(&candidate)
		if _, err := f.service.Create(f.ctx, f.request(), candidate); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: error = %v, want ErrInvalid", tc.name, err)
		}
	}

	second := f.input(fileURL(repo))
	second.Name = "Second"
	second.TargetDir = "other"
	secondItem := f.create(second)
	if secondItem.Revision != 1 || secondItem.NextRunAt != nil {
		t.Fatalf("second subscription: %+v", secondItem)
	}
	page, err := f.service.List(f.ctx, 1, 20)
	if err != nil || page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("list page: %+v, %v", page, err)
	}

	conflict := second
	conflict.TargetDir = "demo"
	if _, err := f.service.Update(f.ctx, f.request(), secondItem.ID, 1, conflict); !errors.Is(err, ErrTarget) {
		t.Fatalf("update target conflict error = %v, want ErrTarget", err)
	}

	update := input
	update.Name = "Renamed"
	update.Cron = ""
	update.Blacklist = "skip"
	if _, err := f.service.Update(f.ctx, f.request(), item.ID, 99, update); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update error = %v, want ErrStale", err)
	}
	request := f.request()
	updatedReceipt, err := f.service.Update(f.ctx, request, item.ID, 1, update)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.service.Update(f.ctx, request, item.ID, 1, update)
	if err != nil || replay.ID != updatedReceipt.ID {
		t.Fatalf("update replay: %+v, %v", replay, err)
	}
	updated := f.get(item.ID)
	if updated.Name != "Renamed" || updated.Revision != 2 || updated.Cron != "" || updated.NextRunAt != nil || updated.Blacklist != "skip" {
		t.Fatalf("updated subscription: %+v", updated)
	}

	if _, err := f.service.Delete(f.ctx, f.request(), item.ID, 1); !errors.Is(err, ErrStale) {
		t.Fatalf("stale delete error = %v, want ErrStale", err)
	}
	deletedReceipt, err := f.service.Delete(f.ctx, f.request(), item.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	var deleted map[string]any
	if err := json.Unmarshal(deletedReceipt.Result, &deleted); err != nil || deleted["deleted"] != true || deleted["tasks_retained"] != true {
		t.Fatalf("delete receipt: %s (%v)", deletedReceipt.Result, err)
	}
	if _, err := f.service.Get(f.ctx, item.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("deleted subscription lookup error = %v", err)
	}
	if _, err := f.service.Delete(f.ctx, f.request(), item.ID, 2); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("delete missing error = %v", err)
	}
}

func TestSyncReconcilesTasksJSONFiltersAndRemoves(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	tasksOne := `{"name":"demo","tasks":[
	{"name":"Check A","command":"task a.py","cron":"0 6 * * *","remark":"first","config_path":"config.json"},
	{"name":"Check B","command":"cd checkbox || exit 1\npython3 b.py","remark":"second"},
	{"name":"Skip C","command":"task c.sh"}
]}`
	commitRepo(t, repo, "initial", map[string]string{
		"scripts/tasks.json":    tasksOne,
		"scripts/a.py":          "print('a')\n",
		"scripts/checkbox/b.py": "print('b')\n",
		"scripts/c.sh":          "echo c\n",
		"scripts/config.json":   "{}\n",
		"scripts/ignored.txt":   "x\n",
	})
	input := f.input(fileURL(repo))
	input.Blacklist = "Skip"
	item := f.create(input)
	f.start()

	result := f.syncNow(item.ID)
	if result.Source != "tasks_json" || result.Found != 3 || result.Matched != 2 || result.Created != 2 || result.Skipped != 1 || result.Deleted != 0 || result.Head == "" || result.Path != "demo" {
		t.Fatalf("first sync result: %+v", result)
	}
	if len(result.FilteredNames) != 1 || result.FilteredNames[0] != "Skip C" {
		t.Fatalf("filtered names: %+v", result.FilteredNames)
	}
	managed := f.managed(item.ID)
	if len(managed) != 2 {
		t.Fatalf("managed tasks: %+v", managed)
	}
	scriptsDir := filepath.Join(f.dataDir, "scripts", "demo", "scripts")
	prefix := "cd '" + scriptsDir + "' || exit 1\n"
	taskA := f.taskByName("Check A")
	if taskA.Command != prefix+"task demo/scripts/a.py" || taskA.Cron != "0 6 * * *" || taskA.Remark != "first" || taskA.ConfigPath == nil || *taskA.ConfigPath != "demo/scripts/config.json" || !taskA.Enabled {
		t.Fatalf("task A: %+v", taskA)
	}
	taskB := f.taskByName("Check B")
	if taskB.Command != prefix+"cd checkbox || exit 1\npython3 b.py" || taskB.ConfigPath != nil || taskB.Cron != "" || taskB.Remark != "second" {
		t.Fatalf("task B: %+v", taskB)
	}
	sub := f.get(item.ID)
	if sub.LastStatus != "success" || sub.LastSyncedAt == nil || sub.TaskCount != 2 {
		t.Fatalf("subscription status after sync: %+v", sub)
	}
	headOne := result.Head
	writeRepoFile(t, scriptsDir, "user-notes.txt", "keep me\n")

	tasksTwo := `{"name":"demo","tasks":[
	{"name":"Check A","command":"task a.py --fast","cron":"0 6 * * *","remark":"first","config_path":"config.json"},
	{"name":"Check B","command":"cd checkbox || exit 1\npython3 b.py","remark":"second"},
	{"name":"Check D","command":"task d.py"}
]}`
	commitRepo(t, repo, "update", map[string]string{
		"scripts/tasks.json": tasksTwo,
		"scripts/d.py":       "print('d')\n",
	})
	result = f.syncNow(item.ID)
	if result.Updated != 1 || result.Created != 1 || result.Unchanged != 1 || result.Deleted != 0 {
		t.Fatalf("second sync result: %+v", result)
	}
	if result.Head == headOne {
		t.Fatalf("head did not advance: %s", result.Head)
	}
	if _, err := os.Stat(filepath.Join(scriptsDir, "user-notes.txt")); err != nil {
		t.Fatalf("untracked file was removed by pull: %v", err)
	}
	taskA = f.taskByName("Check A")
	if !strings.HasSuffix(taskA.Command, "task demo/scripts/a.py --fast") {
		t.Fatalf("task A was not updated: %+v", taskA)
	}
	if taskD := f.taskByName("Check D"); taskD.Command != prefix+"task demo/scripts/d.py" || taskD.Cron != "" {
		t.Fatalf("task D: %+v", taskD)
	}

	tasksThree := `{"tasks":[{"name":"Check D","command":"task d.py","cron":"not a cron"}]}`
	commitRepo(t, repo, "bad cron", map[string]string{"scripts/tasks.json": tasksThree})
	result = f.syncNow(item.ID)
	if result.Deleted != 2 || result.Updated != 0 || result.Unchanged != 1 || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "Check D") {
		t.Fatalf("third sync result: %+v", result)
	}
	managed = f.managed(item.ID)
	if len(managed) != 1 || managed[0].Name != "Check D" || managed[0].Cron != "" {
		t.Fatalf("managed tasks after removal: %+v", managed)
	}
	taskPage, err := f.tasks.List(f.ctx, 1, 100, "", "", nil)
	if err != nil || taskPage.Total != 1 {
		t.Fatalf("tasks after removal: %+v, %v", taskPage, err)
	}
}

func TestSyncScanFallbackAndAutoAddGate(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{
		"scripts/run.sh":      "#!/bin/sh\necho hi\n",
		"scripts/sub/calc.py": "print(1)\n",
		"scripts/README.md":   "# doc\n",
	})
	input := f.input(fileURL(repo))
	input.AutoAdd = false
	item := f.create(input)
	f.start()

	result := f.syncNow(item.ID)
	if result.Source != "scan" || result.Found != 2 || result.Matched != 2 || result.Created != 0 || result.Skipped != 2 {
		t.Fatalf("gated sync result: %+v", result)
	}
	if len(f.managed(item.ID)) != 0 {
		t.Fatalf("tasks created despite auto_add=false: %+v", f.managed(item.ID))
	}

	updated := input
	updated.AutoAdd = true
	if _, err := f.service.Update(f.ctx, f.request(), item.ID, 1, updated); err != nil {
		t.Fatal(err)
	}
	result = f.syncNow(item.ID)
	if result.Created != 2 || result.Source != "scan" || result.Skipped != 0 {
		t.Fatalf("enabled sync result: %+v", result)
	}
	run := f.taskByName("run")
	if run.Command != "task demo/scripts/run.sh" || run.Cron != "" || run.ConfigPath != nil || !run.Enabled {
		t.Fatalf("run task: %+v", run)
	}
	calc := f.taskByName("calc")
	if calc.Command != "task demo/scripts/sub/calc.py" {
		t.Fatalf("calc task: %+v", calc)
	}
	if len(f.managed(item.ID)) != 2 {
		t.Fatalf("managed tasks: %+v", f.managed(item.ID))
	}
}

func TestSyncAutoRemoveGateAndDeleteRetainsTasks(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{
		"scripts/a.py": "print(1)\n",
		"scripts/b.py": "print(2)\n",
	})
	input := f.input(fileURL(repo))
	input.AutoRemove = false
	item := f.create(input)
	f.start()
	if result := f.syncNow(item.ID); result.Created != 2 {
		t.Fatalf("initial sync: %+v", result)
	}
	gitRun(t, repo, "rm", "-q", "scripts/b.py")
	gitRun(t, repo, "commit", "-q", "-m", "remove b")
	result := f.syncNow(item.ID)
	if result.Deleted != 0 || result.Created != 0 || result.Unchanged != 2 {
		t.Fatalf("auto_remove=false sync: %+v", result)
	}
	if len(f.managed(item.ID)) != 2 {
		t.Fatalf("tasks removed despite auto_remove=false: %+v", f.managed(item.ID))
	}
	if _, err := f.service.Delete(f.ctx, f.request(), item.ID, 1); err != nil {
		t.Fatal(err)
	}
	page, err := f.tasks.List(f.ctx, 1, 100, "", "", nil)
	if err != nil || page.Total != 2 {
		t.Fatalf("tasks should be retained after subscription delete: %+v, %v", page, err)
	}
	if _, err := f.service.Get(f.ctx, item.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("deleted subscription lookup error = %v", err)
	}
}

func TestSubmitSyncIdempotencyActiveGuardAndSchedulerDispatch(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{"scripts/a.py": "print(1)\n"})
	input := f.input(fileURL(repo))
	input.Cron = "0 3 * * *"
	item := f.create(input)

	blocked := make(chan struct{})
	release := make(chan struct{})
	if err := f.queue.Register("test.block", func(ctx context.Context, _ jobs.Job, _ jobs.Progress) (operations.Change, error) {
		close(blocked)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return operations.Change{State: "succeeded"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	f.start()
	if _, err := f.queue.Submit(f.ctx, operations.Request{Principal: "admin", RequestID: strings.Repeat("f", 32), Key: strings.Repeat("f", 32), Intent: operations.Intent{Kind: "test.block", ResourceType: "job"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking job did not start")
	}
	submission, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := f.service.History(f.ctx, "admin", item.ID, 1, 1)
	if err != nil || len(queued.Items) != 1 || queued.Items[0].ID != submission.Job.ID || queued.Items[0].RequestID != submission.Operation.RequestID || queued.Items[0].Status != "queued" || queued.Items[0].Result != nil {
		t.Fatalf("history immediately after admission: %+v, %v", queued, err)
	}
	if _, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, time.Time{}); !errors.Is(err, ErrActive) {
		t.Fatalf("second sync error = %v, want ErrActive", err)
	}
	if _, err := f.service.Delete(f.ctx, f.request(), item.ID, 1); !errors.Is(err, ErrActive) {
		t.Fatalf("delete during sync error = %v, want ErrActive", err)
	}
	scheduledAt := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	if _, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, scheduledAt); !errors.Is(err, ErrActive) {
		t.Fatalf("scheduled sync during active sync error = %v, want ErrActive", err)
	}
	close(release)
	if job := f.waitJob("admin", submission.Job.ID); job.Status != "succeeded" {
		t.Fatalf("manual sync job: %+v", job)
	}

	first, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, scheduledAt)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, scheduledAt)
	if err != nil {
		t.Fatal(err)
	}
	if second.Job.ID != first.Job.ID || second.Operation.ID != first.Operation.ID {
		t.Fatalf("scheduled replay created another job: %s vs %s", first.Job.ID, second.Job.ID)
	}
	if job := f.waitJob("admin", first.Job.ID); job.Status != "succeeded" {
		t.Fatalf("scheduled sync job: %+v", job)
	}

	source, err := f.service.SchedulerSource(f.ctx)
	if err != nil || len(source) != 1 || source[0].ID != item.ID || !source[0].Enabled || source[0].Cron != "0 3 * * *" {
		t.Fatalf("scheduler source: %+v, %v", source, err)
	}

	disabled := input
	disabled.Enabled = false
	if _, err := f.service.Update(f.ctx, f.request(), item.ID, 1, disabled); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, scheduledAt.Add(time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("scheduled sync on disabled subscription error = %v, want ErrInvalid", err)
	}
	source, err = f.service.SchedulerSource(f.ctx)
	if err != nil || len(source) != 0 {
		t.Fatalf("disabled subscription still scheduled: %+v, %v", source, err)
	}

	enabled := input
	enabled.Enabled = true
	if _, err := f.service.Update(f.ctx, f.request(), item.ID, 2, enabled); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.NewRuntime(f.tasks); err != nil {
		t.Fatal(err)
	}
	entry := scheduler.Entry{TaskID: item.ID, TaskName: item.Name, Cron: "0 3 * * *", NextReal: scheduledAt.Add(2 * time.Hour), NextVirtual: scheduledAt.Add(2 * time.Hour)}
	dispatch, err := f.service.dispatchSync(f.ctx, entry)
	if err != nil || dispatch.State != "accepted" || dispatch.OperationID == "" {
		t.Fatalf("dispatch result: %+v, %v", dispatch, err)
	}
	var dispatchedJob string
	if err := f.database.DB.QueryRowContext(f.ctx, "SELECT id FROM jobs WHERE operation_id=?", dispatch.OperationID).Scan(&dispatchedJob); err != nil {
		t.Fatal(err)
	}
	if job := f.waitJob("scheduler", dispatchedJob); job.Status != "succeeded" {
		t.Fatalf("dispatched sync job: %+v", job)
	}
	after := f.get(item.ID)
	if after.LastStatus != "success" || after.NextRunAt == nil {
		t.Fatalf("subscription status not updated after scheduled dispatch: %+v", after)
	}
	nextRun, parseErr := time.Parse(time.RFC3339Nano, *after.NextRunAt)
	if parseErr != nil || !nextRun.After(entry.NextReal) {
		t.Fatalf("next_run_at was not advanced past the dispatch time: %s (%v)", *after.NextRunAt, parseErr)
	}
}

func TestSyncReadsQinglongDeclarationsAndDependence(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	sample := "taskname = ['签到 A']\ntaskcron = ['0 0 8 * * 1']\ntaskcommand = ['checkin_a.py']\n"
	checkinB := "# 任务名称: 每日签到\n# 定时规则: 0 0 9 * * 0\nprint('b')\n"
	commitRepo(t, repo, "qinglong layout", map[string]string{
		"scripts/sample_task.py": sample,
		"scripts/checkin_a.py":   "print('a')\n",
		"scripts/checkin_b.py":   checkinB,
		"scripts/notify.py":      "def send():\n    pass\n",
	})
	input := f.input(fileURL(repo))
	input.Dependence = "notify"
	item := f.create(input)
	if item.Dependence != "notify" {
		t.Fatalf("dependence was not persisted: %+v", item)
	}
	f.start()

	result := f.syncNow(item.ID)
	if result.Source != "qinglong" || result.Created != 2 || result.Dependence != 1 || result.Found != 3 || result.Matched != 2 {
		t.Fatalf("sync result: %+v", result)
	}
	first := f.taskByName("签到 A")
	if first.Cron != "0 0 8 * * 0" || first.Command != "task demo/scripts/checkin_a.py" {
		t.Fatalf("declared task: %+v", first)
	}
	second := f.taskByName("每日签到")
	if second.Cron != "0 0 9 * * 6" || second.Command != "task demo/scripts/checkin_b.py" {
		t.Fatalf("header declared task: %+v", second)
	}
	page, err := f.tasks.List(f.ctx, 1, 100, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range page.Items {
		if strings.Contains(task.Name, "notify") || strings.Contains(task.Command, "notify") {
			t.Fatalf("dependency file became a task: %+v", task)
		}
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, "scripts", "demo", "scripts", "notify.py")); err != nil {
		t.Fatalf("dependency file was not copied: %v", err)
	}
}
