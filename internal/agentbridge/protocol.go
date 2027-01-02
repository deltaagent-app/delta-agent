// Package agentbridge keeps an agent that speaks structured messages alive in
// a task's pane and lets the server drive it over a private Unix socket:
// `codex app-server`, `claude --print` with stream-json both ways, or any
// agent that speaks the Agent Client Protocol (ACP).
//
// The bridge runs in the pane (`delta-agent codex-bridge`), starts the agent
// on plain pipes and is its only client. The pane outlives the server, so the
// agent does too: a server that restarts connects to the socket again and
// reads where the agent is. What it is asking, which turn runs and how the
// last one ended are told only once; the bridge remembers just that.
//
// The bridge decides nothing. A running bridge keeps its old code when the
// server is updated, so the meaning of a request (which question it is, what
// may be answered) lives in the server.
//
// Both sides write one JSON object per line. The bridge sends its whole State
// on connect and after every change, and a Reply to each Command. A change a
// command caused is always sent before the command's reply.
package agentbridge

import "encoding/json"

// Version is the protocol spoken over the socket.
const Version = 1

// Spec.Agent of Claude Code, and of an agent that speaks ACP.
const (
	AgentClaude = "claude"
	AgentACP    = "acp"
)

// Subcommand is the delta-agent command that runs a bridge: `--spec FILE`. It
// has the name of the first agent, which older runners know it by.
const Subcommand = "codex-bridge"

// Spec is how the bridge is started: a private file the server writes, so
// that long arguments never pass through the pane's shell.
type Spec struct {
	Version int    `json:"version"`
	Socket  string `json:"socket"`
	// Exit is a file the bridge leaves saying how the agent ended, for a
	// server that was not connected then.
	Exit string `json:"exit,omitempty"`
	// Agent is the protocol spoken with the agent: "" for Codex, AgentClaude
	// or AgentACP.
	Agent string `json:"agent,omitempty"`
	// Name is an ACP agent for a person, and LogDir the folder for the log of
	// its session (internal/acp).
	Name   string `json:"name,omitempty"`
	LogDir string `json:"log_dir,omitempty"`
	// Thread is the conversation where the command line names it already.
	Thread string `json:"thread,omitempty"`
	// Command and Args start the agent. Command is the run's wrapper when
	// the run has one: isolation is the wrapper's, not the bridge's.
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// ClientName, ClientTitle and ClientVersion name Delta Agent to Codex and
	// to an ACP agent.
	ClientName    string `json:"client_name"`
	ClientTitle   string `json:"client_title"`
	ClientVersion string `json:"client_version"`
}

// State is all the server needs to know about the agent.
type State struct {
	Version int `json:"version"`
	// Ready is set once the agent answered its first message.
	Ready bool `json:"ready"`
	// Exited is set when the agent ended, with Exit saying how and the end
	// of what it wrote to stderr. The bridge ends right after.
	Exited bool   `json:"exited,omitempty"`
	Exit   string `json:"exit,omitempty"`
	// Thread is the conversation the server started or resumed.
	Thread string `json:"thread,omitempty"`
	// Info is what an ACP agent said about itself (acp.InitializeResult).
	Info json.RawMessage `json:"info,omitempty"`
	// Mode is Claude's permission mode, as it last said.
	Mode string `json:"mode,omitempty"`
	// Usage is the plan usage Claude last reported, as it sent it.
	Usage json.RawMessage `json:"usage,omitempty"`
	// Active and Flags are the thread's status as the agent reports it.
	Active bool     `json:"active,omitempty"`
	Flags  []string `json:"flags,omitempty"`
	// Turn is the turn that runs, "" for none, and Last the one that ended
	// last.
	Turn string `json:"turn,omitempty"`
	Last *Turn  `json:"last,omitempty"`
	// Requests are the requests the agent waits on, oldest first.
	Requests []Request `json:"requests,omitempty"`
	// Kept is what the server last asked the bridge to keep for it.
	Kept json.RawMessage `json:"kept,omitempty"`
}

// Turn is a turn that ended.
type Turn struct {
	ID string `json:"id"`
	// Status is completed, interrupted or failed.
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	// ErrorKind is the agent's own name for the error (Codex:
	// "usageLimitExceeded", Claude: "rate_limit", ACP: "auth_required" or
	// why the turn stopped).
	ErrorKind string `json:"error_kind,omitempty"`
}

// Request is a request of the agent that a client has to answer.
type Request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	// Changes are the files of the edit a file approval is about: the
	// approval itself names only the item.
	Changes []Change `json:"changes,omitempty"`
	// Call is what an ACP agent told before of the tool call it asks about
	// (acp.PermissionCall).
	Call json.RawMessage `json:"call,omitempty"`
}

// Change is one file of an edit.
type Change struct {
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Moved string `json:"moved,omitempty"`
	// Diff is cut at maxDiff bytes, with Cut set.
	Diff string `json:"diff,omitempty"`
	Cut  bool   `json:"cut,omitempty"`
}

// Command is what the server sends. Exactly one of Method, Answer and Keep is
// set.
type Command struct {
	ID int64 `json:"id"`
	// Method and Params are a call for the agent. Codex and an ACP agent get
	// it as it is. For Claude it is a control request. MethodUser, with a
	// UserMessage, is for Claude and ACP, and ACP's session/cancel takes no
	// params.
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	// Answer is the id of the request answered, with Result or Error.
	Answer json.RawMessage `json:"answer,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
	// Keep replaces State.Kept.
	Keep json.RawMessage `json:"keep,omitempty"`
}

// MethodUser is the Command.Method that gives the agent a message, with a
// UserMessage. It is answered once the message is written.
const MethodUser = "user"

// UserMessage is a message for the agent. ID is a UUID of its own.
type UserMessage struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// RPCError is a JSON-RPC error.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return e.Message }

// Codes of the bridge's own errors.
const (
	// CodeNotPending answers an Answer to a request that is no longer open.
	CodeNotPending = -32001
	// CodeExited answers what came after the agent ended.
	CodeExited = -32002
)

// fromBridge is one line the bridge writes: a State or a Reply.
type fromBridge struct {
	State  *State          `json:"state,omitempty"`
	ID     int64           `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// rpcMessage is one line of a JSON-RPC agent.
type rpcMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}
