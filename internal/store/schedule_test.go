package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestScheduleCRUDAndDefaults(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	before := time.Now().UTC()

	created, err := st.CreateSchedule(ctx, model.Schedule{
		Name: "Nightly checks", Prompt: "run the checks", IntervalMinutes: 60,
		Enabled: true, RepoPath: "/repo/nightly", AgentKind: "claude",
		Worktree: true,
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if !strings.HasPrefix(created.ID, "sch_") {
		t.Fatalf("id = %q, want sch_ prefix", created.ID)
	}
	if created.Name != "Nightly checks" || created.IntervalMinutes != 60 ||
		!created.Enabled || !created.Worktree {
		t.Fatalf("created = %+v", created)
	}
	if created.NextRunAt == nil {
		t.Fatal("next_run_at was not defaulted")
	}
	wantNext := before.Add(60 * time.Minute)
	if diff := created.NextRunAt.Sub(wantNext); diff < -time.Minute || diff > time.Minute {
		t.Fatalf("next_run_at = %v, want about %v", created.NextRunAt, wantNext)
	}
	if created.LastRunAt != nil || created.LastTaskID != "" {
		t.Fatalf("fresh run state = %+v", created)
	}

	got, err := st.GetSchedule(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.ID != created.ID || got.NextRunAt == nil || !got.NextRunAt.Equal(*created.NextRunAt) {
		t.Fatalf("got = %+v", got)
	}

	list, err := st.ListSchedules(ctx, "")
	if err != nil {
		t.Fatalf("ListSchedules: %v", err)
	}
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}
	if count, err := st.CountSchedules(ctx); err != nil || count != 1 {
		t.Fatalf("CountSchedules = %d, %v", count, err)
	}

	got.Name = "Morning checks"
	got.IntervalMinutes = 15
	got.Enabled = false
	got.KeptSettings = &model.KeptSettings{Name: "Mara", Instructions: "Keep it simple."}
	updated, err := st.UpdateSchedule(ctx, *got)
	if err != nil {
		t.Fatalf("UpdateSchedule: %v", err)
	}
	if updated.Name != "Morning checks" || updated.IntervalMinutes != 15 || updated.Enabled ||
		updated.KeptSettings == nil || updated.KeptSettings.Instructions != "Keep it simple." {
		t.Fatalf("updated = %+v", updated)
	}

	if err := st.DeleteSchedule(ctx, created.ID); err != nil {
		t.Fatalf("DeleteSchedule: %v", err)
	}
	if _, err := st.GetSchedule(ctx, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSchedule after delete = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSchedule(ctx, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteSchedule = %v, want ErrNotFound", err)
	}
}

func TestScheduleValidation(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	cases := []struct {
		name string
		in   model.Schedule
	}{
		{"missing name", model.Schedule{Prompt: "p", IntervalMinutes: 5, Enabled: true}},
		{"missing prompt", model.Schedule{Name: "n", IntervalMinutes: 5, Enabled: true}},
		{"zero interval", model.Schedule{Name: "n", Prompt: "p", IntervalMinutes: 0, Enabled: true}},
		{"negative interval", model.Schedule{Name: "n", Prompt: "p", IntervalMinutes: -1, Enabled: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := st.CreateSchedule(ctx, c.in); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestDueSchedulesFiltersAndOrders(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()

	makeSchedule := func(name string, enabled bool, next *time.Time) model.Schedule {
		t.Helper()
		sched, err := st.CreateSchedule(ctx, model.Schedule{
			Name: name, Prompt: "p", IntervalMinutes: 5, Enabled: enabled,
		})
		if err != nil {
			t.Fatalf("CreateSchedule(%s): %v", name, err)
		}
		if err := st.SetScheduleNextRun(ctx, sched.ID, next); err != nil {
			t.Fatalf("SetScheduleNextRun(%s): %v", name, err)
		}
		sched, err = st.GetSchedule(ctx, sched.ID)
		if err != nil {
			t.Fatalf("GetSchedule(%s): %v", name, err)
		}
		return *sched
	}

	older := now.Add(-2 * time.Hour)
	recent := now.Add(-1 * time.Minute)
	future := now.Add(time.Hour)
	_ = makeSchedule("future", true, &future)
	_ = makeSchedule("paused due", false, &recent)
	newest := makeSchedule("due recent", true, &recent)
	oldest := makeSchedule("due old", true, &older)
	nullNext := makeSchedule("due null", true, nil)

	due, err := st.DueSchedules(ctx, now)
	if err != nil {
		t.Fatalf("DueSchedules: %v", err)
	}
	ids := make([]string, 0, len(due))
	for _, sched := range due {
		ids = append(ids, sched.ID)
	}
	// NULL sorts first in SQLite's ascending order, then the oldest timestamp.
	if len(due) != 3 ||
		ids[0] != nullNext.ID || ids[1] != oldest.ID || ids[2] != newest.ID {
		t.Fatalf("due = %v, want [%s %s %s]", ids, nullNext.ID, oldest.ID, newest.ID)
	}
	if due[0].NextRunAt != nil {
		t.Fatalf("null next_run_at = %v", due[0].NextRunAt)
	}
}

func TestScheduleNarrowUpdates(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	sched, err := st.CreateSchedule(ctx, model.Schedule{
		Name: "Narrow", Prompt: "p", IntervalMinutes: 30, Enabled: true,
		RepoPath: "/repo/narrow",
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	lastRun := time.Now().UTC()
	nextRun := lastRun.Add(30 * time.Minute)
	if err := st.SetScheduleRun(ctx, sched.ID, lastRun, &nextRun, "tsk_1"); err != nil {
		t.Fatalf("SetScheduleRun: %v", err)
	}
	got, err := st.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.Name != "Narrow" || got.IntervalMinutes != 30 || got.RepoPath != "/repo/narrow" {
		t.Fatalf("narrow update clobbered config: %+v", got)
	}
	if got.LastRunAt == nil || !got.LastRunAt.Equal(lastRun.Truncate(time.Millisecond)) {
		t.Fatalf("last_run_at = %v, want %v", got.LastRunAt, lastRun)
	}
	if got.NextRunAt == nil || !got.NextRunAt.Equal(nextRun.Truncate(time.Millisecond)) {
		t.Fatalf("next_run_at = %v, want %v", got.NextRunAt, nextRun)
	}
	if got.LastTaskID != "tsk_1" {
		t.Fatalf("last_task_id = %q", got.LastTaskID)
	}

	if err := st.SetScheduleEnabled(ctx, sched.ID, false); err != nil {
		t.Fatalf("SetScheduleEnabled: %v", err)
	}
	got, err = st.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.Enabled || got.LastTaskID != "tsk_1" || got.NextRunAt == nil {
		t.Fatalf("pause changed unrelated fields: %+v", got)
	}

	clear := time.Time{}
	if err := st.SetScheduleNextRun(ctx, sched.ID, &clear); err != nil {
		t.Fatalf("SetScheduleNextRun clear: %v", err)
	}
	got, err = st.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.NextRunAt != nil {
		t.Fatalf("next_run_at = %v, want cleared", got.NextRunAt)
	}
	if err := st.SetScheduleRun(ctx, "sch_missing", lastRun, &nextRun, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetScheduleRun unknown = %v, want ErrNotFound", err)
	}
}

// TestMigration0026KeepsIntervalSchedules upgrades a database that predates
// calendar schedules. The later migrations (0027, 0029) are already applied,
// as on a server that ran them first: 0026 still applies, the old interval
// rows read back unchanged and keep the catch-up rule they had (run_once),
// and a schedule created after the upgrade gets the new default (skip).
func TestMigration0026KeepsIntervalSchedules(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "interval-only.db")
	db := openSchema(t, path, 25)
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	for _, m := range migrations {
		if m.version <= 26 {
			continue
		}
		if _, err := db.ExecContext(ctx, m.script); err != nil {
			t.Fatalf("apply migration %d: %v", m.version, err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`,
			m.version, testBase.UnixMilli()); err != nil {
			t.Fatalf("record migration %d: %v", m.version, err)
		}
	}
	next := testBase.Add(15 * time.Minute)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO schedule (id, name, prompt, repo_path, agent_kind, worktree,
		                      interval_minutes, enabled, next_run_at, created_at, updated_at)
		VALUES ('sch_legacy', 'Nightly', 'check', '/repo', 'claude', 0, 15, 1, ?, ?, ?)`,
		next.UnixMilli(), testBase.UnixMilli(), testBase.UnixMilli()); err != nil {
		t.Fatalf("insert legacy schedule: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after upgrade: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	legacy, err := st.GetSchedule(ctx, "sch_legacy")
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if legacy.Kind != model.ScheduleInterval || legacy.IntervalMinutes != 15 ||
		legacy.MissedRun != model.ScheduleMissedRunOnce || legacy.Times != nil ||
		legacy.Weekdays != nil || legacy.Timezone != "" || legacy.NextRunAt == nil ||
		!legacy.NextRunAt.Equal(next) {
		t.Fatalf("legacy schedule after upgrade = %+v", legacy)
	}
	due, err := st.DueSchedules(ctx, next)
	if err != nil || len(due) != 1 || due[0].ID != "sch_legacy" {
		t.Fatalf("DueSchedules after upgrade = %+v %v", due, err)
	}

	fresh, err := st.CreateSchedule(ctx, model.Schedule{
		Name: "After upgrade", Prompt: "p", IntervalMinutes: 30, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if fresh.Kind != model.ScheduleInterval || fresh.MissedRun != model.ScheduleMissedSkip {
		t.Fatalf("new schedule defaults = kind %q missed %q", fresh.Kind, fresh.MissedRun)
	}
}

func TestCalendarScheduleRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	next := testBase.Add(time.Hour)
	created, err := st.CreateSchedule(ctx, model.Schedule{
		Name: "Weekdays", Prompt: "p", Enabled: true, Kind: model.ScheduleCalendar,
		Times: []string{"09:00", "17:30"}, Weekdays: []string{"mon", "tue", "wed", "thu", "fri"},
		Timezone: "Europe/Amsterdam", MissedRun: model.ScheduleMissedRunOnce, NextRunAt: &next,
	})
	if err != nil {
		t.Fatalf("CreateSchedule calendar: %v", err)
	}
	if created.Kind != model.ScheduleCalendar || created.IntervalMinutes != 0 ||
		strings.Join(created.Times, ",") != "09:00,17:30" || len(created.Weekdays) != 5 ||
		created.Timezone != "Europe/Amsterdam" || created.MissedRun != model.ScheduleMissedRunOnce {
		t.Fatalf("calendar round trip = %+v", created)
	}

	created.Kind = model.ScheduleInterval
	created.IntervalMinutes = 45
	created.Times, created.Weekdays, created.Timezone = nil, nil, ""
	updated, err := st.UpdateSchedule(ctx, *created)
	if err != nil {
		t.Fatalf("UpdateSchedule to interval: %v", err)
	}
	if updated.Kind != model.ScheduleInterval || updated.Times != nil || updated.Timezone != "" {
		t.Fatalf("switched = %+v", updated)
	}

	for name, bad := range map[string]model.Schedule{
		"calendar without times": {Name: "x", Prompt: "p", Kind: model.ScheduleCalendar, Timezone: "UTC"},
		"calendar without zone":  {Name: "x", Prompt: "p", Kind: model.ScheduleCalendar, Times: []string{"01:00"}},
		"unknown kind":           {Name: "x", Prompt: "p", Kind: "cron", IntervalMinutes: 5},
		"unknown policy":         {Name: "x", Prompt: "p", IntervalMinutes: 5, MissedRun: "burst"},
	} {
		if _, err := st.CreateSchedule(ctx, bad); err == nil {
			t.Errorf("%s: CreateSchedule succeeded", name)
		}
	}
}

func TestScheduleSkipStreak(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	sched, err := st.CreateSchedule(ctx, model.Schedule{
		Name: "Hourly guard", Prompt: "check", IntervalMinutes: 60, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if sched.SkippedCount != 0 || sched.SkippedSince != nil || sched.BlockedByTaskID != "" || sched.SkipAlertedAt != nil {
		t.Fatalf("fresh schedule has a streak: %+v", sched)
	}

	first := time.Date(2026, 12, 2, 10, 54, 0, 0, time.UTC)
	next := first.Add(time.Hour)
	got, err := st.RecordScheduleSkip(ctx, sched.ID, "tsk_hung", first, &next)
	if err != nil {
		t.Fatalf("RecordScheduleSkip: %v", err)
	}
	if got.SkippedCount != 1 || got.SkippedSince == nil || !got.SkippedSince.Equal(first) ||
		got.BlockedByTaskID != "tsk_hung" || got.SkipAlertedAt != nil {
		t.Fatalf("first skip = %+v", got)
	}
	if got.NextRunAt == nil || !got.NextRunAt.Equal(next) {
		t.Fatalf("next_run_at = %v, want %v", got.NextRunAt, next)
	}

	// The same task again: the streak grows and keeps its start.
	second, third := next, next.Add(time.Hour)
	if got, err = st.RecordScheduleSkip(ctx, sched.ID, "tsk_hung", second, &third); err != nil {
		t.Fatalf("RecordScheduleSkip 2: %v", err)
	}
	if got.SkippedCount != 2 || !got.SkippedSince.Equal(first) {
		t.Fatalf("second skip = %+v", got)
	}

	// The alert is claimed once per blocking task.
	at := second.Add(time.Second)
	if ok, err := st.ClaimScheduleSkipAlert(ctx, sched.ID, "tsk_hung", at); err != nil || !ok {
		t.Fatalf("first claim = %v, %v; want true", ok, err)
	}
	if ok, err := st.ClaimScheduleSkipAlert(ctx, sched.ID, "tsk_hung", at.Add(time.Hour)); err != nil || ok {
		t.Fatalf("second claim = %v, %v; want false", ok, err)
	}
	if ok, err := st.ClaimScheduleSkipAlert(ctx, sched.ID, "tsk_other", at); err != nil || ok {
		t.Fatalf("claim for another task = %v, %v; want false", ok, err)
	}
	if got, err = st.GetSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkipAlertedAt == nil || !got.SkipAlertedAt.Equal(at) {
		t.Fatalf("skip_alerted_at = %v, want %v", got.SkipAlertedAt, at)
	}

	// A configuration edit leaves the streak alone.
	got.Prompt = "check harder"
	if got, err = st.UpdateSchedule(ctx, *got); err != nil {
		t.Fatalf("UpdateSchedule: %v", err)
	}
	if got.SkippedCount != 2 || got.BlockedByTaskID != "tsk_hung" || got.SkipAlertedAt == nil {
		t.Fatalf("streak after edit = %+v", got)
	}

	// Another blocking task starts a new streak with no alert sent.
	fourth := third.Add(time.Hour)
	if got, err = st.RecordScheduleSkip(ctx, sched.ID, "tsk_next", third, &fourth); err != nil {
		t.Fatalf("RecordScheduleSkip other task: %v", err)
	}
	if got.SkippedCount != 1 || !got.SkippedSince.Equal(third) ||
		got.BlockedByTaskID != "tsk_next" || got.SkipAlertedAt != nil {
		t.Fatalf("new streak = %+v", got)
	}

	// A created task ends the streak.
	if err := st.SetScheduleRun(ctx, sched.ID, fourth, &fourth, "tsk_fresh"); err != nil {
		t.Fatalf("SetScheduleRun: %v", err)
	}
	if got, err = st.GetSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("GetSchedule after run: %v", err)
	}
	if got.SkippedCount != 0 || got.SkippedSince != nil || got.BlockedByTaskID != "" ||
		got.SkipAlertedAt != nil || got.LastTaskID != "tsk_fresh" {
		t.Fatalf("after run = %+v", got)
	}

	if _, err := st.RecordScheduleSkip(ctx, "sch_missing", "tsk_hung", first, &next); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing schedule err = %v, want ErrNotFound", err)
	}
}
