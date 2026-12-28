package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// What to go on with when a usage limit stopped a task: a suggestion for the
// person, who switches through SwitchTask like every other time.
//
// It rests on the choice of task_choice.go, so the person's preferences and
// blocks, the project's policy and spend limits, sign-ins and the room of each
// subscription count the same way:
//
//  1. the same model with the same agent on another account that has room;
//  2. what chooseModel takes for work this hard;
//  3. the same model with the same agent where the room is small or unknown.
//
// What the limit stopped is never suggested again, and nothing that is used up.

// SwitchRecommendation is a subscription and model to go on with, spelled as
// SwitchTaskInput takes them.
type SwitchRecommendation struct {
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	Account   string `json:"account"`
	// Label names the subscription that pays ("Claude Code (Work)").
	Label      string `json:"label"`
	Model      string `json:"model"`
	ModelLabel string `json:"model_label"`
	Effort     string `json:"effort,omitempty"`
	// SameAgent: it is the coding agent that the task runs on now.
	SameAgent bool `json:"same_agent"`
	// Headroom is what is known of its room (the Headroom constants of
	// model.TaskChoice). api_key and extra_usage cost money.
	Headroom string `json:"headroom"`
	// Limit is its tightest limit, when known.
	Limit *model.TaskChoiceLimit `json:"limit,omitempty"`
}

// Why SwitchOptions recommends nothing.
const (
	// SwitchNoHeadroom: every subscription that suits the work is used up.
	SwitchNoHeadroom = "no_headroom"
	// SwitchNoneAllowed: nothing else can and may run this work here.
	SwitchNoneAllowed = "none_allowed"
)

// SwitchReset is the first subscription to have room again.
type SwitchReset struct {
	Label    string    `json:"label"`
	ResetsAt time.Time `json:"resets_at"`
}

// recommendSwitch fills in what options says about task, which stop keeps from
// going on.
func (o *Orchestrator) recommendSwitch(ctx context.Context, c Caller, task model.Task, run *model.Run, stop *model.LimitStop, options *SwitchOptions) error {
	if run != nil && run.AgentKind == task.AgentKind && run.AgentModel != "" {
		task.AgentModel = run.AgentModel
	}
	snap, err := o.switchSnapshot(ctx, c, task)
	if err != nil {
		return err
	}
	best, err := snap.goOnWith(task, model.UsagePlan{Kind: stop.Kind, Account: stop.Account})
	first := func(label string, at *time.Time) {
		if at != nil && (options.FirstReset == nil || at.Before(options.FirstReset.ResetsAt)) {
			options.FirstReset = &SwitchReset{Label: label, ResetsAt: *at}
		}
	}
	var none *ChoiceError
	switch {
	case best != nil:
		kindLabel, _ := o.switchLabelParts(ctx, best.Kind, best.Account)
		plan := best.plan()
		account := ""
		if best.Kind == transcript.AgentClaude {
			account = nonEmpty(best.Account, DefaultClaudeAccountID)
		}
		options.Recommended = &SwitchRecommendation{
			Kind: best.Kind, KindLabel: kindLabel, Account: account, Label: o.planTitle(ctx, plan.Kind, plan.Account),
			Model: best.Model, ModelLabel: nonEmpty(best.Label, snap.Preferences.modelLabel(best.Model)), Effort: best.effort,
			SameAgent: best.Kind == task.AgentKind, Headroom: best.room.state, Limit: best.room.limit,
		}
		return nil
	case errors.As(err, &none) && none.Reason == ChoiceNoHeadroom:
		options.NoneReason = SwitchNoHeadroom
		for _, s := range none.Subscriptions {
			first(o.planTitle(ctx, s.Subscription.Kind, s.Subscription.Account), s.ResetsAt)
		}
	case errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid):
		options.NoneReason = SwitchNoneAllowed
	default:
		return err
	}
	if !stop.Reset {
		first(stop.Label, stop.ResetsAt)
	}
	return nil
}

// switchSnapshot is what a choice for task rests on, where it runs now and for
// the person who asks.
func (o *Orchestrator) switchSnapshot(ctx context.Context, c Caller, task model.Task) (*choiceSnapshot, error) {
	req := ChoiceRequest{Difficulty: switchDifficulty(o, task), Reason: "usage limit", ReadOnly: task.IsQuestion()}
	owner := nonEmpty(o.creatorOwner(ctx, c), model.ActorOperator)
	if started, err := o.st.TaskStarter(ctx, owner, task.ID); err != nil {
		return nil, err
	} else if started != nil {
		// The blocks of the agent that started it hold for its tasks.
		agent, err := o.agentOfThread(ctx, owner, started.ThreadID)
		if err != nil && !errors.Is(err, ErrAgentUnavailable) {
			return nil, err
		}
		if agent != nil {
			req.AgentID = agent.ID
		}
	}
	in := CreateTaskInput{ProjectID: task.ProjectID, RepoPath: task.RepoPath, ScheduleID: task.ScheduleID, TriggerID: task.TriggerID}
	if unplaced(task) {
		in.RunnerPool, in.RunnerLabels = &task.RunnerPool, &task.RunnerLabels
	} else {
		in.RunnerID = &task.RunnerID
	}
	snap, err := o.choiceSnapshotOf(ctx, c, in, req)
	if err != nil {
		return nil, err
	}
	open, err := o.st.OpenWork(ctx)
	if err != nil {
		return nil, err
	}
	snap.countOpen(slices.DeleteFunc(open, func(t model.Task) bool { return t.ID == task.ID }))
	return snap, nil
}

// goOnWith decides, from the snapshot alone. The error says why there is
// nothing (chooseModel).
func (s *choiceSnapshot) goOnWith(task model.Task, stopped model.UsagePlan) (*scoredOption, error) {
	s.Options = filterOptions(s.Options, func(o choiceOption) bool {
		// A switch names a Claude account for Claude Code only.
		return s.leavesLimit(o, task.AgentModel, stopped) && (o.Kind == transcript.AgentClaude || o.Account == "")
	})
	var same []scoredOption
	if task.AgentModel != "" {
		is := s.Preferences.storedModel(task.AgentModel)
		for _, o := range s.Options {
			if o.Kind != task.AgentKind || !is(o) || !s.mayRun(o, &leftOut{}) {
				continue
			}
			effort := task.AgentEffort
			if effort != "" && !slices.Contains(o.Efforts, effort) {
				effort = takenEffort(effort, o.Efforts)
			}
			same = append(same, scoredOption{choiceOption: o, effort: effort, room: s.room(o)})
		}
	}
	if s.Preferences.catalog.Read(task.AgentModel).ID == "" {
		// A family or an alias runs as its newest version.
		same = slices.DeleteFunc(slices.Clone(same), func(o scoredOption) bool {
			return slices.ContainsFunc(same, func(x scoredOption) bool {
				return x.planAt() == o.planAt() && x.Line == o.Line && modelcatalog.Compare(x.Version, o.Version) > 0
			})
		})
	}
	pick := func(states ...string) *scoredOption {
		var fit []scoredOption
		for _, o := range same {
			if slices.Contains(states, o.room.state) {
				fit = append(fit, o)
			}
		}
		if len(fit) == 0 {
			return nil
		}
		best := slices.MinFunc(fit, s.compare)
		return &best
	}
	if best := pick(model.HeadroomRoom); best != nil {
		return best, nil
	}
	choice, err := chooseModel(s)
	if err != nil {
		if best := pick(model.HeadroomTight, model.HeadroomUnknown, model.HeadroomCrowded); best != nil {
			return best, nil
		}
		return nil, err
	}
	return &scoredOption{
		choiceOption: choiceOption{
			AgentCandidate: AgentCandidate{Kind: choice.AgentKind, Account: choice.AgentAccount, Model: choice.AgentModel},
			Label:          choice.ModelLabel,
		},
		effort: choice.AgentEffort,
		room:   planRoom{state: choice.Headroom, limit: choice.Limit},
	}, nil
}

// leavesLimit reports whether o gets away from the limit of the subscription
// stopped. Another subscription does. The same one does only when its
// reading shows that mdl is used up there and o is not: a limit of one model
// or group of models.
func (s *choiceSnapshot) leavesLimit(o choiceOption, mdl string, stopped model.UsagePlan) bool {
	if o.plan() != stopped {
		return true
	}
	p := s.Plans[o.planAt()]
	if !p.Known || exhaustedWindow(windowsFor(p.Usage, mdl), s.Now) == nil {
		return false
	}
	state := s.room(o).state
	return state == model.HeadroomRoom || state == model.HeadroomTight
}

// switchDifficulty is how hard the work of task is: as it was said when its
// model was chosen, else the level its model and effort stand for.
func switchDifficulty(o *Orchestrator, task model.Task) string {
	if task.Choice != nil && task.Choice.Difficulty != "" {
		return task.Choice.Difficulty
	}
	var lines []string
	if families := o.catalog().Read(task.AgentModel).Families; len(families) > 0 {
		lines = families[:1]
	} else if line, _ := modelLine(AgentModelOption{ID: strings.TrimSpace(task.AgentModel)}); line != "" {
		lines = []string{line}
	}
	for _, line := range lines {
		first := ""
		for _, level := range model.Difficulties() {
			fit, ok := fitOf(difficultyFits[level].fits, line)
			switch {
			case !ok:
			case fit.effort == task.AgentEffort:
				return level
			case first == "":
				first = level
			}
		}
		if first != "" {
			return first
		}
	}
	return model.DifficultyNormal
}
