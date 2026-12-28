package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// How much an agent of Agent mode does by itself for a person: their limits
// for it (model.AgentLimits), and whether they paused it. Both are theirs
// alone, for a shared agent too, and only a person changes them: an agent can
// propose it for an agent of theirs, on a sensitive card
// (thread_agent_rules_action.go).
//
// A limit refuses nothing. A start, retry or reply past one waits on a card
// that names it, on every level, and accepting that card makes this one change
// (approvalFor). The spend limits of projects, tasks and the server hold on
// top and still refuse. Work the person starts themselves is under none of
// this.
//
//   - Tasks open, tasks started today and money spent today are counted when
//     the change is stored, over all turns and threads of the person with the
//     agent. Counting and storing is one step (Orchestrator.agentStarts), so
//     starts at the same moment cannot share the last place. Money is what
//     runs have spent so far: a task that runs can go past it.
//   - What is kept free of a subscription is known only once one is chosen, so
//     it is looked at while the change is carried out. One that would use it
//     goes from running to waiting (settleAction).
//   - A day is a UTC day, as for the spend limits.
//
// A pause is read at every call and once more in the transaction that stores
// a change, so a turn under way changes nothing after it. Reading Work and
// answering go on, and so does what was begun.

// ErrAgentPaused refuses a change of an agent its person paused.
var ErrAgentPaused = conflict("this agent is paused: it changes nothing in Work until it is resumed in its settings")

// errKeptFree holds a change that would use what the person keeps free of
// their subscriptions. errTurnsToday and errNoTurns hold a turn the agent
// begins by itself: it had its number today, or may begin none.
var (
	errKeptFree   = errors.New("kept free")
	errTurnsToday = conflict("this agent began as many turns by itself today as it may")
	errNoTurns    = conflict("this agent may not begin a turn by itself")
)

func keptFreeError(subscriptions []string) error {
	return &keptFreeHold{subscriptions}
}

type keptFreeHold struct{ subscriptions []string }

func (e *keptFreeHold) Error() string {
	return "less is left of " + strings.Join(e.subscriptions, " and ") + " than the part kept free for the person"
}

func (e *keptFreeHold) Is(target error) bool { return target == errKeptFree || target == ErrConflict }

// checkAgentLimits refuses numbers out of range.
func checkAgentLimits(l *model.AgentLimits) error {
	if l == nil {
		return nil
	}
	for _, f := range []struct {
		name string
		n    *int
		most int
	}{
		{"tasks_before_asking", l.TasksBeforeAsking, model.MaxTasksBeforeAsking},
		{"tasks_per_day", l.TasksPerDay, model.MaxTasksPerDay},
		{"turns_per_day", l.TurnsPerDay, model.MaxTurnsPerDay},
		{"kept_free_percent", l.KeptFreePercent, model.MaxKeptFreePercent},
	} {
		if f.n != nil && (*f.n < 0 || *f.n > f.most) {
			return fmt.Errorf("%w: limits.%s must be 0 to %d", ErrInvalid, f.name, f.most)
		}
	}
	return validLimit("limits.spend_per_day_cents", l.SpendPerDayCents)
}

// limitReached is the limit that setting one more task to work has reached,
// "" for none. except is a task that is started again. The caller holds
// o.agentStarts.
func (p *actionPerson) limitReached(ctx context.Context, o *Orchestrator, except string) (string, error) {
	return p.limitReachedFor(ctx, o, except, 1)
}

// limitReachedFor is limitReached for a change that sets n tasks to work at
// once, such as a bake-off: the last of them has to fit too.
func (p *actionPerson) limitReachedFor(ctx context.Context, o *Orchestrator, except string, n int) (string, error) {
	open, err := o.st.OpenAgentTasks(ctx, p.owner, p.agentID(), except)
	if err != nil {
		return "", err
	}
	if open+n-1 >= p.limits.TasksBeforeAsking {
		return model.ApprovalManyTasks, nil
	}
	started, spent, err := o.agentToday(ctx, p.owner, p.agentID())
	switch {
	case err != nil:
		return "", err
	case started+n-1 >= p.limits.TasksPerDay:
		return model.ApprovalTasksToday, nil
	case reachedLimit(spent, &p.limits.SpendPerDayCents):
		return model.ApprovalSpentToday, nil
	}
	return "", nil
}

// spentToday is limitReached for a change that has a task go on: no task is
// started, but it does cost.
func (p *actionPerson) spentToday(ctx context.Context, o *Orchestrator) (string, error) {
	_, spent, err := o.agentToday(ctx, p.owner, p.agentID())
	if err != nil || !reachedLimit(spent, &p.limits.SpendPerDayCents) {
		return "", err
	}
	return model.ApprovalSpentToday, nil
}

func (o *Orchestrator) agentToday(ctx context.Context, owner, agent string) (started int, spent float64, err error) {
	from, to, _, _ := spendPeriods(time.Now())
	return o.st.AgentDay(ctx, owner, agent, from, to)
}

// keepsFree refuses, with errKeptFree, to have a task go on that uses a
// subscription with less left than the person keeps for themselves. A
// subscription whose usage is not known is used, as the queue does, and so is
// one billed by use.
func (p *actionPerson) keepsFree(ctx context.Context, o *Orchestrator, task model.Task) error {
	if p.limits.KeptFreePercent == 0 {
		return nil
	}
	modes, err := o.billingModes(ctx)
	if err != nil {
		return err
	}
	if modes.of(task) == model.BillingAPIKey {
		return nil
	}
	snap, ok := o.usageSnapshotFor(ctx, task.RunnerID)
	if !ok {
		return ctx.Err()
	}
	kind, account := planAccount(task)
	now := time.Now()
	usage, known := trustedProvider(snap, kind, account, now)
	if !known || !lessThanKept(usage, task.AgentModel, p.limits.KeptFreePercent, now) {
		return nil
	}
	prefs, err := o.EffectivePreferences(ctx, "", task.ProjectID, "")
	if err != nil {
		return err
	}
	return keptFreeError([]string{prefs.planLabel(model.UsagePlan{Kind: kind, Account: account})})
}

// agentMayGoOn says whether an agent, "" for the built-in one, may begin a
// turn by itself for a person now: ErrAgentPaused when they paused it,
// errNoTurns when they let it begin none, errTurnsToday when begun, the number
// of turns it began by itself today (UTC, as every limit of an agent), has
// reached their limit. Where they lifted that limit, only the pause holds it:
// mayFollowUp stops a loop. Any other error is a no as well. A run of a schedule is
// no such turn: the person planned it, and only the pause holds it.
func (o *Orchestrator) agentMayGoOn(ctx context.Context, person, agent string, begun int) error {
	limits, paused, err := o.limitsOfAgent(ctx, person, agent)
	switch {
	case err != nil:
		return err
	case paused:
		return ErrAgentPaused
	case limits.TurnsUnlimited:
		return nil
	case limits.TurnsPerDay == 0:
		return errNoTurns
	case begun >= limits.TurnsPerDay:
		return errTurnsToday
	}
	return nil
}

// limitsOfAgent are the limits of an agent, "" for the built-in one, as they
// hold for a person, and whether they paused it.
func (o *Orchestrator) limitsOfAgent(ctx context.Context, person, agent string) (model.AgentLimitValues, bool, error) {
	if agent == "" {
		b, err := o.st.BuiltinAgent(ctx, person)
		if err != nil {
			return model.AgentLimitValues{}, false, err
		}
		return b.Limits.On(b.Autonomy), b.Paused, nil
	}
	a, err := o.agentFor(ctx, person, agent)
	if err != nil {
		return model.AgentLimitValues{}, false, err
	}
	return a.Limits.On(a.Autonomy), a.Paused, nil
}

// PauseAgent has an agent stop or go on acting for a person: one of theirs,
// one shared with them, or the built-in one (BuiltinAgentID). For a shared one
// it holds for them alone.
func (o *Orchestrator) PauseAgent(ctx context.Context, person, id string, paused bool) error {
	agent := ""
	if id != BuiltinAgentID {
		a, err := o.agentToPick(ctx, person, id)
		if err != nil {
			return err
		}
		agent = a.ID
	}
	if err := o.st.PauseAgent(ctx, person, agent, paused); err != nil {
		return err
	}
	o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: person})
	if !paused {
		o.followUpsResumed()
		o.planStartsResumed()
	}
	return nil
}
