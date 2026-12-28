package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Named agents left Work: migration 0118 archived them all, and an archived
// one is history. Nothing starts with one, nothing changes one, and old tasks
// keep showing theirs. What a schedule, a trigger or a follow-up still needs of
// one is a copy, model.KeptSettings, which resolves a task the way the agent
// did.

// namedAgentsArchivedMsg is what a client that still names an agent is told,
// with what to use instead.
const namedAgentsArchivedMsg = "named agents were archived and take no new work: name an agent kind (agent_kind) and put the role in the brief, or make an agent in Agent mode"

// errNamedAgentsArchived refuses a write that names or makes a named agent.
func errNamedAgentsArchived() error {
	return fmt.Errorf("%w: %s", ErrInvalid, namedAgentsArchivedMsg)
}

// refuseProfile refuses a request that names an agent; "" names none.
func refuseProfile(profileID string) error {
	if strings.TrimSpace(profileID) == "" {
		return nil
	}
	return errNamedAgentsArchived()
}

// refuseProfilePtr is refuseProfile for a PATCH member; absent names none.
func refuseProfilePtr(profileID *string) error {
	if profileID == nil {
		return nil
	}
	return refuseProfile(*profileID)
}

// keptProfile presents kept settings as the agent they were copied from, for
// the code that resolves a task from the request, a template and an agent. It
// has no id: a task with kept settings belongs to no agent, and its skills and
// memories come from the ids it carries.
func keptProfile(k *model.KeptSettings) *model.AgentProfile {
	if k == nil {
		return nil
	}
	return &model.AgentProfile{
		Name: k.Name, Role: k.Role, Instructions: k.Instructions,
		AgentKind: k.AgentKind, AgentModel: k.AgentModel, AgentEffort: k.AgentEffort,
		AgentAccount: k.AgentAccount, RepoPath: k.RepoPath, Worktree: k.Worktree,
		PlatformCore: k.PlatformCore, AutocompactTokens: k.AutocompactTokens,
		PermissionMode: k.PermissionMode, RubricID: k.RubricID,
		SkillIDs: k.SkillIDs, MemoryIDs: k.MemoryIDs,
	}
}

// taskKept is what an existing task was started with: the settings it keeps,
// or a copy of its archived agent's. A task without an agent, or whose agent is
// gone or of another project, has none; its own row still holds the agent
// kind, account, model and mode it runs with.
func (o *Orchestrator) taskKept(ctx context.Context, task model.Task) (*model.KeptSettings, error) {
	if task.ContextInputs != nil && task.ContextInputs.Kept != nil {
		return task.ContextInputs.Kept.Clone(), nil
	}
	id := strings.TrimSpace(task.ProfileID)
	if id == "" {
		return nil, nil
	}
	profile, err := o.st.GetProfile(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !sameProject(profile.ProjectID, task.ProjectID) {
		return nil, nil
	}
	return model.KeptFrom(*profile), nil
}

// refusePausedRun refuses to run a schedule the upgrade paused: it would run
// without the agent it was set up with, and nobody has looked yet. A trigger
// that is off is skipped, which says the same.
func refusePausedRun(reason model.PausedReason) error {
	if reason == "" {
		return nil
	}
	return conflict("this schedule was paused because %s; check it and switch it on first", pausedReasonText(reason))
}

// refuseAgentUnpause leaves switching such a schedule or trigger on to a
// person.
func refuseAgentUnpause(c Caller, what string, reason model.PausedReason, wasEnabled, enabled bool) error {
	if reason == "" || !c.Agent || wasEnabled || !enabled {
		return nil
	}
	return conflict("this %s was paused because %s; only a person switches it on", what, pausedReasonText(reason))
}

func pausedReasonText(reason model.PausedReason) string {
	switch reason {
	case model.PausedAgentArchived:
		return "the named agent it used had been archived"
	case model.PausedAgentMissing:
		return "the named agent it used no longer exists"
	case model.PausedAgentOtherProject:
		return "the named agent it used belongs to another project"
	}
	return "the named agent it used is gone"
}

// ArchivedAgents says what the upgrade that archived the named agents did in
// one project, or everywhere with an empty projectID.
func (o *Orchestrator) ArchivedAgents(ctx context.Context, projectID string) (*model.ArchivedAgents, error) {
	return o.st.ArchivedAgents(ctx, strings.TrimSpace(projectID))
}
