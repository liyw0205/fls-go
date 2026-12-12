package scheduler

import (
	"errors"
	"testing"
	"time"
)

func utc(y int, month time.Month, day, hour, minute, second int) time.Time {
	return time.Date(y, month, day, hour, minute, second, 0, time.UTC)
}

func TestNextLegacyCronGoldenCases(t *testing.T) {
	tests := []struct {
		name string
		expr string
		now  time.Time
		want time.Time
	}{
		{"five fields", "30 6 * * *", utc(2026, 1, 1, 6, 0, 0), utc(2026, 1, 1, 6, 30, 0)},
		{"inclusive exact minute", "30 6 * * *", utc(2026, 1, 1, 6, 30, 0), utc(2026, 1, 1, 6, 30, 0)},
		{"fraction after fire", "30 6 * * *", utc(2026, 1, 1, 6, 30, 1), utc(2026, 1, 2, 6, 30, 0)},
		{"six fields", "15 30 6 * * *", utc(2026, 1, 1, 6, 0, 0), utc(2026, 1, 1, 6, 30, 15)},
		{"six fields next day", "15 30 6 * * *", utc(2026, 1, 1, 6, 30, 16), utc(2026, 1, 2, 6, 30, 15)},
		{"legacy Monday zero", "0 8 * * 0", utc(2026, 6, 7, 8, 1, 0), utc(2026, 6, 8, 8, 0, 0)},
		{"legacy Sunday six", "0 8 * * 6", utc(2026, 6, 8, 8, 1, 0), utc(2026, 6, 14, 8, 0, 0)},
		{"legacy Tuesday one", "0 8 * * 1", utc(2026, 6, 8, 8, 1, 0), utc(2026, 6, 9, 8, 0, 0)},
		{"Monday name", "0 8 * * mon", utc(2026, 6, 7, 8, 1, 0), utc(2026, 6, 8, 8, 0, 0)},
		{"Sunday name", "0 8 * * SUN", utc(2026, 6, 8, 8, 1, 0), utc(2026, 6, 14, 8, 0, 0)},
		{"legacy numeric weekday range", "0 8 * * 1-5", utc(2026, 6, 5, 8, 1, 0), utc(2026, 6, 6, 8, 0, 0)},
		{"Saturday to Sunday names", "0 8 * * sat-sun", utc(2026, 6, 8, 8, 1, 0), utc(2026, 6, 13, 8, 0, 0)},
		{"legacy weekday wildcard step", "0 8 * * */2", utc(2026, 6, 9, 8, 1, 0), utc(2026, 6, 10, 8, 0, 0)},
		{"weekday list names", "0 8 * * tue,thu,sat", utc(2026, 6, 10, 8, 1, 0), utc(2026, 6, 11, 8, 0, 0)},
		{"weekday range step", "0 8 * * mon-fri/2", utc(2026, 6, 11, 8, 1, 0), utc(2026, 6, 12, 8, 0, 0)},
		{"month name", "0 0 1 jan *", utc(2026, 6, 1, 0, 0, 0), utc(2027, 1, 1, 0, 0, 0)},
		{"leap day", "0 0 29 feb *", utc(2025, 1, 1, 0, 0, 0), utc(2028, 2, 29, 0, 0, 0)},
		{"day and weekday intersect", "0 0 13 * 0", utc(2024, 1, 1, 0, 0, 0), utc(2024, 5, 13, 0, 0, 0)},
		{"day and weekday next year", "0 0 13 * 0", utc(2024, 5, 14, 0, 0, 0), utc(2025, 1, 13, 0, 0, 0)},
		{"second precision day and weekday intersection", "* * * 13 * 0", utc(2024, 1, 1, 0, 0, 0), utc(2024, 5, 13, 0, 0, 0)},
		{"wildcard weekday with day of month", "0 0 13 * *", utc(2024, 1, 1, 0, 0, 0), utc(2024, 1, 13, 0, 0, 0)},
		{"wildcard day with weekday", "0 0 * * 0", utc(2026, 6, 7, 0, 0, 0), utc(2026, 6, 8, 0, 0, 0)},
		{"day-of-month wildcard step", "0 0 */2 * *", utc(2026, 1, 2, 0, 0, 0), utc(2026, 1, 3, 0, 0, 0)},
		{"month restriction", "0 0 1 12 *", utc(2025, 6, 1, 0, 0, 0), utc(2025, 12, 1, 0, 0, 0)},
		{"second after fractional now", "1 * * * * *", utc(2026, 1, 1, 12, 0, 0).Add(500 * time.Millisecond), utc(2026, 1, 1, 12, 0, 1)},
		{"fixed timezone retains wall clock", "0 8 * * *", time.Date(2025, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60)), time.Date(2025, 1, 1, 8, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))},
		{"six fields legacy Monday", "15 30 6 * * 0", utc(2026, 6, 7, 8, 0, 0), utc(2026, 6, 8, 6, 30, 15)},
		{"six fields weekday name", "15 30 6 * * sun", utc(2026, 6, 8, 8, 0, 0), utc(2026, 6, 14, 6, 30, 15)},
		{"weekday numeric list", "0 8 * * 0,6", utc(2026, 6, 9, 8, 1, 0), utc(2026, 6, 14, 8, 0, 0)},
		{"minute range with step", "0 0-30/15 8 * * *", utc(2026, 1, 1, 8, 10, 0), utc(2026, 1, 1, 8, 15, 0)},
		{"month and weekday intersection", "0 0 13 may 0", utc(2024, 1, 1, 0, 0, 0), utc(2024, 5, 13, 0, 0, 0)},
		{"numeric weekday range maps Sunday", "0 8 * * 5-6", utc(2026, 6, 7, 8, 1, 0), utc(2026, 6, 13, 8, 0, 0)},
		{"step from explicit weekday", "0 8 * * 2/2", utc(2026, 6, 9, 8, 1, 0), utc(2026, 6, 10, 8, 0, 0)},
		{"six fields preserves month names", "5 10 7 1 jan *", utc(2025, 1, 1, 0, 0, 0), utc(2025, 1, 1, 7, 10, 5)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loc := tt.now.Location()
			got, err := Next(tt.expr, tt.now, loc)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(tt.want) {
				t.Fatalf("Next(%q, %s) = %s, want %s", tt.expr, tt.now, got, tt.want)
			}
		})
	}
}

func TestNextRejectsInvalidOrImpossibleCron(t *testing.T) {
	tests := []struct {
		name string
		expr string
		now  time.Time
	}{
		{"empty", "", utc(2026, 1, 1, 0, 0, 0)},
		{"four fields", "0 0 * *", utc(2026, 1, 1, 0, 0, 0)},
		{"seven fields", "0 0 0 1 1 * *", utc(2026, 1, 1, 0, 0, 0)},
		{"second out of range", "60 0 0 * * *", utc(2026, 1, 1, 0, 0, 0)},
		{"minute out of range", "0 60 * * *", utc(2026, 1, 1, 0, 0, 0)},
		{"legacy weekday out of range", "0 0 * * 7", utc(2026, 1, 1, 0, 0, 0)},
		{"descending legacy range", "0 0 * * sun-mon", utc(2026, 1, 1, 0, 0, 0)},
		{"zero step", "0 0 * * */0", utc(2026, 1, 1, 0, 0, 0)},
		{"descriptor", "@daily", utc(2026, 1, 1, 0, 0, 0)},
		{"impossible day", "0 0 31 feb 0", utc(2026, 1, 1, 0, 0, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Next(tt.expr, tt.now, tt.now.Location()); err == nil {
				t.Fatalf("Next(%q) unexpectedly succeeded", tt.expr)
			}
		})
	}
}

func TestBuildPlanUsesVirtualTimeAndKeepsCandidateAtomic(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	realNow := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	tasks := []Task{
		{ID: "manual", Name: "manual", Enabled: true},
		{ID: "disabled", Name: "disabled", Enabled: false, Cron: "not cron"},
		{ID: "morning", Name: "morning", Enabled: true, Cron: "0 9 * * *"},
	}
	plan, err := BuildPlan(tasks, realNow, loc, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if plan.TaskCount != 3 || plan.ScheduledCount != 1 || len(plan.Entries) != 1 {
		t.Fatalf("unexpected plan counts: %#v", plan)
	}
	entry := plan.Entries[0]
	wantVirtual := time.Date(2025, 1, 1, 9, 0, 0, 0, loc)
	wantReal := wantVirtual.Add(-time.Hour)
	if entry.TaskID != "morning" || !entry.NextVirtual.Equal(wantVirtual) || !entry.NextReal.Equal(wantReal) {
		t.Fatalf("unexpected task entry: %#v", entry)
	}

	_, err = BuildPlan([]Task{
		{ID: "valid", Enabled: true, Cron: "0 9 * * *"},
		{ID: "bad", Enabled: true, Cron: "0 0 * * 7"},
	}, realNow, loc, 0)
	var planErr *PlanError
	if !errors.As(err, &planErr) || len(planErr.Failures) != 1 || planErr.Failures[0].TaskID != "bad" {
		t.Fatalf("expected one diagnosed invalid task, got %v", err)
	}
	if len(planErr.Candidate.Entries) != 0 {
		t.Fatal("invalid candidate exposed a partial plan")
	}
}

func TestBuildPlanDiagnosticsAreBoundedAndStable(t *testing.T) {
	_, err := BuildPlan([]Task{
		{ID: "same", Enabled: true, Cron: "0 0 * * *"},
		{ID: "same", Name: "duplicate", Enabled: true, Cron: "0 1 * * *"},
		{ID: "", Enabled: true, Cron: "0 2 * * *"},
	}, utc(2026, 1, 1, 0, 0, 0), time.UTC, 0)
	var planErr *PlanError
	if !errors.As(err, &planErr) || len(planErr.Failures) != 2 {
		t.Fatalf("expected duplicate and missing ID diagnostics, got %v", err)
	}
	if planErr.Failures[0].TaskID != "same" || planErr.Failures[1].Code != "missing_task_id" {
		t.Fatalf("unstable diagnostics: %#v", planErr.Failures)
	}
	if _, err := BuildPlan(nil, utc(2026, 1, 1, 0, 0, 0), nil, 0); err == nil {
		t.Fatal("nil location unexpectedly succeeded")
	}
}
