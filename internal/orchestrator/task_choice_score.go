package orchestrator

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The choice itself: chooseModel turns a snapshot into an answer and reads
// nothing else, no clock, database or network. task_choice.go takes the
// snapshot. The order it decides in can be told in one sentence:
//
//	of what can and may run and suits the difficulty, a subscription with
//	room goes before one near its limit; among those the person's order of
//	families, then of subscriptions; then the most room.

const (
	// closeToLimit is the percentage left of a plan limit, after the work
	// already open on it, at which a subscription counts as nearly used up:
	// it then loses from one with room, also when the person prefers it.
	closeToLimit = 20.0
	// openTaskShort and openTaskLong are how much of a limit one open task is
	// expected to use still, in percent: of a limit of a few hours, and of a
	// longer one. They are estimates, so on their own they only order the
	// subscriptions (HeadroomCrowded), and never refuse one.
	openTaskShort = 10.0
	openTaskLong  = 2.0
	// resetsSoon is how long before its reset a limit starts to weigh less,
	// down to nothing at the reset.
	resetsSoon = time.Hour
)

// choiceOption is one model that one agent offers on one machine.
type choiceOption struct {
	AgentCandidate
	// Machine is the runner, empty for this server.
	Machine string
	Label   string
	// Key is the version as a block names it (AgentModelOption.Key); Line and
	// Version place it in the difficulty table (modelLine).
	Key, Line, Version string
	// Family is set when a choice of the family's newest version can be
	// stored (AgentModelOption.Family); a Line can be without.
	Family string
	// Efforts are the levels the model takes; empty when it takes none.
	Efforts []string
	// Hold is the spend limit that would hold the task.
	Hold *model.QueueHold
	// Unheld: the task may only read, and this cannot be held to that.
	Unheld bool
}

// planAt is a subscription as one machine is signed in to it.
type planAt struct {
	Machine string
	Plan    model.UsagePlan
}

func (o choiceOption) planAt() planAt { return planAt{Machine: o.Machine, Plan: o.plan()} }

// choicePlan is what is known about a subscription.
type choicePlan struct {
	Label string
	// Usage is its last reading; Known is false when there is none, or it is
	// too old to go by.
	Usage limits.Provider
	Known bool
	// Billing is its billing mode, empty when nobody set one.
	Billing string
	// ExtraUsage: the project allows its extra usage.
	ExtraUsage bool
	// SignedOut: no sign-in for it was found on the machine.
	SignedOut bool
	// Open are the tasks that are running or queued on it.
	Open []model.Task
}

// choiceSnapshot is everything a choice rests on, at one moment.
type choiceSnapshot struct {
	Now     time.Time
	Request ChoiceRequest
	Options []choiceOption
	Plans   map[planAt]choicePlan
	// Preferences are the person's, with the project's policy.
	Preferences *EffectivePreferences
	// APIKeys: the project allows work billed by API key.
	APIKeys bool

	// place is where the task runs, for its reservation (settleChoice).
	place placement
	// unheld says which agents of this installation cannot be held to
	// reading, for a request that needs it (ChoiceRequest.ReadOnly).
	unheld []string
	// spared are the labels of the subscriptions the last choice passed over
	// for ChoiceRequest.KeepFree.
	spared []string
}

// planRoom is what a subscription has left for one model.
type planRoom struct {
	// state is one of the model.Headroom constants.
	state string
	// limit is the tightest limit, and left what is expected to be left of
	// it: less the open work, and weighed by its reset.
	limit *model.TaskChoiceLimit
	left  float64
	open  int
	// resetsAt is when a used-up subscription has room again, when known.
	resetsAt *time.Time
}

// scoredOption is an option that may run and suits the work.
type scoredOption struct {
	choiceOption
	fit    modelFit
	effort string
	room   planRoom
}

// leftOut collects why options fell away, for the answer when none is left.
type leftOut struct {
	refusals []PreferenceRefusal
	hold     *model.QueueHold
	reasons  []string
}

func (l *leftOut) because(format string, args ...any) {
	if msg := fmt.Sprintf(format, args...); !slices.Contains(l.reasons, msg) {
		l.reasons = append(l.reasons, msg)
	}
}

// chooseModel decides. The error is a *ChoiceError when nothing suited has
// room or nothing suits, a *PreferenceError when blocks or the project's
// policy leave nothing, a *ProjectCostError when a spend limit does, and
// ErrInvalid for a name that is not offered. errKeptFree when only
// subscriptions are left that the person keeps for themselves.
func chooseModel(s *choiceSnapshot) (*model.TaskChoice, error) {
	level, ok := difficultyFits[s.Request.Difficulty]
	if !ok {
		return nil, fmt.Errorf("%w: difficulty must be one of %s", ErrInvalid, strings.Join(model.Difficulties(), ", "))
	}
	named := s.Request.Named
	options, err := s.onNamedPlan()
	if err != nil {
		return nil, err
	}
	var out leftOut
	var suited []scoredOption
	if named.Model != "" {
		var suffix string
		if options, suffix, _, err = s.namedOptions(options, named.Model); err != nil {
			return nil, err
		}
		for i := range options {
			if options[i].Kind == transcript.AgentClaude {
				options[i].Model += suffix
			}
		}
		suited = s.suited(options, func(line string) (modelFit, bool) {
			if fit, ok := fitOf(level.fits, line); ok {
				return fit, true
			}
			if fit, ok := fitOf(level.costlier, line); ok {
				return fit, true
			}
			return modelFit{effort: level.effort}, true
		}, &out)
	} else {
		suited = s.suited(options, func(line string) (modelFit, bool) { return fitOf(level.fits, line) }, &out)
		if len(suited) == 0 {
			suited = s.suited(options, func(line string) (modelFit, bool) { return fitOf(level.costlier, line) }, &out)
		}
	}

	// A subscription the person named is taken as it is: the queue holds the
	// task while it is used up.
	var full []scoredOption
	free := suited[:0:0]
	s.spared = nil
	for _, o := range suited {
		switch {
		case o.room.state == model.HeadroomFull && named.Subscription == nil:
			full = append(full, o)
		case s.keptFree(o.choiceOption):
			if label := s.Preferences.planLabel(o.plan()); !slices.Contains(s.spared, label) {
				s.spared = append(s.spared, label)
			}
		default:
			free = append(free, o)
		}
	}
	if len(free) == 0 && len(s.spared) > 0 {
		return nil, keptFreeError(s.spared)
	}
	if len(free) == 0 {
		return nil, s.nothingLeft(full, out)
	}
	best := slices.MinFunc(free, s.compare)
	names := []string{}
	if named.Subscription != nil {
		names = append(names, model.NamedSubscription)
	}
	if named.Model != "" {
		names = append(names, model.NamedModel)
	}
	if named.Effort != "" {
		names = append(names, model.NamedEffort)
	}
	return &model.TaskChoice{
		Difficulty: s.Request.Difficulty, Reason: s.Request.Reason,
		AgentKind: best.Kind, AgentAccount: normalizeAgentAccountID(best.Account),
		AgentModel: best.Model, AgentEffort: best.effort,
		ModelLabel:   nonEmpty(best.Label, s.Preferences.modelLabel(best.Model)),
		Subscription: best.plan(), Named: names,
		Headroom: best.room.state, Limit: best.room.limit, OpenTasks: best.room.open,
		ChosenAt: s.Now.UTC(),
	}, nil
}

func filterOptions(in []choiceOption, keep func(choiceOption) bool) []choiceOption {
	out := make([]choiceOption, 0, len(in))
	for _, o := range in {
		if keep(o) {
			out = append(out, o)
		}
	}
	return out
}

// suited are the options a row suits that can and may run: the newest
// version of each line that is left, per agent and account.
func (s *choiceSnapshot) suited(options []choiceOption, row func(line string) (modelFit, bool), out *leftOut) []scoredOption {
	type seat struct {
		planAt
		kind, provider, line string
	}
	newest := map[seat]int{}
	var suited []scoredOption
	for _, o := range options {
		fit, ok := row(o.Line)
		if !ok || !s.mayRun(o, out) {
			continue
		}
		effort := s.Request.Named.Effort
		if effort == "" {
			effort = takenEffort(fit.effort, o.Efforts)
		} else if !slices.Contains(o.Efforts, effort) {
			out.because("%s does not take the effort %s", nonEmpty(o.Label, o.Model), effort)
			continue
		}
		c := scoredOption{choiceOption: o, fit: fit, effort: effort, room: s.room(o)}
		at := seat{planAt: o.planAt(), kind: o.Kind, provider: providerOf(o.Model), line: o.Line}
		i, seen := newest[at]
		switch {
		case !seen || o.Line == "":
			newest[at] = len(suited)
			suited = append(suited, c)
		case modelcatalog.Compare(o.Version, suited[i].Version) > 0:
			suited[i] = c
		}
	}
	return suited
}

// mayRun reports whether o can and may run: the person's blocks, the
// project's policy, a sign-in, the billing the project allows and the spend
// limits. A subscription the person named is held only to the blocks, the
// policy and the spend limits.
func (s *choiceSnapshot) mayRun(o choiceOption, out *leftOut) bool {
	if o.Unheld {
		// Named by the person or not: a question never runs with more rights.
		return false
	}
	if r := s.Preferences.Check(o.AgentCandidate); r != nil {
		if !slices.ContainsFunc(out.refusals, func(x PreferenceRefusal) bool { return x.Message == r.Message }) {
			out.refusals = append(out.refusals, *r)
		}
		return false
	}
	plan := s.Plans[o.planAt()]
	if s.Request.Named.Subscription == nil {
		if plan.SignedOut {
			out.because("%s has no sign-in here", plan.Label)
			return false
		}
		if plan.Billing == model.BillingAPIKey && !s.APIKeys {
			out.because("%s is billed by API key, which the project does not allow", plan.Label)
			return false
		}
	}
	if o.Hold != nil {
		if out.hold == nil {
			out.hold = o.Hold
		}
		return false
	}
	return true
}

// headroomRank orders what is known of the room, best first. Work billed by
// use comes after every subscription that may have room, since it costs
// money.
var headroomRank = map[string]int{
	model.HeadroomRoom: 0, model.HeadroomTight: 1, model.HeadroomUnknown: 2, model.HeadroomCrowded: 3,
	model.HeadroomAPIKey: 4, model.HeadroomExtraUsage: 5, model.HeadroomFull: 6,
}

// compare orders two options, the better one first. The last keys only make
// the answer the same every time.
func (s *choiceSnapshot) compare(a, b scoredOption) int {
	return cmp.Or(
		cmp.Compare(headroomRank[a.room.state], headroomRank[b.room.state]),
		cmp.Compare(orderOf(s.Preferences.Families, a.Line), orderOf(s.Preferences.Families, b.Line)),
		cmp.Compare(orderOf(s.Preferences.Plans, a.plan()), orderOf(s.Preferences.Plans, b.plan())),
		cmp.Compare(a.fit.step, b.fit.step),
		-cmp.Compare(math.Round(a.room.left), math.Round(b.room.left)),
		cmp.Compare(ownAgent(a), ownAgent(b)),
		cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Account, b.Account),
		cmp.Compare(a.Model, b.Model), cmp.Compare(a.Machine, b.Machine),
	)
}

// orderOf is v's place in a person's order; what is not in it comes after.
func orderOf[T comparable](order []T, v T) int {
	if i := slices.Index(order, v); i >= 0 {
		return i
	}
	return len(order)
}

// ownAgent prefers the agent the subscription is made for: 0 for it, 1 for
// another agent on it.
func ownAgent(o scoredOption) int {
	if o.Kind == o.plan().Kind {
		return 0
	}
	return 1
}

func providerOf(id string) string {
	provider, _, ok := strings.Cut(id, "/")
	if !ok {
		return ""
	}
	return provider
}

// takenEffort is the highest of efforts that is not above wanted, or the
// lowest there is. Empty when the model takes none; "none", which turns
// reasoning off, is never chosen.
func takenEffort(wanted string, efforts []string) string {
	below, above := "", ""
	for _, e := range efforts {
		rank, known := effortOrder[e]
		switch {
		case !known || e == "none":
		case rank <= effortOrder[wanted]:
			if below == "" || rank > effortOrder[below] {
				below = e
			}
		case above == "" || rank < effortOrder[above]:
			above = e
		}
	}
	return nonEmpty(below, above)
}

// room says what o's subscription has left for its model.
func (s *choiceSnapshot) room(o choiceOption) planRoom {
	p := s.Plans[o.planAt()]
	r := planRoom{open: len(p.Open)}
	if p.Billing == model.BillingAPIKey {
		r.state = model.HeadroomAPIKey
		return r
	}
	windows := windowsFor(p.Usage, o.Model)
	if !p.Known || len(windows) == 0 {
		r.state = model.HeadroomUnknown
		return r
	}
	used := func(resets *time.Time) planRoom {
		r.state, r.resetsAt = model.HeadroomFull, resets
		if p.ExtraUsage {
			r.state = model.HeadroomExtraUsage
		}
		return r
	}
	open := map[string]int{}
	for _, t := range p.Open {
		for _, w := range windowsFor(p.Usage, t.AgentModel) {
			open[w.Key]++
		}
	}
	r.left = math.Inf(1)
	for _, w := range windows {
		limit, left := weighLimit(w, open[w.Key], s.Now)
		if left < r.left {
			r.left, r.limit = left, &limit
		}
	}
	// The queue's own reading decides whether the plan is used up, so what is
	// chosen is not held at once.
	if full := exhaustedWindow(windows, s.Now); full != nil {
		return used(full.ResetsAt)
	}
	switch {
	case r.left > closeToLimit:
		r.state = model.HeadroomRoom
	case r.left > 0:
		r.state = model.HeadroomTight
	case r.limit.PercentLeft <= closeToLimit:
		// Nearly used up, and what is left is spoken for.
		return used(r.limit.ResetsAt)
	default:
		r.state = model.HeadroomCrowded
	}
	return r
}

// keptFree reports whether o's subscription has less left for its model than
// the person keeps for themselves.
func (s *choiceSnapshot) keptFree(o choiceOption) bool {
	p := s.Plans[o.planAt()]
	return p.Known && p.Billing != model.BillingAPIKey && lessThanKept(p.Usage, o.Model, s.Request.KeepFree, s.Now)
}

// lessThanKept reports whether any limit that work on mdl draws on has less
// than keep percent left. What is expected of open work does not count: it is
// an estimate.
func lessThanKept(p limits.Provider, mdl string, keep int, now time.Time) bool {
	return slices.ContainsFunc(windowsFor(p, mdl), func(w limits.Window) bool {
		limit, _ := weighLimit(w, 0, now)
		return limit.PercentLeft < float64(keep)
	})
}

// weighLimit reads one limit: what is left of it now, and what is expected
// to be left once the open tasks used their share. A limit that resets soon
// weighs less, and one whose reset has passed is empty again.
func weighLimit(w limits.Window, open int, now time.Time) (model.TaskChoiceLimit, float64) {
	used := min(max(w.Percent, 0), 100)
	if w.Limited {
		used = 100
	}
	resets, weight := w.ResetsAt, 1.0
	if resets != nil {
		switch until := resets.Sub(now); {
		case until <= 0:
			used, resets = 0, nil
		case until < resetsSoon:
			weight = float64(until) / float64(resetsSoon)
		}
	}
	share := openTaskLong
	if shortLimit(w) {
		share = openTaskShort
	}
	limit := model.TaskChoiceLimit{Key: w.Key, Label: w.Label, PercentLeft: 100 - used, ResetsAt: resets}
	return limit, 100 - (used+float64(open)*share)*weight
}

// shortLimit reports a limit of a few hours: Claude's and Codex's session,
// Antigravity's 5h buckets.
func shortLimit(w limits.Window) bool {
	key := strings.ToLower(w.Key)
	return strings.HasPrefix(key, "session") || strings.Contains(key, "5h") || strings.Contains(key, "5-hour") ||
		strings.Contains(key, "five")
}

// nothingLeft explains why no option is left. Subscriptions that suit and
// are used up come first: there is something to wait for.
func (s *choiceSnapshot) nothingLeft(full []scoredOption, out leftOut) error {
	if len(full) > 0 {
		e := &ChoiceError{Reason: ChoiceNoHeadroom, Difficulty: s.Request.Difficulty}
		for _, o := range full {
			sub := FullSubscription{Subscription: o.plan(), Label: s.Preferences.planLabel(o.plan()), ResetsAt: o.room.resetsAt}
			i := slices.IndexFunc(e.Subscriptions, func(x FullSubscription) bool { return x.Subscription == sub.Subscription })
			switch {
			case i < 0:
				e.Subscriptions = append(e.Subscriptions, sub)
			case earlier(sub.ResetsAt, e.Subscriptions[i].ResetsAt):
				e.Subscriptions[i] = sub
			}
			if earlier(sub.ResetsAt, e.ResetsAt) {
				e.ResetsAt = sub.ResetsAt
			}
		}
		slices.SortStableFunc(e.Subscriptions, func(a, b FullSubscription) int {
			switch {
			case earlier(a.ResetsAt, b.ResetsAt):
				return -1
			case earlier(b.ResetsAt, a.ResetsAt):
				return 1
			}
			return cmp.Compare(a.Label, b.Label)
		})
		return e
	}
	if out.hold != nil {
		return &ProjectCostError{Hold: *out.hold}
	}
	if len(out.refusals) > 0 {
		return &PreferenceError{Refusals: out.refusals}
	}
	return &ChoiceError{Reason: ChoiceNothingSuits, Difficulty: s.Request.Difficulty, Details: append(out.reasons, s.unheld...)}
}

// earlier reports whether a is a known moment before b; an unknown one comes
// last.
func earlier(a, b *time.Time) bool {
	return a != nil && (b == nil || a.Before(*b))
}

// storedModel matches the options that a task's stored model means: an exact
// id, an alias or a family. What people write is read by namedOptions.
func (e *EffectivePreferences) storedModel(name string) func(choiceOption) bool {
	name = strings.TrimSpace(name)
	if c, ok := modelcatalog.ParseChoice(name); ok {
		return func(o choiceOption) bool {
			return o.Line == c.Family && (c.Provider == "" || c.Provider == providerOf(o.Model))
		}
	}
	base, _, _ := strings.Cut(strings.ToLower(name), "[")
	if provider, rest, ok := strings.Cut(base, "/"); ok {
		return func(o choiceOption) bool {
			return strings.EqualFold(o.Model, base) || (providerOf(o.Model) == provider && o.Line == rest)
		}
	}
	read := e.catalog.Read(base)
	return func(o choiceOption) bool {
		switch {
		case strings.EqualFold(o.Model, base), o.Line != "" && o.Line == base:
			return true
		case read.ID != "":
			return o.Key == read.ID
		}
		return slices.Contains(read.Families, o.Line)
	}
}
