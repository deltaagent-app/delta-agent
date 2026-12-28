package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// A person's own groups of agents in Agent mode: a name, an order and any of
// their agents, each agent in one group at most. They only arrange the list
// (web/src/lib/agentGroups.ts) and change nothing about what an agent reaches.

const (
	// MaxThreadAgentGroups bounds one person's groups.
	MaxThreadAgentGroups = 50
	maxAgentGroupName    = 80
	// maxGroupAgents leaves room for agents shared with the person beside all
	// of their own.
	maxGroupAgents = 4 * MaxThreadAgents
)

// ThreadAgentGroupInput is POST /api/thread-agent-groups.
type ThreadAgentGroupInput struct {
	Name     string   `json:"name"`
	AgentIDs []string `json:"agent_ids"`
}

// ThreadAgentGroupPatch is PATCH /api/thread-agent-groups/{group}. AgentIDs
// replaces the group's agents; Position is its new place, from 0.
type ThreadAgentGroupPatch struct {
	Name     *string   `json:"name"`
	AgentIDs *[]string `json:"agent_ids"`
	Position *int      `json:"position"`
}

func (p *ThreadAgentGroupPatch) check() error {
	if p.Name != nil {
		name := strings.Join(strings.Fields(*p.Name), " ")
		if name == "" || utf8.RuneCountInString(name) > maxAgentGroupName {
			return fmt.Errorf("%w: name must be 1 to %d characters", ErrInvalid, maxAgentGroupName)
		}
		p.Name = &name
	}
	if p.AgentIDs != nil {
		ids := []string{}
		for _, id := range *p.AgentIDs {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) > maxGroupAgents {
			return fmt.Errorf("%w: a group holds at most %d agents", ErrInvalid, maxGroupAgents)
		}
		p.AgentIDs = &ids
	}
	if p.Position != nil && *p.Position < 0 {
		return fmt.Errorf("%w: position counts from 0", ErrInvalid)
	}
	return nil
}

// ListThreadAgentGroups returns the owner's groups in their order, each with
// the agents they may use now: a shared one that is out of their reach drops
// out of view and is back in its groups once it is not.
func (o *Orchestrator) ListThreadAgentGroups(ctx context.Context, owner string) ([]model.ThreadAgentGroup, error) {
	groups, err := o.st.ListThreadAgentGroups(ctx, owner)
	if err != nil || len(groups) == 0 {
		return groups, err
	}
	usable, err := o.usableAgents(ctx, owner)
	if err != nil {
		return nil, err
	}
	for i := range groups {
		usable.only(&groups[i])
	}
	return groups, nil
}

// agentSet are the IDs of the agents a person may use now.
type agentSet map[string]bool

func (o *Orchestrator) usableAgents(ctx context.Context, owner string) (agentSet, error) {
	agents, err := o.st.ListThreadAgents(ctx, owner)
	if err != nil {
		return nil, err
	}
	if agents, err = o.sharedAgents(ctx, owner, agents); err != nil {
		return nil, err
	}
	set := agentSet{}
	for _, a := range agents {
		set[a.ID] = true
	}
	return set, nil
}

// only drops the others from a group.
func (s agentSet) only(g *model.ThreadAgentGroup) {
	g.AgentIDs = slices.DeleteFunc(g.AgentIDs, func(id string) bool { return !s[id] })
}

// check refuses an agent outside the set.
func (s agentSet) check(ids []string) error {
	for _, id := range ids {
		if !s[id] {
			return store.ErrGroupAgent
		}
	}
	return nil
}

// CreateThreadAgentGroup adds a group after the owner's others.
func (o *Orchestrator) CreateThreadAgentGroup(ctx context.Context, owner string, in ThreadAgentGroupInput) (*model.ThreadAgentGroup, error) {
	fields := ThreadAgentGroupPatch{Name: &in.Name, AgentIDs: &in.AgentIDs}
	if err := fields.check(); err != nil {
		return nil, err
	}
	usable, err := o.usableAgents(ctx, owner)
	if err != nil {
		return nil, err
	}
	if err := usable.check(*fields.AgentIDs); err != nil {
		return nil, err
	}
	g, err := o.st.CreateThreadAgentGroup(ctx, owner, *fields.Name, *fields.AgentIDs, MaxThreadAgentGroups)
	return g, o.agentGroupChanged(owner, *fields.Name, err)
}

// UpdateThreadAgentGroup renames a group, replaces its agents or moves it.
// Agents of it that the owner cannot see now stay in it.
func (o *Orchestrator) UpdateThreadAgentGroup(ctx context.Context, owner, id string, in ThreadAgentGroupPatch) (*model.ThreadAgentGroup, error) {
	if in.Name == nil && in.AgentIDs == nil && in.Position == nil {
		return nil, fmt.Errorf("%w: specify name, agent_ids or position", ErrInvalid)
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	name := ""
	if in.Name != nil {
		name = *in.Name
	}
	usable, err := o.usableAgents(ctx, owner)
	if err != nil {
		return nil, err
	}
	patch := store.ThreadAgentGroupPatch{Name: in.Name, AgentIDs: in.AgentIDs, Position: in.Position}
	if in.AgentIDs != nil {
		if err := usable.check(*in.AgentIDs); err != nil {
			return nil, err
		}
		groups, err := o.st.ListThreadAgentGroups(ctx, owner)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			if g.ID == id {
				patch.Hidden = slices.DeleteFunc(g.AgentIDs, func(a string) bool { return usable[a] })
			}
		}
	}
	g, err := o.st.UpdateThreadAgentGroup(ctx, owner, id, patch)
	if err := o.agentGroupChanged(owner, name, err); err != nil {
		return nil, err
	}
	usable.only(g)
	return g, nil
}

// DeleteThreadAgentGroup erases a group; its agents and their threads stay.
func (o *Orchestrator) DeleteThreadAgentGroup(ctx context.Context, owner, id string) error {
	return o.agentGroupChanged(owner, "", o.st.DeleteThreadAgentGroup(ctx, owner, id))
}

// agentGroupChanged tells the owner's open tabs to read their lists again,
// or puts a store refusal in words.
func (o *Orchestrator) agentGroupChanged(owner, name string, err error) error {
	switch {
	case errors.Is(err, store.ErrAgentGroupsFull):
		return conflict("you have %d groups, the most there can be: delete one first", MaxThreadAgentGroups)
	case errors.Is(err, store.ErrDuplicate):
		return &DuplicateNameError{Message: fmt.Sprintf("you already have a group named %s", name)}
	case err != nil:
		return err
	}
	o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: owner})
	return nil
}
