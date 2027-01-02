// Package runnerapi is the wire contract between the server and a remote
// runner: the paths the runner serves over its tunnel, their JSON
// payloads, and a small client for them. The server calls; the runner
// (internal/runner) answers. Both ends are the same build in normal use,
// and the tunnel's protocol token changes when this contract breaks.
package runnerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// FeatureAgentVersions lets the server ask again after an upgrade.
// Older runners report versions only in their hello.
const FeatureAgentVersions = "agent-versions-1"

// FeatureAgentContainerVersion is required before sending Container. A
// runner that ignores it would report its host CLI for a container run.
const FeatureAgentContainerVersion = "agent-container-version-1"

// FeatureOpenCodeCredential lets the server ask whether a runner's OpenCode
// stores a credential row (without returning its value).
const FeatureOpenCodeCredential = "opencode-credential-1"

// AgentVersionsRequest asks for one built-in CLI for a run, or all of them
// for Settings. The runner chooses the executable, never the caller.
type AgentVersionsRequest struct {
	Kind string `json:"kind,omitempty"`
	// Container names the running task container whose image holds Kind.
	Container string `json:"container,omitempty"`
	Runtime   string `json:"runtime,omitempty"`
}

type AgentVersionsResponse struct {
	Versions map[string]string `json:"versions"`
}

// Paths the runner serves.
const (
	PathAgentVersions   = "/v1/agent/versions"
	PathInfo            = "/v1/info"
	PathHerdr           = "/v1/herdr"
	PathTranscriptOpen  = "/v1/transcript/open"
	PathTranscriptRead  = "/v1/transcript/read"
	PathTranscriptUsage = "/v1/transcript/usage"
	PathTranscriptClose = "/v1/transcript/close"
	PathWorktreePrepare = "/v1/worktree/prepare"
	PathWorktreeRemove  = "/v1/worktree/remove"
	PathPathExists      = "/v1/path/exists"
	PathSnapshot        = "/v1/git/snapshot"
	PathDiff            = "/v1/git/diff"
	PathCurrentBranch   = "/v1/git/branch"
	PathFilesWrite      = "/v1/files/write"
	PathFileRead        = "/v1/files/read"
	// The runner's own plan usage, and its folders for the
	// project folder picker.
	PathLimits  = "/v1/limits"
	PathFolders = "/v1/fs/folders"
)

// Error codes a runner answers with, beside a plain failure.
const (
	CodeInvalid          = "invalid"
	CodeNotFound         = "not_found"
	CodeNotRepository    = "not_repository"
	CodeSnapshotMissing  = "snapshot_missing"
	CodeNoTranscript     = "no_transcript"
	CodeUnknownHandle    = "unknown_handle"
	CodeTooLarge         = "too_large"
	CodeOutsideWorkspace = "outside_workspace"
)

// Error is a runner's refusal: {"error":{"code","message"}}.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error is the runner's message. A refusal that carries a worktree or
// projectfs error (sentinels) reads as that error does on this machine:
// its message already starts with it.
func (e *Error) Error() string {
	switch {
	case e.Code == "":
		return "runner: " + e.Message
	case sentinelFor(e.Code) != nil && e.Message != "":
		return e.Message
	}
	return "runner: " + e.Code + ": " + e.Message
}

// Unwrap is the worktree or projectfs error the refusal's code carries, so
// errors.Is matches a runner's refusal as it matches the same failure here.
func (e *Error) Unwrap() error { return sentinelFor(e.Code) }

// IsCode reports whether err is a runner Error with code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Info is what GET /v1/info answers: the runner's Hello as it is now.
type Info = tunnel.Hello

// RunRef names an agent run's native log on the runner (transcript.RunRef).
type RunRef struct {
	AgentKind      string `json:"agent_kind"`
	AgentSessionID string `json:"agent_session_id,omitempty"`
	RepoPath       string `json:"repo_path"`
	Cwd            string `json:"cwd,omitempty"`
	// Home is the home the agent's logs are read under: the view of the
	// agent user's home, or the container home. Empty is the
	// runner's own home.
	Home string `json:"home,omitempty"`
	// ConfigDir is a Claude run's account folder (CLAUDE_CONFIG_DIR) on the
	// runner. Empty is <home>/.claude.
	ConfigDir string `json:"config_dir,omitempty"`
	// PricingProvider is transcript.RunRef.PricingProvider: the models.dev
	// provider whose list prices apply when the task's model names another
	// provider (opencode-go for Claude Code and Codex on opencode-go/<model>).
	PricingProvider string `json:"pricing_provider,omitempty"`
}

// TranscriptRef converts a RunRef for the transcript package.
func (r RunRef) TranscriptRef() transcript.RunRef {
	return transcript.RunRef{
		AgentKind:       r.AgentKind,
		AgentSessionID:  r.AgentSessionID,
		RepoPath:        r.RepoPath,
		Cwd:             r.Cwd,
		ConfigDir:       r.ConfigDir,
		PricingProvider: r.PricingProvider,
	}
}

// TranscriptOpenRequest asks the runner to find and open a run's native
// log. With no session id, Claude and OpenCode logs are recovered, and a
// Codex rollout found, by the brief the run started with (Prompt) within
// the run's time window: from StartedAt, and up to Until when it is set (an
// ended run's, FeatureUpkeep).
type TranscriptOpenRequest struct {
	Ref       RunRef    `json:"ref"`
	Prompt    string    `json:"prompt,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Until     time.Time `json:"until,omitzero"`
	// Since is transcript.RunRef.Since: a resumed run's start, from which
	// the log's context figures count. A runner from before it counts the
	// whole log.
	Since time.Time `json:"since,omitzero"`
	// ContextUntil is the actual run end, without Until's search grace.
	ContextUntil *time.Time `json:"context_until,omitempty"`
}

// TranscriptOpenResponse says whether the log was found. A found log is
// open under Handle until it is closed or the runner restarts.
type TranscriptOpenResponse struct {
	Found   bool   `json:"found"`
	Handle  string `json:"handle,omitempty"`
	Session string `json:"session,omitempty"`
	Path    string `json:"path,omitempty"`
	// Cursor is where a recovered log should be read from (zero otherwise).
	Cursor Cursor `json:"cursor"`
}

// Cursor is transcript.Cursor on the wire.
type Cursor struct {
	Path   string `json:"path,omitempty"`
	Offset int64  `json:"offset"`
}

// TranscriptReadRequest reads what the open log gained after Cursor.
type TranscriptReadRequest struct {
	Handle string `json:"handle"`
	Cursor Cursor `json:"cursor"`
}

// TranscriptReadResponse carries the new messages and what the source
// derived from what it has read: whether it is still behind its log, and
// the agent's background jobs.
type TranscriptReadResponse struct {
	Messages      []model.Message       `json:"messages"`
	Cursor        Cursor                `json:"cursor"`
	Behind        bool                  `json:"behind,omitempty"`
	HasBackground bool                  `json:"has_background,omitempty"`
	Background    []model.BackgroundJob `json:"background,omitempty"`
}

// TranscriptUsageRequest reads the open log's usage; Exit asks for the
// closing totals the agent writes as it exits.
type TranscriptUsageRequest struct {
	Handle string `json:"handle"`
	Exit   bool   `json:"exit,omitempty"`
}

// Usage is transcript.Usage on the wire.
type Usage struct {
	Input         int64   `json:"input"`
	Output        int64   `json:"output"`
	Reasoning     int64   `json:"reasoning"`
	CacheRead     int64   `json:"cache_read"`
	CacheWrite    int64   `json:"cache_write"`
	CostUSD       float64 `json:"cost_usd"`
	Model         string  `json:"model,omitempty"`
	ContextWindow int64   `json:"context_window"`
	// LastPrompt, LastAt and CacheTTLSeconds carry Usage.Last. A runner from
	// before them sends none: the server then knows no last call.
	LastPrompt      int64      `json:"last_prompt,omitempty"`
	LastAt          *time.Time `json:"last_at,omitempty"`
	CacheTTLSeconds int64      `json:"cache_ttl_seconds,omitempty"`
	// Context carries Usage.Context. A runner from before it sends none:
	// the run then has no context figures.
	Context *model.RunContext `json:"context,omitempty"`
}

// UsageFrom and Transcript convert between the wire and the package type.
func UsageFrom(u transcript.Usage) Usage {
	w := Usage{
		Input:           u.Input,
		Output:          u.Output,
		Reasoning:       u.Reasoning,
		CacheRead:       u.CacheRead,
		CacheWrite:      u.CacheWrite,
		CostUSD:         u.CostUSD,
		Model:           u.Model,
		ContextWindow:   u.ContextWindow,
		LastPrompt:      u.Last.Prompt,
		CacheTTLSeconds: int64(u.Last.CacheTTL / time.Second),
		Context:         u.Context,
	}
	if !u.Last.At.IsZero() {
		at := u.Last.At.UTC()
		w.LastAt = &at
	}
	return w
}

// Transcript is the package type of u.
func (u Usage) Transcript() transcript.Usage {
	t := transcript.Usage{
		Input:         u.Input,
		Output:        u.Output,
		Reasoning:     u.Reasoning,
		CacheRead:     u.CacheRead,
		CacheWrite:    u.CacheWrite,
		CostUSD:       u.CostUSD,
		Model:         u.Model,
		ContextWindow: u.ContextWindow,
		Last: transcript.LastCall{
			Prompt:   u.LastPrompt,
			CacheTTL: time.Duration(u.CacheTTLSeconds) * time.Second,
		},
		Context: u.Context,
	}
	if u.LastAt != nil {
		t.Last.At = u.LastAt.UTC()
	}
	return t
}

// TranscriptUsageResponse answers a usage read. Supported is false for a
// source without usage; Closed reports the closing record has been written
// (always true for a source without one).
type TranscriptUsageResponse struct {
	Supported bool  `json:"supported"`
	Usage     Usage `json:"usage"`
	Closed    bool  `json:"closed"`
}

// HandleRequest names an open log.
type HandleRequest struct {
	Handle string `json:"handle"`
}

// WorktreePrepareRequest adopts the task's clean checkout left by an earlier
// attempt, or creates a new worktree and branch for the task.
type WorktreePrepareRequest struct {
	Repo   string `json:"repo"`
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	// From is the local branch a new task branch starts at; empty, or on a
	// runner that predates it, the checkout's HEAD.
	From string `json:"from,omitempty"`
}

// WorktreePrepareResponse is the checkout the run works in. Dirty reports
// that the main checkout had uncommitted changes the worktree does not see.
type WorktreePrepareResponse struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	BaseCommit string `json:"base_commit"`
	BaseBranch string `json:"base_branch"`
	Dirty      bool   `json:"dirty,omitempty"`
}

// WorktreeRemoveRequest removes a task's worktree; without Force only a
// clean one. The branch is kept.
type WorktreeRemoveRequest struct {
	Repo  string `json:"repo"`
	Path  string `json:"path"`
	Force bool   `json:"force,omitempty"`
}

// RemovedResponse reports whether something was removed.
type RemovedResponse struct {
	Removed bool `json:"removed"`
}

// PathRequest names one path on the runner.
type PathRequest struct {
	Path string `json:"path"`
}

// ExistsResponse reports whether a directory exists, and whether it is a
// git checkout with a commit (an older runner leaves Git false).
type ExistsResponse struct {
	Exists bool `json:"exists"`
	Git    bool `json:"git,omitempty"`
}

// RepoRequest names a checkout.
type RepoRequest struct {
	Repo string `json:"repo"`
}

// SnapshotResponse is the git tree a shared checkout was recorded as.
type SnapshotResponse struct {
	Tree string `json:"tree"`
}

// BranchResponse is the branch a checkout is on ("" when detached).
type BranchResponse struct {
	Branch string `json:"branch"`
}

// Diff kinds.
const (
	DiffWorktree = "worktree"
	DiffSnapshot = "snapshot"
)

// DiffRequest diffs a worktree against its base commit, or a shared
// checkout against the tree it was recorded as.
type DiffRequest struct {
	Kind       string `json:"kind"`
	Repo       string `json:"repo"`
	Worktree   string `json:"worktree,omitempty"`
	BaseCommit string `json:"base_commit,omitempty"`
	BaseTree   string `json:"base_tree,omitempty"`
	Summary    bool   `json:"summary,omitempty"`
}

// File is one file to write under a root.
type File struct {
	// Path is relative to the request's Root.
	Path string `json:"path"`
	Data []byte `json:"data"`
	// Mode is the permission bits; 0 is 0o644.
	Mode uint32 `json:"mode,omitempty"`
}

// FilesWriteRequest writes files under Root (a run's working directory),
// creating the folders on the way. A path may not leave Root.
type FilesWriteRequest struct {
	Root  string `json:"root"`
	Files []File `json:"files"`
}

// FileReadRequest reads one file under Root, refusing one larger than Max
// bytes (too_large).
type FileReadRequest struct {
	Root string `json:"root"`
	Path string `json:"path"`
	Max  int64  `json:"max"`
}

// FileReadResponse is the file's content.
type FileReadResponse struct {
	Data []byte `json:"data"`
}

// LimitsRequest asks for the plan usage of the agents signed in on the
// runner. Kinds are the agent kinds the server runs (the runner
// reports those it has); HeldLogins maps a Claude account to the method of
// the sign-in the server holds for it, as limits.Options.HeldLogins did
// before credentials travelled too (older servers send only this), and
// HeldCredentials carries the method and opened value so the runner can read
// plan usage with the held token instead of a local config directory.
// Refresh reads every provider again, within the collector's own spacing.
type LimitsRequest struct {
	Kinds           []string                    `json:"kinds,omitempty"`
	HeldLogins      map[string]string           `json:"held_logins,omitempty"`
	HeldCredentials map[string]limits.HeldLogin `json:"held_credentials,omitempty"`
	Refresh         bool                        `json:"refresh,omitempty"`
}

// Limits is limits.Snapshot on the wire: the runner's own sign-ins, the
// default Claude account only.
type Limits = limits.Snapshot

// FoldersRequest lists the folders in one directory on the runner; "" or
// "~" is the runner's home.
type FoldersRequest struct {
	Path string `json:"path"`
}

// Folder is one directory in a listing.
type Folder struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Hidden bool   `json:"hidden,omitempty"`
}

// FoldersResponse is one directory's folders, the shape GET /api/fs
// answers with: its parent ("" at the root), the runner's home, whether it
// is a git checkout, and whether the list was cut short.
type FoldersResponse struct {
	Path      string   `json:"path"`
	Parent    string   `json:"parent,omitempty"`
	Home      string   `json:"home"`
	Git       bool     `json:"git"`
	Truncated bool     `json:"truncated,omitempty"`
	Entries   []Folder `json:"entries"`
}

// MaxFolders bounds one folder listing.
const MaxFolders = 500

// Client calls a runner over its tunnel.
type Client struct {
	HTTP *http.Client
}

// Call posts req as JSON to path and decodes the answer into resp (which may
// be nil). A runner's refusal is an *Error.
func (c Client) Call(ctx context.Context, path string, req, resp any) error {
	var body io.Reader = http.NoBody
	if req != nil {
		data, err := json.Marshal(req)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	method := http.MethodPost
	if req == nil {
		method = http.MethodGet
	}
	hreq, err := http.NewRequestWithContext(ctx, method, tunnel.BaseURL+path, body)
	if err != nil {
		return err
	}
	if req != nil {
		hreq.Header.Set("Content-Type", "application/json")
	}
	hresp, err := c.HTTP.Do(hreq)
	if err != nil {
		return err
	}
	defer hresp.Body.Close()
	if hresp.StatusCode/100 != 2 {
		return readError(hresp)
	}
	if resp == nil {
		_, _ = io.Copy(io.Discard, hresp.Body)
		return nil
	}
	if err := json.NewDecoder(hresp.Body).Decode(resp); err != nil {
		return fmt.Errorf("runner %s: decode answer: %w", path, err)
	}
	return nil
}

// WriteJSON answers a request with v.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError answers a request with a refusal.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, map[string]Error{"error": {Code: code, Message: message}})
}

// Decode reads a request's JSON body into v, answering 400 itself when it
// cannot.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<20))
	if err := dec.Decode(v); err != nil {
		WriteError(w, http.StatusBadRequest, CodeInvalid, "decode request: "+err.Error())
		return false
	}
	return true
}

// PathTranscriptPending reads the calls of a run's log that may still wait
// for an approval, for an auto-answer rule that only the log can confirm:
// the open shell calls (transcript.PendingCommands), the open MCP
// calls (transcript.PendingTools), or the MCP calls Claude's tool hook
// recorded (transcript.ClaudePendingTools; the records of calls that ended
// are removed). It also reads every call without a result
// (transcript.OpenCalls), which tells whether the agent still waits on a
// question, and how the last turn ended (transcript.LastTurn).
const PathTranscriptPending = "/v1/transcript/pending"

// What a pending read reads.
const (
	PendingCommands    = "commands"
	PendingTools       = "tools"
	PendingClaudeTools = "claude_tools"
	PendingOpenCalls   = "open_calls"
	PendingLastTurn    = "last_turn"
)

// CodeNoToolRecords is a Claude run without MCP call records
// (transcript.ErrNoToolRecords).
const CodeNoToolRecords = "no_tool_records"

// PendingRequest names the log (Path, the transcript the run recorded;
// Session) and, for Claude's MCP calls, the run's record folder.
type PendingRequest struct {
	What    string `json:"what"`
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"`
	Session string `json:"session,omitempty"`
	Records string `json:"records,omitempty"`
}

// PendingResponse holds what was read.
type PendingResponse struct {
	Commands []transcript.PendingCall   `json:"commands,omitempty"`
	Tools    []transcript.PendingTool   `json:"tools,omitempty"`
	Claude   transcript.ClaudeToolCalls `json:"claude"`
	Open     []transcript.OpenCall      `json:"open,omitempty"`
	Turn     transcript.TurnEnd         `json:"turn,omitzero"`
}

// PathOpenCodeMCP lists the MCP servers an OpenCode run has configured for
// a directory, asking the private server its TUI started on the runner
// (agentproc.MCPServers): OpenCode logs a direct MCP call under one joined
// name, which only that list splits.
const PathOpenCodeMCP = "/v1/opencode/mcp"

// PaneProcess is one of a pane's foreground processes (herdr.Process).
type PaneProcess struct {
	PID  int      `json:"pid"`
	Argv []string `json:"argv,omitempty"`
}

// OpenCodeMCPRequest names the run's pane processes, as the runner's
// terminal host reported them, the agent's binary and server command, and
// the directory whose servers are asked for.
type OpenCodeMCPRequest struct {
	Processes []PaneProcess `json:"processes"`
	PGID      *int          `json:"pgid,omitempty"`
	Binary    string        `json:"binary"`
	Cmd       string        `json:"cmd"`
	Dir       string        `json:"dir"`
}

// OpenCodeMCPResponse lists the servers by name.
type OpenCodeMCPResponse struct {
	Servers []string `json:"servers"`
}

// PathOpenCodeCredential reports whether OpenCode in a home directory on
// the runner stores a credential row for an integration (never its value).
const PathOpenCodeCredential = "/v1/opencode/credential"

// OpenCodeCredentialRequest asks whether OpenCode in Home (empty for the
// runner's own home, honoring XDG_DATA_HOME) stores a credential row for
// Integration (such as "claude-agent").
type OpenCodeCredentialRequest struct {
	Home        string `json:"home,omitempty"`
	Integration string `json:"integration"`
}

// OpenCodeCredentialResponse matches transcript.OpenCodeCredentialStored:
// OK is false when the runner could not tell.
type OpenCodeCredentialResponse struct {
	Stored bool `json:"stored"`
	OK     bool `json:"ok"`
}
