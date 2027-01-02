package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// SwitchSubscription is one subscription a task that hit a usage limit may be
// switched to. A subscription is an agent kind and, for Claude, one of its
// accounts; its model menu is read separately through AgentModels.
type SwitchSubscription struct {
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	// Account is "default" or a Claude account id for Claude, empty for the
	// other kinds.
	Account string `json:"account"`
	Label   string `json:"label"`
	Current bool   `json:"current"`
	// Usage is ok, limited or unknown, for the model a switch starts with
	// there (switchModel). Windows are all of the plan's, also those that
	// model does not draw on.
	Usage    string          `json:"usage"`
	Plan     string          `json:"plan,omitempty"`
	ResetsAt *time.Time      `json:"resets_at,omitempty"`
	Windows  []limits.Window `json:"windows,omitempty"`
	// Billing says that work there costs money by use: api_key, or
	// extra_usage when its limit is reached and the project allows going past
	// it. NotAllowed: the project does not allow work billed by API key.
	Billing    string `json:"billing,omitempty"`
	NotAllowed bool   `json:"not_allowed,omitempty"`
	// KeepsSession: a switch there can keep the agent's session
	// (SwitchTaskInput.KeepSession).
	KeepsSession bool `json:"keeps_session,omitempty"`
}

// SwitchOptions is the payload of GET /api/tasks/{id}/switch-options.
type SwitchOptions struct {
	Subscriptions []SwitchSubscription `json:"subscriptions"`
	// The rest is set for a task that a usage limit stopped (LimitStop).
	// Recommended is what to go on with. Without one NoneReason says why, and
	// FirstReset which subscription has room again first, if known.
	LimitStop   *model.LimitStop      `json:"limit_stop,omitempty"`
	Recommended *SwitchRecommendation `json:"recommended,omitempty"`
	NoneReason  string                `json:"none_reason,omitempty"`
	FirstReset  *SwitchReset          `json:"first_reset,omitempty"`
}

// SwitchTaskInput is the payload of POST /api/tasks/{id}/switch.
type SwitchTaskInput struct {
	AgentKind    string `json:"agent_kind"`
	AgentAccount string `json:"agent_account"`
	AgentModel   string `json:"agent_model"`
	AgentEffort  string `json:"agent_effort"`
	// KeepSession lets the agent's session go on under the other account,
	// which shares all of it with that account, the files the agent read
	// included. Unset starts a new session with the conversation as its
	// brief, and so does a session that cannot go on.
	KeepSession bool `json:"keep_session"`
	// still refuses a switch of a task that is no longer as it was shown. It is
	// asked once nothing else can start, move or switch the task, and before
	// anything stops.
	still func(ctx context.Context) error
}

// SwitchStartError is a switch that changed the task but whose new run did
// not start: the next start or retry uses the new subscription.
type SwitchStartError struct {
	To  string
	Err error
}

func (e *SwitchStartError) Error() string {
	return fmt.Sprintf("the task switched to %s but did not start: %v", e.To, e.Err)
}
func (e *SwitchStartError) Unwrap() error { return e.Err }

var msgSwitchedStart = i18n.Define("server.status.switchedStart",
	"Switched from {from} to {to}. A new agent session starts; its brief carries the conversation so far.",
	"Status line at the start of a run switched to another subscription after a usage limit. {from} and {to} name the old and new subscription and model.")

// TaskSwitchOptions lists the subscriptions a task may switch to: built-in
// agents that are configured and installed on the task's machine, and Claude
// accounts and project policies that allow them. Each carries the usage state
// of its plan, for the model the task would start on there (switchModel).
func (o *Orchestrator) TaskSwitchOptions(ctx context.Context, taskID string) (*SwitchOptions, error) {
	return o.TaskSwitchOptionsAs(ctx, Human, taskID)
}

// TaskSwitchOptionsAs is TaskSwitchOptions for c, whose preferences count in
// what it recommends.
func (o *Orchestrator) TaskSwitchOptionsAs(ctx context.Context, c Caller, taskID string) (*SwitchOptions, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	policy, err := o.switchProjectPolicy(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	modes, err := o.billingModes(ctx)
	if err != nil {
		return nil, err
	}
	snap, _ := o.usageSnapshotFor(ctx, task.RunnerID)
	now := time.Now()
	costs := func(sub *SwitchSubscription, mdl string) {
		on := model.Task{ProjectID: task.ProjectID, AgentKind: sub.Kind, AgentAccount: normalizeAgentAccountID(sub.Account), AgentModel: mdl}
		switch {
		case modes.of(on) == model.BillingAPIKey:
			sub.Billing, sub.NotAllowed = model.BillingAPIKey, policy.MonthlyLimitCents == nil
		case sub.Usage == "limited" && allowsExtraUsage(policy, on):
			sub.Billing = model.HeadroomExtraUsage
		}
	}
	curKind, curAccount := usageAccount(*task)
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return nil, err
	}
	keeps := o.canKeepSession(*task, runs)
	out := &SwitchOptions{Subscriptions: []SwitchSubscription{}}
	for _, kind := range config.BuiltinAgentKinds() {
		if !o.conf().AllowedAgent(kind) {
			continue
		}
		spec, ok := agentSpecFor(kind)
		if !ok {
			continue
		}
		switch {
		case task.RunnerID != "":
			if err := o.runnerHasAgent(ctx, task.RunnerID, kind); err != nil {
				continue
			}
		case !o.agentInstalled(kind):
			continue
		}
		kindLabel := spec.Label
		if kind == transcript.AgentClaude {
			if policy.AllowedAgentKinds != nil && !slices.Contains(policy.AllowedAgentKinds, kind) {
				continue
			}
			accounts, err := o.ClaudeAccountConfigs(ctx)
			if err != nil {
				return nil, err
			}
			for _, acct := range accounts {
				account := acct.ID
				if account == "" {
					account = DefaultClaudeAccountID
				}
				if hold := switchPolicyHold(policy, kind, account, now); hold != nil {
					continue
				}
				mdl, err := o.switchModel(ctx, *task, kind, account)
				if err != nil {
					return nil, err
				}
				sub := o.switchSubscription(snap, now, kind, kindLabel, account, acct.Label, mdl)
				sub.Current = kind == curKind && account == curAccount
				sub.KeepsSession = keeps && !o.runHomeChanges(ctx, onClaudeAccount(*task, acct), runs[len(runs)-1])
				costs(&sub, mdl)
				out.Subscriptions = append(out.Subscriptions, sub)
			}
			continue
		}
		if hold := switchPolicyHold(policy, kind, "", now); hold != nil {
			continue
		}
		mdl, err := o.switchModel(ctx, *task, kind, "")
		if err != nil {
			return nil, err
		}
		sub := o.switchSubscription(snap, now, kind, kindLabel, "", kindLabel, mdl)
		sub.Current = kind == curKind
		costs(&sub, mdl)
		out.Subscriptions = append(out.Subscriptions, sub)
	}
	var run *model.Run
	if len(runs) > 0 {
		run = &runs[len(runs)-1]
	}
	if out.LimitStop = o.limitStop(ctx, *task, run); out.LimitStop != nil {
		if err := o.recommendSwitch(ctx, c, *task, run, out.LimitStop, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SwitchOptions is an alias for TaskSwitchOptions.
func (o *Orchestrator) SwitchOptions(ctx context.Context, taskID string) (*SwitchOptions, error) {
	return o.TaskSwitchOptions(ctx, taskID)
}

// switchModel is the model a switch of task to kind and account starts with
// when the person picks none, as the switch dialog fills it in
// (switchStartingModel in web/src/lib/agentAccounts.ts): the account's
// default, else the task's own on the same agent. Empty is not known.
func (o *Orchestrator) switchModel(ctx context.Context, task model.Task, kind, account string) (string, error) {
	def, err := o.accountModelDefault(ctx, kind, normalizeAgentAccountID(account))
	if err != nil {
		return "", err
	}
	if def.model == "" && kind == task.AgentKind {
		return task.AgentModel, nil
	}
	return def.model, nil
}

// switchSubscription is one option, with its plan's usage for work on mdl.
func (o *Orchestrator) switchSubscription(snap limits.Snapshot, now time.Time, kind, kindLabel, account, label, mdl string) SwitchSubscription {
	sub := SwitchSubscription{
		Kind: kind, KindLabel: kindLabel, Account: account, Label: label, Usage: "unknown",
	}
	p, found := switchProvider(snap, kind, account)
	if !found {
		return sub
	}
	sub.Plan = p.Plan
	sub.Windows = p.Windows
	if _, trusted := trustedProvider(snap, kind, account, now); !trusted {
		return sub
	}
	if full := exhaustedWindow(windowsFor(p, mdl), now); full != nil {
		sub.Usage = "limited"
		sub.ResetsAt = full.ResetsAt
	} else {
		sub.Usage = "ok"
	}
	return sub
}

func switchProvider(snap limits.Snapshot, kind, account string) (limits.Provider, bool) {
	for _, p := range snap.Providers {
		if p.Kind != kind || (kind == limits.KindClaude && p.Account != account) {
			continue
		}
		return p, true
	}
	return limits.Provider{}, false
}

func (o *Orchestrator) switchProjectPolicy(ctx context.Context, projectID string) (model.ProjectCostPolicy, error) {
	if strings.TrimSpace(projectID) == "" {
		return model.ProjectCostPolicy{}, nil
	}
	policy, _, err := o.st.ProjectCostPolicy(ctx, projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.ProjectCostPolicy{}, nil
		}
		return model.ProjectCostPolicy{}, err
	}
	return policy, nil
}

// switchPolicyHold reports a project policy that forbids kind/account. account
// is the policy id ("default" or a Claude account id for Claude, empty
// otherwise).
func switchPolicyHold(policy model.ProjectCostPolicy, kind, account string, now time.Time) *model.QueueHold {
	hold := model.QueueHold{Kind: kind, Account: account, Since: now.UTC()}
	switch {
	case policy.AllowedAgentKinds != nil && !slices.Contains(policy.AllowedAgentKinds, kind):
		hold.Reason = model.QueueHoldProjectAgentRestricted
		hold.Message = fmt.Sprintf("Project policy does not allow the %s agent", kind)
	case kind == transcript.AgentClaude && policy.AllowedClaudeAccounts != nil && !slices.Contains(policy.AllowedClaudeAccounts, account):
		hold.Reason = model.QueueHoldProjectAgentRestricted
		hold.Message = fmt.Sprintf("Project policy does not allow Claude account %s", account)
	default:
		return nil
	}
	return &hold
}

// canonicalSwitchAccount maps the input account to the stored task value and
// the canonical policy/provider id. Claude accepts "" or "default" for the
// implicit account and a named account id; other kinds require empty.
func canonicalSwitchAccount(kind, raw string) (stored, canonical string, err error) {
	raw = strings.TrimSpace(raw)
	switch kind {
	case transcript.AgentClaude:
		if raw == "" || raw == DefaultClaudeAccountID {
			return "", DefaultClaudeAccountID, nil
		}
		return raw, raw, nil
	default:
		if raw != "" {
			return "", "", fmt.Errorf("%w: agent_account is only supported for the claude kind", ErrInvalid)
		}
		return "", "", nil
	}
}

func switchEligible(task *model.Task) bool {
	if task == nil || task.Status == model.TaskDone {
		return false
	}
	if task.UsageLimited {
		return true
	}
	return task.Status == model.TaskQueued && task.QueueHold != nil && task.QueueHold.Reason == model.QueueHoldUsageExhausted
}

// SwitchTask moves a task that hit its usage limit to another subscription,
// model and effort and starts it there with the conversation carried over.
func (o *Orchestrator) SwitchTask(ctx context.Context, taskID string, in SwitchTaskInput) (*model.TaskView, error) {
	return o.SwitchTaskAs(ctx, Human, taskID, in)
}

// SwitchTaskAs is SwitchTask on behalf of c. Only the human may switch a task.
func (o *Orchestrator) SwitchTaskAs(ctx context.Context, c Caller, taskID string, in SwitchTaskInput) (*model.TaskView, error) {
	if err := o.authorizeTaskAction(ctx, c, taskID, taskActionSwitch); err != nil {
		return nil, err
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if task.Status == model.TaskDone {
		return nil, conflict("task %s is done; it cannot be switched", taskID)
	}
	if !switchEligible(task) {
		return nil, conflict("task %s has not hit a usage limit; it cannot be switched", taskID)
	}
	if task.Status == model.TaskStarting {
		return nil, conflict("task %s is starting; wait for it to start before switching it", taskID)
	}

	kind := strings.TrimSpace(in.AgentKind)
	if kind == "" {
		return nil, fmt.Errorf("%w: agent_kind is required", ErrInvalid)
	}
	if !slices.Contains(config.BuiltinAgentKinds(), kind) {
		return nil, fmt.Errorf("%w: agent kind %q is not a built-in subscription", ErrInvalid, kind)
	}
	if !o.conf().AllowedAgent(kind) {
		return nil, errAgentNotEnabled(kind)
	}
	if _, ok := agentSpecFor(kind); !ok {
		return nil, fmt.Errorf("%w: agent kind %q has no built-in subscription", ErrInvalid, kind)
	}
	if task.IsQuestion() && !o.enforcesReadOnly(kind) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, notHeldToReading(o.agentLabel(kind)))
	}
	if task.RunnerID != "" {
		if err := o.runnerHasAgent(ctx, task.RunnerID, kind); err != nil {
			return nil, err
		}
	} else if !o.agentInstalled(kind) {
		return nil, fmt.Errorf("%w: agent kind %q is not installed on this server", ErrInvalid, kind)
	}
	storedAccount, canonicalAccount, err := canonicalSwitchAccount(kind, in.AgentAccount)
	if err != nil {
		return nil, err
	}
	configDir := ""
	if kind == transcript.AgentClaude {
		acct, err := o.claudeAccount(ctx, canonicalAccount)
		if err != nil {
			return nil, err
		}
		configDir = acct.ConfigDir
		if !acct.Default {
			storedAccount = acct.ID
		} else {
			storedAccount = ""
		}
	}
	mdl, effort, err := normalizeAgentModel(kind, in.AgentModel, in.AgentEffort)
	if err != nil {
		return nil, err
	}
	policy, err := o.switchProjectPolicy(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if hold := switchPolicyHold(policy, kind, canonicalAccount, now); hold != nil {
		return nil, &ProjectCostError{Hold: *hold}
	}
	if in.KeepSession && (kind != task.AgentKind || kind != transcript.AgentClaude) {
		return nil, fmt.Errorf("%w: keep_session is only for a switch between two Claude Code accounts", ErrInvalid)
	}
	if err := o.pauseRefusal(ctx, task.ProjectID); err != nil {
		return nil, err
	}

	// Serialize with starts, admissions, moves and other switches before
	// stopping or changing anything. The guard's map value is filled with the
	// new run id once startTask creates it.
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, conflict("orchestrator is shutting down")
	}
	if _, ok := o.switching[taskID]; ok {
		o.mu.Unlock()
		return nil, conflict("task %s is already being switched to another subscription", taskID)
	}
	if _, ok := o.admitted[taskID]; ok {
		o.mu.Unlock()
		return nil, conflict("task %s was just admitted by the queue and is starting; switch it once it is running or stopped", taskID)
	}
	if _, ok := o.starting[taskID]; ok {
		o.mu.Unlock()
		return nil, conflict("task %s is starting; wait for it to start before switching it", taskID)
	}
	if o.moving[taskID] {
		o.mu.Unlock()
		return nil, conflict("task %s is being moved to another machine; switch it once the move finishes", taskID)
	}
	if o.scratchpadCleaning[taskID] {
		o.mu.Unlock()
		return nil, conflict("task %s is being finalized; try switching it again in a moment", taskID)
	}
	o.switching[taskID] = ""
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.switching, taskID)
		o.mu.Unlock()
		o.kickQueue()
	}()

	if in.still != nil {
		if err := in.still(ctx); err != nil {
			return nil, err
		}
	}

	// Stop a live run first. The switch is the reason recorded on it, and the
	// guard above keeps the run's dying tailer from marking the task again.
	o.mu.Lock()
	ar, active := o.active[taskID]
	o.mu.Unlock()
	if active {
		o.closeWorkspace(ctx, ar.run.WorkspaceID)
		if err := o.transition(taskID, model.TaskStopped, model.RunEnded, "switched"); err != nil {
			if !errors.Is(err, ErrConflict) {
				return nil, err
			}
			// The run ended concurrently; persist the switch from the durable
			// state below.
		} else {
			o.timeline(ctx, taskID, ar.run.ID, "run.stopped", map[string]any{"reason": "switched"})
			o.removeRunContainerOf(ar.run)
		}
	}

	// Read the task again under the guard and stop a task whose durable state
	// cannot start directly (review, waiting, needs_input or an orphaned
	// running). Starting requires queued, done, failed or stopped.
	var (
		stoppedRunID string
		stoppedNow   bool
	)
	o.mu.Lock()
	cur, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		o.mu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	if cur == nil {
		o.mu.Unlock()
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if cur.Status == model.TaskDone {
		o.mu.Unlock()
		return nil, conflict("task %s is done; it cannot be switched", taskID)
	}
	if cur.Status == model.TaskStarting {
		o.mu.Unlock()
		return nil, conflict("task %s is starting; wait for it to start before switching it", taskID)
	}
	if !switchEligible(cur) {
		o.mu.Unlock()
		return nil, conflict("task %s has not hit a usage limit; it cannot be switched", taskID)
	}
	if !canStartAttempt(cur.Status, false) {
		if !canStop(cur.Status) {
			o.mu.Unlock()
			return nil, conflict("task %s is %s; it cannot be switched", taskID, cur.Status)
		}
		runID, ferr := o.finishTaskLocked(ctx, cur, model.TaskStopped, "switched")
		o.mu.Unlock()
		if ferr != nil {
			return nil, ferr
		}
		stoppedRunID, stoppedNow = runID, true
	} else {
		o.mu.Unlock()
	}
	if stoppedNow {
		o.timeline(ctx, taskID, stoppedRunID, "task.stopped", map[string]any{"reason": "switched"})
		o.publish(events.TaskUpdated, taskID, stoppedRunID, 0)
		o.reportSubtaskStatus(taskID, stoppedRunID, model.TaskStopped, "switched")
	}

	// Runs are read before the store switch: the old run is already ended, so
	// the conversation handed to the new agent is stable.
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return nil, err
	}
	fromKind := cur.AgentKind
	fromAccount := DefaultClaudeAccountID
	if fromKind != transcript.AgentClaude {
		fromAccount = ""
	} else if cur.AgentAccount != "" {
		fromAccount = cur.AgentAccount
	}
	fromKindLabel, fromAccountLabel := o.switchLabelParts(ctx, fromKind, fromAccount)
	toKindLabel, toAccountLabel := o.switchLabelParts(ctx, kind, canonicalAccount)
	// What the task ran on is a version, also when it was chosen by family.
	fromModel := cur.AgentModel
	if modelcatalog.IsFamily(fromModel) {
		for i := len(runs) - 1; i >= 0; i-- {
			if runs[i].AgentModel != "" {
				fromModel = runs[i].AgentModel
				break
			}
		}
	}
	fromLabel := switchDisplayLabel(fromKindLabel, fromAccountLabel, fromModel)
	toLabel := switchDisplayLabel(toKindLabel, toAccountLabel, mdl)
	handoff := o.renderSwitchHandoff(ctx, *cur, runs, fromLabel, toLabel)

	o.usage.holdMu.Lock()
	res, err := o.st.SwitchTask(ctx, taskID, kind, storedAccount, configDir, mdl, effort, now)
	o.usage.holdMu.Unlock()
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	if !res.Applied {
		if res.Status == model.TaskDone {
			return nil, conflict("task %s is done; it cannot be switched", taskID)
		}
		return nil, conflict("task %s changed while it was being switched; try again", taskID)
	}
	if cur.UsageLimited {
		o.timeline(ctx, taskID, "", eventTaskUsageLimited, map[string]any{"limited": false, "source": "switched"})
	}
	if res.PrevHold != nil {
		o.timeline(ctx, taskID, "", eventQueueReleased, holdPayload(res.PrevHold, map[string]any{"reason": "switched"}))
	}
	payload := map[string]any{
		"from_kind": fromKind, "from_kind_label": fromKindLabel,
		"from_account": fromAccount, "from_account_label": fromAccountLabel,
		"from_model": exactModel(fromModel), "from_effort": cur.AgentEffort,
		"from":    fromLabel,
		"to_kind": kind, "to_kind_label": toKindLabel,
		"to_account": canonicalAccount, "to_account_label": toAccountLabel,
		"to_model": exactModel(mdl), "to_effort": effort,
		"to": toLabel,
	}
	if modelcatalog.IsFamily(cur.AgentModel) {
		payload["from_model_choice"] = cur.AgentModel
	}
	if modelcatalog.IsFamily(mdl) {
		payload["to_model_choice"] = mdl
	}
	if in.KeepSession {
		payload["keep_session"] = true
	}
	o.timeline(ctx, taskID, "", "task.switched", payload)
	o.publish(events.TaskUpdated, taskID, "", 0)
	// A person switching gives the task one more task limit, as a retry does.
	o.resetTaskSpend(ctx, taskID)

	// The session is where the agent works, so whatever keeps it from going on
	// costs the person no switch: a new one starts.
	keep := in.KeepSession && o.canKeepSession(*cur, runs)
	if keep {
		to := *cur
		to.AgentAccount, to.AgentConfigDir, to.AgentModel = storedAccount, configDir, mdl
		if err := o.takeSessionAlong(ctx, *cur, to, runs[len(runs)-1]); err != nil {
			o.log.Warn("switch: keep the session", "task", taskID, "err", err)
			o.timeline(ctx, taskID, "", "session.not_kept", map[string]any{"error": err.Error()})
			keep = false
		}
	}

	view, err := o.startTask(ctx, taskID, startOptions{
		Force:       true,
		Resume:      keep,
		keepSession: in.KeepSession,
		Handoff:     handoff,
		SwitchFrom:  fromLabel,
		SwitchTo:    toLabel,
		switchStart: true,
	})
	if err != nil {
		return nil, &SwitchStartError{To: toLabel, Err: err}
	}
	return view, nil
}

func (o *Orchestrator) switchLabelParts(ctx context.Context, kind, account string) (kindLabel, accountLabel string) {
	kindLabel = kind
	if spec, ok := agentSpecFor(kind); ok && strings.TrimSpace(spec.Label) != "" {
		kindLabel = spec.Label
	}
	if kind != transcript.AgentClaude {
		return kindLabel, ""
	}
	account = strings.TrimSpace(account)
	if account == "" {
		account = DefaultClaudeAccountID
	}
	if account == DefaultClaudeAccountID {
		return kindLabel, "Default"
	}
	if accounts, err := o.ClaudeAccountConfigs(ctx); err == nil {
		for _, acct := range accounts {
			if acct.ID == account {
				if label := strings.TrimSpace(acct.Label); label != "" {
					return kindLabel, label
				}
				break
			}
		}
	}
	return kindLabel, account
}

func switchDisplayLabel(kindLabel, accountLabel, modelID string) string {
	label := kindLabel
	if accountLabel != "" {
		label += " (" + accountLabel + ")"
	}
	if modelID = strings.TrimSpace(modelID); modelID != "" {
		label += " · " + modelcatalog.ChoiceLabel(modelID)
	}
	return label
}
