package runner

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
)

func TestDashboardCountsOwnershipLimitsAndDeletedTaskSnapshots(t *testing.T) {
	s, database := historyFixture(t)
	empty, err := s.ReadDashboard(t.Context(), "admin")
	if err != nil || empty.Tasks != (TaskCounts{}) || empty.Runs.Total != 0 || empty.Runs.Occupied != 0 || len(empty.Runs.ByStatus) != 11 || empty.RecentRuns == nil || len(empty.RecentRuns) != 0 {
		t.Fatal("empty dashboard shape drift", empty, err)
	}
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	at := "2026-12-12T00:00:00Z"
	for i := 1; i <= 3; i++ {
		if _, err := tx.Exec(`INSERT INTO tasks(id,name,command,enabled,created_at,updated_at) VALUES(?,'current','echo',?,?,?)`, fmt.Sprintf("task_%d", i), i != 3, at, at); err != nil {
			t.Fatal(err)
		}
	}
	statuses := []string{"queued", "retry_wait", "delaying", "starting", "running", "success", "failed", "timeout", "stopped", "start_failed", "unknown"}
	for i, status := range statuses {
		historyRow(t, tx, i+1, "admin", "", "historical name", "echo historical", status, "manual", at, i >= 5 && status != "unknown")
	}
	id := historyRow(t, tx, 12, "admin", "task_1", "deleted task name", "echo deleted snapshot", "failed", "cron", at, true)
	if _, err := tx.Exec("UPDATE runs SET return_code=7 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	historyRow(t, tx, 20, "other", "", "other principal", "echo secret-other", "success", "retry", "2026-12-12T01:00:00Z", true)
	if _, err := tx.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,created_at) VALUES('legacy','unbound','echo unbound','manual','unknown',0,?)`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("DELETE FROM tasks WHERE id='task_1'"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadDashboard(t.Context(), "admin")
	if err != nil || got.Tasks != (TaskCounts{Total: 2, Enabled: 1, Disabled: 1}) || got.Runs.Total != 12 || got.Runs.Occupied != 6 || len(got.RecentRuns) != DashboardRecentLimit {
		t.Fatal("dashboard counts/limit drift", got, err)
	}
	for _, status := range statuses {
		want := 1
		if status == "failed" {
			want = 2
		}
		if got.Runs.ByStatus[status] != want {
			t.Fatal("dashboard status count drift", status, got.Runs)
		}
	}
	for i, run := range got.RecentRuns {
		if run.ID != fmt.Sprintf("run_%032x", 12-i) || strings.Contains(run.Command, "secret-other") || run.TaskID != nil {
			t.Fatal("dashboard recent order/owner/deleted snapshot drift", run)
		}
	}
	if got.RecentRuns[0].TaskName != "deleted task name" || got.RecentRuns[0].ReturnCode == nil || *got.RecentRuns[0].ReturnCode != 7 || got.RecentRuns[1].ReturnCode != nil || got.RecentRuns[1].StartedAt != nil {
		t.Fatal("dashboard fabricated or lost execution evidence", got.RecentRuns)
	}
	other, err := s.ReadDashboard(t.Context(), "other")
	if err != nil || other.Tasks != got.Tasks || other.Runs.Total != 1 || other.Runs.Occupied != 0 || len(other.RecentRuns) != 1 || other.RecentRuns[0].Source != "retry" {
		t.Fatal("dashboard principal isolation drift", other, err)
	}
}

func TestDashboardRecentOrderMatchesRunHistoryAcrossTimezones(t *testing.T) {
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i, at := range []string{"2026-12-12T00:00:00Z", "2026-12-12T00:00:00.1Z", "2026-12-12T00:00:00.11Z", "2026-12-12T00:00:00.110000001Z", "2026-12-12T08:00:00.110000001+08:00"} {
		historyRow(t, tx, i+1, "admin", "", "ordered", "echo", "success", "manual", at, true)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	dashboard, err := s.ReadDashboard(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.List(t.Context(), "admin", Query{}, 1, DashboardRecentLimit)
	if err != nil || !reflect.DeepEqual(dashboard.RecentRuns, history.Items) {
		t.Fatal("dashboard and history ordering differ", dashboard, history, err)
	}
}

func TestDashboardCorruptionCancellationAndReadOnlyRecovery(t *testing.T) {
	s, database := historyFixture(t)
	for _, principal := range []string{"", "bad\n", strings.Repeat("x", 201), string([]byte{0xff})} {
		if _, err := s.ReadDashboard(t.Context(), principal); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid dashboard principal accepted", principal, err)
		}
	}
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	id := historyRow(t, tx, 1, "admin", "", "corrupt", "echo", "unknown", "manual", "2026-12-12T00:00:00Z", false)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"created_at", "start_at", "end_at"} {
		if _, err := database.DB.Exec("UPDATE runs SET "+column+"='invalid' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		got, err := s.ReadDashboard(t.Context(), "admin")
		if !errors.Is(err, operations.ErrCorrupt) || !reflect.DeepEqual(got, Dashboard{}) {
			t.Fatal("corrupt dashboard returned partial success", column, got, err)
		}
		if _, err := database.DB.Exec("UPDATE runs SET "+column+"='2026-12-12T00:00:00Z' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"tasks", "runs", "operations", "operation_events", "jobs", "run_submissions"} {
		for _, action := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, err := database.DB.Exec(fmt.Sprintf("CREATE TRIGGER dashboard_readonly_%s_%s BEFORE %s ON %s BEGIN SELECT RAISE(ABORT,'dashboard must be read only'); END", table, action, action, table)); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.ReadDashboard(ctx, "admin"); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled dashboard read succeeded", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := s.ReadDashboard(ctx, "admin")
	if err != nil || got.Runs.Total != 1 || got.Runs.Occupied != 1 || got.Runs.ByStatus["unknown"] != 1 {
		t.Fatal("dashboard wrote data or retained a failed read connection", got, err)
	}
}

func TestDashboardCountsAndRecentRunsShareSnapshotDuringWrites(t *testing.T) {
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES('task_snapshot','snapshot','echo','2026-12-12T00:00:00Z','2026-12-12T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	historyRow(t, tx, 1, "admin", "task_snapshot", "snapshot", "echo", "running", "manual", "2026-12-12T00:00:00Z", false)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 100; i++ {
			if err := func() error {
				tx, err := database.DB.BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				defer tx.Rollback()
				enabled, status := i%2 == 0, "success"
				if enabled {
					status = "running"
				}
				if _, err := tx.ExecContext(ctx, "UPDATE tasks SET enabled=?", enabled); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "UPDATE runs SET status=?,slot_released=?", status, !enabled); err != nil {
					return err
				}
				return tx.Commit()
			}(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 100; i++ {
		got, err := s.ReadDashboard(ctx, "admin")
		if err != nil || got.Tasks.Total != 1 || got.Runs.Total != 1 || len(got.RecentRuns) != 1 || got.Runs.Occupied != got.Tasks.Enabled || got.Runs.ByStatus["running"] != got.Tasks.Enabled || got.Runs.ByStatus[got.RecentRuns[0].Status] != 1 || got.RecentRuns[0].SlotReleased != (got.Tasks.Enabled == 0) {
			t.Fatal("dashboard mixed transactional states", got, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal("concurrent dashboard fixture failed", err)
	}
}
