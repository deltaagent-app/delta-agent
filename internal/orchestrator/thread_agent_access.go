package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Sharing an agent of Agent mode. Its owner switches it on; from then on
// everyone who can open one of its linked projects may use the agent, each in
// threads of their own that nobody else sees, with their own access and
// limits. The agent stays the owner's: only they change, link, share or
// delete it (mayChangeAgent).
//
// Whether a person may use an agent is decided here and nowhere else, by
// agentFor, from the accounts, projects and links as they are at that moment.
// It is asked again for every turn, report, action, acceptance and scheduled
// run, and answers no whenever it cannot tell. What it hands out for someone
// else's agent holds only what is theirs to know: the projects they can open
// and their own level. A thread whose agent it refuses is read-only and says
// why; it never turns into one of the built-in Agent, which reaches every
// project its person can open.
//
// The owner is told nothing about who uses the agent: no name, no number.

// ErrAgentUnavailable matches every AgentUnavailableError.
var ErrAgentUnavailable = errors.New("the agent of this thread is not available to you")

// AgentUnavailableError refuses work in a thread whose person cannot use its
// agent now. Reason is one of model.AgentOff....
type AgentUnavailableError struct{ Reason string }

func (e *AgentUnavailableError) Is(target error) bool { return target == ErrAgentUnavailable }

func (e *AgentUnavailableError) Error() string {
	why := "is not shared with you any more"
	switch e.Reason {
	case model.AgentOffDeleted:
		why = "was deleted"
	case model.AgentOffAccess:
		why = "works for projects you cannot open"
	case model.AgentOffOwner:
		why = "belongs to an account that is switched off"
	}
	return "this thread is read-only: its agent " + why
}

// agentAccess is one person's access as it is now, for deciding about
// agents of others.
type agentAccess struct {
	o        *Orchestrator
	accounts bool
	projects sourceChecker
	owners   map[string]agentOwner
}

type agentOwner struct {
	name string
	on   bool
}

func (o *Orchestrator) agentAccess(ctx context.Context, person string) (*agentAccess, error) {
	n, _, err := o.st.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	opens := func(string) bool { return person == model.ActorOperator }
	if person != model.ActorOperator {
		u, err := o.st.GetUser(ctx, person)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err == nil && !u.Disabled() {
			opens = func(project string) bool { _, ok := AccountProjectRole(u.User, project); return ok }
		}
	}
	x := &agentAccess{o: o, accounts: n > 0, owners: map[string]agentOwner{}}
	x.projects, err = o.sourceAccess(ctx, SourceReader{Reaches: opens})
	return x, err
}

func (x *agentAccess) owner(ctx context.Context, id string) (agentOwner, error) {
	if id == model.ActorOperator {
		return agentOwner{model.OperatorActorName, true}, nil
	}
	if w, ok := x.owners[id]; ok {
		return w, nil
	}
	u, err := x.o.st.GetUser(ctx, id)
	if err != nil {
		return agentOwner{}, err
	}
	x.owners[id] = agentOwner{u.Name(), !u.Disabled()}
	return x.owners[id], nil
}

// admit turns somebody else's agent into what it is for this person, or
// refuses it.
func (x *agentAccess) admit(ctx context.Context, a *model.ThreadAgent) error {
	if !x.accounts || !a.Shared {
		return &AgentUnavailableError{model.AgentOffUnshared}
	}
	open := []string{}
	for _, id := range a.ProjectIDs {
		if access, _ := x.projects.access(id); access == model.SourceAccessOK || access == model.SourceAccessArchived {
			open = append(open, id)
		}
	}
	if len(open) == 0 {
		return &AgentUnavailableError{model.AgentOffAccess}
	}
	owner, err := x.owner(ctx, a.OwnerID)
	if err != nil {
		return err
	}
	if !owner.on {
		return &AgentUnavailableError{model.AgentOffOwner}
	}
	// Nothing may tell that there are more projects.
	a.ProjectIDs, a.LinksNotice, a.Owner = open, false, owner.name
	describeAgentProjects(a, x.projects)
	setMemberLevel(a)
	return nil
}

// setMemberLevel puts the level someone else's agent has for the person it
// was read for in Autonomy: what they chose, else at most Manage. Their
// Autopilot holds only for the instructions they chose it for. Its limits and
// a pause are theirs too: the store reads them for the person, never the
// owner's. That it may mark tasks done, close issues or push branches is the
// owner's word for themselves.
func setMemberLevel(a *model.ThreadAgent) {
	a.CloseTasks, a.CloseIssues, a.PushBranches, a.PullBranches = false, false, false, false
	if a.Autonomy != model.AutonomyAsk {
		a.Autonomy = model.AutonomyManage
	}
	if a.Choice == nil {
		return
	}
	a.InstructionsChanged = a.Choice.InstructionsVersion != a.InstructionsVersion
	switch {
	case a.Choice.Autonomy == "":
	case a.Choice.Autonomy == model.AutonomyAutopilot && a.InstructionsChanged:
		a.Autonomy, a.AutopilotEnded = model.AutonomyManage, true
	default:
		a.Autonomy = a.Choice.Autonomy
	}
}

// agentFor is the one answer to whether a person may use an agent now: the
// agent as it is for them, or an AgentUnavailableError. Any other error means
// it could not be told, and is a no as well.
func (o *Orchestrator) agentFor(ctx context.Context, person, id string) (*model.ThreadAgent, error) {
	a, err := o.st.AnyThreadAgent(ctx, person, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &AgentUnavailableError{model.AgentOffDeleted}
	}
	if err != nil {
		return nil, err
	}
	if a.OwnerID == person {
		return a, nil
	}
	x, err := o.agentAccess(ctx, person)
	if err != nil {
		return nil, err
	}
	if err := x.admit(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// agentToPick is agentFor for an agent the person names themselves. One they
// may not use reads as one that does not exist.
func (o *Orchestrator) agentToPick(ctx context.Context, person, id string) (*model.ThreadAgent, error) {
	a, err := o.agentFor(ctx, person, id)
	if errors.Is(err, ErrAgentUnavailable) {
		return nil, store.ErrNotFound
	}
	return a, err
}

// agentOfThread is agentFor for the agent of a person's thread: nil, without
// an error, only for a thread that has always been with the built-in Agent.
func (o *Orchestrator) agentOfThread(ctx context.Context, person, thread string) (*model.ThreadAgent, error) {
	t, err := o.st.GetThreadSummary(ctx, person, thread)
	if err != nil || t.AgentID == "" {
		return nil, err
	}
	return o.agentFor(ctx, person, t.AgentID)
}

// checkThreadOpen refuses to change a thread that is read-only because its
// agent is not available. Reading it, renaming or archiving it and deleting
// what is in it always stay possible.
func (o *Orchestrator) checkThreadOpen(ctx context.Context, person, thread string) error {
	_, err := o.agentOfThread(ctx, person, thread)
	return err
}

// mayChangeAgent reports whether a person may change an agent: its name,
// instructions, links, sharing or level. Only its owner may, so nothing done
// in someone else's thread changes a shared agent. The built-in Agent ("") has
// nothing to change this way, and false is also the answer for an agent that
// does not exist.
func (o *Orchestrator) mayChangeAgent(ctx context.Context, person, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	_, err := o.st.GetThreadAgent(ctx, person, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// sharedAgents keeps of a person's agents (store.ListThreadAgents) their own
// and the shared ones they may use now.
func (o *Orchestrator) sharedAgents(ctx context.Context, person string, agents []model.ThreadAgent) ([]model.ThreadAgent, error) {
	out := agents[:0]
	var x *agentAccess
	for _, a := range agents {
		if a.OwnerID != person {
			var err error
			if x == nil {
				if x, err = o.agentAccess(ctx, person); err != nil {
					return nil, err
				}
			}
			if err = x.admit(ctx, &a); errors.Is(err, ErrAgentUnavailable) {
				continue
			} else if err != nil {
				return nil, err
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// describeThreadAgents puts on threads with someone else's agent what it is
// called and, when the person cannot use it now, why.
func (o *Orchestrator) describeThreadAgents(ctx context.Context, person string, threads ...*model.AgentThread) error {
	type state struct{ name, off string }
	known := map[string]state{}
	for _, t := range threads {
		if t.AgentID == "" || t.AgentOff != "" {
			continue
		}
		s, ok := known[t.AgentID]
		if !ok {
			a, err := o.agentFor(ctx, person, t.AgentID)
			var off *AgentUnavailableError
			switch {
			case errors.As(err, &off):
				s.off = off.Reason
			case err != nil:
				return err
			case a.OwnerID != person:
				s.name = a.Name
			}
			known[t.AgentID] = s
		}
		if t.AgentOff = s.off; s.off == "" {
			t.AgentName = s.name
		}
	}
	return nil
}

// ThreadAgentLevel is PUT /api/thread-agents/{agent}/level.
type ThreadAgentLevel struct {
	// Autonomy is the level the person chooses for themselves; without one
	// they only say that they have seen the instructions.
	Autonomy *model.Autonomy `json:"autonomy"`
	// Limits are the person's own for it and replace what they had; absent
	// keeps that.
	Limits *model.AgentLimits `json:"limits"`
	// InstructionsVersion is the version of the instructions they read.
	InstructionsVersion int64 `json:"instructions_version"`
}

// SetThreadAgentLevel sets how far an agent someone shares with the person
// goes for them. It is theirs alone: the agent and other people keep theirs.
func (o *Orchestrator) SetThreadAgentLevel(ctx context.Context, person, id string, in ThreadAgentLevel) (*model.ThreadAgent, error) {
	if in.Autonomy != nil {
		if err := checkAutonomy(*in.Autonomy); err != nil {
			return nil, err
		}
	}
	if err := checkAgentLimits(in.Limits); err != nil {
		return nil, err
	}
	own, err := o.mayChangeAgent(ctx, person, id)
	if err != nil {
		return nil, err
	}
	if own {
		return nil, fmt.Errorf("%w: this agent is yours: change its own autonomy", ErrInvalid)
	}
	if _, err := o.agentToPick(ctx, person, id); err != nil {
		return nil, err
	}
	_, err = o.st.SetThreadAgentChoice(ctx, person, id, in.Autonomy, in.Limits, in.InstructionsVersion)
	if errors.Is(err, store.ErrInstructionsMoved) {
		return nil, conflict("the instructions of this agent have changed: read them and choose again")
	}
	if err != nil {
		return nil, err
	}
	o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: person})
	o.kickFollowUps() // other limits, so news that waited may go out
	return o.agentToPick(ctx, person, id)
}

// agentSharingChanged has everyone's open tabs read their agents and threads
// again, after a change that can open or close a shared agent to somebody.
// The event says nothing, and goes to all so that it tells nobody who uses
// what.
func (o *Orchestrator) agentSharingChanged(ctx context.Context) {
	o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: model.ActorOperator})
	users, err := o.st.ListUsers(ctx)
	if err != nil {
		o.log.Warn("announce a change of a shared agent", "err", err)
		return
	}
	for _, u := range users {
		o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: u.ID})
	}
}
