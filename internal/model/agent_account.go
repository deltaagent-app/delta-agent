package model

import "time"

// AgentAccount is one account a person can choose for a task: a Claude
// account, ChatGPT, OpenCode Go, an OpenCode provider plan, Antigravity CLI
// or a configured custom agent. AgentKinds are the platforms that account can
// run on, in preference order; DefaultAgentKind is the platform a new task on
// the account starts on unless the task overrides it.
type AgentAccount struct {
	// Kind is the account's kind: claude, codex, opencode, agy or a custom
	// agent kind.
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude, a provider id
	// (mistral, google) for OpenCode's providers, and "" for the accounts
	// that have one.
	Account string `json:"account"`
	// Label names the account for people: the Claude account's label, the
	// plan's name, or the custom agent's label.
	Label string `json:"label"`
	// AgentKinds are the enabled platforms whose runs can use the account.
	AgentKinds []string `json:"agent_kinds"`
	// DefaultAgentKind is the platform chosen for new tasks on this account,
	// or the first of AgentKinds when none is chosen or the chosen one is no
	// longer enabled.
	DefaultAgentKind string `json:"default_agent_kind"`
	// DefaultModel and DefaultEffort are what a new task on this account
	// starts with on DefaultAgentKind when neither the task, its template nor
	// its profile names one. Empty leaves the agent CLI's own default.
	DefaultModel  string     `json:"default_model,omitempty"`
	DefaultEffort string     `json:"default_effort,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}
