package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func scheduleEvents(t *testing.T, st *store.Store, typ string) []model.TimelineEvent {
	t.Helper()
	events, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var out []model.TimelineEvent
	for _, event := range events {
		if event.Type == typ {
			out = append(out, event)
		}
	}
	return out
}

func countTasks(t *testing.T, o *Orchestrator) int {
	t.Helper()
	tasks, err := o.ListTasks(context.Background(), store.TaskFilter{Limit: 50})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	return len(tasks)
}

// dailyFarFromNow is a daily UTC calendar whose time of day is about twelve
// hours away from now, so neither its last nor its next occurrence is near
// the grace boundary whenever the test runs.
func dailyFarFromNow() (times []string, zone string) {
	return []string{time.Now().UTC().Add(12 * time.Hour).Format("15:04")}, "UTC"
}

func createCalendarSchedule(t *testing.T, o *Orchestrator, repo, missed string) *model.Schedule {
	t.Helper()
	times, zone := dailyFarFromNow()
	return createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Nightly"), Prompt: strp("check"), RepoPath: &repo,
		AgentKind: strp("claude"), Kind: strp(model.ScheduleCalendar),
		Times: &times, Timezone: &zone, MissedRun: &missed,
	})
}

func TestCalendarScheduleCreateUpdateResume(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()

	times := []string{"03:00", "15:30"}
	days := []string{"wednesday", "sat"}
	zone := "Asia/Tokyo"
	before := time.Now().UTC()
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Twice on two days"), Prompt: strp("p"), RepoPath: &repo,
		AgentKind: strp("claude"), Kind: strp("calendar"), Times: &times,
		Weekdays: &days, Timezone: &zone,
	})
	if sched.Kind != model.ScheduleCalendar || sched.IntervalMinutes != 0 ||
		!slices.Equal(sched.Times, []string{"03:00", "15:30"}) ||
		!slices.Equal(sched.Weekdays, []string{"wed", "sat"}) ||
		sched.Timezone != "Asia/Tokyo" || sched.MissedRun != model.ScheduleMissedSkip {
		t.Fatalf("created = %+v", sched)
	}
	cal, err := parseCalendar(*sched)
	if err != nil {
		t.Fatalf("parseCalendar: %v", err)
	}
	if sched.NextRunAt == nil || !sched.NextRunAt.After(before) ||
		!sched.NextRunAt.Equal(cal.next(sched.NextRunAt.Add(-time.Minute))) {
		t.Fatalf("next_run_at = %v, want an occurrence after creation", sched.NextRunAt)
	}
	local := sched.NextRunAt.In(cal.loc)
	if wd := local.Weekday(); wd != time.Wednesday && wd != time.Saturday {
		t.Fatalf("next run falls on %v", wd)
	}
	if hm := local.Format("15:04"); hm != "03:00" && hm != "15:30" {
		t.Fatalf("next run at %s local", hm)
	}

	// The stored row reads back the same, through the store.
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if !slices.Equal(got.Times, sched.Times) || !slices.Equal(got.Weekdays, sched.Weekdays) ||
		got.Timezone != zone || got.Kind != model.ScheduleCalendar {
		t.Fatalf("stored = %+v", got)
	}

	// A missed_run change alone keeps the due time.
	runOnce := model.ScheduleMissedRunOnce
	updated, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{MissedRun: &runOnce})
	if err != nil {
		t.Fatalf("UpdateSchedule missed_run: %v", err)
	}
	if updated.MissedRun != runOnce || !updated.NextRunAt.Equal(*sched.NextRunAt) {
		t.Fatalf("missed_run update moved next_run_at: %v -> %v", sched.NextRunAt, updated.NextRunAt)
	}

	// A new time re-times it from now.
	farTimes, utc := dailyFarFromNow()
	updated, err = o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Times: &farTimes, Timezone: &utc})
	if err != nil {
		t.Fatalf("UpdateSchedule times: %v", err)
	}
	if want := mustCalendar(t, "UTC", farTimes, []string{"wed", "sat"}).next(time.Now().UTC().Add(-time.Minute)); !updated.NextRunAt.Equal(want) {
		t.Fatalf("re-timed next_run_at = %v, want %v", updated.NextRunAt, want)
	}

	// Switching to an interval clears the calendar and starts the interval.
	interval := 90
	switched, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Kind: strp("interval"), IntervalMinutes: &interval})
	if err != nil {
		t.Fatalf("switch to interval: %v", err)
	}
	if switched.Kind != model.ScheduleInterval || switched.Times != nil || switched.Weekdays != nil ||
		switched.Timezone != "" || switched.IntervalMinutes != 90 {
		t.Fatalf("switched = %+v", switched)
	}
	if d := time.Until(*switched.NextRunAt); d < 89*time.Minute || d > 91*time.Minute {
		t.Fatalf("interval next_run_at in %v, want 90m", d)
	}

	// And back to a calendar, which needs its times again.
	if _, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Kind: strp("calendar")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("calendar without times = %v, want ErrInvalid", err)
	}
	back, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Kind: strp("calendar"), Times: &farTimes, Timezone: &utc})
	if err != nil {
		t.Fatalf("back to calendar: %v", err)
	}
	if back.IntervalMinutes != 0 || len(back.Weekdays) != 7 {
		t.Fatalf("back = %+v", back)
	}

	// Resume after a pause that outlived an occurrence: the next occurrence
	// after now, never an immediate run.
	if _, err := o.PauseSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("PauseSchedule: %v", err)
	}
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-3*time.Hour))
	resumed, err := o.ResumeSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("ResumeSchedule: %v", err)
	}
	if want := mustCalendar(t, "UTC", farTimes, nil).next(time.Now().UTC()); !resumed.NextRunAt.Equal(want) {
		t.Fatalf("resumed next_run_at = %v, want %v", resumed.NextRunAt, want)
	}
	o.runDueSchedules(ctx)
	if n := countTasks(t, o); n != 0 {
		t.Fatalf("resume created %d tasks", n)
	}
}

func TestScheduleCadenceInputConflicts(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	times := []string{"02:00"}
	interval := 60
	zone := "UTC"

	cases := map[string]ScheduleInput{
		"times without kind": {Times: &times, IntervalMinutes: &interval},
		"zone without kind":  {Timezone: &zone, IntervalMinutes: &interval},
		"interval on a calendar": {
			Kind: strp("calendar"), Times: &times, IntervalMinutes: &interval,
		},
		"unknown kind":   {Kind: strp("cron"), IntervalMinutes: &interval},
		"bad time":       {Kind: strp("calendar"), Times: &[]string{"25:00"}},
		"bad zone":       {Kind: strp("calendar"), Times: &times, Timezone: strp("Nowhere/City")},
		"bad policy":     {IntervalMinutes: &interval, MissedRun: strp("burst")},
		"local zone":     {Kind: strp("calendar"), Times: &times, Timezone: strp("Local")},
		"bad weekday":    {Kind: strp("calendar"), Times: &times, Weekdays: &[]string{"someday"}},
		"empty calendar": {Kind: strp("calendar")},
	}
	for name, in := range cases {
		in.Name, in.Prompt, in.RepoPath = strp(name), strp("p"), &repo
		if _, err := o.CreateSchedule(ctx, "", in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	// A client that only knows intervals still works, and an empty weekday
	// list on a calendar means every day.
	if _, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("Legacy client"), Prompt: strp("p"), RepoPath: &repo, IntervalMinutes: &interval,
	}); err != nil {
		t.Fatalf("interval-only create: %v", err)
	}
	every, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("Every day"), Prompt: strp("p"), RepoPath: &repo,
		Kind: strp("calendar"), Times: &times, Weekdays: &[]string{},
	})
	if err != nil {
		t.Fatalf("calendar with empty weekdays: %v", err)
	}
	if len(every.Weekdays) != 7 || every.Timezone != serverZoneName() {
		t.Fatalf("defaults = %+v", every)
	}
}

// skip: occurrences missed while the server was down are dropped, recorded
// once on the timeline, and the schedule jumps to the next future occurrence.
func TestScheduleMissedSkipPolicy(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	sched := createCalendarSchedule(t, o, t.TempDir(), model.ScheduleMissedSkip)
	cal, err := parseCalendar(*sched)
	if err != nil {
		t.Fatalf("parseCalendar: %v", err)
	}
	// Down for two days and a bit: three occurrences passed.
	last := cal.prev(time.Now().UTC())
	makeScheduleDue(t, st, sched.ID, last.Add(-48*time.Hour))

	o.runDueSchedules(ctx)

	if n := countTasks(t, o); n != 0 {
		t.Fatalf("skip policy created %d tasks", n)
	}
	missed := scheduleEvents(t, st, "schedule.missed")
	if len(missed) != 1 {
		t.Fatalf("schedule.missed events = %d, want 1", len(missed))
	}
	payload := missed[0].Payload
	if payload["schedule"] != sched.ID || payload["missed"] != float64(3) || payload["policy"] != "skip" {
		t.Fatalf("missed payload = %v", payload)
	}
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if want := cal.next(time.Now().UTC()); got.NextRunAt == nil || !got.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at = %v, want %v", got.NextRunAt, want)
	}
	if got.LastRunAt != nil || got.LastTaskID != "" {
		t.Fatalf("a skipped occurrence recorded a run: %+v", got)
	}

	// An occurrence the scheduler reaches on time still runs under skip.
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Minute))
	o.runDueSchedules(ctx)
	if n := countTasks(t, o); n != 1 {
		t.Fatalf("on-time occurrence created %d tasks, want 1", n)
	}
	if n := len(scheduleEvents(t, st, "schedule.missed")); n != 1 {
		t.Fatalf("on-time run recorded a miss (%d events)", n)
	}
}

// run_once: one catch-up task for any number of missed occurrences, never a
// burst, and the cadence moves past now.
func TestScheduleMissedRunOncePolicy(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	sched := createCalendarSchedule(t, o, t.TempDir(), model.ScheduleMissedRunOnce)
	cal, err := parseCalendar(*sched)
	if err != nil {
		t.Fatalf("parseCalendar: %v", err)
	}
	last := cal.prev(time.Now().UTC())
	makeScheduleDue(t, st, sched.ID, last.Add(-5*24*time.Hour))

	o.runDueSchedules(ctx)
	o.runDueSchedules(ctx) // a second pass must not add a second catch-up

	if n := countTasks(t, o); n != 1 {
		t.Fatalf("run_once created %d tasks, want 1", n)
	}
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if want := cal.next(time.Now().UTC()); !got.NextRunAt.Equal(want) || got.LastTaskID == "" {
		t.Fatalf("after catch-up = next %v (want %v) last task %q", got.NextRunAt, want, got.LastTaskID)
	}
	caught := scheduleEvents(t, st, "schedule.caught_up")
	if len(caught) != 1 || caught[0].Payload["missed"] != float64(6) ||
		caught[0].Payload["task"] != got.LastTaskID {
		t.Fatalf("caught_up events = %+v", caught)
	}
	if n := len(scheduleEvents(t, st, "schedule.missed")); n != 0 {
		t.Fatalf("run_once recorded %d schedule.missed events", n)
	}

	// The active-task rule still holds for a catch-up: a later outage while
	// the catch-up task is queued skips instead of stacking a second task.
	makeScheduleDue(t, st, sched.ID, last.Add(-24*time.Hour))
	o.runDueSchedules(ctx)
	if n := countTasks(t, o); n != 1 {
		t.Fatalf("catch-up while active created %d tasks, want 1", n)
	}
	if n := len(scheduleEvents(t, st, "schedule.skipped")); n != 1 {
		t.Fatalf("schedule.skipped events = %d, want 1", n)
	}
}

// An interval schedule under skip: the newest boundary is on time, so it
// runs, and the boundaries before it are recorded as missed.
func TestScheduleIntervalSkipRunsNewestOnTimeBoundary(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	interval := 60
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Hourly"), Prompt: strp("p"), RepoPath: &repo,
		AgentKind: strp("claude"), IntervalMinutes: &interval,
	})
	if sched.MissedRun != model.ScheduleMissedSkip {
		t.Fatalf("default missed_run = %q", sched.MissedRun)
	}
	due := time.Now().UTC().Add(-181 * time.Minute)
	makeScheduleDue(t, st, sched.ID, due)

	o.runDueSchedules(ctx)

	if n := countTasks(t, o); n != 1 {
		t.Fatalf("tasks = %d, want 1", n)
	}
	missed := scheduleEvents(t, st, "schedule.missed")
	if len(missed) != 1 || missed[0].Payload["missed"] != float64(3) {
		t.Fatalf("missed events = %+v", missed)
	}
	got, _ := o.GetSchedule(ctx, sched.ID)
	if want := due.Add(240 * time.Minute).Truncate(time.Millisecond); !got.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at = %v, want %v (anchored, no drift)", got.NextRunAt, want)
	}

	// Fully late: nothing on time, so nothing runs.
	if _, err := o.MarkDone(ctx, got.LastTaskID); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-150*time.Minute))
	o.runDueSchedules(ctx)
	if n := countTasks(t, o); n != 1 {
		t.Fatalf("fully late occurrence created a task (%d)", n)
	}
	if n := len(scheduleEvents(t, st, "schedule.missed")); n != 2 {
		t.Fatalf("schedule.missed events = %d, want 2", n)
	}
}

func TestSchedulePreview(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()

	times := []string{"21:00", "09:00"}
	zone := "America/New_York"
	preview, err := o.PreviewSchedule(ctx, SchedulePreviewInput{ScheduleInput: ScheduleInput{
		Kind: strp("calendar"), Times: &times, Weekdays: &[]string{"mon", "fri"}, Timezone: &zone,
	}})
	if err != nil {
		t.Fatalf("PreviewSchedule: %v", err)
	}
	cal := mustCalendar(t, zone, times, []string{"mon", "fri"})
	want := runsFrom(cal, preview.NextRuns[0].Add(-time.Nanosecond), 3)
	if len(preview.NextRuns) != 3 || !slices.EqualFunc(preview.NextRuns, want, time.Time.Equal) ||
		!preview.NextRuns[0].After(time.Now()) {
		t.Fatalf("preview runs = %v, want %v", preview.NextRuns, want)
	}
	if preview.Kind != "calendar" || preview.Timezone != zone ||
		!slices.Equal(preview.Times, []string{"09:00", "21:00"}) || preview.MissedRun != "skip" {
		t.Fatalf("preview = %+v", preview)
	}

	// The server's zone fills an empty timezone, so the editor can show it.
	preview, err = o.PreviewSchedule(ctx, SchedulePreviewInput{
		ScheduleInput: ScheduleInput{Kind: strp("calendar"), Times: &times}, Count: 1,
	})
	if err != nil || preview.Timezone != serverZoneName() || len(preview.NextRuns) != 1 {
		t.Fatalf("default zone preview = %+v %v", preview, err)
	}

	// An interval preview of a new schedule starts one interval from now.
	interval := 30
	preview, err = o.PreviewSchedule(ctx, SchedulePreviewInput{ScheduleInput: ScheduleInput{IntervalMinutes: &interval}})
	if err != nil {
		t.Fatalf("interval preview: %v", err)
	}
	if d := time.Until(preview.NextRuns[0]); d < 29*time.Minute || d > 31*time.Minute ||
		preview.NextRuns[2].Sub(preview.NextRuns[1]) != 30*time.Minute {
		t.Fatalf("interval preview = %v", preview.NextRuns)
	}

	// For a stored schedule, an unchanged cadence keeps its next run; a
	// changed one starts again from now.
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Stored"), Prompt: strp("p"), RepoPath: &repo, IntervalMinutes: &interval,
	})
	stored := time.Now().UTC().Add(7 * time.Minute).Truncate(time.Millisecond)
	makeScheduleDue(t, st, sched.ID, stored)
	preview, err = o.PreviewSchedule(ctx, SchedulePreviewInput{ScheduleID: sched.ID})
	if err != nil || !preview.NextRuns[0].Equal(stored) {
		t.Fatalf("unchanged preview = %+v %v, want first %v", preview, err, stored)
	}
	hourly := 60
	preview, err = o.PreviewSchedule(ctx, SchedulePreviewInput{
		ScheduleID: sched.ID, ScheduleInput: ScheduleInput{IntervalMinutes: &hourly},
	})
	if err != nil || time.Until(preview.NextRuns[0]) < 59*time.Minute {
		t.Fatalf("changed preview = %+v %v", preview, err)
	}

	for name, in := range map[string]SchedulePreviewInput{
		"bad time":    {ScheduleInput: ScheduleInput{Kind: strp("calendar"), Times: &[]string{"7pm"}}},
		"no interval": {},
		"count":       {ScheduleInput: ScheduleInput{IntervalMinutes: &interval}, Count: 11},
	} {
		if _, err := o.PreviewSchedule(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := o.PreviewSchedule(ctx, SchedulePreviewInput{ScheduleID: "sch_missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing schedule = %v, want ErrNotFound", err)
	}
}
