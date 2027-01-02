package model

import "time"

// Where a project's new runs work (SandboxPlan.From, SandboxMove.To, and for a
// task its SandboxState). SandboxStateOff is a project that has not moved: its
// tasks follow the permission flags of each agent CLI.
const (
	SandboxStateOff = "off"
	// SandboxStateOn runs them in Delta Agent's sandbox.
	SandboxStateOn = "sandbox"
	// SandboxStateOutside is the exception an admin set, with a reason
	// (SandboxException). They run as in a project that has not moved.
	SandboxStateOutside = "outside"
)

// SandboxBack asks to undo the last move: SandboxPlan.To then says where that
// leads.
const SandboxBack = "back"

// SandboxException is why a project runs outside the sandbox. Only an admin
// sets one. A run keeps the one it started under.
type SandboxException struct {
	Reason string    `json:"reason"`
	ByID   string    `json:"by_id,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

// What a SandboxChange is about.
const (
	SandboxChangeDefault    = "project_default"
	SandboxChangeUnattended = "project_unattended"
	SandboxChangeTemplate   = "template"
	SandboxChangeProfile    = "profile"
	SandboxChangeSchedule   = "schedule"
	SandboxChangeTrigger    = "trigger"
	SandboxChangeRule       = "rule"
	// SandboxChangeTrust is remembered folder trust for one agent, and
	// SandboxChangeNotice a warning of an agent's accepted for the server.
	SandboxChangeTrust  = "folder_trust"
	SandboxChangeNotice = "agent_notice"
)

// What changes, as a code the panel words (SandboxChange.Effect).
const (
	// Into the sandbox: one for each mode a row has today, and
	// SandboxEffectInherits for a row without one.
	SandboxEffectOwnRules    = "own_rules"
	SandboxEffectCommands    = "commands"
	SandboxEffectNoQuestions = "no_questions"
	SandboxEffectUnattended  = "unattended"
	SandboxEffectNoMachine   = "no_machine"
	SandboxEffectInherits    = "inherits"

	// An approval rule: its host goes on the project's list, is there
	// already, or is left out (it names this machine or a private network, the
	// list does not take it, or the list is full); or the rule stops.
	SandboxEffectHostAdded   = "host_added"
	SandboxEffectHostListed  = "host_listed"
	SandboxEffectHostPrivate = "host_private"
	SandboxEffectHostInvalid = "host_invalid"
	SandboxEffectHostFull    = "host_full"
	SandboxEffectRuleStops   = "rule_stops"
	// A rule for the tools of an MCP server allows those the project knows and
	// has not decided about; or all of them are decided, none is known yet, or
	// the server is no connection of the project and the rule stops.
	SandboxEffectToolAllowed = "tool_allowed"
	SandboxEffectToolDecided = "tool_decided"
	SandboxEffectToolUnknown = "tool_unknown"
	SandboxEffectToolStops   = "tool_stops"
	SandboxEffectRuleOff     = "rule_off"

	// Out of it: restored, or left as it is because somebody changed it since
	// or made it since. SandboxEffectCustomAgent: only a sandbox holds an
	// agent a person added to a mode, so it gets its own settings.
	SandboxEffectRestored    = "restored"
	SandboxEffectEdited      = "edited_since"
	SandboxEffectMadeSince   = "made_since"
	SandboxEffectCustomAgent = "custom_agent"
	SandboxEffectHostRemoved = "host_removed"
	SandboxEffectToolUnset   = "tool_unset"
	SandboxEffectRuleWorks   = "rule_works"

	// What an admin settled with the move, and what going back does with it.
	SandboxEffectTrusted      = "trusted"
	SandboxEffectTrustRemoved = "trust_removed"
	SandboxEffectAccepted     = "accepted"
	SandboxEffectStays        = "stays"
)

// SandboxChange is one value a move changes, or leaves as it is, and what that
// means. From and To are permission modes ("" follows the project's default).
type SandboxChange struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	// Name is the row's name, a rule's pattern or a trusted folder.
	Name string `json:"name,omitempty"`
	// Agent is the kind of agent the row names.
	Agent string `json:"agent,omitempty"`
	// Off marks a paused schedule or trigger.
	Off  bool   `json:"off,omitempty"`
	From string `json:"from"`
	To   string `json:"to"`
	// Choose is set where an admin has to say what To becomes.
	Choose bool   `json:"choose,omitempty"`
	Effect string `json:"effect"`
	// RuleKind and RuleMatch are a rule's, and Host what it puts on the
	// project's list, or takes off it again.
	RuleKind  string `json:"rule_kind,omitempty"`
	RuleMatch string `json:"rule_match,omitempty"`
	Host      string `json:"host,omitempty"`
	// Tools are those a tool rule allows, or that lose the setting again.
	Tools []SandboxTool `json:"tools,omitempty"`
}

// SandboxTool is a tool of a connection in the form that is allowed.
type SandboxTool struct {
	ConnectionID string `json:"connection_id"`
	Tool         string `json:"tool"`
	Fingerprint  string `json:"fingerprint"`
}

// SandboxTrustAsk is an agent that asks whether it may trust the project's
// folder, which stops the first task of each new sandbox home.
type SandboxTrustAsk struct {
	Agent   string `json:"agent"`
	Path    string `json:"path"`
	Trusted bool   `json:"trusted"`
}

// SandboxPlan is a move of a project before it is made: every value it
// changes. The move itself is made from the same plan, and refused when
// Revision is no longer this one.
type SandboxPlan struct {
	ProjectID string `json:"project_id"`
	From      string `json:"from"`
	To        string `json:"to"`
	// Back is set when the move undoes the last one (Undoes).
	Back     bool            `json:"back"`
	Revision string          `json:"revision"`
	Changes  []SandboxChange `json:"changes"`
	// Hosts is the project's list after the move.
	Hosts []string `json:"hosts"`
	// Exception is the one in force now, and Restores the one that going back
	// puts back.
	Exception *SandboxException `json:"exception,omitempty"`
	Restores  *SandboxException `json:"restores,omitempty"`
	// Undoes is the move that this one takes back.
	Undoes *SandboxMove `json:"undoes,omitempty"`
	// Trust lists the agents that ask about the project's folder; empty when
	// the folder is not known before a task starts. ClaudeWarning is the
	// warning Claude Code shows in every mode of the sandbox. Both only for a
	// move into it.
	Trust         []SandboxTrustAsk `json:"trust,omitempty"`
	ClaudeWarning *AgentNotice      `json:"claude_warning,omitempty"`
	// Queued tasks follow the project when they start; Live ones go on the
	// way they started. They are no part of Revision.
	Queued int `json:"queued"`
	Live   int `json:"live"`
}

// SandboxMove is the record of a move: who made it, when, and every value it
// changed.
type SandboxMove struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	From      string `json:"from"`
	To        string `json:"to"`
	Reason    string `json:"reason,omitempty"`
	// Exception is the one that was in force before the move.
	Exception *SandboxException `json:"exception,omitempty"`
	Changes   []SandboxChange   `json:"changes"`
	ByID      string            `json:"by_id,omitempty"`
	By        string            `json:"by,omitempty"`
	At        time.Time         `json:"at"`
	// Undoes is the move that this one took back, and UndoneAt when a later
	// one restored what this one changed.
	Undoes   string     `json:"undoes,omitempty"`
	UndoneAt *time.Time `json:"undone_at,omitempty"`
}

// SandboxState is where the project's new runs work.
func (p *Project) SandboxState() string {
	switch {
	case p == nil:
		return SandboxStateOff
	case p.Sandbox:
		return SandboxStateOn
	case p.SandboxException != nil:
		return SandboxStateOutside
	}
	return SandboxStateOff
}

// SandboxState is where the run works: what it started with, whatever its
// project does now.
func (r *Run) SandboxState() string {
	switch {
	case r == nil:
		return SandboxStateOff
	case r.Sandbox != nil:
		return SandboxStateOn
	case r.SandboxException != nil:
		return SandboxStateOutside
	}
	return SandboxStateOff
}
