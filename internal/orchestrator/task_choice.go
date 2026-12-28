package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Choosing a new task's subscription, model and effort.
//
// Who asks for a task says how hard it is and why (CreateTaskInput.Choose);
// Delta Agent decides what runs it. Without that field nothing here applies.
//
//	settleChoice      takes a snapshot, decides, and reserves the room
//	  choiceSetting     where the task runs, and for whom
//	  choiceSnapshotOf  what can run there, and what each subscription has left
//	  chooseModel       the decision, from the snapshot alone (task_choice_score.go)
//	difficultyFits    which lines suit which work (task_choice_table.go)
//
// The choice is made once. It is stored on the task with the figures it
// rested on, and a task that meets a used-up subscription later is held by
// the queue like any other.

// maxChoiceReason bounds the reason for a difficulty: a line, not a brief.
const maxChoiceReason = 300

// ChoiceRequest asks Delta Agent to choose what runs a new task.
type ChoiceRequest struct {
	// Difficulty is small, normal, hard or very_hard (model.Difficulties),
	// and Reason says why in a few words.
	Difficulty string `json:"difficulty"`
	Reason     string `json:"reason"`
	// Named is what the person asked for themselves.
	Named ChoiceNamed `json:"named"`
	// AgentID is the agent of Agent mode that asks, whose own preferences
	// then count too. Never decoded.
	AgentID string `json:"-"`
	// KeepFree is the share of each subscription, in percent, that a start by
	// an agent of Agent mode leaves to the person. One with less left is
	// passed over, or refused with errKeptFree when the person named it or
	// nothing else is left. Spared gets the labels of those passed over. It is
	// the person's own setting, so nothing of it is in the TaskChoice, which
	// everyone in the project reads. Never decoded.
	KeepFree int       `json:"-"`
	Spared   *[]string `json:"-"`
	// ReadOnly leaves out what cannot be held to reading (enforcesReadOnly):
	// the task answers a question about the code. Never decoded.
	ReadOnly bool `json:"-"`
}

// ChoiceNamed is the part of a choice a person made: it is used as it is,
// and the rest is chosen around it. An agent's own idea does not belong
// here. A name that a block covers is refused with the reason.
type ChoiceNamed struct {
	Subscription *model.UsagePlan `json:"subscription,omitempty"`
	// Model is an exact id, a version's name ("Opus 5.6") or a family
	// ("claude-opus", "Claude Opus"), as people write it.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// Why nothing was chosen (ChoiceError.Reason).
const (
	// ChoiceNoHeadroom: every subscription that suits the work is used up.
	ChoiceNoHeadroom = "no_headroom"
	// ChoiceNothingSuits: nothing that can run here suits the work.
	ChoiceNothingSuits = "no_suitable_model"
)

// ChoiceError answers a choice that found nothing to run the task with. No
// task was created. It unwraps to ErrConflict; the API answers with Reason as
// the code and the rest as details.
type ChoiceError struct {
	Reason     string `json:"-"`
	Difficulty string `json:"difficulty"`
	// ResetsAt is when the first of Subscriptions has room again; nil when
	// none of them said.
	ResetsAt *time.Time `json:"resets_at"`
	// Subscriptions suit the work and are used up, the first to reset first.
	Subscriptions []FullSubscription `json:"subscriptions"`
	// Details say what kept the agents that could have run it from it.
	Details []string `json:"-"`
}

// FullSubscription is a used-up subscription and when it resets, if known.
type FullSubscription struct {
	Subscription model.UsagePlan `json:"subscription"`
	Label        string          `json:"label"`
	ResetsAt     *time.Time      `json:"resets_at"`
}

func (e *ChoiceError) Error() string {
	work := strings.ReplaceAll(e.Difficulty, "_", " ") + " work"
	if e.Reason == ChoiceNoHeadroom {
		names := make([]string, 0, len(e.Subscriptions))
		for _, s := range e.Subscriptions {
			names = append(names, s.Label)
		}
		msg := fmt.Sprintf("every subscription that suits %s is used up: %s", work, strings.Join(names, ", "))
		if e.ResetsAt != nil {
			msg += "; the first resets at " + e.ResetsAt.UTC().Format(time.RFC3339)
		}
		return msg
	}
	msg := "nothing that can run here suits " + work
	if len(e.Details) > 0 {
		msg += ": " + strings.Join(e.Details, "; ")
	}
	return msg
}

func (e *ChoiceError) Unwrap() error { return ErrConflict }

// eventTaskChosen is the timeline event of a choice, beside task.created.
const eventTaskChosen = "task.model_chosen"

// choicePayload is the event's payload: what was chosen, for which work and
// on which figures. Like the task it is read by everyone in the project, so
// it names no preference and no block.
func choicePayload(c *model.TaskChoice) map[string]any {
	payload := map[string]any{
		"difficulty": c.Difficulty, "reason": c.Reason,
		"agent": c.AgentKind, "model": c.AgentModel, "model_label": c.ModelLabel,
		"subscription": c.Subscription, "headroom": c.Headroom, "open_tasks": c.OpenTasks,
	}
	if c.AgentAccount != "" {
		payload["account"] = c.AgentAccount
	}
	if c.AgentEffort != "" {
		payload["effort"] = c.AgentEffort
	}
	if len(c.Named) > 0 {
		payload["named"] = c.Named
	}
	if l := c.Limit; l != nil {
		limit := map[string]any{"key": l.Key, "label": l.Label, "percent_left": l.PercentLeft}
		if l.ResetsAt != nil {
			limit["resets_at"] = l.ResetsAt.UTC().Format(time.RFC3339)
		}
		payload["limit"] = limit
	}
	return payload
}

// choiceState holds the room chosen for tasks that are not stored yet.
type choiceState struct {
	// mu makes reading the open work and choosing one step, and storing a
	// task and dropping its reservation another: two choices at the same
	// moment never count the same room. It is held around store calls and
	// the pure decision only, never while asking git, an agent or a usage
	// source.
	mu       sync.Mutex
	next     int
	reserved map[int]model.Task
}

// normalize validates a request and brings it to its stored form.
func (r ChoiceRequest) normalize() (ChoiceRequest, error) {
	r.Difficulty = strings.TrimSpace(r.Difficulty)
	if !slices.Contains(model.Difficulties(), r.Difficulty) {
		return r, fmt.Errorf("%w: choose.difficulty must be one of %s", ErrInvalid, strings.Join(model.Difficulties(), ", "))
	}
	r.Reason = strings.Join(strings.Fields(r.Reason), " ")
	if r.Reason == "" {
		return r, fmt.Errorf("%w: choose.reason is required: say in a few words why the work is %s",
			ErrInvalid, strings.ReplaceAll(r.Difficulty, "_", " "))
	}
	if n := len([]rune(r.Reason)); n > maxChoiceReason {
		return r, fmt.Errorf("%w: choose.reason has %d characters; at most %d", ErrInvalid, n, maxChoiceReason)
	}
	r.Named.Model = strings.TrimSpace(r.Named.Model)
	r.Named.Effort = strings.ToLower(strings.TrimSpace(r.Named.Effort))
	if p := r.Named.Subscription; p != nil {
		plan := model.UsagePlan{Kind: strings.TrimSpace(p.Kind), Account: strings.TrimSpace(p.Account)}
		if plan.Kind == transcript.AgentClaude {
			plan.Account = nonEmpty(plan.Account, DefaultClaudeAccountID)
		}
		r.Named.Subscription = &plan
	}
	return r, nil
}

// settleChoice chooses what runs the task in asks for and writes it into the
// input. Until release is called, or the task is stored (storeChosen), other
// choices count it as open work.
func (o *Orchestrator) settleChoice(ctx context.Context, c Caller, in CreateTaskInput) (out CreateTaskInput, release func(), err error) {
	if strings.TrimSpace(in.AgentKind) != "" || in.AgentAccount != nil || in.AgentModel != nil || in.AgentEffort != nil {
		return in, nil, fmt.Errorf("%w: with choose, leave out agent_kind, agent_account, agent_model and agent_effort; "+
			"what the person asked for themselves goes in choose.named", ErrInvalid)
	}
	req, err := in.Choose.normalize()
	if err != nil {
		return in, nil, err
	}
	snap, err := o.choiceSnapshotOf(ctx, c, in, req)
	if err != nil {
		return in, nil, err
	}

	o.choices.mu.Lock()
	defer o.choices.mu.Unlock()
	open, err := o.st.OpenWork(ctx)
	if err != nil {
		return in, nil, err
	}
	for _, t := range o.choices.reserved {
		open = append(open, t)
	}
	snap.countOpen(open)
	choice, err := chooseModel(snap)
	if err != nil {
		return in, nil, err
	}
	in.AgentKind, in.AgentAccount = choice.AgentKind, &choice.AgentAccount
	in.AgentModel, in.AgentEffort = &choice.AgentModel, &choice.AgentEffort
	in.choice = choice
	if req.Spared != nil {
		*req.Spared = snap.spared
	}

	if o.choices.reserved == nil {
		o.choices.reserved = map[int]model.Task{}
	}
	o.choices.next++
	id := o.choices.next
	pl := snap.place
	o.choices.reserved[id] = model.Task{
		AgentKind: choice.AgentKind, AgentAccount: choice.AgentAccount, AgentModel: choice.AgentModel,
		RunnerID: pl.runnerID, RunnerPool: pl.pool, RunnerLabels: pl.labels,
	}
	in.reservation = id
	return in, func() {
		o.choices.mu.Lock()
		defer o.choices.mu.Unlock()
		delete(o.choices.reserved, id)
	}, nil
}

// storeChosen stores a task whose subscription was chosen, and drops its
// reservation in the same step: from here its row counts.
func (o *Orchestrator) storeChosen(ctx context.Context, task model.Task, reservation int) error {
	o.choices.mu.Lock()
	defer o.choices.mu.Unlock()
	if err := o.st.CreateTask(ctx, task); err != nil {
		return err
	}
	delete(o.choices.reserved, reservation)
	return nil
}

// countOpen files the open work under the subscriptions it uses.
//
// A subscription is one sign-in on one machine, so only that machine's work
// counts; a pooled task the queue has not placed may land on any. The added
// Claude accounts are the exception: Delta Agent signs them in with the same
// sign-in everywhere, so their work counts wherever it runs.
func (s *choiceSnapshot) countOpen(open []model.Task) {
	for at, plan := range s.Plans {
		plan.Open = nil
		for _, t := range open {
			kind, account := planAccount(t)
			if kind != at.Plan.Kind || account != at.Plan.Account {
				continue
			}
			everywhere := kind == transcript.AgentClaude && account != DefaultClaudeAccountID
			if everywhere || unplaced(t) || t.RunnerID == at.Machine {
				plan.Open = append(plan.Open, t)
			}
		}
		s.Plans[at] = plan
	}
}

// choiceMachine is a place the task may run.
type choiceMachine struct {
	// id is the runner, empty for this server. away is a machine that cannot
	// be asked: its usage is unknown and its models are this server's list.
	id   string
	away bool
}

// choiceSnapshotOf reads everything the choice for in rests on, except the
// open work. It asks agents for their models and usage sources for their
// limits, so it holds no lock.
func (o *Orchestrator) choiceSnapshotOf(ctx context.Context, c Caller, in CreateTaskInput, req ChoiceRequest) (*choiceSnapshot, error) {
	project, _, err := o.taskProject(ctx, in)
	if err != nil {
		return nil, err
	}
	projectID := ""
	if project != nil {
		projectID = project.ID
	}
	pl, _, err := o.taskPlacement(ctx, in, project)
	if err != nil {
		return nil, err
	}
	owner, err := o.preferenceOwner(ctx, o.creatorOwner(ctx, c))
	if err != nil {
		return nil, err
	}
	prefs, err := o.EffectivePreferences(ctx, owner, projectID, req.AgentID)
	if err != nil {
		return nil, err
	}
	modes, err := o.billingModes(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	admission, err := o.costAdmission(ctx, projectID, now)
	if err != nil {
		return nil, err
	}

	machines := []choiceMachine{{id: pl.runnerID, away: pl.runnerID != "" && o.runnerConn(pl.runnerID) == nil}}
	if pl.pool {
		machines = nil
		for _, r := range o.poolRunners(ctx) {
			if carriesLabels(r.labels, pl.labels) {
				machines = append(machines, choiceMachine{id: r.id})
			}
		}
		if len(machines) == 0 {
			machines = []choiceMachine{{away: true}}
		}
	}

	snap := &choiceSnapshot{
		Request: req, Plans: map[planAt]choicePlan{}, Preferences: prefs,
		// A project allows work billed by API key by giving it a budget.
		APIKeys: prefs.policy.MonthlyLimitCents != nil,
		place:   pl,
	}
	if req.ReadOnly {
		snap.unheld = o.notReading()
	}
	type reading struct {
		snap    limits.Snapshot
		ok      bool
		options []choiceOption
		err     error
	}
	readings := make([]reading, len(machines))
	var logins []model.AgentLogin
	var loginsErr error
	var wg sync.WaitGroup
	for i, m := range machines {
		if !m.away {
			wg.Go(func() { readings[i].snap, readings[i].ok = o.usageSnapshotFor(ctx, m.id) })
		}
		wg.Go(func() { readings[i].options, readings[i].err = o.choiceOptions(ctx, m, projectID) })
		if m.id == "" && !m.away {
			wg.Go(func() { logins, loginsErr = o.ListAgentLogins(ctx) })
		}
	}
	wg.Wait()
	if err := errors.Join(ctx.Err(), loginsErr); err != nil {
		return nil, err
	}
	// Usage is judged by the clock after it was read.
	snap.Now = time.Now()
	origin := model.Task{ProjectID: projectID, ScheduleID: strings.TrimSpace(in.ScheduleID), TriggerID: in.TriggerID}
	if c.Agent {
		origin.CreatedByTaskID = c.TaskID
	}
	for i, r := range readings {
		if r.err != nil {
			return nil, r.err
		}
		for _, opt := range r.options {
			task := opt.task()
			task.ProjectID, task.ScheduleID = origin.ProjectID, origin.ScheduleID
			task.TriggerID, task.CreatedByTaskID = origin.TriggerID, origin.CreatedByTaskID
			at, billing := opt.planAt(), modes.of(task)
			if _, seen := snap.Plans[at]; !seen {
				plan := choicePlan{
					Label: prefs.planLabel(at.Plan), Billing: billing,
					ExtraUsage: slices.Contains(prefs.policy.ExtraUsage, at.Plan),
				}
				if r.ok {
					plan.Usage, plan.Known = trustedProvider(r.snap, at.Plan.Kind, at.Plan.Account, snap.Now)
				}
				if machines[i] == (choiceMachine{}) && !plan.Known {
					plan.SignedOut = signedOut(logins, opt.AgentCandidate)
				}
				snap.Plans[at] = plan
			}
			opt.Hold = o.costHold(ctx, admission, task, billing, snap.Now)
			opt.Unheld = req.ReadOnly && !o.enforcesReadOnly(opt.Kind)
			snap.Options = append(snap.Options, opt)
		}
	}
	return snap, nil
}

// signedOut reports that Delta Agent looked for the sign-in c runs with, held
// or local, and found none. A sign-in it does not look for counts as there.
func signedOut(logins []model.AgentLogin, c AgentCandidate) bool {
	kind, account := c.Kind, ""
	provider := providerOf(c.Model)
	switch {
	case runsOnClaudeAccount(c.Kind, c.Model) && !(c.Kind == transcript.AgentClaude && provider != ""):
		kind, account = transcript.AgentClaude, nonEmpty(c.Account, DefaultClaudeAccountID)
	case runsProviderModels(c.Kind) && provider != "":
		// The key Delta Agent holds for the provider.
		kind, account = transcript.AgentOpenCode, provider
	case c.Kind == transcript.AgentOpenCode:
		if _, ok := opencodeSignInFor(provider); ok {
			// Its models are listed only while OpenCode is signed in to it.
			return false
		}
		if _, ok := opencodeProviderFor(provider); ok {
			account = provider
		}
	}
	for _, l := range logins {
		if l.Kind == kind && l.Account == account {
			return !slices.ContainsFunc(l.Runtimes, func(r model.AgentLoginRuntime) bool { return r.Active && r.SignedIn })
		}
	}
	return false
}

// choiceOptions lists every model the agents of a machine offer: each
// built-in agent that is on and installed there, on each Claude account
// where it takes one. A list an agent does not give is left out.
func (o *Orchestrator) choiceOptions(ctx context.Context, m choiceMachine, projectID string) ([]choiceOption, error) {
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		return nil, err
	}
	var kinds []string
	for _, kind := range config.BuiltinAgentKinds() {
		if !o.conf().AllowedAgent(kind) || !supportsModelSelection(kind) {
			continue
		}
		switch {
		case m.away:
		case m.id != "":
			if o.runnerHasAgent(ctx, m.id, kind) != nil {
				continue
			}
		case !o.agentInstalled(kind):
			continue
		}
		kinds = append(kinds, kind)
	}
	type menuOf struct {
		kind, account string
		menu          *AgentModels
	}
	var menus []menuOf
	for _, kind := range kinds {
		if kind != transcript.AgentClaude {
			menus = append(menus, menuOf{kind: kind})
			continue
		}
		for _, a := range accounts {
			menus = append(menus, menuOf{kind: kind, account: normalizeAgentAccountID(a.ID)})
		}
	}
	var wg sync.WaitGroup
	for i := range menus {
		wg.Go(func() {
			e := &menus[i]
			menu, err := o.AgentModelsFor(ctx, AgentModelsQuery{Kind: e.kind, Account: e.account, ProjectID: projectID, RunnerID: m.id})
			if err != nil {
				o.log.Warn("choose a model: list models", "agent", e.kind, "runner", m.id, "err", err)
				return
			}
			e.menu = menu
		})
	}
	wg.Wait()

	var out []choiceOption
	for _, e := range menus {
		if e.menu == nil {
			continue
		}
		for _, listed := range e.menu.Models {
			if listed.Key == "" {
				continue // an alias: it does not say which version runs
			}
			opt := choiceOption{
				AgentCandidate: AgentCandidate{Kind: e.kind, Account: e.account, Model: listed.ID},
				Machine:        m.id, Label: listed.Label, Key: listed.Key, Efforts: listed.Efforts,
			}
			opt.Family = listed.Family
			opt.Line, opt.Version = modelLine(listed)
			if len(opt.Efforts) == 0 && runsProviderModels(e.kind) && providerOf(listed.ID) == "" {
				// Claude's and Codex's own models take the agent's levels.
				opt.Efforts = e.menu.Efforts
			}
			if e.account == "" && opencodeOnClaudeAgent(e.kind, listed.ID) {
				for _, a := range accounts {
					opt.Account = normalizeAgentAccountID(a.ID)
					out = append(out, opt)
				}
				continue
			}
			if e.account != "" && providerOf(listed.ID) != "" {
				continue // the provider pays, whichever Claude account it is
			}
			out = append(out, opt)
		}
	}
	return out, nil
}
