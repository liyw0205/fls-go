//go:build linux || android

package runner

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/tasks"
)

func TestTaskLogTailLatestIdentityBoundsAndReadOnly(t *testing.T) {
	s, db, taskService, _ := serviceFixture(t, 1)
	ctx := context.Background()
	task := runTask(t, taskService, 1901, tasks.Input{Name: "Tail", Command: "printf old"})
	var runs []Run
	for _, n := range []int{1902, 1903} {
		submitted, err := s.Submit(ctx, runRequest(n), task.ID, task.Revision)
		if err != nil {
			t.Fatal(err)
		}
		runs = append(runs, awaitRun(t, s, submitted.Run.ID))
	}
	// Lexical order incorrectly puts .1Z before .11Z. The tail must use the
	// exact same instant order as history, without falling back to an old log.
	for i, stamp := range []string{"2026-12-19T00:00:00.1Z", "2026-12-19T00:00:00.11Z"} {
		if _, err := db.DB.Exec("UPDATE runs SET created_at=? WHERE id=?", stamp, runs[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	file, err := s.logs.OpenFile(*runs[1].LogID+".log", os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("多字节日志行\n", 40000) + "FINAL\n"
	if _, err = file.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	var before, after int
	if err = db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&before); err != nil {
		t.Fatal(err)
	}
	run, log, err := s.TailTaskLog(ctx, "admin", task.ID, 1200)
	if err != nil || run.ID != runs[1].ID || !strings.HasSuffix(log, "FINAL") || len(log) > 256<<10 || !utf8.ValidString(log) || len(strings.Split(log, "\n")) > 1200 {
		t.Fatal("invalid latest bounded tail", run, err, len(log))
	}
	if err = db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&after); err != nil || before != after {
		t.Fatal("tail wrote operation", before, after, err)
	}
	if _, _, err = s.TailTaskLog(ctx, "not-owner", task.ID, 400); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("cross principal read", err)
	}
	for _, lines := range []int{0, 1201} {
		if _, _, err = s.TailTaskLog(ctx, "admin", task.ID, lines); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid size accepted", err)
		}
	}
	// Replacing the latest log's identity must fail, never read the older Run.
	path := *runs[1].LogID + ".log"
	original, err := s.logs.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.logs.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.logs.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	replacement.WriteString("replacement")
	replacement.Close()
	replaced, err := s.logs.Lstat(path)
	if err != nil || os.SameFile(original, replaced) {
		t.Fatal("identity replacement fixture", err)
	}
	if _, _, err = s.TailTaskLog(ctx, "admin", task.ID, 400); !errors.Is(err, ErrLog) {
		t.Fatal("replaced log accepted", err)
	}
}
