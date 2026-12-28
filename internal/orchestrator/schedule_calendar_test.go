package orchestrator

import (
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func mustCalendar(t *testing.T, zone string, times, weekdays []string) calendar {
	t.Helper()
	sched := model.Schedule{Kind: model.ScheduleCalendar, Times: times, Weekdays: weekdays, Timezone: zone}
	if err := normalizeScheduleCadence(&sched); err != nil {
		t.Fatalf("normalize %v %v %s: %v", times, weekdays, zone, err)
	}
	cal, err := parseCalendar(sched)
	if err != nil {
		t.Fatalf("parseCalendar: %v", err)
	}
	return cal
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation %s: %v", name, err)
	}
	return loc
}

// runsFrom lists n occurrences after start.
func runsFrom(cal calendar, start time.Time, n int) []time.Time {
	out := make([]time.Time, 0, n)
	at := start
	for range n {
		at = cal.next(at)
		out = append(out, at)
	}
	return out
}

func assertRuns(t *testing.T, got []time.Time, want ...time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("runs = %v, want %v", got, want)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("run %d = %s, want %s (all: %v)", i, got[i].UTC().Format(time.RFC3339),
				want[i].UTC().Format(time.RFC3339), got)
		}
	}
}

func TestCalendarWeekdaysAndSeveralTimes(t *testing.T) {
	ams := mustZone(t, "Europe/Amsterdam")
	cal := mustCalendar(t, "Europe/Amsterdam", []string{"14:30", "9:00", "09:00"}, []string{"fri", "mon"})
	// Wednesday 25 Nov 2026, 10:00 local.
	start := time.Date(2026, 11, 25, 10, 0, 0, 0, ams)
	assertRuns(t, runsFrom(cal, start, 5),
		time.Date(2026, 11, 27, 9, 0, 0, 0, ams), // Fri
		time.Date(2026, 11, 27, 14, 30, 0, 0, ams),
		time.Date(2026, 11, 30, 9, 0, 0, 0, ams), // Mon
		time.Date(2026, 11, 30, 14, 30, 0, 0, ams),
		time.Date(2026, 12, 4, 9, 0, 0, 0, ams), // Fri
	)
	// Strictly after: an occurrence exactly at the boundary is not repeated.
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, ams)
	if got := cal.next(at); !got.Equal(time.Date(2026, 11, 27, 14, 30, 0, 0, ams)) {
		t.Fatalf("next(09:00) = %v, want 14:30 the same day", got)
	}
	// prev is the mirror: at or before.
	if got := cal.prev(at); !got.Equal(at) {
		t.Fatalf("prev(09:00) = %v, want itself", got)
	}
	if got := cal.prev(start); !got.Equal(time.Date(2026, 11, 23, 14, 30, 0, 0, ams)) {
		t.Fatalf("prev(Wed 10:00) = %v, want Mon 14:30", got)
	}

	// Every day when no weekday is named; the week wraps from Sunday.
	daily := mustCalendar(t, "UTC", []string{"23:59", "00:00"}, nil)
	sat := time.Date(2026, 11, 28, 23, 59, 0, 0, time.UTC)
	assertRuns(t, runsFrom(daily, sat, 3),
		time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 29, 23, 59, 0, 0, time.UTC),
		time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
	)

	// One weekday a week wraps across a month and a year.
	weekly := mustCalendar(t, "UTC", []string{"02:00"}, []string{"thursday"})
	assertRuns(t, runsFrom(weekly, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC), 2),
		time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC),
		time.Date(2027, 1, 7, 2, 0, 0, 0, time.UTC),
	)
}

func TestCalendarTimezones(t *testing.T) {
	after := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) // a Monday
	cases := []struct {
		zone string
		want time.Time
	}{
		{"UTC", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)},
		{"Europe/Amsterdam", time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC)},  // CEST +2
		{"America/New_York", time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)}, // EDT -4
		{"Asia/Tokyo", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)},
		{"Asia/Kolkata", time.Date(2026, 6, 1, 3, 30, 0, 0, time.UTC)}, // +5:30
	}
	for _, tc := range cases {
		cal := mustCalendar(t, tc.zone, []string{"09:00"}, []string{"mon", "tue", "wed", "thu", "fri"})
		if got := cal.next(after); !got.Equal(tc.want) {
			t.Errorf("%s: next = %s, want %s", tc.zone, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
		}
	}
	// Tokyo: 00:00 UTC Monday is already 09:00 Monday there, so the next one
	// is Tuesday 09:00 JST (00:00 UTC Tuesday), as listed above. The weekday
	// is the zone's, not UTC's: Friday 09:00 JST is Friday 00:00 UTC, and the
	// next run after it is the following Monday, not Saturday.
	tokyo := mustCalendar(t, "Asia/Tokyo", []string{"09:00"}, []string{"mon", "tue", "wed", "thu", "fri"})
	fri := time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC)
	if got := tokyo.next(fri); !got.Equal(time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("Tokyo next after Friday 09:00 = %v, want Monday 00:00 UTC", got)
	}
}

// Spring forward: a local time that does not exist runs at the transition,
// and several skipped times collapse into that one run.
func TestCalendarSpringForwardGap(t *testing.T) {
	ams := mustZone(t, "Europe/Amsterdam")
	// 29 Mar 2026: 02:00 CET becomes 03:00 CEST (01:00 UTC).
	cal := mustCalendar(t, "Europe/Amsterdam", []string{"02:30"}, nil)
	start := time.Date(2026, 3, 28, 12, 0, 0, 0, ams)
	assertRuns(t, runsFrom(cal, start, 3),
		time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC),  // 03:00 CEST, the first valid instant
		time.Date(2026, 3, 30, 0, 30, 0, 0, time.UTC), // 02:30 CEST
		time.Date(2026, 3, 31, 0, 30, 0, 0, time.UTC),
	)
	if got := wallTime(ams, 2026, time.March, 29, 2*60+30); got.Hour() != 3 || got.Minute() != 0 {
		t.Fatalf("02:30 on the gap day = %v, want 03:00 local", got)
	}

	several := mustCalendar(t, "Europe/Amsterdam", []string{"02:00", "02:30", "03:00", "04:00"}, []string{"sun"})
	assertRuns(t, runsFrom(several, start, 3),
		time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC), // 02:00, 02:30 and 03:00 run once
		time.Date(2026, 3, 29, 2, 0, 0, 0, time.UTC), // 04:00 CEST
		time.Date(2026, 4, 5, 0, 0, 0, 0, time.UTC),  // next Sunday 02:00 CEST
	)

	// US rules: 8 Mar 2026, 02:00 EST becomes 03:00 EDT (07:00 UTC).
	ny := mustCalendar(t, "America/New_York", []string{"02:15"}, nil)
	assertRuns(t, runsFrom(ny, time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC), 3),
		time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC), // gap: 03:00 EDT, the transition
		time.Date(2026, 3, 9, 6, 15, 0, 0, time.UTC),
		time.Date(2026, 3, 10, 6, 15, 0, 0, time.UTC),
	)
}

// Fall back: a repeated local time runs once, at its first instant.
func TestCalendarFallBackRunsOnce(t *testing.T) {
	ams := mustZone(t, "Europe/Amsterdam")
	// 25 Oct 2026: 03:00 CEST becomes 02:00 CET (01:00 UTC); 02:00-02:59
	// happens twice.
	cal := mustCalendar(t, "Europe/Amsterdam", []string{"02:30"}, nil)
	start := time.Date(2026, 10, 24, 12, 0, 0, 0, ams)
	assertRuns(t, runsFrom(cal, start, 3),
		time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC), // 02:30 CEST, the first pass
		time.Date(2026, 10, 26, 1, 30, 0, 0, time.UTC), // 02:30 CET the next day, not the second pass
		time.Date(2026, 10, 27, 1, 30, 0, 0, time.UTC),
	)
	// The second pass (01:30 UTC on the 25th) is never an occurrence.
	second := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)
	if got := cal.prev(second); !got.Equal(time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("prev(second 02:30) = %v, want the first pass", got)
	}
	// Times either side of the repeated hour are unaffected.
	edges := mustCalendar(t, "Europe/Amsterdam", []string{"01:59", "03:00"}, []string{"sun"})
	assertRuns(t, runsFrom(edges, start, 2),
		time.Date(2026, 10, 24, 23, 59, 0, 0, time.UTC), // 01:59 CEST
		time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC),   // 03:00 CET
	)

	// US rules: 1 Nov 2026, 02:00 EDT becomes 01:00 EST; 01:30 happens twice.
	ny := mustCalendar(t, "America/New_York", []string{"01:30"}, nil)
	assertRuns(t, runsFrom(ny, time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC), 2),
		time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), // 01:30 EDT
		time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC), // 01:30 EST the next day
	)
}

// Lord Howe shifts by 30 minutes, so the rules cannot assume an hour.
func TestCalendarHalfHourDST(t *testing.T) {
	// 4 Oct 2026: 02:00 (+10:30) becomes 02:30 (+11) = 15:30 UTC on the 3rd.
	cal := mustCalendar(t, "Australia/Lord_Howe", []string{"02:15"}, nil)
	assertRuns(t, runsFrom(cal, time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC), 2),
		time.Date(2026, 10, 3, 15, 30, 0, 0, time.UTC), // gap: the transition
		time.Date(2026, 10, 4, 15, 15, 0, 0, time.UTC), // 02:15 +11
	)
	// 5 Apr 2026: 02:00 (+11) becomes 01:30 (+10:30); 01:45 happens twice.
	back := mustCalendar(t, "Australia/Lord_Howe", []string{"01:45"}, nil)
	assertRuns(t, runsFrom(back, time.Date(2026, 4, 4, 0, 0, 0, 0, time.UTC), 2),
		time.Date(2026, 4, 4, 14, 45, 0, 0, time.UTC), // first pass, +11
		time.Date(2026, 4, 5, 15, 15, 0, 0, time.UTC), // next day, +10:30
	)
}

func TestNormalizeScheduleCadence(t *testing.T) {
	cal := model.Schedule{
		Kind: " Calendar ", Times: []string{"14:30", "9:05", "09:05"},
		Weekdays: []string{"Sun", "monday", "mon"}, Timezone: "Asia/Tokyo",
		IntervalMinutes: 60, MissedRun: "RUN_ONCE",
	}
	if err := normalizeScheduleCadence(&cal); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if cal.Kind != model.ScheduleCalendar || !slices.Equal(cal.Times, []string{"09:05", "14:30"}) ||
		!slices.Equal(cal.Weekdays, []string{"mon", "sun"}) || cal.IntervalMinutes != 0 ||
		cal.MissedRun != model.ScheduleMissedRunOnce {
		t.Fatalf("normalized = %+v", cal)
	}

	every := model.Schedule{Kind: "calendar", Times: []string{"02:00"}}
	if err := normalizeScheduleCadence(&every); err != nil {
		t.Fatalf("normalize default days/zone: %v", err)
	}
	if len(every.Weekdays) != 7 || every.Weekdays[0] != "mon" || every.Weekdays[6] != "sun" {
		t.Fatalf("default weekdays = %v", every.Weekdays)
	}
	if every.Timezone != serverZoneName() || every.MissedRun != model.ScheduleMissedSkip {
		t.Fatalf("defaults = zone %q missed %q", every.Timezone, every.MissedRun)
	}

	legacy := model.Schedule{IntervalMinutes: 15, Times: []string{"02:00"}, Timezone: "UTC"}
	if err := normalizeScheduleCadence(&legacy); err != nil {
		t.Fatalf("normalize interval: %v", err)
	}
	if legacy.Kind != model.ScheduleInterval || legacy.Times != nil || legacy.Timezone != "" {
		t.Fatalf("interval keeps calendar fields: %+v", legacy)
	}

	bad := []model.Schedule{
		{Kind: "cron", IntervalMinutes: 5},
		{Kind: "interval"},
		{Kind: "calendar"},
		{Kind: "calendar", Times: []string{"24:00"}},
		{Kind: "calendar", Times: []string{"12:60"}},
		{Kind: "calendar", Times: []string{"1200"}},
		{Kind: "calendar", Times: []string{"-1:00"}},
		{Kind: "calendar", Times: []string{"+9:00"}},
		{Kind: "calendar", Times: []string{"12:5"}},
		{Kind: "calendar", Times: []string{"02:00"}, Weekdays: []string{"funday"}},
		{Kind: "calendar", Times: []string{"02:00"}, Timezone: "Local"},
		{Kind: "calendar", Times: []string{"02:00"}, Timezone: "Mars/Olympus_Mons"},
		{Kind: "interval", IntervalMinutes: 5, MissedRun: "burst"},
	}
	for _, sched := range bad {
		if err := normalizeScheduleCadence(&sched); !errors.Is(err, ErrInvalid) {
			t.Errorf("normalize %+v = %v, want ErrInvalid", sched, err)
		}
	}
	tooMany := make([]string, 0, maxScheduleTimes+1)
	for m := 0; m <= maxScheduleTimes; m++ {
		tooMany = append(tooMany, time.Date(2026, 1, 1, 0, m*20, 0, 0, time.UTC).Format("15:04"))
	}
	if err := normalizeScheduleCadence(&model.Schedule{Kind: "calendar", Times: tooMany}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many times = %v, want ErrInvalid", err)
	}
}

func TestDetectServerZone(t *testing.T) {
	cases := map[string]string{
		"America/Chicago":                   "America/Chicago",
		":Europe/Paris":                     "Europe/Paris",
		"/usr/share/zoneinfo/Asia/Tokyo":    "Asia/Tokyo",
		"/usr/share/zoneinfo/posix/Etc/UTC": "Etc/UTC",
		"":                                  "UTC",
	}
	for tz, want := range cases {
		t.Setenv("TZ", tz)
		if got := detectServerZone(); got != want {
			t.Errorf("TZ=%q: zone = %q, want %q", tz, got, want)
		}
	}
}

func TestAccountDue(t *testing.T) {
	// Interval: 100 minutes overdue on a 15-minute grid. The newest
	// boundary (10 minutes ago) is past the grace, so all 7 are missed.
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	due := now.Add(-100 * time.Minute)
	acct, err := accountDue(model.Schedule{IntervalMinutes: 15, NextRunAt: &due}, now)
	if err != nil {
		t.Fatalf("accountDue: %v", err)
	}
	if acct.onTime || acct.missed != 7 || !acct.firstMissed.Equal(due) ||
		!acct.lastMissed.Equal(due.Add(90*time.Minute)) || !acct.next.Equal(due.Add(105*time.Minute)) {
		t.Fatalf("interval account = %+v", acct)
	}
	// 61 minutes overdue on an hourly grid: the newest boundary is a minute
	// old, so it runs; the one before it was missed.
	due = now.Add(-61 * time.Minute)
	acct, _ = accountDue(model.Schedule{IntervalMinutes: 60, NextRunAt: &due}, now)
	if !acct.onTime || acct.missed != 1 || !acct.next.Equal(due.Add(120*time.Minute)) {
		t.Fatalf("interval partly late = %+v", acct)
	}
	// An ordinary tick 30 s late is on time with nothing missed.
	due = now.Add(-30 * time.Second)
	acct, _ = accountDue(model.Schedule{IntervalMinutes: 60, NextRunAt: &due}, now)
	if !acct.onTime || acct.missed != 0 {
		t.Fatalf("interval on time = %+v", acct)
	}
	// No next_run_at: due now, on time.
	acct, _ = accountDue(model.Schedule{IntervalMinutes: 60}, now)
	if !acct.onTime || acct.missed != 0 || !acct.next.Equal(now.Add(time.Hour)) {
		t.Fatalf("interval without next_run_at = %+v", acct)
	}

	// Calendar: daily 02:00 Amsterdam, down from 21 Nov 02:00 to 24 Nov 09:00.
	ams := mustZone(t, "Europe/Amsterdam")
	sched := model.Schedule{Kind: model.ScheduleCalendar, Times: []string{"02:00"}, Timezone: "Europe/Amsterdam"}
	if err := normalizeScheduleCadence(&sched); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	due = time.Date(2026, 11, 21, 2, 0, 0, 0, ams)
	sched.NextRunAt = &due
	acct, err = accountDue(sched, time.Date(2026, 11, 24, 9, 0, 0, 0, ams))
	if err != nil {
		t.Fatalf("accountDue calendar: %v", err)
	}
	if acct.onTime || acct.missed != 4 || !acct.firstMissed.Equal(due) ||
		!acct.lastMissed.Equal(time.Date(2026, 11, 24, 2, 0, 0, 0, ams)) ||
		!acct.next.Equal(time.Date(2026, 11, 25, 2, 0, 0, 0, ams)) {
		t.Fatalf("calendar account = %+v", acct)
	}
	// Back at 02:03: today's run is on time, the three before were missed.
	acct, _ = accountDue(sched, time.Date(2026, 11, 24, 2, 3, 0, 0, ams))
	if !acct.onTime || acct.missed != 3 {
		t.Fatalf("calendar partly late = %+v", acct)
	}

	// A stale due time years back stops counting at the cap.
	many := model.Schedule{Kind: model.ScheduleCalendar, Times: []string{"00:00", "06:00", "12:00", "18:00"}, Timezone: "UTC"}
	if err := normalizeScheduleCadence(&many); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	many.NextRunAt = &old
	acct, _ = accountDue(many, now)
	if !acct.capped || acct.missed != maxMissedCount || !acct.next.Equal(time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)) {
		t.Fatalf("capped account = missed %d capped %v next %v", acct.missed, acct.capped, acct.next)
	}
}
