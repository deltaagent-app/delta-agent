package model

import "time"

// Where a project's tasks run, which whoever creates the project chooses and an
// admin can change (SandboxPlan, SandboxMove). Neither is the default. A task
// keeps where its run started (Run.SandboxState).
const (
	// SandboxStateOn is Delta Agent's sandbox.
	SandboxStateOn = "sandbox"
	// SandboxStateHost is the host: the permission flags of each agent CLI
	// decide what a task may do there. A task without a project runs there too.
	SandboxStateHost = "host"
)

// What the host was called before it was one state: a project that had not
// moved, and one that an admin took out of the sandbox with a reason. Rows
// written then keep them, and a request may still use them.
const (
	sandboxStateOff     = "off"
	sandboxStateOutside = "outside"
)

// SandboxBack was how a request asked to leave the sandbox again. It is
// SandboxStateHost for a project in the sandbox.
const SandboxBack = "back"

// SandboxStateOf is state under the name it has now.
func SandboxStateOf(state string) string {
	if state == sandboxStateOff || state == sandboxStateOutside {
		return SandboxStateHost
	}
	return state
}

// HostNote is what an admin wrote about a project running on the host, such as
// why. A run keeps the one it started under.
type HostNote struct {
	Note string    `json:"note"`
	ByID string    `json:"by_id,omitempty"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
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

	// Onto the host: restored, or left as it is because somebody changed it
	// since or made it since. SandboxEffectCustomAgent: only a sandbox holds an
	// agent a person added to a mode, so it gets its own settings.
	SandboxEffectRestored    = "restored"
	SandboxEffectEdited      = "edited_since"
	SandboxEffectMadeSince   = "made_since"
	SandboxEffectCustomAgent = "custom_agent"
	SandboxEffectHostRemoved = "host_removed"
	SandboxEffectToolUnset   = "tool_unset"
	SandboxEffectRuleWorks   = "rule_works"

	// A mode that stays as it is and means something else on the host.
	SandboxEffectOnHostReadOnly   = "on_host_read_only"
	SandboxEffectOnHostAsk        = "on_host_ask"
	SandboxEffectOnHostUnattended = "on_host_unattended"
	SandboxEffectOnHostFull       = "on_host_full"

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

// SandboxPlan is a change of where a project runs before it is made: every
// value it changes. The move itself is made from the same plan, and refused when
// Revision is no longer this one.
type SandboxPlan struct {
	ProjectID string          `json:"project_id"`
	From      string          `json:"from"`
	To        string          `json:"to"`
	Revision  string          `json:"revision"`
	Changes   []SandboxChange `json:"changes"`
	// Hosts is the project's list after the move.
	Hosts []string `json:"hosts"`
	// Note is the one on a project on the host now. Restores is the one it had
	// there before, which a move to the host puts back unless it brings its own.
	Note     *HostNote `json:"note,omitempty"`
	Restores *HostNote `json:"restores,omitempty"`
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
	// Note is the one the move brought, for the host.
	Note string `json:"note,omitempty"`
	// Before is the note the project had until then.
	Before  *HostNote       `json:"before,omitempty"`
	Changes []SandboxChange `json:"changes"`
	ByID    string          `json:"by_id,omitempty"`
	By      string          `json:"by,omitempty"`
	At      time.Time       `json:"at"`
	// Undoes is the move that this one took back, and UndoneAt when a later
	// one restored what this one changed.
	Undoes   string     `json:"undoes,omitempty"`
	UndoneAt *time.Time `json:"undone_at,omitempty"`
}

// SandboxState is where the project's new runs work.
func (p *Project) SandboxState() string {
	if p != nil && p.Sandbox {
		return SandboxStateOn
	}
	return SandboxStateHost
}

// SandboxState is where the run works: what it started with, whatever its
// project does now.
func (r *Run) SandboxState() string {
	if r != nil && r.Sandbox != nil {
		return SandboxStateOn
	}
	return SandboxStateHost
}
