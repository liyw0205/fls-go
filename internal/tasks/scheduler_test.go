package tasks

import (
	"context"
	"strings"
	"testing"
	"time"
)

type reloadCounter struct{ count int }

func (r *reloadCounter) RequestReload() { r.count++ }

func TestTaskSchedulerNotificationsFollowCommitNotReplayOrRollback(t *testing.T) {
	s, db := fixture(t)
	changes := &reloadCounter{}
	s.SetScheduler(changes)
	in := input()
	in.Cron = "* * * * * *"
	task, receipt := created(t, s, 1, in)
	if changes.count != 1 || !strings.Contains(string(receipt.Result), `"state":"pending"`) {
		t.Fatal("save did not request plan application", changes.count, receipt)
	}
	if _, err := s.Create(context.Background(), request(1), in); err != nil || changes.count != 1 {
		t.Fatal("replay applied plan", err, changes.count)
	}
	if _, err := db.DB.Exec("CREATE TRIGGER reject_scheduler_change BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Flag(context.Background(), request(2), task.ID, 1, "enabled", false); err == nil || changes.count != 1 {
		t.Fatal("rollback notified plan", err, changes.count)
	}
	db.DB.Exec("DROP TRIGGER reject_scheduler_change")
	if _, err := s.Flag(context.Background(), request(2), task.ID, 1, "enabled", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Flag(context.Background(), request(3), task.ID, 2, "enabled", true); err != nil {
		t.Fatal("scheduled task could not enable", err)
	}
	if changes.count != 3 {
		t.Fatal("commit did not notify", changes.count)
	}
}

func TestTaskSchedulerClockReadsDefaultsAndRejectsInvalidValues(t *testing.T) {
	s, db := fixture(t)
	clock, err := s.SchedulerClock(context.Background())
	_, offset := time.Now().In(clock.Location).Zone()
	if err != nil || offset != 8*3600 || clock.Offset != 0 {
		t.Fatal("clock defaults", clock, err)
	}
	for _, raw := range []string{`{"timezone_offset_hours":-23,"panel_time_offset_seconds":-90}`, `{"timezone_offset_hours":0,"panel_time_offset_seconds":9223372036}`} {
		db.DB.Exec("UPDATE settings SET value_json=?", raw)
		if _, err := s.SchedulerClock(context.Background()); err != nil {
			t.Fatal("valid clock", raw, err)
		}
	}
	for _, raw := range []string{`{"timezone_offset_hours":null}`, `{"timezone_offset_hours":24}`, `{"panel_time_offset_seconds":1.5}`, `{"panel_time_offset_seconds":null}`, `{"panel_time_offset_seconds":9223372037}`, `{"timezone_offset_hours":8,"timezone_offset_hours":0}`} {
		db.DB.Exec("UPDATE settings SET value_json=?", raw)
		if _, err := s.SchedulerClock(context.Background()); err == nil {
			t.Fatal("invalid clock accepted", raw)
		}
	}
}
