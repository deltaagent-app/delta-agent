package herdr

import "encoding/json"

// Pong is the response to a ping request.
type Pong struct {
	Version      string         `json:"version"`
	Protocol     int            `json:"protocol"`
	Capabilities map[string]any `json:"capabilities"`
}

// Snapshot is the full session graph returned by session.snapshot.
//
// It is the source of truth on boot and for periodic drift correction. It is
// deliberately not a subscription: events must be subscribed to separately.
type Snapshot struct {
	Agents             []Agent     `json:"agents"`
	Panes              []Pane      `json:"panes"`
	Workspaces         []Workspace `json:"workspaces"`
	Tabs               []Tab       `json:"tabs"`
	FocusedWorkspaceID string      `json:"focused_workspace_id"`
	FocusedTabID       string      `json:"focused_tab_id"`
	FocusedPaneID      string      `json:"focused_pane_id"`
	Protocol           int         `json:"protocol"`
	Version            string      `json:"version"`
}

// Workspace is one Herdr workspace.
type Workspace struct {
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	Focused     bool   `json:"focused"`
	PaneCount   int    `json:"pane_count"`
	TabCount    int    `json:"tab_count"`
	ActiveTabID string `json:"active_tab_id"`
	AgentStatus string `json:"agent_status"`
}

// Tab is one tab inside a workspace.
type Tab struct {
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	Focused     bool   `json:"focused"`
	PaneCount   int    `json:"pane_count"`
	AgentStatus string `json:"agent_status"`
}

// Pane is one terminal pane.
type Pane struct {
	PaneID        string `json:"pane_id"`
	TerminalID    string `json:"terminal_id"`
	WorkspaceID   string `json:"workspace_id"`
	TabID         string `json:"tab_id"`
	Cwd           string `json:"cwd"`
	ForegroundCwd string `json:"foreground_cwd"`
	AgentStatus   string `json:"agent_status"`
	Revision      int    `json:"revision"`
}

// AgentSession is Herdr's reference to the coding agent's native session.
type AgentSession struct {
	Source string `json:"source"`
	Agent  string `json:"agent"`
	Kind   string `json:"kind"`
	Value  string `json:"value"`
}

// Agent is a coding agent detected in a pane.
type Agent struct {
	TerminalID     string        `json:"terminal_id"`
	Agent          string        `json:"agent"`
	AgentStatus    string        `json:"agent_status"`
	WorkspaceID    string        `json:"workspace_id"`
	TabID          string        `json:"tab_id"`
	PaneID         string        `json:"pane_id"`
	Cwd            string        `json:"cwd"`
	ForegroundCwd  string        `json:"foreground_cwd"`
	TerminalTitle  string        `json:"terminal_title"`
	Focused        bool          `json:"focused"`
	StateChangeSeq int64         `json:"state_change_seq"`
	Revision       int           `json:"revision"`
	Session        *AgentSession `json:"agent_session,omitempty"`
}

// ReadResult is a pane buffer read.
type ReadResult struct {
	PaneID      string `json:"pane_id"`
	WorkspaceID string `json:"workspace_id"`
	TabID       string `json:"tab_id"`
	Source      string `json:"source"`
	Format      string `json:"format"`
	Text        string `json:"text"`
	Revision    int64  `json:"revision"`
}

// Event is an unsolicited notification pushed by the server.
//
// The wire frame has no request id; Event and Data mirror the frame's "event"
// and "data" members. Known events include pane.agent_status_changed,
// pane.exited, workspace_created and workspace_closed.
type Event struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// AgentStatusEvent is the data payload of a pane.agent_status_changed event.
type AgentStatusEvent struct {
	PaneID       string `json:"pane_id"`
	WorkspaceID  string `json:"workspace_id"`
	Agent        string `json:"agent"`
	AgentStatus  string `json:"agent_status"`
	Title        string `json:"title"`
	DisplayAgent string `json:"display_agent"`
}

// Subscription selects events to receive. Pane-scoped event types require a
// PaneID; Herdr has no global agent-status stream.
type Subscription struct {
	Type   string `json:"type"`
	PaneID string `json:"pane_id,omitempty"`
}

// WorkspaceCreateParams are the parameters of workspace.create.
type WorkspaceCreateParams struct {
	Cwd   string `json:"cwd,omitempty"`
	Label string `json:"label,omitempty"`
	Focus bool   `json:"focus,omitempty"`
	// Env sets environment variables for the launched shell and every process
	// started in it. It is how a Claude run on an added account selects that
	// account through CLAUDE_CONFIG_DIR.
	Env map[string]string `json:"env,omitempty"`
}

// AgentStartParams are the parameters of agent.start.
//
// Binary is the executable to type instead of Kind. Delta Agent's built-in host
// types it and keeps Kind for the agent's identity, detection and status;
// herdr ignores it and types the kind's canonical executable. Delta Agent sets it
// only when the command differs from Kind, so herdr sees its protocol-22
// params unchanged for built-in kinds.
type AgentStartParams struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Binary    string   `json:"binary,omitempty"`
	PaneID    string   `json:"pane_id"`
	TimeoutMS int      `json:"timeout_ms,omitempty"`
	Args      []string `json:"args,omitempty"`
}

// AgentPromptParams are the parameters of agent.prompt.
//
// When Wait is non-nil the server blocks until one of the requested states is
// reached (or the wait times out) before answering.
type AgentPromptParams struct {
	Target string      `json:"target"`
	Text   string      `json:"text"`
	Wait   *PromptWait `json:"wait,omitempty"`
}

// PromptWait controls the server-side wait performed by agent.prompt.
type PromptWait struct {
	Until     []string `json:"until,omitempty"`
	TimeoutMS int      `json:"timeout_ms,omitempty"`
}

// AgentReadParams are the parameters of agent.read.
//
// Source defaults to "recent_unwrapped" when empty. Lines limits the number of
// returned lines; zero means the server default. Format is "text" (the
// default: escape sequences stripped) or "ansi" (SGR styling kept, which the
// dialog parser needs to tell which option is highlighted).
type AgentReadParams struct {
	Target string `json:"target"`
	Source string `json:"source"`
	Lines  int    `json:"lines,omitempty"`
	Format string `json:"format,omitempty"`
}

// AgentWaitParams are the parameters of agent.wait.
type AgentWaitParams struct {
	Target    string   `json:"target"`
	Until     []string `json:"until,omitempty"`
	TimeoutMS int      `json:"timeout_ms,omitempty"`
}

// ProcessInfo is the result of pane.process_info. ShellPID and
// ForegroundPGID are nil when herdr cannot read them.
type ProcessInfo struct {
	PaneID              string    `json:"pane_id"`
	ShellPID            *int      `json:"shell_pid"`
	ForegroundPGID      *int      `json:"foreground_process_group_id"`
	ForegroundProcesses []Process `json:"foreground_processes"`
}

// Process is one process in a pane's foreground process group.
type Process struct {
	PID  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
}
