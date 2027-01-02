package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Decisions about a task that only a person makes, as sensitive actions
// (thread_sensitive_actions.go): its permission mode, another subscription after
// a usage limit, lifting the pause at its spend limit, and confirming a
// criterion of its definition of done. Each asks for the role that changes the
// task in Work, of who proposes and again of who accepts (changeTask).
//
// Each keeps on the card what it was proposed for. On acceptance the plan reads
// that again and refuses when it moved; the write then compares once more, under
// the lock or in the transaction that makes the change.

const (
	getTaskChoicesName       = "get_task_choices"
	changeTaskPermissionName = "change_task_permission"
	switchSubscriptionName   = "switch_subscription"
	liftSpendPauseName       = "lift_spend_pause"
	confirmCriterionName     = "confirm_criterion"

	// maxEvidence leaves room in the note of a criterion for whose words it is.
	maxEvidence = 400

	// spendGoesOn is what the task is told, as its card shows it.
	spendGoesOn = "The pause at the spend limit was lifted. Go on where you stopped."
)

// decidesOnTask is the role for all four. A reader does not say for which
// project here: the plan asks that of the task's (changeTask), on proposal and
// on acceptance. What this refuses is a reader that reaches nothing.
func decidesOnTask(log func(input json.RawMessage) map[string]any) *sensitiveAction {
	return &sensitiveAction{
		allowed: func(r SourceReader) bool { return r.Reaches != nil },
		refused: errViewerOnly,
		log:     log,
	}
}

// loggedFields keeps the named fields of an input for the settings history.
func loggedFields(names ...string) func(json.RawMessage) map[string]any {
	return func(input json.RawMessage) map[string]any {
		var in map[string]any
		if json.Unmarshal(input, &in) != nil {
			return nil
		}
		out := map[string]any{}
		for _, name := range names {
			if v, ok := in[name]; ok {
				out[name] = v
			}
		}
		return out
	}
}

// sameTaskCard finds the card that waits for the same decision, whatever its
// reason.
func sameTaskCard[T any](asked T, same func(a, b T) bool) func(model.AgentAction, bool) bool {
	return func(act model.AgentAction, _ bool) bool {
		var other T
		return act.State != model.ActionDone && json.Unmarshal(act.Input, &other) == nil && same(asked, other)
	}
}

const askAgain = " Nothing was changed. Reject this card and ask the agent again"

// decision is the task a card is about, with what its texts are masked by.
func (p *actionPerson) decision(ctx context.Context, o *Orchestrator, id string) (*model.Task, *secretMasker, actionPlan, error) {
	task, _, err := p.changeTask(ctx, o, id)
	if err != nil {
		return nil, nil, actionPlan{}, err
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return nil, nil, actionPlan{}, err
	}
	return task, mask, actionPlan{project: task.ProjectID, task: task.ID, title: mask.Mask(task.Title)}, nil
}

// --- permission mode --------------------------------------------------------------

// permissionAsked is what change_task_permission stores and its card shows.
type permissionAsked struct {
	TaskID string `json:"task_id"`
	From   string `json:"from"`
	To     string `json:"to"`
	// Limit is what the project gives a task like this by default: the most that
	// can be proposed.
	Limit  string `json:"limit"`
	Reason string `json:"reason"`
}

// taskPermissionLimit is the most freedom an agent may propose for a task.
func (o *Orchestrator) taskPermissionLimit(ctx context.Context, task model.Task) (ownPermission, error) {
	project, err := o.getProject(ctx, task.ProjectID)
	if err != nil {
		return ownPermission{}, err
	}
	return ownPermission{
		projectPermissionDefault(project, task.ScheduleID != "" || task.TriggerID != ""),
		project != nil && project.Sandbox,
	}, nil
}

func withinTaskLimit(mode string, limit ownPermission) error {
	if !limit.covers(mode) {
		return conflict("%s goes beyond what the project gives a task like this (%s); a person can only choose that in Work", permissionLabel(mode), permissionLabel(limit.mode))
	}
	return nil
}

func planTaskPermission(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked permissionAsked
	var in struct {
		TaskID string `json:"task_id"`
		Mode   string `json:"mode"`
		Reason string `json:"reason"`
	}
	if p.accepting {
		if err := decodeAction(input, &asked); err != nil {
			return actionPlan{}, err
		}
		in.TaskID, in.Mode, in.Reason = asked.TaskID, asked.To, asked.Reason
	} else if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	task, mask, plan, err := p.decision(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mode, err := normalizePermissionMode(in.Mode, false)
	if err != nil {
		return plan, err
	}
	reason, err := proposalReason(mask, in.Reason)
	if err != nil {
		return plan, err
	}
	switch {
	case task.IsQuestion():
		return plan, conflict("this task answers a question about the code, so it only reads")
	case task.Status != model.TaskQueued:
		return plan, conflict("the permission mode is set when a task starts, and this one is %s; only that of a queued task can change", strings.ReplaceAll(string(task.Status), "_", " "))
	}
	if err := o.checkPermissionForKind(ctx, task.ProjectID, task.AgentKind, mode); err != nil {
		return plan, err
	}
	limit, err := o.taskPermissionLimit(ctx, *task)
	if err != nil {
		return plan, err
	}
	if err := withinTaskLimit(mode, limit); err != nil {
		return plan, err
	}
	now := permissionAsked{TaskID: task.ID, From: permissionModeOf(*task), To: mode, Limit: limit.mode, Reason: reason}
	if p.accepting && now != asked {
		return plan, conflict("the permission mode of this task or of its project changed after the agent proposed this.%s", askAgain)
	}
	plan.input = now
	if now.From == now.To {
		plan.nothing = "The task has that permission mode already. Nothing was proposed."
		return plan, nil
	}
	plan.same = sameTaskCard(now, func(a, b permissionAsked) bool { a.Reason, b.Reason = "", ""; return a == b })
	plan.run = func(ctx context.Context, _ string) (string, error) {
		limit, err := o.taskPermissionLimit(ctx, *task)
		if err == nil {
			err = withinTaskLimit(mode, limit)
		}
		if err != nil {
			return "", err
		}
		_, err = o.EditTaskAs(ctx, p.reader.Caller, task.ID, EditTaskInput{PermissionMode: &mode, modeWas: &now.From})
		if errors.Is(err, store.ErrPermissionChanged) {
			err = conflict("the permission mode of this task changed just now.%s", askAgain)
		}
		return task.ID, err
	}
	return plan, nil
}

func madeTaskPermission(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, asked, err := storedAsked[permissionAsked](ctx, o, owner, thread, id)
	if err != nil {
		return "", err
	}
	task, err := o.st.GetTask(ctx, act.TaskID)
	if err != nil || task == nil || permissionModeOf(*task) != asked.To {
		return "", ignoreGone(err)
	}
	return task.ID, nil
}

// storedAsked reads an action with its input.
func storedAsked[T any](ctx context.Context, o *Orchestrator, owner, thread, id string) (model.AgentAction, T, error) {
	var asked T
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err == nil {
		err = json.Unmarshal(act.Input, &asked)
	}
	return act, asked, err
}

func ignoreGone(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

var changeTaskPermissionAction = agentAction{
	name:     changeTaskPermissionName,
	area:     areaTasks,
	deferred: true,
	description: "Proposes another permission mode for a queued task. It never happens by itself, at any autonomy level: the person has to accept the card in their own signed-in session. " +
		"The mode cannot go beyond what the project gives such a task by default; get_task_choices lists the modes that can be proposed. A task that has started keeps its mode.",
	input: toolInput([]string{"task_id", "mode", "reason"}, map[string]any{
		"task_id": taskField,
		"mode":    toolEnum("The permission mode.", model.PermissionModes...),
		"reason":  toolText("Why you propose this, in one or two sentences."),
	}),
	plan: planTaskPermission, made: madeTaskPermission, repeats: true,
	sensitive: decidesOnTask(loggedFields("task_id", "from", "to")),
}

// --- subscription -----------------------------------------------------------------

// switchPlace is where a task runs.
type switchPlace struct {
	Kind string `json:"kind"`
	// Account is the Claude account, "" for the other agents.
	Account string `json:"account"`
	// Label names both, with the model.
	Label  string `json:"label"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// switchAsked is what switch_subscription stores and its card shows.
type switchAsked struct {
	TaskID string      `json:"task_id"`
	From   switchPlace `json:"from"`
	To     switchPlace `json:"to"`
	// Usage and Billing are of the new subscription, as in SwitchSubscription.
	Usage   string `json:"usage"`
	Billing string `json:"billing"`
	// LimitUSD is the task spend limit it gets once more, 0 without one.
	LimitUSD float64 `json:"limit_usd"`
	Reason   string  `json:"reason"`
	// NotStarted is why the task did not start there, after it had switched.
	NotStarted string `json:"not_started,omitempty"`
}

func (o *Orchestrator) switchPlaceOf(ctx context.Context, kind, account, mdl, effort string) switchPlace {
	kindLabel, accountLabel := o.switchLabelParts(ctx, kind, account)
	return switchPlace{Kind: kind, Account: account, Label: switchDisplayLabel(kindLabel, accountLabel, mdl), Model: mdl, Effort: effort}
}

func (o *Orchestrator) runsOn(ctx context.Context, task model.Task) switchPlace {
	kind, account := usageAccount(task)
	return o.switchPlaceOf(ctx, kind, account, task.AgentModel, task.AgentEffort)
}

func planSwitchSubscription(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked switchAsked
	var in struct {
		TaskID  string  `json:"task_id"`
		Kind    string  `json:"kind"`
		Account string  `json:"account"`
		Model   *string `json:"model"`
		Effort  string  `json:"effort"`
		Reason  string  `json:"reason"`
	}
	if p.accepting {
		if err := decodeAction(input, &asked); err != nil {
			return actionPlan{}, err
		}
		in.TaskID, in.Kind, in.Account, in.Model, in.Effort, in.Reason = asked.TaskID, asked.To.Kind, asked.To.Account, &asked.To.Model, asked.To.Effort, asked.Reason
	} else if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	task, mask, plan, err := p.decision(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	reason, err := proposalReason(mask, in.Reason)
	if err != nil {
		return plan, err
	}
	options, err := o.TaskSwitchOptionsAs(ctx, p.reader.Caller, task.ID)
	if err != nil {
		return plan, err
	}
	if !switchEligible(task) || options.LimitStop == nil {
		return plan, conflict("no usage limit holds this task now, so it stays on its subscription")
	}
	kind := strings.TrimSpace(in.Kind)
	_, account, err := canonicalSwitchAccount(kind, in.Account)
	if err != nil {
		return plan, err
	}
	var to *SwitchSubscription
	for i, s := range options.Subscriptions {
		if s.Kind == kind && s.Account == account {
			to = &options.Subscriptions[i]
		}
	}
	switch {
	case to == nil:
		return plan, fmt.Errorf("%w: this task cannot run on that subscription; get_task_choices lists those it can", ErrInvalid)
	case to.Current:
		return plan, conflict("the task is on that subscription already, and its limit stopped it")
	case to.NotAllowed:
		return plan, conflict("the project does not allow work billed by API key")
	}
	mdl := ""
	if in.Model != nil {
		mdl = *in.Model
	} else if mdl, err = o.switchModel(ctx, *task, kind, account); err != nil {
		return plan, err
	}
	mdl, effort, err := normalizeAgentModel(kind, mdl, in.Effort)
	if err != nil {
		return plan, err
	}
	if to.Usage == "limited" && to.Billing == "" {
		return plan, conflict("%s has reached its usage limit too", switchDisplayLabel(to.KindLabel, to.Label, ""))
	}
	limit, _, _, err := o.taskLimit(ctx, task.ProjectID)
	if err != nil {
		return plan, err
	}
	now := switchAsked{TaskID: task.ID, From: o.runsOn(ctx, *task), To: o.switchPlaceOf(ctx, kind, account, mdl, effort),
		Usage: to.Usage, Billing: to.Billing, LimitUSD: limit, Reason: reason}
	if p.accepting {
		// A newer reading of what is left there is no other change: one that
		// leaves no room is refused above.
		now.Usage = asked.Usage
		if now != asked {
			return plan, conflict("the task, that subscription or what it costs changed after the agent proposed this.%s", askAgain)
		}
	}
	plan.input = now
	plan.same = sameTaskCard(now, func(a, b switchAsked) bool {
		return a.TaskID == b.TaskID && a.From == b.From && a.To == b.To && a.Billing == b.Billing && a.LimitUSD == b.LimitUSD
	})
	plan.run = func(ctx context.Context, id string) (string, error) {
		_, err := o.SwitchTaskAs(ctx, p.reader.Caller, task.ID, SwitchTaskInput{AgentKind: kind, AgentAccount: account, AgentModel: mdl, AgentEffort: effort,
			still: func(ctx context.Context) error {
				cur, err := o.st.GetTask(ctx, task.ID)
				if err != nil {
					return err
				}
				if cur == nil || o.runsOn(ctx, *cur) != now.From {
					return conflict("the task moved to another subscription or model just now.%s", askAgain)
				}
				return nil
			}})
		var start *SwitchStartError
		if errors.As(err, &start) {
			// It has switched, so accepting it again would be another change: the
			// card says that it still has to be started.
			now.NotStarted = mask.Mask(o.actionProblem(ctx, switchSubscriptionName, start.Err))
			b, err := json.Marshal(now)
			if err == nil {
				err = o.st.SetAgentActionInput(ctx, p.owner, p.thread, id, b)
			}
			if err != nil {
				o.log.Error("keep why a switched task did not start", "action", id, "err", err)
			}
			return task.ID, nil
		}
		return task.ID, err
	}
	return plan, nil
}

// madeSwitch looks for the switch on the task's timeline.
func madeSwitch(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, asked, err := storedAsked[switchAsked](ctx, o, owner, thread, id)
	if err != nil {
		return "", err
	}
	if act.DecidedAt == nil {
		return "", nil
	}
	switched, err := o.st.TaskEvents(ctx, act.TaskID, "task.switched")
	if err != nil {
		return "", err
	}
	for _, e := range switched {
		if !e.CreatedAt.Before(*act.DecidedAt) && e.Payload["by_agent"] != nil && e.Payload["to_kind"] == asked.To.Kind && e.Payload["to_account"] == asked.To.Account {
			return act.TaskID, nil
		}
	}
	return "", nil
}

var switchSubscriptionAction = agentAction{
	name:     switchSubscriptionName,
	area:     areaTasks,
	deferred: true,
	description: "Proposes another subscription for a task that a usage limit stopped. It never happens by itself, at any autonomy level: the person has to accept the card in their own signed-in session. " +
		"The task then starts a new agent session there, with the conversation so far in its brief. get_task_choices lists the subscriptions, what is left of them and which one Delta Agent recommends.",
	input: toolInput([]string{"task_id", "kind", "reason"}, map[string]any{
		"task_id": taskField,
		"kind":    toolText("The kind of the subscription, from get_task_choices."),
		"account": toolText("Its account, from get_task_choices. Leave it out when there is none."),
		"model":   toolText("The model. Leave it out for the one the task would start with there."),
		"effort":  toolText("The effort. Leave it out for the default."),
		"reason":  toolText("Why you propose this, in one or two sentences."),
	}),
	plan: planSwitchSubscription, made: madeSwitch, repeats: true,
	// It stops a run and starts another, which outlasts an ordinary change.
	reads: true,
	sensitive: decidesOnTask(func(input json.RawMessage) map[string]any {
		var asked switchAsked
		if json.Unmarshal(input, &asked) != nil {
			return nil
		}
		return map[string]any{"task_id": asked.TaskID, "from": asked.From.Label, "to": asked.To.Label}
	}),
}

// --- spend pause ------------------------------------------------------------------

// liftAsked is what lift_spend_pause stores and its card shows.
type liftAsked struct {
	TaskID string `json:"task_id"`
	// Run and Window name the pause: the run it holds, and where the task's
	// spend stood when it last got a limit, in micro-dollars.
	Run      string  `json:"run"`
	Window   int64   `json:"window"`
	SpentUSD float64 `json:"spent_usd"`
	LimitUSD float64 `json:"limit_usd"`
	// Message is what the task is told.
	Message string `json:"message"`
	Reason  string `json:"reason"`
}

// spendPause is a pause at the task limit.
type spendPause struct {
	run    string
	window int64
}

func spendWindow(base float64) int64 { return int64(math.Round(base * 1e6)) }

type spendPauseKey struct{}

// sameSpendPause refuses to lift another pause than the one ctx carries, if it
// carries one. A person's own reply carries none. o.mu is held.
func (o *Orchestrator) sameSpendPause(ctx context.Context, ar *activeRun) error {
	shown, ok := ctx.Value(spendPauseKey{}).(spendPause)
	if !ok {
		return nil
	}
	_, base, err := o.st.TaskSpend(ctx, ar.task.ID)
	if err != nil {
		return err
	}
	if !ar.spend.paused || ar.run.ID != shown.run || spendWindow(base) != shown.window {
		return conflict("that pause is over.%s", askAgain)
	}
	return nil
}

func planLiftSpendPause(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked liftAsked
	var in struct {
		TaskID string `json:"task_id"`
		Reason string `json:"reason"`
	}
	if p.accepting {
		if err := decodeAction(input, &asked); err != nil {
			return actionPlan{}, err
		}
		in.TaskID, in.Reason = asked.TaskID, asked.Reason
	} else if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	task, mask, plan, err := p.decision(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	reason, err := proposalReason(mask, in.Reason)
	if err != nil {
		return plan, err
	}
	o.mu.Lock()
	run := ""
	if ar := o.active[task.ID]; ar != nil && ar.spend.paused {
		run = ar.run.ID
	}
	o.mu.Unlock()
	if run == "" || task.Status != model.TaskNeedsInput {
		return plan, conflict("this task is not paused at its spend limit now")
	}
	limit, _, limited, err := o.taskLimit(ctx, task.ProjectID)
	if err != nil {
		return plan, err
	}
	if !limited {
		return plan, conflict("the task limit was taken away after it paused this task; a reply of the person lets it go on")
	}
	total, base, err := o.st.TaskSpend(ctx, task.ID)
	if err != nil {
		return plan, err
	}
	now := liftAsked{TaskID: task.ID, Run: run, Window: spendWindow(base), SpentUSD: math.Round(math.Max(total-base, 0)*100) / 100, LimitUSD: limit,
		Message: spendGoesOn, Reason: reason}
	if p.accepting && now != asked {
		return plan, conflict("this pause, what the task spent or its limit is no longer what the card shows.%s", askAgain)
	}
	plan.input = now
	plan.same = sameTaskCard(now, func(a, b liftAsked) bool { a.Reason, b.Reason = "", ""; return a == b })
	plan.run = func(ctx context.Context, _ string) (string, error) {
		if err := o.authorizeTaskAction(ctx, p.reader.Caller, task.ID, taskActionMessage); err != nil {
			return "", err
		}
		// The person accepted it, so it counts as their reply (resumeSpendLocked).
		ctx = context.WithValue(ctx, spendPauseKey{}, spendPause{run: now.Run, window: now.Window})
		_, err := o.sendMessage(ctx, task.ID, now.Message, nil, nil, false, true)
		return task.ID, err
	}
	return plan, nil
}

func madeLift(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, asked, err := storedAsked[liftAsked](ctx, o, owner, thread, id)
	if err != nil {
		return "", err
	}
	if act.DecidedAt == nil {
		return "", nil
	}
	told, err := o.st.TaskWasTold(ctx, act.TaskID, asked.Message, *act.DecidedAt)
	if err != nil || !told {
		return "", err
	}
	return act.TaskID, nil
}

var liftSpendPauseAction = agentAction{
	name:     liftSpendPauseName,
	area:     areaTasks,
	deferred: true,
	description: "Proposes letting a task go on that is paused at its spend limit (waits_for is spend_limit). It gets one more task limit. It never happens by itself, at any autonomy level: the person has to accept the card in their own signed-in session. " +
		"It lifts that one pause, never a later one.",
	input: toolInput([]string{"task_id", "reason"}, map[string]any{
		"task_id": taskField,
		"reason":  toolText("Why you propose this, in one or two sentences."),
	}),
	plan: planLiftSpendPause, made: madeLift, repeats: true,
	// The task's agent has to take the message.
	reads:     true,
	sensitive: decidesOnTask(loggedFields("task_id", "spent_usd", "limit_usd")),
}

// --- definition of done -----------------------------------------------------------

// taskCriterion is a criterion of a task as get_task gives it with result.
type taskCriterion struct {
	Index     int    `json:"criterion"`
	Text      string `json:"text"`
	Confirmed bool   `json:"confirmed"`
}

func (o *Orchestrator) criteriaOf(ctx context.Context, mask *secretMasker, task model.Task) ([]taskCriterion, error) {
	if len(task.Rubric) == 0 {
		return nil, nil
	}
	checks, err := o.st.ListRubricChecks(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	out := make([]taskCriterion, len(task.Rubric))
	for i, text := range task.Rubric {
		out[i] = taskCriterion{Index: i, Text: mask.Mask(text)}
	}
	for _, c := range checks {
		if c.Position >= 0 && c.Position < len(out) {
			out[c.Position].Confirmed = c.State == model.RubricStatePass
		}
	}
	return out, nil
}

// criterionAsked is what confirm_criterion stores and its card shows.
type criterionAsked struct {
	TaskID    string `json:"task_id"`
	Criterion int    `json:"criterion"`
	Text      string `json:"text"`
	// Run and Status say which work it is about: the task's last run, and its
	// last change of status.
	Run    string `json:"run"`
	Status int64  `json:"status_event"`
	// Evidence is in the agent's own words. It becomes the note of the
	// criterion, as such.
	Evidence string `json:"evidence"`
}

func planConfirmCriterion(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked criterionAsked
	var in struct {
		TaskID    string `json:"task_id"`
		Criterion *int   `json:"criterion"`
		Evidence  string `json:"evidence"`
	}
	if p.accepting {
		if err := decodeAction(input, &asked); err != nil {
			return actionPlan{}, err
		}
		in.TaskID, in.Criterion, in.Evidence = asked.TaskID, &asked.Criterion, asked.Evidence
	} else if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	task, mask, plan, err := p.decision(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	evidence := strings.TrimSpace(mask.Mask(in.Evidence))
	switch n := len([]rune(evidence)); {
	case n == 0:
		return plan, fmt.Errorf("%w: evidence is required: say what shows that the criterion is met", ErrInvalid)
	case n > maxEvidence:
		return plan, fmt.Errorf("%w: evidence is at most %d characters", ErrInvalid, maxEvidence)
	}
	// Everyone in the project reads the note.
	if err := noThreadLink(evidence); err != nil {
		return plan, err
	}
	criteria, err := o.criteriaOf(ctx, mask, *task)
	if err != nil {
		return plan, err
	}
	if len(criteria) == 0 {
		return plan, conflict("this task has no definition of done")
	}
	if in.Criterion == nil || *in.Criterion < 0 || *in.Criterion >= len(criteria) {
		return plan, fmt.Errorf("%w: criterion is the index of one of the task's criteria, from get_task with result", ErrInvalid)
	}
	at := criteria[*in.Criterion]
	if task.Status != model.TaskReview {
		return plan, conflict("a criterion is confirmed once the task is in review, and this one is %s", strings.ReplaceAll(string(task.Status), "_", " "))
	}
	run, err := o.st.LatestRun(ctx, task.ID)
	if err != nil {
		return plan, err
	}
	statuses, err := o.st.TaskEvents(ctx, task.ID, "task.status")
	if err != nil {
		return plan, err
	}
	now := criterionAsked{TaskID: task.ID, Criterion: at.Index, Text: at.Text, Evidence: evidence}
	if run != nil {
		now.Run = run.ID
	}
	if len(statuses) > 0 {
		now.Status = statuses[len(statuses)-1].ID
	}
	changed := conflict("the task went on, or this criterion changed or was confirmed, after the agent proposed this.%s", askAgain)
	if p.accepting && (now != asked || at.Confirmed) {
		return plan, changed
	}
	plan.input = now
	if at.Confirmed {
		plan.nothing = "That criterion is confirmed already. Nothing was proposed."
		return plan, nil
	}
	plan.same = sameTaskCard(now, func(a, b criterionAsked) bool { a.Evidence, b.Evidence = "", ""; return a == b })
	plan.run = func(ctx context.Context, id string) (string, error) {
		agent := actingAgent(ctx)
		err := o.st.MakeCriterionConfirmation(ctx, p.owner, p.thread, id, store.CriterionConfirmation{
			Task: task.ID, Run: now.Run, Position: at.Index, Text: task.Rubric[at.Index], Status: now.Status, Agent: agent,
			Note: truncateRunes(fmt.Sprintf("Evidence given by the agent %s: %s", truncateRunes(agent, 60), evidence), maxRubricCheckNote),
		})
		if errors.Is(err, store.ErrCriterionChanged) {
			err = changed
		}
		if err == nil {
			o.publish(events.TaskUpdated, task.ID, now.Run, 0)
		}
		return task.ID, err
	}
	return plan, nil
}

var confirmCriterionAction = agentAction{
	name:     confirmCriterionName,
	area:     areaTasks,
	deferred: true,
	description: "Proposes that the person confirms one criterion of a task's definition of done, with the evidence for it. It never happens by itself, at any autonomy level: they have to accept the card in their own signed-in session. " +
		"The task has to be in review. get_task with result lists the criteria. The evidence becomes the note of the criterion, which everyone in the project reads as your words.",
	input: toolInput([]string{"task_id", "criterion", "evidence"}, map[string]any{
		"task_id":   taskField,
		"criterion": map[string]any{"type": "integer", "description": "The index of the criterion."},
		"evidence":  toolText(fmt.Sprintf("What shows that it is met: which check, file or result, in at most %d characters. Only what you read yourself.", maxEvidence)),
	}),
	plan: planConfirmCriterion,
	// Writing it and marking it done are one step (MakeCriterionConfirmation).
	made:      func(context.Context, *Orchestrator, string, string, string) (string, error) { return "", nil },
	repeats:   true,
	sensitive: decidesOnTask(loggedFields("task_id", "criterion")),
}

// --- what can be proposed ---------------------------------------------------------

type taskModeChoice struct {
	Mode    string `json:"mode"`
	Label   string `json:"label"`
	Summary string `json:"summary"`
	Now     bool   `json:"now,omitempty"`
}

type taskSubscriptionChoice struct {
	Kind     string `json:"kind"`
	Account  string `json:"account,omitempty"`
	Label    string `json:"label"`
	Now      bool   `json:"now,omitempty"`
	Usage    string `json:"usage"`
	ResetsAt string `json:"resets_at,omitempty"`
	Billing  string `json:"billing,omitempty"`
}

// readTaskChoices answers with facts of Delta Agent only.
func readTaskChoices(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	task, _, err := p.task(ctx, o, in.TaskID)
	if err != nil {
		return nil, err
	}
	var out struct {
		Permission struct {
			Now   string           `json:"now"`
			Limit string           `json:"limit"`
			Modes []taskModeChoice `json:"can_propose,omitempty"`
			Note  string           `json:"note,omitempty"`
		} `json:"permission"`
		Subscription struct {
			Now         string                   `json:"now"`
			Choices     []taskSubscriptionChoice `json:"choices,omitempty"`
			Recommended *taskSubscriptionChoice  `json:"recommended,omitempty"`
			Note        string                   `json:"note,omitempty"`
		} `json:"subscription"`
	}
	limit, err := o.taskPermissionLimit(ctx, *task)
	if err != nil {
		return nil, err
	}
	out.Permission.Now, out.Permission.Limit = permissionModeOf(*task), limit.mode
	if task.Status == model.TaskQueued && !task.IsQuestion() {
		for _, m := range o.PermissionModes(ctx).Modes {
			if limit.covers(m.ID) && o.checkPermissionForKind(ctx, task.ProjectID, task.AgentKind, m.ID) == nil {
				out.Permission.Modes = append(out.Permission.Modes, taskModeChoice{Mode: m.ID, Label: m.Label, Summary: m.Summary, Now: m.ID == out.Permission.Now})
			}
		}
	} else {
		out.Permission.Note = "Only the mode of a queued task can change, and never that of a question about the code."
	}
	out.Subscription.Now = o.runsOn(ctx, *task).Label
	options, err := o.TaskSwitchOptionsAs(ctx, p.reader.Caller, task.ID)
	if err != nil {
		return nil, err
	}
	if !switchEligible(task) || options.LimitStop == nil {
		out.Subscription.Note = "No usage limit holds this task, so it stays on its subscription."
		return out, nil
	}
	for _, s := range options.Subscriptions {
		if s.NotAllowed {
			continue
		}
		c := taskSubscriptionChoice{Kind: s.Kind, Account: s.Account, Label: switchDisplayLabel(s.KindLabel, s.Label, ""), Now: s.Current, Usage: s.Usage, Billing: s.Billing}
		if s.ResetsAt != nil {
			c.ResetsAt = s.ResetsAt.UTC().Format(time.RFC3339)
		}
		out.Subscription.Choices = append(out.Subscription.Choices, c)
		if r := options.Recommended; r != nil && r.Kind == s.Kind && r.Account == s.Account {
			out.Subscription.Recommended = &c
		}
	}
	return out, nil
}

var getTaskChoicesAction = agentAction{
	name:        getTaskChoicesName,
	area:        areaTasks,
	deferred:    true,
	description: "Reads what you can propose for a task: the permission modes that its project allows, with the one it has, and, when a usage limit stopped it, the subscriptions it can switch to, what is left of each and which one Delta Agent recommends.",
	input:       toolInput([]string{"task_id"}, map[string]any{"task_id": taskField}),
	read:        readTaskChoices,
}
