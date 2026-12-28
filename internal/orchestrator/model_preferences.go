package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Which subscriptions and models a person prefers, and which must not be
// used.
//
// The settings are a person's own, made for all their work, for one project
// or for one agent of Agent mode, and never apply to anyone else in the
// project. EffectivePreferences answers what they mean at one place:
//
//   - An order (of subscriptions, of families) is taken from the narrowest
//     scope that sets one: the agent's, else the project's, else the one for
//     all work. The two orders are looked up apart. Orders are not merged.
//   - Blocks add up over the scopes. A block wins over every order, and no
//     scope can lift one of another.
//   - The project's policy and [agents] allowed are limits on top.
//
// They hold for what Delta Agent or an agent chooses (Check, chooseModel,
// ResolveModel with ModelRequest.Preferences, checkAgentPick). What a person
// picks by hand in Work, and what they stored in a schedule, template or
// trigger, starts all the same: the pickers mark a blocked choice
// (AgentModelsQuery.Owner) and nothing here stops it.
//
// An entry that names something gone (a removed Claude account, a family no
// platform offers) matches nothing and is skipped.

// maxPreferenceEntries bounds one list of one scope.
const maxPreferenceEntries = 200

// What a block names.
const (
	BlockSubscription = "subscription"
	BlockFamily       = "family"
	BlockModel        = "model"
)

// PreferenceBlock is one thing a person does not want used, and the scope
// they said so in. Two scopes that block the same thing are two blocks.
type PreferenceBlock struct {
	model.PreferenceScope
	// Kind is subscription, family or model; the field of that name is set.
	Kind   string           `json:"kind"`
	Plan   *model.UsagePlan `json:"subscription,omitempty"`
	Family string           `json:"family,omitempty"`
	Model  string           `json:"model,omitempty"`
}

// EffectivePreferences is what a person's settings mean for work in one
// project with one agent. It is a value read at one moment: its methods ask
// neither the database nor an agent, so many candidates can be checked at
// once.
type EffectivePreferences struct {
	ProjectID string `json:"project_id"`
	AgentID   string `json:"agent_id"`
	// Plans and Families are the orders that apply, the most preferred first,
	// without what is blocked or gone. The scopes say where each was set, nil
	// when nothing sets one.
	Plans         []model.UsagePlan      `json:"plans"`
	PlansScope    *model.PreferenceScope `json:"plans_scope"`
	Families      []string               `json:"families"`
	FamiliesScope *model.PreferenceScope `json:"families_scope"`
	// Blocks are all blocks that apply, from the widest scope to the
	// narrowest.
	Blocks []PreferenceBlock `json:"blocks"`

	policy       model.ProjectCostPolicy
	allowedKind  func(kind string) bool
	accountNames map[string]string
	catalog      *modelcatalog.Catalog
}

// AgentCandidate is one way to run work, written as a task stores it.
type AgentCandidate struct {
	// Kind is the agent's kind and Account its Claude account, empty for the
	// default one and for work on none.
	Kind    string `json:"agent_kind"`
	Account string `json:"agent_account"`
	// Model is an exact id, an alias, a family or empty, the CLI's default.
	Model string `json:"agent_model"`
}

func (c AgentCandidate) task() model.Task {
	return model.Task{AgentKind: c.Kind, AgentAccount: normalizeAgentAccountID(c.Account), AgentModel: c.Model}
}

// plan is the subscription that would pay for c.
func (c AgentCandidate) plan() model.UsagePlan {
	kind, account := planAccount(c.task())
	return model.UsagePlan{Kind: kind, Account: account}
}

// Why a candidate may not be used.
const (
	// RefusedAgentOff: [agents] allowed leaves the agent out.
	RefusedAgentOff = "agent_off"
	// RefusedProjectPolicy: the project's policy does not allow the agent or
	// its Claude account.
	RefusedProjectPolicy = "project_policy"
	// RefusedSubscription, RefusedFamily and RefusedModel: a block names the
	// subscription, the model's family or the version.
	RefusedSubscription = "subscription_blocked"
	RefusedFamily       = "family_blocked"
	RefusedModel        = "model_blocked"
	// RefusedUnknownModel: a block may apply, and the choice does not say
	// which model would run: the CLI's own default, or an alias or a family
	// with a blocked version.
	RefusedUnknownModel = "model_unknown"
)

// PreferenceRefusal says why one candidate may not be used.
type PreferenceRefusal struct {
	AgentCandidate
	// Reason is one of the Refused constants.
	Reason string `json:"reason"`
	// Block is the block behind it; nil for a limit of the server or project.
	Block   *PreferenceBlock `json:"block,omitempty"`
	Message string           `json:"message"`
}

// PreferenceError reports that nothing is left to run with: every candidate
// is refused, each with its reason. It is never answered by something else.
type PreferenceError struct {
	Refusals []PreferenceRefusal
}

func (e *PreferenceError) Error() string {
	var parts []string
	for _, r := range e.Refusals {
		if !slices.Contains(parts, r.Message) {
			parts = append(parts, r.Message)
		}
	}
	if len(parts) == 0 {
		return "there is no subscription and model to choose from"
	}
	if len(e.Refusals) == 1 {
		return parts[0]
	}
	return "no subscription and model is left to use: " + strings.Join(parts, "; ")
}

func (e *PreferenceError) Unwrap() error { return ErrConflict }

func refusedBy(r PreferenceRefusal) *PreferenceError {
	return &PreferenceError{Refusals: []PreferenceRefusal{r}}
}

// EffectivePreferences reads what owner's settings mean in a project and with
// an agent of Agent mode; either may be empty. owner is a thread owner: a
// user id or model.ActorOperator. An empty owner is work that runs for
// nobody in particular (a schedule's, a trigger's): no person's settings
// apply to it, only the project's policy and [agents] allowed.
func (o *Orchestrator) EffectivePreferences(ctx context.Context, owner, projectID, agentID string) (*EffectivePreferences, error) {
	projectID, agentID = strings.TrimSpace(projectID), strings.TrimSpace(agentID)
	out := &EffectivePreferences{
		ProjectID: projectID, AgentID: agentID,
		Plans: []model.UsagePlan{}, Families: []string{}, Blocks: []PreferenceBlock{},
		allowedKind: o.conf().AllowedAgent, catalog: o.catalog(), accountNames: map[string]string{},
	}
	var err error
	if out.policy, err = o.switchProjectPolicy(ctx, projectID); err != nil {
		return nil, err
	}
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range accounts {
		out.accountNames[nonEmpty(a.ID, DefaultClaudeAccountID)] = a.Label
	}
	if owner == "" {
		return out, nil
	}
	settings, err := o.st.ModelPreferencesFor(ctx, owner, projectID, agentID)
	if err != nil {
		return nil, err
	}
	// From the widest scope to the narrowest: a later order replaces an
	// earlier one, and blocks are added.
	var plans []model.UsagePlan
	var families []string
	for _, s := range settings {
		scope := s.PreferenceScope
		if s.Plans != nil {
			plans, out.PlansScope = s.Plans, &scope
		}
		if s.Families != nil {
			families, out.FamiliesScope = s.Families, &scope
		}
		for _, p := range s.BlockedPlans {
			out.Blocks = append(out.Blocks, PreferenceBlock{PreferenceScope: scope, Kind: BlockSubscription, Plan: &p})
		}
		for _, f := range s.BlockedFamilies {
			out.Blocks = append(out.Blocks, PreferenceBlock{PreferenceScope: scope, Kind: BlockFamily, Family: f})
		}
		for _, m := range s.BlockedModels {
			out.Blocks = append(out.Blocks, PreferenceBlock{PreferenceScope: scope, Kind: BlockModel, Model: m})
		}
	}
	for _, p := range plans {
		if out.planUsable(p) {
			out.Plans = append(out.Plans, p)
		}
	}
	for _, f := range families {
		if out.familyBlock(f) == nil {
			out.Families = append(out.Families, f)
		}
	}
	return out, nil
}

// planKinds are the agents that can spend a plan (planAccount).
func planKinds(p model.UsagePlan) []string {
	switch {
	case p.Kind == transcript.AgentClaude, p.Kind == transcript.AgentCodex:
		return []string{p.Kind, transcript.AgentOpenCode}
	case p.Kind == transcript.AgentOpenCode && p.Account == "":
		return []string{transcript.AgentOpenCode, transcript.AgentClaude, transcript.AgentCodex}
	}
	return []string{p.Kind}
}

// planUsable reports whether some agent may spend p.
func (e *EffectivePreferences) planUsable(p model.UsagePlan) bool {
	if e.planBlock(p) != nil {
		return false
	}
	if p.Kind == transcript.AgentClaude {
		if _, ok := e.accountNames[p.Account]; !ok {
			return false
		}
		if e.policy.AllowedClaudeAccounts != nil && !slices.Contains(e.policy.AllowedClaudeAccounts, p.Account) {
			return false
		}
	}
	return slices.ContainsFunc(planKinds(p), func(kind string) bool {
		return e.allowedKind(kind) && (e.policy.AllowedAgentKinds == nil || slices.Contains(e.policy.AllowedAgentKinds, kind))
	})
}

func (e *EffectivePreferences) findBlock(match func(PreferenceBlock) bool) *PreferenceBlock {
	i := slices.IndexFunc(e.Blocks, match)
	if i < 0 {
		return nil
	}
	b := e.Blocks[i]
	return &b
}

func (e *EffectivePreferences) planBlock(p model.UsagePlan) *PreferenceBlock {
	return e.findBlock(func(b PreferenceBlock) bool { return b.Kind == BlockSubscription && *b.Plan == p })
}

func (e *EffectivePreferences) familyBlock(family string) *PreferenceBlock {
	return e.findBlock(func(b PreferenceBlock) bool { return b.Kind == BlockFamily && b.Family == family })
}

// Check says whether Delta Agent may choose c by itself: nil when it may,
// else why not. A choice that leaves the model open is refused as soon as a
// block could apply to what would run; resolve a family first (ResolveModel
// with Preferences), which passes over its blocked versions.
func (e *EffectivePreferences) Check(c AgentCandidate) *PreferenceRefusal {
	task := c.task()
	refuse := func(reason, format string, args ...any) *PreferenceRefusal {
		return &PreferenceRefusal{AgentCandidate: c, Reason: reason, Message: fmt.Sprintf(format, args...)}
	}
	if !e.allowedKind(c.Kind) {
		return refuse(RefusedAgentOff, "the %s agent is turned off on this server", c.Kind)
	}
	if e.policy.AllowedAgentKinds != nil && !slices.Contains(e.policy.AllowedAgentKinds, c.Kind) {
		return refuse(RefusedProjectPolicy, "the project's policy does not allow the %s agent", c.Kind)
	}
	if a := claudeAccountID(task); a != "" && e.policy.AllowedClaudeAccounts != nil && !slices.Contains(e.policy.AllowedClaudeAccounts, a) {
		return refuse(RefusedProjectPolicy, "the project's policy does not allow %s", e.planLabel(model.UsagePlan{Kind: transcript.AgentClaude, Account: a}))
	}
	if r := e.checkPlan(c); r != nil {
		return r
	}
	return e.checkModel(c)
}

// Blocked is Check for a person's own pick, which is marked and never
// refused: only a block that surely applies, not the limits of the project
// and the server or a model that cannot be known.
func (e *EffectivePreferences) Blocked(c AgentCandidate) *PreferenceBlock {
	for _, r := range []*PreferenceRefusal{e.checkPlan(c), e.checkModel(c)} {
		if r != nil && r.Reason != RefusedUnknownModel {
			return r.Block
		}
	}
	return nil
}

// Usable is Check for several candidates at once. It returns those that may
// be chosen, in their order. When none may, the error is a *PreferenceError
// that says of each why.
func (e *EffectivePreferences) Usable(candidates []AgentCandidate) ([]AgentCandidate, error) {
	var out []AgentCandidate
	var refused []PreferenceRefusal
	for _, c := range candidates {
		if r := e.Check(c); r != nil {
			refused = append(refused, *r)
		} else {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, &PreferenceError{Refusals: refused}
	}
	return out, nil
}

// checkPlan refuses the subscription that pays for c.
func (e *EffectivePreferences) checkPlan(c AgentCandidate) *PreferenceRefusal {
	if c.Kind == transcript.AgentOpenCode && strings.TrimSpace(c.Model) == "" {
		// The provider of OpenCode's default model decides who pays.
		b := e.findBlock(func(b PreferenceBlock) bool {
			return b.Kind == BlockSubscription && slices.Contains(planKinds(*b.Plan), transcript.AgentOpenCode)
		})
		if b == nil {
			return nil
		}
		return &PreferenceRefusal{AgentCandidate: c, Reason: RefusedUnknownModel, Block: b, Message: fmt.Sprintf(
			"OpenCode's own default model decides which subscription pays, and %s is blocked %s", e.planLabel(*b.Plan), scopeWords(b.Scope))}
	}
	plan := c.plan()
	b := e.planBlock(plan)
	if b == nil {
		return nil
	}
	return &PreferenceRefusal{AgentCandidate: c, Reason: RefusedSubscription, Block: b,
		Message: fmt.Sprintf("%s is blocked %s", e.planLabel(plan), scopeWords(b.Scope))}
}

// checkModel refuses the model of c, whoever pays for it.
func (e *EffectivePreferences) checkModel(c AgentCandidate) *PreferenceRefusal {
	read := e.catalog.Read(c.Model)
	refuse := func(reason string, b *PreferenceBlock, message string) *PreferenceRefusal {
		return &PreferenceRefusal{AgentCandidate: c, Reason: reason, Block: b, Message: message + " " + scopeWords(b.Scope)}
	}
	if b := e.findBlock(func(b PreferenceBlock) bool { return b.Kind == BlockFamily && read.In(b.Family) }); b != nil {
		return refuse(RefusedFamily, b, modelcatalog.FamilyLabel(b.Family)+" is blocked")
	}
	if read.ID != "" {
		if b := e.findBlock(func(b PreferenceBlock) bool { return b.Kind == BlockModel && b.Model == read.ID }); b != nil {
			return refuse(RefusedModel, b, e.modelLabel(b.Model)+" is blocked")
		}
		return nil
	}
	// No one version: it is open whether a block applies.
	b := e.findBlock(func(b PreferenceBlock) bool {
		switch {
		case b.Kind == BlockSubscription:
			return false
		case len(read.Families) == 0:
			return mayDefaultTo(c, b.Family+b.Model)
		}
		blocked := e.catalog.Read(b.Model)
		return b.Kind == BlockModel && slices.ContainsFunc(read.Families, blocked.In)
	})
	switch {
	case b == nil:
		return nil
	case strings.TrimSpace(c.Model) == "":
		return refuse(RefusedUnknownModel, b, fmt.Sprintf("the %s agent's own default model is not known, and %s is blocked", c.Kind, e.blockLabel(*b)))
	}
	return refuse(RefusedUnknownModel, b, fmt.Sprintf("%s does not say which version would run, and %s is blocked",
		modelcatalog.ChoiceLabel(c.Model), e.blockLabel(*b)))
}

// mayDefaultTo reports whether a choice that says nothing about the model (the
// CLI's own default) could run the blocked family or version. Claude Code
// defaults to a Claude model and Codex never does; any other agent may
// default to anything.
func mayDefaultTo(c AgentCandidate, blocked string) bool {
	isClaude := strings.HasPrefix(blocked, "claude-")
	switch {
	case c.Kind == transcript.AgentClaude, strings.HasPrefix(c.Model, "claude-agent/"):
		return isClaude
	case c.Kind == transcript.AgentCodex:
		return !isClaude
	}
	return true
}

func (e *EffectivePreferences) modelLabel(id string) string {
	if m, ok := e.catalog.Identify(id); ok {
		return m.Label
	}
	return id
}

func (e *EffectivePreferences) blockLabel(b PreferenceBlock) string {
	switch b.Kind {
	case BlockSubscription:
		return e.planLabel(*b.Plan)
	case BlockFamily:
		return modelcatalog.FamilyLabel(b.Family)
	}
	return e.modelLabel(b.Model)
}

func (e *EffectivePreferences) planLabel(p model.UsagePlan) string {
	if p.Kind != transcript.AgentClaude {
		return "the " + planName(p.Kind, p.Account) + " subscription"
	}
	return fmt.Sprintf("the Claude account %q", nonEmpty(e.accountNames[p.Account], p.Account))
}

// scopeWords says where a block was set, after "is blocked".
func scopeWords(scope string) string {
	switch scope {
	case model.PreferenceProject:
		return "in your settings for this project"
	case model.PreferenceAgent:
		return "in your settings for this agent"
	}
	return "in your settings for all work"
}

// withoutBlocked keeps the models that no block names, and returns why each of
// the others in the family is left out.
func (e *EffectivePreferences) withoutBlocked(family AgentCandidate, models []AgentModelOption) ([]AgentModelOption, []PreferenceRefusal) {
	var kept []AgentModelOption
	var refused []PreferenceRefusal
	for _, m := range models {
		r := e.checkModel(AgentCandidate{Kind: family.Kind, Account: family.Account, Model: m.ID})
		if r == nil {
			kept = append(kept, m)
		} else if slices.ContainsFunc(modelFamilies([]AgentModelOption{m}), func(f AgentModelFamily) bool { return f.Choice == family.Model }) {
			refused = append(refused, *r)
		}
	}
	return kept, refused
}

// preferenceOwner is whose settings hold for work done for user, an account
// id (taskOwner, creatorOwner). Without accounts all work is the operator's.
// Once accounts exist, work of no account (the operator token's, a
// schedule's, a trigger's) has nobody's: the settings are personal, and no
// one of them is known to be meant.
func (o *Orchestrator) preferenceOwner(ctx context.Context, user string) (string, error) {
	if user != "" {
		return user, nil
	}
	total, _, err := o.st.CountUsers(ctx)
	if err != nil {
		return "", err
	}
	if total == 0 {
		return model.ActorOperator, nil
	}
	return "", nil
}

// agentPick is what new work would run with, where an agent named part of it.
type agentPick struct {
	AgentCandidate
	// namesModel says the agent named the model. One that came from the
	// parent task, a template, kept settings or an account's default was a
	// person's choice, and is only used to tell which subscription pays.
	namesModel bool
	// runnerID is the machine the work runs on. keepFamily is set where a
	// family cannot be settled yet: the machine is not known, or the choice is
	// stored for later runs.
	runnerID   string
	keepFamily bool
	// effort is the level the version a family becomes has to take.
	effort string
}

// checkAgentPick holds what an agent names for new work, in a subtask block or
// over the API, to the settings of the person it works for: that is no
// person's pick, so a blocked model or subscription is refused with a
// *PreferenceError. What a person picks passes. The subscription the agent's
// own task spends was chosen for it and is not refused again.
//
// It returns the model to store: a family with a blocked version becomes the
// newest version left, as it is now on the machine, and is refused where it
// has to stay a family.
func (o *Orchestrator) checkAgentPick(ctx context.Context, c Caller, projectID string, pick agentPick) (string, error) {
	if !c.Agent {
		return pick.Model, nil
	}
	owner, err := o.preferenceOwner(ctx, o.creatorOwner(ctx, c))
	if err != nil {
		return "", err
	}
	prefs, err := o.EffectivePreferences(ctx, owner, projectID, "")
	if err != nil {
		return "", err
	}
	if len(prefs.Blocks) == 0 {
		return pick.Model, nil
	}
	var own model.UsagePlan
	if c.TaskID != "" {
		task, err := o.st.GetTask(ctx, c.TaskID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		if task != nil {
			own.Kind, own.Account = planAccount(*task)
		}
	}
	if pick.plan() != own {
		if r := prefs.checkPlan(pick.AgentCandidate); r != nil {
			return "", refusedBy(*r)
		}
	}
	if !pick.namesModel {
		return pick.Model, nil
	}
	r := prefs.checkModel(pick.AgentCandidate)
	if r == nil {
		return pick.Model, nil
	}
	if r.Reason != RefusedUnknownModel || pick.keepFamily || !modelcatalog.IsFamily(pick.Model) {
		return "", refusedBy(*r)
	}
	menu, p, err := o.familyMenu(ctx, ModelRequest{Kind: pick.Kind, Account: pick.Account, RunnerID: pick.runnerID}, pick.Model)
	if err != nil {
		return "", err
	}
	resolved, err := o.pickVersion(ctx, p, menu, pick.AgentCandidate, pick.effort, prefs)
	if err != nil {
		return "", err
	}
	return resolved.ID, nil
}

// checkStoredAgentPick is checkAgentPick for a template, schedule or
// trigger an agent writes; stored is what it would hold. kind, account and mdl
// are what the request names, nil for a field it leaves out: with none of
// them, what a person stored stays.
func (o *Orchestrator) checkStoredAgentPick(ctx context.Context, c Caller, projectID string, stored AgentCandidate, kind, account, mdl *string) error {
	if !c.Agent || (kind == nil && account == nil && mdl == nil) {
		return nil
	}
	_, err := o.checkAgentPick(ctx, c, projectID, agentPick{
		AgentCandidate: stored, namesModel: mdl != nil && strings.TrimSpace(*mdl) != "", keepFamily: true,
	})
	return err
}

// storedAccount is the Claude account a schedule's or trigger's tasks take
// from its template or the settings it keeps (profile).
func storedAccount(kind string, tpl *model.Template, profile *model.AgentProfile) string {
	var layers []agentAccountLayer
	if tpl != nil {
		layers = append(layers, agentAccountLayer{kind: tpl.AgentKind, account: tpl.AgentAccount})
	}
	if profile != nil {
		layers = append(layers, agentAccountLayer{kind: profile.AgentKind, account: profile.AgentAccount})
	}
	return resolveAgentAccount(kind, nil, nil, layers...)
}

// PreferenceSubscription is a configured subscription on the settings page.
type PreferenceSubscription struct {
	model.UsagePlan
	Label string `json:"label"`
}

// ModelPreferencesView is GET /api/me/model-preferences: what a person set in
// each scope, and the subscriptions there are to set something for.
type ModelPreferencesView struct {
	Settings      []model.ModelPreferences `json:"settings"`
	Subscriptions []PreferenceSubscription `json:"subscriptions"`
}

var errPreferencesNeedPerson = humanGate("only a person reads and changes their own model preferences")

// ModelPreferences lists what owner set in every scope. The settings of a
// project that is deleted or that the reader cannot open are left out, and so
// are those of an agent that is not shared with them now: no work of theirs
// runs there.
func (o *Orchestrator) ModelPreferences(ctx context.Context, owner string, reader SourceReader) (*ModelPreferencesView, error) {
	if owner == "" {
		return nil, errPreferencesNeedPerson
	}
	settings, err := o.st.ListModelPreferences(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := &ModelPreferencesView{Settings: []model.ModelPreferences{}, Subscriptions: []PreferenceSubscription{}}
	for _, s := range settings {
		var err error
		switch s.Scope {
		case model.PreferenceProject:
			err = o.checkPreferenceProject(ctx, s.ID, reader)
		case model.PreferenceAgent:
			err = o.checkPreferenceAgent(ctx, owner, s.ID)
		}
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out.Settings = append(out.Settings, s)
	}
	plans, err := o.ListAgentBilling(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range plans {
		out.Subscriptions = append(out.Subscriptions, PreferenceSubscription{
			UsagePlan: model.UsagePlan{Kind: p.Kind, Account: p.Account}, Label: p.Label,
		})
	}
	return out, nil
}

func (o *Orchestrator) checkPreferenceProject(ctx context.Context, id string, reader SourceReader) error {
	if !reader.reaches(id) {
		return fmt.Errorf("%w: %s", ErrLinkNotFound, id)
	}
	if _, err := o.getProject(ctx, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrLinkNotFound, id)
		}
		return err
	}
	return nil
}

// checkPreferenceAgent refuses an agent the person cannot use now. For one
// that is shared with them they set their own, which its owner never sees.
func (o *Orchestrator) checkPreferenceAgent(ctx context.Context, person, id string) error {
	_, err := o.agentToPick(ctx, person, id)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: agent %s", ErrNotFound, id)
	}
	return err
}

// MyEffectivePreferences is EffectivePreferences for a person asking about
// their own settings, in a project they can open.
func (o *Orchestrator) MyEffectivePreferences(ctx context.Context, owner, projectID, agentID string, reader SourceReader) (*EffectivePreferences, error) {
	if owner == "" {
		return nil, errPreferencesNeedPerson
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if err := o.checkPreferenceProject(ctx, projectID, reader); err != nil {
			return nil, err
		}
	}
	return o.EffectivePreferences(ctx, owner, projectID, agentID)
}

// ErrModelPreferencesChanged reports an edit based on an older revision.
var ErrModelPreferencesChanged = errors.New("these preferences changed since you opened them: look at the latest before saving")

// SetModelPreferences replaces what owner set in one scope; in.Revision is
// the one the change is based on. A family and a model are stored in the
// spelling every platform is compared in. An entry that was there may stay
// when what it names is gone; a new one must exist.
func (o *Orchestrator) SetModelPreferences(ctx context.Context, owner string, in model.ModelPreferences, reader SourceReader) (*model.ModelPreferences, error) {
	if owner == "" {
		return nil, errPreferencesNeedPerson
	}
	in.ID = strings.TrimSpace(in.ID)
	switch in.Scope {
	case model.PreferenceEverywhere:
		if in.ID != "" {
			return nil, fmt.Errorf("%w: scope %s takes no scope_id", ErrInvalid, in.Scope)
		}
	case model.PreferenceProject, model.PreferenceAgent:
		if in.ID == "" {
			return nil, fmt.Errorf("%w: scope %s needs a scope_id", ErrInvalid, in.Scope)
		}
		if in.Scope == model.PreferenceProject {
			if err := o.checkPreferenceProject(ctx, in.ID, reader); err != nil {
				return nil, err
			}
		} else if err := o.checkPreferenceAgent(ctx, owner, in.ID); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: scope is %s, %s or %s", ErrInvalid,
			model.PreferenceEverywhere, model.PreferenceProject, model.PreferenceAgent)
	}
	stored, err := o.st.ListModelPreferences(ctx, owner)
	if err != nil {
		return nil, err
	}
	var known []model.UsagePlan
	for _, s := range stored {
		if s.PreferenceScope == in.PreferenceScope {
			known = append(append(known, s.Plans...), s.BlockedPlans...)
		}
	}
	if in.Plans, err = o.preferencePlans(ctx, in.Plans, known); err != nil {
		return nil, err
	}
	if in.BlockedPlans, err = o.preferencePlans(ctx, in.BlockedPlans, known); err != nil {
		return nil, err
	}
	if in.Families, err = preferenceNames(in.Families, familyKey); err != nil {
		return nil, err
	}
	if in.BlockedFamilies, err = preferenceNames(in.BlockedFamilies, familyKey); err != nil {
		return nil, err
	}
	if in.BlockedModels, err = preferenceNames(in.BlockedModels, o.modelKey); err != nil {
		return nil, err
	}
	saved, err := o.st.SetModelPreferences(ctx, owner, in)
	switch {
	case errors.Is(err, store.ErrModelPreferencesChanged):
		return nil, ErrModelPreferencesChanged
	case errors.Is(err, store.ErrNotFound):
		return nil, fmt.Errorf("%w: agent %s", ErrNotFound, in.ID)
	case err != nil:
		return nil, err
	}
	// Names nobody: every open page reads its settings again.
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	return &saved, nil
}

// preferencePlans checks a list of subscriptions and drops repeats. Nil stays
// nil. One in known may name what no longer exists.
func (o *Orchestrator) preferencePlans(ctx context.Context, in, known []model.UsagePlan) ([]model.UsagePlan, error) {
	if in == nil {
		return nil, nil
	}
	if len(in) > maxPreferenceEntries {
		return nil, fmt.Errorf("%w: at most %d subscriptions", ErrInvalid, maxPreferenceEntries)
	}
	out := []model.UsagePlan{}
	for _, p := range in {
		if !slices.Contains(known, p) {
			kind, account, _, err := o.payingPlan(ctx, p.Kind, p.Account)
			if err != nil {
				return nil, err
			}
			p = model.UsagePlan{Kind: kind, Account: account}
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func preferenceNames(in []string, key func(string) (string, error)) ([]string, error) {
	if in == nil {
		return nil, nil
	}
	if len(in) > maxPreferenceEntries {
		return nil, fmt.Errorf("%w: at most %d models or families", ErrInvalid, maxPreferenceEntries)
	}
	out := []string{}
	for _, raw := range in {
		name, err := key(strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func familyKey(s string) (string, error) {
	if !modelcatalog.ValidFamily(s) {
		return "", fmt.Errorf("%w: %q is not a model family, such as claude-opus", ErrInvalid, s)
	}
	return s, nil
}

// modelKey is how a block names an exact model (modelcatalog.Reading.ID).
func (o *Orchestrator) modelKey(s string) (string, error) {
	if agentModelRE.MatchString(s) {
		if id := o.catalog().Read(s).ID; id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("%w: %q is not one exact model; block a family to block all its versions", ErrInvalid, s)
}

// markBlocked says of each model and family of a menu which block of the
// owner names it. It works on copies: the menu is cached for everyone.
func (o *Orchestrator) markBlocked(ctx context.Context, owner, projectID, account string, menu *AgentModels) error {
	prefs, err := o.EffectivePreferences(ctx, owner, projectID, "")
	if err != nil {
		return err
	}
	// The menu's own subscription is one mark, not one on every model: only a
	// model that another subscription pays for is marked with that one.
	if own := prefs.checkPlan(AgentCandidate{Kind: menu.Kind, Account: account}); own != nil {
		menu.Blocked = own.Block
	}
	block := func(id string) *PreferenceBlock {
		c := AgentCandidate{Kind: menu.Kind, Account: account, Model: id}
		if r := prefs.checkPlan(c); r != nil && r.Block != nil && (menu.Blocked == nil || *r.Block.Plan != *menu.Blocked.Plan) {
			return r.Block
		}
		if r := prefs.checkModel(c); r != nil && r.Reason != RefusedUnknownModel {
			return r.Block
		}
		return nil
	}
	menu.Models, menu.Families = slices.Clone(menu.Models), slices.Clone(menu.Families)
	for i := range menu.Models {
		menu.Models[i].Blocked = block(menu.Models[i].ID)
	}
	for i := range menu.Families {
		// A run takes the newest version, blocked or not: it is what a
		// person picks with the family.
		if menu.Families[i].Blocked = block(menu.Families[i].Choice); menu.Families[i].Blocked == nil {
			menu.Families[i].Blocked = block(menu.Families[i].Model)
		}
	}
	return nil
}
