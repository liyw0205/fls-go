package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
)

type reloadCounter struct{ count int }

func (r *reloadCounter) RequestReload() { r.count++ }

func TestCollectionSchedulerNotificationsOnlyFollowCommittedMembershipChanges(t *testing.T) {
	s, db := fixture(t)
	task, _ := created(t, s, 1, input())
	collection, _ := createdCollection(t, s, 2)
	empty, _ := createdCollection(t, s, 3)
	changes := &reloadCounter{}
	s.SetScheduler(changes)
	check := func(want int) {
		t.Helper()
		if changes.count != want {
			t.Fatalf("reload notifications = %d, want %d", changes.count, want)
		}
	}
	if _, err := s.UpdateCollection(t.Context(), request(4), empty.ID, 1, CollectionInput{Name: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(5), collection.ID, 1, members(task), false); err != nil {
		t.Fatal(err)
	}
	check(0)
	original := members(task)
	if _, err := s.ChangeCollectionMembers(t.Context(), request(6), collection.ID, 1, original, true); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := s.ChangeCollectionMembers(t.Context(), request(6), collection.ID, 1, original, true); err != nil {
		t.Fatal(err)
	}
	task, _ = s.Get(t.Context(), task.ID)
	if _, err := s.ChangeCollectionMembers(t.Context(), request(7), collection.ID, 2, members(task), true); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := db.DB.Exec("CREATE TRIGGER reject_collection_change BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(8), collection.ID, 2, members(task), false); err == nil {
		t.Fatal("forced rollback succeeded")
	}
	check(1)
	if _, err := db.DB.Exec("DROP TRIGGER reject_collection_change"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeCollectionMembers(t.Context(), request(8), collection.ID, 2, members(task), false); err != nil {
		t.Fatal(err)
	}
	check(2)
	if _, err := s.DeleteCollection(t.Context(), request(9), empty.ID, 2); err != nil {
		t.Fatal(err)
	}
	check(2)
	task, _ = s.Get(t.Context(), task.ID)
	if _, err := s.ChangeCollectionMembers(t.Context(), request(10), collection.ID, 3, members(task), true); err != nil {
		t.Fatal(err)
	}
	check(3)
	for range 2 {
		if _, err := s.DeleteCollection(t.Context(), request(11), collection.ID, 4); err != nil {
			t.Fatal(err)
		}
		check(4)
	}
}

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
	for _, raw := range []string{`{"timezone_offset_hours":-23,"panel_time_offset_seconds":-90,"task_timeout_seconds":null}`, `{"timezone_offset_hours":0,"panel_time_offset_seconds":9223372036}`} {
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

func TestReadTimeSettingsDefaultsValidationAndRevision(t *testing.T) {
	s, db := fixture(t)
	changes := &reloadCounter{}
	s.SetScheduler(changes)
	settings, err := s.ReadTimeSettings(context.Background())
	if err != nil || settings.Revision != 1 || settings.TimezoneOffsetHours != 8 || settings.PanelTimeOffsetSeconds != 0 {
		t.Fatal("time settings defaults", settings, err)
	}
	if _, err := db.DB.Exec("UPDATE settings SET revision=7, value_json=?", `{"timezone_offset_hours":-23,"panel_time_offset_seconds":9223372036,"secret":"synthetic","random_delay_seconds":null}`); err != nil {
		t.Fatal(err)
	}
	settings, err = s.ReadTimeSettings(context.Background())
	if err != nil || settings.Revision != 7 || settings.TimezoneOffsetHours != -23 || settings.PanelTimeOffsetSeconds != 9223372036 {
		t.Fatal("time settings explicit values", settings, err)
	}
	clock, err := s.SchedulerClock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, offset := time.Now().In(clock.Location).Zone()
	if offset != -23*3600 || clock.Offset != time.Duration(settings.PanelTimeOffsetSeconds)*time.Second {
		t.Fatal("time settings and scheduler clock disagree", settings, clock)
	}
	var revision int64
	var persisted string
	if err := db.DB.QueryRow("SELECT revision, value_json FROM settings WHERE singleton=1").Scan(&revision, &persisted); err != nil || revision != 7 || persisted != `{"timezone_offset_hours":-23,"panel_time_offset_seconds":9223372036,"secret":"synthetic","random_delay_seconds":null}` || changes.count != 0 {
		t.Fatal("time settings read mutated saved state or requested reload", revision, persisted, changes.count, err)
	}
	for _, raw := range []string{
		`{"timezone_offset_hours":null}`,
		`{"timezone_offset_hours":24}`,
		`{"panel_time_offset_seconds":1.5}`,
		`{"panel_time_offset_seconds":null}`,
		`{"panel_time_offset_seconds":9223372037}`,
		`{"timezone_offset_hours":8,"timezone_offset_hours":0}`,
	} {
		if _, err := db.DB.Exec("UPDATE settings SET value_json=?", raw); err != nil {
			t.Fatal(err)
		}
		if settings, err := s.ReadTimeSettings(context.Background()); !errors.Is(err, operations.ErrCorrupt) || settings != (TimeSettings{}) {
			t.Fatal("invalid persisted time settings accepted or partially exposed", raw, settings, err)
		}
	}
}

func TestParsePanelTimeOffsetsStrictObjectAndIntegerBounds(t *testing.T) {
	for _, test := range []struct {
		raw     string
		hours   int64
		seconds int64
	}{
		{raw: `{}`, hours: 8},
		{raw: `{"unrelated":{"token":"synthetic"}}`, hours: 8},
		{raw: `{"timezone_offset_hours":0}`, hours: 0},
		{raw: `{"panel_time_offset_seconds":-90}`, hours: 8, seconds: -90},
		{raw: `{"timezone_offset_hours":-23,"panel_time_offset_seconds":-9223372036}`, hours: -23, seconds: -9223372036},
		{raw: `{"timezone_offset_hours":23,"panel_time_offset_seconds":9223372036}`, hours: 23, seconds: 9223372036},
	} {
		hours, seconds, err := parsePanelTimeOffsets(test.raw)
		if err != nil || hours != test.hours || seconds != test.seconds {
			t.Fatal("valid panel time offsets rejected", test, hours, seconds, err)
		}
	}
	for _, raw := range []string{
		``, `null`, `[]`, `"settings"`, `{`, `{} {}`,
		`{"timezone_offset_hours":null}`, `{"panel_time_offset_seconds":null}`,
		`{"timezone_offset_hours":-24}`, `{"timezone_offset_hours":24}`,
		`{"panel_time_offset_seconds":-9223372037}`, `{"panel_time_offset_seconds":9223372037}`,
		`{"timezone_offset_hours":"8"}`, `{"panel_time_offset_seconds":"0"}`,
		`{"timezone_offset_hours":true}`, `{"panel_time_offset_seconds":{}}`,
		`{"timezone_offset_hours":8.0}`, `{"panel_time_offset_seconds":1.5}`,
		`{"panel_time_offset_seconds":1e0}`, `{"panel_time_offset_seconds":9223372036854775808}`,
		`{"timezone_offset_hours":8,"timezone_offset_hours":0}`,
		`{"panel_time_offset_seconds":0,"panel_time_offset_seconds":1}`,
		`{"timezone_offset_hours":8,"timezone_offset_\u0068ours":0}`,
		`{"unrelated":{"duplicate":1,"duplicate":2}}`,
	} {
		hours, seconds, err := parsePanelTimeOffsets(raw)
		if !errors.Is(err, operations.ErrCorrupt) || hours != 0 || seconds != 0 {
			t.Fatal("invalid panel time offsets accepted or partially exposed", raw, hours, seconds, err)
		}
	}
}
