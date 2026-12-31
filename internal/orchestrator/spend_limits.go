package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Spend limits bound what agents billed by the token can spend.
//
//   - Budgets hold new work. A project's monthly limit (project_cost.go) and
//     the platform's daily and monthly limits over all projects, plus its
//     daily limit for automations, are checked where the project limit is:
//     a task in reach of a spent budget waits in the queue with a hold, and a
//     manual start or a reply is refused with the hold's reason. Work already
//     running carries on. Agent chat counts towards the platform's budgets
//     and is refused by them too (chat_spend.go).
//   - The task limit bounds work that is running. A task that has spent its
//     limit since a person last replied to it, started it again or handed
//     work back is paused: Delta Agent presses the agent's interrupt key and
//     holds the task in needs_input, and a settled turn stays there
//     (settledStatusLocked). A person's reply gives it one more limit;
//     messages from agents and from Delta Agent are refused. An agent that keeps
//     spending is interrupted again every timings.spendInterruptEvery, and
//     stopped after spendMaxInterrupts interrupts.
//   - Alerts warn before a limit is hit. Each limit raises one warning when
//     spend reaches the policy's alert_percent of it, and one alert when it is
//     reached, per period (UTC day or month, or the task's spend since its last
//     reply): a timeline row, a desktop notification and a spend_alert
//     webhook. Budgets are looked at every spendAlertTick; a task's limit
//     whenever its usage is recorded.
//
// The worst case is bounded once a task limit is set: a budget is overrun by
// at most what the tasks already running when it was reached spend, and each
// of them pauses at its task limit.

const (
	// spendAlertTick is how often the budgets are compared with spend.
	spendAlertTick = 30 * time.Second
	// spendAlertKeep is how long a sent alert and what a chat spent are
	// remembered: longer than the longest budget period, a month.
	spendAlertKeep = 60 * 24 * time.Hour
	// spendMaxInterrupts is how many interrupts a paused agent that keeps
	// spending gets before Delta Agent stops its task.
	spendMaxInterrupts = 3
	// maxCents keeps a limit exactly representable by browser clients.
	maxCents = 9_007_199_254_740_991
	// spendEpsilon absorbs float noise in the sums of recorded costs.
	spendEpsilon = 1e-9
)

// Timeline event types written by the spend limits.
const (
	eventSpendAlert       = "spend.alert"
	eventSpendTaskPaused  = "spend.task_paused"
	eventSpendTaskResumed = "spend.task_resumed"
	eventSpendTaskStopped = "spend.task_stopped"
)

// Alert scopes, periods and levels, as the spend_alert webhook names them.
const (
	spendScopePlatform   = "platform"
	spendScopeAutomation = "automation"
	spendScopeProject    = "project"
	spendScopeTask       = "task"

	spendPeriodDay   = "day"
	spendPeriodMonth = "month"
	spendPeriodTask  = "since_reply"

	spendLevelWarning = "warning"
	spendLevelReached = "reached"
	spendLevelStopped = "stopped"
)

// ErrSpendPolicyChanged reports a policy edit based on an older revision.
var ErrSpendPolicyChanged = errors.New("Spend limits changed. Review the latest values before saving.")

// runSpend is a live run's task-limit state. It lives on activeRun and is
// guarded by o.mu.
type runSpend struct {
	// paused is set once the task reached its limit, until a person replies.
	paused bool
	// interrupts counts the interrupt keys sent since the pause.
	interrupts int
	// interruptedAt is when the last interrupt was sent.
	interruptedAt time.Time
	// spent is the spend since the last reply when the agent was last
	// interrupted: a later reading above it means it is still spending.
	spent float64
	// acting claims the interrupt or stop in flight, one at a time.
	acting bool
}

// SpendStatus returns the platform spend policy with today's and this
// month's spend.
func (o *Orchestrator) SpendStatus(ctx context.Context) (model.SpendStatus, error) {
	return o.platformSpend(ctx, time.Now(), true)
}

// SetSpendPolicy replaces the platform spend policy when revision is still
// the stored one.
func (o *Orchestrator) SetSpendPolicy(ctx context.Context, revision int64, policy model.SpendPolicy) error {
	if revision < 1 {
		return fmt.Errorf("%w: a spend policy revision is required", ErrInvalid)
	}
	if err := validSpendPolicy(policy); err != nil {
		return err
	}
	o.mu.Lock()
	err := o.st.SetSpendPolicy(ctx, revision, policy)
	if err == nil {
		o.bumpQueueEpochLocked()
	}
	o.mu.Unlock()
	if errors.Is(err, store.ErrSpendPolicyChanged) {
		return ErrSpendPolicyChanged
	}
	if err != nil {
		return err
	}
	o.timeline(ctx, "", "", "spend.policy_changed", spendPolicyPayload(policy))
	o.kickQueue()
	o.kickSpendAlerts()
	return nil
}

// validSpendPolicy refuses limits that cannot be set.
func validSpendPolicy(policy model.SpendPolicy) error {
	for _, limit := range []struct {
		name  string
		cents *int64
	}{
		{"daily limit", policy.DailyLimitCents},
		{"monthly limit", policy.MonthlyLimitCents},
		{"automation daily limit", policy.AutomationDailyLimitCents},
	} {
		if err := validLimit(limit.name, limit.cents); err != nil {
			return err
		}
	}
	if err := validTaskLimit(policy.TaskLimitCents); err != nil {
		return err
	}
	if p := policy.AlertPercent; p != nil && (*p < 1 || *p > 99) {
		return fmt.Errorf("%w: the early warning must be between 1 and 99 percent", ErrInvalid)
	}
	return nil
}

func validLimit(name string, cents *int64) error {
	if cents != nil && (*cents < 0 || *cents > maxCents) {
		return fmt.Errorf("%w: %s must be a non-negative number of cents", ErrInvalid, name)
	}
	return nil
}

// validTaskLimit refuses a task limit of zero: it would pause every task at
// its first recorded cost.
func validTaskLimit(cents *int64) error {
	if cents != nil && (*cents < 1 || *cents > maxCents) {
		return fmt.Errorf("%w: a task limit must be at least one cent", ErrInvalid)
	}
	return nil
}

func spendPolicyPayload(p model.SpendPolicy) map[string]any {
	out := map[string]any{}
	add := func(key string, cents *int64) {
		if cents != nil {
			out[key] = *cents
		}
	}
	add("daily_limit_cents", p.DailyLimitCents)
	add("monthly_limit_cents", p.MonthlyLimitCents)
	add("automation_daily_limit_cents", p.AutomationDailyLimitCents)
	add("task_limit_cents", p.TaskLimitCents)
	if p.AlertPercent != nil {
		out["alert_percent"] = *p.AlertPercent
	}
	return out
}

// spendPeriods are the UTC day and month now falls in.
func spendPeriods(now time.Time) (dayStart, dayEnd, monthStart, monthEnd time.Time) {
	year, month, day := now.UTC().Date()
	dayStart = time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	monthStart = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	return dayStart, dayStart.AddDate(0, 0, 1), monthStart, monthStart.AddDate(0, 1, 0)
}

// platformSpend reads the platform policy and the spend it is measured
// against. With all false only the sums a set limit needs are read.
func (o *Orchestrator) platformSpend(ctx context.Context, now time.Time, all bool) (model.SpendStatus, error) {
	policy, revision, err := o.st.SpendPolicy(ctx)
	if err != nil {
		return model.SpendStatus{}, err
	}
	dayStart, dayEnd, monthStart, monthEnd := spendPeriods(now)
	status := model.SpendStatus{SpendPolicy: policy, Revision: revision, DayResetsAt: dayEnd, MonthResetsAt: monthEnd}
	var automationSubscription float64
	for _, sum := range []struct {
		need     bool
		scope    store.SpendScope
		from, to time.Time
		into     *float64
		sub      *float64
	}{
		{all || policy.DailyLimitCents != nil, store.SpendScope{}, dayStart, dayEnd, &status.SpentTodayUSD, &status.SubscriptionTodayUSD},
		{all || policy.MonthlyLimitCents != nil, store.SpendScope{}, monthStart, monthEnd, &status.SpentMonthUSD, &status.SubscriptionMonthUSD},
		{all || policy.AutomationDailyLimitCents != nil, store.SpendScope{Automation: true}, dayStart, dayEnd, &status.AutomationSpentTodayUSD, &automationSubscription},
	} {
		if !sum.need {
			continue
		}
		if *sum.into, *sum.sub, err = o.st.SpendBetween(ctx, sum.scope, sum.from, sum.to); err != nil {
			return status, err
		}
	}
	if !all {
		return status, nil
	}
	if status.ChatSpentTodayUSD, err = o.st.ChatSpendBetween(ctx, false, dayStart, dayEnd); err != nil {
		return status, err
	}
	status.ChatSpentMonthUSD, err = o.st.ChatSpendBetween(ctx, false, monthStart, monthEnd)
	return status, err
}

// reachedLimit reports whether spent has reached a limit in cents.
func reachedLimit(spent float64, cents *int64) bool {
	return cents != nil && spent+spendEpsilon >= float64(*cents)/100
}

// platformCostHold is the hold a platform budget puts on task, or nil.
// automated is asked only once the automation budget is spent: it walks the
// task's origin.
func platformCostHold(status model.SpendStatus, task model.Task, automated func() bool, now time.Time) *model.QueueHold {
	kind, account := usageAccount(task)
	hold := model.QueueHold{Kind: kind, Account: account, Since: now.UTC()}
	switch {
	case reachedLimit(status.SpentMonthUSD, status.MonthlyLimitCents):
		hold.Reason = model.QueueHoldPlatformBudgetReached
		hold.Message = "All projects together have reached the monthly spend limit"
		hold.ResetsAt = &status.MonthResetsAt
	case reachedLimit(status.SpentTodayUSD, status.DailyLimitCents):
		hold.Reason = model.QueueHoldPlatformBudgetReached
		hold.Message = "All projects together have reached the daily spend limit"
		hold.ResetsAt = &status.DayResetsAt
	case reachedLimit(status.AutomationSpentTodayUSD, status.AutomationDailyLimitCents) && automated():
		hold.Reason = model.QueueHoldAutomationBudgetReached
		hold.Message = "Schedules and triggers have reached their daily spend limit"
		hold.ResetsAt = &status.DayResetsAt
	default:
		return nil
	}
	return &hold
}

// costAdmission is what a task's start or next turn is checked against: its
// project's policy and the platform's.
type costAdmission struct {
	project  model.ProjectCostStatus
	platform model.SpendStatus
}

func (o *Orchestrator) costAdmission(ctx context.Context, projectID string, now time.Time) (costAdmission, error) {
	project, err := o.projectAdmission(ctx, projectID, now)
	if err != nil {
		return costAdmission{}, err
	}
	platform, err := o.platformSpend(ctx, now, false)
	return costAdmission{project: project, platform: platform}, err
}

// costHold is the first hold a project or platform limit puts on task.
// billing is the mode the work is billed under: no budget holds
// subscription work, which none counts (billing.go).
func (o *Orchestrator) costHold(ctx context.Context, a costAdmission, task model.Task, billing string, now time.Time) *model.QueueHold {
	if hold := projectCostHold(a.project, task, billing, now); hold != nil {
		return hold
	}
	if !model.BillingCounted(billing) {
		return nil
	}
	return platformCostHold(a.platform, task, func() bool {
		return o.automationOriginOf(ctx, task) != nil
	}, now)
}

// taskLimit is the task limit that applies to a task of projectID, in USD:
// the lower of the project's and the platform's, with the platform's
// early-warning threshold. ok is false when neither sets a limit.
func (o *Orchestrator) taskLimit(ctx context.Context, projectID string) (limit float64, alertPercent *int, ok bool, err error) {
	policy, _, err := o.st.SpendPolicy(ctx)
	if err != nil {
		return 0, nil, false, err
	}
	cents := policy.TaskLimitCents
	if projectID != "" {
		project, _, err := o.st.ProjectCostPolicy(ctx, projectID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0, nil, false, err
		}
		if p := project.TaskLimitCents; p != nil && (cents == nil || *p < *cents) {
			cents = p
		}
	}
	if cents == nil {
		return 0, nil, false, nil
	}
	return float64(*cents) / 100, policy.AlertPercent, true, nil
}

// taskSpendView is a task's spend against its limit for the task view; nil
// when no task limit applies.
func (o *Orchestrator) taskSpendView(ctx context.Context, task model.Task) *model.TaskSpend {
	limit, _, ok, err := o.taskLimit(ctx, task.ProjectID)
	if err != nil || !ok {
		return nil
	}
	total, base, err := o.st.TaskSpend(ctx, task.ID)
	if err != nil {
		return nil
	}
	view := &model.TaskSpend{SinceReplyUSD: math.Max(total-base, 0), LimitUSD: &limit}
	var billing string
	o.mu.Lock()
	if ar, ok := o.active[task.ID]; ok {
		view.Paused = ar.spend.paused
		billing = ar.run.Billing
	}
	o.mu.Unlock()
	if billing == "" {
		billing, _ = o.taskBilling(ctx, task)
	}
	view.Subscription = !model.BillingCounted(billing)
	return view
}

// enforceTaskSpend compares a live run's task with its task limit after its
// usage was recorded: it warns at the alert threshold and pauses the task at
// the limit.
func (o *Orchestrator) enforceTaskSpend(ctx context.Context, taskID, runID string) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return
	}
	task := ar.task
	o.mu.Unlock()

	limit, pct, ok, err := o.taskLimit(ctx, task.ProjectID)
	if err != nil {
		o.log.Debug("task limit", "task", taskID, "err", err)
		return
	}
	if !ok {
		return
	}
	total, base, err := o.st.TaskSpend(ctx, taskID)
	if err != nil {
		o.log.Debug("task spend", "task", taskID, "err", err)
		return
	}
	spent := math.Max(total-base, 0)
	a := spendAlert{
		Scope: spendScopeTask, Period: spendPeriodTask, SpentUSD: spent, LimitUSD: limit,
		Task: &task, RunID: runID, period: fmt.Sprintf("%s:%d", taskID, int64(math.Round(base*1e6))),
	}
	if spent+spendEpsilon < limit {
		if pct != nil && spent+spendEpsilon >= limit*float64(*pct)/100 {
			a.Level = spendLevelWarning
			o.sendSpendAlert(ctx, a)
		}
		return
	}
	o.pauseForSpend(ctx, a)
}

// pauseForSpend pauses a live task that reached its task limit: the first
// time it records why, holds the task in needs_input and interrupts the
// agent; later readings that show it still spending interrupt it again,
// timings.spendInterruptEvery apart, and after spendMaxInterrupts stop the
// task.
// The actions run on their own goroutine, so the tailer never waits on herdr.
func (o *Orchestrator) pauseForSpend(ctx context.Context, a spendAlert) {
	taskID := a.Task.ID
	now := time.Now()
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != a.RunID || ar.spend.acting {
		o.mu.Unlock()
		return
	}
	s := &ar.spend
	first := !s.paused
	if !first && (a.SpentUSD <= s.spent+spendEpsilon || now.Sub(s.interruptedAt) < o.timing.spendInterruptEvery) {
		o.mu.Unlock()
		return
	}
	stop := !first && s.interrupts >= spendMaxInterrupts
	s.paused, s.spent, s.interruptedAt, s.acting = true, a.SpentUSD, now, true
	if !stop {
		s.interrupts++
	}
	target, kind, status := ar.run.AgentName, ar.run.AgentKind, ar.task.Status
	if target == "" {
		target = ar.run.PaneID
	}
	o.mu.Unlock()

	if !o.hooks.begin() {
		o.endSpendAction(taskID, a.RunID)
		return
	}
	go func() {
		defer o.hooks.done()
		defer o.endSpendAction(taskID, a.RunID)
		ctx := context.WithoutCancel(ctx)
		if stop {
			o.stopForSpend(ctx, a)
			return
		}
		if first {
			o.notePause(ctx, a)
		}
		// A person's reply that landed meanwhile ended the pause: the task
		// and the agent's new turn are theirs.
		if status != model.TaskNeedsInput {
			if err := o.transitionIf(taskID, model.TaskNeedsInput, model.RunNeedsInput, spendPauseReason(a),
				func(ar *activeRun) bool { return ar.spend.paused }); err != nil {
				o.log.Debug("spend limit: hold in needs_input", "task", taskID, "err", err)
			}
		}
		o.interruptAgent(ctx, taskID, a.RunID, target, kind)
	}()
}

// spendPaused reports whether runID is paused at its task limit.
func (o *Orchestrator) spendPaused(taskID, runID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.run.ID == runID && ar.spend.paused
}

func (o *Orchestrator) endSpendAction(taskID, runID string) {
	o.mu.Lock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID {
		ar.spend.acting = false
	}
	o.mu.Unlock()
}

// spendPauseReason is the one line a paused task's notifications carry.
func spendPauseReason(a spendAlert) string {
	return fmt.Sprintf("Paused at its %s task limit: %s spent since the last reply.",
		formatUSD(a.LimitUSD), formatUSD(a.SpentUSD))
}

var (
	msgSpendPaused = i18n.Define("server.status.spendPaused",
		"Delta Agent paused this task: it spent {spent} since the last reply, which reaches its {limit} task limit. "+
			"Reply to let it continue for one more limit, or stop it.",
		"Status line in a task's conversation. {spent} and {limit} are amounts in US dollars ($12.50).")
	msgSpendStopped = i18n.Define("server.status.spendStopped",
		"Delta Agent stopped this task: its agent kept spending after {interrupts, plural, one {# interrupt} other {# interrupts}} "+
			"at its {limit} task limit ({spent} since the last reply). Retry it to continue.",
		"Status line in a task's conversation. {spent} and {limit} are amounts in US dollars ($12.50).")
)

// notePause records a pause once per reply window: the alert claim makes a
// restart that finds the task over its limit again quiet.
func (o *Orchestrator) notePause(ctx context.Context, a spendAlert) {
	a.Level = spendLevelReached
	if !o.sendSpendAlert(ctx, a) {
		return
	}
	o.timeline(ctx, a.Task.ID, a.RunID, eventSpendTaskPaused, map[string]any{
		"spent_usd": a.SpentUSD, "limit_usd": a.LimitUSD,
	})
	o.appendRunStatus(ctx, a.Task.ID, a.RunID, msgSpendPaused, i18n.Args{
		"spent": formatUSD(a.SpentUSD), "limit": formatUSD(a.LimitUSD),
	})
}

// interruptAgent presses the agent's interrupt key while it is working and
// its run is still paused. An agent that is idle or in a dialog spends
// nothing, and Esc would close or answer its dialog.
func (o *Orchestrator) interruptAgent(ctx context.Context, taskID, runID, target, kind string) {
	c := o.client()
	if c == nil || target == "" {
		return
	}
	if status, err := o.agentStatus(ctx, target); err != nil || status != "working" {
		return
	}
	if !o.spendPaused(taskID, runID) {
		return
	}
	keyCtx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
	defer cancel()
	if err := c.AgentSendKeys(keyCtx, target, interruptKeys(kind)); err != nil {
		o.log.Warn("spend limit: interrupt agent", "task", taskID, "err", err)
	}
}

// interruptKeys interrupt a turn: Claude Code and Codex stop on Esc;
// OpenCode asks for Esc twice.
func interruptKeys(kind string) []string {
	if kind == transcript.AgentOpenCode {
		return []string{"esc", "esc"}
	}
	return []string{"esc"}
}

// stopForSpend stops a task whose agent kept spending through its interrupts.
func (o *Orchestrator) stopForSpend(ctx context.Context, a spendAlert) {
	taskID := a.Task.ID
	o.log.Warn("spend limit: agent kept spending after interrupts; stopping its task",
		"task", taskID, "spent_usd", a.SpentUSD, "limit_usd", a.LimitUSD)
	o.timeline(ctx, taskID, a.RunID, eventSpendTaskStopped, map[string]any{
		"spent_usd": a.SpentUSD, "limit_usd": a.LimitUSD, "interrupts": spendMaxInterrupts,
	})
	o.appendRunStatus(ctx, taskID, a.RunID, msgSpendStopped, i18n.Args{
		"interrupts": spendMaxInterrupts, "limit": formatUSD(a.LimitUSD), "spent": formatUSD(a.SpentUSD),
	})
	a.Level = spendLevelStopped
	o.sendSpendAlert(ctx, a)
	if _, err := o.StopTask(ctx, taskID); err != nil {
		o.log.Warn("spend limit: stop task", "task", taskID, "err", err)
	}
}

// resumeSpendLocked starts a new reply window for ar's task: its spend base
// moves up to what it has spent, and a pause ends. A person's reply calls it
// under o.mu, before the turn starts, so the new turn's first reading cannot
// find the old window over its limit. It reports whether a pause ended.
func (o *Orchestrator) resumeSpendLocked(ctx context.Context, ar *activeRun) bool {
	if err := o.st.ResetTaskSpend(ctx, ar.task.ID); err != nil {
		o.log.Warn("spend limit: reset task spend", "task", ar.task.ID, "err", err)
	}
	paused := ar.spend.paused
	ar.spend = runSpend{}
	return paused
}

// resetTaskSpend starts a new reply window for a task without a live run:
// a person retrying it.
func (o *Orchestrator) resetTaskSpend(ctx context.Context, taskID string) {
	if err := o.st.ResetTaskSpend(ctx, taskID); err != nil && !errors.Is(err, store.ErrNotFound) {
		o.log.Warn("spend limit: reset task spend", "task", taskID, "err", err)
	}
}

// errSpendPaused refuses a message that is not a person's reply to a task
// paused at its task limit.
var errSpendPaused = conflict("the task is paused at its spend limit; a person's reply lets it continue")

// spendAlert is one alert about a limit.
type spendAlert struct {
	Scope, Period, Level string
	SpentUSD, LimitUSD   float64
	ResetsAt             *time.Time
	ProjectID            string
	ProjectName          string
	// Task and RunID are set for the task scope.
	Task  *model.Task
	RunID string
	// period names the window in the alert's key: a date, a month, or the
	// task and its spend base.
	period string
}

// key names the alert once per scope, window, limit and level, so raising a
// limit lets its alerts go out again.
func (a spendAlert) key() string {
	scope := a.Scope
	if a.ProjectID != "" && a.Scope == spendScopeProject {
		scope += ":" + a.ProjectID
	}
	return fmt.Sprintf("%s:%s:%s:%d:%s", scope, a.Period, a.period, int64(math.Round(a.LimitUSD*100)), a.Level)
}

func (a spendAlert) percent() int {
	if a.LimitUSD <= 0 {
		return 100
	}
	return int(math.Floor(a.SpentUSD / a.LimitUSD * 100))
}

// heading is the alert's title: what reached what.
func (a spendAlert) heading() string {
	switch a.Scope {
	case spendScopePlatform:
		return fmt.Sprintf("All projects: %s spend limit", periodWord(a.Period))
	case spendScopeAutomation:
		return "Automations: daily spend limit"
	case spendScopeProject:
		return fmt.Sprintf("%s: monthly spend limit", a.ProjectName)
	}
	title := ""
	if a.Task != nil {
		title = a.Task.Title
		if title == "" {
			title = a.Task.ID
		}
	}
	return title + ": task spend limit"
}

func periodWord(period string) string {
	if period == spendPeriodMonth {
		return "monthly"
	}
	return "daily"
}

// summary is the alert's one-line body.
func (a spendAlert) summary() string {
	spent := fmt.Sprintf("%s of %s", formatUSD(a.SpentUSD), formatUSD(a.LimitUSD))
	switch a.Level {
	case spendLevelStopped:
		return fmt.Sprintf("Stopped: the agent kept spending after %d interrupts (%s since the last reply).",
			spendMaxInterrupts, spent)
	case spendLevelReached:
		if a.Scope == spendScopeTask {
			return fmt.Sprintf("Paused at %s since the last reply. Reply to let it continue.", spent)
		}
		return fmt.Sprintf("Reached: %s. %s waits until %s.", spent, a.heldWork(), a.resetsText())
	}
	if a.Scope == spendScopeTask {
		return fmt.Sprintf("%d%% used: %s since the last reply. It pauses at the limit.", a.percent(), spent)
	}
	return fmt.Sprintf("%d%% used: %s. %s waits once the limit is reached.", a.percent(), spent, a.heldWork())
}

// heldWork names what a reached budget holds: the automation budget holds
// only the tasks schedules and triggers start, a project budget only that
// project's.
func (a spendAlert) heldWork() string {
	switch a.Scope {
	case spendScopeAutomation:
		return "New automation work"
	case spendScopeProject:
		return "New work in this project"
	}
	return "New work"
}

func (a spendAlert) resetsText() string {
	if a.ResetsAt == nil {
		return "the limit is raised"
	}
	return a.ResetsAt.UTC().Format("2 Jan 15:04 UTC")
}

func formatUSD(v float64) string {
	return fmt.Sprintf("$%.2f", v)
}

// sendSpendAlert sends an alert once: a timeline row, a desktop notification
// and a spend_alert webhook. It reports false when the alert already went out
// or could not be claimed.
func (o *Orchestrator) sendSpendAlert(ctx context.Context, a spendAlert) bool {
	key := a.key()
	if _, sent := o.spendAlerted.Load(key); sent {
		return false
	}
	claimed, err := o.st.ClaimSpendAlert(ctx, key, time.Now())
	if err != nil {
		o.log.Warn("spend alert: claim", "key", key, "err", err)
		return false
	}
	o.spendAlerted.Store(key, struct{}{})
	if !claimed {
		return false
	}
	taskID := ""
	if a.Task != nil {
		taskID = a.Task.ID
	}
	payload := map[string]any{
		"scope": a.Scope, "period": a.Period, "level": a.Level,
		"spent_usd": a.SpentUSD, "limit_usd": a.LimitUSD, "percent": a.percent(),
	}
	if a.ProjectID != "" {
		payload["project"] = a.ProjectID
	}
	o.timeline(ctx, taskID, a.RunID, eventSpendAlert, payload)
	o.log.Info("spend alert", "scope", a.Scope, "period", a.Period, "level", a.Level,
		"spent_usd", a.SpentUSD, "limit_usd", a.LimitUSD, "project", a.ProjectID, "task", taskID)
	// A task paused at its limit already raises the needs-input
	// notification, which carries the same line.
	if !(a.Scope == spendScopeTask && a.Level == spendLevelReached) {
		o.notifySpend(a)
	}
	o.webhookSpendAlert(a)
	return true
}

// notifySpend raises the herdr desktop notification, under the same [ui]
// notifications flag, desktop routing and fire-and-forget rules as a task's.
// An alert about every project's or the automations' spend passes the
// project filter, as it does a channel's.
func (o *Orchestrator) notifySpend(a spendAlert) {
	cfg := o.conf()
	if !cfg.UI.Notifications || o.client() == nil {
		return
	}
	projectID := a.ProjectID
	if a.Task != nil {
		projectID = a.Task.ProjectID
	}
	if !o.desktopShows(cfg, projectID, a.ProjectID == "" && a.Task == nil, "spend", a.Scope, "level", a.Level) {
		return
	}
	heading, body := a.heading(), a.summary()
	sound := herdr.NotificationSoundRequest
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), notificationTimeout)
		defer cancel()
		if err := o.client().NotificationShow(ctx, heading, truncate(body, 240), sound); err != nil {
			o.log.Debug("herdr notification", "spend", a.Scope, "err", err)
		}
	}()
}

// genericSpend is the spend object of a spend_alert payload.
type genericSpend struct {
	Scope    string     `json:"scope"`
	Period   string     `json:"period"`
	Level    string     `json:"level"`
	SpentUSD float64    `json:"spent_usd"`
	LimitUSD float64    `json:"limit_usd"`
	Percent  int        `json:"percent"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	Message  string     `json:"message"`
}

type genericSpendProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type genericSpendPayload struct {
	Event   string               `json:"event"`
	Spend   genericSpend         `json:"spend"`
	Project *genericSpendProject `json:"project,omitempty"`
	Task    *genericWebhookTask  `json:"task,omitempty"`
	URL     string               `json:"url"`
	At      time.Time            `json:"at"`
}

// webhookSpendAlert sends one spend_alert notification to every destination
// and push device that subscribes to it. A task alert's delivery names its
// task; any other has no task and carries the alert's heading as its title.
func (o *Orchestrator) webhookSpendAlert(a spendAlert) {
	chans := o.channelsFor(config.WebhookEventSpendAlert)
	if len(chans) == 0 || !o.hooks.begin() {
		return
	}
	task := &model.Task{ProjectID: a.ProjectID, Title: a.heading()}
	if a.Task != nil {
		copied := *a.Task
		task = &copied
	}
	go func() {
		defer o.hooks.done()
		ctx, cancel := context.WithTimeout(o.schedCtx, webhookStoreTimeout)
		defer cancel()
		// An alert about every project's or the automations' spend passes
		// every project filter.
		o.dispatch(ctx, config.WebhookEventSpendAlert, a.RunID, task, chans,
			o.spendAlertOutbound(a, task), a.ProjectID == "" && a.Task == nil)
	}()
}

// spendAlertPayload is the spend_alert body in one format: the generic
// shape, or a message. A task alert links the task; any other the Delta Agent
// dashboard.
func (o *Orchestrator) spendAlertPayload(format string, a spendAlert, task *model.Task) any {
	return o.spendAlertOutbound(a, task).payload(webhookFormat(format))
}

// spendAlertOutbound is a spend warning, a limit reached or a task stopped
// at its limit as a notification.
func (o *Orchestrator) spendAlertOutbound(a spendAlert, task *model.Task) outbound {
	path := "/platform"
	link := o.publicBaseURL() + path
	taskID := ""
	if a.Task != nil {
		taskID = task.ID
		path = "/tasks/" + url.PathEscape(task.ID)
		link = o.webhookTaskURL(task.ID)
	}
	generic := genericSpendPayload{
		Event: config.WebhookEventSpendAlert,
		Spend: genericSpend{
			Scope: a.Scope, Period: a.Period, Level: a.Level,
			SpentUSD: a.SpentUSD, LimitUSD: a.LimitUSD, Percent: a.percent(),
			ResetsAt: a.ResetsAt, Message: a.summary(),
		},
		URL: link,
		At:  time.Now().UTC(),
	}
	if a.ProjectID != "" {
		generic.Project = &genericSpendProject{ID: a.ProjectID, Name: a.ProjectName}
	}
	if a.Task != nil {
		generic.Task = &genericWebhookTask{
			ID: task.ID, Title: task.Title, Status: string(task.Status),
			ProfileID: task.ProfileID, RepoPath: task.RepoPath,
		}
	}
	return outbound{
		notice: notice{
			Event: config.WebhookEventSpendAlert, Title: a.heading(), Lines: []string{a.summary()},
			Link: link, Path: path, Summary: a.summary(), TaskID: taskID,
		},
		generic: generic,
	}
}

// startSpendAlertLoop compares the budgets with spend every spendAlertTick
// from construction until Close.
func (o *Orchestrator) startSpendAlertLoop() {
	if o.st == nil {
		return
	}
	o.spendAlertOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(spendAlertTick)
			defer ticker.Stop()
			lastPrune := time.Time{}
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-ticker.C:
				case <-o.spendAlertKick:
				}
				now := time.Now()
				o.checkSpendBudgets(o.schedCtx, now)
				if now.Sub(lastPrune) >= time.Hour {
					lastPrune = now
					// The cache only saves claims; the table is the record.
					o.spendAlerted.Clear()
					if _, err := o.st.PruneSpendAlerts(o.schedCtx, now.Add(-spendAlertKeep)); err != nil && o.schedCtx.Err() == nil {
						o.log.Debug("spend alert: prune", "err", err)
					}
					if _, err := o.st.PruneChatSpend(o.schedCtx, now.Add(-spendAlertKeep)); err != nil && o.schedCtx.Err() == nil {
						o.log.Debug("chat spend: prune", "err", err)
					}
				}
			}
		}()
	})
}

// kickSpendAlerts has the loop look at the budgets now, after a limit changed or
// a chat spent something.
func (o *Orchestrator) kickSpendAlerts() {
	select {
	case o.spendAlertKick <- struct{}{}:
	default:
	}
}

// checkSpendBudgets sends the warnings and alerts of every budget whose spend
// crossed a threshold: the platform's daily, monthly and automation limits
// and each project's monthly limit.
func (o *Orchestrator) checkSpendBudgets(ctx context.Context, now time.Time) {
	if ctx.Err() != nil || o.isClosed() {
		return
	}
	status, err := o.platformSpend(ctx, now, false)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("spend alert: read platform spend", "err", err)
		}
		return
	}
	pct := status.AlertPercent
	day := now.UTC().Format(time.DateOnly)
	month := now.UTC().Format("2006-01")
	for _, b := range []struct {
		scope, period, window string
		cents                 *int64
		spent                 float64
		resets                time.Time
	}{
		{spendScopePlatform, spendPeriodDay, day, status.DailyLimitCents, status.SpentTodayUSD, status.DayResetsAt},
		{spendScopePlatform, spendPeriodMonth, month, status.MonthlyLimitCents, status.SpentMonthUSD, status.MonthResetsAt},
		{spendScopeAutomation, spendPeriodDay, day, status.AutomationDailyLimitCents, status.AutomationSpentTodayUSD, status.DayResetsAt},
	} {
		o.budgetAlert(ctx, spendAlert{
			Scope: b.scope, Period: b.period, SpentUSD: b.spent, ResetsAt: &b.resets, period: b.window,
		}, b.cents, pct)
	}
	projects, err := o.st.ProjectCostPolicies(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("spend alert: read project policies", "err", err)
		}
		return
	}
	_, _, monthStart, monthEnd := spendPeriods(now)
	for _, p := range projects {
		if p.Policy.MonthlyLimitCents == nil || *p.Policy.MonthlyLimitCents == 0 {
			continue
		}
		spent, _, err := o.st.ProjectSpendBetween(ctx, p.ID, monthStart, monthEnd)
		if err != nil {
			o.log.Debug("spend alert: read project spend", "project", p.ID, "err", err)
			continue
		}
		o.budgetAlert(ctx, spendAlert{
			Scope: spendScopeProject, Period: spendPeriodMonth, SpentUSD: spent, ResetsAt: &monthEnd,
			ProjectID: p.ID, ProjectName: p.Name, period: month,
		}, p.Policy.MonthlyLimitCents, pct)
	}
}

// budgetAlert sends a budget's alert at the limit, or its warning at pct of
// it. A limit of zero pauses new work on purpose and raises nothing.
func (o *Orchestrator) budgetAlert(ctx context.Context, a spendAlert, cents *int64, pct *int) {
	if cents == nil || *cents == 0 {
		return
	}
	a.LimitUSD = float64(*cents) / 100
	switch {
	case a.SpentUSD+spendEpsilon >= a.LimitUSD:
		a.Level = spendLevelReached
	case pct != nil && a.SpentUSD+spendEpsilon >= a.LimitUSD*float64(*pct)/100:
		a.Level = spendLevelWarning
	default:
		return
	}
	o.sendSpendAlert(ctx, a)
}
