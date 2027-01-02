// Package model holds the domain types shared by every layer.
// It deliberately has no dependencies on storage, transport, or herdr; its
// one import is internal/i18n (stdlib only), for the Msg a text the server
// words carries beside it.
package model

import (
	"encoding/json"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
)

// TaskStatus is the lifecycle state of a durable task.
type TaskStatus string

const (
	TaskQueued     TaskStatus = "queued"
	TaskStarting   TaskStatus = "starting"
	TaskRunning    TaskStatus = "running"
	TaskNeedsInput TaskStatus = "needs_input"
	TaskReview     TaskStatus = "review"
	// TaskWaiting is a settled turn whose agent left work running: a shell
	// command, a monitor or a background subagent, or a subtask it delegated
	// that is still open (OpenSubtask). The task is not ready for review; it
	// settles into review once that work has ended and the agent stays idle.
	TaskWaiting TaskStatus = "waiting"
	TaskDone    TaskStatus = "done"
	TaskFailed  TaskStatus = "failed"
	TaskStopped TaskStatus = "stopped"
)

// Active reports whether the task currently occupies an agent.
func (s TaskStatus) Active() bool {
	return s == TaskStarting || s == TaskRunning || s == TaskNeedsInput
}

// Settled reports whether the agent's turn has ended with the agent still
// live: review, or waiting on background work it left running.
func (s TaskStatus) Settled() bool {
	return s == TaskReview || s == TaskWaiting
}

// Terminal reports whether no further transition happens without a new run.
func (s TaskStatus) Terminal() bool {
	return s == TaskDone || s == TaskFailed || s == TaskStopped
}

// OpenSubtaskStatuses are the states in which a subtask's work is still
// queued or under way. A subtask in one of them holds its delegating task in
// waiting; one in review has settled and hands the parent back to review.
var OpenSubtaskStatuses = []TaskStatus{TaskQueued, TaskStarting, TaskRunning, TaskNeedsInput, TaskWaiting}

// OpenSubtask reports whether a subtask in this state still holds its parent
// in waiting (see OpenSubtaskStatuses).
func (s TaskStatus) OpenSubtask() bool {
	return s == TaskQueued || s.Active() || s == TaskWaiting
}

// RunStatus is the state of one execution attempt of a task.
type RunStatus string

const (
	RunStarting   RunStatus = "starting"
	RunRunning    RunStatus = "running"
	RunNeedsInput RunStatus = "needs_input"
	RunEnded      RunStatus = "ended"
)

// MessageKind distinguishes the normalized conversation blocks.
type MessageKind string

const (
	KindText       MessageKind = "text"
	KindThinking   MessageKind = "thinking"
	KindToolUse    MessageKind = "tool_use"
	KindToolResult MessageKind = "tool_result"
	KindDiff       MessageKind = "diff"
	KindTerminal   MessageKind = "terminal"
	KindStatus     MessageKind = "status"
	KindError      MessageKind = "error"
)

// MessageRole is who produced a message.
type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleTool      MessageRole = "tool"
	RoleSystem    MessageRole = "system"
)

// Task is a unit of work that outlives any single agent pane.
type Task struct {
	ID string `json:"id"`
	// ProjectID is the project this task belongs to. Empty on rows created
	// before projects existed; the first project adopts them.
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title"`
	Prompt    string `json:"prompt"`
	RepoPath  string `json:"repo_path"`
	AgentKind string `json:"agent_kind"`
	// AgentModel and AgentEffort are passed to the agent CLI at launch. Empty
	// means the CLI's own default (its config file or built-in choice).
	AgentModel  string `json:"agent_model,omitempty"`
	AgentEffort string `json:"agent_effort,omitempty"`
	// AgentAccount names the Claude Code account this task runs as. It is
	// empty for other agent kinds and for the default account.
	AgentAccount string `json:"agent_account,omitempty"`
	// AgentConfigDir is the resolved account directory for the task: where
	// its transcripts live, and the CLAUDE_CONFIG_DIR an added account's run
	// gets (the default account's ~/.claude is stored but not exported). It is
	// stored with the task so the account keeps working even if the account
	// entry is later removed from the settings list.
	AgentConfigDir string     `json:"agent_config_dir,omitempty"`
	Status         TaskStatus `json:"status"`
	// ProfileID links the task to the agent profile that supplied defaults and
	// context. It is empty for a plain task.
	ProfileID string `json:"profile_id,omitempty"`
	// TemplateID records the preset the task was created from. It is immutable
	// and lets a queued kind switch reapply the template's agent defaults.
	TemplateID string `json:"template_id,omitempty"`
	// Context is the rendered profile/skills/memories preamble snapshot. The
	// user brief stays in Prompt; delivery composes Context + Prompt.
	Context string `json:"context,omitempty"`
	// PlatformCore is the static part of Delta Agent's instructions (the replies
	// guide, its reply blocks and API pointer), rendered once with Context
	// when the task was created with the core on. Context then holds only the
	// task's own text.
	// Claude, Codex and OpenCode runs get the core in their system prompt or
	// instructions, where compaction cannot summarise it away; another agent
	// gets it at the head of the brief. Empty: the core text is in Context,
	// as before.
	PlatformCore string `json:"platform_core,omitempty"`
	// AutocompactTokens is the task's compaction window (at most 300k): its
	// agent compacts before its context reaches it. 0 runs under [agents]
	// autocompact_tokens.
	AutocompactTokens int64 `json:"autocompact_tokens,omitempty"`
	// ScheduleID records the schedule that created the task. It is empty for a
	// manually created task.
	ScheduleID string `json:"schedule_id,omitempty"`
	// TriggerID records the inbound trigger that created the task. It is set
	// once at creation and never changed.
	TriggerID string `json:"trigger_id,omitempty"`
	// IssueID links the task to the work item it advances: an attempt started
	// from the issue, or a follow-up or subtask of such a task. Empty for work
	// that belongs to no issue.
	IssueID string `json:"issue_id,omitempty"`
	// RubricID records the library rubric the task was briefed with.
	RubricID string `json:"rubric_id,omitempty"`
	// Rubric is the ordered criteria snapshot taken at creation time. The
	// library row may be edited or deleted afterwards; this copy is what the
	// review is judged against.
	Rubric []string `json:"rubric,omitempty"`
	// ParentID links a follow-up task to the task it extends, or a subtask to
	// the task whose agent delegated it.
	ParentID string `json:"parent_id,omitempty"`
	// SubtaskKey is set when another task's agent started this one with a
	// delta-agent:subtask block. It is unique per parent and empty on follow-ups
	// and on tasks a human created.
	SubtaskKey string `json:"subtask_key,omitempty"`
	// DependsOn blocks queue admission until that task is done.
	DependsOn string `json:"depends_on,omitempty"`
	// ArtifactRefs are the project artifacts the brief references. Each is
	// exported to the run's working directory at start and listed after the
	// brief, so the agent can read or update it.
	ArtifactRefs []ArtifactRef `json:"artifact_refs,omitempty"`
	// ImageRefs are the images the human attached to the brief. Each is
	// written to the run's working directory at start and listed after the
	// brief, so the agent can open it.
	ImageRefs []ImageRef `json:"image_refs,omitempty"`
	// AutoStart records that the queue should start this task once a slot is
	// free. A task created with autostart=false is never picked up by the
	// scheduler.
	AutoStart bool `json:"auto_start,omitempty"`
	// Worktree records that the task runs in its own isolated git worktree.
	// It is on by default and only set while [git] worktrees is enabled and
	// the task's folder is a git checkout with a commit to branch from.
	Worktree bool `json:"worktree,omitempty"`
	// UsageLimited marks a task that stopped because its agent account hit a
	// plan usage limit. The task page offers to switch it to another
	// subscription and model.
	UsageLimited bool `json:"usage_limited,omitempty"`
	// PermissionMode is the level of autonomy the agent launches with
	// (model.PermissionCLI … PermissionFull), resolved once at creation from
	// the request, template, profile, parent and project. Tasks created before
	// modes existed report PermissionCLI.
	PermissionMode PermissionMode `json:"permission_mode"`
	// RunnerID is the remote runner the task runs on, fixed when it is
	// created; empty is this machine. RepoPath is then the checkout's path
	// on the runner.
	RunnerID string `json:"runner_id,omitempty"`
	// RunnerPool asks for any connected runner that carries every label in
	// RunnerLabels (any runner when there is none) and has a free queue
	// slot. RunnerID stays empty until the queue places the task, then names
	// the runner it was placed on for good, and RepoPath becomes its folder
	// there.
	RunnerPool   bool     `json:"runner_pool,omitempty"`
	RunnerLabels []string `json:"runner_labels,omitempty"`
	// QueueHold explains why the queue is holding this task. The store
	// clears it whenever the task leaves queued.
	QueueHold *QueueHold `json:"queue_hold,omitempty"`
	// Choice says why Delta Agent chose the task's agent, model and effort.
	// Nil when it did not, and once the task runs on something else.
	Choice *TaskChoice `json:"choice,omitempty"`
	// Question marks a task that only answers a question about the code
	// (IsQuestion), nil for any other.
	Question *TaskQuestion `json:"question,omitempty"`
	// Sandbox is what the task changes about its project's sandbox, nil for
	// nothing.
	Sandbox *TaskSandbox `json:"sandbox,omitempty"`
	// MergeFollow is what Delta Agent knows about the task's merged request
	// and why the task is still open after it, nil for neither.
	MergeFollow *MergeFollow `json:"merge_follow,omitempty"`
	// ContextInputs are the explicit picks Context was rendered from, so an
	// edit of a queued task can render it again without losing them. Nil on
	// tasks created before they were recorded.
	ContextInputs *TaskContextInputs `json:"context_inputs,omitempty"`
	// BakeOffID links a contender to its bake-off. A contender always runs
	// in its own worktree, whatever [git] worktrees says. Set once at
	// creation and never changed.
	BakeOffID string `json:"bake_off_id,omitempty"`
	// CreatedByTaskID is the task whose agent created this one, through the
	// API with its run token or a delta-agent:subtask block. That agent may stop,
	// retry or delete it; no other agent may. Empty for a task the human, a
	// schedule or a trigger created. Set once at creation and never changed.
	CreatedByTaskID string `json:"created_by_task_id,omitempty"`
	// CreatedByUserID is the signed-in user who briefed the task.
	// Empty before accounts, and for a task an agent, a schedule or a
	// trigger created. Set once at creation and never changed.
	CreatedByUserID string `json:"created_by_user_id,omitempty"`
	// StartBranch and StartWorktree mark a task that continues an existing
	// branch or worktree (started from the Branches page) instead of
	// branching its own. StartBranch is "" for a detached worktree;
	// StartWorktree is the checkout's path when the branch had one at
	// creation. The first start reuses that checkout, or checks the branch
	// out into the task's own worktree, on the task's machine (its runner's
	// repository for a runner's task). Set once at creation.
	StartBranch   string     `json:"start_branch,omitempty"`
	StartWorktree string     `json:"start_worktree,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	Error         string     `json:"error,omitempty"`
}

const (
	QueueHoldUsageExhausted         = "usage_exhausted"
	QueueHoldProjectAgentRestricted = "project_agent_restricted"
	QueueHoldProjectBudgetReached   = "project_budget_reached"
	// QueueHoldPlatformBudgetReached holds every task while all projects
	// together have spent the platform's daily or monthly limit.
	QueueHoldPlatformBudgetReached = "platform_budget_reached"
	// QueueHoldAutomationBudgetReached holds the tasks schedules and
	// triggers started, and those their agents created, while automations
	// have spent their daily limit.
	QueueHoldAutomationBudgetReached = "automation_budget_reached"
	// QueueHoldMemoryPressure holds a task that would start on its machine
	// (this server or a runner) while that machine's memory pressure is above
	// [queue] hold_above_memory_pressure.
	QueueHoldMemoryPressure = "memory_pressure"
)

// TaskContextInputs are the explicit picks a task's context snapshot was
// rendered from. The project, repository, issue and parent are on the task
// row itself.
type TaskContextInputs struct {
	// SkillIDs and MemoryIDs are the skills and memories the brief picked
	// explicitly, on top of what kept settings attach.
	SkillIDs  []string `json:"skill_ids"`
	MemoryIDs []string `json:"memory_ids"`
	// Kept are the settings of an archived named agent the task was started
	// with, by the schedule or trigger that keeps them or by a follow-up of a
	// task that had the agent.
	Kept *KeptSettings `json:"kept,omitempty"`
}

// QueueHold explains why the queue is not admitting a queued task although it
// may have a free slot. It can describe plan usage, project policy or memory
// pressure.
type QueueHold struct {
	Reason  string `json:"reason"`
	Message string `json:"message,omitempty"`
	// Kind and Account identify the selected agent and, for Claude, its
	// account ("default" or a claude_account id).
	Kind    string `json:"kind"`
	Account string `json:"account,omitempty"`
	// Runner is the remote runner whose sign-in is out of plan usage or
	// whose memory pressure is above the threshold, for a task on (or placed
	// on) a runner; empty for this machine's. Pool is set when every runner
	// of the task's pool is out of usage or under pressure.
	Runner string `json:"runner,omitempty"`
	Pool   bool   `json:"pool,omitempty"`
	// Window names the usage window that is full, as the plan's reading
	// labels it ("Weekly · Opus"). With several full it is the one that
	// resets last. Empty for the other reasons, and for a pool whose runners
	// are out of different windows.
	Window string `json:"window,omitempty"`
	// ResetsAt is when the relevant spend or usage window resets, if known.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// Since is when the hold started. It is kept while the hold only moves
	// its reset time.
	Since time.Time `json:"since"`
}

// Usage is the token and cost accounting reported by an agent transcript.
// Counters are cumulative for the agent session: a resumed session starts with
// the totals the previous attempt already reported.
type Usage struct {
	Input         int64   `json:"input_tokens"`
	Output        int64   `json:"output_tokens"`
	Reasoning     int64   `json:"reasoning_tokens"`
	CacheRead     int64   `json:"cache_read_tokens"`
	CacheWrite    int64   `json:"cache_write_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	Model         string  `json:"model"`
	ContextWindow int64   `json:"context_window"`
}

// TaskUsage is a task's usage over all its runs, including runs that used
// another subscription or model after a switch. Counters and cost sum each
// run's own work: a resumed run contributes only the increase over the attempt
// before it, and a fresh run contributes its full usage. Breakdown groups the
// work by subscription and reported model, in first-use order.
type TaskUsage struct {
	Input      int64           `json:"input_tokens"`
	Output     int64           `json:"output_tokens"`
	Reasoning  int64           `json:"reasoning_tokens"`
	CacheRead  int64           `json:"cache_read_tokens"`
	CacheWrite int64           `json:"cache_write_tokens"`
	CostUSD    float64         `json:"cost_usd"`
	Breakdown  []TaskUsagePart `json:"breakdown,omitempty"`
}

// TaskUsagePart is one subscription-and-model part of a task's usage.
type TaskUsagePart struct {
	// Label names the subscription and model as the task page does:
	// "Claude Code (Work) · claude-sonnet-5", "Codex · gpt-5".
	Label        string  `json:"label"`
	AgentKind    string  `json:"agent_kind"`
	AgentAccount string  `json:"agent_account,omitempty"`
	Model        string  `json:"model,omitempty"`
	Input        int64   `json:"input_tokens"`
	Output       int64   `json:"output_tokens"`
	Reasoning    int64   `json:"reasoning_tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	CacheWrite   int64   `json:"cache_write_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// RunContextMaxCompactions caps the compactions a run lists one by one;
// Compactions still counts every one.
const RunContextMaxCompactions = 50

// RunContext is how a run used its agent's context, as the agent's log
// shows it: the prompt of its first and largest model call, its compactions
// and its cache rewrites. It counts the main conversation's calls only, not
// subagents', and a resumed run counts only its own calls. A prompt is a
// call's whole input: fresh, cache-read and cache-written tokens.
type RunContext struct {
	// Calls counts the model calls behind these figures.
	Calls int `json:"calls"`
	// StartTokens is the prompt of the run's first call and
	// StartCachedTokens the part of it read from the prompt cache.
	StartTokens       int64 `json:"start_tokens"`
	StartCachedTokens int64 `json:"start_cached_tokens"`
	// PeakTokens is the largest prompt of any call.
	PeakTokens int64 `json:"peak_tokens"`
	// Compactions counts the times the agent compacted its context;
	// Compacted lists the first RunContextMaxCompactions of them.
	Compactions int             `json:"compactions"`
	Compacted   []RunCompaction `json:"compacted,omitempty"`
	// CacheRewrites counts the calls whose context had been cached, yet
	// more than half of it was not read from the cache, as after a cache
	// expired. The run's first call and the first after a compaction start
	// a new context and never count. CacheRewriteTokens sums the uncached
	// portion of the prompts counted as rewrites.
	CacheRewrites      int   `json:"cache_rewrites"`
	CacheRewriteTokens int64 `json:"cache_rewrite_tokens"`
}

// Equal reports whether c and o hold the same figures.
func (c RunContext) Equal(o RunContext) bool {
	if len(c.Compacted) != len(o.Compacted) {
		return false
	}
	for i := range c.Compacted {
		if !c.Compacted[i].Equal(o.Compacted[i]) {
			return false
		}
	}
	return c.Calls == o.Calls && c.StartTokens == o.StartTokens &&
		c.StartCachedTokens == o.StartCachedTokens && c.PeakTokens == o.PeakTokens &&
		c.Compactions == o.Compactions && c.CacheRewrites == o.CacheRewrites &&
		c.CacheRewriteTokens == o.CacheRewriteTokens
}

// RunCompaction is one compaction: the context before it, and after it when
// the log says (in the record itself or the next call's prompt).
type RunCompaction struct {
	At           *time.Time `json:"at,omitempty"`
	BeforeTokens int64      `json:"before_tokens"`
	AfterTokens  int64      `json:"after_tokens,omitempty"`
	// Trigger is "auto" or "manual" when the agent says which.
	Trigger string `json:"trigger,omitempty"`
}

// Equal reports whether c and o describe the same compaction.
func (c RunCompaction) Equal(o RunCompaction) bool {
	if (c.At == nil) != (o.At == nil) || (c.At != nil && !c.At.Equal(*o.At)) {
		return false
	}
	return c.BeforeTokens == o.BeforeTokens && c.AfterTokens == o.AfterTokens && c.Trigger == o.Trigger
}

// Run is one attempt to execute a task in herdr.
type Run struct {
	ID           string `json:"id"`
	TaskID       string `json:"task_id"`
	Attempt      int    `json:"attempt"`
	HerdrSession string `json:"herdr_session"`
	WorkspaceID  string `json:"workspace_id,omitempty"`
	PaneID       string `json:"pane_id,omitempty"`
	AgentName    string `json:"agent_name,omitempty"`
	AgentKind    string `json:"agent_kind"`
	// AgentAccount is the agent account this attempt ran as: "default" or a
	// Claude account id for Claude, empty for other kinds. Empty on Claude
	// runs from before migration 0085, which count as the default account.
	AgentAccount string `json:"agent_account,omitempty"`
	// AgentModel is the model this attempt's agent was started with: an
	// exact id, or an alias where the task names one. Empty when the CLI's
	// own default was used, when a family had no version to start, and on
	// runs from before migration 0104. What the agent reported running is
	// Usage.Model.
	AgentModel string `json:"agent_model,omitempty"`
	// AgentModelChoice is the family AgentModel was resolved from
	// ("claude-opus,newest"), empty when the task named the model itself.
	AgentModelChoice string     `json:"agent_model_choice,omitempty"`
	AgentSessionID   string     `json:"agent_session_id,omitempty"`
	TranscriptPath   string     `json:"transcript_path,omitempty"`
	Status           RunStatus  `json:"status"`
	StartedAt        time.Time  `json:"started_at"`
	EndedAt          *time.Time `json:"ended_at,omitempty"`
	ExitReason       string     `json:"exit_reason,omitempty"`
	LastActivityAt   time.Time  `json:"last_activity_at"`
	// Usage is the last usage report persisted by the transcript tailer. It is
	// nil until an agent reports tokens or cost.
	Usage *Usage `json:"usage,omitempty"`
	// Context is how the run used its agent's context, stored with its
	// usage. It is nil until the log shows a model call, and for agents
	// whose log does not report calls.
	Context *RunContext `json:"context,omitempty"`
	// Resumed reports that this attempt reattached to the previous attempt's
	// agent session instead of starting a new one.
	Resumed          bool   `json:"resumed,omitempty"`
	PromptDeliveryID string `json:"prompt_delivery_id,omitempty"`

	// WorktreePath is the isolated git worktree the run executes in. The four
	// worktree fields are empty for runs that use the repository checkout.
	WorktreePath string `json:"worktree_path,omitempty"`
	Branch       string `json:"branch,omitempty"`
	BaseCommit   string `json:"base_commit,omitempty"`
	BaseBranch   string `json:"base_branch,omitempty"`

	// BaseTree is the git tree snapshot of the shared checkout taken before
	// the task's first agent started. It is carried to every later run of the
	// task and is the base of the task's Changes view. Empty for worktree runs,
	// a directory that is not a git checkout, or a snapshot that failed.
	BaseTree string `json:"base_tree,omitempty"`
	// PRURL is the pull request a human opened for the run's worktree branch
	// (or, for a shared-checkout run, for its checkout branch). It is carried
	// with the worktree to later runs.
	PRURL string `json:"pr_url,omitempty"`
	// CheckoutBranch is the branch the shared checkout had checked out while
	// the run worked in it: read when the run starts and again each time a
	// turn settles, so a branch the agent switched to is the one recorded.
	// Empty for worktree runs, a detached HEAD, or a folder outside git. It
	// is what lets a task without a worktree be merged when it ran on a
	// branch other than the repository's base.
	CheckoutBranch string `json:"checkout_branch,omitempty"`
	// PermissionMode is the mode this attempt launched with: the task's at the
	// time it started. Empty on runs from before permission modes existed.
	PermissionMode PermissionMode `json:"permission_mode,omitempty"`
	// Billing is how this attempt's agent account was billed when it
	// started: BillingSubscription or BillingAPIKey. Empty when the account
	// had no billing mode yet, and on runs from before billing modes; those
	// follow the account's current mode.
	Billing string `json:"billing,omitempty"`
	// RunnerID is the remote runner the run ran on; empty is this machine.
	// Its workspace and pane ids carry the runner id as a prefix
	// ("<runner id>/<id>").
	RunnerID string `json:"runner_id,omitempty"`
	// Handoff is the conversation so far, for an agent that starts fresh on
	// another machine because its session stayed behind. A move
	// writes it on the run that records the move (ExitReason RunExitMoved),
	// and the first start after the move copies it, which delivers it after
	// the task's brief. Empty on every other run.
	Handoff string `json:"handoff,omitempty"`
	// AgentVersion is the version the run's agent CLI reported when it
	// started: the binary on the machine it ran on, or the
	// container image's. Empty when it was not read.
	AgentVersion string `json:"agent_version,omitempty"`
	// AgentCompat is where AgentVersion fell in the range the Delta Agent build
	// that started the run was tested with: AgentCompatOK, AgentCompatOld,
	// AgentCompatNew or AgentCompatUnknown. Empty with no version.
	AgentCompat string `json:"agent_compat,omitempty"`
	// Sandbox is the recipe the run started with, in a project that has the
	// switch on (Project.Sandbox). Nil on every other run.
	Sandbox *SandboxRecipe `json:"sandbox,omitempty"`
	// HostNote is the note of a project on the host that the run started under.
	HostNote *HostNote `json:"host_note,omitempty"`
	// Transport is how Delta Agent drives the run's agent, fixed when the run
	// is created: empty is its terminal app, TransportAppServer the messages
	// of `codex app-server`, TransportStreamJSON those of `claude --print`,
	// TransportACP those of a custom agent's Agent Client Protocol.
	Transport string `json:"transport,omitempty"`
}

// TransportAppServer is the Run.Transport of a Codex run that is driven over
// `codex app-server`; its pane has no screen to read or type into.
const TransportAppServer = "app-server"

// TransportStreamJSON is the Run.Transport of a Claude Code run that is driven
// over stream-json messages (`claude --print`), without a screen likewise.
const TransportStreamJSON = "stream-json"

// TransportACP is the Run.Transport of a custom agent's run that is driven
// over the Agent Client Protocol.
const TransportACP = "acp"

// Where an agent CLI's version falls in the range Delta Agent was tested with
// (internal/agentcheck's Compatibility).
const (
	AgentCompatOK      = "ok"
	AgentCompatOld     = "old"
	AgentCompatNew     = "new"
	AgentCompatUnknown = "unknown"
)

// RunExitMoved is the exit reason of the ended run a move to another machine
// writes: it ran no agent, and holds the task's checkout on its new
// machine and the conversation so far (Handoff).
const RunExitMoved = "moved"

// WorktreeRef is the narrow set of run columns written when a run starts in an
// isolated worktree.
type WorktreeRef struct {
	Path       string
	Branch     string
	BaseCommit string
	BaseBranch string
}

// ErrorUsageLimit is the ToolName of an error message (role system, kind
// error) that says a plan's usage limit ended the turn. It is set only from a
// record that the agent CLI or Delta Agent itself writes, never from words a
// model can write.
const ErrorUsageLimit = "usage_limit"

// Message is one normalized conversation block.
type Message struct {
	ID      string      `json:"id"`
	RunID   string      `json:"run_id"`
	Seq     int64       `json:"seq"`
	Role    MessageRole `json:"role"`
	Kind    MessageKind `json:"kind"`
	Content string      `json:"content"`
	// ContentMsg is a status line Delta Agent wrote, as the panel's catalogue
	// words it; Content keeps its English. Nil for every other message and
	// for older status lines.
	ContentMsg *i18n.Msg `json:"content_msg,omitempty"`
	// ToolName is the tool of a tool block, or ErrorUsageLimit on an error.
	ToolName  string `json:"tool_name,omitempty"`
	Partial   bool   `json:"partial"`
	SourceKey string `json:"source_key,omitempty"`
	// ActorID and ActorName name the person who caused a user or system
	// message: who sent a follow-up, whose action wrote a status
	// line. Empty for an agent's own blocks and before accounts.
	ActorID   string    `json:"actor_id,omitempty"`
	ActorName string    `json:"actor_name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// TimelineEvent is an audit record for the task timeline.
type TimelineEvent struct {
	ID     int64  `json:"id"`
	TaskID string `json:"task_id,omitempty"`
	RunID  string `json:"run_id,omitempty"`
	// IssueID puts the event on an issue's activity as well.
	IssueID string         `json:"issue_id,omitempty"`
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
	// ActorID and ActorName name the person behind the event: a user's id
	// and display name at the time, or "operator" for the shared operator
	// token once accounts exist. Empty for an agent's, a schedule's or the
	// server's own event, and for every event from before accounts. The
	// store fills them from the context the event is appended with
	// (WithActor) when the event leaves them empty.
	ActorID   string    `json:"actor_id,omitempty"`
	ActorName string    `json:"actor_name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SettingOverride is one runtime setting stored over config.toml. Key is the
// config path it overrides (queue.max_concurrent, notifications.webhooks.ops,
// ...) and Value its JSON value. It is never returned by the API as is: a
// webhook destination's value holds its secret URL.
type SettingOverride struct {
	Key       string
	Value     json.RawMessage
	UpdatedAt time.Time
}

// Repo is a remembered working directory.
type Repo struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// TaskStats is the small aggregate the task detail header shows.
type TaskStats struct {
	Messages       int        `json:"messages"`
	LastActivityAt *time.Time `json:"last_activity_at,omitempty"`
}

// Background job kinds.
const (
	BackgroundShell   = "shell"
	BackgroundMonitor = "monitor"
	BackgroundAgent   = "agent"
)

// BackgroundJob is work an agent left running outside its turn: a background
// shell command, a monitor or a background subagent. It is read from the
// agent's native transcript and lives only as long as the run's agent.
type BackgroundJob struct {
	// ID is the agent's own handle for the job (Claude task id, Codex
	// session id, OpenCode shell id, Antigravity CLI task or subagent id).
	ID string `json:"id"`
	// Kind is shell, monitor or agent.
	Kind string `json:"kind"`
	// Command is the shell command the job runs. It is empty when the agent
	// did not record one (a subagent, or a Codex command Delta Agent could not
	// match to its process).
	Command string `json:"command,omitempty"`
	// Description is the agent's one-line label for the job, when it gave one.
	Description string    `json:"description,omitempty"`
	StartedAt   time.Time `json:"started_at"`
}

// TaskView is a task with its current run and aggregates, as returned by the API.
type TaskView struct {
	Task
	Run   *Run       `json:"run,omitempty"`
	Stats *TaskStats `json:"stats,omitempty"`
	// Usage is the task's usage over every run, broken down by subscription
	// and model. Nil until an agent reports usage.
	Usage *TaskUsage `json:"usage,omitempty"`
	// Profile is the compact profile summary for cards and chips. It is nil
	// when the task has no profile or the profile was deleted.
	Profile *ProfileSummary `json:"profile,omitempty"`
	// Context mirrors Task.Context for clients that read the view directly.
	Context string `json:"context,omitempty"`
	// Warning is a human-readable advisory (for example an agent whose herdr
	// status is unknown, or an unresolved dependency). Empty when there is
	// nothing to flag. WarningMsgs holds each advisory Warning joins with
	// "; ", as the panel's catalogue words it.
	Warning     string      `json:"warning,omitempty"`
	WarningMsgs []*i18n.Msg `json:"warning_msgs,omitempty"`
	// Issue is the compact issue this task belongs to. Nil when the task has
	// no issue or the issue was deleted.
	Issue *IssueRef `json:"issue,omitempty"`
	// QueuePosition is 1-based among queued tasks in admission order: issue
	// priority, then age. It is 0 for tasks that are not queued.
	QueuePosition int `json:"queue_position,omitempty"`
	// Children lists follow-up tasks created from this one. It is populated on
	// the task detail response.
	Children []string `json:"children,omitempty"`
	// Subtasks lists the tasks this task's agent delegated, in creation order.
	// It is populated on the task detail response, and on the task list
	// response without each subtask's profile.
	Subtasks []SubtaskSummary `json:"subtasks,omitempty"`
	// ParentTitle names the task that delegated this subtask. It is
	// populated on the task list and the dashboard's queue.
	ParentTitle string `json:"parent_title,omitempty"`
	// HandedBackAt is set on a subtask's detail response when a human sent
	// its outcome to the parent's agent; it is the latest send.
	HandedBackAt *time.Time `json:"handed_back_at,omitempty"`
	// RubricChecks is the human sign-off state for Task.Rubric, one entry per
	// criterion. It is populated on the task detail response.
	RubricChecks []RubricCheck `json:"rubric_checks,omitempty"`
	// RubricCheckIDs binds Task.Rubric criteria to project checks: aligned
	// with the criteria, "" for an unbound criterion. Nil when no criterion is
	// bound. It is populated on the task detail response.
	RubricCheckIDs []string `json:"rubric_check_ids,omitempty"`
	// Checks is the latest result per project check that ran for this task,
	// in check order. It is populated on the task detail response.
	Checks []CheckRun `json:"checks,omitempty"`
	// ChecksDefined counts the project's enabled checks, so the task page can
	// offer to run checks that never ran. Detail response only.
	ChecksDefined int `json:"checks_defined,omitempty"`
	// Dialog is the dialog a blocked agent is showing, parsed into the
	// options it offers. It is set only while the task is in needs_input and
	// the dialog could be read.
	Dialog *Dialog `json:"dialog,omitempty"`
	// Background lists the shells, monitors and background subagents the
	// live run's agent has running, oldest first. It is what keeps a task
	// in waiting instead of review.
	Background []BackgroundJob `json:"background,omitempty"`
	// PendingSecretRequests counts the agent's consent requests for
	// always-ask secrets that wait for the human.
	PendingSecretRequests int `json:"pending_secret_requests,omitempty"`
	// SecretRequests lists this task's consent requests, newest first.
	// Detail response only.
	SecretRequests []SecretRequest `json:"secret_requests,omitempty"`
	// PendingSandboxQuestions counts what the live run asks a person from its
	// sandbox: a new host, a push.
	PendingSandboxQuestions int `json:"pending_sandbox_questions,omitempty"`
	// SandboxQuestions lists those of the latest run, newest first. The hosts
	// that were allowed are what it reaches besides its recipe. Detail
	// response only.
	SandboxQuestions []SandboxQuestion `json:"sandbox_questions,omitempty"`
	// SandboxState is where the task works: its latest run's, or the project's
	// for one that waits to start; the host without a project. HostNote is what
	// an admin wrote about working there.
	SandboxState string    `json:"sandbox_state,omitempty"`
	HostNote     *HostNote `json:"host_note,omitempty"`
	// KeptCommits says that commits of the agent may be kept apart from the
	// task's branch: GET /api/tasks/{id}/kept-commits has those that still
	// are. Detail response only.
	KeptCommits bool `json:"kept_commits,omitempty"`
	// Spend is the task's spend since a person last replied, against the
	// task limit that applies (spend_limits.go). Nil when no limit applies.
	Spend *TaskSpend `json:"spend,omitempty"`
	// LimitStop says that a usage limit is why the task does not go on. Nil
	// for every other reason it waits, failed or came to review. Detail
	// response only.
	LimitStop *LimitStop `json:"limit_stop,omitempty"`
	// AgentFinish is what an agent of Agent mode last did to finish the task
	// by itself, while that says something about it as it is now.
	AgentFinish *AgentFinish `json:"agent_finish,omitempty"`
	// StartedBy is the agent of Agent mode that started the task. Only GET
	// /api/tasks/{id} has it, and only for the person whose thread it was.
	StartedBy *TaskStarter `json:"started_by,omitempty"`
}

// RunSummary is the compact run carried by a TaskSummary: when it ran, the
// branch and worktree it used, and its reported cost. GET /api/tasks/{id}
// carries the full Run.
type RunSummary struct {
	StartedAt      time.Time     `json:"started_at"`
	EndedAt        *time.Time    `json:"ended_at,omitempty"`
	LastActivityAt time.Time     `json:"last_activity_at"`
	Branch         string        `json:"branch,omitempty"`
	WorktreePath   string        `json:"worktree_path,omitempty"`
	Usage          *UsageSummary `json:"usage,omitempty"`
}

// UsageSummary is the part of a run's usage a list shows: its cost.
type UsageSummary struct {
	CostUSD float64 `json:"cost_usd"`
}

// TaskUsageSummary is the part of a task's usage a list shows: its total
// reported cost over every run, including runs on earlier subscriptions or
// models.
type TaskUsageSummary struct {
	CostUSD float64 `json:"cost_usd"`
}

// TaskSummary is the compact task row list endpoints return: GET /api/tasks,
// GET /api/queue, POST /api/queue/order, GET /api/profiles/{id}/work,
// Dashboard.queued and task search hits. It omits context, context_inputs
// and rubric, carries only the opening of prompt, and reduces run to
// RunSummary. The full task stays at GET /api/tasks/{id} as a TaskView.
type TaskSummary struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title"`
	// Prompt is the opening of the brief (at most 240 characters, ending in
	// "…" when cut); the full brief is on GET /api/tasks/{id}.
	Prompt          string         `json:"prompt"`
	RepoPath        string         `json:"repo_path"`
	AgentKind       string         `json:"agent_kind"`
	AgentModel      string         `json:"agent_model,omitempty"`
	AgentEffort     string         `json:"agent_effort,omitempty"`
	AgentAccount    string         `json:"agent_account,omitempty"`
	AgentConfigDir  string         `json:"agent_config_dir,omitempty"`
	Status          TaskStatus     `json:"status"`
	ProfileID       string         `json:"profile_id,omitempty"`
	TemplateID      string         `json:"template_id,omitempty"`
	ScheduleID      string         `json:"schedule_id,omitempty"`
	TriggerID       string         `json:"trigger_id,omitempty"`
	IssueID         string         `json:"issue_id,omitempty"`
	RubricID        string         `json:"rubric_id,omitempty"`
	ParentID        string         `json:"parent_id,omitempty"`
	SubtaskKey      string         `json:"subtask_key,omitempty"`
	DependsOn       string         `json:"depends_on,omitempty"`
	ArtifactRefs    []ArtifactRef  `json:"artifact_refs,omitempty"`
	ImageRefs       []ImageRef     `json:"image_refs,omitempty"`
	AutoStart       bool           `json:"auto_start,omitempty"`
	Worktree        bool           `json:"worktree,omitempty"`
	UsageLimited    bool           `json:"usage_limited,omitempty"`
	PermissionMode  PermissionMode `json:"permission_mode"`
	RunnerID        string         `json:"runner_id,omitempty"`
	RunnerPool      bool           `json:"runner_pool,omitempty"`
	RunnerLabels    []string       `json:"runner_labels,omitempty"`
	QueueHold       *QueueHold     `json:"queue_hold,omitempty"`
	Question        *TaskQuestion  `json:"question,omitempty"`
	BakeOffID       string         `json:"bake_off_id,omitempty"`
	CreatedByTaskID string         `json:"created_by_task_id,omitempty"`
	CreatedByUserID string         `json:"created_by_user_id,omitempty"`
	StartBranch     string         `json:"start_branch,omitempty"`
	StartWorktree   string         `json:"start_worktree,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	FinishedAt      *time.Time     `json:"finished_at,omitempty"`
	Error           string         `json:"error,omitempty"`

	Run                   *RunSummary       `json:"run,omitempty"`
	Usage                 *TaskUsageSummary `json:"usage,omitempty"`
	Profile               *ProfileSummary   `json:"profile,omitempty"`
	Issue                 *IssueRef         `json:"issue,omitempty"`
	Warning               string            `json:"warning,omitempty"`
	WarningMsgs           []*i18n.Msg       `json:"warning_msgs,omitempty"`
	QueuePosition         int               `json:"queue_position,omitempty"`
	Subtasks              []SubtaskSummary  `json:"subtasks,omitempty"`
	ParentTitle           string            `json:"parent_title,omitempty"`
	HandedBackAt          *time.Time        `json:"handed_back_at,omitempty"`
	Background            []BackgroundJob   `json:"background,omitempty"`
	PendingSecretRequests int               `json:"pending_secret_requests,omitempty"`
	// PendingSandboxQuestions is TaskView.PendingSandboxQuestions.
	PendingSandboxQuestions int `json:"pending_sandbox_questions,omitempty"`
	// SandboxState is TaskView.SandboxState.
	SandboxState string `json:"sandbox_state,omitempty"`
}

// TaskSummaryOf converts a stored task to its list row, dropping the heavy
// detail-only fields and excerpting the prompt.
func TaskSummaryOf(t Task) TaskSummary {
	return TaskSummary{
		ID:              t.ID,
		ProjectID:       t.ProjectID,
		Title:           t.Title,
		Prompt:          PromptExcerpt(t.Prompt),
		RepoPath:        t.RepoPath,
		AgentKind:       t.AgentKind,
		AgentModel:      t.AgentModel,
		AgentEffort:     t.AgentEffort,
		AgentAccount:    t.AgentAccount,
		AgentConfigDir:  t.AgentConfigDir,
		Status:          t.Status,
		ProfileID:       t.ProfileID,
		TemplateID:      t.TemplateID,
		ScheduleID:      t.ScheduleID,
		TriggerID:       t.TriggerID,
		IssueID:         t.IssueID,
		RubricID:        t.RubricID,
		ParentID:        t.ParentID,
		SubtaskKey:      t.SubtaskKey,
		DependsOn:       t.DependsOn,
		ArtifactRefs:    t.ArtifactRefs,
		ImageRefs:       t.ImageRefs,
		AutoStart:       t.AutoStart,
		Worktree:        t.Worktree,
		UsageLimited:    t.UsageLimited,
		PermissionMode:  t.PermissionMode,
		RunnerID:        t.RunnerID,
		RunnerPool:      t.RunnerPool,
		RunnerLabels:    t.RunnerLabels,
		QueueHold:       t.QueueHold,
		Question:        t.Question,
		BakeOffID:       t.BakeOffID,
		CreatedByTaskID: t.CreatedByTaskID,
		CreatedByUserID: t.CreatedByUserID,
		StartBranch:     t.StartBranch,
		StartWorktree:   t.StartWorktree,
		CreatedAt:       t.CreatedAt,
		UpdatedAt:       t.UpdatedAt,
		FinishedAt:      t.FinishedAt,
		Error:           t.Error,
	}
}

// PromptExcerpt is the opening of a task brief for list rows.
func PromptExcerpt(prompt string) string {
	const limit = 240
	runes := []rune(prompt)
	if len(runes) <= limit {
		return prompt
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}

// RunSummaryOf reduces a run to the fields task lists show.
func RunSummaryOf(run *Run) *RunSummary {
	if run == nil {
		return nil
	}
	out := &RunSummary{
		StartedAt:      run.StartedAt,
		EndedAt:        run.EndedAt,
		LastActivityAt: run.LastActivityAt,
		Branch:         run.Branch,
		WorktreePath:   run.WorktreePath,
	}
	if run.Usage != nil {
		out.Usage = &UsageSummary{CostUSD: run.Usage.CostUSD}
	}
	return out
}

// TaskCounts is GET /api/tasks/counts: how many tasks match the list filters
// by status, their total, and how many only answer a question about the code.
// Every known status is present, zero when none. Such a question in review is
// in Total and Questions but not in the count of its status, which is what a
// person has to review.
type TaskCounts struct {
	Counts    map[string]int `json:"counts"`
	Total     int            `json:"total"`
	Questions int            `json:"questions"`
}

// MarshalJSON keeps Task.Context and TaskView.Context in sync. The embedded
// Task field is shadowed by the convenience field, so either one set by a
// caller must still appear on the wire.
func (v TaskView) MarshalJSON() ([]byte, error) {
	type view TaskView
	if v.Context == "" {
		v.Context = v.Task.Context
	}
	return json.Marshal(view(v))
}

// UnmarshalJSON restores both copies of the context field so a decoded view
// behaves the same as one built by the orchestrator.
func (v *TaskView) UnmarshalJSON(data []byte) error {
	type view TaskView
	var decoded view
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*v = TaskView(decoded)
	if v.Task.Context == "" {
		v.Task.Context = v.Context
	}
	return nil
}

// Template is a reusable task preset.
type Template struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id,omitempty"`
	Name      string `json:"name"`
	Prompt    string `json:"prompt"`
	RepoPath  string `json:"repo_path,omitempty"`
	AgentKind string `json:"agent_kind,omitempty"`
	// AgentModel and AgentEffort only apply together with AgentKind.
	AgentModel  string `json:"agent_model,omitempty"`
	AgentEffort string `json:"agent_effort,omitempty"`
	// AgentAccount is a template's Claude account pin: absent/"" leaves it
	// unpinned, "default" explicitly pins the implicit account, and a named id
	// pins that account. A non-empty pin is only valid on an AgentKind that
	// runs on a Claude account: "claude", or "opencode" with a
	// claude-agent/<model> AgentModel.
	AgentAccount string `json:"agent_account,omitempty"`
	Worktree     bool   `json:"worktree"`
	// PermissionMode is the template's tasks' permission mode; "" inherits
	// the profile's, then the project's.
	PermissionMode PermissionMode `json:"permission_mode,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

// AgentProfile is a named agent with a role, standing instructions and
// optional task defaults. Profiles own reusable skills and profile-scoped
// memories, and their work history is the tasks that reference them.
type AgentProfile struct {
	ID           string `json:"id"`
	ProjectID    string `json:"project_id,omitempty"`
	Name         string `json:"name"`
	Role         string `json:"role"`
	Instructions string `json:"instructions"`
	Emoji        string `json:"emoji"`
	Accent       string `json:"accent"`
	// AgentKind, RepoPath and Worktree are defaults for new tasks. Explicit
	// request fields and templates take precedence over them.
	AgentKind string `json:"agent_kind,omitempty"`
	// AgentModel and AgentEffort only apply together with AgentKind.
	AgentModel  string `json:"agent_model,omitempty"`
	AgentEffort string `json:"agent_effort,omitempty"`
	// AgentAccount is a profile's Claude account pin: absent/"" leaves it
	// unpinned, "default" explicitly pins the implicit account, and a named id
	// pins that account. A non-empty pin is only valid on an AgentKind that
	// runs on a Claude account: "claude", or "opencode" with a
	// claude-agent/<model> AgentModel.
	AgentAccount string `json:"agent_account,omitempty"`
	RepoPath     string `json:"repo_path,omitempty"`
	Worktree     bool   `json:"worktree"`
	// PlatformCore opts the profile's new tasks into the Delta Agent core: their
	// replies guide and reply-block protocols go in the agent's system prompt
	// or instructions (Claude, Codex, OpenCode) or at the head of the brief,
	// not the context. False leaves it to the parent task and [agents]
	// platform_core.
	PlatformCore bool `json:"platform_core"`
	// AutocompactTokens is the profile's default compaction window (0: none),
	// 100000 to 300000 tokens for the claude, codex and opencode kinds.
	AutocompactTokens int64 `json:"autocompact_tokens,omitempty"`
	// PermissionMode is the profile's tasks' permission mode; "" inherits the
	// project's.
	PermissionMode PermissionMode `json:"permission_mode,omitempty"`
	// RubricID is the profile's default definition of done. New tasks inherit
	// it unless the request names a different rubric.
	RubricID  string    `json:"rubric_id,omitempty"`
	Archived  bool      `json:"archived"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// SkillIDs are the skills attached to the profile in stable (name, id)
	// order. Profile memories are found by scope=profile and profile_id, not a
	// join table.
	SkillIDs  []string `json:"skill_ids"`
	MemoryIDs []string `json:"memory_ids"`
	// Stats is populated on profile list/detail responses.
	Stats *ProfileStats `json:"stats,omitempty"`
}

// SubtaskSummary is the compact shape of a delegated task on its parent's
// detail view.
type SubtaskSummary struct {
	ID        string          `json:"id"`
	Key       string          `json:"key"`
	Title     string          `json:"title"`
	Status    TaskStatus      `json:"status"`
	AgentKind string          `json:"agent_kind"`
	DependsOn string          `json:"depends_on,omitempty"`
	Profile   *ProfileSummary `json:"profile,omitempty"`
	// Issue is the sub-issue of the parent's issue this subtask works on.
	// Delta Agent sends such a subtask's outcome to the parent's agent itself.
	// Set on the parent's detail view only.
	Issue *IssueRef `json:"issue,omitempty"`
	// HandedBackAt is when this subtask's outcome was last sent to the
	// parent's agent. Nil when it was never sent.
	HandedBackAt *time.Time `json:"handed_back_at,omitempty"`
}

// ProfileSummary is the compact profile shape embedded in task views.
type ProfileSummary struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	Emoji  string `json:"emoji"`
	Accent string `json:"accent"`
}

// ProfileStats is the aggregate a profile card shows.
type ProfileStats struct {
	Total      int `json:"total"`
	Active     int `json:"active"`
	NeedsInput int `json:"needs_input"`
	Done       int `json:"done"`
	Failed     int `json:"failed"`
	// CostUSD is the sum of every task's per-run work in the profile,
	// counting a resumed run only by its increase over the attempt before.
	CostUSD float64 `json:"cost_usd"`
	// LastActivityAt is max(run.last_activity_at, task.updated_at) across the
	// profile's tasks. Nil when the profile has no work.
	LastActivityAt *time.Time `json:"last_activity_at,omitempty"`
}

// Skill is a reusable method: what it does, when to use it and the instructions
// injected into a task's context.
type Skill struct {
	ID           string   `json:"id"`
	ProjectID    string   `json:"project_id,omitempty"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	WhenToUse    string   `json:"when_to_use"`
	Instructions string   `json:"instructions"`
	Tags         []string `json:"tags"`
	// Group is the heading the skill is listed under in the library and the
	// skill pickers. Empty means ungrouped.
	Group string `json:"group"`
	// BuiltinKey identifies a skill seeded into every project. It is stable
	// across installs; an empty key means a user-created skill.
	BuiltinKey string `json:"builtin_key,omitempty"`
	// BuiltinVersion records the seed version that created the row. It lets a
	// future release decide whether an untouched built-in should be refreshed.
	BuiltinVersion int `json:"builtin_version,omitempty"`
	// SourceID names the external source (a GitHub repository) the skill was
	// loaded from; empty for a skill written in Delta Agent. SourcePath is the
	// folder that holds its SKILL.md, relative to the repository root.
	SourceID   string `json:"source_id,omitempty"`
	SourcePath string `json:"source_path,omitempty"`
	// FileCount is how many supporting files (scripts, references) were
	// loaded with the skill from its source folder.
	FileCount int       `json:"file_count,omitempty"`
	Archived  bool      `json:"archived"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SkillFile is one supporting file of a skill loaded from a source: a script
// or reference beside its SKILL.md. Path is relative to the skill's folder.
type SkillFile struct {
	Path       string `json:"path"`
	Executable bool   `json:"executable"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Data       []byte `json:"-"`
}

// SkillFileView is one supporting file as the read-only viewer shows it.
// Content holds the text of a UTF-8 file (Truncated when cut at the viewer's
// cap); a binary file has Text false and only its MediaType.
type SkillFileView struct {
	SkillFile
	// Name is the last element of Path.
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Text      bool   `json:"text"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// SkillSource is a GitHub repository a project loaded skills from. Ref is the
// branch, tag or commit asked for (empty: the default branch) and Path the
// folder the scan was narrowed to (empty: the whole repository). CommitSHA is
// the commit the skills were last read from.
type SkillSource struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Owner     string    `json:"owner"`
	Repo      string    `json:"repo"`
	Ref       string    `json:"ref"`
	Path      string    `json:"path"`
	URL       string    `json:"url"`
	CommitSHA string    `json:"commit_sha"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	PulledAt  time.Time `json:"pulled_at"`
	// SkillCount is how many of the project's skills (archived included)
	// point at this source. Filled by list reads only.
	SkillCount int `json:"skill_count"`
}

// Memory is a standing fact. Scope decides where it applies: global, to one
// profile, or to one repository checkout.
type Memory struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id,omitempty"`
	Content    string    `json:"content"`
	Category   string    `json:"category"`
	Importance int       `json:"importance"`
	Pinned     bool      `json:"pinned"`
	Tags       []string  `json:"tags"`
	WhenToUse  string    `json:"when_to_use"`
	Scope      string    `json:"scope"` // global|profile|repo
	ProfileID  string    `json:"profile_id,omitempty"`
	RepoPath   string    `json:"repo_path,omitempty"`
	Source     string    `json:"source"` // user|manual|learned
	Archived   bool      `json:"archived"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Memory scopes and sources are validated by the API/store. They are plain
// strings on the model so older rows with a future label remain readable.
const (
	MemoryScopeGlobal  = "global"
	MemoryScopeProfile = "profile"
	MemoryScopeRepo    = "repo"

	MemorySourceUser    = "user"
	MemorySourceManual  = "manual"
	MemorySourceLearned = "learned"
)

// Rubric is a reusable definition of done: an ordered list of criteria a
// finished turn is reviewed against.
type Rubric struct {
	ID          string   `json:"id"`
	ProjectID   string   `json:"project_id,omitempty"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Criteria    []string `json:"criteria"`
	// CheckIDs binds criteria to project checks: aligned with Criteria, ""
	// for an unbound criterion. Nil when no criterion is bound.
	CheckIDs  []string  `json:"check_ids,omitempty"`
	Archived  bool      `json:"archived"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RubricCheck is the human verdict for one criterion of a task's rubric
// snapshot. State is "pass" or "open"; a missing row reads as open.
type RubricCheck struct {
	Position  int        `json:"position"`
	State     string     `json:"state"` // pass|open
	Note      string     `json:"note"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Rubric states accepted by the API.
const (
	RubricStateOpen = "open"
	RubricStatePass = "pass"
)

// Check is a project-scoped command that verifies a task's working
// directory, for example `make verify`. It is operator configuration: the
// server runs the command as its own OS user through sh -c.
type Check struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id,omitempty"`
	Name      string `json:"name"`
	Command   string `json:"command"`
	// TimeoutSeconds bounds one execution; the process group is killed past
	// it. Defaults to 600.
	TimeoutSeconds int `json:"timeout_seconds"`
	// Enabled checks run on request; disabled ones only by explicit id.
	Enabled bool `json:"enabled"`
	// RunOnReview starts the check whenever a turn settles into review.
	RunOnReview bool      `json:"run_on_review"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CheckRunStatus is the state of one check execution.
type CheckRunStatus string

const (
	CheckQueued    CheckRunStatus = "queued"
	CheckRunning   CheckRunStatus = "running"
	CheckPassed    CheckRunStatus = "passed"
	CheckFailed    CheckRunStatus = "failed"
	CheckTimeout   CheckRunStatus = "timeout"
	CheckError     CheckRunStatus = "error"
	CheckCancelled CheckRunStatus = "cancelled"
)

// Pending reports whether the execution has not finished yet.
func (s CheckRunStatus) Pending() bool { return s == CheckQueued || s == CheckRunning }

// Failing reports whether the execution finished without passing for a
// reason that is the work's or the command's (not a cancellation).
func (s CheckRunStatus) Failing() bool {
	return s == CheckFailed || s == CheckTimeout || s == CheckError
}

// Check run sources.
const (
	CheckSourceReview = "review"
	CheckSourceManual = "manual"
)

// CheckRun is one execution of a check for a task. Name and command are the
// definition as it was when the run was queued.
type CheckRun struct {
	ID      string `json:"id"`
	TaskID  string `json:"task_id"`
	RunID   string `json:"run_id,omitempty"`
	CheckID string `json:"check_id"`
	Name    string `json:"name"`
	Command string `json:"command"`
	// Dir is the working directory the command ran in.
	Dir string `json:"dir,omitempty"`
	// Source is review (a settled turn) or manual (a person or their agent of
	// Agent mode asked).
	Source   string         `json:"source"`
	Status   CheckRunStatus `json:"status"`
	ExitCode *int           `json:"exit_code,omitempty"`
	// Output is the last 64 KiB of combined stdout and stderr.
	Output string `json:"output,omitempty"`
	// OutputTruncated reports that earlier output was dropped.
	OutputTruncated bool `json:"output_truncated,omitempty"`
	// Reason explains error, timeout and cancelled results.
	Reason string `json:"reason,omitempty"`
	// Commit is the commit the folder was on when the check started, and Tree
	// how the folder was from start to end. The result is about Commit only
	// when Tree is TreeClean.
	Commit     string     `json:"commit,omitempty"`
	Tree       string     `json:"tree,omitempty"`
	DurationMS int64      `json:"duration_ms"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// ActionID is the action of an Agent thread that asked for it. Threads are
	// private, so it stays here.
	ActionID string `json:"-"`
}

// How the folder of a check was while it ran (CheckRun.Tree). Empty is
// unknown, which counts as not clean.
const (
	// TreeClean is the same commit with nothing uncommitted, at the start and
	// at the end.
	TreeClean = "clean"
	// TreeDirty is something uncommitted at one of those moments.
	TreeDirty = "dirty"
	// TreeMoved is another commit at the end.
	TreeMoved = "moved"
)

// Learning is a memory or skill an agent proposed at the end of a run. The
// human accepts or dismisses it from the learning inbox.
type Learning struct {
	ID         string `json:"id"`
	ProjectID  string `json:"project_id,omitempty"`
	TaskID     string `json:"task_id"`
	RunID      string `json:"run_id"`
	ProfileID  string `json:"profile_id,omitempty"`
	Kind       string `json:"kind"` // memory|skill
	Title      string `json:"title"`
	Summary    string `json:"summary,omitempty"`
	Content    string `json:"content"`
	Category   string `json:"category,omitempty"`
	Importance int    `json:"importance,omitempty"`
	WhenToUse  string `json:"when_to_use,omitempty"`
	// Group is the library group a skill proposal suggests ("" = ungrouped).
	Group string   `json:"group,omitempty"`
	Tags  []string `json:"tags"`
	// Fingerprint is the de-duplication key for a proposal. It is never sent to
	// clients; it exists so a re-read transcript cannot duplicate a row.
	Fingerprint string `json:"-"`
	// Status is proposed, accepted or dismissed.
	Status     string    `json:"status"`
	AcceptedID string    `json:"accepted_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Learning kinds and states.
const (
	LearningKindMemory = "memory"
	LearningKindSkill  = "skill"

	LearningStatusProposed  = "proposed"
	LearningStatusAccepted  = "accepted"
	LearningStatusDismissed = "dismissed"
)

// AgentSetup is one project-setup session: a Claude Code task that reads the
// project and proposes specialist agent profiles. Nothing is created until a
// human approves; the approved profiles are recorded in CreatedProfileIDs.
type AgentSetup struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	TaskID    string `json:"task_id"`
	// Status is scanning, proposed, applied or discarded.
	Status string `json:"status"`
	// Focus is the optional steering the human gave when starting the scan.
	Focus string `json:"focus,omitempty"`
	// Summary is the project intent as the agent understood it.
	Summary   string          `json:"summary"`
	Proposals []AgentProposal `json:"proposals"`
	// Revision counts proposal blocks received. A reply asking for changes
	// produces a new revision that replaces the proposals.
	Revision          int      `json:"revision"`
	CreatedProfileIDs []string `json:"created_profile_ids"`
	// Fingerprints identify proposal blocks already captured. Never sent to
	// clients; they keep a transcript re-read from replaying old revisions.
	Fingerprints []string  `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	// Task is the setup task's view, attached on API responses.
	Task *TaskView `json:"task,omitempty"`
}

// AgentProposal is one proposed profile. Skills are the library skill names
// the agent named; SkillIDs and Exists are resolved against the project when
// the setup is read, so they track library and roster changes.
type AgentProposal struct {
	Key          string   `json:"key"`
	Name         string   `json:"name"`
	Role         string   `json:"role"`
	Emoji        string   `json:"emoji,omitempty"`
	Accent       string   `json:"accent,omitempty"`
	Why          string   `json:"why,omitempty"`
	Instructions string   `json:"instructions"`
	Skills       []string `json:"skills"`
	SkillIDs     []string `json:"skill_ids"`
	// MissingSkills lists the skill names with no match in the project's
	// library. They are shown, never attached.
	MissingSkills []string `json:"missing_skills"`
	// Exists marks a proposal whose name matches an active profile in the
	// project. Apply skips it rather than creating a duplicate.
	Exists bool `json:"exists,omitempty"`
}

// Agent setup states.
const (
	AgentSetupScanning  = "scanning"
	AgentSetupProposed  = "proposed"
	AgentSetupApplied   = "applied"
	AgentSetupDiscarded = "discarded"
)

// Artifact is a project-scoped deliverable. Type is metadata for the viewer
// and the authoring skill. Every type but image is an HTML document the
// platform renders in a sandbox; an image artifact carries raster bytes in
// Data (served by GET /api/artifacts/{id}/raw, never in JSON) and an empty
// HTML.
type Artifact struct {
	ID          string `json:"id"`
	ProjectID   string `json:"project_id,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	Key         string `json:"key,omitempty"`
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description"`
	HTML        string `json:"html"`
	// MIME is the sniffed type of an image artifact's Data; empty otherwise.
	MIME string `json:"mime,omitempty"`
	// Data is an image artifact's bytes.
	Data    []byte `json:"-"`
	Version int    `json:"version"`
	// SizeBytes is derived from HTML, or Data for an image, for cards and
	// headers.
	SizeBytes int `json:"size_bytes"`
	// CreatedBy is user or agent.
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// VersionBy (user or agent; empty when unknown), VersionTaskID,
	// VersionRunID and VersionAt record who made the current version and
	// when. RestoredFrom is the earlier version a restore copied, 0 when the
	// version was not a restore. They move into the revision when the next
	// version replaces this one.
	VersionBy     string    `json:"version_by,omitempty"`
	VersionTaskID string    `json:"version_task_id,omitempty"`
	VersionRunID  string    `json:"version_run_id,omitempty"`
	VersionAt     time.Time `json:"version_at"`
	RestoredFrom  int       `json:"restored_from,omitempty"`
}

// ArtifactVersion is one version of an artifact in its history, without the
// body: the current version (Current) or an earlier one kept as a revision.
// CreatedBy, TaskID and RunID say who made the version; CreatedAt is when.
// ReplacedAt is when the next version replaced it (zero for the current one).
type ArtifactVersion struct {
	Version      int       `json:"version"`
	Current      bool      `json:"current,omitempty"`
	Type         string    `json:"type"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	MIME         string    `json:"mime,omitempty"`
	SizeBytes    int       `json:"size_bytes"`
	CreatedBy    string    `json:"created_by,omitempty"`
	TaskID       string    `json:"task_id,omitempty"`
	RunID        string    `json:"run_id,omitempty"`
	RestoredFrom int       `json:"restored_from,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	ReplacedAt   time.Time `json:"replaced_at,omitzero"`
}

// ArtifactRevision is one version with its body: HTML, or an image's bytes
// in Data (served by GET /api/artifacts/{id}/revisions/{version}/raw, never
// in JSON).
type ArtifactRevision struct {
	ArtifactID string `json:"artifact_id"`
	ArtifactVersion
	HTML string `json:"html"`
	Data []byte `json:"-"`
}

// ArtifactRef names an artifact referenced from a brief or a message. Title
// and type are a snapshot for display; the id is what the agent publishes to.
type ArtifactRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Type  string `json:"type"`
	// MIME is set for an image artifact; it picks the exported file's
	// extension.
	MIME string `json:"mime,omitempty"`
}

// Image is an image a human attached to a brief or message. The bytes are
// stored separately and served by GET /api/images/{id}; this is the metadata.
// TaskID is empty until the image is first sent.
type Image struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id,omitempty"`
	TaskID    string    `json:"task_id,omitempty"`
	Name      string    `json:"name"`
	MIME      string    `json:"mime"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

// ImageRef names an image attached to a brief: a display snapshot plus the id
// the image is served and exported by.
type ImageRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int64  `json:"size"`
}

// ArtifactSummary is the list shape: enough to show a card without loading the
// document body.
type ArtifactSummary struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id,omitempty"`
	TaskID      string    `json:"task_id,omitempty"`
	Key         string    `json:"key,omitempty"`
	Type        string    `json:"type"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	MIME        string    `json:"mime,omitempty"`
	Version     int       `json:"version"`
	SizeBytes   int       `json:"size_bytes"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Artifact types.
const (
	ArtifactTypeHTML       = "html"
	ArtifactTypeDoc        = "doc"
	ArtifactTypeSlides     = "slides"
	ArtifactTypeDesign     = "design"
	ArtifactTypeWhiteboard = "whiteboard"
	ArtifactTypeImage      = "image"
)

// ArtifactCreators records provenance.
const (
	ArtifactByUser  = "user"
	ArtifactByAgent = "agent"
)

// Schedule is a recurring task definition. The scheduler creates a task from
// the schedule's prompt and template defaults at each occurrence.
// NextRunAt, LastRunAt and LastTaskID are owned by the scheduler, not by the
// create/update payload.
type Schedule struct {
	ID          string `json:"id"`
	ProjectID   string `json:"project_id,omitempty"`
	Name        string `json:"name"`
	Prompt      string `json:"prompt"`
	TemplateID  string `json:"template_id,omitempty"`
	RepoPath    string `json:"repo_path,omitempty"`
	AgentKind   string `json:"agent_kind,omitempty"`
	AgentModel  string `json:"agent_model,omitempty"`
	AgentEffort string `json:"agent_effort,omitempty"`
	Worktree    bool   `json:"worktree"`
	// KeptSettings are the settings of the archived named agent it used.
	// Nil when it used none, or once a person removed them.
	KeptSettings *KeptSettings `json:"kept_settings,omitempty"`
	// PausedReason is why the upgrade that archived the named agents switched
	// it off; "" when it did not. Switching it on clears it.
	PausedReason PausedReason `json:"paused_reason,omitempty"`
	// PermissionMode is the resolved mode every occurrence's task runs with.
	// It is stored explicitly, like the agent kind, so the schedule shows
	// what its unattended tasks may do.
	PermissionMode PermissionMode `json:"permission_mode"`
	// Kind is ScheduleInterval or ScheduleCalendar. An interval schedule
	// repeats every IntervalMinutes; a calendar schedule runs at each of Times
	// on each of Weekdays, read as wall-clock time in Timezone.
	Kind            string `json:"kind"`
	IntervalMinutes int    `json:"interval_minutes"` // 0 for a calendar schedule
	// Times are "HH:MM" (24-hour), sorted and unique. Calendar only.
	Times []string `json:"times,omitempty"`
	// Weekdays are "mon".."sun" in Monday-first order. Calendar only.
	Weekdays []string `json:"weekdays,omitempty"`
	// Timezone is an IANA zone name. Calendar only.
	Timezone string `json:"timezone,omitempty"`
	// MissedRun is ScheduleMissedSkip or ScheduleMissedRunOnce: what the
	// scheduler does with occurrences it could not run on time.
	MissedRun string `json:"missed_run"`
	Enabled   bool   `json:"enabled"`
	// NextRunAt is the next due occurrence. Nil means due immediately.
	NextRunAt *time.Time `json:"next_run_at,omitempty"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	// LastTaskID links the most recently created task. The scheduler skips an
	// occurrence while that task is still queued or active.
	LastTaskID string `json:"last_task_id,omitempty"`
	// SkippedCount, SkippedSince and BlockedByTaskID describe the current run
	// of consecutive skips (the streak): how many due occurrences the
	// scheduler skipped because BlockedByTaskID was still live, and when the
	// first of them was due. They are owned by the scheduler and cleared when
	// the schedule creates a task again; SkippedCount is 0 without a streak.
	SkippedCount    int        `json:"skipped_count"`
	SkippedSince    *time.Time `json:"skipped_since,omitempty"`
	BlockedByTaskID string     `json:"blocked_by_task_id,omitempty"`
	// SkipAlertedAt is when the schedule_blocked notification went out for
	// this streak. It is sent once per blocking task.
	SkipAlertedAt *time.Time `json:"skip_alerted_at,omitempty"`
	// BlockedByStatus is the blocking task's status when the schedule was
	// read, not a stored column: a streak outlives its task until the next
	// occurrence runs, and this says whether the task is still live. Empty
	// without a streak, or when the task no longer exists.
	BlockedByStatus TaskStatus `json:"blocked_by_status,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Schedule kinds.
const (
	ScheduleInterval = "interval"
	ScheduleCalendar = "calendar"
)

// Missed-run policies: drop occurrences the scheduler could not run on time,
// or run one catch-up task for all of them.
const (
	ScheduleMissedSkip    = "skip"
	ScheduleMissedRunOnce = "run_once"
)

// Trigger actions: start a task (the default) or file a triage issue.
const (
	TriggerActionTask  = "task"
	TriggerActionIssue = "issue"
)

// Trigger is an inbound task definition: something outside Delta Agent starts a
// task from it with one authenticated HTTP call. The task fields mirror a
// Schedule; the guards decide whether a call creates a task. LastFiredAt,
// LastTaskID and FireCount are owned by the fire path and count only calls
// that created a task.
type Trigger struct {
	ID          string `json:"id"`
	ProjectID   string `json:"project_id,omitempty"`
	Name        string `json:"name"`
	Prompt      string `json:"prompt"`
	TemplateID  string `json:"template_id,omitempty"`
	RepoPath    string `json:"repo_path,omitempty"`
	AgentKind   string `json:"agent_kind,omitempty"`
	AgentModel  string `json:"agent_model,omitempty"`
	AgentEffort string `json:"agent_effort,omitempty"`
	Worktree    bool   `json:"worktree"`
	// KeptSettings are the settings of the archived named agent it used.
	// Nil when it used none, or once a person removed them.
	KeptSettings *KeptSettings `json:"kept_settings,omitempty"`
	// PausedReason is why the upgrade that archived the named agents switched
	// it off; "" when it did not. Switching it on clears it.
	PausedReason PausedReason `json:"paused_reason,omitempty"`
	// PermissionMode is the resolved mode the trigger's tasks run with, as on
	// a Schedule.
	PermissionMode PermissionMode `json:"permission_mode"`
	Enabled        bool           `json:"enabled"`
	// SkipWhileActive skips a call while the last task it created is still
	// queued, starting, running or waiting for input.
	SkipWhileActive bool `json:"skip_while_active"`
	// MinIntervalSeconds skips a call that arrives sooner than this after the
	// last call that created a task. Zero disables the guard.
	MinIntervalSeconds int        `json:"min_interval_seconds"`
	LastFiredAt        *time.Time `json:"last_fired_at,omitempty"`
	LastTaskID         string     `json:"last_task_id,omitempty"`
	// Action is "task" (start a task) or "issue" (file a triage issue with
	// the rendered prompt). An issue trigger needs a project.
	Action string `json:"action"`
	// LastIssueID is the issue an issue trigger filed last.
	LastIssueID string `json:"last_issue_id,omitempty"`
	// LastIssueIdentifier is that issue's current identifier ("ABC-7"); empty
	// once the issue is deleted.
	LastIssueIdentifier string `json:"last_issue_identifier,omitempty"`
	FireCount           int    `json:"fire_count"`
	// SecretHash is the hex SHA-256 of the trigger's secret. It never leaves
	// the server: not in API responses and not in the export.
	SecretHash string    `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// DiffFile is one changed path in a task's change set.
type DiffFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"` // added|modified|deleted|renamed|copied|typechange|untracked|conflicted
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary"`
	// Touched reports that one of this task's own file tool calls (an edit,
	// write or patch in its transcript) named the path. Only set in snapshot
	// mode, and only when DiffResult.Attributed is true.
	Touched bool `json:"touched,omitempty"`
}

// Diff modes: a task's isolated worktree against its base commit, or a shared
// checkout against the snapshot taken when the task first started. Commits is
// one commit against another, without uncommitted work.
const (
	DiffModeWorktree = "worktree"
	DiffModeSnapshot = "snapshot"
	DiffModeCommits  = "commits"
)

// DiffResult is the reviewed change set of one task.
type DiffResult struct {
	// Mode is worktree, snapshot or commits.
	Mode string `json:"mode"`
	// BaseCommit is the worktree's base commit. Empty in snapshot mode.
	BaseCommit string `json:"base_commit"`
	// BaseTree is the snapshot tree the diff starts from. Snapshot mode only.
	BaseTree string `json:"base_tree,omitempty"`
	// BaseAt is when the base snapshot was taken. Snapshot mode only.
	BaseAt *time.Time `json:"base_at,omitempty"`
	Branch string     `json:"branch"`
	// WorktreePath is the worktree, or in snapshot mode the repository root.
	WorktreePath string     `json:"worktree_path"`
	Files        []DiffFile `json:"files"`
	Patch        string     `json:"patch"`
	Truncated    bool       `json:"truncated,omitempty"`
	// Attributed reports that Files carry Touched marks from the task's own
	// file tool calls. Shell commands are not attributed.
	Attributed bool `json:"attributed,omitempty"`
}

// BranchReport is GET /api/branches: the local branches and worktrees of a
// project's repositories, each compared with a base branch and linked to the
// tasks that worked on it.
type BranchReport struct {
	ProjectID string         `json:"project_id"`
	Repos     []RepoBranches `json:"repos"`
}

// RepoBranches is one repository of a branch report. Path is the repository's
// main checkout. Error is set, with Branches empty, when the repository could
// not be read (it moved, or is no longer a git checkout).
type RepoBranches struct {
	Path string `json:"path"`
	// RunnerID names the remote runner the repository is on, empty for
	// this server; Runner is its name.
	RunnerID string `json:"runner_id,omitempty"`
	Runner   string `json:"runner,omitempty"`
	// Base is the branch every other branch is compared with; DefaultBase is
	// the one detected when the request names none (origin/HEAD, then main,
	// then master, then the checked-out branch).
	Base        string `json:"base"`
	DefaultBase string `json:"default_base"`
	BaseHead    string `json:"base_head,omitempty"`
	// Current is the branch checked out in the main checkout, empty when it
	// is detached.
	Current string `json:"current"`
	// BaseCheckout is the checkout a merge into Base runs in: the first one,
	// main checkout first, that has Base checked out and still exists. Nil
	// when Base is checked out nowhere, so a merge writes the commit and
	// moves only the ref without touching a working tree.
	BaseCheckout *BranchCheckout `json:"base_checkout,omitempty"`
	// LocalBranches names every local branch, for a base picker.
	LocalBranches []string    `json:"local_branches"`
	Branches      []GitBranch `json:"branches"`
	Truncated     bool        `json:"truncated,omitempty"`
	Error         string      `json:"error,omitempty"`
}

// How a GitBranch is merged into its base.
const (
	// MergedByAncestry: every commit of the branch is on the base.
	MergedByAncestry = "ancestry"
	// MergedByPatch: some commits are not on the base, but their changes
	// are (a squash merge, a rebase merge or cherry-picks).
	MergedByPatch = "patch"
)

// GitBranch is one local branch, or a worktree on a detached HEAD (Name
// empty), compared with the repository's base branch.
type GitBranch struct {
	Name        string     `json:"name"`
	Head        string     `json:"head"`
	Subject     string     `json:"subject,omitempty"`
	CommittedAt *time.Time `json:"committed_at,omitempty"`
	// Merged reports that the base has the branch's work: every commit is on
	// it (Ahead is zero), or their changes are, as a squash merge, a rebase
	// merge or cherry-picks leave them. MergedBy says which. Uncommitted
	// changes in its checkout are reported by Checkout.Dirty and are never
	// "merged".
	Merged bool `json:"merged"`
	// MergedBy is MergedByAncestry or MergedByPatch, empty when not merged.
	MergedBy string `json:"merged_by,omitempty"`
	// Ahead counts commits on the branch that the base lacks; Behind the
	// reverse.
	Ahead    int    `json:"ahead"`
	Behind   int    `json:"behind"`
	Upstream string `json:"upstream,omitempty"`
	// PushState describes the branch against its locally known push ref.
	PushState string `json:"push_state,omitempty"`
	PushRef   string `json:"push_ref,omitempty"`
	// Checkout is where the branch is checked out, nil when nowhere.
	Checkout *BranchCheckout `json:"checkout,omitempty"`
	// PRURL is the latest pull or merge request a task opened for the branch.
	PRURL string       `json:"pr_url,omitempty"`
	Tasks []BranchTask `json:"tasks"`
}

// BranchCheckout is a git worktree that has a branch (or a detached HEAD)
// checked out.
type BranchCheckout struct {
	Path string `json:"path"`
	// Main marks the repository's main checkout, which is never removed.
	Main bool `json:"main,omitempty"`
	// Delta Agent marks a worktree under Delta Agent's worktree root.
	Platform bool `json:"platform,omitempty"`
	// Missing marks a registration whose directory is gone; cleanup only
	// drops the registration.
	Missing       bool `json:"missing,omitempty"`
	Dirty         bool `json:"dirty,omitempty"`
	Locked        bool `json:"locked,omitempty"`
	StatusUnknown bool `json:"status_unknown,omitempty"`
}

// BranchTask is a task that worked on a branch: in its own worktree
// (Isolated) or in the shared checkout while the branch was checked out.
type BranchTask struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Status   TaskStatus `json:"status"`
	RunID    string     `json:"run_id"`
	Isolated bool       `json:"isolated"`
	IssueID  string     `json:"issue_id,omitempty"`
}

// TaskBranch is GET /api/tasks/{id}/branch: the branch a task worked on, its
// repository and the base it is compared with and merged into.
type TaskBranch struct {
	Repo string `json:"repo"`
	Base string `json:"base"`
	// Isolated is true for a worktree task, false for a task that ran in the
	// shared checkout while Branch.Name was checked out.
	Isolated bool      `json:"isolated"`
	Branch   GitBranch `json:"branch"`
	// BaseCheckout is the checkout a merge into Base runs in: the first one,
	// main checkout first, that has Base checked out. Nil when Base is
	// checked out nowhere, so a merge writes the commit and moves only the
	// ref without touching a working tree.
	BaseCheckout *BranchCheckout `json:"base_checkout,omitempty"`
}

// GitFileStatus is the git state the file pane shows for one path.
type GitFileStatus string

const (
	GitModified   GitFileStatus = "modified"
	GitAdded      GitFileStatus = "added"
	GitDeleted    GitFileStatus = "deleted"
	GitRenamed    GitFileStatus = "renamed"
	GitUntracked  GitFileStatus = "untracked"
	GitIgnored    GitFileStatus = "ignored"
	GitConflicted GitFileStatus = "conflicted"
)

// GitPathStatus is one changed, untracked or ignored path, slash-separated and
// relative to the project folder. An untracked or ignored folder is reported
// once, as itself, and covers everything below it.
type GitPathStatus struct {
	Path   string        `json:"path"`
	Status GitFileStatus `json:"status"`
}

// GitStatus is the git state of a project's working directory. Git is false
// when the folder is not inside a git work tree (or git is not installed);
// Entries is then empty. Clean tracked files are not listed.
type GitStatus struct {
	Git bool `json:"git"`
	// Branch is the branch checked out in the work tree, empty when HEAD is
	// detached (Detached) or outside git.
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	// Head is the commit HEAD points at, empty before the first commit.
	Head string `json:"head,omitempty"`
	// Upstream is the branch the checked-out branch tracks (origin/main),
	// empty when it has none Delta Agent can use. Ahead and Behind count the
	// commits between them as of the last fetch.
	Upstream string `json:"upstream,omitempty"`
	Ahead    int    `json:"ahead,omitempty"`
	Behind   int    `json:"behind,omitempty"`
	// UpstreamInferred reports that the branch has no tracking
	// configuration and Upstream is its remote's branch of the same name,
	// which pull and fetch use in its place.
	UpstreamInferred bool `json:"upstream_inferred,omitempty"`
	UpstreamKnown    bool `json:"upstream_known,omitempty"`
	// Remote is the remote a fetch updates: the upstream's, or for a branch
	// without an upstream the remote it would come from (its configured
	// remote, else origin, else the only remote). Absent for a local
	// upstream, or when there is no remote or several and none is origin.
	Remote string `json:"remote,omitempty"`
	// FetchedAt is when the repository last fetched (FETCH_HEAD's time),
	// so a reader can tell how stale Ahead and Behind may be. Absent when
	// there is neither an upstream nor a remote, or the repository never
	// fetched.
	FetchedAt *time.Time      `json:"fetched_at,omitempty"`
	Entries   []GitPathStatus `json:"entries"`
	Truncated bool            `json:"truncated,omitempty"`
}

// ProjectCheckout is GET /api/projects/{id}/checkout: the git work tree that
// holds a project's folder, the branch it has checked out, the local branches
// it can switch to, and the tasks that keep it from switching. Git is false
// when the folder is not inside a git work tree; the rest is then empty.
type ProjectCheckout struct {
	Git bool `json:"git"`
	// RunnerID names the remote runner the work tree is on, empty for this
	// server; Runner is its name.
	RunnerID string `json:"runner_id,omitempty"`
	Runner   string `json:"runner,omitempty"`
	// Path is the work tree's top-level folder: the project folder itself or
	// a repository above it.
	Path string `json:"path,omitempty"`
	// Branch is the checked-out branch, empty when HEAD is detached.
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Head     string `json:"head,omitempty"`
	// Dirty reports uncommitted changes to tracked files. They come along on
	// a switch unless git would have to overwrite them, when it refuses.
	Dirty bool `json:"dirty,omitempty"`
	// Branches lists the repository's local branches, the most recent commit
	// first, the checked-out one included.
	Branches  []CheckoutBranch `json:"branches"`
	Truncated bool             `json:"truncated,omitempty"`
	// Busy lists the active tasks working in this work tree (starting,
	// running, needs input or waiting on background work). While any is
	// listed the work tree does not switch branches.
	Busy []BranchTask `json:"busy"`
}

// ProjectPull is POST /api/projects/{id}/pull: the work tree after its
// checked-out branch was fast-forwarded to its upstream.
type ProjectPull struct {
	Branch   string `json:"branch"`
	Upstream string `json:"upstream"`
	// From and To are the commits HEAD pointed at before and after; equal
	// when the branch was already up to date.
	From string `json:"from"`
	To   string `json:"to"`
	// Commits is how many commits the pull brought in.
	Commits  int             `json:"commits"`
	Checkout ProjectCheckout `json:"checkout"`
}

// CheckoutBranch is one local branch a work tree can switch to.
type CheckoutBranch struct {
	Name        string     `json:"name"`
	Head        string     `json:"head"`
	Subject     string     `json:"subject,omitempty"`
	CommittedAt *time.Time `json:"committed_at,omitempty"`
	// CheckedOutAt is another worktree that has this branch checked out. Git
	// keeps a branch in one worktree at a time, so it cannot be switched to.
	CheckedOutAt string `json:"checked_out_at,omitempty"`
}

// ClaudeAccount is one Claude Code account installed on this machine. Each
// account is a CLAUDE_CONFIG_DIR with its own credentials, settings and
// transcripts. The default account is synthetic and always present; it points
// at ~/.claude, and its runs start without CLAUDE_CONFIG_DIR so Claude Code
// keeps reading ~/.claude.json.
type ClaudeAccount struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// ConfigDir is the account's CLAUDE_CONFIG_DIR. Empty selects an added
	// account that uses the default ~/.claude only through a sign-in Delta
	// Agent holds. Several accounts may share one directory.
	ConfigDir string `json:"config_dir"`
	// Default marks the implicit ~/.claude account. It cannot be deleted.
	Default bool `json:"default,omitempty"`
	// SignedIn reports whether the account has a held sign-in, a host
	// credential file, or a matching macOS Keychain item. A false value is a
	// warning, not an error; a config-less account is never signed in from
	// ~/.claude's files.
	SignedIn  bool      `json:"signed_in"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// AgentDescriptor describes an installed agent kind and its capabilities.
type AgentDescriptor struct {
	Kind         string   `json:"kind"`
	Label        string   `json:"label"`
	Installed    bool     `json:"installed"`
	Transcripts  string   `json:"transcripts"`  // "native" | "terminal"
	Capabilities []string `json:"capabilities"` // e.g. "resume", "structured_tools"
	// Custom marks a kind declared through [[agents.custom]] rather than a
	// built-in descriptor.
	Custom bool `json:"custom,omitempty"`
}

// AgentPlatform is one built-in agent platform as the settings page offers it:
// whether its executable is on PATH and whether it is configured, that is
// listed in [agents] allowed or added from the settings page. Only configured
// platforms run tasks and report plan usage.
type AgentPlatform struct {
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Installed  bool   `json:"installed"`
	Configured bool   `json:"configured"`
	// Container means the CLI comes from the default image, not PATH.
	Container bool `json:"container,omitempty"`
	// Version is empty before the first read and for a CLI that did not answer.
	Version string `json:"version,omitempty"`
	// Compat is where Version falls in Tested: AgentCompatOK, AgentCompatOld,
	// AgentCompatNew or AgentCompatUnknown. Empty without a version.
	Compat string `json:"compat,omitempty"`
	// Tested is the range of versions Delta Agent was tested with.
	Tested *AgentVersionRange `json:"tested,omitempty"`
}

// AgentVersionRange is the span of an agent CLI's versions Delta Agent was
// tested with: Min is the oldest supported release, Verified the newest
// major.minor ("2.1").
type AgentVersionRange struct {
	Min      string `json:"min"`
	Verified string `json:"verified"`
}

// DashboardRun is the compact run view used on the dashboard.
type DashboardRun struct {
	TaskID         string     `json:"task_id"`
	RunID          string     `json:"run_id"`
	Title          string     `json:"title"`
	RepoPath       string     `json:"repo_path"`
	AgentKind      string     `json:"agent_kind"`
	Status         TaskStatus `json:"status"`
	StartedAt      time.Time  `json:"started_at"`
	LastActivityAt time.Time  `json:"last_activity_at"`
	LastMessage    string     `json:"last_message,omitempty"`
	// LastMessageKind is the normalized kind of that message ("text",
	// "terminal", "tool_result", …). A terminal capture needs cleaning before
	// it is shown as the agent's report.
	LastMessageKind string `json:"last_message_kind,omitempty"`
	// LastMessageMsg is that message's ContentMsg when it is a status line
	// Delta Agent wrote: the whole line as the panel words it, where
	// LastMessage is clipped.
	LastMessageMsg *i18n.Msg `json:"last_message_msg,omitempty"`
	// Prompt is the task brief, sent only alongside a terminal capture so the
	// client can drop the echoed input the pane repeats.
	Prompt        string `json:"prompt,omitempty"`
	PendingPrompt string `json:"pending_prompt,omitempty"`
	// Dialog is PendingPrompt parsed into the options the agent offers; nil
	// when the dialog has no recognisable options.
	Dialog *Dialog `json:"dialog,omitempty"`
	// CostUSD is the task's reported cost over all its runs (0 when absent).
	CostUSD float64 `json:"cost_usd"`
	// DurationSeconds is StartedAt to EndedAt, else LastActivityAt, else now.
	DurationSeconds int64 `json:"duration_seconds"`
	// CurrentTool is the tool name of the most recent tool_use message.
	CurrentTool string `json:"current_tool,omitempty"`
	// Warning mirrors TaskView.Warning so dashboard cards can flag a degraded
	// agent connection.
	Warning     string      `json:"warning,omitempty"`
	WarningMsgs []*i18n.Msg `json:"warning_msgs,omitempty"`
	// Background mirrors TaskView.Background for the live run.
	Background []BackgroundJob `json:"background,omitempty"`
	// PendingSecretRequests mirrors TaskView.PendingSecretRequests: consent
	// requests from the agent still waiting for the human.
	PendingSecretRequests int `json:"pending_secret_requests,omitempty"`
	// PendingSandboxQuestions mirrors TaskView.PendingSandboxQuestions. A task
	// with one is under what needs a person, whatever its status.
	PendingSandboxQuestions int `json:"pending_sandbox_questions,omitempty"`
	// SandboxQuestions are those questions, oldest first.
	SandboxQuestions []SandboxQuestion `json:"sandbox_questions,omitempty"`
	// ParentID, SubtaskKey and ParentTitle mark a subtask: the task whose
	// agent delegated it, so the board can draw it under that task. All are
	// empty on a task nobody delegated (a follow-up is not a subtask).
	ParentID    string `json:"parent_id,omitempty"`
	SubtaskKey  string `json:"subtask_key,omitempty"`
	ParentTitle string `json:"parent_title,omitempty"`
	// Subtasks lists the tasks this task's agent delegated, in creation
	// order, without their profiles. Empty when it delegated none.
	Subtasks []SubtaskSummary `json:"subtasks,omitempty"`
	// Question marks a task that only answers a question about the code.
	Question bool `json:"question,omitempty"`
	// PermissionMode is the mode the run launched with, or the task's when
	// the run predates permission modes, so the board can mark the runs that
	// work unconfined (Full auto).
	PermissionMode PermissionMode `json:"permission_mode,omitempty"`
	// SandboxState is where the run works, as TaskView.SandboxState.
	SandboxState string `json:"sandbox_state,omitempty"`
}

// Dashboard is the single overview payload.
type Dashboard struct {
	Counts map[string]int `json:"counts"`
	// SandboxQuestions counts the tasks under NeedsInput that are at work, so
	// not in Counts as waiting, and have a question of their sandbox.
	SandboxQuestions int            `json:"sandbox_questions,omitempty"`
	NeedsInput       []DashboardRun `json:"needs_input"`
	Active           []DashboardRun `json:"active"`
	RecentlyDone     []DashboardRun `json:"recently_done"`
	Queued           []TaskSummary  `json:"queued"`
	RepoWarnings     []RepoWarning  `json:"repo_warnings"`
	Herdr            HerdrHealth    `json:"herdr"`
	GeneratedAt      time.Time      `json:"generated_at"`
	// ProposedLearnings counts agent-proposed memories and skills waiting for a
	// human decision in the selected project. The rail uses it as an inbox
	// badge; it is not part of the task lifecycle.
	ProposedLearnings int `json:"proposed_learnings"`
	// BakeOffs are the project's undecided bake-offs, ready ones first, then
	// newest first. The rail shows them on every page.
	BakeOffs []OpenBakeOff `json:"bake_offs"`
	// ExternalDBWrites is set once something outside the server committed to
	// the database since it started; the dashboard shows it as a warning.
	ExternalDBWrites *ExternalDBWrites `json:"external_db_writes,omitempty"`
	// Health sums up the server's last run of the system checks (Settings ›
	// Health). Absent until one has run.
	Health *HealthSummary `json:"health,omitempty"`
	// Updates is the release-check status: whether a newer version is
	// available. The rail shows a quiet badge from it; absent in an older
	// server that has no update check.
	Updates *UpdateStatus `json:"updates,omitempty"`
}

// ReleaseState is the stored state behind the release check and What's new:
// the version that last ran, the last version whose notes were acknowledged and
// the cached result of the last manifest fetch.
type ReleaseState struct {
	LastRunVersion  string
	LastSeenVersion string
	LatestVersion   string
	ReleasedAt      time.Time
	ReleaseURL      string
	InstallURL      string
	CheckedAt       time.Time
	LastError       string
}

// UpdateStatus is what the server knows about newer releases. Available is
// derived from the cached latest version, so it stays truthful when the check
// is off or offline mode blocks a new request.
type UpdateStatus struct {
	CurrentVersion     string     `json:"current_version"`
	CheckEnabled       bool       `json:"check_enabled"`
	Offline            bool       `json:"offline"`
	ManifestConfigured bool       `json:"manifest_configured"`
	Available          bool       `json:"available"`
	LatestVersion      string     `json:"latest_version,omitempty"`
	ReleasedAt         *time.Time `json:"released_at,omitempty"`
	ReleaseURL         string     `json:"release_url,omitempty"`
	InstallURL         string     `json:"install_url,omitempty"`
	CheckedAt          *time.Time `json:"checked_at,omitempty"`
	LastError          string     `json:"last_error,omitempty"`
}

// WhatsNew is the embedded release notes for the running version, and whether
// the person has already acknowledged them.
type WhatsNew struct {
	Version string `json:"version"`
	Notes   string `json:"notes"`
	Unseen  bool   `json:"unseen"`
}

// HealthSummary counts the problems the last run of the system checks found.
type HealthSummary struct {
	// Status is the worst finding: "ok", "info", "warn" or "fail".
	Status    string    `json:"status"`
	Fail      int       `json:"fail"`
	Warn      int       `json:"warn"`
	CheckedAt time.Time `json:"checked_at"`
}

// ExternalDBWrites counts the changes to the database the server noticed but
// did not make: an agent or a tool writing delta-agent.db directly, bypassing
// the API's checks. Count is the number of polls that saw a change, not the
// number of rows. Delta Agent's own CLI (doctor --fix-usage, mask-messages) is
// counted too: it is another process.
type ExternalDBWrites struct {
	Count int       `json:"count"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// RepoWarning flags several live tasks sharing one checkout.
type RepoWarning struct {
	RepoPath string   `json:"repo_path"`
	TaskIDs  []string `json:"task_ids"`
}

// Why herdr cannot be used (HerdrHealth.Problem).
const (
	// RuntimeMissing: herdr is not installed and its session does not run.
	RuntimeMissing = "missing"
	// RuntimeProtocol: the herdr that answers speaks a protocol this build
	// does not accept.
	RuntimeProtocol = "protocol"
)

// HerdrHealth is surfaced in the UI banner and in /api/health.
type HerdrHealth struct {
	OK       bool   `json:"ok"`
	Version  string `json:"version,omitempty"`
	Protocol int    `json:"protocol,omitempty"`
	Session  string `json:"session"`
	// Backend is "herdr" or "direct" (the built-in terminal host). Session
	// is "platform/host" under direct.
	Backend string `json:"backend"`
	Error   string `json:"error,omitempty"`
	// Hint says in plain words what Error means and what to do; the UI shows
	// Error itself behind a Details toggle.
	Hint    string    `json:"hint,omitempty"`
	HintMsg *i18n.Msg `json:"hint_msg,omitempty"`
	// Problem is set when herdr cannot be used and the reason is known:
	// RuntimeMissing or RuntimeProtocol. Version and Protocol are then the
	// ones that do not fit.
	Problem string `json:"problem,omitempty"`
	// InstallURL is where to get a herdr that works. Set with Problem.
	InstallURL string `json:"install_url,omitempty"`
	// SwitchTo is the backend that works here instead ("direct"). Set with
	// Problem where the built-in terminal host runs.
	SwitchTo string `json:"switch_to,omitempty"`
	// Host compares the built-in terminal host's build with the server's.
	// Set under the direct backend while the host answers.
	Host *HostBuild `json:"host,omitempty"`
}

// HostBuild says whether the built-in terminal host runs the server's code.
// A running host keeps the binary it started from, and stopping it ends
// every agent in it, so a fix to the host can stay inactive until it runs
// empty.
type HostBuild struct {
	// Status is "current" (the server's build), "older" (a build from before
	// the server's) or "other" (a different build not known to be older).
	Status string `json:"status"`
	// Build is the host binary's identity, a SHA-256 prefix of its
	// executable. Empty for a host from before builds were reported.
	Build string `json:"build,omitempty"`
	// Started is when the host started. Absent for a host from before builds
	// were reported.
	Started *time.Time `json:"started,omitempty"`
	// ServerVersion and ServerBuild identify the server's own binary.
	ServerVersion string `json:"server_version"`
	ServerBuild   string `json:"server_build,omitempty"`
}

// Project is a named working directory. Everything the operator works on
// belongs to one: tasks, agent profiles, skills, memories, schedules and
// templates. Selecting a project is what sets the working directory for the
// dashboard and for every task briefed from it.
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Description string `json:"description"`
	Archived    bool   `json:"archived"`
	// CleanupClaudeScratchpads removes ended Claude sessions' scratchpads when
	// the task is marked done or pruned by retention. False opts the project out.
	CleanupClaudeScratchpads bool `json:"cleanup_claude_scratchpads"`
	// PermissionMode is the default permission mode for tasks people start in
	// the project; UnattendedPermissionMode the default for new schedules and
	// triggers, whose tasks nobody may be watching.
	PermissionMode           PermissionMode `json:"permission_mode"`
	UnattendedPermissionMode PermissionMode `json:"unattended_permission_mode"`
	// ContainerImageSource is the image the project's task containers run
	// in when [container] is on: auto (the repository's devcontainer when it
	// has one, else the instance's image), default (the instance's image)
	// or image (ContainerImage). The agent CLIs are added to a devcontainer
	// or named image. ContainerImage is kept while another source is chosen.
	ContainerImageSource string `json:"container_image_source"`
	ContainerImage       string `json:"container_image"`
	// RunnerID names the remote runner the project's new tasks run on;
	// empty is this machine. RunnerPath is the checkout's path on that
	// runner, empty meaning Path.
	RunnerID   string `json:"runner_id,omitempty"`
	RunnerPath string `json:"runner_path,omitempty"`
	// RunnerPool runs the project's new tasks on any connected runner that
	// carries every label in RunnerLabels (any runner when there is none)
	// and has a free slot; RunnerID is then empty. RunnerPath, which may
	// start with "~" for each runner's own home, is the checkout's folder on
	// every runner of the pool.
	RunnerPool   bool     `json:"runner_pool,omitempty"`
	RunnerLabels []string `json:"runner_labels,omitempty"`
	// RunnerOnly reports a project that runs on runners and whose folder
	// does not exist on this server: it lives on the runners only, and
	// what reads the folder here (the files pane, branches) cannot.
	// Filled in API responses; never stored.
	RunnerOnly bool `json:"runner_only,omitempty"`
	// Modules are the project's own module switches: a key set to true turns
	// that module on in this project, false turns it off, and a module it
	// leaves out follows the global [modules] set. Never nil when
	// read from the store.
	Modules map[string]bool `json:"modules"`
	// EnabledModules is the effective set, the global modules with Modules
	// applied, in catalogue order. API responses fill it; it is never
	// stored.
	EnabledModules []string `json:"enabled_modules,omitempty"`
	// ProtectedBranches are the branches no agent merges into: names in which
	// * stands for any text (see BranchProtected). Never nil when read from the store.
	ProtectedBranches []string `json:"protected_branches"`
	// CloseMergedTasks has Delta Agent mark a task done once a person merged
	// its pull or merge request on the Git host and nothing is left open.
	// Only a person switches it on. CloseMergedSince leaves out what was
	// merged before it, nil for nothing.
	CloseMergedTasks bool       `json:"close_merged_tasks"`
	CloseMergedSince *time.Time `json:"close_merged_since,omitempty"`
	// Sandbox starts every new run of the project from a sandbox recipe
	// (SandboxRecipe); without it they run on the host. Whoever creates the
	// project chooses, and an admin changes it by a route of its own
	// (SandboxPlan): neither the project's other settings nor an agent do.
	Sandbox bool `json:"sandbox"`
	// SandboxSettings are the project's own hosts and limits in those
	// recipes, set by the same route.
	SandboxSettings SandboxSettings `json:"sandbox_settings"`
	// SandboxPersonal gives the project's sandboxed tasks a read-only copy of
	// the instructions and skills of the person Delta Agent runs as. Only an
	// admin switches it, by a route of its own.
	SandboxPersonal bool `json:"sandbox_personal"`
	// HostNote is what an admin wrote about the project running on the host,
	// nil for nothing. Only a move writes it (SandboxPlan).
	HostNote *HostNote `json:"host_note,omitempty"`
	// Git reports that the folder is a git checkout with a commit, so a new
	// task there runs in its own worktree by default. API responses fill it
	// from the folder each time (absent means no); it is never stored.
	Git bool `json:"git,omitempty"`
	// Sample reports a practice project Delta Agent wrote into its data
	// directory (POST /api/projects/sample), so the panel suggests its
	// briefs. Filled from the path in API responses; never stored.
	Sample    bool      `json:"sample,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Stats is populated on list/detail responses.
	Stats *ProjectStats `json:"stats,omitempty"`
}

// ProjectStats is the small aggregate the project switcher and cards show.
type ProjectStats struct {
	Tasks      int `json:"tasks"`
	Active     int `json:"active"`
	NeedsInput int `json:"needs_input"`
	Done       int `json:"done"`
	Skills     int `json:"skills"`
}

// Dialog is a question or permission dialog an agent shows in its
// terminal, parsed into the options the agent itself offers. It is derived
// from the pane each time the dialog is read and never stored.
type Dialog struct {
	// ID fingerprints the dialog (title, question, context, steps and option
	// labels, not the cursor or checkbox state). An answer quotes it so a click on a
	// dialog that has since changed is refused instead of answering the new
	// one.
	ID string `json:"id"`
	// RequestID names this one time that the agent asks it: the same dialog
	// asked again later has the same ID and another RequestID. Set where a live
	// task shows its dialog, and gone when Delta Agent restarts.
	RequestID string `json:"request_id,omitempty"`
	// Title is the dialog heading, for example "Bash command".
	Title string `json:"title,omitempty"`
	// Question is what the agent asks, for example "Do you want to proceed?".
	Question string `json:"question,omitempty"`
	// Context is the remaining dialog text: the command, file or reason the
	// question is about.
	Context string `json:"context,omitempty"`
	// Steps are the question tabs of a multi-question form, in order.
	Steps   []DialogStep   `json:"steps,omitempty"`
	Options []DialogOption `json:"options"`
	// Multi marks a multiple-choice question: options with Checked set are
	// toggled and the selection is submitted as one answer.
	Multi bool `json:"multi,omitempty"`
	// Cancelable is true when the dialog advertises Esc.
	Cancelable bool `json:"cancelable,omitempty"`
	// Cursor is the index of the option the agent highlights, -1 when it
	// cannot be seen.
	Cursor int `json:"cursor"`
	// Layout is how the options are navigated: "list" (up/down), "buttons"
	// (left/right) or "confirm" (a screen whose only action is Enter).
	Layout string `json:"layout"`
	// Request is what a permission dialog asks to do, set only when the
	// parser recognises the agent's approval (a command, an edit, a fetch or
	// an MCP tool call) in exactly the shape it draws it. Auto-answer rules
	// match it (DialogRule).
	Request *DialogRequest `json:"request,omitempty"`
	// AgentAsks is set when the parser placed a dialog of Codex, from the whole
	// panel it is drawn on, as a question of the agent itself. The fields above
	// cannot tell: Codex draws some approvals in the same form.
	AgentAsks bool `json:"-"`
	// NotesOpen is set while the notes field of a Codex question is open, with
	// Notes the text in it. Whoever opened it is typing there.
	NotesOpen bool   `json:"-"`
	Notes     string `json:"-"`
	// Subagent marks a request of a subagent of Antigravity CLI, which is
	// answered in a view of its own. OpenKey opens the options there and is
	// empty once they are on screen; Body is the request's text as drawn.
	Subagent bool     `json:"-"`
	OpenKey  string   `json:"-"`
	Body     []string `json:"-"`
}

// Dialog request kinds.
const (
	// DialogRequestCommand asks to run one shell command.
	DialogRequestCommand = "command"
	// DialogRequestEdit asks to create or change files.
	DialogRequestEdit = "edit"
	// DialogRequestFetch asks to fetch one web address.
	DialogRequestFetch = "fetch"
	// DialogRequestTool asks to call a tool of an MCP server.
	DialogRequestTool = "tool"
)

// DialogRequest is the action a permission dialog asks a person to allow.
type DialogRequest struct {
	// Kind is DialogRequestCommand, DialogRequestEdit, DialogRequestFetch
	// or DialogRequestTool.
	Kind string `json:"kind"`
	// Command is the shell command as the dialog shows it on one line. For
	// a command the dialog draws on several lines (Lines) it is the command
	// the agent's own transcript confirms the dialog shows, and empty until
	// it does: only a confirmed command can be allowed by a rule.
	Command string `json:"command,omitempty"`
	// Lines is a command as the dialog draws it over several lines, wrapped
	// or with newlines of its own, each line trimmed. The screen cannot tell
	// a wrap from a newline, so the lines alone never name the command.
	Lines []string `json:"lines,omitempty"`
	// Paths are the files an edit touches, as the dialog names them:
	// relative to the agent's working directory or absolute.
	Paths []string `json:"paths,omitempty"`
	// URL is the address a fetch reads, an http or https URL with a host.
	URL string `json:"url,omitempty"`
	// Server is the MCP server whose tool a tool request calls, and Tool
	// that tool's name when the dialog names it exactly (Codex) or the
	// agent's own log does (Claude Code, OpenCode).
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`
	// Title is the tool as Claude Code's approval shows it: a title made
	// from its name ("Read Note Tool:"), never the name. Tool is empty until
	// the run's record of the call names it; a rule for the whole
	// server needs no name.
	Title string `json:"title,omitempty"`
	// Name is a tool request's tool as a dialog names it when that joins
	// the server and the tool so they cannot be told apart: OpenCode's
	// "<server>_<tool>", where either may hold a "_". Server and Tool are
	// then empty until the agent's own log names the call apart,
	// or the MCP servers the run has configured split a direct call's name:
	// only such a request can be allowed by a rule.
	Name string `json:"name,omitempty"`
	// Allow is the index of the option that allows the request once,
	// without the agent remembering the choice.
	Allow int `json:"allow"`
	// Masked is set on the copy the API serves when masking a secret
	// changed the command or a path: a rule written from what is shown
	// would not match what the agent asked.
	Masked bool `json:"masked,omitempty"`
}

// Auto-answer rule kinds and matches.
const (
	// DialogRuleCommand rules allow a shell command.
	DialogRuleCommand = "command"
	// DialogRuleEdit rules allow edits to files.
	DialogRuleEdit = "edit"
	// DialogRuleFetch rules allow fetching from a web host.
	DialogRuleFetch = "fetch"
	// DialogRuleTool rules allow the tools of an MCP server.
	DialogRuleTool = "tool"

	// DialogMatchExact allows exactly the pattern's command.
	DialogMatchExact = "exact"
	// DialogMatchPrefix allows the pattern's command followed by arguments
	// that hold no shell operators.
	DialogMatchPrefix = "prefix"
	// DialogMatchPath allows edits to files whose path, relative to the
	// task's working directory, matches the pattern's glob.
	DialogMatchPath = "path"
	// DialogMatchDomain allows fetches from the pattern's host, or from any
	// host under it when the pattern starts with "*.".
	DialogMatchDomain = "domain"
	// DialogMatchServer allows the tools of the pattern's MCP server: every
	// tool for "server", or the tools matching a glob for "server/tool".
	DialogMatchServer = "server"
)

// DialogRule answers a recognised permission dialog of one project's tasks
// without a person: when every part of its request matches, Delta Agent picks
// the dialog's allow-once option and records the answer as the rule's. Only
// a person decides about creating, changing or deleting one.
type DialogRule struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	// Kind is DialogRuleCommand, DialogRuleEdit, DialogRuleFetch or
	// DialogRuleTool.
	Kind string `json:"kind"`
	// Match is DialogMatchExact or DialogMatchPrefix for a command rule,
	// DialogMatchPath for an edit rule, DialogMatchDomain for a fetch rule
	// and DialogMatchServer for a tool rule.
	Match   string `json:"match"`
	Pattern string `json:"pattern"`
	// Note says why the rule exists.
	Note    string `json:"note,omitempty"`
	Enabled bool   `json:"enabled"`
	// Uses counts the dialogs the rule answered; LastUsedAt is the latest.
	Uses       int        `json:"uses"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// DialogOption is one choice in a Dialog.
type DialogOption struct {
	// Index is the option's position in navigation order, 0-based.
	Index int `json:"index"`
	// Number is the number the agent prints next to it, 0 when unnumbered.
	Number int    `json:"number,omitempty"`
	Label  string `json:"label"`
	// Detail is the option's description or the rest of a wrapped label.
	Detail string `json:"detail,omitempty"`
	// Hotkey is the shortcut the agent advertises for it, such as "y" or "esc".
	Hotkey string `json:"hotkey,omitempty"`
	// Checked is the checkbox state in a multiple-choice question; nil for an
	// option that is chosen rather than toggled.
	Checked *bool `json:"checked,omitempty"`
	// Input marks an option that takes free text ("Type something").
	Input bool `json:"input,omitempty"`
	// Note marks an option that can be chosen with free text or without
	// (Codex's "None of the above").
	Note bool `json:"note,omitempty"`
	// Submit marks the row that submits a multiple-choice selection.
	Submit bool `json:"submit,omitempty"`
}

// DialogStep is one question tab of a multi-question form.
type DialogStep struct {
	Label string `json:"label"`
	Done  bool   `json:"done,omitempty"`
}

// BakeOff sends one brief to two or three contenders (different agent kinds,
// models, efforts or Claude accounts), each an ordinary task in its own git
// worktree, so a human can compare them and keep one or close without a winner.
// Nothing picks a winner: KeptTaskID stays empty until a human keeps a contender,
// and Decision stays nil until the bake-off is kept or closed.
type BakeOff struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title"`
	// Prompt is the brief every contender received.
	Prompt   string `json:"prompt"`
	RepoPath string `json:"repo_path"`
	IssueID  string `json:"issue_id,omitempty"`
	// TaskIDs are the contenders in creation order. A deleted contender
	// keeps its place so the comparison keeps its columns.
	TaskIDs []string `json:"task_ids"`
	// KeptTaskID, KeptAt and Decision record the human's choice. KeptTaskID
	// and KeptAt stay empty when Decision closes the bake-off without a winner.
	KeptTaskID string           `json:"kept_task_id,omitempty"`
	KeptAt     *time.Time       `json:"kept_at,omitempty"`
	Decision   *BakeOffDecision `json:"decision,omitempty"`
	// ReadyAt is when every contender had first settled and the one "ready
	// to compare" notification went out. It stays once written,
	// even when a contender works again: BakeOffProgress.State says whether
	// the bake-off is ready now.
	ReadyAt   *time.Time `json:"ready_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// BakeOffState is where a bake-off stands, read from its decision and its
// contenders' statuses.
type BakeOffState string

const (
	// BakeOffRunning has a contender that still works, waits in the queue
	// or waits for input.
	BakeOffRunning BakeOffState = "running"
	// BakeOffReady has no contender left in an active state: a human can
	// compare them and keep one, or close it.
	BakeOffReady BakeOffState = "ready"
	// BakeOffKept and BakeOffClosed are the human's decision.
	BakeOffKept   BakeOffState = "kept"
	BakeOffClosed BakeOffState = "closed"
)

// BakeOffProgress is how far a bake-off is, outside its comparison: the
// list, the dashboard and Waiting on me show it.
type BakeOffProgress struct {
	State BakeOffState `json:"state"`
	// Settled counts the contenders that left the active states, deleted
	// ones included.
	Settled    int                      `json:"settled"`
	Contenders []BakeOffContenderStatus `json:"contenders"`
}

// BakeOffContenderStatus is one contender as a lamp and a name.
type BakeOffContenderStatus struct {
	TaskID string `json:"task_id"`
	// Label names the configuration: kind, model, effort, account.
	Label     string    `json:"label"`
	LabelMsg  *i18n.Msg `json:"label_msg,omitempty"`
	AgentKind string    `json:"agent_kind,omitempty"`
	// Status is empty once the contender's task was deleted.
	Status  TaskStatus `json:"status,omitempty"`
	Deleted bool       `json:"deleted,omitempty"`
}

// BakeOffListItem is one row of GET /api/bake-offs.
type BakeOffListItem struct {
	BakeOff
	BakeOffProgress
}

// OpenBakeOff is an undecided bake-off on the dashboard and in Waiting on
// me: the list row without the brief.
type OpenBakeOff struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"project_id,omitempty"`
	Title     string     `json:"title"`
	RepoPath  string     `json:"repo_path"`
	ReadyAt   *time.Time `json:"ready_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	// LastActivityAt is the latest change of a contender.
	LastActivityAt time.Time `json:"last_activity_at"`
	BakeOffProgress
}

// BakeOffDecision is what keeping or closing a bake-off did.
type BakeOffDecision struct {
	// TaskID is the kept contender; empty when Closed is true.
	TaskID string `json:"task_id,omitempty"`
	// Closed reports that the human ended the bake-off without keeping a
	// contender. Every remaining contender is in Discarded.
	Closed bool `json:"closed,omitempty"`
	// DecidedAt is when the keep or close was recorded.
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	// Merged reports that the kept contender's branch was merged into the
	// base checkout through the task merge path. False keeps the worktree
	// and branch for a later merge or pull request.
	Merged     bool   `json:"merged"`
	Branch     string `json:"branch,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	// Discarded lists the contenders that were not kept: the rivals of a
	// keep, or every remaining contender of a close.
	Discarded []BakeOffDiscard `json:"discarded"`
}

// BakeOffDiscard is one contender that was not kept.
type BakeOffDiscard struct {
	TaskID string `json:"task_id"`
	// PriorStatus is the contender's status before the decision stopped it.
	PriorStatus TaskStatus `json:"prior_status"`
	Stopped     bool       `json:"stopped"`
	// WorktreePath is the folder that was removed with its uncommitted
	// changes; Branch is the branch, which is kept.
	WorktreePath    string `json:"worktree_path,omitempty"`
	Branch          string `json:"branch,omitempty"`
	WorktreeRemoved bool   `json:"worktree_removed"`
	// Error is why a step failed; the decision stands and the task page can
	// finish the cleanup.
	Error string `json:"error,omitempty"`
}

// BakeOffView is GET /api/bake-offs/{id}: the bake-off with one comparison
// column per contender.
type BakeOffView struct {
	BakeOff
	Contenders []BakeOffContender `json:"contenders"`
}

// BakeOffContender is one comparison column.
type BakeOffContender struct {
	TaskID string `json:"task_id"`
	// Label names the configuration: kind, model, effort, account.
	Label    string    `json:"label"`
	LabelMsg *i18n.Msg `json:"label_msg,omitempty"`
	// Deleted reports that the contender's task no longer exists.
	Deleted bool      `json:"deleted,omitempty"`
	Task    *TaskView `json:"task,omitempty"`
	// Diff is the worktree change set without its patch (GET
	// /api/tasks/{id}/diff has the patch). DiffError says why there is none.
	Diff      *BakeOffDiffStats `json:"diff,omitempty"`
	DiffError string            `json:"diff_error,omitempty"`
	// DiffErrorMsg words DiffError when it is not a raw error.
	DiffErrorMsg *i18n.Msg        `json:"diff_error_msg,omitempty"`
	Usage        BakeOffUsage     `json:"usage"`
	Durations    BakeOffDurations `json:"durations"`
	// FinalReply is the agent's last text reply of its latest run, capped.
	FinalReply string `json:"final_reply,omitempty"`
}

// BakeOffDiffStats summarises a contender's diff.
type BakeOffDiffStats struct {
	Mode       string     `json:"mode"`
	Branch     string     `json:"branch"`
	BaseCommit string     `json:"base_commit,omitempty"`
	Files      []DiffFile `json:"files"`
	Additions  int        `json:"additions"`
	Deletions  int        `json:"deletions"`
}

// BakeOffUsage is a contender's usage over all its runs. A resumed run
// reports cumulative session totals, so it counts only what it added.
type BakeOffUsage struct {
	CostUSD    float64 `json:"cost_usd"`
	Input      int64   `json:"input_tokens"`
	Output     int64   `json:"output_tokens"`
	Reasoning  int64   `json:"reasoning_tokens"`
	CacheRead  int64   `json:"cache_read_tokens"`
	CacheWrite int64   `json:"cache_write_tokens"`
	Runs       int     `json:"runs"`
	// Reported is false while no run reported usage.
	Reported bool `json:"reported"`
	// Context is how the contender's runs used their agent's context: the
	// first measured run's start, the largest peak, and the calls,
	// compactions and cache rewrites of all of them (Compacted stays
	// empty). Nil while no run has context figures.
	Context *RunContext `json:"context,omitempty"`
}

// BakeOffDurations are a contender's times in seconds. QueuedSeconds runs
// from creation to the first run start (or now while queued); WallSeconds
// from the first run start to the end of the latest run (its end, its last
// activity once settled, or now while it works); ActiveSeconds is
// WallSeconds minus the time it waited on the human (needs input or review),
// inferred from the timeline as the insights page does.
type BakeOffDurations struct {
	QueuedSeconds  int64 `json:"queued_seconds"`
	WallSeconds    int64 `json:"wall_seconds"`
	ActiveSeconds  int64 `json:"active_seconds"`
	WaitingSeconds int64 `json:"waiting_seconds"`
}

// Runner is a remote machine that runs agents for this server: the same
// binary started as `delta-agent runner`, connected over its own tunnel.
// The token it connects with is shown once and never returned.
type Runner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// MaxConcurrent is the runner's own queue limit: the tasks holding a
	// slot on it at once. 0 uses [queue] max_concurrent.
	MaxConcurrent int `json:"max_concurrent"`
	// Labels are the words a runner pool asks for ("gpu", "macos"):
	// lowercase, sorted, never nil.
	Labels []string `json:"labels"`
	// OwnMachine: an admin marked it as a machine of the person whose Claude
	// account is stored here. Only such a runner gets a token from
	// `claude setup-token` that is still stored.
	OwnMachine bool `json:"own_machine"`
	// What the runner said about itself when it last connected.
	Hostname string   `json:"hostname,omitempty"`
	OS       string   `json:"os,omitempty"`
	Version  string   `json:"version,omitempty"`
	Backend  string   `json:"backend,omitempty"`
	Agents   []string `json:"agents"`
	// Connected is live state: the runner's tunnel is up now.
	Connected   bool       `json:"connected"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty"`
	// ServerURL, Home and DataDir are what a connected runner reported:
	// the address its agents reach Delta Agent at, its home and data folder.
	ServerURL string `json:"server_url,omitempty"`
	Home      string `json:"home,omitempty"`
	DataDir   string `json:"data_dir,omitempty"`
	// VersionMismatch is set while a connected runner runs another
	// version than the server.
	VersionMismatch bool `json:"version_mismatch,omitempty"`
	// Sandbox says whether a connected runner can start the sandbox of a
	// project; nil while it has not said.
	Sandbox *RunnerSandbox `json:"sandbox,omitempty"`
	// Active counts its tasks holding a queue slot now; Tasks the tasks
	// that have not ended.
	Active    int       `json:"active"`
	Tasks     int       `json:"tasks"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// What keeps a runner from starting a project's sandbox.
const (
	RunnerSandboxContainersOff = "containers_off" // [container] is off on the server
	RunnerSandboxOldRunner     = "old_runner"
	RunnerSandboxNoEngine      = "no_engine"
)

// RunnerSandbox is whether a runner can start the sandbox of a project. Engine
// is the container engine that does it; otherwise Problem says what is missing:
// containers_off, old_runner or no_engine.
type RunnerSandbox struct {
	Engine  string `json:"engine,omitempty"`
	Problem string `json:"problem,omitempty"`
	// Detail is what the runner said about its missing engine. Bubblewrap
	// says that bubblewrap works there, which a runner does not use yet.
	Detail     string `json:"detail,omitempty"`
	Bubblewrap bool   `json:"bubblewrap,omitempty"`
}

// RunnerToken is a runner with its connect token, returned once when the
// runner is created or its token replaced.
type RunnerToken struct {
	Runner Runner `json:"runner"`
	Token  string `json:"token"`
	// Command is the command line that starts the runner on its machine,
	// with the token in its environment.
	Command string `json:"command"`
}
