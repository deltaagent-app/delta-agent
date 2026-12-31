package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// waitSpendIdle waits until no pause or stop for the task is in flight.
func waitSpendIdle(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		o.mu.Lock()
		ar, ok := o.active[id]
		acting := ok && ar.spend.acting
		o.mu.Unlock()
		if !acting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("spend action for %s still in flight", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitSpendAlertLoop waits until the alert loop has finished a whole look at the
// budgets that began after this call. Every alert due at the call then has its
// timeline row, whether the loop or the caller claimed it.
func waitSpendAlertLoop(t *testing.T, o *Orchestrator) {
	t.Helper()
	deadline := time.After(testWaitBound(t))
	// The loop takes a kick only between looks and the channel holds one. So
	// the second kick fits once the loop took the first, and the third once
	// the look of the first is over.
	for range 3 {
		select {
		case o.spendAlertKick <- struct{}{}:
		case <-deadline:
			t.Fatal("the spend alert loop did not finish a look at the budgets")
		}
	}
}

// startMetered starts a project task and holds its agent working.
func startMetered(t *testing.T, o *Orchestrator, st *store.Store, fake *resumeFakeHerdr, project *model.Project, id string) model.Run {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, ProjectID: project.ID, Title: "Metered " + id, Prompt: "do it", RepoPath: project.Path,
		AgentKind: "claude", Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(ctx, id); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	holdRunning(t, o, st, fake, id)
	run, err := st.LatestRun(ctx, id)
	if err != nil || run == nil {
		t.Fatalf("LatestRun = %+v, %v", run, err)
	}
	return *run
}

func spendEvents(t *testing.T, o *Orchestrator, id, typ string) []model.TimelineEvent {
	t.Helper()
	events, err := o.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.TimelineEvent
	for _, ev := range events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func TestTaskLimitPausesUntilAPersonReplies(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Metered", t.TempDir())
	// The project's limit is lower than the platform's, so it applies.
	platformLimit, projectLimit, pct := int64(100), int64(50), 80
	if err := o.SetSpendPolicy(ctx, 1, model.SpendPolicy{TaskLimitCents: &platformLimit, AlertPercent: &pct}); err != nil {
		t.Fatal(err)
	}
	if err := o.SetProjectCostPolicy(ctx, project.ID, 1, model.ProjectCostPolicy{TaskLimitCents: &projectLimit}); err != nil {
		t.Fatal(err)
	}
	const id = "tsk_metered"
	run := startMetered(t, o, st, fake, project, id)
	spend := func(cost float64) {
		t.Helper()
		if err := st.SetRunUsage(ctx, run.ID, model.Usage{CostUSD: cost}); err != nil {
			t.Fatal(err)
		}
		o.enforceTaskSpend(ctx, id, run.ID)
		waitSpendIdle(t, o, id)
	}

	// 82% of the limit warns once and changes nothing else.
	spend(0.41)
	spend(0.42)
	if alerts := spendEvents(t, o, id, eventSpendAlert); len(alerts) != 1 || alerts[0].Payload["level"] != spendLevelWarning {
		t.Fatalf("alerts after the warning = %+v", alerts)
	}
	if got, _ := st.GetTask(ctx, id); got.Status != model.TaskRunning {
		t.Fatalf("status after the warning = %s", got.Status)
	}

	// At the limit the agent is interrupted and the task waits for a person.
	spend(0.52)
	waitTaskStatus(t, st, id, model.TaskNeedsInput)
	if keys := fake.sentKeys(); len(keys) != 1 || strings.Join(keys[0], ",") != "esc" {
		t.Fatalf("keys = %v, want one esc", keys)
	}
	if len(spendEvents(t, o, id, eventSpendTaskPaused)) != 1 {
		t.Fatal("no spend.task_paused event")
	}
	msgs, _, err := st.ListMessages(ctx, run.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	noted := false
	for _, m := range msgs {
		noted = noted || strings.Contains(m.Content, "Delta Agent paused this task")
	}
	if !noted {
		t.Fatal("the conversation does not say why the task paused")
	}

	// The settled turn stays paused rather than going to review.
	fake.setStatus("idle")
	if err := o.transition(id, model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetTask(ctx, id); got.Status != model.TaskNeedsInput {
		t.Fatalf("settled status = %s, want needs_input", got.Status)
	}
	view, err := o.GetTask(ctx, id)
	if err != nil || view.Spend == nil || !view.Spend.Paused || view.Spend.SinceReplyUSD != 0.52 ||
		view.Spend.LimitUSD == nil || *view.Spend.LimitUSD != 0.5 {
		t.Fatalf("view spend = %+v, %v", view.Spend, err)
	}

	// An agent's message does not resume it; a person's reply does, with
	// one more limit from here. The sender runs in the paused task's mode,
	// so the permission gate lets its message through to the spend check.
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_parent", ProjectID: project.ID, Title: "Parent", Prompt: "p", RepoPath: project.Path,
		AgentKind: "claude", Status: model.TaskRunning, PermissionMode: model.PermissionCLI,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SendMessageAs(ctx, AgentCaller("tsk_parent"), id, "keep going", nil, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("agent message = %v, want a conflict", err)
	}
	if _, err := o.SendMessage(ctx, id, "go on", nil, nil); err != nil {
		t.Fatalf("person's reply: %v", err)
	}
	waitTimeline(t, o, id, eventSpendTaskResumed)
	if total, base, err := st.TaskSpend(ctx, id); err != nil || total != 0.52 || base != 0.52 {
		t.Fatalf("spend after reply = %v, %v, %v", total, base, err)
	}
	view, err = o.GetTask(ctx, id)
	if err != nil || view.Spend == nil || view.Spend.Paused || view.Spend.SinceReplyUSD != 0 {
		t.Fatalf("view spend after reply = %+v, %v", view.Spend, err)
	}
}

func TestTaskLimitStopsAnAgentThatKeepsSpending(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	o.timing.spendInterruptEvery = 0
	ctx := context.Background()
	project := createTestProject(t, o, "Runaway", t.TempDir())
	limit := int64(10)
	if err := o.SetSpendPolicy(ctx, 1, model.SpendPolicy{TaskLimitCents: &limit}); err != nil {
		t.Fatal(err)
	}
	const id = "tsk_runaway"
	run := startMetered(t, o, st, fake, project, id)
	// The agent ignores every interrupt and keeps spending. (The fake goes
	// idle on any key.)
	for i := range spendMaxInterrupts + 1 {
		fake.setStatus("working")
		if err := st.SetRunUsage(ctx, run.ID, model.Usage{CostUSD: 0.2 + float64(i)/10}); err != nil {
			t.Fatal(err)
		}
		o.enforceTaskSpend(ctx, id, run.ID)
		waitSpendIdle(t, o, id)
	}
	waitTaskStatus(t, st, id, model.TaskStopped)
	if keys := fake.sentKeys(); len(keys) != spendMaxInterrupts {
		t.Fatalf("interrupts = %d, want %d", len(keys), spendMaxInterrupts)
	}
	if len(spendEvents(t, o, id, eventSpendTaskStopped)) != 1 {
		t.Fatal("no spend.task_stopped event")
	}
	// A person retrying the task starts a new window.
	fake.setStatus("idle")
	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if total, base, err := st.TaskSpend(ctx, id); err != nil || base != total || base < 0.5 {
		t.Fatalf("spend after retry = %v, %v, %v", total, base, err)
	}
}

func TestPlatformBudgetsHoldNewWork(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Budgeted", t.TempDir())
	now := time.Now().UTC()
	newTask := func(id, schedule string) model.Task {
		task := model.Task{
			ID: id, ProjectID: project.ID, Title: id, Prompt: "do " + id, RepoPath: project.Path,
			AgentKind: "claude", Status: model.TaskQueued, AutoStart: true, ScheduleID: schedule,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		return task
	}
	zero := int64(0)
	// A spent automation budget holds what schedules start, not manual work.
	if err := o.SetSpendPolicy(ctx, 1, model.SpendPolicy{AutomationDailyLimitCents: &zero}); err != nil {
		t.Fatal(err)
	}
	newTask("tsk_manual", "")
	scheduled := newTask("tsk_scheduled", "sch_nightly")
	wakeQueue(o)
	waitTaskStatus(t, st, "tsk_manual", model.TaskReview)
	got, err := st.GetTask(ctx, scheduled.ID)
	if err != nil || got.QueueHold == nil || got.QueueHold.Reason != model.QueueHoldAutomationBudgetReached ||
		got.QueueHold.ResetsAt == nil {
		t.Fatalf("scheduled task = %+v, %v", got, err)
	}

	// A spent platform budget holds everything: a start and a reply are
	// refused with its reason.
	if err := o.SetSpendPolicy(ctx, 2, model.SpendPolicy{DailyLimitCents: &zero}); err != nil {
		t.Fatal(err)
	}
	another := newTask("tsk_another", "")
	_, err = o.StartTask(ctx, another.ID)
	var refused *ProjectCostError
	if !errors.As(err, &refused) || refused.Hold.Reason != model.QueueHoldPlatformBudgetReached {
		t.Fatalf("start = %v, want platform budget refusal", err)
	}
	_, err = o.SendMessage(ctx, "tsk_manual", "follow up", nil, nil)
	if !errors.As(err, &refused) || refused.Hold.Reason != model.QueueHoldPlatformBudgetReached {
		t.Fatalf("reply = %v, want platform budget refusal", err)
	}

	// Lifting the limits lets the held work start.
	if err := o.SetSpendPolicy(ctx, 3, model.SpendPolicy{}); err != nil {
		t.Fatal(err)
	}
	wakeQueue(o)
	waitTaskStatus(t, st, scheduled.ID, model.TaskReview)
	if err := o.SetSpendPolicy(ctx, 3, model.SpendPolicy{}); !errors.Is(err, ErrSpendPolicyChanged) {
		t.Fatalf("stale write = %v", err)
	}
}

func TestSpendBudgetAlertsOncePerLevel(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) { c.UI.Notifications = true })
	ctx := context.Background()
	project := createTestProject(t, o, "Alerted", t.TempDir())
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_spender", ProjectID: project.ID, Title: "Spender", Prompt: "do it", RepoPath: project.Path,
		AgentKind: "claude", Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(ctx, "tsk_spender"); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, st, "tsk_spender", model.TaskReview)
	run, err := st.LatestRun(ctx, "tsk_spender")
	if err != nil || run == nil {
		t.Fatalf("LatestRun = %+v, %v", run, err)
	}
	daily, pct := int64(1000), 80
	if err := o.SetSpendPolicy(ctx, 1, model.SpendPolicy{DailyLimitCents: &daily, AlertPercent: &pct}); err != nil {
		t.Fatal(err)
	}
	levels := func() []string {
		events, err := st.ListEvents(ctx, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, ev := range events {
			if ev.Type == eventSpendAlert && ev.Payload["scope"] == spendScopePlatform {
				out = append(out, ev.Payload["level"].(string))
			}
		}
		return out
	}
	for _, cost := range []float64{5, 8.5, 9, 10, 12} {
		if err := st.SetRunUsage(ctx, run.ID, model.Usage{CostUSD: cost}); err != nil {
			t.Fatal(err)
		}
		o.checkSpendBudgets(ctx, time.Now())
	}
	// SetSpendPolicy kicks the loop, which may be the one that sends an alert.
	waitSpendAlertLoop(t, o)
	if got := strings.Join(levels(), ","); got != "warning,reached" && got != "reached,warning" {
		t.Fatalf("platform alerts = %q, want one warning and one reached", got)
	}
	// Raising the limit lets its alerts go out again.
	daily = 2000
	if err := o.SetSpendPolicy(ctx, 2, model.SpendPolicy{DailyLimitCents: &daily, AlertPercent: &pct}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunUsage(ctx, run.ID, model.Usage{CostUSD: 17}); err != nil {
		t.Fatal(err)
	}
	o.checkSpendBudgets(ctx, time.Now())
	waitSpendAlertLoop(t, o)
	if got := levels(); len(got) != 3 || got[2] != spendLevelWarning {
		t.Fatalf("alerts after raising the limit = %v, want one more warning", got)
	}
}

func TestSpendAlertPayloads(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	resets := time.Date(2026, time.December, 9, 0, 0, 0, 0, time.UTC)
	a := spendAlert{
		Scope: spendScopeAutomation, Period: spendPeriodDay, Level: spendLevelWarning,
		SpentUSD: 8.4, LimitUSD: 10, ResetsAt: &resets, period: "2026-12-08",
	}
	if got := a.key(); got != "automation:day:2026-12-08:1000:warning" {
		t.Fatalf("key = %q", got)
	}
	raw, err := json.Marshal(o.spendAlertPayload(config.WebhookFormatGeneric, a, &model.Task{Title: a.heading()}))
	if err != nil {
		t.Fatal(err)
	}
	var generic struct {
		Event string       `json:"event"`
		Spend genericSpend `json:"spend"`
		Task  *struct{}    `json:"task"`
		URL   string       `json:"url"`
	}
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if generic.Event != config.WebhookEventSpendAlert || generic.Spend.Percent != 84 ||
		generic.Spend.Scope != spendScopeAutomation || generic.Task != nil || !strings.HasSuffix(generic.URL, "/platform") ||
		!strings.Contains(generic.Spend.Message, "84% used: $8.40 of $10.00") {
		t.Fatalf("generic payload = %s", raw)
	}
	task := &model.Task{ID: "tsk_x", Title: "Fix CI"}
	a = spendAlert{Scope: spendScopeTask, Period: spendPeriodTask, Level: spendLevelReached,
		SpentUSD: 5.1, LimitUSD: 5, Task: task, period: "tsk_x:0"}
	slack, ok := o.spendAlertPayload(config.WebhookFormatSlack, a, task).(map[string]any)
	if !ok || !strings.Contains(slack["text"].(string), "Fix CI: task spend limit") ||
		!strings.Contains(slack["text"].(string), "/tasks/tsk_x") {
		t.Fatalf("slack payload = %+v", slack)
	}
}

// The end of a turn that read the agent as working just before the pause does
// not put the paused task back to running.
func TestLateSettleKeepsASpendPause(t *testing.T) {
	o, fake, _, run := pausedAtLimit(t)
	o.mu.Lock()
	turn := o.active[run.TaskID].turnID
	o.mu.Unlock()
	fake.setStatus("working")
	o.finishTurn(run.TaskID, turn, nil)
	if got := taskNow(t, o, run.TaskID).Status; got != model.TaskNeedsInput {
		t.Fatalf("a paused task became %s", got)
	}
}
