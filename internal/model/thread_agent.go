package model

import (
	"slices"
	"time"
)

// ThreadAgent is an agent a person made in Agent mode: a name and standing
// instructions for its threads, separate from Work's agent profiles. It is
// private to its owner unless they share it with the members of its projects.
// What a member gets of it is only what holds for them (agentAccess in the
// orchestrator).
type ThreadAgent struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
	// Autonomy is how far it goes in Work without asking, for the person it
	// is read for.
	Autonomy Autonomy `json:"autonomy"`
	// Limits are how much it may do by itself for that person, as far as they
	// set it, and Paused that they stopped it from acting for them.
	Limits AgentLimits `json:"limits"`
	Paused bool        `json:"paused,omitempty"`
	// CloseTasks lets it mark tasks it started done when it judges them done,
	// without asking. Only the owner sets it, and it holds for them alone.
	CloseTasks bool `json:"close_tasks,omitempty"`
	// CloseIssues lets it close issues it judges done in the same way. It is a
	// setting of its own: neither follows from the other.
	CloseIssues bool `json:"close_issues,omitempty"`
	// PushBranches lets it push the branch of a task it started and open its
	// pull or merge request without asking, a setting of its own as well.
	PushBranches bool `json:"push_branches,omitempty"`
	// PullBranches lets it fast-forward the branch that is checked out in the
	// main checkout of a project without asking, a setting of its own as well.
	PullBranches bool `json:"pull_branches,omitempty"`
	// Chat is the account, model and effort its threads start from; absent is
	// the default account and model. For someone else than the owner it is
	// only an offer: their own access and blocks decide on every turn.
	Chat ChatChoice `json:"choice,omitzero"`
	// Shared is the owner's switch: members of its projects can use it.
	Shared bool `json:"shared,omitempty"`
	// Owner names whose agent it is when it is not the reader's own.
	Owner string `json:"owner,omitempty"`
	// InstructionsVersion goes up with each change of the instructions.
	InstructionsVersion int64 `json:"instructions_version"`
	// InstructionsChanged is set for someone else than the owner while the
	// instructions are newer than the ones they last saw, and AutopilotEnded
	// when that put their own choice of Autopilot back to Manage.
	InstructionsChanged bool `json:"instructions_changed,omitempty"`
	AutopilotEnded      bool `json:"autopilot_ended,omitempty"`
	// ProjectIDs are the Work projects linked to the agent, the only ones it
	// may work with; none means no project at all. A deleted project's ID
	// stays until the owner removes it. For someone else than the owner only
	// those they can open are here. Ask Allows, not this list.
	ProjectIDs []string `json:"-"`
	// Projects are the same links as the caller may see them now: without a
	// name for a project the owner no longer reaches. Filled on each read,
	// never stored.
	Projects []SourceProjectRef `json:"projects"`
	// LinksNotice is set while the owner has not dismissed the notice that
	// this agent reached every project before links and reaches none now.
	LinksNotice bool `json:"links_notice,omitempty"`
	// Threads counts the reader's own threads with it, archived ones included.
	// Nobody is told about those of others.
	Threads   int       `json:"threads"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// OwnerID is the owner's account, or ActorOperator, and Choice what the
	// person it was read for has with someone else's agent, nil without.
	OwnerID string       `json:"-"`
	Choice  *AgentChoice `json:"-"`
}

// AgentChoice is what a person who does not own an agent has with it.
type AgentChoice struct {
	// Autonomy is the level they chose for themselves, "" for none.
	Autonomy Autonomy
	// InstructionsVersion is the version they last saw.
	InstructionsVersion int64
}

// Why a person cannot use the agent of a thread of theirs (AgentThread).
const (
	// AgentOffDeleted: the agent is gone, on its own or with its owner's
	// account.
	AgentOffDeleted = "deleted"
	// AgentOffUnshared: its owner does not share it (any more).
	AgentOffUnshared = "not_shared"
	// AgentOffAccess: the person can open none of its projects.
	AgentOffAccess = "no_access"
	// AgentOffOwner: its owner's account is switched off.
	AgentOffOwner = "owner_off"
)

// Allows reports whether the agent may work with a project: a linked one. A
// nil agent is the built-in one, which works with every project.
func (a *ThreadAgent) Allows(projectID string) bool {
	return a == nil || slices.Contains(a.ProjectIDs, projectID)
}
