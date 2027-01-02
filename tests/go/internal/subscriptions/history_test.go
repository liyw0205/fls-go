package subscriptions

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

func TestHistoryScopesRequestsAndScheduledResults(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{"daily.py": "print(1)", "lib/notify.py": "pass", "omit.py": "pass"})
	in := f.input(fileURL(repo))
	in.Cron, in.Dependence, in.Blacklist = "0 3 * * *", `^lib/notify\.py$`, "omit"
	item := f.create(in)
	in.TargetDir = "other"
	other := f.create(in)
	f.start()
	page, err := f.service.History(f.ctx, "admin", item.ID, 1, 10)
	if err != nil || page.Items == nil || page.Total != 0 {
		t.Fatalf("empty page %+v, %v", page, err)
	}
	req := f.request()
	first, err := f.service.SubmitSync(f.ctx, req, item.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.service.SubmitSync(f.ctx, req, item.ID, time.Time{})
	if err != nil || replay.Job.ID != first.Job.ID {
		t.Fatalf("replay %s: %v", replay.Job.ID, err)
	}
	job := f.waitJob("admin", first.Job.ID)
	f.syncNow(other.ID)
	scheduled, err := f.service.SubmitSync(f.ctx, operations.Request{Principal: "scheduler"}, item.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.waitJob("scheduler", scheduled.Job.ID)
	// A fresh service must see durable history without an in-memory queue.
	fresh, err := New(f.database, f.receipts, f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	page, err = fresh.History(f.ctx, "admin", item.ID, 1, 1)
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.PageSize != 1 || page.Page != 1 {
		t.Fatalf("first page %+v, %v", page, err)
	}
	latest := page.Items[0]
	if latest.Trigger != "scheduled" || latest.ID != scheduled.Job.ID || latest.Result == nil || latest.Result.Unchanged != 1 || latest.RequestID != "" || latest.OperationID != "" || latest.Version != "" {
		t.Fatalf("scheduled %+v", latest)
	}
	data, _ := json.Marshal(latest)
	if strings.Contains(string(data), scheduled.Operation.RequestID) || strings.Contains(string(data), scheduled.Operation.ID) || strings.Contains(string(data), "principal") {
		t.Fatalf("private fields %s", data)
	}
	page, err = fresh.History(f.ctx, "admin", item.ID, 2, 1)
	if err != nil || page.Total != 2 || len(page.Items) != 1 {
		t.Fatalf("second page %+v, %v", page, err)
	}
	manual := page.Items[0]
	if manual.ID != job.ID || manual.Trigger != "manual" || manual.RequestID != req.RequestID || manual.OperationID != first.Operation.ID || manual.Version != job.Version || manual.Status != "succeeded" || manual.Result == nil || manual.Result.Created != 1 || !slices.Equal(manual.Result.DependenceFiles, []string{"lib/notify.py"}) || !slices.Equal(manual.Result.FilteredNames, []string{"omit"}) {
		t.Fatalf("manual %+v result %+v", manual, manual.Result)
	}
	page, err = fresh.History(f.ctx, "another", item.ID, 1, 10)
	if err != nil || page.Total != 1 || page.Items[0].ID != scheduled.Job.ID {
		t.Fatalf("foreign page %+v, %v", page, err)
	}
	if _, err = fresh.History(f.ctx, "admin", item.ID, 0, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid page %v", err)
	}
	if _, err = f.service.Delete(f.ctx, f.request(), item.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = fresh.History(f.ctx, "admin", item.ID, 1, 10); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("deleted %v", err)
	}
}

func TestHistoryReportsGitFailure(t *testing.T) {
	f := newFixture(t)
	item := f.create(f.input(fileURL(filepath.Join(t.TempDir(), "absent-repo"))))
	f.start()
	job, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	f.waitJob("admin", job.Job.ID)
	p, err := f.service.History(f.ctx, "admin", item.ID, 1, 10)
	if err != nil || len(p.Items) != 1 {
		t.Fatalf("history: %+v %v", p, err)
	}
	failed := p.Items[0]
	if failed.Status != "failed" || failed.Code != "sync_failed" || !strings.Contains(failed.Message, "git clone") || strings.Contains(failed.Message, "absent-repo") || failed.Result != nil || f.get(item.ID).LastMessage != failed.Message {
		t.Fatalf("failure: %+v", failed)
	}
}

func TestHistoryCancelsRunningPull(t *testing.T) {
	f := newFixture(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	item := f.create(f.input(server.URL + "/repo"))
	f.start()
	job, err := f.service.SubmitSync(f.ctx, f.request(), item.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("git did not start")
	}
	p, err := f.service.History(f.ctx, "admin", item.ID, 1, 10)
	if err != nil || len(p.Items) != 1 || p.Items[0].Progress == nil || p.Items[0].Progress.Phase != "pull" {
		t.Fatalf("pull %+v %v", p, err)
	}
	if _, err := f.queue.Cancel(f.ctx, f.request(), job.Job.ID, p.Items[0].Version); err != nil {
		t.Fatal(err)
	}
	finished := f.waitJob("admin", job.Job.ID)
	p, err = f.service.History(f.ctx, "admin", item.ID, 1, 10)
	if err != nil || len(p.Items) != 1 || p.Items[0].Status != "cancelled" || !p.Items[0].CancelRequested || f.get(item.ID).LastStatus != "cancelled" {
		t.Fatalf("cancel %+v %+v %v", p, finished, err)
	}
}

func TestSyncProgress(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{"a.py": "print(1)"})
	item := f.create(f.input(fileURL(repo)))
	var phases []string
	change, err := f.service.Handler(f.ctx, jobs.Job{ID: "job_00000000000000000000000000000001", Input: syncInput(item.ID)}, func(data json.RawMessage) error {
		var p struct {
			Phase string `json:"phase"`
		}
		if err := json.Unmarshal(data, &p); err != nil {
			t.Fatal(err)
		}
		phases = append(phases, p.Phase)
		return nil
	})
	if err != nil || change.State != "succeeded" || !slices.Equal(phases, []string{"pull", "discover", "reconcile"}) {
		t.Fatalf("phases=%v, state=%s err=%v", phases, change.State, err)
	}
}
