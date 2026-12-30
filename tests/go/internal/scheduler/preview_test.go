package scheduler

import (
	"testing"
	"time"
)

func TestPreviewReturnsSequentialMatches(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 1, 1, 8, 0, 0, 0, loc)
	times, err := Preview("30 6 * * *", now, loc, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{
		time.Date(2026, 1, 1, 6, 30, 0, 0, loc),
		time.Date(2026, 1, 2, 6, 30, 0, 0, loc),
		time.Date(2026, 1, 3, 6, 30, 0, 0, loc),
	}
	// now is after today's fire time, so the first match is tomorrow in the
	// same zone; the panel-relative day boundary stays in wall clock.
	if !times[0].Equal(want[0].Add(24 * time.Hour)) {
		t.Fatalf("first match %v", times[0])
	}
	for index := 1; index < len(times); index++ {
		if !times[index].After(times[index-1]) {
			t.Fatalf("matches not increasing: %v", times)
		}
	}
	// Every returned time is at a 6:30 wall clock minute.
	for _, match := range times {
		if match.Hour() != 6 || match.Minute() != 30 {
			t.Fatalf("unexpected wall clock %v", match)
		}
	}
}

func TestPreviewIncludesExactMatchAndSeconds(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 6, 8, 6, 30, 0, 0, loc)
	times, err := Preview("15 30 6 * * *", now, loc, 2)
	if err != nil || len(times) != 2 {
		t.Fatalf("preview: %v %v", times, err)
	}
	if !times[0].Equal(time.Date(2026, 6, 8, 6, 30, 15, 0, loc)) {
		t.Fatalf("first %v", times[0])
	}
	if !times[1].Equal(time.Date(2026, 6, 9, 6, 30, 15, 0, loc)) {
		t.Fatalf("second %v", times[1])
	}
}

func TestPreviewRejectsInvalidInput(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	for _, row := range []struct {
		name  string
		expr  string
		count int
	}{
		{"empty", "", 1},
		{"four fields", "0 0 * *", 1},
		{"bad weekday", "0 0 * * 9", 1},
		{"zero count", "* * * * *", 0},
		{"excess count", "* * * * *", 21},
	} {
		if _, err := Preview(row.expr, now, loc, row.count); err == nil {
			t.Fatalf("accepted %s", row.name)
		}
	}
	if _, err := Preview("* * * * *", now, nil, 1); err == nil {
		t.Fatal("nil location accepted")
	}
}

func TestPreviewKeepsLegacyDayIntersection(t *testing.T) {
	loc := time.UTC
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, loc)
	times, err := Preview("0 0 13 * 0", now, loc, 2)
	if err != nil || len(times) != 2 {
		t.Fatalf("preview: %v %v", times, err)
	}
	// Monday=0 and day-of-month 13 intersect, so only 13ths that are Mondays match.
	for _, match := range times {
		if match.Day() != 13 || match.Weekday() != time.Monday || match.Hour() != 0 {
			t.Fatalf("intersection broken: %v", match)
		}
	}
}
