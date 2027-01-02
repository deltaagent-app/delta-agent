// Package acp holds what Delta Agent speaks of the Agent Client Protocol
// (ACP), version 1, and the log it keeps of a session.
//
// An ACP agent reads and writes one JSON-RPC 2.0 message per line on stdin
// and stdout. It reports messages, thinking, tool calls and usage, and asks
// for permission, so there is no screen to read. internal/agentbridge drives
// such an agent; it writes the EventLog, which internal/transcript reads.
//
// This package is stdlib-only.
package acp

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// ProtocolVersion is the ACP version spoken here.
const ProtocolVersion = 1

// Methods of ACP.
const (
	MethodInitialize        = "initialize"
	MethodSessionNew        = "session/new"
	MethodSessionLoad       = "session/load"
	MethodSessionResume     = "session/resume"
	MethodSessionPrompt     = "session/prompt"
	MethodSessionCancel     = "session/cancel"
	MethodSessionSetOption  = "session/set_config_option"
	MethodSessionUpdate     = "session/update"
	MethodRequestPermission = "session/request_permission"
	MethodCancelRequest     = "$/cancel_request"
)

// Error codes of JSON-RPC and of ACP itself.
const (
	ErrCodeMethodNotFound   = -32601
	ErrCodeAuthRequired     = -32000
	ErrCodeRequestCancelled = -32800
)

// Kinds of SessionUpdate.
const (
	UpdateAgentMessage = "agent_message_chunk"
	UpdateAgentThought = "agent_thought_chunk"
	UpdateToolCall     = "tool_call"
	UpdateToolUpdate   = "tool_call_update"
	UpdatePlan         = "plan"
	UpdateUsage        = "usage_update"
	UpdateConfig       = "config_option_update"
)

// States of a tool call.
const (
	ToolPending   = "pending"
	ToolCompleted = "completed"
	ToolFailed    = "failed"
)

// Permission option kinds.
const (
	PermissionAllowOnce    = "allow_once"
	PermissionAllowAlways  = "allow_always"
	PermissionRejectOnce   = "reject_once"
	PermissionRejectAlways = "reject_always"
)

// Permission outcomes.
const (
	OutcomeSelected  = "selected"
	OutcomeCancelled = "cancelled"
)

// Why a turn ended (PromptResult.StopReason). Any other reason is an end the
// agent did not choose.
const (
	StopEndTurn   = "end_turn"
	StopCancelled = "cancelled"
	StopRefusal   = "refusal"
)

// RPCMessage is a request, a response or a notification.
type RPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

// InitializeParams opens the connection. ClientCapabilities stays empty:
// Delta Agent serves the agent no files and no terminals, which would run
// outside the run's isolation.
type InitializeParams struct {
	ProtocolVersion    int            `json:"protocolVersion"`
	ClientCapabilities struct{}       `json:"clientCapabilities"`
	ClientInfo         Implementation `json:"clientInfo"`
}

// Implementation names a client or an agent.
type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// InitializeResult is what the agent says about itself.
type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
}

// AgentCapabilities are the optional parts of ACP the agent has.
type AgentCapabilities struct {
	LoadSession         bool            `json:"loadSession"`
	MCPCapabilities     MCPCapabilities `json:"mcpCapabilities"`
	SessionCapabilities struct {
		// Resume is there, and empty, when the agent has session/resume.
		Resume *struct{} `json:"resume"`
	} `json:"sessionCapabilities"`
}

// MCPCapabilities are the transports of an MCP server the agent knows beside
// stdio, which every agent has.
type MCPCapabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

// StdioServer is an MCP server the agent starts. It is the one kind without a
// type.
type StdioServer struct {
	Name    string      `json:"name"`
	Command string      `json:"command"`
	Args    []string    `json:"args"`
	Env     []NameValue `json:"env"`
}

// RemoteServer is an MCP server at an address. Type is http or sse.
type RemoteServer struct {
	Type    string      `json:"type"`
	Name    string      `json:"name"`
	URL     string      `json:"url"`
	Headers []NameValue `json:"headers"`
}

// NameValue is a variable or a header of an MCP server.
type NameValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// SessionParams opens a session: a new one without SessionID, else the one
// named, with session/load or session/resume.
type SessionParams struct {
	SessionID string `json:"sessionId,omitempty"`
	Cwd       string `json:"cwd"`
	// MCPServers holds a StdioServer or a RemoteServer each. It is never nil:
	// agents want the list.
	MCPServers []any `json:"mcpServers"`
}

// SessionResult answers it. Only session/new names the session.
type SessionResult struct {
	SessionID     string         `json:"sessionId"`
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// ConfigOption is a setting of the session, such as its model.
type ConfigOption struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	// CurrentValue is a string, or a boolean for a switch.
	CurrentValue json.RawMessage `json:"currentValue"`
	// Options are the values to choose from, or groups of them (Values).
	Options json.RawMessage `json:"options,omitempty"`
}

// Current is the value of a setting that is no switch.
func (o ConfigOption) Current() string {
	var value string
	_ = json.Unmarshal(o.CurrentValue, &value)
	return value
}

// Values are the values the setting takes, in the agent's order.
func (o ConfigOption) Values() []string {
	type choice struct {
		Value string `json:"value"`
	}
	var entries []struct {
		choice
		Options []choice `json:"options"`
	}
	_ = json.Unmarshal(o.Options, &entries)
	var out []string
	for _, e := range entries {
		for _, c := range append([]choice{e.choice}, e.Options...) {
			if c.Value != "" {
				out = append(out, c.Value)
			}
		}
	}
	return out
}

// ModelOption is the setting that holds the session's model, nil for none.
func ModelOption(options []ConfigOption) *ConfigOption {
	for i, o := range options {
		if o.Category == "model" || (o.Category == "" && o.ID == "model") {
			return &options[i]
		}
	}
	return nil
}

// ModelOf is the model options say the session uses, "" when they do not.
func ModelOf(options []ConfigOption) string {
	if o := ModelOption(options); o != nil {
		return o.Current()
	}
	return ""
}

// SetOptionParams changes a setting of a session. The answer has all of them
// (SessionResult.ConfigOptions): one can change another.
type SetOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// ContentBlock is a piece of a prompt or a message.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	URI  string `json:"uri,omitempty"`
}

// PromptParams starts a turn.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// PromptResult ends it.
type PromptResult struct {
	StopReason string `json:"stopReason"`
	// Usage is of this turn. It is no part of ACP version 1, but agents
	// send it.
	Usage *Usage `json:"usage,omitempty"`
}

// SessionCancelParams ends the running turn of a session.
type SessionCancelParams struct {
	SessionID string `json:"sessionId"`
}

// SessionUpdateParams carries one update of a session.
type SessionUpdateParams struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// SessionUpdate is any update of a session; Type says which members count.
type SessionUpdate struct {
	Type string `json:"sessionUpdate"`
	// MessageID tells the chunks of one message from those of the next.
	MessageID string `json:"messageId,omitempty"`
	// Content is a ContentBlock of a message, and a list of ToolContent of a
	// tool call.
	Content json.RawMessage `json:"content,omitempty"`
	ToolCall
	Entries       []PlanEntry    `json:"entries,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	// Used and Size are the context window, and Cost is what the session
	// cost so far.
	Used int64 `json:"used,omitempty"`
	Size int64 `json:"size,omitempty"`
	Cost *Cost `json:"cost,omitempty"`
}

// Text is the text of a message's chunk.
func (u SessionUpdate) Text() string {
	var block ContentBlock
	if json.Unmarshal(u.Content, &block) != nil {
		return ""
	}
	return block.Text
}

// maxLogged is the most one update takes in the log.
const maxLogged = 1 << 20

// ForLog is u without what the log does not need: the raw output of a tool
// whose content says it already, the values a setting could have, and anything
// huge, such as an image.
func (u SessionUpdate) ForLog() *SessionUpdate {
	u.ConfigOptions = slices.Clone(u.ConfigOptions)
	for i := range u.ConfigOptions {
		u.ConfigOptions[i].Options = nil
	}
	if Given(u.Content) && u.ToolCallID != "" {
		u.RawOutput = nil
	}
	if len(u.Content)+len(u.RawInput)+len(u.RawOutput) <= maxLogged {
		return &u
	}
	for _, raw := range []*json.RawMessage{&u.Content, &u.RawInput, &u.RawOutput} {
		if n := len(*raw); n > maxLogged/4 {
			note := ContentBlock{Type: "text", Text: fmt.Sprintf("(%d bytes, too much to keep)", n)}
			var v any = note.Text
			if raw == &u.Content {
				if v = note; u.ToolCallID != "" {
					v = []ToolContent{{Type: "content", Content: note}}
				}
			}
			*raw, _ = json.Marshal(v)
		}
	}
	return &u
}

// ToolCall is what the agent tells of a tool call, in an update or in a
// permission request. Its content is the Content of whatever carries it.
type ToolCall struct {
	ToolCallID string `json:"toolCallId,omitempty"`
	// Name is the tool's own name. It is no part of ACP, but agents send it.
	Name  string `json:"name,omitempty"`
	Title string `json:"title,omitempty"`
	// Kind is read, edit, delete, move, search, execute, think, fetch,
	// switch_mode or other.
	Kind      string          `json:"kind,omitempty"`
	Status    string          `json:"status,omitempty"`
	RawInput  json.RawMessage `json:"rawInput,omitempty"`
	RawOutput json.RawMessage `json:"rawOutput,omitempty"`
	Locations []ToolLocation  `json:"locations,omitempty"`
}

// Merge takes over what a later word on the same call says: what it leaves
// out stays.
func (t *ToolCall) Merge(u ToolCall) {
	for _, m := range []struct {
		to   *string
		from string
	}{{&t.ToolCallID, u.ToolCallID}, {&t.Name, u.Name}, {&t.Title, u.Title}, {&t.Kind, u.Kind}, {&t.Status, u.Status}} {
		if m.from != "" {
			*m.to = m.from
		}
	}
	if Given(u.RawInput) {
		t.RawInput = u.RawInput
	}
	if Given(u.RawOutput) {
		t.RawOutput = u.RawOutput
	}
	if u.Locations != nil {
		t.Locations = u.Locations
	}
}

// Given reports whether raw holds anything: agents send null and {} for what
// they do not know yet.
func Given(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", "{}", "[]", `""`:
		return false
	}
	return true
}

// ToolLocation is a file a tool call touches.
type ToolLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// ToolContent is something a tool call produced: content, or a diff.
type ToolContent struct {
	Type    string       `json:"type"`
	Content ContentBlock `json:"content"`
	Path    string       `json:"path"`
	OldText string       `json:"oldText"`
	NewText string       `json:"newText"`
}

// ToolContents reads the content of a tool call.
func ToolContents(raw json.RawMessage) []ToolContent {
	var out []ToolContent
	_ = json.Unmarshal(raw, &out)
	return out
}

// PlanEntry is one step of the agent's plan.
type PlanEntry struct {
	Content string `json:"content"`
	Status  string `json:"status,omitempty"`
}

// Cost is an amount of money.
type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// Usage counts the tokens of a turn.
type Usage struct {
	InputTokens       int64 `json:"inputTokens,omitempty"`
	OutputTokens      int64 `json:"outputTokens,omitempty"`
	ThoughtTokens     int64 `json:"thoughtTokens,omitempty"`
	CachedReadTokens  int64 `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens int64 `json:"cachedWriteTokens,omitempty"`
	TotalTokens       int64 `json:"totalTokens,omitempty"`
}

// PermissionParams asks whether a tool call may run.
type PermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  PermissionCall     `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// PermissionCall is the tool call asked about.
type PermissionCall struct {
	ToolCall
	Content json.RawMessage `json:"content,omitempty"`
}

// PermissionOption is one answer the agent takes.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionResult answers a PermissionParams.
type PermissionResult struct {
	Outcome PermissionOutcome `json:"outcome"`
}

// PermissionOutcome is the option chosen, or that the turn was cancelled.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// Kinds of LogEntry.
const (
	// LogOpen begins the log of a process that opened the session.
	LogOpen = "open"
	// LogUser is a message given to the agent.
	LogUser = "user"
	// LogUpdate is a session/update of the agent.
	LogUpdate = "update"
	// LogPermission is a permission the agent asked for.
	LogPermission = "permission"
	// LogTurn is the end of a turn.
	LogTurn = "turn"
	// LogEnd is the end of the agent's process.
	LogEnd = "end"
)

// LogEntry is one line of an EventLog.
type LogEntry struct {
	Time time.Time `json:"time"`
	Type string    `json:"type"`
	// Text is the message of a LogUser.
	Text string `json:"text,omitempty"`
	// Model is the session's model, in a LogOpen.
	Model  string         `json:"model,omitempty"`
	Update *SessionUpdate `json:"update,omitempty"`
	// Call is what a LogPermission is about.
	Call *ToolCall `json:"call,omitempty"`
	// Usage is of the turn that ended, in a LogTurn.
	Usage *Usage `json:"usage,omitempty"`
}
