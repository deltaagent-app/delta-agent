package model

import (
	"slices"
	"time"
)

// KeptSettings is what a named agent gave to a schedule, a trigger or a task
// before named agents left Work, copied from it as it was. The schedule or
// trigger resolves a task with them exactly as it did with the agent: after
// the request and the template, before the project. Nothing reads the agent
// itself again.
type KeptSettings struct {
	// Name is the agent's name, and AgentID the archived row the settings
	// came from, for showing where they are from.
	Name    string `json:"name"`
	AgentID string `json:"agent_id,omitempty"`
	// Role and Instructions open the task's context.
	Role         string `json:"role,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	// AgentKind, AgentModel, AgentEffort and AgentAccount are the agent's own
	// defaults. A model family stays a family.
	AgentKind    string `json:"agent_kind,omitempty"`
	AgentModel   string `json:"agent_model,omitempty"`
	AgentEffort  string `json:"agent_effort,omitempty"`
	AgentAccount string `json:"agent_account,omitempty"`
	RepoPath     string `json:"repo_path,omitempty"`
	Worktree     bool   `json:"worktree"`
	// PlatformCore and AutocompactTokens are the context settings.
	PlatformCore      bool  `json:"platform_core"`
	AutocompactTokens int64 `json:"autocompact_tokens,omitempty"`
	// PermissionMode is the agent's own mode, "" when it had none.
	PermissionMode PermissionMode `json:"permission_mode,omitempty"`
	RubricID       string         `json:"rubric_id,omitempty"`
	// SkillIDs and MemoryIDs are the skills attached to the agent and its
	// own memories. One that is archived or gone is left out of a task.
	SkillIDs  []string `json:"skill_ids"`
	MemoryIDs []string `json:"memory_ids"`
}

// KeptFrom copies the settings of p, with the ids its links were loaded with.
func KeptFrom(p AgentProfile) *KeptSettings {
	return &KeptSettings{
		Name: p.Name, AgentID: p.ID, Role: p.Role, Instructions: p.Instructions,
		AgentKind: p.AgentKind, AgentModel: p.AgentModel, AgentEffort: p.AgentEffort,
		AgentAccount: p.AgentAccount, RepoPath: p.RepoPath, Worktree: p.Worktree,
		PlatformCore: p.PlatformCore, AutocompactTokens: p.AutocompactTokens,
		PermissionMode: p.PermissionMode, RubricID: p.RubricID,
		SkillIDs:  append([]string{}, p.SkillIDs...),
		MemoryIDs: append([]string{}, p.MemoryIDs...),
	}
}

// Clone returns a copy that shares nothing with k; nil stays nil.
func (k *KeptSettings) Clone() *KeptSettings {
	if k == nil {
		return nil
	}
	out := *k
	out.SkillIDs = slices.Clone(k.SkillIDs)
	out.MemoryIDs = slices.Clone(k.MemoryIDs)
	return &out
}

// PausedReason is why the upgrade that archived the named agents switched a
// schedule or trigger off; "" when it did not.
type PausedReason = string

const (
	// PausedAgentArchived: its named agent had been archived earlier, so its
	// runs were refused. The agent's settings are kept.
	PausedAgentArchived PausedReason = "agent_archived"
	// PausedAgentMissing: its named agent no longer exists, so nothing could
	// be kept.
	PausedAgentMissing PausedReason = "agent_missing"
	// PausedAgentOtherProject: its named agent belonged to another project,
	// whose text never reaches this one.
	PausedAgentOtherProject PausedReason = "agent_other_project"
)

// ArchivedAgents says what the upgrade did when it archived the named agents:
// how many, when, and how many schedules and triggers wait for a person.
type ArchivedAgents struct {
	Count int `json:"count"`
	// ArchivedAt is nil when the upgrade archived none.
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
	// Kept counts the schedules and triggers that run with kept settings,
	// Paused those the upgrade switched off and nobody switched on again.
	Kept   int `json:"kept"`
	Paused int `json:"paused"`
}
