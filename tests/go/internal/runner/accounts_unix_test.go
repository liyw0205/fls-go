//go:build linux || android

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func seedRunAccounts(t *testing.T, db *store.Store) {
	t.Helper()
	for slot, v := range []string{"last-secret", "disabled-secret", "first-secret", "middle-secret"} {
		id := fmt.Sprintf("env_%032x", slot+1)
		resource := id
		if slot == 0 {
			resource = "MY_ACCOUNTS"
		}
		cipher, err := db.SealSecret("environment", resource, "value", []byte(v))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.DB.Exec(`INSERT INTO environment(id,key,slot,position,enabled,value_cipher,updated_at) VALUES(?,'MY_ACCOUNTS',?,?,?,?,'2026-12-15T00:00:00Z')`, id, slot, (slot+3)%4, slot != 1, cipher); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTaskDesignatedProcess(t *testing.T) {
	s, db, service, root := serviceFixture(t, 2)
	seedRunAccounts(t, db)
	writeScript(t, root, "sample.sh", `[ "$MY_ACCOUNTS" = 'last-secret&first-secret' ] || exit 12
[ "$#" = 3 ] && [ "$1" = 'now' ] && [ "$2" = 'two words' ] && [ -z "$3" ] || exit 14
printf 'selected=%s\n' "$MY_ACCOUNTS" >&2
`)
	task := runTask(t, service, 1, tasks.Input{Name: "Designated", Command: `task -l -m 2m sample.sh desi MY_ACCOUNTS 3 1 1 -- now 'two words' ''`, RandomDelay: tasks.Delay{Mode: "custom", Seconds: 5}})
	submission, err := s.Submit(context.Background(), runRequest(2), task.ID, task.Revision)
	if err != nil || *submission.Run.DelaySeconds != 0 || *submission.Run.TimeoutSeconds != 120 {
		t.Fatal(err, submission.Run)
	}
	run := awaitRun(t, s, submission.Run.ID)
	if run.Status != "success" {
		t.Fatal(run)
	}
	output := taskEnvironmentLog(t, s, run)
	if strings.Contains(output, "secret") || strings.Count(output, "selected=") != 1 {
		t.Fatalf("unexpected log %q", output)
	}
}

func TestConcurrentAccountStopAndTimeout(t *testing.T) {
	for _, status := range []string{"stopped", "timeout"} {
		t.Run(status, func(t *testing.T) {
			s, db, service, root := serviceFixture(t, 2)
			seedRunAccounts(t, db)
			writeScript(t, root, "wait.sh", `case "$MY_ACCOUNTS" in
 first-secret) key=a;; middle-secret) key=b;; *) touch unexpected; exit 12;; esac
trap 'touch "stopped-$key"; exit 0' TERM
touch "ready-$key"
while :; do sleep 0.05; done`)
			cmd := "task -m 0 wait.sh conc MY_ACCOUNTS"
			setTimeoutPolicy(t, db, `{"task_timeout_seconds":15}`)
			if status == "timeout" {
				cmd = "task -m 1s wait.sh conc MY_ACCOUNTS"
			}
			task := runTask(t, service, 1, tasks.Input{Name: "Cancel", Command: cmd})
			ctx := context.Background()
			submission, err := s.Submit(ctx, runRequest(2), task.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "scripts")
			awaitFile(t, filepath.Join(dir, "ready-a"))
			awaitFile(t, filepath.Join(dir, "ready-b"))
			if status == "stopped" {
				if *submission.Run.TimeoutSeconds != 15 {
					t.Fatal("zero overrode panel timeout")
				}
				if _, err = s.Stop(ctx, runRequest(3), submission.Run.ID); err != nil {
					t.Fatal(err)
				}
			}
			finished := awaitRun(t, s, submission.Run.ID)
			if !finished.SlotReleased || finished.Status != status {
				t.Fatal(finished)
			}
			for _, file := range []string{"stopped-a", "stopped-b"} {
				if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "unexpected")); !os.IsNotExist(err) {
				t.Fatal("another account started after stop")
			}
		})
	}
}

func TestTaskAccountOverrideAndOrdinarySelection(t *testing.T) {
	s, db, service, root := serviceFixture(t, 2)
	seedRunAccounts(t, db)
	writeScript(t, root, "ordinary.sh", `[ "$MY_ACCOUNTS" = 'first-secret' ] && [ "$#" = 0 ] || exit 11
	printf 'normal=%s\n' "$MY_ACCOUNTS"`)
	writeScript(t, root, "override.sh", `[ "$MY_ACCOUNTS" = 'custom&single-secret' ] || exit 12
printf 'custom&single-'; sleep 0.05; printf 'secret\n'`)
	env := map[string]*string{"MY_ACCOUNTS": envValue("custom&single-secret")}
	normal := runTask(t, service, 1, tasks.Input{Name: "Normal", Command: "task ordinary.sh now", RandomDelay: tasks.Delay{Mode: "custom", Seconds: 30}})
	override := runTask(t, service, 2, tasks.Input{Name: "Override", Command: "task override.sh conc MY_ACCOUNTS", Env: &env})
	for i, task := range []tasks.Task{normal, override} {
		submission, err := s.Submit(context.Background(), runRequest(i+3), task.ID, 1)
		if err != nil || *submission.Run.DelaySeconds != 0 {
			t.Fatal(err, submission.Run)
		}
		run := awaitRun(t, s, submission.Run.ID)
		if run.Status != "success" {
			t.Fatal(run)
		}
		if output := taskEnvironmentLog(t, s, run); output != []string{"normal=[redacted]\n", "[redacted]\n"}[i] {
			t.Fatal("wrong account or output count")
		}
	}
}

func TestConcurrentAccountProcessLimitAndRetrySnapshot(t *testing.T) {
	s, db, service, root := serviceFixture(t, 2)
	seedRunAccounts(t, db)
	writeScript(t, root, "parallel.sh", `case "$MY_ACCOUNTS" in
 first-secret) key=a;; middle-secret) key=b;; last-secret) key=c;; *) exit 12;; esac
[ "$#" = 1 ] && [ "$1" = 'conc' ] || exit 14
echo start >> "$key"
printf 'result=%s\n' "$MY_ACCOUNTS"
while [ ! -e release ]; do sleep 0.02; done
if [ "$key" = b ] && [ ! -e attempted ]; then touch attempted; exit 9; fi`)
	task := runTask(t, service, 1, tasks.Input{Name: "Parallel", Command: `task parallel.sh conc MY_ACCOUNTS -- conc`, Retry: tasks.Retry{Attempts: 1, IntervalSeconds: 5}})
	other := runTask(t, service, 2, tasks.Input{Name: "Other", Command: "printf done"})
	ctx := context.Background()
	first, err := s.Submit(ctx, runRequest(3), task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "scripts")
	awaitFile(t, filepath.Join(dir, "a"))
	awaitFile(t, filepath.Join(dir, "b"))
	queued, err := s.Submit(ctx, runRequest(4), other.ID, 1)
	if err != nil || queued.Run.Status != "queued" {
		t.Fatal(queued.Run, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "c")); !os.IsNotExist(err) {
		t.Fatal("third process exceeded capacity")
	}
	if _, err = db.DB.Exec(`UPDATE environment SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	failed := awaitRun(t, s, first.Run.ID)
	if failed.Status != "failed" || failed.RetryRunID == nil || *failed.ReturnCode != 9 {
		t.Fatal(failed)
	}
	if run := awaitRun(t, s, queued.Run.ID); run.Status != "success" {
		t.Fatal(run)
	}
	retry := awaitRun(t, s, *failed.RetryRunID)
	if retry.Status != "success" {
		t.Fatal(retry)
	}
	for _, name := range []string{"a", "b", "c"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != "start\nstart\n" {
			t.Fatal(name, string(data), err)
		}
	}
	for _, run := range []Run{failed, retry} {
		receipt, err := s.GetOperation(ctx, "admin", run.ID)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(receipt)
		output := taskEnvironmentLog(t, s, run)
		if strings.Contains(output+string(body), "secret") || strings.Count(output, "[redacted]") != 3 {
			t.Fatal("account leaked or output lost")
		}
	}
}

func TestQueuedAccountUsesOriginalSelection(t *testing.T) {
	s, db, service, root := serviceFixture(t, 1)
	seedRunAccounts(t, db)
	ctx := context.Background()
	writeScript(t, root, "snapshot.sh", `[ "$MY_ACCOUNTS" = 'middle-secret' ] || exit 16
echo ran`)
	holder := runTask(t, service, 11, tasks.Input{Name: "Hold", Command: "while [ ! -e release ]; do sleep 0.02; done"})
	task := runTask(t, service, 12, tasks.Input{Name: "Queued", Command: "task snapshot.sh conc MY_ACCOUNTS 2"})
	if _, err := s.Submit(ctx, runRequest(13), holder.ID, 1); err != nil {
		t.Fatal(err)
	}
	submission, err := s.Submit(ctx, runRequest(14), task.ID, 1)
	if err != nil || submission.Run.Status != "queued" {
		t.Fatal(err, submission.Run)
	}
	if _, err = db.DB.Exec(`UPDATE environment SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	writeScript(t, root, "release", "")
	run := awaitRun(t, s, submission.Run.ID)
	if run.Status != "success" || taskEnvironmentLog(t, s, run) != "ran\n" {
		t.Fatal(run)
	}
	if replay, err := s.Submit(ctx, runRequest(14), task.ID, 1); err != nil || replay.Run.ID != run.ID {
		t.Fatal("lost replay", err)
	}
	if _, err := s.Submit(ctx, runRequest(15), task.ID, 1); !errors.Is(err, ErrInvalid) {
		t.Fatal("no enabled accounts", err)
	}
	if _, err = db.DB.Exec(`UPDATE environment SET enabled=1 WHERE slot=0`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(ctx, runRequest(16), task.ID, 1); !errors.Is(err, ErrInvalid) {
		t.Fatal("out-of-bounds selection", err)
	}
	ordinary := runTask(t, service, 17, tasks.Input{Name: "Ordinary", Command: `printf '%s' "$MY_ACCOUNTS"`})
	request, err := s.Submit(ctx, runRequest(18), ordinary.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if output := taskEnvironmentLog(t, s, awaitRun(t, s, request.Run.ID)); output != "[redacted]" {
		t.Fatal("disabling other accounts exposed the primary one")
	}
}
