// Package acp implements the Agent Client Protocol (ACP) JSON-RPC 2.0 framing,
// messages, client session loop, and structured event-log recording.
//
// An ACP-compatible coding agent speaks newline-delimited JSON-RPC 2.0 over
// stdio, reporting messages, thinking, tool calls, usage, and structured
// permission requests instead of requiring terminal screen scraping.
//
// This package is stdlib-only.
package acp

import (
	"encoding/json"
	"fmt"
	"time"
)

// ProtocolVersion is the ACP protocol version spoken by this client.
const ProtocolVersion = 1

// JSON-RPC 2.0 method names defined by ACP.
const (
	MethodInitialize        = "initialize"
	MethodSessionNew        = "session/new"
	MethodSessionLoad       = "session/load"
	MethodSessionPrompt     = "session/prompt"
	MethodSessionCancel     = "session/cancel"
	MethodSessionUpdate     = "session/update"
	MethodRequestPermission = "session/request_permission"
)

// Standard JSON-RPC 2.0 error codes.
const (
	ErrCodeParse          = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternal       = -32603
)

// Session update discriminators.
const (
	UpdateAgentMessage = "agent_message_chunk"
	UpdateAgentThought = "agent_thought_chunk"
	UpdateUserMessage  = "user_message_chunk"
	UpdateToolCall     = "tool_call"
	UpdateToolUpdate   = "tool_call_update"
	UpdatePlan         = "plan"
	UpdateUsage        = "usage_update"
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

// RPCMessage is a generic JSON-RPC 2.0 envelope (request, response, or
// notification).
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
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// InitializeParams is sent by the client during the ACP handshake.
type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities,omitempty"`
	ClientInfo         *Implementation    `json:"clientInfo,omitempty"`
}

// ClientCapabilities advertises what the host client supports.
type ClientCapabilities struct {
	FS       *FSCapabilities `json:"fs,omitempty"`
	Terminal bool            `json:"terminal,omitempty"`
}

// FSCapabilities describes optional filesystem capabilities.
type FSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile,omitempty"`
	WriteTextFile bool `json:"writeTextFile,omitempty"`
}

// Implementation names a client or agent build.
type Implementation struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// InitializeResult is returned by the agent during handshake.
type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities,omitempty"`
	AgentInfo         *Implementation   `json:"agentInfo,omitempty"`
}

// AgentCapabilities advertises optional agent features.
type AgentCapabilities struct {
	LoadSession bool `json:"loadSession,omitempty"`
}

// SessionNewParams creates a new ACP session.
type SessionNewParams struct {
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

// SessionLoadParams resumes an existing ACP session.
type SessionLoadParams struct {
	SessionID  string      `json:"sessionId"`
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

// MCPServer declares an MCP server passed into an ACP session.
type MCPServer struct {
	Name    string     `json:"name"`
	Command string     `json:"command,omitempty"`
	Args    []string   `json:"args,omitempty"`
	URL     string     `json:"url,omitempty"`
	Env     []EnvEntry `json:"env,omitempty"`
}

// EnvEntry is a name/value environment pair for an MCP server.
type EnvEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// SessionNewResult returns the new session id.
type SessionNewResult struct {
	SessionID string `json:"sessionId"`
}

// ContentBlock represents one prompt or message content block.
type ContentBlock struct {
	Type     string `json:"type"` // "text" | "image" | "resource_link"
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
}

// PromptParams sends a user turn to an ACP session.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// PromptResult is returned when a prompt turn settles.
type PromptResult struct {
	StopReason string `json:"stopReason,omitempty"`
	Usage      *Usage `json:"usage,omitempty"`
}

// SessionCancelParams cancels an active turn.
type SessionCancelParams struct {
	SessionID string `json:"sessionId"`
}

// SessionUpdateParams wraps a streaming session/update notification.
type SessionUpdateParams struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// SessionUpdate is a union of ACP session update payloads keyed by Type.
type SessionUpdate struct {
	Type       string            `json:"sessionUpdate"`
	Content    *ContentBlock     `json:"content,omitempty"`
	ToolCallID string            `json:"toolCallId,omitempty"`
	Title      string            `json:"title,omitempty"`
	Kind       string            `json:"kind,omitempty"`   // "read"|"edit"|"delete"|"move"|"search"|"execute"|"think"|"fetch"|"other"
	Status     string            `json:"status,omitempty"` // "pending"|"in_progress"|"completed"|"failed"
	RawInput   json.RawMessage   `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage   `json:"rawOutput,omitempty"`
	Locations  []ToolLocation    `json:"locations,omitempty"`
	Entries    []PlanEntry       `json:"entries,omitempty"`
	Usage      *Usage            `json:"usage,omitempty"`
	Model      string            `json:"model,omitempty"`
	Meta       map[string]any    `json:"_meta,omitempty"`
	Extra      []ToolCallContent `json:"toolContent,omitempty"`
}

// ToolLocation points to a file affected by a tool call.
type ToolLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// ToolCallContent carries optional structured output from a tool call.
type ToolCallContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content,omitempty"`
	Path    string        `json:"path,omitempty"`
	NewText string        `json:"newText,omitempty"`
}

// PlanEntry is one item in an ACP plan update.
type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status,omitempty"`
}

// Usage reports token and optional cost counts for an ACP turn or session.
type Usage struct {
	InputTokens       int     `json:"inputTokens,omitempty"`
	OutputTokens      int     `json:"outputTokens,omitempty"`
	CachedReadTokens  int     `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens int     `json:"cachedWriteTokens,omitempty"`
	TotalTokens       int     `json:"totalTokens,omitempty"`
	CostUSD           float64 `json:"costUsd,omitempty"`
	ContextUsed       int     `json:"contextUsed,omitempty"`
	ContextLimit      int     `json:"contextLimit,omitempty"`
}

// RequestPermissionParams is sent by the agent to ask the host/human before
// running a tool call.
type RequestPermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallSummary    `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// ToolCallSummary describes the pending tool call in a permission request.
type ToolCallSummary struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
	Locations  []ToolLocation  `json:"locations,omitempty"`
}

// PermissionOption is one choice presented to the human.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
}

// RequestPermissionResult wraps the client's chosen outcome.
type RequestPermissionResult struct {
	Outcome RequestPermissionOutcome `json:"outcome"`
}

// RequestPermissionOutcome is the outcome of a session/request_permission call.
type RequestPermissionOutcome struct {
	Outcome  string `json:"outcome"` // "selected" | "cancelled"
	OptionID string `json:"optionId,omitempty"`
}

// LogEntry is one timestamped JSONL record written by EventLog so
// transcript.acpAdapter can tail any ACP session as a native conversation.
type LogEntry struct {
	Time              time.Time                 `json:"time"`
	Type              string                    `json:"type"` // "user"|"update"|"permission_request"|"permission_response"|"usage"
	SessionID         string                    `json:"sessionId,omitempty"`
	Text              string                    `json:"text,omitempty"`
	Update            *SessionUpdate            `json:"update,omitempty"`
	Permission        *RequestPermissionParams  `json:"permission,omitempty"`
	PermissionOutcome *RequestPermissionOutcome `json:"permissionOutcome,omitempty"`
	Usage             *Usage                    `json:"usage,omitempty"`
	Model             string                    `json:"model,omitempty"`
}
