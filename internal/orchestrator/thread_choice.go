package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Which account, model and effort an Agent thread runs on: a Claude account,
// or Codex on its ChatGPT plan where a person chose that (codexChatRun).
//
// A thread's own choice wins over the default of the agent it is with. With
// neither, a turn runs on the default Claude account and Claude Code's own
// default model; when the person's blocks forbid that, on what is left of
// the families and accounts they prefer (automaticChat).
//
// chatRunFor settles it for every turn, report job and scheduled run, right
// before it is admitted, and checks it again: the account still exists, the
// person may use it, nothing of it is blocked and the account still offers
// the model. A choice that fails a check refuses the turn and says why. It
// is never answered by another account or model: only the person, or nobody
// having chosen anything, changes what a thread runs on.
//
// The default of an agent somebody else shares is their offer, no more. It
// runs with this person's access, sign-in rules and blocks, and where those
// refuse it they are asked to pick; its owner is not told what they picked.

// chatRun is what one turn or report job runs on, settled when it starts.
type chatRun struct {
	// account is a Claude account, or codexChatAccount.
	account model.ClaudeAccount
	// model is an exact id, or empty for Claude Code's own default.
	model, effort string
	// billing is the mode it is billed under, settled with the budget check
	// (checkChatBudget); empty when the account has none.
	billing string
	// ran is what is recorded with the reply. Only the goroutine that runs
	// the step changes it.
	ran model.ChatRun
}

func newChatRun(account model.ClaudeAccount, mdl, effort string) *chatRun {
	return chatRunOn(transcript.AgentClaude, account, mdl, effort)
}

// newCodexRun is a run on the one sign-in Codex has.
func newCodexRun(mdl, effort string) *chatRun {
	return chatRunOn(transcript.AgentCodex, codexChatAccount(), mdl, effort)
}

func chatRunOn(kind string, account model.ClaudeAccount, mdl, effort string) *chatRun {
	return &chatRun{account: account, model: mdl, effort: effort, ran: model.ChatRun{
		Kind: kind, Account: account.ID, AccountLabel: account.Label, Model: mdl, Effort: effort,
	}}
}

// codexChatAccount is Codex's sign-in, named as Work's usage plans are. It
// has no id: there is one.
func codexChatAccount() model.ClaudeAccount {
	return model.ClaudeAccount{Label: planName(transcript.AgentCodex, "")}
}

// kind is the agent CLI that writes the reply.
func (r *chatRun) kind() string { return r.ran.Kind }

// familyPrefix is what the families of its models start with in the catalog.
func (r *chatRun) familyPrefix() string {
	if r.kind() == transcript.AgentCodex {
		return "gpt-"
	}
	return "claude-"
}

// record is a copy of ran to store; nil when nothing was settled.
func (r *chatRun) record() *model.ChatRun {
	if r == nil {
		return nil
	}
	ran := r.ran
	return &ran
}

// task is the run as the Work code that looks up sign-ins and plan usage
// reads it.
func (r *chatRun) task() model.Task {
	return model.Task{AgentKind: r.kind(), AgentAccount: normalizeAgentAccountID(r.account.ID),
		AgentConfigDir: r.account.ConfigDir, AgentModel: r.model, AgentEffort: r.effort}
}

// timeout is how long the run may take: more thinking takes longer.
func (r *chatRun) timeout() time.Duration {
	switch r.effort {
	case "xhigh", "max":
		return 4 * threadTurnTimeout
	case "high":
		return 2 * threadTurnTimeout
	}
	return threadTurnTimeout
}

type chatRunKey struct{}

// chatRunFrom is the run ctx carries, else the default account and model.
func chatRunFrom(ctx context.Context) *chatRun {
	if r, ok := ctx.Value(chatRunKey{}).(*chatRun); ok && r != nil {
		return r
	}
	return newChatRun(defaultClaudeAccount(), "", "")
}

// ChatChoiceError refuses a turn, a report or a saved choice whose account
// or model cannot be used. Code is one of the model.AgentSkip constants for
// it, which a skipped schedule run records too. A block is a
// *PreferenceError instead.
type ChatChoiceError struct{ Code, Message string }

func (e *ChatChoiceError) Error() string { return e.Message }
func (e *ChatChoiceError) Unwrap() error { return ErrConflict }

// chatSkip is the reason a schedule run is skipped for when err refused what
// its thread runs on, or empty for another error.
func chatSkip(err error) string {
	var choice *ChatChoiceError
	if errors.As(err, &choice) {
		return choice.Code
	}
	var blocked *PreferenceError
	if !errors.As(err, &blocked) {
		return ""
	}
	if len(blocked.Refusals) == 0 || blocked.Refusals[0].Reason == RefusedSubscription {
		return model.AgentSkipBlocked
	}
	return model.AgentSkipModelBlocked
}

// chatPick is what a turn is about to run on, or why it cannot. It is
// settled before the admission lock, since it may ask which models an
// account offers, and refused only when the turn is admitted (reserveTurn):
// a repeated request is still answered with the turn it made.
type chatPick struct {
	run *chatRun
	err error
}

// chatPlace is whose chat it is and with which agent: what the checks of a
// choice depend on.
type chatPlace struct {
	prefs *EffectivePreferences
	// mayUse reports whether Work lets the person use an account of an agent
	// kind: a Claude account, or Codex ("").
	mayUse func(kind, account string) bool
}

func (o *Orchestrator) chatPlaceOf(ctx context.Context, owner, agentID string) (chatPlace, error) {
	prefs, err := o.EffectivePreferences(ctx, owner, "", agentID)
	if err != nil {
		return chatPlace{}, err
	}
	mayUse, err := o.workAccounts(ctx, owner)
	return chatPlace{prefs: prefs, mayUse: mayUse}, err
}

// workAccounts says which accounts Work lets owner use. What limits them
// there is a project's policy. Someone who reaches every project may also
// start unfiled work, which has no policy; someone limited to some projects
// may use what a project they work in allows. Without such a project no
// policy speaks for them, and they keep the default Claude account chat
// always ran on.
func (o *Orchestrator) workAccounts(ctx context.Context, owner string) (func(kind, account string) bool, error) {
	every := func(string, string) bool { return true }
	if owner == model.ActorOperator {
		return every, nil
	}
	u, err := o.st.GetUser(ctx, owner)
	if err != nil {
		return nil, err
	}
	if !limitedAccount(u.User) {
		return every, nil
	}
	works, everyClaude, codex, allowed := false, false, false, map[string]bool{}
	for _, g := range u.Projects {
		if !accountWrites(u.User, g.ProjectID) {
			continue
		}
		p, err := o.getProject(ctx, g.ProjectID)
		if errors.Is(err, ErrNotFound) || err == nil && p.Archived {
			continue
		}
		if err != nil {
			return nil, err
		}
		works = true
		policy, err := o.switchProjectPolicy(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		allows := func(kind string) bool {
			return policy.AllowedAgentKinds == nil || slices.Contains(policy.AllowedAgentKinds, kind)
		}
		codex = codex || allows(transcript.AgentCodex)
		switch {
		case !allows(transcript.AgentClaude):
		case policy.AllowedClaudeAccounts == nil:
			everyClaude = true
		default:
			for _, id := range policy.AllowedClaudeAccounts {
				allowed[id] = true
			}
		}
	}
	if !works {
		allowed[DefaultClaudeAccountID] = true
	}
	return func(kind, account string) bool {
		if kind == transcript.AgentCodex {
			return codex
		}
		return everyClaude || allowed[account]
	}, nil
}

// chatRunFor settles what the next turn, report job or scheduled run of the
// owner's thread runs on. A thread whose agent they cannot use now has no
// run, also with a choice of its own.
func (o *Orchestrator) chatRunFor(ctx context.Context, owner, id string) chatPick {
	run, err := func() (*chatRun, error) {
		t, err := o.st.GetThreadSummary(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		def, err := o.agentDefault(ctx, owner, t.AgentID)
		if err != nil {
			return nil, err
		}
		place, err := o.chatPlaceOf(ctx, owner, t.AgentID)
		if err != nil {
			return nil, err
		}
		if !t.Choice.IsZero() {
			return o.resolveChat(ctx, place, t.Choice)
		}
		return o.resolveDefault(ctx, place, def)
	}()
	return chatPick{run: run, err: err}
}

// chatDefault is what an agent's threads start from. offered: somebody else
// chose it, for an agent they share.
type chatDefault struct {
	model.ChatChoice
	offered bool
}

// agentDefault is the default of an agent for a person who may use it; "" is
// the built-in one, whose default each person sets for themselves.
func (o *Orchestrator) agentDefault(ctx context.Context, person, agentID string) (chatDefault, error) {
	if agentID == "" {
		b, err := o.st.BuiltinAgent(ctx, person)
		return chatDefault{ChatChoice: b.Choice}, err
	}
	a, err := o.agentFor(ctx, person, agentID)
	if err != nil {
		return chatDefault{}, err
	}
	return chatDefault{a.Chat, a.OwnerID != person}, nil
}

// resolveDefault is resolveChat for an agent's default. One that somebody
// else chose never makes this person spend money per turn, unless they would
// without it: on the default account. Nor does it send what they write to
// OpenAI: only they choose Codex.
func (o *Orchestrator) resolveDefault(ctx context.Context, place chatPlace, def chatDefault) (*chatRun, error) {
	if def.offered && def.Kind == transcript.AgentCodex {
		return nil, errCodexNotChosen
	}
	run, err := o.resolveChat(ctx, place, def.ChatChoice)
	if err != nil || !def.offered || def.IsZero() || run.account.Default {
		return run, err
	}
	pays, err := o.paysPerTurn(ctx, run.kind(), run.account.ID)
	if err != nil {
		return nil, err
	}
	if pays {
		return nil, &ChatChoiceError{model.AgentSkipAccountPerTurn,
			fmt.Sprintf("this agent starts on the Claude account %q, which costs money per turn: choose it yourself, or another", run.account.Label)}
	}
	return run, nil
}

// resolveChat turns a choice into what runs now, or says why it cannot.
func (o *Orchestrator) resolveChat(ctx context.Context, place chatPlace, choice model.ChatChoice) (*chatRun, error) {
	if choice.IsZero() {
		return o.automaticChat(ctx, place)
	}
	switch choice.Kind {
	case transcript.AgentClaude:
	case transcript.AgentCodex:
		return o.resolveCodexChat(ctx, place, choice.Model, choice.Effort)
	default:
		return nil, errChatKind(choice.Kind)
	}
	account, err := o.claudeAccount(ctx, choice.Account)
	if errors.Is(err, ErrInvalid) {
		return nil, &ChatChoiceError{model.AgentSkipAccountRemoved, "the Claude account chosen here is removed: choose another"}
	}
	if err != nil {
		return nil, err
	}
	if !o.conf().AllowedAgent(transcript.AgentClaude) {
		return newChatRun(account, "", choice.Effort), nil // the step says that Claude is off
	}
	if !place.mayUse(transcript.AgentClaude, account.ID) {
		return nil, accountNotAllowed(account)
	}
	return o.resolveChatOn(ctx, place, account, choice.Model, choice.Effort)
}

func errChatKind(kind string) error {
	return fmt.Errorf("%w: agent chat runs on claude or codex, not %q", ErrInvalid, kind)
}

func accountNotAllowed(account model.ClaudeAccount) error {
	return &ChatChoiceError{model.AgentSkipAccountNotAllowed,
		fmt.Sprintf("no project you work in allows the Claude account %q: choose another", account.Label)}
}

// resolveChatOn settles a model choice on one Claude account.
func (o *Orchestrator) resolveChatOn(ctx context.Context, place chatPlace, account model.ClaudeAccount, mdl, effort string) (*chatRun, error) {
	resolved, err := o.ResolveModel(ctx, ModelRequest{Kind: transcript.AgentClaude, Account: account.ID,
		Model: mdl, Effort: effort, Preferences: place.prefs})
	var blocked *PreferenceError
	if errors.Is(err, ErrConflict) && !errors.As(err, &blocked) {
		return nil, o.modelGone(fmt.Sprintf("the Claude account %q", account.Label), mdl)
	}
	if err != nil {
		return nil, err
	}
	if resolved.Choice == "" && mdl != "" && !slices.ContainsFunc(o.chatModels(ctx, account).Models, func(m AgentModelOption) bool { return m.ID == resolved.ID }) {
		return nil, o.modelGone(fmt.Sprintf("the Claude account %q", account.Label), mdl)
	}
	return newChatRun(account, resolved.ID, effort), nil
}

func (o *Orchestrator) modelGone(where, mdl string) error {
	what := mdl
	if c, ok := modelcatalog.ParseChoice(mdl); ok {
		what = "any version of " + modelcatalog.FamilyLabel(c.Family)
	} else if m, ok := o.catalog().Identify(mdl); ok {
		what = m.Label
	}
	return &ChatChoiceError{model.AgentSkipModelGone,
		fmt.Sprintf("%s does not offer %s: choose another model", where, what)}
}

// chatModels are the Claude models an account offers, as a run in Work would
// find them. Another provider's models that Claude Code can run there are
// left out: chat holds no sign-in for them.
func (o *Orchestrator) chatModels(ctx context.Context, account model.ClaudeAccount) AgentModels {
	h := o.localHost()
	out := o.claudeModelsOn(ctx, modelPlace{h: h, kind: transcript.AgentClaude,
		claudeDir: o.claudeSettingsDirOn(ctx, h, account.ID, account.ConfigDir)})
	out.Families = modelFamilies(out.Models)
	return out
}

// automaticFamilies is the order chat tries families in for a person who
// prefers none: the middle of the range first, so that a block never moves
// someone to a costlier model than they had. Others follow as listed.
var automaticFamilies = []string{"claude-sonnet", "claude-opus", "claude-haiku"}

// automaticChat is what a thread runs on when neither it nor its agent has
// a choice, and never Codex: the default account and Claude Code's own
// default model, unless a block of the person or their projects' policies
// rule that out. Then it is the first of their preferred accounts and
// families that is left. An account that costs money per turn is never taken
// this way, unless it is the default one.
func (o *Orchestrator) automaticChat(ctx context.Context, place chatPlace) (*chatRun, error) {
	def := defaultClaudeAccount()
	if !o.conf().AllowedAgent(transcript.AgentClaude) {
		return newChatRun(def, "", ""), nil
	}
	candidate := func(id, mdl string) AgentCandidate {
		return AgentCandidate{Kind: transcript.AgentClaude, Account: id, Model: mdl}
	}
	mayUse := func(id string) bool { return place.mayUse(transcript.AgentClaude, id) }
	if mayUse(def.ID) && place.prefs.Check(candidate(def.ID, "")) == nil {
		return newChatRun(def, "", ""), nil
	}
	accounts, err := o.preferredAccounts(ctx, place.prefs)
	if err != nil {
		return nil, err
	}
	var refused []PreferenceRefusal
	var denied error
	for _, account := range accounts {
		if !mayUse(account.ID) {
			denied = accountNotAllowed(account)
			continue
		}
		c := candidate(account.ID, "")
		if r := place.prefs.checkPlan(c); r != nil {
			refused = append(refused, *r)
			continue
		}
		if !account.Default {
			pays, err := o.paysPerTurn(ctx, transcript.AgentClaude, account.ID)
			if err != nil {
				return nil, err
			}
			if pays {
				refused = append(refused, PreferenceRefusal{AgentCandidate: c, Reason: RefusedCost,
					Message: fmt.Sprintf("the Claude account %q costs money per turn, so it is only used where you choose it", account.Label)})
				continue
			}
		}
		for _, mdl := range o.preferredModels(ctx, place.prefs, account) {
			run, err := o.resolveChatOn(ctx, place, account, mdl, "")
			var blocked *PreferenceError
			var gone *ChatChoiceError
			switch {
			case err == nil:
				return run, nil
			case errors.As(err, &blocked):
				refused = append(refused, blocked.Refusals...)
			case !errors.As(err, &gone):
				return nil, err
			}
		}
	}
	if len(refused) == 0 && denied != nil {
		return nil, denied
	}
	return nil, &PreferenceError{Refusals: refused}
}

// RefusedCost: the candidate costs money per turn, and nobody chose it.
const RefusedCost = "costs_per_turn"

// preferredAccounts are the Claude accounts in the order to try them: the
// person's order, then the default one, then the others.
func (o *Orchestrator) preferredAccounts(ctx context.Context, prefs *EffectivePreferences) ([]model.ClaudeAccount, error) {
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		return nil, err
	}
	rank := func(a model.ClaudeAccount) int {
		i := slices.Index(prefs.Plans, model.UsagePlan{Kind: transcript.AgentClaude, Account: a.ID})
		if i < 0 {
			return len(prefs.Plans)
		}
		return i
	}
	slices.SortStableFunc(accounts, func(a, b model.ClaudeAccount) int { return rank(a) - rank(b) })
	return accounts, nil
}

// preferredModels are the model choices to try on an account: the person's
// families, else Claude Code's own default, then every other family.
func (o *Orchestrator) preferredModels(ctx context.Context, prefs *EffectivePreferences, account model.ClaudeAccount) []string {
	var out []string
	add := func(family string) {
		c := modelcatalog.Choice{Family: family}.String()
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	for _, f := range prefs.Families {
		if strings.HasPrefix(f, "claude-") {
			add(f)
		}
	}
	if len(out) == 0 {
		out = append(out, "")
	}
	for _, f := range automaticFamilies {
		add(f)
	}
	for _, f := range o.chatModels(ctx, account).Families {
		if c, ok := modelcatalog.ParseChoice(f.Choice); ok {
			add(c.Family)
		}
	}
	return out
}

// paysPerTurn reports whether a turn on an account costs money: it signs in
// with an API key, or a person said an API key pays for it.
func (o *Orchestrator) paysPerTurn(ctx context.Context, kind, account string) (bool, error) {
	l, err := o.st.GetAgentLogin(ctx, kind, account)
	if err == nil && l.Method == model.LoginAPIKey {
		return true, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	billing, err := o.st.AgentBilling(ctx, kind, account)
	return billing == model.BillingAPIKey, err
}

// checkChatChoice normalizes a choice someone saves for a thread or an agent
// and refuses one that cannot be used now. The zero value clears a choice.
func (o *Orchestrator) checkChatChoice(ctx context.Context, owner, agentID string, c model.ChatChoice) (model.ChatChoice, error) {
	c.Kind, c.Account = strings.TrimSpace(c.Kind), strings.TrimSpace(c.Account)
	var err error
	if c.Kind == "" {
		if !c.IsZero() {
			return c, fmt.Errorf("%w: choice needs a kind; an empty choice clears it", ErrInvalid)
		}
		return c, nil
	}
	if c.Kind != transcript.AgentClaude && c.Kind != transcript.AgentCodex {
		return c, errChatKind(c.Kind)
	}
	if c.Model, c.Effort, err = normalizeAgentModel(c.Kind, c.Model, c.Effort); err != nil {
		return c, err
	}
	switch {
	case c.Kind == transcript.AgentCodex && c.Account != "":
		return c, fmt.Errorf("%w: codex has one sign-in: leave account empty", ErrInvalid)
	case c.Kind == transcript.AgentCodex && c.Effort != "" && !slices.Contains(claudeEfforts, c.Effort):
		return c, fmt.Errorf("%w: agent chat runs Codex at %s, not %q", ErrInvalid, strings.Join(claudeEfforts, ", "), c.Effort)
	case c.Kind == transcript.AgentClaude && c.Account == "":
		c.Account = DefaultClaudeAccountID
	}
	place, err := o.chatPlaceOf(ctx, owner, agentID)
	if err != nil {
		return c, err
	}
	_, err = o.resolveChat(ctx, place, c)
	return c, err
}

// checkAgentChoice is checkChatChoice for an agent's default, in place; nil
// changes nothing.
func (o *Orchestrator) checkAgentChoice(ctx context.Context, owner, agentID string, c *model.ChatChoice) error {
	if c == nil {
		return nil
	}
	checked, err := o.checkChatChoice(ctx, owner, agentID, *c)
	if err == nil {
		*c = checked
	}
	return err
}

// --- what a person can choose -------------------------------------------------

// ChatChoices is GET /api/thread-agents/{agent}/choices: what the threads of
// an agent can run on, for the person who asks.
type ChatChoices struct {
	// Accounts leaves out what the person may not use or blocked, and of each
	// account the models they blocked: chat never offers those. Codex is one
	// of them where it is installed and turned on.
	Accounts []ChatAccount `json:"accounts"`
	// Efforts are those of a Claude account; another says its own.
	Efforts []string `json:"efforts"`
	// Automatic is what runs when nothing is chosen, Default what the
	// agent's threads start from, and Thread what the thread that was asked
	// for runs on next.
	Automatic ChatOutcome  `json:"automatic"`
	Default   ChatOutcome  `json:"default"`
	Thread    *ChatOutcome `json:"thread,omitempty"`
}

// ChatAccount is a Claude account chat can run on, or Codex.
type ChatAccount struct {
	Kind    string `json:"kind"`
	Account string `json:"account"` // empty for Codex, which has one sign-in
	Label   string `json:"label"`
	// SignedIn is false when a turn would fail until someone signs in.
	SignedIn bool `json:"signed_in"`
	// PerTurn: an API key pays, so every turn costs money.
	PerTurn bool `json:"per_turn"`
	// BudgetReached: a spend limit refuses every turn on it for now.
	BudgetReached bool `json:"budget_reached"`
	// Unavailable is why no turn can run on it on this server ("platform"),
	// whoever chooses it. It then lists no models.
	Unavailable string `json:"unavailable,omitempty"`
	// Efforts are the levels a turn without a model can have.
	Efforts []string `json:"efforts"`
	// The room for a turn without a model, for which any full limit counts.
	ChatRoom
	Families []ChatFamily `json:"families"`
	Models   []ChatModel  `json:"models"`
}

// ChatRoom is whether an account's plan has room for a turn on one model, as
// checkTurnLimit will judge it: a limit of another line of models does not
// count.
type ChatRoom struct {
	Full bool `json:"full"`
	// ResetsAt is when it has room again, if known.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
}

// ChatFamily is a family to choose, with the version it means now.
type ChatFamily struct {
	Choice  string `json:"choice"`
	Label   string `json:"label"`
	Version string `json:"version"`
	// Efforts are the levels it takes, where models differ in that; nil says
	// that they are the account's.
	Efforts []string `json:"efforts,omitzero"`
	ChatRoom
}

// ChatModel is one version to pin.
type ChatModel struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Efforts []string `json:"efforts,omitzero"` // as ChatFamily.Efforts
	ChatRoom
}

// ChatOutcome is what a choice comes to now.
type ChatOutcome struct {
	// Run is what would run. It is absent when the choice cannot be used.
	Run     *model.ChatRun `json:"run,omitempty"`
	PerTurn bool           `json:"per_turn,omitempty"`
	// Problem is why a turn would be refused.
	Problem *ChatProblem `json:"problem,omitempty"`
}

// ChatProblem is a code (as a skipped schedule run records it) and its words.
type ChatProblem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ChatChoices answers what the owner's threads with an agent can run on; ""
// is the built-in one. threadID, unless empty, is a thread with that agent.
func (o *Orchestrator) ChatChoices(ctx context.Context, owner, agentID, threadID string) (*ChatChoices, error) {
	def, err := o.agentDefault(ctx, owner, agentID)
	if errors.Is(err, ErrAgentUnavailable) {
		return nil, store.ErrNotFound // as agentToPick
	}
	if err != nil {
		return nil, err
	}
	var own *model.ChatChoice
	if threadID != "" {
		t, err := o.st.GetThreadSummary(ctx, owner, threadID)
		if err != nil {
			return nil, err
		}
		if t.AgentID != agentID {
			return nil, fmt.Errorf("%w: the thread is with another agent", ErrInvalid)
		}
		own = &t.Choice
	}
	place, err := o.chatPlaceOf(ctx, owner, agentID)
	if err != nil {
		return nil, err
	}
	out := &ChatChoices{Accounts: []ChatAccount{}, Efforts: slices.Clone(claudeEfforts)}
	run, err := o.automaticChat(ctx, place)
	if out.Automatic, err = o.chatOutcome(ctx, run, err); err != nil {
		return nil, err
	}
	run, err = o.resolveDefault(ctx, place, def)
	if out.Default, err = o.chatOutcome(ctx, run, err); err != nil {
		return nil, err
	}
	if own != nil {
		next := out.Default
		if !own.IsZero() {
			run, err = o.resolveChat(ctx, place, *own)
			if next, err = o.chatOutcome(ctx, run, err); err != nil {
				return nil, err
			}
		}
		out.Thread = &next
	}
	snap, ok := o.usageSnapshotFor(ctx, "")
	now := time.Now()
	spend, err := o.platformSpend(ctx, now, false)
	if err != nil {
		return nil, err
	}
	// add offers an account with what is left of its models.
	add := func(kind string, a model.ClaudeAccount, entry ChatAccount, models []AgentModelOption) error {
		c := AgentCandidate{Kind: kind, Account: a.ID}
		room := func(mdl string) ChatRoom {
			hold := assessUsage(chatRunOn(kind, a, mdl, "").task(), snap, ok, now).hold
			if hold == nil {
				return ChatRoom{}
			}
			return ChatRoom{Full: true, ResetsAt: hold.ResetsAt}
		}
		entry.Kind, entry.Account, entry.Label, entry.ChatRoom = kind, a.ID, a.Label, room("")
		entry.Families, entry.Models = []ChatFamily{}, []ChatModel{}
		billing, err := o.chatBilling(ctx, kind, a.ID)
		if err != nil {
			return err
		}
		entry.PerTurn = billing == model.BillingAPIKey
		entry.BudgetReached = model.BillingCounted(billing) && platformCostHold(spend, model.Task{}, func() bool { return false }, now) != nil
		efforts := map[string][]string{}
		for _, m := range models {
			if c.Model = m.ID; place.prefs.checkModel(c) == nil {
				entry.Models = append(entry.Models, ChatModel{ID: m.ID, Label: m.Label, Efforts: m.Efforts, ChatRoom: room(m.ID)})
				efforts[m.ID] = m.Efforts
			}
		}
		// Of the versions that are left: a family passes over a blocked one.
		kept, _ := place.prefs.withoutBlocked(c, models)
		for _, f := range modelFamilies(kept) {
			entry.Families = append(entry.Families, ChatFamily{Choice: f.Choice, Label: f.Label, Version: f.Version, Efforts: efforts[f.Model], ChatRoom: room(f.Model)})
		}
		out.Accounts = append(out.Accounts, entry)
		return nil
	}
	allowed := func(kind, account string) bool {
		return place.mayUse(kind, account) && place.prefs.checkPlan(AgentCandidate{Kind: kind, Account: account}) == nil
	}
	if o.conf().AllowedAgent(transcript.AgentClaude) {
		accounts, err := o.ClaudeAccountConfigs(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range accounts {
			if !allowed(transcript.AgentClaude, a.ID) {
				continue
			}
			models := slices.Clone(o.chatModels(ctx, a).Models)
			for i := range models {
				models[i].Efforts = nil // the same for each: ChatAccount.Efforts
			}
			if err := add(transcript.AgentClaude, a, ChatAccount{SignedIn: o.chatSignedIn(ctx, a), Efforts: slices.Clone(claudeEfforts)}, models); err != nil {
				return nil, err
			}
		}
	}
	if o.codexChatOffered() && allowed(transcript.AgentCodex, "") {
		entry, models, err := o.codexChatEntry(ctx, spend)
		if err != nil {
			return nil, err
		}
		if err := add(transcript.AgentCodex, codexChatAccount(), entry, models); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// chatOutcome is what a choice came to for a person to read: a refusal is an
// answer.
func (o *Orchestrator) chatOutcome(ctx context.Context, run *chatRun, err error) (ChatOutcome, error) {
	if code := chatSkip(err); code != "" {
		return ChatOutcome{Problem: &ChatProblem{Code: code, Message: err.Error()}}, nil
	}
	if err != nil {
		return ChatOutcome{}, err
	}
	pays, err := o.paysPerTurn(ctx, run.kind(), run.account.ID)
	return ChatOutcome{Run: run.record(), PerTurn: pays}, err
}
