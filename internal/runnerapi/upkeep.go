package runnerapi

import "time"

// The reads and cleanups the server's background jobs make on a runner's
// runs: the watch on an OpenCode run's own server, the Claude
// scratchpad cleanup of a finished task, and the recount of an ended Claude
// run's log. A transcript open may also bound the search for a log by the
// brief to the run's end (TranscriptOpenRequest.Until), which the recovery
// of an ended run's conversation needs.

// FeatureUpkeep is the hello feature of a runner that serves the operations
// below and honours TranscriptOpenRequest.Until. A runner without it is
// left out of those jobs: an OpenCode run's server is judged by its screen
// alone, and nothing else is read or cleaned there.
const FeatureUpkeep = "upkeep-1"

const (
	PathAgentServer      = "/v1/agent/server"
	PathScratchpadClean  = "/v1/scratchpad/clean"
	PathClaudeLogRecount = "/v1/transcript/claude-recount"
)

// PaneProcesses are a pane's foreground processes, as the runner's terminal
// host reported them (herdr.ProcessInfo).
type PaneProcesses struct {
	Processes []PaneProcess `json:"processes"`
	PGID      *int          `json:"pgid,omitempty"`
}

// AgentServerRequest asks for one look at an agent and the server it
// started as its own child (agentproc.LookServer): Binary run with Cmd as
// its first argument. AgentPID and AgentStart name the agent an earlier
// look found; Pane is the pane's processes to find it among when that one
// is gone (nil asks about AgentPID only).
type AgentServerRequest struct {
	AgentPID   int            `json:"agent_pid,omitempty"`
	AgentStart string         `json:"agent_start,omitempty"`
	Pane       *PaneProcesses `json:"pane,omitempty"`
	Binary     string         `json:"binary"`
	Cmd        string         `json:"cmd"`
}

// AgentServerResponse is agentproc.ServerLook on the wire. NeedPane asks
// again with the pane's processes; OOMKills is -1 when it was not read.
type AgentServerResponse struct {
	AgentPID     int    `json:"agent_pid"`
	AgentStart   string `json:"agent_start,omitempty"`
	NeedPane     bool   `json:"need_pane,omitempty"`
	ChildrenRead bool   `json:"children_read,omitempty"`
	ServerPID    int    `json:"server_pid"`
	OOMKills     int    `json:"oom_kills"`
}

// ScratchpadAgent is the separate account a run's agent ran as on the
// runner ([agent_user]), whose scratchpads only that account can audit
// and remove. The runner runs its own executable as the account through
// Sudo, as the server does for its own; the server grants the account
// traverse on that executable's folder first (Facts.Executable).
type ScratchpadAgent struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
	Sudo string `json:"sudo"`
}

// ScratchpadCleanRequest asks the runner to remove one Claude session's
// scratchpad when that is safe (scratchpad.Request): in the runner's own
// tree, or with Agent in that account's.
type ScratchpadCleanRequest struct {
	Workdir    string           `json:"workdir"`
	RepoPath   string           `json:"repo_path,omitempty"`
	SessionID  string           `json:"session_id"`
	FirstRunAt time.Time        `json:"first_run_at,omitzero"`
	Agent      *ScratchpadAgent `json:"agent,omitempty"`
}

// ScratchpadCleanResponse is scratchpad.Result on the wire: Status is one
// of scratchpad's statuses, Error the reason of a refusal or failure.
type ScratchpadCleanResponse struct {
	Status     string `json:"status"`
	Path       string `json:"path,omitempty"`
	BytesFreed int64  `json:"bytes_freed,omitempty"`
	Processes  []int  `json:"processes,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ClaudeLogRecountRequest recounts a Claude log's usage up to Until (zero:
// all of it), and its context from Since (zero: from its start), as
// transcript.ClaudeLogUsageWithProvider does, with the runner's prices.
// PricingProvider is transcript.RunRef.PricingProvider; empty is Anthropic.
type ClaudeLogRecountRequest struct {
	Path            string    `json:"path"`
	Until           time.Time `json:"until,omitzero"`
	Since           time.Time `json:"since,omitzero"`
	PricingProvider string    `json:"pricing_provider,omitempty"`
}

// ClaudeLogRecountResponse is the recount: the log's usage and the cost its
// exit record holds (Recorded, zero without one). A log that is gone is
// refused with CodeNoTranscript.
type ClaudeLogRecountResponse struct {
	Usage    Usage   `json:"usage"`
	Recorded float64 `json:"recorded"`
}
