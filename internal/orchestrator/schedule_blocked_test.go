package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// heldSchedule creates an hourly schedule whose last task is a live task, as
// a run that never ended leaves it.
func heldSchedule(t *testing.T, o *Orchestrator, st *store.Store, taskID string, policy string) *model.Schedule {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	interval := 60
	in := ScheduleInput{
		Name: strp("Hourly sync"), Prompt: strp("check the pipeline"),
		RepoPath: &repo, AgentKind: strp("claude"), IntervalMinutes: &interval,
	}
	if policy != "" {
		in.MissedRun = &policy
	}
	sched := createAutomationSchedule(t, o, in)
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "Hourly sync", Prompt: "check the pipeline",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskRunning, ScheduleID: sched.ID,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	next := time.Now().UTC().Add(time.Hour)
	if err := st.SetScheduleRun(ctx, sched.ID, time.Now().UTC().Add(-time.Hour), &next, taskID); err != nil {
		t.Fatalf("SetScheduleRun: %v", err)
	}
	return sched
}

// timelineCount counts schedule timeline rows of one type for a schedule.
func timelineCount(t *testing.T, st *store.Store, typ, scheduleID string) int {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Type == typ && ev.Payload["schedule"] == scheduleID {
			n++
		}
	}
	return n
}

func scheduleTaskCount(t *testing.T, o *Orchestrator) int {
	t.Helper()
	tasks, err := o.ListTasks(context.Background(), store.TaskFilter{Limit: 50})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	return len(tasks)
}

func TestScheduleHeldBehindLiveTaskAlertsOncePerTask(t *testing.T) {
	installFakeAgent(t, "claude")
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{{
			Name: "ops", URL: srv.URL, Format: config.WebhookFormatGeneric,
			Events: []string{config.WebhookEventScheduleBlocked},
		}}
	})
	ctx := context.Background()
	sched := heldSchedule(t, o, st, "tsk_hung", "")

	// First skip: recorded on the row, no alert yet.
	due1 := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Millisecond)
	makeScheduleDue(t, st, sched.ID, due1)
	o.runDueSchedules(ctx)
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 1 || got.SkippedSince == nil || !got.SkippedSince.Equal(due1) ||
		got.BlockedByTaskID != "tsk_hung" || got.BlockedByStatus != model.TaskRunning ||
		got.SkipAlertedAt != nil {
		t.Fatalf("after one skip = %+v", got)
	}
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("next_run_at = %v, want it advanced past now", got.NextRunAt)
	}
	assertNoWebhook(t, ch)

	// Second skip behind the same task reaches the default threshold.
	due2 := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	makeScheduleDue(t, st, sched.ID, due2)
	o.runDueSchedules(ctx)
	if got, err = o.GetSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 2 || !got.SkippedSince.Equal(due1) || got.SkipAlertedAt == nil {
		t.Fatalf("after two skips = %+v", got)
	}
	var payload genericWebhookPayload
	if err := json.Unmarshal(waitWebhook(t, ch).body, &payload); err != nil {
		t.Fatalf("decode webhook: %v", err)
	}
	if payload.Event != config.WebhookEventScheduleBlocked || payload.Task.ID != "tsk_hung" ||
		payload.Task.Status != string(model.TaskRunning) || payload.Schedule == nil ||
		payload.Schedule.ID != sched.ID || payload.Schedule.Name != "Hourly sync" ||
		payload.Schedule.SkippedCount != 2 || payload.Schedule.SkippedSince == nil ||
		!payload.Schedule.SkippedSince.Equal(due1) ||
		!strings.HasSuffix(payload.Schedule.URL, "/automations?schedule="+sched.ID) ||
		!strings.HasSuffix(payload.URL, "/tasks/tsk_hung") {
		t.Fatalf("schedule_blocked payload = %+v (schedule %+v)", payload, payload.Schedule)
	}

	// Third skip: the streak grows, the alert is not sent again.
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-30*time.Second))
	o.runDueSchedules(ctx)
	if got, err = o.GetSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 3 || !got.SkippedSince.Equal(due1) {
		t.Fatalf("after three skips = %+v", got)
	}
	assertNoWebhook(t, ch)
	if n := timelineCount(t, st, "schedule.skipped", sched.ID); n != 3 {
		t.Fatalf("schedule.skipped events = %d, want 3", n)
	}
	if n := timelineCount(t, st, "schedule.blocked", sched.ID); n != 1 {
		t.Fatalf("schedule.blocked events = %d, want 1", n)
	}
	if n := scheduleTaskCount(t, o); n != 1 {
		t.Fatalf("tasks = %d, want only the hung one", n)
	}
	deliveries, err := o.ListWebhookDeliveries(ctx, WebhookDeliveryQuery{TaskID: "tsk_hung"})
	if err != nil {
		t.Fatalf("ListWebhookDeliveries: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Event != config.WebhookEventScheduleBlocked ||
		deliveries[0].Destination != "ops" {
		t.Fatalf("deliveries = %+v", deliveries)
	}

	// The task ends: the row says so on read, and keeps the streak until the
	// next occurrence runs.
	if err := st.SetTaskStatus(ctx, "tsk_hung", model.TaskReview, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	list, err := o.ListSchedules(ctx, "")
	if err != nil {
		t.Fatalf("ListSchedules: %v", err)
	}
	if len(list) != 1 || list[0].BlockedByStatus != model.TaskReview || list[0].SkippedCount != 3 {
		t.Fatalf("list after the task settled = %+v", list)
	}

	// The next occurrence creates a task and ends the streak.
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-10*time.Second))
	o.runDueSchedules(ctx)
	if got, err = o.GetSchedule(ctx, sched.ID); err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 0 || got.SkippedSince != nil || got.BlockedByTaskID != "" ||
		got.BlockedByStatus != "" || got.SkipAlertedAt != nil ||
		got.LastTaskID == "" || got.LastTaskID == "tsk_hung" {
		t.Fatalf("after a run = %+v", got)
	}
	if n := scheduleTaskCount(t, o); n != 2 {
		t.Fatalf("tasks = %d, want 2", n)
	}
}

func TestScheduleBlockedAlertOffKeepsTheStreak(t *testing.T) {
	installFakeAgent(t, "claude")
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.ScheduleBlockedAfter = 0
		// No event list: every event, schedule_blocked included.
		cfg.Notifications.Webhooks = []config.WebhookDestination{{Name: "all", URL: srv.URL}}
	})
	ctx := context.Background()
	sched := heldSchedule(t, o, st, "tsk_long", "")
	for i := 3; i > 0; i-- {
		makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Duration(i)*time.Second))
		o.runDueSchedules(ctx)
	}
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 3 || got.SkipAlertedAt != nil {
		t.Fatalf("streak = %+v, want 3 skips and no alert", got)
	}
	assertNoWebhook(t, ch)
	if n := timelineCount(t, st, "schedule.blocked", sched.ID); n != 0 {
		t.Fatalf("schedule.blocked events = %d, want 0", n)
	}
}

func TestScheduleRunNowEndsTheStreak(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	sched := heldSchedule(t, o, st, "tsk_stuck", "")
	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Minute))
	o.runDueSchedules(ctx)
	if got, _ := o.GetSchedule(ctx, sched.ID); got == nil || got.SkippedCount != 1 {
		t.Fatalf("before run now = %+v", got)
	}
	got, task, err := o.RunScheduleNow(ctx, sched.ID)
	if err != nil {
		t.Fatalf("RunScheduleNow: %v", err)
	}
	if got.SkippedCount != 0 || got.BlockedByTaskID != "" || got.LastTaskID != task.ID {
		t.Fatalf("after run now = %+v", got)
	}
}

// The streak's start is the due time of the occurrence that was skipped: the
// newest on-time one under skip, the first missed one for a run_once
// catch-up.
func TestScheduleSkipStreakStartsAtTheSkippedOccurrence(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	skip := heldSchedule(t, o, st, "tsk_skip", model.ScheduleMissedSkip)
	// 62 minutes late on an hourly cadence: the 62-minute-old occurrence is
	// missed, the 2-minute-old one is on time and is skipped.
	due := time.Now().UTC().Add(-62 * time.Minute).Truncate(time.Millisecond)
	makeScheduleDue(t, st, skip.ID, due)
	o.runDueSchedules(ctx)
	got, err := o.GetSchedule(ctx, skip.ID)
	if err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 1 || got.SkippedSince == nil || !got.SkippedSince.Equal(due.Add(time.Hour)) {
		t.Fatalf("skip policy streak = %+v, want it to start at %v", got, due.Add(time.Hour))
	}

	once := heldSchedule(t, o, st, "tsk_once", model.ScheduleMissedRunOnce)
	makeScheduleDue(t, st, once.ID, due)
	o.runDueSchedules(ctx)
	if got, err = o.GetSchedule(ctx, once.ID); err != nil {
		t.Fatalf("GetSchedule: %v", err)
	}
	if got.SkippedCount != 1 || got.SkippedSince == nil || !got.SkippedSince.Equal(due) {
		t.Fatalf("run_once streak = %+v, want it to start at %v", got, due)
	}
}

func TestScheduleBlockedDesktopNotification(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.UI.Notifications = true
	})
	ctx := context.Background()
	sched := heldSchedule(t, o, st, "tsk_desk", "")
	for i := 2; i > 0; i-- {
		makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Duration(i)*time.Second))
		o.runDueSchedules(ctx)
	}
	deadline := time.Now().Add(testWaitBound(t))
	var calls []notificationCall
	for {
		if calls = fake.notificationCalls(); len(calls) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(calls) != 1 {
		t.Fatalf("notifications = %+v, want one", calls)
	}
	if calls[0].Title != "Schedule held: Hourly sync" || calls[0].Sound != "request" ||
		!strings.Contains(calls[0].Body, "Skipped 2 runs in a row since") ||
		!strings.Contains(calls[0].Body, "its last task is still running") {
		t.Fatalf("notification = %+v", calls[0])
	}

	makeScheduleDue(t, st, sched.ID, time.Now().UTC())
	o.runDueSchedules(ctx)
	time.Sleep(200 * time.Millisecond)
	if calls = fake.notificationCalls(); len(calls) != 1 {
		t.Fatalf("notifications after a third skip = %+v, want still one", calls)
	}
}

func TestScheduleBlockedSlackPayload(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	since := time.Date(2026, 12, 2, 10, 54, 0, 0, time.UTC)
	sched := model.Schedule{ID: "sch_guard", Name: "Hourly sync", SkippedCount: 29, SkippedSince: &since}
	task := &model.Task{ID: "tsk_hung", Title: "Hourly sync", Status: model.TaskNeedsInput, RepoPath: "/repo/shop"}
	raw, err := json.Marshal(o.scheduleBlockedPayload(config.WebhookFormatSlack, sched, task, nil))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[schedule_blocked] Hourly sync",
		"Skipped 29 runs in a row since 2 Dec 10:54 UTC: its last task is still waiting for your input.",
		"Task: Hourly sync (waiting for your input)",
		"Repo: /repo/shop",
		"http://127.0.0.1:8789/tasks/tsk_hung",
		"Schedule: http://127.0.0.1:8789/automations?schedule=sch_guard",
	} {
		if !strings.Contains(payload.Text, want) {
			t.Errorf("slack text missing %q:\n%s", want, payload.Text)
		}
	}
}
