package subscriptions

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/tasks"
)

func TestSyncResolvesTaskOptionsBeforePathFiltering(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "options", map[string]string{"scripts/tasks.json": `[
	{"name":"Daily","command":"task -m 60 -l './sub/daily item.py' now -- -l"},
	{"name":"Helpers","command":"task -l lib/helper.py now"}]`})
	in := f.input(fileURL(repo))
	in.Whitelist = `^sub/daily item\.py$`
	in.Dependence = `^lib/helper\.py$`
	item := f.create(in)
	f.start()
	result := f.syncNow(item.ID)
	if result.Created != 1 || !slices.Equal(result.DependenceFiles, []string{"lib/helper.py"}) {
		t.Fatalf("path filters: %+v", result)
	}
	if got := f.taskByName("Daily").Command; !strings.HasSuffix(got, "task -m 60 -l 'demo/scripts/sub/daily item.py' now -- -l") {
		t.Fatalf("task options lost: %s", got)
	}
}

func TestManagedUpdatePreservesManualPoliciesAndEnv(t *testing.T) {
	f := newFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{"tasks.json": `[{"name":"Daily","command":"task a.py"},{"name":"Second","command":"task b.py"}]`})
	item := f.create(f.input(fileURL(repo)))
	f.start()
	f.syncNow(item.ID)
	one, two := f.taskByName("Daily"), f.taskByName("Second")
	enabled, pinned := false, true
	input := tasks.Input{Name: one.Name, Command: one.Command, Enabled: &enabled, Pinned: &pinned, Notify: tasks.Notify{Mode: "default"}, RandomDelay: tasks.Delay{Mode: "custom", Seconds: 9}, Retry: tasks.Retry{Attempts: 2, IntervalSeconds: 40}, Env: &map[string]*string{"LOCAL": ptr("user-value")}}
	if _, err := f.tasks.Update(f.ctx, f.request(), one.ID, one.Revision, input); err != nil {
		t.Fatal(err)
	}
	commitRepo(t, repo, "updated", map[string]string{"tasks.json": `[{"name":"Daily","command":"task new.py","config_path":"cfg.json"},{"name":"Second","command":"task b.py"}]`})
	if result := f.syncNow(item.ID); result.Unchanged != 1 || result.Updated != 1 {
		t.Fatalf("second sync: %+v", result)
	}
	updated := f.taskByName("Daily")
	if updated.Enabled || !updated.Pinned || updated.Notify.Mode != "default" || updated.RandomDelay != input.RandomDelay || updated.Retry != input.Retry || !updated.EnvSet["LOCAL"] || updated.ConfigPath == nil || *updated.ConfigPath != "demo/cfg.json" {
		t.Fatalf("manual policy lost: %+v", updated)
	}
	tx, err := f.database.DB.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	loaded, err := f.tasks.LoadTasksByIDsTx(f.ctx, tx, []string{one.ID, two.ID, one.ID})
	if err != nil || len(loaded) != 2 || !reflect.DeepEqual(loaded[one.ID], updated) || !reflect.DeepEqual(loaded[two.ID], two) {
		t.Fatalf("batch did not match the individual tasks: %+v, %v", loaded, err)
	}
	if _, err := f.tasks.LoadTasksByIDsTx(f.ctx, tx, []string{one.ID, "missing"}); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("missing task: %v", err)
	}
}

func TestSyncRetainsOccupiedTaskAndReportsIt(t *testing.T) {
	f := newFixture(t)
	runs, err := runner.NewService(f.database, f.receipts, runner.Options{RuntimeRoot: f.dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err = runs.Start(f.ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
		defer cancel()
		if err := runs.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	f.tasks.SetRunCoordinator(runs)
	repo := newRepo(t)
	commitRepo(t, repo, "initial", map[string]string{"tasks.json": `[{"name":"Occupied","command":"sleep 60"}]`})
	item := f.create(f.input(fileURL(repo)))
	f.start()
	f.syncNow(item.ID)
	occupied := f.taskByName("Occupied")
	if _, err = runs.Submit(f.ctx, f.request(), occupied.ID, occupied.Revision); err != nil {
		t.Fatal(err)
	}
	commitRepo(t, repo, "remove", map[string]string{"tasks.json": "[]"})
	result := f.syncNow(item.ID)
	if result.BusySkipped != 1 || !slices.Equal(result.BusyNames, []string{"Occupied"}) || result.Deleted != 0 || len(f.managed(item.ID)) != 1 || f.get(item.ID).LastStatus != "partial" {
		t.Fatalf("busy skip: %+v", result)
	}
}
