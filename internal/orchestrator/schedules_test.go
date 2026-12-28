package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func createAutomationSchedule(t *testing.T, o *Orchestrator, in ScheduleInput) *model.Schedule {
	t.Helper()
	sched, err := o.CreateSchedule(context.Background(), "", in)
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	return sched
}

func makeScheduleDue(t *testing.T, st *store.Store, id string, at time.Time) {
	t.Helper()
	if err := st.SetScheduleNextRun(context.Background(), id, &at); err != nil {
		t.Fatalf("SetScheduleNextRun: %v", err)
	}
}

func TestScheduleCreateFillsDefaultsAndFirstRun(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()

	template, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Nightly"), Prompt: strp("check"), RepoPath: &repo, AgentKind: strp("claude"),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	interval := 45
	before := time.Now().UTC().Add(-time.Millisecond)
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Nightly checks"), Prompt: strp("run the checks"),
		TemplateID: &template.ID, IntervalMinutes: &interval,
	})
	after := time.Now().UTC().Add(time.Millisecond)

	if sched.ID == "" || !sched.Enabled || sched.IntervalMinutes != 45 {
		t.Fatalf("created = %+v", sched)
	}
	if sched.RepoPath != repo || sched.AgentKind != "claude" {
		t.Fatalf("defaults not filled: repo=%q agent=%q", sched.RepoPath, sched.AgentKind)
	}
	if sched.KeptSettings != nil || sched.PausedReason != "" {
		t.Fatalf("new schedule keeps %+v, paused because %q", sched.KeptSettings, sched.PausedReason)
	}
	if sched.NextRunAt == nil {
		t.Fatal("next_run_at is nil")
	}
	minNext, maxNext := before.Add(45*time.Minute), after.Add(45*time.Minute)
	if sched.NextRunAt.Before(minNext) || sched.NextRunAt.After(maxNext) {
		t.Fatalf("next_run_at = %v, want between %v and %v", sched.NextRunAt, minNext, maxNext)
	}
	if sched.LastRunAt != nil || sched.LastTaskID != "" {
		t.Fatalf("fresh schedule run state = %+v", sched)
	}

	list, err := o.ListSchedules(ctx, "")
	if err != nil {
		t.Fatalf("ListSchedules: %v", err)
	}
	if len(list) != 1 || list[0].ID != sched.ID {
		t.Fatalf("list = %+v", list)
	}
}

func TestScheduleDueCreatesOneTaskAndSkipsWhileActive(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	interval := 15
	// run_once is the catch-up rule every interval schedule had before the
	// missed-run policy existed (migration 0026 pins existing rows to it):
	// an overdue occurrence runs one task and the cadence moves past now.
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Recurring review"), Prompt: strp("review the repo"),
		RepoPath: &repo, AgentKind: strp("claude"), IntervalMinutes: &interval,
		MissedRun: strp(model.ScheduleMissedRunOnce),
	})

	due := time.Now().UTC().Add(-100 * time.Minute).Truncate(time.Millisecond)
	makeScheduleDue(t, st, sched.ID, due)
	o.runDueSchedules(ctx)

	tasks, err := o.ListTasks(ctx, store.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(tasks))
	}
	task := tasks[0]
	if task.ScheduleID != sched.ID || task.ProfileID != "" {
		t.Fatalf("task links = schedule %q profile %q", task.ScheduleID, task.ProfileID)
	}
	if task.Title != "Recurring review" || task.Prompt != "review the repo" {
		t.Fatalf("task = %+v", task)
	}
	if task.Status != model.TaskQueued || !task.AutoStart {
		t.Fatalf("task should be queued for the queue scheduler: %+v", task)
	}

	first, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if first.LastTaskID != task.ID || first.LastRunAt == nil {
		t.Fatalf("run state = %+v", first)
	}
	if first.NextRunAt == nil || !first.NextRunAt.After(time.Now()) ||
		first.NextRunAt.After(time.Now().Add(16*time.Minute)) {
		t.Fatalf("next_run_at = %v, want a future boundary at most one interval ahead", first.NextRunAt)
	}
	// Anchored on the previous due time: always a whole interval from it.
	if delta := first.NextRunAt.Sub(due); delta <= 0 || delta%(15*time.Minute) != 0 {
		t.Fatalf("next_run_at - due = %v, want a positive multiple of 15m", delta)
	}

	// A second occurrence while the first task is queued is skipped, not
	// duplicated, and still advances the cadence.
	again := time.Now().UTC().Add(-time.Minute)
	makeScheduleDue(t, st, sched.ID, again)
	o.runDueSchedules(ctx)
	tasks, err = o.ListTasks(ctx, store.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListTasks after skip: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks after skip = %d, want 1", len(tasks))
	}
	skipped, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule after skip: %v", err)
	}
	if skipped.LastTaskID != task.ID {
		t.Fatalf("skipped occurrence replaced last_task_id = %q", skipped.LastTaskID)
	}
	if skipped.NextRunAt == nil || !skipped.NextRunAt.After(time.Now()) {
		t.Fatalf("skipped next_run_at = %v, want the future", skipped.NextRunAt)
	}
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	foundSkip := false
	for _, event := range events {
		if event.Type == "schedule.skipped" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Fatal("missing schedule.skipped timeline event")
	}

	// Once the previous task is settled, the next occurrence is allowed.
	if _, err := o.MarkDone(ctx, task.ID); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	third := time.Now().UTC().Add(-time.Minute)
	makeScheduleDue(t, st, sched.ID, third)
	o.runDueSchedules(ctx)
	tasks, err = o.ListTasks(ctx, store.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListTasks after settle: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks after settle = %d, want 2", len(tasks))
	}
}

func TestScheduleNextRunHasNoDrift(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 7, 0, 0, time.UTC)
	due := now.Add(-100 * time.Minute)
	sched := model.Schedule{IntervalMinutes: 15, NextRunAt: &due}

	next := nextScheduleRun(sched, now)
	want := due.Add(105 * time.Minute) // 100m overdue -> 7 intervals from due
	if !next.Equal(want) {
		t.Fatalf("next = %v, want %v (no drift from the previous due time)", next, want)
	}
	if !next.After(now) || next.Sub(now) > 15*time.Minute {
		t.Fatalf("next = %v, want the first interval boundary after %v", next, now)
	}

	// A schedule that has never run starts one interval from now.
	fresh := nextScheduleRun(model.Schedule{IntervalMinutes: 30}, now)
	if !fresh.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("fresh next = %v, want now+30m", fresh)
	}
}

func TestScheduleRunNowDoesNotMoveNextRun(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	interval := 60
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Manual run"), Prompt: strp("do it"),
		RepoPath: &repo, AgentKind: strp("claude"), IntervalMinutes: &interval,
	})
	future := time.Now().UTC().Add(90 * time.Minute)
	makeScheduleDue(t, st, sched.ID, future)
	before, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}

	ran, task, err := o.RunScheduleNow(ctx, sched.ID)
	if err != nil {
		t.Fatalf("RunScheduleNow: %v", err)
	}
	if task == nil || task.ScheduleID != sched.ID {
		t.Fatalf("run-now task = %+v", task)
	}
	if ran.NextRunAt == nil || before.NextRunAt == nil || !ran.NextRunAt.Equal(*before.NextRunAt) {
		t.Fatalf("next_run_at moved: before=%v after=%v", before.NextRunAt, ran.NextRunAt)
	}
	if ran.LastTaskID != task.ID || ran.LastRunAt == nil {
		t.Fatalf("run-now state = %+v", ran)
	}
}

func TestSchedulePauseResume(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	interval := 15
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Pause me"), Prompt: strp("p"),
		RepoPath: &repo, AgentKind: strp("claude"), IntervalMinutes: &interval,
	})

	paused, err := o.PauseSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("PauseSchedule: %v", err)
	}
	if paused.Enabled {
		t.Fatalf("paused = %+v", paused)
	}
	// An occurrence that was missed while paused does not fire on resume.
	missed := time.Now().UTC().Add(-time.Hour)
	makeScheduleDue(t, st, sched.ID, missed)
	resumed, err := o.ResumeSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("ResumeSchedule: %v", err)
	}
	if !resumed.Enabled {
		t.Fatalf("resumed = %+v", resumed)
	}
	if resumed.NextRunAt == nil || !resumed.NextRunAt.After(time.Now()) ||
		resumed.NextRunAt.After(time.Now().Add(16*time.Minute)) {
		t.Fatalf("resumed next_run_at = %v, want now + interval", resumed.NextRunAt)
	}

	// PATCH enabled:false behaves like pause.
	disabled := false
	patched, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Enabled: &disabled})
	if err != nil {
		t.Fatalf("UpdateSchedule disable: %v", err)
	}
	if patched.Enabled {
		t.Fatalf("patched enabled = %+v", patched)
	}

	// PATCH enabled:true behaves like resume: an occurrence still ahead is
	// kept, a missed one moves to now + interval.
	enabled := true
	ahead := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Millisecond)
	makeScheduleDue(t, st, sched.ID, ahead)
	patched, err = o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Enabled: &enabled})
	if err != nil {
		t.Fatalf("UpdateSchedule enable: %v", err)
	}
	if !patched.Enabled || patched.NextRunAt == nil || !patched.NextRunAt.Equal(ahead) {
		t.Fatalf("enabled with next run ahead = %+v (next %v), want next run %v kept",
			patched.Enabled, patched.NextRunAt, ahead)
	}
	if _, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Enabled: &disabled}); err != nil {
		t.Fatalf("UpdateSchedule disable: %v", err)
	}
	makeScheduleDue(t, st, sched.ID, missed)
	patched, err = o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Enabled: &enabled})
	if err != nil {
		t.Fatalf("UpdateSchedule enable: %v", err)
	}
	if patched.NextRunAt == nil || !patched.NextRunAt.After(time.Now()) ||
		patched.NextRunAt.After(time.Now().Add(16*time.Minute)) {
		t.Fatalf("enabled after a miss: next_run_at = %v, want now + interval", patched.NextRunAt)
	}
}

func TestScheduleCreateFailureAdvancesAndKeepsEnabled(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	interval := 10
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Broken repo"), Prompt: strp("p"),
		RepoPath: &missing, AgentKind: strp("claude"), IntervalMinutes: &interval,
	})
	due := time.Now().UTC().Add(-time.Hour)
	makeScheduleDue(t, st, sched.ID, due)

	o.runDueSchedules(ctx)

	tasks, err := o.ListTasks(ctx, store.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("tasks = %d, want none", len(tasks))
	}
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if !got.Enabled {
		t.Fatal("failed task creation disabled the schedule")
	}
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("next_run_at = %v, want the future", got.NextRunAt)
	}
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Type == "schedule.failed" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing schedule.failed timeline event")
	}
}

func TestScheduleValidationAndReferences(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()

	zero := 0
	five := 5
	if _, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("Bad interval"), Prompt: strp("p"), RepoPath: &repo,
		IntervalMinutes: &zero,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero interval = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Prompt: strp("p"), RepoPath: &repo, IntervalMinutes: &five,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing name = %v, want ErrInvalid", err)
	}
	std := 5
	if _, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("Missing template"), Prompt: strp("p"), RepoPath: &repo,
		TemplateID: strp("tpl_missing"), IntervalMinutes: &std,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown template = %v, want ErrInvalid", err)
	}

	// A schedule cannot be set up with a named agent, or moved onto one.
	agent := testAgent(t, o, "", model.AgentProfile{Name: "Nightly agent"})
	if _, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: strp("Named agent"), Prompt: strp("p"), RepoPath: &repo,
		ProfileID: &agent.ID, IntervalMinutes: &std,
	}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "named agents were archived") {
		t.Fatalf("schedule with a named agent = %v, want a refusal", err)
	}
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Plain"), Prompt: strp("p"), RepoPath: &repo, IntervalMinutes: &std,
	})
	if _, err := o.UpdateSchedule(ctx, sched.ID, ScheduleInput{ProfileID: &agent.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("move onto a named agent = %v, want ErrInvalid", err)
	}
}
