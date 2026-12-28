package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// costingWorld is a choiceWorld whose every step costs a dollar.
func costingWorld(t *testing.T) *choiceWorld {
	t.Helper()
	w := newChoiceWorld(t)
	run := w.o.turns.run
	w.o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
		reply, _, err := run(ctx, h, emit)
		return reply, &model.Usage{CostUSD: 1}, err
	}
	return w
}

func (w *choiceWorld) bill(t *testing.T, account, billing string) {
	t.Helper()
	if _, err := w.o.SetAgentBilling(t.Context(), AgentBillingInput{Kind: "claude", Account: account, Billing: billing}); err != nil {
		t.Fatal(err)
	}
}

func (w *choiceWorld) limit(t *testing.T, p model.SpendPolicy) {
	t.Helper()
	_, revision, err := w.st.SpendPolicy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.SetSpendPolicy(t.Context(), revision, p); err != nil {
		t.Fatal(err)
	}
}

func (w *choiceWorld) spent(t *testing.T, want, automated float64) {
	t.Helper()
	waitTurnSlots(t, w.o)
	s, err := w.o.SpendStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if s.SpentTodayUSD != want || s.SpentMonthUSD != want || s.ChatSpentTodayUSD != want || s.ChatSpentMonthUSD != want ||
		s.AutomationSpentTodayUSD != automated || s.SubscriptionTodayUSD != 0 {
		t.Fatalf("spent %+v; want %v, automated %v", s, want, automated)
	}
}

func wholeDollars(n int64) *int64 { n *= 100; return &n }

func TestChatSpendCountsAndABudgetRefuses(t *testing.T) {
	w := costingWorld(t)
	ctx := t.Context()
	w.bill(t, "default", model.BillingAPIKey)
	w.bill(t, w.work.ID, model.BillingSubscription)
	id := testThread(t, w.o)
	s := addSchedule(t, w.o, chatOwner, id, weeklyInput())
	fire := func() *model.AgentSchedule {
		t.Helper()
		dueAt(t, w.o, chatOwner, s, time.Now().Add(-time.Second))
		w.o.runDueAgentSchedules(ctx)
		return ranSchedule(t, w.o, chatOwner, s)
	}

	// A message, a report, a run by hand and a due run all count; only the
	// due run is automation.
	w.expect(t, id, "question", "Default//")
	w.spent(t, 1, 0)
	r, _, err := w.o.CreateReport(ctx, chatOwner, id, "r1")
	if err != nil {
		t.Fatal(err)
	}
	settledReport(t, w.o, id, r.ID)
	w.spent(t, 2, 0)
	if _, err := w.o.RunAgentSchedule(ctx, chatOwner, id, s.ID); err != nil {
		t.Fatal(err)
	}
	ranSchedule(t, w.o, chatOwner, s)
	w.spent(t, 3, 0)
	fire()
	w.spent(t, 4, 1)

	// Deleting a chat does not give its money back.
	gone := testThread(t, w.o)
	w.expect(t, gone, "question", "Default//")
	waitTurnSlots(t, w.o)
	if err := w.o.DeleteThread(ctx, chatOwner, gone, false); err != nil {
		t.Fatal(err)
	}
	w.spent(t, 5, 1)

	// The automation limit skips a due run and nothing else.
	w.limit(t, model.SpendPolicy{AutomationDailyLimitCents: wholeDollars(1)})
	if got := fire(); got.LastRun.Failure != model.AgentSkipAutomationBudget || got.Failures != 0 || !got.Enabled {
		t.Fatalf("over the automation limit: %+v, %d failures", got.LastRun, got.Failures)
	}
	w.expect(t, id, "still answers", "Default//")
	w.spent(t, 6, 1)

	// The limit for all projects refuses everything, before the model is
	// asked, and says until when. The message stays.
	w.limit(t, model.SpendPolicy{DailyLimitCents: wholeDollars(6)})
	asked := len(w.ran)
	m, err := w.ask(t, id, "over the limit")
	if err != nil || m.State != model.TurnFailed || m.Failure != model.QueueHoldPlatformBudgetReached ||
		m.Content != "over the limit" || m.Run == nil || m.Run.ResetsAt == nil || !m.Run.ResetsAt.After(time.Now()) {
		t.Fatalf("over the limit: %+v on %+v, %v", m, m.Run, err)
	}
	waitTurnSlots(t, w.o)
	if _, err := w.o.StartReportJob(ctx, chatOwner, id, r.ID, ReportJobInput{Kind: model.ReportJobGenerate, Base: 1}); err != nil {
		t.Fatal(err)
	}
	if got := settledReport(t, w.o, id, r.ID); got.Job == nil || got.Job.Failure != model.QueueHoldPlatformBudgetReached {
		t.Fatalf("report over the limit: %+v", got.Job)
	}
	for i := range model.AgentScheduleMaxFailures + 1 {
		if got := fire(); got.LastRun.Failure != model.AgentSkipBudget || got.Failures != 0 || !got.Enabled {
			t.Fatalf("skip %d: %+v, %d failures", i, got.LastRun, got.Failures)
		}
	}
	var refused *ProjectCostError
	if _, err := w.o.RunAgentSchedule(ctx, chatOwner, id, s.ID); !errors.As(err, &refused) || !errors.Is(err, ErrConflict) {
		t.Fatalf("a run by hand: %v", err)
	}
	if len(w.ran) != asked {
		t.Fatal("a refused chat asked the model")
	}
	w.spent(t, 6, 1)

	// The list says which accounts are refused; a subscription is not one,
	// and costs nothing.
	choices, err := w.o.ChatChoices(ctx, chatOwner, "", id)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range choices.Accounts {
		if a.BudgetReached != (a.Account == "default") {
			t.Errorf("%s: budget reached %v", a.Label, a.BudgetReached)
		}
	}
	w.choose(t, id, claudeChoice(w.work.ID, "", ""))
	w.expect(t, id, "over the limit", "Work//")
	w.spent(t, 6, 1)

	// A higher limit lets the default account answer again.
	w.choose(t, id, model.ChatChoice{})
	w.limit(t, model.SpendPolicy{DailyLimitCents: wholeDollars(7)})
	w.expect(t, id, "again", "Default//")
	w.spent(t, 7, 1)
}

// A reply that is stopped or fails cost what it cost.
func TestUnfinishedChatStillCounts(t *testing.T) {
	w := newChoiceWorld(t)
	id := testThread(t, w.o)
	w.o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) {
		return "", &model.Usage{CostUSD: 1}, errors.New("broken")
	}
	if m, err := w.ask(t, id, "fails"); err != nil || m.State != model.TurnFailed {
		t.Fatalf("%+v, %v", m, err)
	}
	w.spent(t, 1, 0)
	started := make(chan struct{})
	w.o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
		close(started)
		<-ctx.Done()
		return "", &model.Usage{CostUSD: 1}, ctx.Err()
	}
	m, err := w.o.StartThreadTurn(t.Context(), chatOwner, id, "stop", "stops", 0)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := w.o.StopThreadTurn(t.Context(), chatOwner, id, m.Seq); err != nil {
		t.Fatal(err)
	}
	w.spent(t, 2, 0)
}

// An alert that a chat caused says what was spent, never what was said.
func TestChatSpendAlertIsNotPrivate(t *testing.T) {
	w := costingWorld(t)
	ctx := t.Context()
	w.limit(t, model.SpendPolicy{DailyLimitCents: wholeDollars(1)})
	v, err := w.o.CreateThread(ctx, chatOwner, "Redundancy plan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ask(t, v.ID, "who has to leave?"); err != nil {
		t.Fatal(err)
	}
	waitTurnSlots(t, w.o)
	w.o.checkSpendBudgets(ctx, time.Now())
	// The loop, kicked by the turn, may be the one that sends it.
	var alert *model.TimelineEvent
	for until := time.Now().Add(testWaitBound(t)); alert == nil && time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		events, err := w.st.ListEvents(ctx, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		for i := range events {
			if events[i].Type == eventSpendAlert {
				alert = &events[i]
			}
		}
	}
	if alert == nil {
		t.Fatal("no alert")
	}
	resets := time.Now()
	sent, err := json.Marshal([]any{alert, w.o.spendAlertPayload("", spendAlert{
		Scope: spendScopePlatform, Period: spendPeriodDay, Level: spendLevelReached, SpentUSD: 1, LimitUSD: 1, ResetsAt: &resets,
	}, &model.Task{})})
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{v.ID, "Redundancy", "leave", "answer 1"} {
		if strings.Contains(string(sent), private) {
			t.Errorf("the alert has %q: %s", private, sent)
		}
	}
	rows, err := w.st.ChatSpendBetween(ctx, false, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || rows != 1 {
		t.Fatalf("%v, %v", rows, err)
	}
}

func TestChatBudgetSkipText(t *testing.T) {
	for _, reason := range []string{model.AgentSkipBudget, model.AgentSkipAutomationBudget} {
		title, line := scheduledTurnText(store.EndedScheduledTurn{State: model.TurnFailed, Failure: reason})
		if title != "A scheduled Agent run was skipped" || !strings.Contains(line, "spend limit") {
			t.Errorf("%s: %q, %q", reason, title, line)
		}
	}
}
