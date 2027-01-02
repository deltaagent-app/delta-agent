package model

import "time"

// SandboxQuestionKind is what a sandboxed run asks a person for.
type SandboxQuestionKind string

const (
	// SandboxQuestionHost: a host that no list opens.
	SandboxQuestionHost SandboxQuestionKind = "host"
	// SandboxQuestionPush: the task's branch to the Git host.
	SandboxQuestionPush SandboxQuestionKind = "push"
	// SandboxQuestionTool: a call of a connection's tool.
	SandboxQuestionTool SandboxQuestionKind = "tool"
	// SandboxQuestionConnection: an API connection, with its credentials.
	SandboxQuestionConnection SandboxQuestionKind = "connection"
)

// SandboxQuestionStatus is where a question stands.
type SandboxQuestionStatus string

const (
	SandboxQuestionPending SandboxQuestionStatus = "pending"
	SandboxQuestionAllowed SandboxQuestionStatus = "allowed"
	SandboxQuestionDenied  SandboxQuestionStatus = "denied"
)

// What a yes holds for (SandboxQuestion.Scope).
const (
	SandboxScopeTask    = "task"
	SandboxScopeProject = "project"
)

// SandboxQuestion is a run in the sandbox asking a person for something that
// would leave it. Host, Address, Tool, Input, Reason and Doing come from the agent or from
// what it ran: text nobody checked, to be shown as it is and never as markup.
type SandboxQuestion struct {
	ID        string              `json:"id"`
	ProjectID string              `json:"project_id"`
	TaskID    string              `json:"task_id"`
	RunID     string              `json:"run_id"`
	Kind      SandboxQuestionKind `json:"kind"`

	// Host and Port are what a host question is about. Private says that the
	// name leads to a private network, or with Own to the machine the task
	// runs on, at Address.
	Host    string `json:"host,omitempty"`
	Port    int    `json:"port,omitempty"`
	Private bool   `json:"private,omitempty"`
	Own     bool   `json:"own_machine,omitempty"`
	Address string `json:"address,omitempty"`

	// Branch and Commit are what a push question is about: a yes pushes that
	// commit and no later one. Commits counts what it adds, 0 when unknown.
	Branch  string `json:"branch,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Commits int    `json:"commits,omitempty"`

	// ConnectionID and Connection are the connection a tool or connection
	// question is about. Tool is the tool, and Input what the agent wants to
	// call it with, masked; InputCut says that there was more of it.
	// Fingerprint is the form of the tool that the answer holds for.
	ConnectionID string `json:"connection_id,omitempty"`
	Connection   string `json:"connection,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Input        string `json:"input,omitempty"`
	InputCut     bool   `json:"input_cut,omitempty"`
	Fingerprint  string `json:"-"`

	// Reason is the agent's own, for a push or a connection. Doing is what it was busy with.
	Reason string `json:"reason,omitempty"`
	Doing  string `json:"doing,omitempty"`

	Status SandboxQuestionStatus `json:"status"`
	// Scope is what a yes holds for.
	Scope string `json:"scope,omitempty"`
	// DecidedBy is the account that answered, empty for the operator.
	DecidedBy string `json:"decided_by,omitempty"`
	// Outcome says what went wrong with an allowed push.
	Outcome   string     `json:"outcome,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	// ToldAt is when the agent heard the answer.
	ToldAt *time.Time `json:"told_at,omitempty"`
}
