import type { MockResponse } from "./mock";
import { loadedMock, loadMock } from "./mockLoader";
import { hasMessage, serverText, t, uiLocale, type MessageKey, type ServerMessage } from "../i18n";

export type { ServerMessage } from "../i18n";

/* ── Contract types (docs/contracts/api.md) ─────────────────────────────── */

export type TaskStatus =
  | "queued"
  | "starting"
  | "running"
  | "needs_input"
  | "review"
  /** The turn settled but a background shell, monitor or subagent still runs. */
  | "waiting"
  | "done"
  | "failed"
  | "stopped";

export type RunStatus = "starting" | "running" | "needs_input" | "ended";
export type MessageRole = "user" | "assistant" | "tool" | "system";
export type MessageKind =
  | "text"
  | "thinking"
  | "tool_use"
  | "tool_result"
  | "diff"
  | "terminal"
  | "status"
  | "error";

export interface Task {
  id: string;
  /** Project the task belongs to. */
  project_id?: string;
  title: string;
  prompt: string;
  repo_path: string;
  agent_kind: string;
  /** Model passed to the agent CLI; empty/absent means the CLI's default. */
  agent_model?: string;
  /** Effort / reasoning level; empty/absent means the CLI's default. */
  agent_effort?: string;
  /** Additional Claude Code account id; absent means the default account. */
  agent_account?: string;
  /** Resolved CLAUDE_CONFIG_DIR the task uses. */
  agent_config_dir?: string;
  /**
   * The permission mode the task resolved at creation; tasks from before
   * permission modes report "cli" (the CLI's own settings).
   */
  permission_mode: PermissionMode;
  status: TaskStatus;
  /**
   * The remote runner the task runs on; absent is this server's machine.
   * repo_path is then the folder on the runner. A pooled task has none
   * until the queue places it, then keeps the one it was placed on.
   */
  runner_id?: string;
  /**
   * The task runs on any connected runner carrying every label in
   * runner_labels (any runner when there are none) that has a free slot;
   * the queue places it, and runner_id names the runner from then on.
   */
  runner_pool?: boolean;
  runner_labels?: string[];
  /** Set on a follow-up task, and on a subtask (the task that delegated it). */
  parent_id?: string;
  /** Set when another task's agent delegated this task as a subtask. */
  subtask_key?: string;
  /** The queue waits until this task is done. */
  depends_on?: string;
  /** Artifacts the brief references; exported to the working directory at start. */
  artifact_refs?: ArtifactRef[];
  /** Images attached to the brief; written to the working directory at start. */
  image_refs?: ImageRef[];
  /** Queued work the scheduler may admit. */
  auto_start?: boolean;
  /** Per-task worktree intent; requires [git] worktrees on the server. */
  worktree?: boolean;
  /**
   * Set when the task stopped because its agent account hit a usage limit, so
   * the user may switch it to another subscription and model.
   */
  usage_limited?: boolean;
  /**
   * Set while the queue holds this queued task because its account is out of
   * plan usage, a policy or budget does not allow it, or its machine is under
   * memory pressure. Released once the hold no longer applies.
   */
  queue_hold?: QueueHold;
  /**
   * Why Delta Agent chose this subscription, model and effort; absent when
   * somebody else did, or when the task was moved to another since.
   */
  choice?: TaskChoice;
  /**
   * The named agent the task was started with, from before named agents left
   * Work. No new task has one.
   */
  profile_id?: string;
  /** Template the task was created from; immutable, absent on older tasks. */
  template_id?: string;
  /** Rendered instructions, skills and memories. Sent before the brief. */
  context?: string;
  /**
   * The Platform core: Platform's replies guide, reply-block protocols and API
   * pointer, rendered with `context` when the task was created with the core
   * on. `context` then keeps only the task's own text. Claude, Codex and
   * OpenCode runs get the core in their system prompt or instructions; other
   * agents get it before the context. Absent: they are in `context`.
   */
  platform_core?: string;
  /** The task's compaction window; absent runs under [agents] autocompact_tokens. */
  autocompact_tokens?: number;
  /**
   * The explicit picks `context` was rendered from, so an edit of a queued
   * task can render it again. Absent on tasks created before it was recorded.
   */
  context_inputs?: TaskContextInputs;
  /** Reserved for the automation workstream. */
  schedule_id?: string;
  /** Inbound trigger that created the task (immutable). */
  trigger_id?: string;
  /** The issue this task advances: an attempt, a follow-up or a subtask. */
  issue_id?: string;
  /** The task's issue, when it has one that still exists. */
  issue?: IssueRef;
  /**
   * Set on a bake-off contender: the bake-off that sent this brief to two or
   * three agent configurations. GET /api/bake-offs/{id} compares them.
   */
  bake_off_id?: string;
  /** The task whose agent created this one; that agent may stop, retry or delete it. */
  created_by_task_id?: string;
  /** The signed-in user who briefed the task (user accounts only). */
  created_by_user_id?: string;
  /** Set on a task that continues an existing branch instead of branching its own. */
  start_branch?: string;
  /** The existing worktree such a task runs in, when the branch had one. */
  start_worktree?: string;
  created_at: string;
  updated_at: string;
  finished_at?: string;
  error?: string;
  warning?: string;
  /** Each advisory warning joins, as the catalogue words it; older servers omit it. */
  warning_msgs?: ServerMessage[];
  /**
   * 1-based global admission position for queued tasks (issue priority band,
   * then manual rank, then age); 0/absent otherwise.
   */
  queue_position?: number;
  /** Follow-up task ids; present on GET /api/tasks/{id}. */
  children?: string[];
  /**
   * Tasks this task's agent delegated, in creation order; present on
   * GET /api/tasks/{id} and, without each subtask's agent, on GET /api/tasks.
   */
  subtasks?: SubtaskSummary[];
  /** On a subtask in the task list and the dashboard's queue: the title of the task that delegated it. */
  parent_title?: string;
  /** On a subtask's detail: when a human last sent its outcome to the parent. */
  handed_back_at?: string;
  run?: Run;
  /** Usage over every run, broken down by subscription and model; detail and mutations only. */
  usage?: TaskUsage;
  stats?: { messages: number; last_activity_at?: string };
  /** The archived agent of profile_id; absent once its row is gone. */
  profile?: ProfileSummary;
  /** Definition-of-done source and its criteria snapshot. */
  rubric_id?: string;
  rubric?: string[];
  /** Human sign-off per criterion; present on the task detail response. */
  rubric_checks?: RubricCheck[];
  /**
   * Project check bound to each rubric criterion, aligned with `rubric`
   * ("" for an unbound criterion). Snapshotted with the criteria.
   */
  rubric_check_ids?: string[];
  /** Latest result per project check, in check order; task detail only. */
  checks?: CheckRun[];
  /** Enabled checks of the task's project; task detail only. */
  checks_defined?: number;
  /** The dialog the agent is blocked on; present while status is needs_input. */
  dialog?: AgentDialog;
  /**
   * Background work the live run left running (shells, monitors, async
   * subagents). Present while the agent process runs; drives `waiting`.
   */
  background?: BackgroundJob[];
  /** Consent requests for always-ask secrets that wait for the human. */
  pending_secret_requests?: number;
  /** This task's consent requests, newest first; task detail only. */
  secret_requests?: SecretRequest[];
  /** Questions of the live run's sandbox that wait for a person. */
  pending_sandbox_questions?: number;
  /** What the latest run's sandbox asked, newest first; task detail only. */
  sandbox_questions?: SandboxQuestion[];
  /**
   * Commits of the agent were kept apart from the task's branch, and nobody
   * settled them yet: getKeptCommits has them. Task detail only.
   */
  kept_commits?: boolean;
  /** Spend since a person last replied, against the task limit; task detail
   * only, and only when a task limit applies. */
  spend?: TaskSpend;
  /**
   * The agent of Agent mode that started the task, and the private thread it
   * did that in; task detail only, and only for the person whose thread it is.
   */
  started_by?: TaskStarter;
  /** Set on a task that only answers a question about the code. */
  question?: TaskQuestion;
  /**
   * That an agent of Agent mode finished the task by itself, or what kept it
   * from doing so in this review; task detail only.
   */
  agent_finish?: AgentFinish;
  /** The usage limit that keeps the task from going on; task detail only. */
  limit_stop?: LimitStop;
  /** The merge of its request on the Git host, and why the task is still open after it. */
  merge_follow?: MergeFollow;
  /** What the task changes about its project's sandbox. */
  sandbox?: TaskSandbox;
  /** Where its run works, or where the next one will. */
  sandbox_state?: SandboxState;
  /** The note of its project on the host; task detail only. */
  host_note?: HostNote;
}

/**
 * A plan's usage limit that stopped a task, from what Delta Agent or the agent
 * CLI recorded: never from what an agent wrote.
 */
export interface LimitStop {
  /** The subscription, and its name for people. */
  kind: string;
  account: string;
  label: string;
  /** The remote machine whose sign-in is used up. */
  runner?: string;
  /** Which limit, and when it resets, when known. */
  window?: string;
  resets_at?: string;
  /** It waits in the queue, which starts it after the reset. Others go on only when a person says so. */
  queued?: boolean;
  /** The limit has reset since: the task can go on where it is. */
  reset?: boolean;
  since: string;
}

/**
 * A question about the code that an agent of Agent mode asked. Its task only
 * reads, is never work to review, and is marked done by Delta Agent itself
 * when it answered and changed nothing.
 */
export interface TaskQuestion {
  /** The question as it was asked; prompt has it with the rules for answering. */
  text: string;
  /** The task of the earlier question it goes on from, when that one could not take it itself. */
  follows?: string;
  /** What it reads; absent until it starts. "folder" is one without git. */
  reads?: "worktree" | "checkout" | "folder";
  /** The commit it reads; absent outside git. */
  commit?: string;
  /** The project's checkout had uncommitted changes then. A task in its own worktree did not read those. */
  uncommitted?: boolean;
  /** A next question its agent did not get yet. */
  pending?: string;
  /** A person wrote in it: it is theirs to close. */
  taken_over?: boolean;
  /** Delta Agent marked it done. */
  answered?: boolean;
  /** Why Delta Agent did not, and left it in review. More reasons may be added. */
  held?: "person" | "mode" | "subtasks" | "no_answer" | "changed" | "no_git" | "not_compared" | (string & {});
  /** Its worktree is gone, some time after it ended: a next question starts a new task. */
  cleaned?: boolean;
}

/**
 * Compact task row returned by list endpoints: GET /api/tasks, GET /api/queue,
 * POST /api/queue/order, GET /api/profiles/{id}/work, Dashboard.queued and
 * search task hits. It carries no context, context_inputs or rubric, only the
 * opening of prompt (at most 240 characters, ending in "…" when cut), a
 * RunSummary instead of the full run, and no detail-only aggregates. The full
 * Task stays at GET /api/tasks/{id}.
 */
export interface TaskSummary
  extends Omit<
    Task,
    | "context"
    | "context_inputs"
    | "rubric"
    | "run"
    | "usage"
    | "stats"
    | "children"
    | "rubric_checks"
    | "rubric_check_ids"
    | "checks"
    | "checks_defined"
    | "dialog"
    | "secret_requests"
    | "sandbox_questions"
    | "spend"
    | "agent_finish"
  > {
  run?: RunSummary;
  /** Total task cost over every run. */
  usage?: TaskUsageSummary;
}

/** A task's spend against its task limit. */
export interface TaskSpend {
  /** Spent since a person last replied, started it again or handed work back. */
  since_reply_usd: number;
  /** The lower of the project's and the platform's task limit. */
  limit_usd: number | null;
  /** Held in needs_input at the limit until a person replies. */
  paused: boolean;
  /** Billed as a subscription: the task limit never counts its work. */
  subscription?: boolean;
}

/** Why the queue is not admitting a queued task. */
export interface QueueHold {
  reason:
    | "usage_exhausted"
    | "project_agent_restricted"
    | "project_budget_reached"
    | "platform_budget_reached"
    | "automation_budget_reached"
    /** The task's machine (this server or a runner) is above [queue] hold_above_memory_pressure. */
    | "memory_pressure";
  message?: string;
  /** The exhausted plan: Claude or Codex for ChatGPT, OpenCode for Go, Mistral and Google. */
  kind: string;
  /** "default" or a Claude account id, or an OpenCode provider ("mistral", "google"); absent otherwise. */
  account?: string;
  /**
   * The remote runner whose sign-in is out of plan usage, or that is under
   * memory pressure, for a task on (or placed on) a runner; absent for this
   * server's own.
   */
  runner?: string;
  /**
   * Every runner of the task's pool is out of plan usage or under memory
   * pressure; `runner` is then set only when the pool had a single candidate.
   */
  pool?: boolean;
  /**
   * The label of the usage window that is full ("Weekly · Opus"), the last to
   * reset when several are; absent when a pool's runners are out of different
   * ones, and for the other reasons.
   */
  window?: string;
  /** When the last exhausted window resets; absent when the provider gave none. */
  resets_at?: string;
  /** When the hold started. */
  since: string;
}

export type BackgroundJobKind = "shell" | "monitor" | "agent";

/** One background job an agent started, read from its native transcript. */
export interface BackgroundJob {
  /** The agent's own id (Claude task id, Codex session id, OpenCode shell id, Antigravity CLI task or subagent id). */
  id: string;
  kind: BackgroundJobKind;
  /** The shell command, when the transcript names it. */
  command?: string;
  description?: string;
  started_at: string;
}

export interface Usage {
  input?: number;
  output?: number;
  reasoning?: number;
  cache_read?: number;
  cache_write?: number;
  cost_usd?: number;
  model?: string;
  context_window?: number;
  /** Tolerated aliases; older servers may spell the counters out. */
  input_tokens?: number;
  output_tokens?: number;
}

/**
 * A task's usage over every run, including earlier runs on another
 * subscription or model. A resumed run contributes only the increase over the
 * attempt before it; a fresh run contributes its full report. Breakdown is in
 * first-use order.
 */
export interface TaskUsage {
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd: number;
  breakdown?: TaskUsagePart[];
}

/** One subscription-and-model part of a task's usage. */
export interface TaskUsagePart {
  /** Display label, e.g. "Claude Code (Work) · claude-sonnet-5". */
  label: string;
  agent_kind: string;
  /** "default" or a Claude account id for Claude; absent for other kinds. */
  agent_account?: string;
  /** Model reported by the runs in this part. */
  model?: string;
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd: number;
}

/** The part of a task's usage a list row shows: its total cost. */
export interface TaskUsageSummary {
  cost_usd: number;
}

/** One compaction of a run's context. */
export interface RunCompaction {
  at?: string;
  before_tokens: number;
  /** Absent when the agent's log does not say. */
  after_tokens?: number;
  /** "auto" or "manual" when reported by Claude or OpenCode. */
  trigger?: string;
}

/**
 * How a run used its agent's context: the main conversation's calls only,
 * a resumed run's own. A prompt is a call's whole input, cached or not.
 */
export interface RunContext {
  calls: number;
  /** The run's first call's prompt, and the part of it read from the cache. */
  start_tokens: number;
  start_cached_tokens: number;
  peak_tokens: number;
  compactions: number;
  /** The first 50 compactions; absent on a bake-off's sum. */
  compacted?: RunCompaction[];
  /** Calls whose cached context went more than half uncached again. */
  cache_rewrites: number;
  cache_rewrite_tokens: number;
}

/**
 * One rule of a sandbox recipe: what the permission mode asks for and what
 * holds for this run. They differ while the sandbox does not enforce it yet.
 */
export interface SandboxRule {
  want: string;
  now: string;
}

/** How much of the machine a run gets; absent is no limit. */
export interface SandboxLimits {
  cpus?: string;
  memory_max?: string;
  memory_high?: string;
  swap_max?: string;
}

/** What one run may reach. Names only, never a value. */
export interface SandboxRecipe {
  version: number;
  /** read_only, ask, sandbox or full; task_mode is the task's where it differs. */
  mode: PermissionMode;
  task_mode?: PermissionMode;
  mounts: { part: string; access: string; shared?: string }[];
  /** own_model are those of model that the server's configuration names. */
  hosts: { model: string[]; list: string[]; own_model?: string[]; other: SandboxRule };
  commits: SandboxRule;
  push: SandboxRule;
  api: SandboxRule;
  ask_secrets: SandboxRule;
  tools: SandboxRule;
  /** The search the agent runs at its provider, past the hosts; absent without one. */
  web_search?: SandboxRule;
  credentials: { kind: string; name?: string }[];
  limits: SandboxLimits;
  /** "direct" goes past the gateway: no host is then held back. */
  network?: string;
  /** Where the hosts and limits come from (SandboxLevel). */
  from?: { hosts?: Record<string, string>; cpus?: string; memory?: string };
}

/**
 * A project's own hosts and limits. hosts are added to the server's; an
 * absent or empty limit follows the server.
 */
export interface SandboxSettings {
  hosts: string[];
  cpus?: string;
  memory?: string;
  /** "direct" or absent. */
  network?: string;
}

/**
 * Where a project's new runs work, or where a task's do: in Delta Agent's
 * sandbox, or on the host, where the permission flags of each agent CLI hold.
 * Whoever creates a project chooses, and an admin can change it. Absent on
 * older servers.
 */
export type SandboxState = "sandbox" | "host";

/** What an admin wrote about a project that runs on the host. */
export interface HostNote {
  note: string;
  by_id?: string;
  by?: string;
  at: string;
}

/** One value a move changes or leaves. From and to are modes; "" follows the project. */
export interface SandboxChange {
  kind: string;
  id?: string;
  /** The row's name, a rule's pattern or a trusted folder. */
  name?: string;
  agent?: string;
  /** A paused schedule or trigger, or a rule that is switched off. */
  off?: boolean;
  from: string;
  to: string;
  /** An admin has to say what it becomes. */
  choose?: boolean;
  /** What changes, as a code; lib/sandboxMove.ts has the words. */
  effect: string;
  rule_kind?: string;
  rule_match?: string;
  host?: string;
  tools?: { connection_id: string; tool: string; fingerprint: string }[];
}

/** One move of a project, as it was made. */
export interface SandboxMove {
  id: string;
  project_id: string;
  /** "" for a project that was created there. The same as to when only the note changed. */
  from: SandboxState | "";
  to: SandboxState;
  /** The note it brought, for the host. */
  note?: string;
  /** The note until then. */
  before?: HostNote;
  changes: SandboxChange[];
  by_id?: string;
  by?: string;
  at: string;
  undoes?: string;
  undone_at?: string;
}

/** Everything a move would change; the move is refused once revision is no longer this one. */
export interface SandboxPreview {
  project_id: string;
  from: SandboxState;
  to: SandboxState;
  revision: string;
  changes: SandboxChange[];
  hosts: string[];
  /** The note it has on the host now, and the one it had there before. */
  note?: HostNote;
  restores?: HostNote;
  undoes?: SandboxMove;
  trust?: { agent: string; path: string; trusted: boolean }[];
  claude_warning?: AgentNotice;
  queued: number;
  live: number;
  /** Whether the sandbox can start, for a move into it. */
  engine?: HealthCheck;
  /** The engine stops the move. */
  blocked: boolean;
}

export interface SandboxMoveInput {
  to: SandboxState;
  revision: string;
  choices?: { kind: string; id: string; mode: string }[];
  /** For the host; left out, the note from before comes back. "" is none. */
  note?: string;
  accept_claude_warning?: boolean;
  trust?: string[];
}

/** A project's sandbox with what the server gives it. */
export interface SandboxView {
  enabled: boolean;
  settings: SandboxSettings;
  server: SandboxSettings;
  /** The highest limits anyone can set; absent is none. */
  maximum: { cpus?: string; memory?: string };
  /** What a new task gets when nobody changes anything. */
  effective: SandboxSettings;
}

/** What a request changes about one task's sandbox; absent keeps it. */
export interface SandboxInput {
  hosts?: string[];
  /** No more than these of all the hosts; empty is none. */
  only_hosts?: string[];
  /** Takes only_hosts off again; only a person can. */
  all_hosts?: boolean;
  cpus?: string;
  memory?: string;
}

/** What a task changes; only_hosts and the maxima hold it down. */
export interface TaskSandbox extends Omit<SandboxInput, "all_hosts"> {
  max_cpus?: string;
  max_memory?: string;
}

export interface Run {
  id: string;
  task_id: string;
  attempt: number;
  herdr_session: string;
  workspace_id?: string;
  pane_id?: string;
  agent_name?: string;
  agent_kind: string;
  /** "default" or a Claude account id for Claude; absent/empty for other kinds or older Claude runs. */
  agent_account?: string;
  /**
   * The model the attempt started with: an exact id, or the alias the task
   * names. Absent for the CLI's default and on older runs. What the agent
   * reports is usage.model.
   */
  agent_model?: string;
  /** The family agent_model was resolved from ("claude-opus,newest"). */
  agent_model_choice?: string;
  agent_session_id?: string;
  /**
   * How the server drives the agent: "app-server" (Codex), "stream-json"
   * (Claude Code) or "acp" (a custom agent) for structured messages, which have no terminal app; absent
   * for the agent's terminal app.
   */
  transport?: string;
  transcript_path?: string;
  /** The remote runner the run ran on; absent is this server's machine. */
  runner_id?: string;
  status: RunStatus;
  started_at: string;
  ended_at?: string;
  exit_reason?: string;
  last_activity_at: string;
  /** Phase 2. Absent on older servers. */
  usage?: Usage;
  /** Claude, Codex and OpenCode runs, once the log shows a call; absent on older servers. */
  context?: RunContext;
  /** True when this attempt reattached to an existing agent session. */
  resumed?: boolean;
  /** The permission mode this attempt launched with; absent on older runs. */
  permission_mode?: PermissionMode;
  /** What this attempt may reach, in a project with the sandbox on. */
  sandbox?: SandboxRecipe;
  /** Isolated git worktree (present when the task ran with [git] worktrees on). */
  worktree_path?: string;
  branch?: string;
  base_commit?: string;
  base_branch?: string;
  /**
   * Snapshot of the shared checkout taken before the task's first agent
   * started (git tree id). The base of the Changes view for tasks without a
   * worktree; carried to every later run.
   */
  base_tree?: string;
  /**
   * GitHub pull request, GitLab merge request or Azure DevOps pull request
   * opened for the worktree branch
   * (POST /api/tasks/{id}/pr), or for a shared-checkout run's checkout branch.
   */
  pr_url?: string;
  /**
   * The branch the shared checkout had checked out while this run worked in
   * it (read at start and again when each turn settles). Absent for worktree
   * runs, a detached HEAD and older runs. A task whose checkout branch is not
   * the repository's base can be merged and get a pull request, like a
   * worktree task.
   */
  checkout_branch?: string;
  /**
   * The version the run's agent CLI reported when it started ("2.1.346").
   * Absent when it was not read: a custom agent, older runs.
   */
  agent_version?: string;
  /**
   * Where agent_version fell in the range the server was tested with when
   * the run started.
   */
  agent_compat?: AgentCompat;
}

/**
 * The compact run carried by TaskSummary list rows: when it ran, the branch
 * and worktree it used, and its reported cost. GET /api/tasks/{id} carries
 * the full Run.
 */
export interface RunSummary {
  started_at: string;
  ended_at?: string;
  last_activity_at: string;
  branch?: string;
  worktree_path?: string;
  usage?: { cost_usd?: number };
}

/** The versions of an agent CLI Platform was tested with. */
export interface AgentVersionRange {
  /** The oldest supported release ("2.1.0"). */
  min: string;
  /** The newest tested major.minor ("2.1"). */
  verified: string;
}

export interface Message {
  id: string;
  run_id: string;
  seq: number;
  role: MessageRole;
  kind: MessageKind;
  /** The English; for a status line Platform wrote, content_msg words it. */
  content: string;
  /**
   * A status line Platform wrote (role system, kind status), as the panel's
   * catalogue words it. Older rows and older servers have none: show
   * content then (`serverText`).
   */
  content_msg?: ServerMessage;
  tool_name?: string;
  partial: boolean;
  /** The person who sent this follow-up, or whose action wrote this status line. */
  actor_id?: string;
  actor_name?: string;
  created_at: string;
}

/**
 * A dialog an agent drew in its terminal (a permission request, a question, a
 * plan approval), read off the screen with the options the agent offers.
 */
export interface AgentDialog {
  /** Fingerprint of the dialog; sent back with an answer so a stale pick is refused. */
  id: string;
  /** Names this one time that the dialog is open: the same one asked again has another. */
  request_id?: string;
  title?: string;
  question?: string;
  /** What the agent wants to do: the command, file or plan the question is about. */
  context?: string;
  /** Question tabs of a multi-question dialog. */
  steps?: { label: string; done?: boolean }[];
  options: AgentDialogOption[];
  /** Options carry checkboxes; answer with `selected`. */
  multi?: boolean;
  /** Esc dismisses the dialog. */
  cancelable?: boolean;
  /** Index of the highlighted option, -1 when unknown. */
  cursor: number;
  layout: "list" | "buttons" | "confirm" | string;
  /**
   * What a permission dialog asks to do, when the agent drew its command,
   * edit, web fetch or MCP tool approval in a shape Platform recognises; an
   * auto-answer rule can allow it.
   */
  request?: DialogRequest;
}

export interface DialogRequest {
  kind: "command" | "edit" | "fetch" | "tool";
  /**
   * The shell command. For a command drawn on several lines (`lines`), the
   * one the agent's own log names for them; absent until it has.
   */
  command?: string;
  /**
   * A command drawn on several lines, as shown: the screen cannot tell a
   * wrap from a newline of the command.
   */
  lines?: string[];
  /** Files edited: relative to the agent's working directory, or absolute. */
  paths?: string[];
  /** The URL a web fetch reads. */
  url?: string;
  /**
   * The MCP server whose tool asks to run. For OpenCode, the one its own log
   * names for `name`; absent until it has.
   */
  server?: string;
  /**
   * The MCP tool, when the dialog names it (Codex) or the agent's log does:
   * OpenCode's, or Claude's record of the call.
   */
  tool?: string;
  /**
   * OpenCode's name for the tool, "<server>_<tool>": either may hold a "_",
   * so the screen cannot tell where the server ends.
   */
  name?: string;
  /**
   * The tool as Claude's approval shows it: a title made from its name
   * ("Get Issue Tool:"), never the name. `tool` is absent until Platform's
   * record of the call names it.
   */
  title?: string;
  /** Index of the option that allows it once. */
  allow: number;
  /**
   * Masking a secret changed the command or a path as shown: a rule written
   * from this text would not match what the agent asked.
   */
  masked?: boolean;
}

export interface AgentDialogOption {
  index: number;
  /** The number the agent printed, when it numbers its options. */
  number?: number;
  label: string;
  detail?: string;
  /** The agent's own shortcut key, such as "y" or "esc". */
  hotkey?: string;
  /** Checkbox state in a multi-select dialog. */
  checked?: boolean;
  /** Choosing this option means typing an answer. */
  input?: boolean;
  /** This option can be chosen with a typed note or without one. */
  note?: boolean;
  /** The submit row of a multi-select dialog. */
  submit?: boolean;
}

/** Exactly one of option, selected or cancel. */
export type DialogAnswer =
  | { dialog_id: string; option: number; text?: string }
  | { dialog_id: string; selected: number[]; text?: string }
  | { dialog_id: string; cancel: true };

export interface DashboardRun {
  task_id: string;
  run_id: string;
  title: string;
  repo_path: string;
  agent_kind: string;
  status: TaskStatus;
  started_at: string;
  last_activity_at: string;
  last_message?: string;
  /** Kind of the last message; "terminal" needs cleaning before display. */
  last_message_kind?: string;
  /** The whole last message, worded by the catalogue, when it is a status line Platform wrote. */
  last_message_msg?: ServerMessage;
  /** The task brief, sent with a terminal capture so the echo can be dropped. */
  prompt?: string;
  /** Plain text of the dialog, the fallback when no options were recognised. */
  pending_prompt?: string;
  dialog?: AgentDialog;
  current_tool?: string;
  warning?: string;
  warning_msgs?: ServerMessage[];
  /** Task cost over all its runs; 0 without usage or a list price. */
  cost_usd?: number;
  /** ended_at (or last activity, or now) minus started_at, in seconds. */
  duration_seconds?: number;
  /** Background work the live run left running. */
  background?: BackgroundJob[];
  /** Agent consent requests for secrets still waiting for the human. */
  pending_secret_requests?: number;
  /** Questions of the run's sandbox that wait for a person, oldest first. */
  pending_sandbox_questions?: number;
  sandbox_questions?: SandboxQuestion[];
  /** On a subtask: the task whose agent delegated it, and its key and title. */
  parent_id?: string;
  subtask_key?: string;
  parent_title?: string;
  /** The tasks this task's agent delegated, in creation order (no profiles). */
  subtasks?: SubtaskSummary[];
  /**
   * The mode the run launched with, else the task's (a run from before
   * permission modes). Absent on older servers.
   */
  permission_mode?: PermissionMode;
  /** Where the run works. */
  sandbox_state?: SandboxState;
  /** The task only answers a question about the code. */
  question?: boolean;
}

export type DashboardCounts = Record<TaskStatus | "total", number> & {
  /** Finished since local midnight. Older servers omit it; fall back to `done`. */
  done_today?: number;
};

/** Live tasks sharing one checkout. */
export interface RepoWarning {
  repo_path: string;
  task_ids: string[];
  /** The same tasks with their titles, across projects. Older servers omit it. */
  tasks?: { id: string; title: string }[];
}

/** Release-check status and the cached latest release. */
export interface UpdateStatus {
  current_version: string;
  /** [updates] check: the opt-in daily release manifest fetch. */
  check_enabled: boolean;
  /** Offline mode blocks every release request. */
  offline: boolean;
  /** This build carries a release manifest URL. */
  manifest_configured: boolean;
  /** A newer release is known from the cached manifest. */
  available: boolean;
  latest_version?: string;
  released_at?: string;
  release_url?: string;
  install_url?: string;
  checked_at?: string;
  last_error?: string;
}

/** The embedded release notes for the running version. */
export interface WhatsNew {
  version: string;
  notes: string;
  /** Notes for a newer version than the one last acknowledged. */
  unseen: boolean;
}

export interface Dashboard {
  counts: DashboardCounts;
  /** Tasks in needs_input that are at work and whose sandbox asks something. */
  sandbox_questions?: number;
  needs_input: DashboardRun[];
  active: DashboardRun[];
  recently_done: DashboardRun[];
  /** Queued tasks in FIFO order, max 50. */
  queued: TaskSummary[];
  repo_warnings: RepoWarning[];
  herdr: RuntimeHealth;
  /** Agent-proposed memories and skills waiting in the Library inbox. */
  proposed_learnings?: number;
  /** The project's undecided bake-offs, ready ones first. Older servers omit it. */
  bake_offs?: OpenBakeOff[];
  /** Present once something outside the server wrote the database. */
  external_db_writes?: ExternalDBWrites;
  /** The server's last run of the system checks; absent until one ran. */
  health?: HealthSummary;
  /** Release check status; absent in an older server that has none. */
  updates?: UpdateStatus;
  generated_at: string;
}

/* ── System health (Settings › Health, delta-agent doctor) ─────────────────── */

export type HealthStatus = "ok" | "info" | "warn" | "fail";

/** The dashboard's count of what the last run of the checks found. */
export interface HealthSummary {
  /** The worst finding. */
  status: HealthStatus;
  fail: number;
  warn: number;
  checked_at: string;
}

/**
 * What to do about a check that is not OK; every field but text is optional.
 * A text's `_msg` sibling is the same text as the catalogue words it
 * (serverText); the English stays what `delta-agent doctor` prints.
 */
export interface HealthFix {
  text: string;
  text_msg?: ServerMessage;
  /** The exact shell command to run. */
  command?: string;
  /** A fix the server performs: POST /api/health/fix with this action.
   *  "deep" is the page's own: run the probes that start containers. */
  action?: string;
  action_label?: string;
  action_label_msg?: ServerMessage;
  /** A place in the UI that fixes it, such as /settings#herdr. */
  link?: string;
  link_label?: string;
  link_label_msg?: ServerMessage;
  /** A page outside Platform that helps, such as install instructions. */
  url?: string;
  url_label?: string;
  url_label_msg?: ServerMessage;
}

/**
 * One finding of `delta-agent doctor`'s checks. A text with a `_msg` sibling is
 * worded by the catalogue (serverText); a title that is a name has none.
 */
export interface HealthCheck {
  /** Stable across runs, such as "agent.claude.signed_in". */
  id: string;
  group: string;
  status: HealthStatus;
  title: string;
  title_msg?: ServerMessage;
  /** doctor's line. */
  summary: string;
  summary_msg?: ServerMessage;
  /** What the finding means, in plain words. */
  explain?: string;
  explain_msg?: ServerMessage;
  /** The raw error or output behind it, as it was said (never translated). */
  detail?: string;
  fix?: HealthFix;
}

export interface HealthFact {
  /** The page words the labels itself (FACT_LABELS in HealthPanel). */
  label: string;
  value: string;
  /** A value made of words, as the catalogue words it; a path or version has none. */
  value_msg?: ServerMessage;
  /** A path the page offers to copy. */
  path?: boolean;
}

export interface HealthLogFile {
  label: string;
  label_msg?: ServerMessage;
  /** Empty when the log is not a file Platform knows (note says where). */
  path: string;
  exists: boolean;
  size?: number;
  note?: string;
  note_msg?: ServerMessage;
}

export interface HealthReport {
  /** False when the server was started without the checks. */
  available: boolean;
  generated_at: string;
  duration_ms: number;
  /** The forge CLIs' sign-in and the shell probe ran. */
  full: boolean;
  /** The probes that start containers ran. */
  deep: boolean;
  summary: {
    ok: number;
    info: number;
    warn: number;
    fail: number;
    status: HealthStatus;
    /** A first task can run: the checks ran and none failed. */
    ready: boolean;
  };
  facts: HealthFact[];
  checks: HealthCheck[];
  logs: HealthLogFile[];
}

/**
 * Changes to delta-agent.db the server noticed but did not make since it
 * started: an agent or tool writing the file directly, bypassing the API.
 */
export interface ExternalDBWrites {
  count: number;
  first: string;
  last: string;
}

/* ── Model preferences ──────────────────────────────────────────────────── */

/** Where a person made a setting: for all their work, one project or one agent of Agent mode. */
export interface PreferenceScope {
  scope: "everywhere" | "project" | "agent";
  /** The project's or agent's id; "" for everywhere. */
  scope_id: string;
}

/** What a person set in one scope. A PUT replaces all of it. */
export interface ModelPreferences extends PreferenceScope {
  /** Most preferred first. Null: not set here, a wider scope's applies. */
  plans: UsagePlan[] | null;
  /** Family keys, most preferred first; null as in plans. */
  families: string[] | null;
  blocked_plans: UsagePlan[];
  blocked_families: string[];
  /** Exact versions, spelled as AgentModelOption.key. */
  blocked_models: string[];
  /** What a change is based on; 0 when nothing is saved. */
  revision: number;
  updated_at?: string;
}

export interface PreferenceSubscription extends UsagePlan {
  label: string;
}

export interface ModelPreferencesView {
  settings: ModelPreferences[];
  subscriptions: PreferenceSubscription[];
}

/** One thing a person does not want used, and the scope they said so in. */
export interface PreferenceBlock extends PreferenceScope {
  kind: "subscription" | "family" | "model";
  subscription?: UsagePlan;
  family?: string;
  model?: string;
}

/** What a person's settings mean for work in one project with one agent. */
export interface EffectivePreferences {
  project_id: string;
  agent_id: string;
  plans: UsagePlan[];
  plans_scope: PreferenceScope | null;
  families: string[];
  families_scope: PreferenceScope | null;
  /** Of every scope, the widest first. */
  blocks: PreferenceBlock[];
}

export function getModelPreferences(signal?: AbortSignal): Promise<ModelPreferencesView> {
  return request<ModelPreferencesView>("GET", "/api/me/model-preferences", undefined, signal);
}

export function setModelPreferences(settings: ModelPreferences): Promise<ModelPreferences> {
  const { updated_at: _, ...body } = settings;
  return request<ModelPreferences>("PUT", "/api/me/model-preferences", body).then((saved) => {
    // The menus mark what is blocked.
    forgetAgentModels();
    return saved;
  });
}

export function getEffectivePreferences(projectId = "", agentId = "", signal?: AbortSignal): Promise<EffectivePreferences> {
  const params = query({ project: projectId || undefined, agent: agentId || undefined });
  return request<EffectivePreferences>("GET", `/api/me/model-preferences/effective${params}`, undefined, signal);
}

/* ── Plan usage limits ──────────────────────────────────────────────────── */

/** One allowance window; percent is the share consumed. */
export interface LimitWindow {
  /** Stable row id: "session", "weekly", "monthly", or a provider window. */
  key: string;
  label: string;
  percent: number;
  /** True when the provider reports the allowance exhausted. */
  limited?: boolean;
  resets_at?: string;
}

export interface UsageReset {
  id: string;
  label: string;
  description?: string;
  remaining: number;
  expires_at?: string;
  redeemable: boolean;
}

export interface ProviderLimits {
  kind: string;
  label: string;
  /** "default" or an account id for Claude providers. */
  account?: string;
  /** Subscription name when the provider reports one. */
  plan?: string;
  status: "ok" | "unavailable";
  /** Human explanation for an unavailable provider. */
  reason?: string;
  /** Antigravity CLI's configured default model (settings.json), if any. */
  default_model?: string;
  windows: LimitWindow[];
  /** Codex only: a Claude reset is used in Claude. */
  resets?: { available: number; credits: UsageReset[] };
  /**
   * When the figures were produced: a live fetch, a Codex rollout event, or
   * for Claude the account's last run that reported them.
   */
  updated_at?: string;
}

export interface LimitsSnapshot {
  offline?: boolean;
  providers: ProviderLimits[];
  generated_at: string;
}

export interface RepoInfo {
  path: string;
  name: string;
  last_used_at: string;
  running: number;
}export interface ProjectStats {
  tasks: number;
  /** starting + running + needs_input + waiting */
  active: number;
  /** needs_input + review: someone is waiting on you. */
  needs_input: number;
  done: number;
  skills: number;
}

/** A named working directory. Everything on the board belongs to one. */
export interface Project {
  id: string;
  name: string;
  path: string;
  description: string;
  archived: boolean;
  /** Remove ended Claude session scratchpads on done/retention. False opts out. */
  cleanup_claude_scratchpads: boolean;
  /**
   * The folder is a git checkout with a commit, so a new task there runs in
   * its own worktree by default. Filled from the folder on every response;
   * absent means no.
   */
  git?: boolean;
  /**
   * A practice project Platform wrote into its data directory (POST
   * /api/projects/sample), so the panel suggests its briefs. Filled from the
   * path on every response; absent means no.
   */
  sample?: boolean;
  /** Default permission mode for tasks people start (default "cli"). */
  permission_mode: PermissionMode;
  /**
   * Default permission mode for new schedules and triggers, whose tasks
   * nobody may be watching (default "sandbox").
   */
  unattended_permission_mode: PermissionMode;
  /**
   * The image the project's task containers run in when container isolation
   * is on (default "auto"). container_image is the image for "image", kept
   * while another source is chosen.
   */
  container_image_source: ContainerImageSource;
  container_image: string;
  /**
   * New runs start from a sandbox recipe (Run.sandbox). Only an admin changes
   * it (moveProjectSandbox). Older servers omit it.
   */
  sandbox?: boolean;
  /** A note of an admin about the project running on the host. */
  host_note?: HostNote;
  /** The project's own hosts and limits there, changed the same way. */
  sandbox_settings?: SandboxSettings;
  /**
   * Sandboxed tasks get a read-only copy of the person's own agent
   * instructions and skills. Only an admin changes it
   * (setProjectSandboxPersonal). Older servers omit it.
   */
  sandbox_personal?: boolean;
  /**
   * The branches no agent of Agent mode merges into by itself; * stands for
   * any text. Older servers omit it.
   */
  protected_branches?: string[];
  /**
   * Delta Agent marks a task done once a person merged its request on the Git
   * host. Merges from before close_merged_since do not count; absent counts
   * them all. Older servers omit both.
   */
  close_merged_tasks?: boolean;
  close_merged_since?: string;
  /**
   * The remote runner the project's new tasks run on; absent is this
   * server's machine. runner_path is the checkout's folder there, absent
   * meaning `path`. With runner_pool it is the folder on every runner of
   * the pool, and may start with "~" for each runner's own home.
   */
  runner_id?: string;
  runner_path?: string;
  /**
   * New tasks run on any connected runner carrying every label in
   * runner_labels (any runner when there are none); runner_id is then empty.
   */
  runner_pool?: boolean;
  runner_labels?: string[];
  /**
   * The project runs on runners and its folder does not exist on this
   * server, so what reads the folder here (the files pane) cannot.
   * Filled on every response; absent means no.
   */
  runner_only?: boolean;
  /**
   * The project's own module switches: true turns a module on here, false
   * off; a module left out follows the global set. Older servers omit it.
   */
  modules?: Partial<Record<ModuleKey, boolean>>;
  /**
   * The modules that are on in this project, in catalogue order: the global
   * set with `modules` applied. Older servers omit it; absent means every
   * module is on.
   */
  enabled_modules?: ModuleKey[];
  created_at: string;
  updated_at: string;
  stats?: ProjectStats;
}

/**
 * Where a project's task containers get their image: "auto" uses the
 * repository's .devcontainer/devcontainer.json when it has one, else the
 * instance's default image; "default" always uses the default image;
 * "image" uses Project.container_image. Platform adds the agent CLIs to a
 * devcontainer or named image.
 */
export type ContainerImageSource = "auto" | "default" | "image";

/** One devcontainer feature of a project's image. */
export interface ContainerFeature {
  /** The reference as the definition writes it. */
  ref: string;
  /** Known once the image is built. */
  id?: string;
  version?: string;
  /** The digest reference or URL it was downloaded from. */
  resolved?: string;
  /** Installed because another feature depends on it. */
  dependency?: boolean;
}

/** GET /api/projects/{id}/container-image. */
export interface ProjectContainerImage {
  /** Container isolation is on ([container] enabled). */
  enabled: boolean;
  source: ContainerImageSource;
  /** What the project's containers start from; absent with error. */
  image?: string;
  /**
   * builtin: Platform's own image; configured: [container] image; image:
   * the project's image with the agents added; devcontainer: the
   * repository's, with the agents added.
   */
  kind?: "builtin" | "configured" | "image" | "devcontainer";
  /** The image the agents are added to, or the tag a Dockerfile build gets. */
  base?: string;
  /** The devcontainer.json read and the Dockerfile it builds, relative to the project. */
  definition?: string;
  dockerfile?: string;
  /**
   * Set when the devcontainer's image is a Docker Compose service's: the
   * compose files, relative to the project, and the service built or pulled.
   * No other service is started.
   */
  compose_files?: string[];
  service?: string;
  /**
   * The devcontainer features installed on the base: by reference until the
   * image is built, then in install order with the version and digest each
   * came from (dependencies included).
   */
  features?: ContainerFeature[];
  /**
   * What of the devcontainer is not used, or why it is not; once built, also
   * what its features ask for that task containers are not given.
   */
  notes?: string[];
  /** Each note as the catalogue words it; aligned with notes. */
  notes_msg?: ServerMessage[];
  /** Why the image cannot be decided; the project's tasks fail to start. */
  error?: string;
  /**
   * ready; missing (made when the next task starts); outdated (rebuilt at the
   * next start with Platform's newer agents); unknown (the engine did not
   * answer). Absent while isolation is off.
   */
  status?: "ready" | "missing" | "outdated" | "unknown";
  status_error?: string;
  runtime?: "docker" | "podman";
}

/** An optional feature module. The core is never switched off. */
export type ModuleKey =
  | "issues"
  | "fleet" // Subtasks: the key outlived the Fleet page it was named for
  | "library"
  | "artifacts"
  | "bake_offs"
  | "automations"
  | "connections"
  | "git_review"
  | "insights";

/** One module of the catalogue GET /api/settings serves, in display order. */
export interface ModuleInfo {
  key: ModuleKey;
  label: string;
  /** What the module shows, in a sentence. */
  description: string;
  /** What switching it off changes for agents; absent when nothing. */
  agents?: string;
}

export interface ProjectInput {
  /** Where its tasks run: required to create a project, and refused in a change (moveProjectSandbox). */
  runs_in?: SandboxState;
  name?: string;
  path?: string;
  /**
   * Create on this server only: makes path, a folder that does not exist
   * yet, with a Git repository in it. A bare name goes in the projects folder.
   */
  new_folder?: boolean;
  description?: string;
  archived?: boolean;
  cleanup_claude_scratchpads?: boolean;
  /** A PermissionMode id; omitted keeps the stored value. */
  permission_mode?: string;
  /** A PermissionMode id; omitted keeps the stored value. */
  unattended_permission_mode?: string;
  /** Omitted keeps the stored value; "image" needs container_image. */
  container_image_source?: ContainerImageSource;
  container_image?: string;
  /** Replaces the branches no agent merges into by itself; [] protects none. */
  protected_branches?: string[];
  /** Switches on or off that a task is marked done after its merge. */
  close_merged_tasks?: boolean;
  /** With it on: true counts earlier merges too, false only those from now on. */
  close_merged_existing?: boolean;
  /** A runner id; "" runs new tasks on this server. Omitted keeps it. */
  runner_id?: string;
  /**
   * The checkout's absolute folder on the runner (or every runner of the
   * pool), or one starting with "~" for each runner's home; "" is the
   * project's path.
   */
  runner_path?: string;
  /** Runs new tasks on a pool of runners; refused with a non-empty runner_id. */
  runner_pool?: boolean;
  /** The labels every runner of the pool carries; replaces the stored ones. */
  runner_labels?: string[];
  /** Replaces the project's module switches; {} follows the global set. */
  modules?: Partial<Record<ModuleKey, boolean>>;
}

/** One folder in the working-directory picker. Only directories are listed. */
export interface FsEntry {
  name: string;
  path: string;
  hidden: boolean;
}

export interface FsListing {
  path: string;
  parent: string;
  home: string;
  /** True when the listed folder is a git checkout. */
  git: boolean;
  entries: FsEntry[];
  truncated?: boolean;
}

/** One item in a project folder. Paths are relative to the project root. */
export interface ProjectTreeEntry {
  name: string;
  /** Slash-separated, relative to the project root. */
  path: string;
  kind: "dir" | "file";
  /** Bytes; zero for folders. */
  size: number;
  /** Dot-files and dot-folders. */
  hidden: boolean;
}

/** One folder of the project's working directory, one level deep. */
export interface ProjectTree {
  /** The listed folder; "" is the project root. */
  path: string;
  entries: ProjectTreeEntry[];
  truncated?: boolean;
  /**
   * Secret-looking files (.env, keys, credentials) left out because the
   * caller's role in this project is below operator.
   */
  hidden_secrets?: number;
}

/** What the file pane shows for one path in a git checkout. */
export type GitFileStatus =
  | "modified"
  | "added"
  | "deleted"
  | "renamed"
  | "untracked"
  | "ignored"
  | "conflicted";

/**
 * One changed, untracked or ignored path, relative to the project root. An
 * untracked or ignored folder is listed once and covers everything below it.
 */
export interface GitPathStatus {
  path: string;
  status: GitFileStatus;
}

/** The project's git state; `git` is false outside a git checkout. */
export interface ProjectGitStatus {
  git: boolean;
  /** The checked-out branch; absent when HEAD is detached. */
  branch?: string;
  detached?: boolean;
  /** The commit HEAD points at; absent before the first commit. */
  head?: string;
  /**
   * The branch the checked-out branch tracks ("origin/main"); absent when it
   * has none that pull and fetch can use.
   */
  upstream?: string;
  /**
   * The branch has no tracking configuration, so `upstream` is its remote's
   * branch of the same name, which pull and fetch use in its place.
   */
  upstream_inferred?: boolean;
  /** Whether the locally known upstream can be compared with HEAD. */
  upstream_known?: boolean;
  /**
   * The remote a fetch updates: the upstream's, or for a branch without one
   * the remote it would come from (its own, else origin, else the only one).
   * Absent for a local upstream, or with no remote or several and no origin.
   */
  remote?: string;
  /** Commits ahead of and behind `upstream`, as of the last fetch. */
  ahead?: number;
  behind?: number;
  /** When the repository last fetched; absent with neither upstream nor remote, or no fetch. */
  fetched_at?: string;
  /** Clean tracked files are not listed. */
  entries: GitPathStatus[];
  /** Set when more than 5000 paths changed; the list is cut. */
  truncated?: boolean;
}

/** One local branch the project's work tree can switch to. */
export interface CheckoutBranch {
  name: string;
  head: string;
  subject?: string;
  committed_at?: string;
  /**
   * Another worktree that has this branch checked out. Git keeps a branch in
   * one worktree at a time, so it cannot be switched to.
   */
  checked_out_at?: string;
}

/**
 * `GET /api/projects/{id}/checkout`: the git work tree that holds the project
 * folder, its branch, the local branches it can switch to, and the active
 * tasks that keep it from switching. `git` is false outside a checkout.
 */
export interface ProjectCheckout {
  git: boolean;
  /** The remote runner the work tree is on (the files pane reads it there); absent for this server. */
  runner_id?: string;
  /** That runner's name. */
  runner?: string;
  /** The work tree's top-level folder (the project folder or above it). */
  path?: string;
  /** The checked-out branch; absent when HEAD is detached. */
  branch?: string;
  detached?: boolean;
  head?: string;
  /** Tracked files have uncommitted changes; they come along on a switch. */
  dirty?: boolean;
  /** Local branches, most recent commit first, the current one included. */
  branches: CheckoutBranch[];
  truncated?: boolean;
  /**
   * Active tasks (starting, running, needs input, waiting) working in this
   * work tree. While any is listed the branch cannot be switched.
   */
  busy: BranchTask[];
}

/** `POST /api/projects/{id}/pull`: what a fast-forward to the upstream moved. */
export interface ProjectPull {
  branch: string;
  upstream: string;
  /** HEAD before and after; equal when the branch was already up to date. */
  from: string;
  to: string;
  /** Commits the pull brought in. */
  commits: number;
  checkout: ProjectCheckout;
}

/* ── Project insights ───────────────────────────────────────────────────── */

/** Bounds of `GET /api/projects/{id}/insights?weeks=`. */
export const INSIGHTS_DEFAULT_WEEKS = 8;
export const INSIGHTS_MAX_WEEKS = 26;

/** One ISO week in the server's zone; weeks start Monday 00:00 there. */
export interface InsightWeek {
  /** ISO week, "2026-W48". */
  label: string;
  /** Monday 00:00 local time (RFC 3339). */
  start: string;
  /** That Monday as a local calendar date, "2026-11-23". */
  date: string;
}

/** An agent kind or, for work from before they left Work, a named agent. */
export interface InsightAgent {
  /** Profile id, or `kind:<agent kind>` for unnamed work. */
  key: string;
  profile_id?: string;
  /** Set on unnamed rows only. */
  kind?: string;
  name: string;
  emoji?: string;
  accent?: string;
  archived?: boolean;
  /** The profile row no longer exists. */
  deleted?: boolean;
}

/** Token counts as reported. Codex includes cached input in input_tokens. */
export interface InsightTokens {
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

/** Usage of the runs that started in a period. */
export interface InsightSpend {
  runs: number;
  /**
   * Runs with a cost: Claude once its agent exited, Codex, Antigravity CLI and OpenCode priced
   * at models.dev list prices where the agent reports none.
   */
  cost_reported_runs: number;
  cost_usd: number;
  /**
   * cost_usd split by each run's billing mode, as spend limits count it: work
   * on accounts billed by API key (or with no mode), and the list-price
   * value of work on a subscription, which costs nothing per token.
   */
  api_key_usd: number;
  subscription_usd: number;
  tokens: InsightTokens;
}

export interface InsightAgentCost {
  agent: string;
  total: InsightSpend;
  /** Aligned with ProjectInsights.weeks. */
  weeks: InsightSpend[];
}

export interface InsightModelCost {
  kind: string;
  /** Empty when the agent never reported a model. */
  model: string;
  total: InsightSpend;
}

export interface InsightCost {
  total: InsightSpend;
  weeks: InsightSpend[];
  /** Sorted by cost, output tokens, then runs, descending. */
  agents: InsightAgentCost[];
  models: InsightModelCost[];
}

/** One run that stands out in InsightContext: long, compacted or rewriting its cache. */
export interface InsightContextRun {
  run_id: string;
  task_id: string;
  task_title: string;
  attempt: number;
  /** Key in ProjectInsights.agents. */
  agent: string;
  kind: string;
  model?: string;
  started_at: string;
  /** What the run added itself. */
  cost_usd: number;
  context: RunContext;
}

/** How the window's runs with context figures used their agents' context. */
export interface InsightContext {
  /** A run whose peak passed it counts as long (200k). */
  long_tokens: number;
  measured_runs: number;
  measured_cost_usd: number;
  long_runs: number;
  long_cost_usd: number;
  compacted_runs: number;
  compactions: number;
  rewrite_runs: number;
  cache_rewrites: number;
  cache_rewrite_tokens: number;
  /** Costliest first, at most 100. */
  runs: InsightContextRun[];
}

export interface InsightWaitStats {
  /** Time in the state during the period; open waits count up to now. */
  total_seconds: number;
  /** Waits that ended in the period, each measured whole. */
  count: number;
  median_seconds: number;
  p90_seconds: number;
  /** Waits still open now (window totals only). */
  open?: number;
}

export interface InsightWaitWeek {
  needs_input: InsightWaitStats;
  review: InsightWaitStats;
}

export interface InsightWaits {
  needs_input: InsightWaitStats;
  review: InsightWaitStats;
  weeks: InsightWaitWeek[];
}

/** Tasks created in a period, by their current status, with their runs. */
export interface InsightOutcome {
  tasks: number;
  done: number;
  failed: number;
  stopped: number;
  /** Every task not done, failed or stopped. */
  open: number;
  /** Tasks with at least one run. */
  started: number;
  runs: number;
  /** Tasks that needed more than one run. */
  retried: number;
}

export interface InsightAgentOutcome extends InsightOutcome {
  agent: string;
}

export interface InsightOutcomes {
  total: InsightOutcome;
  /** By the week a task was created. */
  weeks: InsightOutcome[];
  agents: InsightAgentOutcome[];
}

export type InsightScheduleOutcome = TaskStatus | "skipped" | "create_failed";

export interface InsightSchedule extends InsightOutcome {
  id: string;
  name: string;
  enabled: boolean;
  /** The schedule was removed; name is the title of its last task. */
  deleted?: boolean;
  /** Occurrences skipped because the previous task was still active. */
  skipped: number;
  /** Occurrences whose task could not be created. */
  create_failed: number;
  /** Most recent occurrence at any time. */
  last?: { outcome: InsightScheduleOutcome; at: string; task_id?: string };
}

export interface ProjectInsights {
  project_id: string;
  generated_at: string;
  /** Abbreviation of the zone the weeks are cut in, e.g. "CET". */
  timezone: string;
  /** Its IANA name: the person's timezone, else the server's. Absent on older servers. */
  timezone_name?: string;
  from: string;
  to: string;
  /** Oldest first; the last week is the current, partial one. */
  weeks: InsightWeek[];
  agents: InsightAgent[];
  cost: InsightCost;
  /** Absent on older servers. */
  context?: InsightContext;
  waits: InsightWaits;
  outcomes: InsightOutcomes;
  schedules: InsightSchedule[];
}

/** One project's spend in the cross-project window. */
export interface ProjectSpend {
  project_id: string;
  name: string;
  path: string;
  archived?: boolean;
  total: InsightSpend;
  /** Aligned with CrossProjectInsights.weeks. */
  weeks: InsightSpend[];
}

/** What tasks filed to no project spent in the cross-project window. */
export interface UnfiledSpend {
  total: InsightSpend;
  /** Aligned with CrossProjectInsights.weeks. */
  weeks: InsightSpend[];
}

/**
 * Spend across every project over the same local weeks as ProjectInsights.
 * The totals count unfiled tasks too, as the platform spend limits do.
 */
export interface CrossProjectInsights {
  generated_at: string;
  /** Server zone the weeks are cut in, e.g. "CET". */
  timezone: string;
  /** IANA name of that zone: the person's timezone, else the server's. Absent on older servers. */
  timezone_name?: string;
  from: string;
  to: string;
  /** Oldest first; the last week is the current, partial one. */
  weeks: InsightWeek[];
  /** Every listed project and the unfiled tasks. */
  total: InsightSpend;
  /** Aligned with weeks. */
  weekly: InsightSpend[];
  /** Projects with runs in the window, by spend descending. */
  projects: ProjectSpend[];
  /** The unfiled tasks' part of total; absent when none ran in the window. */
  unfiled?: UnfiledSpend;
}

/** One project file. Content is present only when `text` is true. */
export interface ProjectFile {
  path: string;
  name: string;
  size: number;
  modified_at: string;
  /** Sniffed or extension-derived type, without parameters. */
  media_type: string;
  /** False for binary or non-UTF-8 files, which the viewer does not open. */
  text: boolean;
  content: string;
  /** Set when content holds only the first 1 MiB. */
  truncated?: boolean;
}

/** One other project's reusable skills, ready to import. */
export interface ImportableProject {
  project: Project;
  skills: Skill[];
}

export interface ImportResult {
  skills: Skill[];
  skipped?: string[];
}

export interface AgentInfo {
  kind: string;
  label: string;
  installed: boolean;
  transcripts: "native" | "terminal";
  capabilities: string[];
  /** Phase 4 extension point; absent on older servers. */
  custom?: boolean;
}

/**
 * One built-in agent platform (claude, codex, opencode, agy) as Settings offers
 * it. Only configured platforms run tasks and show plan usage.
 */
export interface AgentPlatform {
  kind: string;
  label: string;
  /** On the server's PATH, or assumed installed when using an image. */
  installed: boolean;
  /** The server reads this CLI from its default container image. */
  container?: boolean;
  /** Listed in config.toml [agents] allowed or added in Settings. */
  configured: boolean;
  /**
   * The installed CLI's version, once the server has read it. Absent before
   * the first successful read and on older servers.
   */
  version?: string;
  /** Where version falls in tested. */
  compat?: AgentCompat;
  /** The versions Platform was tested with. */
  tested?: AgentVersionRange;
}

/**
 * One agent account a person can choose for a task: a Claude account,
 * ChatGPT, OpenCode Go, an OpenCode provider plan, Antigravity CLI or a
 * configured custom agent (GET /api/agent-accounts).
 */
export interface AgentAccount {
  /** The account family: claude, codex, opencode, agy or a custom agent kind. */
  kind: string;
  /** "default" or a Claude account id for claude, a provider id for OpenCode's plans, and "" otherwise. */
  account: string;
  /** Human name of the account. */
  label: string;
  /** Enabled platforms this account can run on, in preference order. */
  agent_kinds: string[];
  /** Platform new tasks on this account start on unless overridden. */
  default_agent_kind: string;
  /** Model new tasks start with on default_agent_kind; absent is the agent CLI's own default. */
  default_model?: string;
  /** Effort that goes with default_model. */
  default_effort?: string;
  updated_at?: string;
}

/** One Claude Code account installed on this machine. */
export interface ClaudeAccount {
  id: string;
  label: string;
  /**
   * The account's CLAUDE_CONFIG_DIR. Empty for an added account that uses
   * ~/.claude only through a sign-in Delta Agent holds.
   */
  config_dir: string;
  /** The implicit ~/.claude account; it cannot be removed. */
  default?: boolean;
  /**
   * A held sign-in, the host credential file or matching macOS Keychain item.
   * A config-less account is never signed in from ~/.claude's files.
   */
  signed_in: boolean;
  created_at?: string;
}

/** One model GET /api/agents/{kind}/models suggests. */
export interface AgentModelOption {
  id: string;
  label?: string;
  /** Effort levels this model supports; falls back to AgentModels.efforts. */
  efforts?: string[];
  default_effort?: string;
  /** Its family's key and version; absent when unknown, so only its id can be chosen. */
  family?: string;
  version?: string;
  /** The version as a block names it, the same on every platform; "" for an alias. */
  key?: string;
  /** This person's block that covers it; picking it by hand still works. */
  blocked?: PreferenceBlock;
  /** The subscription that pays, when it is not the agent's own ("OpenCode Go"). */
  plan?: string;
}

/** A family that can be chosen instead of one version. */
export interface AgentModelFamily {
  /** The value for agent_model ("claude-opus,newest"; lib/modelChoice.ts). */
  choice: string;
  label: string;
  /** Id of the listed model it means now, and that model's version. */
  model: string;
  version: string;
  /** This person's block that covers it or the version it means now. */
  blocked?: PreferenceBlock;
  /** The plan of its models (AgentModelOption.plan). */
  plan?: string;
}

/** Model and effort choices for one agent kind. The model stays free text. */
export interface AgentModels {
  kind: string;
  models: AgentModelOption[];
  /** This person's block of the subscription the menu runs on, unless a model names another. */
  blocked?: PreferenceBlock;
  /** The families among models; absent on older servers. */
  families?: AgentModelFamily[];
  /** Levels offered when no model is picked or the model is not listed. */
  efforts: string[];
  /** What the CLI uses when the model is left empty. */
  default_model?: string;
  /** What the CLI uses when the effort is left empty, when it is one level. */
  default_effort?: string;
  /**
   * Per-model default levels from the CLI config, keyed by full model id
   * (Claude's modelSettings). Other models use their built-in default.
   */
  model_efforts?: Record<string, string>;
  /** Soft discovery warning; the list may be empty. */
  error?: string;
}

/**
 * A named level of autonomy a task's agent runs with. Platform maps it onto
 * the agent CLI's own permission and sandbox flags; "cli" adds none.
 */
export type PermissionMode = "cli" | "read_only" | "ask" | "edit" | "sandbox" | "full";

/** How one agent CLI runs a permission mode. */
export interface PermissionAgentMapping {
  /** Flags Platform adds to that CLI's command line. */
  args?: string[];
  /** Environment Platform sets (OpenCode: OPENCODE_CONFIG_CONTENT JSON). */
  env?: Record<string, string>;
  /**
   * Engine options added to the agent's container so the CLI's own sandbox
   * runs inside it; only while agents run in containers.
   */
  container?: string[];
  /** Where this CLI differs from the mode's summary (with the container sentence, when there is one). */
  note?: string;
  /** The note without the container sentence, and that sentence, as the catalogue words them. */
  note_msg?: ServerMessage;
  container_note_msg?: ServerMessage;
}

/**
 * A CLI's note under a permission mode, in the panel's language: its own
 * sentence and the container one the server added, each worded by the
 * catalogue; the server's English note when it sent no message or one this
 * bundle does not know.
 */
export function permissionNote(mapping: PermissionAgentMapping | undefined): string {
  if (!mapping) return "";
  const english = mapping.note ?? "";
  const parts = [mapping.note_msg, mapping.container_note_msg].filter(
    (msg): msg is ServerMessage => msg !== undefined,
  );
  if (!parts.length || parts.some((msg) => !hasMessage(msg.code))) return english;
  return parts.map((msg) => serverText(msg, "")).join(" ");
}

/**
 * A task's or run's advisory in the panel's language: each advisory the
 * server joined into warning, worded by the catalogue and joined the same
 * way; the server's English when it sent no messages or one this bundle
 * does not know.
 */
export function warningText(item: { warning?: string; warning_msgs?: ServerMessage[] }): string {
  const english = item.warning ?? "";
  const msgs = item.warning_msgs ?? [];
  if (!msgs.length || msgs.some((msg) => !hasMessage(msg.code))) return english;
  return msgs.map((msg) => serverText(msg, "")).join("; ");
}

export interface PermissionModeInfo {
  id: PermissionMode;
  label: string;
  summary: string;
  /** Never stops for an approval dialog: safe for unattended tasks. */
  never_asks: boolean;
  /** Keyed by agent kind: claude, codex, opencode, agy. */
  agents: Record<string, PermissionAgentMapping>;
}

/** GET /api/permission-modes. */
export interface PermissionModes {
  /** In display order: cli, read_only, ask, edit, sandbox, full. */
  modes: PermissionModeInfo[];
  /**
   * Per agent kind, what "cli" currently resolves to from that CLI's own
   * config, e.g. {claude: "auto"}; absent when unknown.
   */
  cli_defaults?: Record<string, string>;
  /** The engine agents run in when [container] is on; absent on the host. */
  container?: "docker" | "podman";
  /** The four modes of a project in the sandbox. Older servers omit them. */
  sandbox?: { id: PermissionMode; label: string; summary: string }[];
}

/** Whether an agent accepts a model / effort choice. */
export function agentSupportsModel(agent: AgentInfo | undefined): boolean {
  return Boolean(agent && !agent.custom && agent.capabilities?.includes("model"));
}

export function agentSupportsEffort(agent: AgentInfo | undefined): boolean {
  return Boolean(agent && !agent.custom && agent.capabilities?.includes("effort"));
}

/** Where agents run: an external herdr session, or Platform's built-in terminal host. */
export type RuntimeBackend = "herdr" | "direct";

/** The session a run records when it runs in the built-in terminal host. */
export const HOST_SESSION = "platform/host";

/** Health of the runtime that hosts the agents (herdr or the terminal host). */
export interface RuntimeHealth {
  ok: boolean;
  version?: string;
  protocol?: number;
  session: string;
  /** Older servers omit it; absent means herdr. */
  backend?: RuntimeBackend;
  error?: string;
  /** What error means in plain words and what to do; error itself is the
   *  raw detail. Older servers omit it. */
  hint?: string;
  hint_msg?: ServerMessage;
  /** Why herdr cannot be used, when that is known: "missing" (not installed)
   *  or "protocol" (too old; version and protocol are its own). Older
   *  servers omit it. */
  problem?: "missing" | "protocol";
  /** Where to get a herdr that works; set with problem. */
  install_url?: string;
  /** The backend that works here instead; set with problem. */
  switch_to?: RuntimeBackend;
  /** The built-in terminal host's build against the server's. Set under the
   *  direct backend while the host answers; older servers omit it. */
  host?: HostBuild;
}

/**
 * Whether the built-in terminal host runs the server's code. A running host
 * keeps the binary it started from, and stopping it ends every agent in it,
 * so a fix to the host stays inactive until it restarts.
 */
export interface HostBuild {
  /** "older": a build from before the server's; "other": a different build
   *  not known to be older. */
  status: "current" | "older" | "other";
  /** SHA-256 prefix of the host's executable; absent for a host from before
   *  builds were reported. */
  build?: string;
  /** When the host started; absent for a host from before builds were
   *  reported, which the server cannot replace on its own. */
  started?: string;
  server_version: string;
  server_build?: string;
}

/** A short note for a terminal host that does not run the server's build. */
export function hostBuildNote(runtime: RuntimeHealth | undefined): string | null {
  const host = runtime?.ok ? runtime.host : undefined;
  if (!host || host.status === "current") return null;
  return host.status === "older" ? t("api.hostBuild.older") : t("api.hostBuild.other");
}

/** The runtime's display name: "herdr" or "terminal host". */
export function runtimeName(backend: RuntimeBackend | undefined): string {
  return backend === "direct" ? t("api.runtime.terminalHost") : "herdr";
}

export interface Settings {
  herdr_session: string;
  /** Older servers omit it; absent means herdr. */
  runtime_backend?: RuntimeBackend;
  /** The built-in terminal host's socket, under the direct backend. */
  host_socket?: string;
  /** The kind a task gets when nothing names one: [agents] default when it is configured, else the first configured kind. */
  default_agent: string;
  /** The configured agent kinds: built-in platforms, then custom kinds. */
  allowed_agents: string[];
  /** [agents] platform_core: new tasks run with the Platform core unless they say otherwise. */
  platform_core?: boolean;
  /** [agents] autocompact_tokens: the compaction window a task that names none runs under. */
  autocompact_tokens?: number;
  concurrency_warning: number;
  /** [queue] global hard limit. */
  max_concurrent?: number;
  /** [queue] per-repository hard limit. */
  max_per_repo?: number;
  /** [git] worktrees. */
  worktrees_enabled?: boolean;
  /** Resolved worktree root (default <data dir>/worktrees). */
  worktree_root?: string;
  /** [ui] notifications; the browser toggle defers to this flag. */
  notifications?: boolean;
  /**
   * @deprecated Use webhook_destinations. config.toml [notifications]
   * webhook_url redacted to scheme and host ("https://hooks.slack.com/…");
   * empty when unset; never an override URL.
   */
  webhook_url?: string;
  webhook_events?: string[];
  webhook_format?: "slack" | "generic" | string;
  /** config.toml webhook_url is non-empty. */
  webhook_enabled?: boolean;
  /** Every effective destination, "default" (webhook_url) first; endpoints are scheme and host only. */
  webhook_destinations?: WebhookDestination[];
  schedule_count?: number;
  data_dir: string;
  db_path?: string;
  addr?: string;
  /** [server] public_url: where other devices reach Platform; "" for this machine only. */
  public_url?: string;
  /** [server] tls. */
  tls?: ServerTLS;
  /** Where Platform's own HTTPS listens, while tls is set. */
  https_addr?: string;
  uptime_seconds?: number;
  /** Live-editable scalars with their source; older servers omit these. */
  editable?: EditableSettings;
  /** Destinations as the settings page edits them. */
  webhook_settings?: WebhookSettingView[];
  /** config.toml keys read only at start-up. */
  restart_required?: string[];
  /** Latest settings.changed events, newest first. */
  history?: TimelineEvent[];
  /** The module catalogue in display order; older servers omit it. */
  modules?: ModuleInfo[];
  /** Release-check status and cached latest release; older servers omit it. */
  updates?: UpdateStatus;
}

export type SettingSource = "file" | "override";

export interface SettingValue<
  T extends number | boolean | string | string[] | QuietHours | DesktopRouting | OIDCConfig | VoiceConfig,
> {
  value: T;
  /** config.toml after defaults: what a reset returns to. */
  file_value: T;
  source: SettingSource;
  updated_at?: string;
}

/** Keyed by the config.toml path each value overrides. */
export interface EditableSettings {
  "queue.max_concurrent": SettingValue<number>;
  "queue.max_per_repo": SettingValue<number>;
  "git.worktrees": SettingValue<boolean>;
  "network.offline": SettingValue<boolean>;
  "pricing.refresh": SettingValue<boolean>;
  /** [updates] check: the opt-in daily release manifest fetch; older servers omit it. */
  "updates.check"?: SettingValue<boolean>;
  "ui.notifications": SettingValue<boolean>;
  /** [storage] retention_days. */
  "storage.retention_days": SettingValue<number>;
  /** [storage] trim_tool_output_days; older servers omit it. */
  "storage.trim_tool_output_days"?: SettingValue<number>;
  /** Where new agents run; live while no task is active. */
  "runtime.backend": SettingValue<RuntimeBackend>;
  /** The configured agent platforms; older servers omit it. */
  "agents.allowed"?: SettingValue<string[]>;
  /** Agents whose model menu also offers another subscription's models; older servers omit it. */
  "agents.other_models"?: SettingValue<string[]>;
  /** The modules on everywhere a project does not switch them; older servers omit it. */
  "modules.enabled"?: SettingValue<ModuleKey[]>;
  /** [notifications.quiet_hours]; older servers omit it. */
  "notifications.quiet_hours"?: SettingValue<QuietHours>;
  /** [notifications.desktop]: the herdr popup and in-tab alert; older servers omit it. */
  "notifications.desktop"?: SettingValue<DesktopRouting>;
  /**
   * [notifications] public_url: the origin links in messages point at. ""
   * means http://<server.addr>; older servers omit it.
   */
  "notifications.public_url"?: SettingValue<string>;
  /** [auth] require: which sign-ins open a session; older servers omit it. */
  "auth.require"?: SettingValue<SignInRequire>;
  /** [auth.oidc]: the single sign-on provider; older servers omit it. */
  "auth.oidc"?: SettingValue<OIDCConfig>;
}

export type EditableSettingKey = Exclude<
  keyof EditableSettings,
  | "agents.allowed"
  | "agents.other_models"
  | "modules.enabled"
  | "notifications.quiet_hours"
  | "notifications.desktop"
  | "notifications.public_url"
  | "auth.require"
  | "auth.oidc"
>;

/** The events a webhook destination or a push device can subscribe to. */
export const NOTIFICATION_EVENTS = [
  "needs_input",
  "review",
  "done",
  "failed",
  "schedule_blocked",
  "pause",
  "spend_alert",
  "bake_off_ready",
  "agent_schedule",
  "agent_waiting",
] as const;
export type NotificationEvent = (typeof NOTIFICATION_EVENTS)[number];

/** Payload formats of a webhook destination. */
export const WEBHOOK_FORMATS = ["slack", "generic", "discord", "teams", "ntfy", "email"] as const;
export type WebhookFormat = (typeof WEBHOOK_FORMATS)[number];

/** Weekday names quiet hours use for whole quiet days. */
export const QUIET_DAYS = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"] as const;
export type QuietDay = (typeof QUIET_DAYS)[number];

/**
 * When webhook destinations and push devices hold their notifications. A
 * channel with ignore_quiet_hours still sends at once. What is held goes out
 * as one digest message per channel when the quiet time ends.
 */
export interface QuietHours {
  enabled: boolean;
  /** "HH:MM", 24-hour; start and end are both "" for whole days only. */
  start: string;
  /** "HH:MM"; before start means the window crosses midnight. */
  end: string;
  /** Days that are quiet from 00:00 to 24:00. Never all seven. */
  all_day: QuietDay[];
  /** IANA zone ("Europe/Amsterdam"); "" is the server's local zone. */
  timezone: string;
}

/**
 * Where the desktop alerts go: herdr's popup and this app's in-tab browser
 * notification. A silenced one is dropped, never held for a digest.
 */
export interface DesktopRouting {
  /** Project ids; [] = every project. */
  projects: string[];
  /** Alert during quiet hours too; false (default) lets them silence it. */
  ignore_quiet_hours: boolean;
}

/** GET /api/notifications/desktop: may this tab raise its alert now? */
export interface DesktopAlert {
  alert: boolean;
  /**
   * Why not: server alerts off, another project, quiet hours, or (for a
   * signed-in person) their tab alerts or this event switched off, or a task
   * that does not concern them.
   */
  reason?: "off" | "project" | "quiet_hours" | "muted" | "not_yours";
  /** With reason quiet_hours: when the quiet time ends. */
  quiet_until?: string;
}

export interface WebhookSettingView extends WebhookDestination {
  source: SettingSource;
  /** config.toml defines this name: a reset restores it. */
  in_file: boolean;
  /** A config.toml destination an override hides; it receives nothing. */
  removed: boolean;
  /** The config.toml version of an overridden destination. */
  file?: WebhookDestination;
  updated_at?: string;
}

/** Upsert or remove one destination; omitted fields keep their value. */
export interface WebhookPatch {
  name: string;
  /**
   * Write-only; required for a new destination. http(s) for every format
   * but email, which takes smtp://user:pass@host:587?from=…&to=… or smtps://
   * (implicit TLS, port 465).
   */
  url?: string;
  format?: WebhookFormat;
  /** [] = all six events. */
  events?: string[];
  /** Project ids; [] = every project. */
  projects?: string[];
  /** "" sends at once; a duration from "5m" to "24h" batches into one digest. */
  digest?: string;
  /** Send during quiet hours too. */
  ignore_quiet_hours?: boolean;
  remove?: boolean;
}

export interface SettingsPatch {
  "queue.max_concurrent"?: number;
  "queue.max_per_repo"?: number;
  "git.worktrees"?: boolean;
  "network.offline"?: boolean;
  "pricing.refresh"?: boolean;
  /** The opt-in daily release check. */
  "updates.check"?: boolean;
  "ui.notifications"?: boolean;
  "storage.retention_days"?: number;
  "storage.trim_tool_output_days"?: number;
  /** herdr or the built-in terminal host; needs no active task. */
  "runtime.backend"?: RuntimeBackend;
  /** The whole list of configured agent platforms. */
  "agents.allowed"?: string[];
  /** The whole list of agents (claude, codex) that also offer another subscription's models. */
  "agents.other_models"?: string[];
  /** The whole list of modules that are on globally. */
  "modules.enabled"?: ModuleKey[];
  "notifications.webhooks"?: WebhookPatch[];
  "notifications.quiet_hours"?: QuietHours;
  /** The whole object; every project must exist. */
  "notifications.desktop"?: DesktopRouting;
  /** An http(s) origin, or "" for http://<server.addr>. */
  "notifications.public_url"?: string;
  /** strong from an account with no passkey and no linked identity is 400 invalid_input. */
  "auth.require"?: SignInRequire;
  /** The whole object; issuer "" turns single sign-on off. */
  "auth.oidc"?: OIDCConfig;
}

/** The webhooks key for one destination, as POST /api/settings/reset takes it. */
export function webhookSettingKey(name: string): string {
  return `notifications.webhooks.${name}`;
}

export interface WebhookTestResult {
  ok: boolean;
  /** HTTP status from the destination; 0 on a transport error. */
  status: number;
  error?: string;
  /** The destination that was tested. */
  destination?: string;
}

/** One outbound webhook destination. The URL's path and query are never returned. */
export interface WebhookDestination {
  /** "default" for the legacy [notifications] webhook_url. */
  name: string;
  /** Scheme and host, with "/…" standing in for a path or query. */
  endpoint: string;
  format: WebhookFormat | string;
  events: string[];
  /** Project ids it gets events of; [] = every project. Older servers omit it. */
  projects?: string[];
  /** "" sends at once; a duration ("15m", "1h") batches into one digest. */
  digest?: string;
  /** Sends during quiet hours too. */
  ignore_quiet_hours?: boolean;
  /** Built from [notifications] webhook_url. */
  legacy: boolean;
}

/**
 * A browser that receives Web Push notifications (a phone's home-screen app,
 * a desktop browser). Its subscription keys and full endpoint are never
 * returned.
 */
export interface PushDevice {
  /** "psh_…"; also its destination name in the delivery log. */
  id: string;
  label: string;
  /**
   * The account the device belongs to: it receives only that
   * person's alerts. null for a shared device, registered before accounts or
   * with the operator token, which receives everything its routing asks for.
   */
  owner?: PersonRef | null;
  /** The device is the signed-in person's own. */
  mine?: boolean;
  /** The push service's scheme and host ("https://web.push.apple.com"). */
  endpoint: string;
  /** The page origin it subscribed from. */
  origin?: string;
  events: NotificationEvent[];
  /** Project ids; [] = every project. */
  projects: string[];
  /** "" sends at once; a duration batches into one digest. */
  digest: string;
  ignore_quiet_hours: boolean;
  created_at: string;
  updated_at: string;
  last_success_at?: string;
  /** Why the last push failed; cleared by the next success. */
  last_error?: string;
  last_error_at?: string;
}

/** GET /api/push. */
export interface PushInfo {
  offline?: boolean;
  /** The VAPID public key, base64url (uncompressed P-256 point): the applicationServerKey. */
  public_key: string;
  devices: PushDevice[];
}

/** POST /api/push/devices: a PushSubscription's JSON plus routing. */
export interface PushSubscribeInput {
  endpoint: string;
  keys: { p256dh: string; auth: string };
  label?: string;
  /** Default ["needs_input", "review", "failed"] for a new device. */
  events?: string[];
  projects?: string[];
  digest?: string;
  ignore_quiet_hours?: boolean;
  /**
   * The device this subscription renews (its id or old endpoint): the new
   * device takes its label and routing and the old one is removed.
   */
  replaces?: string;
}

export interface PushDevicePatch {
  label?: string;
  events?: string[];
  projects?: string[];
  digest?: string;
  ignore_quiet_hours?: boolean;
}

/** One channel with notifications held back by quiet hours or a digest. */
export interface HeldChannel {
  /** A destination name or a push device id. */
  channel: string;
  kind: "webhook" | "push";
  /** The destination name or the device label. */
  label: string;
  /** The account a personal push device belongs to. */
  owner?: PersonRef;
  count: number;
  /** When the oldest held notification arrived. */
  since: string;
  /**
   * When they go out as one digest: the end of quiet hours (reason
   * quiet_hours) or the digest interval after the oldest, whichever is later.
   */
  release_at: string;
  reason: "quiet_hours" | "digest";
}

/** GET /api/notifications/held. */
export interface HeldNotifications {
  quiet: {
    /** Quiet hours are on and it is quiet now. */
    active: boolean;
    /** When the current quiet time ends. */
    until?: string;
  };
  held: HeldChannel[];
}

export type WebhookDeliveryState = "pending" | "delivered" | "failed";

/** One task event sent to one destination, with its retry state. */
export interface WebhookDelivery {
  id: string;
  project_id?: string;
  destination: string;
  event: string;
  /** "" for a task-less event ("pause"), whose task_title is its headline. */
  task_id: string;
  run_id?: string;
  task_title?: string;
  format: string;
  /** The exact JSON body sent on every attempt. */
  payload: unknown;
  state: WebhookDeliveryState;
  attempts: number;
  max_attempts: number;
  /** HTTP status of the last attempt; absent when no response arrived. */
  last_status?: number;
  last_error?: string;
  /** When a pending delivery is next tried. */
  next_attempt_at?: string;
  /** The delivery a human asked to send again. */
  redelivery_of?: string;
  created_at: string;
  updated_at: string;
  delivered_at?: string;
}

/*
 * A delivery's destination is a destination name or a push device id
 * ("psh_…"); its format is a WebhookFormat or "webpush"; its event is a
 * NotificationEvent, "test" or "digest" (held notifications sent together,
 * with no task).
 */
export interface WebhookDeliveryFilter {
  destination?: string;
  state?: WebhookDeliveryState;
  task_id?: string;
  /** Default 50, capped at 200. */
  limit?: number;
}

export interface Health {
  ok: boolean;
  herdr:
    | {
        ok?: boolean;
        version?: string;
        protocol?: number;
        session?: string;
        backend?: RuntimeBackend;
        error?: string;
        host?: HostBuild;
      }
    | boolean
    | string
    | null;
  db:
    | { ok?: boolean; path?: string; external_writes?: ExternalDBWrites | null }
    | boolean
    | string
    | null;
  version: string;
  /** The server's process id; only reported to a caller on the same host. */
  pid?: number;
}

export interface Template {
  id: string;
  project_id?: string;
  name: string;
  prompt: string;
  repo_path?: string;
  agent_kind?: string;
  /** Only applied when the task resolves to this template's agent_kind. */
  agent_model?: string;
  agent_effort?: string;
  /**
   * Claude account pin for new tasks: absent or "" leaves this layer unpinned,
   * "default" explicitly pins Default, and a named id pins that account. Only
   * applies on a Claude account (agent_kind "claude", or "opencode" with a
   * claude-agent/<model> model); applied when the task resolves to this
   * template's agent_kind and no explicit task account wins. Responses omit an
   * unset pin. A removed named account refuses new tasks.
   */
  agent_account?: string;
  worktree: boolean;
  /** Permission mode for new tasks; absent or "" inherits the project's. */
  permission_mode?: PermissionMode | "";
  created_at: string;
  updated_at: string;
}

/* ── Archived named agents, skills and memories ─────────────────────────── */

/** Names the archived agent an older task or issue event was with. */
export interface ProfileSummary {
  id: string;
  name: string;
  role: string;
  emoji: string;
  accent: string;
}

/** A delegated task as its parent's detail view lists it. */
export interface SubtaskSummary {
  id: string;
  key: string;
  title: string;
  status: TaskStatus;
  agent_kind: string;
  /** Sibling subtask this one waits for. */
  depends_on?: string;
  profile?: ProfileSummary;
  /**
   * The sub-issue this subtask works on. Its outcome goes to the parent's
   * agent by itself. Only on the parent's detail view.
   */
  issue?: IssueRef;
  /** When this subtask's outcome was last sent to the parent's agent. */
  handed_back_at?: string;
}

export interface ProfileStats {
  total: number;
  /** starting + running + waiting */
  active: number;
  /** needs_input + review — a human is needed. */
  needs_input: number;
  done: number;
  failed: number;
  /** Sum of task cost over every attempt; a resumed run counts only its increase over the attempt before it. */
  cost_usd: number;
  last_activity_at?: string;
}

/**
 * A named agent of Work, archived since agents belong to Agent mode. It can
 * be read, not changed or used: what ran with one keeps its settings itself
 * (KeptSettings).
 */
export interface AgentProfile {
  id: string;
  project_id?: string;
  name: string;
  role: string;
  instructions: string;
  emoji: string;
  accent: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  agent_account?: string;
  repo_path?: string;
  worktree: boolean;
  platform_core?: boolean;
  autocompact_tokens?: number;
  permission_mode?: PermissionMode | "";
  rubric_id?: string;
  archived: boolean;
  created_at: string;
  updated_at: string;
  /** Active attached skills, stable (name, id) order. */
  skill_ids: string[];
  /** Its own active memories. */
  memory_ids: string[];
  /** Present on list/detail responses. */
  stats?: ProfileStats;
  /** Detail endpoint only. */
  skills?: Skill[];
  /** Detail endpoint only: its own active memories. */
  memories?: Memory[];
}

/**
 * What a named agent gave to a schedule, a trigger or a task before named
 * agents left Work, copied as it was. It counts where the agent did: after
 * the request and the template, before the project's defaults.
 */
export interface KeptSettings {
  /** The agent's name, and the archived row the settings came from. */
  name: string;
  agent_id?: string;
  role?: string;
  instructions?: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  agent_account?: string;
  repo_path?: string;
  worktree: boolean;
  platform_core: boolean;
  autocompact_tokens?: number;
  /** The agent's own mode; absent when it had none. */
  permission_mode?: PermissionMode;
  rubric_id?: string;
  skill_ids: string[];
  memory_ids: string[];
}

/**
 * Why the upgrade that archived the named agents switched a schedule or
 * trigger off: the one it used was already archived, was gone, or belonged to
 * another project. Switching it on clears the reason.
 */
export type PausedReason = "agent_archived" | "agent_missing" | "agent_other_project";

/** What that upgrade did in this project. */
export interface ArchivedAgents {
  count: number;
  /** Absent when it archived none. */
  archived_at?: string;
  /** Schedules and triggers that run with kept settings. */
  kept: number;
  /** Those it switched off that nobody switched on again. */
  paused: number;
}

export interface Skill {
  id: string;
  project_id?: string;
  name: string;
  description: string;
  when_to_use: string;
  instructions: string;
  tags: string[];
  /** Heading it is listed under in the library and the pickers; "" = ungrouped. */
  group: string;
  /** Stable key for a skill seeded into every project. */
  builtin_key?: string;
  /** Seed version recorded when the built-in was created. */
  builtin_version?: number;
  /** The GitHub source the skill was loaded from (GET /api/skill-sources). */
  source_id?: string;
  /** Folder holding its SKILL.md, relative to the repository root. */
  source_path?: string;
  /**
   * Supporting files (scripts, references) loaded with a GitHub skill. A task
   * using it finds them under .delta-agent-artifacts/skill-files/<id>/.
   */
  file_count?: number;
  archived: boolean;
  created_at: string;
  updated_at: string;
}

/** One supporting file of a GitHub skill (GET /api/skills/{id}/files). No bytes. */
export interface SkillFile {
  /** Relative to the skill's folder, slash separated. */
  path: string;
  executable: boolean;
  size: number;
  sha256: string;
}

/** One supporting file for the viewer (GET /api/skills/{id}/file?path=). */
export interface SkillFileView extends SkillFile {
  /** Last element of path. */
  name: string;
  /** Sniffed or extension-derived type, without parameters. */
  media_type: string;
  /** False for binary or non-UTF-8 files, which the viewer does not open. */
  text: boolean;
  content: string;
  /** Set when content holds only the first 1 MiB. */
  truncated?: boolean;
}

/** A GitHub repository (optionally a ref and a folder) skills were loaded from. */
export interface SkillSource {
  id: string;
  project_id: string;
  owner: string;
  repo: string;
  /** Branch, tag or commit asked for; "" = the default branch. */
  ref: string;
  /** Folder the scan was narrowed to; "" = the whole repository. */
  path: string;
  /** GitHub page of the repository, ref and folder. */
  url: string;
  /** Commit the skills were last read from. */
  commit_sha: string;
  created_at: string;
  updated_at: string;
  pulled_at: string;
  skill_count: number;
}

/** One skill a repository scan found. */
export interface SkillRepoEntry {
  path: string;
  name: string;
  description: string;
  when_to_use: string;
  preview: string;
  instructions_chars: number;
  /**
   * Supporting files beside SKILL.md and their total size. They are loaded with
   * the skill up to 200 files, 1 MiB each and 4 MiB together.
   */
  files: number;
  file_bytes: number;
  /** The project's skill already loaded from this folder. */
  skill_id?: string;
}

export interface SkillRepoScan {
  repo: { owner: string; repo: string; ref: string; path: string };
  url: string;
  commit_sha: string;
  source?: SkillSource;
  skills: SkillRepoEntry[];
  truncated: boolean;
  skipped: number;
}

export interface SkillRepoImport {
  source: SkillSource;
  skills: Skill[];
  created: number;
  updated: number;
  /** Supporting files left out: over the size caps or unreadable. */
  omitted_files: number;
}

export interface SkillSourcePull {
  source: SkillSource;
  updated: string[];
  unchanged: number;
  missing: string[];
  available: SkillRepoEntry[];
  /** Supporting files left out: over the size caps or unreadable. */
  omitted_files: number;
}

export type SlashSkillSource = "library" | "claude" | "codex" | "opencode" | "agy";

/**
 * One entry of a task's slash menu (GET /api/tasks/{id}/skills): a skill or
 * command an agent CLI loads from disk, or a skill from the project library.
 */
export interface SlashSkill {
  /** What follows the slash. Claude plugin entries are plugin:name. */
  name: string;
  description: string;
  kind: "skill" | "command";
  source: SlashSkillSource;
  /** project, user, plugin or system on disk; library for a library skill. */
  scope: "project" | "user" | "plugin" | "system" | "library";
  /** The CLIs that load it by themselves. */
  agents: string[];
  /** The task's own agent loads it; anything else is handed over as a file. */
  native: boolean;
  /** Folder it was found in, for display ("~/.claude/skills"). */
  location: string;
  /** Absolute file on disk; absent for a library skill. */
  path?: string;
  /** The library skill's id. */
  skill_id?: string;
}

/** "profile": of an archived named agent. No new memory gets that scope. */
export type MemoryScope = "global" | "profile" | "repo";
export type MemorySource = "user" | "manual" | "learned";

export interface Memory {
  id: string;
  project_id?: string;
  content: string;
  category: string;
  /** 1..5 */
  importance: number;
  pinned: boolean;
  tags: string[];
  when_to_use: string;
  scope: MemoryScope;
  /** The archived agent of a memory with scope profile. */
  profile_id?: string;
  /** Required when scope = repo. */
  repo_path?: string;
  source: MemorySource;
  archived: boolean;
  created_at: string;
  updated_at: string;
}

export interface SkillInput {
  name: string;
  description?: string;
  when_to_use?: string;
  instructions?: string;
  tags?: string[];
  group?: string;
  archived?: boolean;
}

export interface MemoryInput {
  content: string;
  category?: string;
  importance?: number;
  pinned?: boolean;
  tags?: string[];
  when_to_use?: string;
  /** On PATCH, "global" or "repo" moves an archived agent's memory to the project. */
  scope?: MemoryScope;
  repo_path?: string;
  source?: MemorySource;
  archived?: boolean;
}

export interface MemoryFilters {
  scope?: MemoryScope | "";
  profile_id?: string;
  repo?: string;
  category?: string;
  q?: string;
  pinned?: boolean;
  include_archived?: boolean;
}

/* ── Rubrics (definition of done) ───────────────────────────────────────── */

export type RubricState = "open" | "pass";

export interface Rubric {
  id: string;
  project_id?: string;
  name: string;
  description: string;
  criteria: string[];
  /** Project check bound to each criterion, aligned with `criteria` ("" = none). */
  check_ids?: string[];
  archived: boolean;
  created_at: string;
  updated_at: string;
  /** Schedules and triggers whose kept settings name this rubric; list responses only. */
  used_by?: number;
}

export interface RubricCheck {
  position: number;
  state: RubricState;
  note: string;
  updated_at?: string;
}

export interface RubricInput {
  name: string;
  description?: string;
  criteria: string[];
  /** Aligned with `criteria`; [] unbinds every criterion. */
  check_ids?: string[];
  archived?: boolean;
}

/* ── Checks (project commands run when a turn settles) ──────────────────── */

/**
 * A project's auto-answer rule: a recognised permission dialog whose request
 * it allows in full is answered with its allow-once option, without a person.
 */
export interface DialogRule {
  id: string;
  project_id: string;
  kind: "command" | "edit" | "fetch" | "tool";
  /**
   * exact or prefix for a command, path (a glob) for an edit, domain (a host
   * or `*.domain`) for a fetch, server (`server` or `server/tool-glob`) for a
   * tool.
   */
  match: "exact" | "prefix" | "path" | "domain" | "server";
  pattern: string;
  note?: string;
  enabled: boolean;
  /** Dialogs it answered. */
  uses: number;
  last_used_at?: string;
  created_at: string;
  updated_at: string;
}

export interface DialogRuleInput {
  kind?: DialogRule["kind"];
  match?: DialogRule["match"];
  pattern?: string;
  note?: string;
  enabled?: boolean;
}

export interface Check {
  id: string;
  project_id: string;
  name: string;
  command: string;
  timeout_seconds: number;
  enabled: boolean;
  /** Runs automatically each time a task of the project settles into review. */
  run_on_review: boolean;
  created_at: string;
  updated_at: string;
}

export interface CheckInput {
  name?: string;
  command?: string;
  timeout_seconds?: number;
  enabled?: boolean;
  run_on_review?: boolean;
}

export type CheckRunStatus =
  | "queued"
  | "running"
  | "passed"
  | "failed"
  | "timeout"
  | "error"
  | "cancelled";

export interface CheckRun {
  id: string;
  task_id: string;
  run_id?: string;
  check_id: string;
  /** Snapshotted at queue time. */
  name: string;
  command: string;
  dir?: string;
  source: "review" | "manual";
  status: CheckRunStatus;
  /** The commit its folder was on, and what else was in it; absent when not known. */
  commit?: string;
  tree?: "clean" | "dirty" | "moved";
  exit_code?: number;
  /** Last 64 KiB of combined stdout and stderr, ANSI stripped. */
  output?: string;
  output_truncated?: boolean;
  reason?: string;
  duration_ms?: number;
  created_at: string;
  started_at?: string;
  finished_at?: string;
}

export function checkPending(status: CheckRunStatus): boolean {
  return status === "queued" || status === "running";
}

export function checkFailing(status: CheckRunStatus): boolean {
  return status === "failed" || status === "timeout" || status === "error";
}

/* ── Connections and secrets ────────────────────────────────────────────── */

export type ConnectionKind = "mcp" | "api";
export type ConnectionTransport = "stdio" | "http" | "sse";

/**
 * Which projects a connection or shared secret reaches: every project (and
 * tasks filed under none), or only the listed ones.
 */
export type ShareScope = "all" | "projects";

/**
 * An instance-wide link to a third-party service. It reaches every project,
 * or only the projects it is shared with, and a project it reaches uses it
 * while enabled unless the project opted out. Credential values are
 * write-only: only their names come back.
 */
export interface Connection {
  id: string;
  /** [a-z][a-z0-9_-]{0,39}, unique; the MCP server name. */
  name: string;
  description: string;
  kind: ConnectionKind;
  /** MCP only. */
  transport?: ConnectionTransport;
  /** stdio MCP: the server command and its arguments. */
  command?: string;
  args?: string[];
  /** http/sse MCP endpoint, or an API base URL. */
  url?: string;
  /** Names of the stored env values, sorted. */
  env_keys: string[];
  /** Names of the stored header values (http/sse MCP). */
  header_keys: string[];
  enabled: boolean;
  /**
   * MCP only, default false: runs that load it call this server's tools
   * without asking first. Only the human sets it.
   */
  auto_approve_tools: boolean;
  /** Which projects it reaches; set in the global settings. */
  scope: ShareScope;
  /** The projects a scope of "projects" reaches, by id; empty for "all". */
  projects: string[];
  /** Projects that opted out. */
  disabled_projects: string[];
  /** Agent kinds that load it. */
  agents: string[];
  /** The stored values cannot be opened with this instance's key. */
  unreadable?: boolean;
  /**
   * The secrets key is locked (see SecretsKeyStatus), so the values cannot be
   * opened now and runs skip this connection. An edit is refused meanwhile.
   */
  locked?: boolean;
  /**
   * The catalogue template it was set up from (ConnectorTemplate.id); absent
   * for a custom connection. Provenance only: editing keeps it.
   */
  template?: string;
  created_at: string;
  updated_at: string;
}

/**
 * Create/update payload. On PATCH `env` and `headers` merge: a string sets
 * that key, null removes it, and a key left out keeps its stored value.
 */
export interface ConnectionInput {
  name?: string;
  description?: string;
  kind?: ConnectionKind;
  transport?: ConnectionTransport;
  command?: string;
  args?: string[];
  url?: string;
  env?: Record<string, string | null>;
  headers?: Record<string, string | null>;
  enabled?: boolean;
  /** MCP only; true on an api connection is rejected. */
  auto_approve_tools?: boolean;
  scope?: ShareScope;
  /** Replaces the list; only with scope "projects", which needs at least one. */
  projects?: string[];
}

/** How a catalogue field is entered. */
export type ConnectorFieldType = "secret" | "text" | "url" | "toggle" | "select";

/** One value a catalogue method asks the human for. */
export interface ConnectorField {
  key: string;
  label: string;
  label_msg?: ServerMessage;
  /**
   * secret: a credential, sealed and never shown again (it only ever lands in
   * env or header values); toggle: "true" or off; select: one of `options`.
   */
  type: ConnectorFieldType;
  required?: boolean;
  default?: string;
  /** An example value (a token's prefix, a host): not worded. */
  placeholder?: string;
  hint?: string;
  hint_msg?: ServerMessage;
  /** A regular expression a non-empty value must match. */
  pattern?: string;
  options?: { value: string; label: string; label_msg?: ServerMessage }[];
}

/**
 * A named value of a catalogue method (env variable, header or query
 * parameter). `value` may use {field} placeholders; the entry is left out
 * when a field it uses is empty or when the `when` toggle is off.
 */
export interface ConnectorEntry {
  name: string;
  value: string;
  when?: string;
}

/**
 * One way to connect a catalogue service: a connection template. A text a
 * person reads comes with its `_msg` (older servers omit it); show it
 * through serverText.
 */
export interface ConnectorMethod {
  id: string;
  label: string;
  label_msg?: ServerMessage;
  summary: string;
  summary_msg?: ServerMessage;
  recommended?: boolean;
  kind: ConnectionKind;
  transport?: ConnectionTransport;
  command?: string;
  args?: { value: string; when?: string }[];
  /** MCP endpoint or API base URL; may use {field} placeholders. */
  url?: string;
  query?: ConnectorEntry[];
  env?: ConnectorEntry[];
  headers?: ConnectorEntry[];
  /**
   * The connection's default description; may use {field} placeholders.
   * Stays English: agents read it.
   */
  description: string;
  fields: ConnectorField[];
  /** The setup guide; a link may use {field} placeholders of non-secret fields. */
  steps: { text: string; text_msg?: ServerMessage; url?: string }[];
  /** A remote server that signs in through the agent CLI when no credential is sent. */
  sign_in?: boolean;
  /** A program the agent's machine needs, such as npx. Not worded. */
  requires?: string;
  note?: string;
  note_msg?: ServerMessage;
  /** Agent kinds that load a connection made this way. */
  agents: string[];
}

/** A standard service with a guided setup. */
export interface ConnectorTemplate {
  id: string;
  name: string;
  /** Two-character monogram for the card's tile. */
  mark: string;
  /** One of the catalogue's categories: the filter value, always English. */
  category: string;
  category_msg?: ServerMessage;
  summary: string;
  summary_msg?: ServerMessage;
  about: string;
  about_msg?: ServerMessage;
  /** Default connection name. */
  connection_name: string;
  docs_url: string;
  methods: ConnectorMethod[];
}

export interface ConnectionCatalog {
  /** Display order of `templates`' categories. */
  categories: string[];
  templates: ConnectorTemplate[];
}

/**
 * Sets up a connection from a catalogue template. `values` are keyed by the
 * method's field keys; name and description default to the template's.
 */
export interface ConnectorSetup {
  /** Defaults to the recommended method. */
  method?: string;
  values?: Record<string, string>;
  name?: string;
  description?: string;
  enabled?: boolean;
  auto_approve_tools?: boolean;
  scope?: ShareScope;
  projects?: string[];
}

/**
 * A credential an agent fetches by name; the value is never returned. A
 * project secret belongs to `project_id`; a shared one (`shared`) is defined
 * in the global settings and reaches every project or only `projects`. A
 * project secret of the same name wins inside its project. A personal one
 * (`personal`) belongs to one person and reaches only their own tasks, in
 * every project or only `projects`; inside those tasks it wins over a
 * project or shared secret of the same name. It never appears in the
 * project or shared lists, only in GET /api/me/secrets.
 */
export interface Secret {
  id: string;
  /** Empty for a shared or personal secret. */
  project_id: string;
  shared: boolean;
  /** A person's own secret: only their tasks read it. */
  personal?: boolean;
  /** The account that owns a personal secret. */
  owner_user_id?: string;
  /** Shared and personal secrets only. */
  scope?: ShareScope;
  /** Shared and personal secrets with scope "projects" only. */
  projects?: string[];
  /** [A-Za-z_][A-Za-z0-9_]{0,63}, unique per project ignoring case. */
  name: string;
  description: string;
  /** Every task needs the human's consent before it may read the value. */
  always_ask: boolean;
  unreadable?: boolean;
  /** The secrets key is locked, so agents' reads wait (503 secrets_locked). */
  locked?: boolean;
  created_at: string;
  updated_at: string;
}

/**
 * A username and password (or token) for one container registry. The server
 * downloads a project's private devcontainer features with it, answering
 * that registry's own login challenge, and the engine pulls the project's
 * base images from that registry with it, for that pull only. It never
 * reaches an agent, the engine's arguments or an image. The password is
 * write-only and never returned. Shared like a connection: every project or
 * only `projects`.
 */
export interface RegistryLogin {
  id: string;
  /** Host, and port when it has one, in lower case: ghcr.io, registry.example.com:5000. */
  registry: string;
  username: string;
  scope: ShareScope;
  /** Scope "projects" only; empty for "all". */
  projects: string[];
  unreadable?: boolean;
  /** The secrets key is locked, so builds that need the login wait for it. */
  locked?: boolean;
  created_at: string;
  updated_at: string;
}

/**
 * A remote runner: another machine that runs agents for this server
 * (`delta-agent runner`). It connects out to the server with its own token,
 * which is shown once, when the runner is added or its token replaced.
 */
export interface Runner {
  id: string;
  name: string;
  /** Tasks holding a slot on it at once; 0 follows the queue's max_concurrent. */
  max_concurrent: number;
  /** What the runner said about itself when it last connected. */
  hostname?: string;
  os?: string;
  version?: string;
  backend?: string;
  agents: string[];
  /** Live: the runner's connection is up now. */
  connected: boolean;
  connected_at?: string;
  last_seen_at?: string;
  /** The address its agents reach Platform at, its home and data folder. */
  server_url?: string;
  home?: string;
  data_dir?: string;
  /** A connected runner runs another version than the server. */
  version_mismatch?: boolean;
  /** Whether it can start a project's sandbox; absent while it has not said. */
  sandbox?: RunnerSandbox;
  /** The words a runner pool asks for ("gpu", "macos"): lowercase, sorted. */
  labels: string[];
  /** An admin marked it as their own machine: only such a runner gets a Claude token that is still stored. */
  own_machine: boolean;
  /** Its tasks holding a queue slot now, and its tasks that have not ended. */
  active: number;
  tasks: number;
  created_at: string;
  updated_at: string;
}

/** The container engine that carries out the sandbox on a runner, or what is missing. */
export interface RunnerSandbox {
  engine?: string;
  problem?: "containers_off" | "old_runner" | "no_engine";
  /** What the runner said about its missing engine. */
  detail?: string;
  /** bubblewrap works there, which a runner does not use yet. */
  bubblewrap?: boolean;
}

/** A runner with its token and start command, returned once. */
export interface RunnerToken {
  runner: Runner;
  token: string;
  /** Starts the runner on its machine; the token goes in its environment. */
  command: string;
}

export interface RunnerInput {
  name?: string;
  max_concurrent?: number;
  /**
   * Replaces the runner's labels. Each is lowercase letters, digits, '.',
   * '_' or '-', starting with a letter or digit, at most 32 characters; at
   * most 16. The server lowercases, dedupes and sorts them.
   */
  labels?: string[];
  /** The runner is the admin's own machine. */
  own_machine?: boolean;
}

/** Create or update a registry login. On update an absent password keeps the stored one. */
export interface RegistryLoginInput {
  registry?: string;
  username?: string;
  password?: string;
  scope?: ShareScope;
  projects?: string[];
}

/**
 * The key that seals connection and secret values. With `[server]
 * token_sha256` it is stored locked with the operator's token and with each
 * admin's password (a key slot), and opens on the human's first request
 * after a start, or when an admin signs in or unlocks it with their
 * password. With user accounts and no token_sha256 it is locked with
 * admins' passwords alone (`passwords_only`), from the first admin password
 * the server sees. A passkey of an admin that supports the WebAuthn PRF
 * extension opens a locked key too, with a slot of its own. `protected`
 * means nothing on disk opens it, so an agent reading the state directory
 * cannot open a value.
 */
export interface SecretsKeyStatus {
  /** "none" (nothing sealed yet), "plain", "locked" or "open". */
  state: "none" | "plain" | "locked" | "open";
  protected: boolean;
  /** How many admins' passwords open the key; absent or 0 when none does. */
  slots?: number;
  /** How many admins' passkeys open the key; absent or 0 when none does. */
  passkey_slots?: number;
  /** The caller's own account password opens the key (unlockSecretsKey). */
  own_slot?: boolean;
  /** The host names at which a passkey of the caller opens the key. */
  own_passkey_hosts?: string[];
  /**
   * Only admins' passwords and passkeys open the key, or will once a
   * password locks it: no operator token does, so losing them all loses
   * every value.
   */
  passwords_only?: boolean;
  /**
   * The caller's password locks the key now, or lets it open the key too
   * (unlockSecretsKey).
   */
  lockable?: boolean;
  /** What to do about an unprotected or locked key. */
  note?: string;
  note_msg?: ServerMessage;
}

/**
 * Create/update payload of a personal secret. On PATCH an absent `value`
 * keeps the stored one. It is never "ask first": `always_ask` is refused.
 */
export interface PersonalSecretInput {
  name?: string;
  description?: string;
  value?: string;
  scope?: ShareScope;
  /** Replaces the list, with scope "projects". */
  projects?: string[];
}

/** Create/update payload. On PATCH a `value` replaces the stored one. */
export interface SecretInput {
  name?: string;
  description?: string;
  value?: string;
  always_ask?: boolean;
  /** On create: a shared secret instead of one of the current project. */
  shared?: boolean;
  /** Shared secrets only. */
  scope?: ShareScope;
  /** Shared secrets only; replaces the list, with scope "projects". */
  projects?: string[];
}

/** A project's secrets page: its own secrets and the shared ones reaching it. */
export interface ProjectSecrets {
  secrets: Secret[];
  /** Shared secrets that reach the project, overridden ones included. */
  shared: Secret[];
}

export type SecretRequestStatus = "pending" | "approved" | "denied" | "revoked";

/** An agent asking the human to use an always-ask secret. */
export interface SecretRequest {
  id: string;
  project_id: string;
  task_id: string;
  run_id?: string;
  secret_id: string;
  /** Snapshot at request time. */
  secret_name: string;
  /** The agent's own words; untrusted text. */
  reason: string;
  status: SecretRequestStatus;
  created_at: string;
  decided_at?: string;
}

/**
 * What the run of a sandboxed task asks a person: a host nobody listed, a
 * push of its branch, a call of a connection's tool, or an API connection.
 * The host, tool, input, reason and doing are untrusted text.
 */
export interface SandboxQuestion {
  id: string;
  project_id: string;
  task_id: string;
  run_id: string;
  kind: "host" | "push" | "tool" | "connection";
  host?: string;
  port?: number;
  /** It leads to a private network, or with own_machine to the task's machine, at address. */
  private?: boolean;
  own_machine?: boolean;
  address?: string;
  branch?: string;
  /** A yes pushes this commit and no later one. */
  commit?: string;
  /** How many commits it adds; absent when unknown. */
  commits?: number;
  /** The connection that a tool or connection question is about. */
  connection_id?: string;
  connection?: string;
  tool?: string;
  /** What the agent wants to call the tool with, masked; input_cut says there was more. */
  input?: string;
  input_cut?: boolean;
  /** The agent's own words, for a push or a connection. */
  reason?: string;
  /** What the agent was busy with. */
  doing?: string;
  status: "pending" | "allowed" | "denied";
  scope?: "task" | "project";
  decided_by?: string;
  /** What went wrong with an allowed push. */
  outcome?: string;
  created_at: string;
  decided_at?: string;
  told_at?: string;
}

/** For this task, always in its project (not a push; by an admin), or no. */
export type SandboxAnswer = "task" | "project" | "no";

export type SecretAccessState = "available" | "ask" | "pending" | "approved" | "denied";

/**
 * One secret as a task sees it: its project's own, a shared one, or (in a
 * task of its owner) a personal one.
 */
export interface SecretAccess {
  id: string;
  name: string;
  description: string;
  always_ask: boolean;
  /** The task owner's personal secret; it wins over one of the same name. */
  personal?: boolean;
  access: SecretAccessState;
  request?: SecretRequest;
}

export interface SecretDecision {
  request: SecretRequest;
  /** The task's idle agent was told in its conversation. */
  notified: boolean;
}

/* ── Learnings (agent-proposed memories and skills) ─────────────────────── */

export type LearningKind = "memory" | "skill";
export type LearningStatus = "proposed" | "accepted" | "dismissed";

export interface Learning {
  id: string;
  project_id?: string;
  task_id: string;
  run_id: string;
  profile_id?: string;
  kind: LearningKind;
  title: string;
  summary?: string;
  content: string;
  category?: string;
  importance?: number;
  when_to_use?: string;
  /** The library group a skill proposal suggests; absent means ungrouped. */
  group?: string;
  tags: string[];
  status: LearningStatus;
  accepted_id?: string;
  created_at: string;
  updated_at: string;
}

export interface AcceptLearningResult {
  learning: Learning;
  memory?: Memory;
  skill?: Skill;
}

/* ── Artifacts (project-scoped HTML deliverables and images) ────────────── */

export type ArtifactType = "html" | "doc" | "slides" | "design" | "whiteboard" | "image";

export interface ArtifactSummary {
  id: string;
  project_id?: string;
  task_id?: string;
  key?: string;
  type: ArtifactType;
  title: string;
  description: string;
  /** The sniffed type of an image artifact (image/png, …); absent otherwise. */
  mime?: string;
  version: number;
  size_bytes: number;
  created_by: "user" | "agent" | string;
  created_at: string;
  updated_at: string;
}

/** An image attached to a brief: a display snapshot plus the id it is served by. */
export interface ImageRef {
  id: string;
  name: string;
  mime: string;
  size: number;
}

/** An uploaded image (POST /api/images). task_id is set once it is sent. */
export interface UploadedImage extends ImageRef {
  project_id?: string;
  task_id?: string;
  created_at: string;
}

/** An artifact referenced from a brief or message: a display snapshot plus the id. */
export interface ArtifactRef {
  id: string;
  title: string;
  type: ArtifactType | string;
  /** Set for an image artifact; picks the exported file's extension. */
  mime?: string;
}

export interface Artifact extends ArtifactSummary {
  run_id?: string;
  /** The document; empty for an image, whose bytes are at artifactRawUrl. */
  html: string;
  /** Who made the current version (absent when unknown), in which task and run. */
  version_by?: "user" | "agent" | string;
  version_task_id?: string;
  version_run_id?: string;
  version_at?: string;
  /** The earlier version a restore copied into the current one. */
  restored_from?: number;
}

/**
 * One version in an artifact's history, without its body. The first entry of
 * a history is the current version (current: true); the rest are kept
 * revisions, newest first.
 */
export interface ArtifactVersion {
  version: number;
  current?: boolean;
  type: ArtifactType;
  title: string;
  description: string;
  mime?: string;
  size_bytes: number;
  /** user or agent; absent when unknown (versions made before history was kept). */
  created_by?: "user" | "agent" | string;
  task_id?: string;
  run_id?: string;
  restored_from?: number;
  created_at: string;
  /** When the next version replaced it; absent for the current version. */
  replaced_at?: string;
}

export interface ArtifactHistory {
  artifact_id: string;
  revisions: ArtifactVersion[];
  /** History caps: oldest revisions are pruned past either. */
  max_revisions: number;
  max_revision_bytes: number;
}

/** One version with its body; an image's bytes are at artifactRevisionRawUrl. */
export interface ArtifactRevision extends ArtifactVersion {
  artifact_id: string;
  html: string;
}

export type ArtifactDiffMode = "source" | "text";

export interface ArtifactDiffLine {
  kind: "context" | "add" | "del";
  text: string;
  /** The line was longer than the diff shows. */
  cut?: boolean;
}

export interface ArtifactDiffHunk {
  from_start: number;
  from_lines: number;
  to_start: number;
  to_lines: number;
  lines: ArtifactDiffLine[];
}

/** A line diff between two versions. Show it as text; never render it as HTML. */
export interface ArtifactDiff {
  artifact_id: string;
  from: ArtifactVersion;
  to: ArtifactVersion;
  mode: ArtifactDiffMode;
  /** Either side is an image: no line diff; identical compares the bytes. */
  binary?: boolean;
  changes: { field: "type" | "title" | "description" | string; from: string; to: string }[];
  identical: boolean;
  /** Past the diff limits; reason names the limit and hunks is empty. */
  too_large: boolean;
  reason?: string;
  from_lines: number;
  to_lines: number;
  added: number;
  removed: number;
  hunks: ArtifactDiffHunk[];
  /** Later hunks were left out to keep the response small. */
  truncated?: boolean;
}

export interface ArtifactInput {
  title?: string;
  description?: string;
  type?: ArtifactType;
  html?: string;
  /** An upload from uploadImage whose bytes become the image; implies type image. */
  image_id?: string;
  task_id?: string;
}

export interface ArtifactFilters {
  type?: ArtifactType | "";
  q?: string;
  limit?: number;
  /** Overrides the active project, e.g. for a task that belongs to another one. */
  project_id?: string;
}

/* ── Schedules (recurring work) ─────────────────────────────────────────── */

export interface Schedule {
  id: string;
  project_id?: string;
  name: string;
  prompt: string;
  template_id?: string;
  /** Effective default (explicit > template > kept settings). */
  repo_path?: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  // No agent_account: each run inherits it from the template, then the kept
  // settings, when its agent_kind matches.
  /** The settings of the named agent it ran with; absent without one. */
  kept_settings?: KeptSettings;
  /** Why the upgrade switched it off; switching it on clears the reason. */
  paused_reason?: PausedReason;
  /**
   * Always set: resolved when saved (explicit > template > kept settings > the
   * project's unattended_permission_mode), so every occurrence runs it.
   */
  permission_mode: PermissionMode;
  worktree: boolean;
  /** "interval" repeats every interval_minutes; "calendar" runs at times on weekdays. */
  kind: ScheduleKind;
  /** >= 1 for an interval schedule; 0 for a calendar schedule. */
  interval_minutes: number;
  /** Calendar only: "HH:MM" (24-hour) local times, sorted and unique. */
  times?: string[];
  /** Calendar only: "mon".."sun", Monday first. */
  weekdays?: ScheduleWeekday[];
  /** Calendar only: the IANA zone the times are read in. */
  timezone?: string;
  /** What happens to occurrences the server could not run on time. */
  missed_run: ScheduleMissedRun;
  enabled: boolean;
  /** Missing/empty means due immediately. */
  next_run_at?: string;
  last_run_at?: string;
  /** Most recently created task. */
  last_task_id?: string;
  /**
   * The current skip streak: due runs skipped in a row because
   * `blocked_by_task_id` was still live. 0 without a streak; the scheduler
   * clears it when the schedule creates a task again.
   */
  skipped_count: number;
  /** Due time of the streak's first skipped run. */
  skipped_since?: string;
  /** The live task the runs were skipped for. */
  blocked_by_task_id?: string;
  /** When the schedule_blocked alert went out for this streak. */
  skip_alerted_at?: string;
  /** That task's status when the schedule was read; empty once it is gone. */
  blocked_by_status?: TaskStatus;
  created_at: string;
  updated_at: string;
}

export interface ScheduleInput {
  name: string;
  prompt: string;
  /**
   * On PATCH, removes everything kept from a named agent; the schedule's own
   * agent, model, effort, worktree and permission mode stay.
   */
  drop_kept_settings?: boolean;
  template_id?: string;
  repo_path?: string;
  agent_kind?: string;
  /** "" clears. Requires agent_kind. */
  agent_model?: string;
  agent_effort?: string;
  /**
   * A PermissionMode id. On create, omitted or "" is resolved by the server
   * (template, then the project's unattended default); on
   * update, omitted keeps the stored value and "" resolves it again.
   */
  permission_mode?: string;
  worktree?: boolean;
  /** Defaults to "interval". */
  kind?: ScheduleKind;
  /** Required (>= 1) for an interval schedule; omit for a calendar. */
  interval_minutes?: number;
  /** Required for a calendar: one or more "HH:MM". */
  times?: string[];
  /** Calendar: empty or omitted means every day. */
  weekdays?: ScheduleWeekday[];
  /** Calendar: empty or omitted means the server's zone. */
  timezone?: string;
  /** Defaults to "skip". */
  missed_run?: ScheduleMissedRun;
  enabled?: boolean;
}

export type ScheduleKind = "interval" | "calendar";
export type ScheduleMissedRun = "skip" | "run_once";
export type ScheduleWeekday = "mon" | "tue" | "wed" | "thu" | "fri" | "sat" | "sun";

/** Cadence fields to preview; schedule_id applies them to a saved schedule. */
export interface SchedulePreviewInput {
  schedule_id?: string;
  kind?: ScheduleKind;
  interval_minutes?: number;
  times?: string[];
  weekdays?: ScheduleWeekday[];
  timezone?: string;
  missed_run?: ScheduleMissedRun;
  /** 1..10, default 3. */
  count?: number;
}

/** The normalized cadence and its next runs, by the scheduler's own rules. */
export interface SchedulePreview {
  kind: ScheduleKind;
  interval_minutes?: number;
  times?: string[];
  weekdays?: ScheduleWeekday[];
  /** Calendar: the effective zone, the server's when none was sent. */
  timezone?: string;
  missed_run: ScheduleMissedRun;
  next_runs: string[];
}

/* ── Triggers (inbound calls) ───────────────────────────────────────────── */

/** What a call does: start a task (the default) or file a triage issue. */
export type TriggerAction = "task" | "issue";

export interface Trigger {
  id: string;
  project_id?: string;
  name: string;
  /** What a call does: start a task, or file a triage issue. Always sent. */
  action: TriggerAction;
  /** Task brief; {{payload.path.to.field}} placeholders are filled per call. */
  prompt: string;
  template_id?: string;
  /** Effective default (explicit > template > kept settings). */
  repo_path?: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  // No agent_account: inherited like a schedule's.
  /** As on a schedule. */
  kept_settings?: KeptSettings;
  paused_reason?: PausedReason;
  /** Always set: resolved when saved, like a schedule's. */
  permission_mode: PermissionMode;
  worktree: boolean;
  enabled: boolean;
  /**
   * Skip a call while the last task it created is queued or active; with
   * action "issue", while the last issue it filed is still in triage.
   */
  skip_while_active: boolean;
  /** Skip a call sooner than this after the last one that created work; 0 = off. */
  min_interval_seconds: number;
  last_fired_at?: string;
  last_task_id?: string;
  /** With action "issue": the issue it filed last. */
  last_issue_id?: string;
  /** That issue's current identifier ("ABC-7"); absent once it is deleted. */
  last_issue_identifier?: string;
  /** Calls that created a task, or with action "issue" filed an issue. */
  fire_count: number;
  created_at: string;
  updated_at: string;
}

/** Create and rotate return the secret once; it cannot be read back. */
export interface TriggerWithSecret extends Trigger {
  secret: string;
}

export interface TriggerInput {
  name: string;
  prompt: string;
  action?: TriggerAction;
  /** As ScheduleInput.drop_kept_settings. */
  drop_kept_settings?: boolean;
  template_id?: string;
  repo_path?: string;
  agent_kind?: string;
  /** "" clears. Requires agent_kind. */
  agent_model?: string;
  agent_effort?: string;
  /** As ScheduleInput.permission_mode. */
  permission_mode?: string;
  worktree?: boolean;
  enabled?: boolean;
  skip_while_active?: boolean;
  min_interval_seconds?: number;
}

export type TriggerFireStatus = "created" | "duplicate" | "skipped";
/** "paused": Platform (or the trigger's project) is paused; see /api/pause. */
export type TriggerSkipReason = "disabled" | "active" | "min_interval" | "paused";

/** Outcome of POST /api/triggers/{id}/fire (and the base of run). */
export interface TriggerFireResult {
  status: TriggerFireStatus;
  trigger_id: string;
  /** Set when status is created or duplicate. */
  task_id?: string;
  task_url?: string;
  /** Set instead of task_id when the trigger's action is "issue" (created or duplicate). */
  issue_id?: string;
  /** With action "issue" and status created, e.g. "ABC-7". */
  issue_identifier?: string;
  /** Set when status is skipped. */
  reason?: TriggerSkipReason;
  message?: string;
  /** reason "active": the task still occupying the trigger. */
  active_task_id?: string;
  /** reason "active" with action "issue": the issue still waiting in triage. */
  active_issue_id?: string;
  /** reason "min_interval": seconds until a call can create work. */
  retry_after_seconds?: number;
}

export interface TriggerRunResult extends TriggerFireResult {
  trigger: Trigger;
  task?: Task;
}

/** Fire-now payload: a JSON value, or plain text. */
export type TriggerRunInput = { payload?: unknown; text?: never } | { text: string; payload?: never };

export type DiffFileStatus =
  | "added"
  | "modified"
  | "deleted"
  | "renamed"
  | "copied"
  | "typechange"
  | "untracked"
  | "conflicted";

export interface DiffFile {
  path: string;
  status: DiffFileStatus | string;
  additions: number;
  deletions: number;
  /** Binary or too large to inline; no patch content is included. */
  binary: boolean;
  /**
   * Snapshot mode: one of this task's own file tool calls (edit, write,
   * patch) named the path. Only meaningful when DiffResult.attributed.
   */
  touched?: boolean;
}

export type DiffMode = "worktree" | "snapshot" | "commits";

export interface DiffResult {
  /**
   * worktree: the isolated worktree against its base commit. snapshot: the
   * shared checkout against the snapshot taken when the task first started,
   * so it also holds other tasks' and the human's edits since then. commits:
   * one commit against another. Absent on older servers, which only had
   * worktree diffs.
   */
  mode?: DiffMode;
  /** Worktree base commit; empty in snapshot mode. */
  base_commit: string;
  /** Snapshot mode: the base tree id. */
  base_tree?: string;
  /** Snapshot mode: when the base snapshot was taken. */
  base_at?: string;
  branch: string;
  /** The worktree, or in snapshot mode the repository root. */
  worktree_path: string;
  files: DiffFile[];
  /** Unified diff, capped at ~2 MiB. */
  patch: string;
  truncated?: boolean;
  /** Snapshot mode: files carry `touched` marks from the task's tool calls. */
  attributed?: boolean;
}

/**
 * A forge CLI or a server-side API connection. Forgejo uses gitea.
 */
export type RequestProvider = "github" | "gitlab" | "azure-devops" | "gitea" | "bitbucket";

export interface RequestProviderInfo {
  provider: RequestProvider;
  label: string;
  /** "pull request" or "merge request". */
  noun: string;
  /** Empty for connection-backed providers. */
  cli: string;
  /**
   * CLI on the repository machine or a matching project API connection.
   * Credentials are checked when opening.
   */
  installed: boolean;
}

/** GET /api/tasks/{id}/pr: what opening a request would use. Read-only. */
export interface RequestDestination {
  remote?: string;
  /** Source forge repository, even when pushing to a filesystem mirror. */
  remote_url?: string;
  /** Resolved push address without credentials. */
  push_url?: string;
  /** Opaque confirmation of the exact push address on the repository machine. */
  push_id?: string;
  target_remote?: string;
  target_url?: string;
}

export interface PullRequestTarget extends RequestDestination {
  /** Why no remote could be chosen; opening would fail with no_remote. */
  remote_error?: string;
  /** The provider the remote's host names; absent for a self-hosted forge. */
  detected?: RequestProvider;
  providers: RequestProviderInfo[];
}

export interface PullRequestResult {
  url: string;
  provider: RequestProvider;
  remote: string;
  branch: string;
  base_branch?: string;
  /** A request for this branch was already open; the push updated it. */
  existing?: boolean;
}

export { providerOfRequestURL } from "./requestProvider";

export interface MergeResult {
  merged: boolean;
  branch: string;
  base_branch: string;
  /** The base branch's tip afterwards. */
  commit?: string;
  /**
   * How it merged: "checkout" in the worktree that has the base checked out,
   * "ref" without a checkout (the base is checked out nowhere, so no working
   * tree changed), "none" when the branch was already merged.
   */
  method?: "checkout" | "ref" | "none";
  /** The worktree merged in (method "checkout"). */
  checkout?: string;
  already_merged?: boolean;
}

/* ---------- branches ---------- */

/** Where a branch (or a detached HEAD) is checked out. */
export interface BranchCheckout {
  path: string;
  /** The repository's main checkout; cleanup never removes it. */
  main?: boolean;
  /** A worktree under Platform's worktree root. */
  platform?: boolean;
  /** Registered with git but the directory is gone; cleanup drops the registration. */
  missing?: boolean;
  /** Has uncommitted (or untracked) changes. */
  dirty?: boolean;
  locked?: boolean;
  status_unknown?: boolean;
}

/** A task that worked on a branch: in its own worktree, or in the shared checkout. */
export interface BranchTask {
  id: string;
  title: string;
  status: TaskStatus;
  run_id: string;
  /** True for a worktree task, false for a shared-checkout task. */
  isolated: boolean;
  issue_id?: string;
}

/** One local branch, or a worktree on a detached HEAD (name ""). */
export interface GitBranch {
  name: string;
  head: string;
  subject?: string;
  committed_at?: string;
  /**
   * The base has the branch's work: every commit (ahead is 0), or their
   * changes after a squash or rebase merge (merged_by "patch", ahead > 0).
   * Uncommitted work is checkout.dirty.
   */
  merged: boolean;
  /** "ancestry": every commit is on the base; "patch": only their changes are. */
  merged_by?: "ancestry" | "patch";
  /** Commits on the branch the base lacks. */
  ahead: number;
  /** Commits on the base the branch lacks. */
  behind: number;
  upstream?: string;
  push_state?: "pushed" | "not_pushed" | "unknown";
  push_ref?: string;
  checkout?: BranchCheckout;
  /** Latest pull/merge request a task opened for the branch. */
  pr_url?: string;
  tasks: BranchTask[];
}

/** One repository of a project, named by its main checkout. */
export interface RepoBranches {
  path: string;
  /** The remote runner the repository is on; absent for this server. */
  runner_id?: string;
  /** That runner's name. */
  runner?: string;
  /** The branch every other one is compared with and merged into. */
  base: string;
  /** Detected when no base is asked for: origin/HEAD, main, master, then the checked-out branch. */
  default_base: string;
  base_head?: string;
  /** Branch checked out in the main checkout; "" when detached. */
  current: string;
  /**
   * The checkout a merge into `base` runs in (the main checkout first, then a
   * worktree that has `base` checked out). Absent when `base` is checked out
   * nowhere: the merge then writes the commit and moves only the ref.
   */
  base_checkout?: BranchCheckout;
  /** Every local branch, for a base picker. */
  local_branches: string[];
  /** Every other local branch and detached worktree; the base itself is not listed. */
  branches: GitBranch[];
  truncated?: boolean;
  /** Set (with branches empty) when the repository could not be read. */
  error?: string;
}

/** GET /api/branches */
export interface BranchReport {
  project_id: string;
  repos: RepoBranches[];
}

/** GET /api/tasks/{id}/branch */
export interface TaskBranch {
  /** The repository's main checkout. */
  repo: string;
  /** What the branch is compared with and merged into by default. */
  base: string;
  isolated: boolean;
  branch: GitBranch;
  /**
   * The checkout a merge into `base` runs in (the main checkout first, then a
   * worktree that has `base` checked out). Absent when `base` is checked out
   * nowhere: the merge then writes the commit and moves only the ref.
   */
  base_checkout?: BranchCheckout;
}

export interface BranchCleanupResult {
  worktree_removed: boolean;
  worktree_path?: string;
  branch_deleted: boolean;
  branch?: string;
  /** The deleted branch's tip: `git branch <name> <commit>` restores it until git gc. */
  deleted_head?: string;
}

/** One row of the branches view: a branch, or a detached worktree by its path. */
export interface BranchCleanupItem {
  /** The remote runner the repository is on; absent for this server. */
  runner_id?: string;
  repo: string;
  branch?: string;
  worktree?: string;
}

/** What "Clean up all" did with one item. */
export interface BranchCleanupOutcome {
  runner_id?: string;
  repo: string;
  branch?: string;
  worktree?: string;
  cleaned: boolean;
  worktree_removed: boolean;
  worktree_path?: string;
  branch_deleted: boolean;
  /** The deleted branch's tip: `git branch <name> <commit>` restores it until git gc. */
  deleted_head?: string;
  /** Why it was left alone, or what failed after part of it was removed. */
  reason?: string;
}

export interface BranchCleanupMergedResult {
  cleaned: number;
  skipped: number;
  /** One per distinct item, in the order sent. */
  items: BranchCleanupOutcome[];
}

export interface CleanupResult {
  /** False only when the worktree path was confirmed absent; inspection failures reject. */
  removed: boolean;
}

/* ---------- pull requests ---------- */

/** open, merged or closed; a draft is open with `draft` set. */
export type PullRequestState = "open" | "merged" | "closed";

/**
 * approved; changes_requested; review_required (reviewers are assigned or an
 * approval is required, and nobody has decided yet); none (no reviewer).
 */
export type PullRequestReview = "approved" | "changes_requested" | "review_required" | "none";

/** none: the request has no checks, pipeline or build policy. */
export type PullRequestCI = "success" | "failure" | "pending" | "none";

export interface PullRequestReviewer {
  name: string;
  state: "approved" | "changes_requested" | "commented" | "pending" | "declined";
  required?: boolean;
}

/**
 * The live state of one request, read through gh, glab or az. When the
 * provider could not be asked, `error` says why and only url, provider,
 * number and checked_at are set.
 */
export interface PullRequestStatus {
  url: string;
  provider: RequestProvider | "";
  number?: number;
  title?: string;
  state?: PullRequestState;
  draft?: boolean;
  author?: string;
  source_branch?: string;
  target_branch?: string;
  /** The repository source_branch is in, the request's last commit and its merge; not from Azure DevOps. */
  source_repo?: string;
  head_commit?: string;
  merged_at?: string;
  review?: PullRequestReview;
  reviewers?: PullRequestReviewer[];
  /** Comments and review-thread replies people wrote; never system notes. */
  comments: number;
  /** Review threads still open; absent when the provider does not say. */
  unresolved?: number;
  ci?: PullRequestCI;
  ci_url?: string;
  /** The request cannot merge cleanly into its target. */
  conflicts?: boolean;
  /** The Git host refuses to merge an open request until somebody acts. */
  blocked?: boolean;
  updated_at?: string;
  checked_at: string;
  error?: string;
  /** The remote runner whose CLI read the status (or failed to); absent for this server's. */
  runner?: string;
  error_code?:
    | "gh_missing"
    | "gh_unauthenticated"
    | "glab_missing"
    | "glab_unauthenticated"
    | "az_missing"
    | "az_unauthenticated"
    | "sign_in_no_answer"
    | "unsupported"
    | "failed";
}

/** GET /api/pull-requests/statuses; a URL no task recorded is left out. */
export interface PullRequestStatusReport {
  project_id: string;
  statuses: PullRequestStatus[];
}

/** One request a task recorded, with the tasks that recorded it. */
export interface PullRequestEntry {
  url: string;
  provider?: RequestProvider;
  number?: number;
  /** The checkout the task ran in, on runner_id when set. */
  repo: string;
  /** The remote runner the task ran on; its CLIs read the status. */
  runner_id?: string;
  branch?: string;
  base_branch?: string;
  /** When the newest run that recorded the request started. */
  recorded_at: string;
  tasks: BranchTask[];
  /** The status last read from the provider; absent until one was read. */
  status?: PullRequestStatus;
  /** The status is older than the refresh interval; read it again. */
  status_stale?: boolean;
}

/** GET /api/pull-requests */
export interface PullRequestReport {
  project_id: string;
  pull_requests: PullRequestEntry[];
}

export interface SearchMessageHit {
  task_id: string;
  run_id: string;
  message_id: string;
  seq: number;
  role: MessageRole;
  kind: MessageKind;
  /** Plain text with an ellipsis at truncation. Never HTML. */
  snippet: string;
  created_at: string;
}

/** One matching artifact, skill or memory. */
export interface SearchLibraryHit {
  id: string;
  /** Artifact title, skill name, or the start of the memory. */
  title: string;
  /** Plain text around the match with an ellipsis at truncation. Never HTML. */
  snippet: string;
  /** Artifact type (html, doc, slides, …). */
  type?: string;
  /** Memory category. */
  category?: string;
  updated_at: string;
}

export interface SearchResult {
  /** Compact task summaries (no context, prompt excerpt, no run). */
  tasks: TaskSummary[];
  messages: SearchMessageHit[];
  /** Absent from servers older than the library index. */
  artifacts?: SearchLibraryHit[];
  skills?: SearchLibraryHit[];
  memories?: SearchLibraryHit[];
}

export interface ConversationResponse {
  messages: Message[];
  cursor: number;
}

export interface TerminalSnapshot {
  text: string;
  source: string;
}

/** A pane's terminal size in character cells. */
export interface TerminalSize {
  rows: number;
  cols: number;
}

/** How hard a task is, as whoever asked for it says. */
export type TaskDifficulty = "small" | "normal" | "hard" | "very_hard";

/**
 * Asks Delta Agent to choose the subscription, model and effort of a new
 * task. `named` is what the person asked for themselves: it is used as it is.
 */
export interface TaskChoiceRequest {
  difficulty: TaskDifficulty;
  /** Why, in a few words (at most 300 characters). */
  reason: string;
  named?: {
    subscription?: UsagePlan;
    /** An exact id, a version's name ("Opus 5.6") or a family ("claude-opus"). */
    model?: string;
    effort?: string;
  };
}

/** What Delta Agent chose for a task, once, and the figures it rested on. */
export interface TaskChoice {
  difficulty: TaskDifficulty;
  reason: string;
  agent_kind: string;
  agent_account: string;
  agent_model: string;
  agent_effort: string;
  /** The model's name for people: "Opus 5.6". */
  model_label: string;
  subscription: UsagePlan;
  /** What the person asked for by name. */
  named: ("subscription" | "model" | "effort")[];
  /**
   * What was known of the subscription's room. "crowded": there is room, and
   * the open tasks are expected to use it. "full": the person named it, and
   * the queue holds the task.
   */
  headroom: "room" | "tight" | "unknown" | "crowded" | "api_key" | "extra_usage" | "full";
  /** The tightest limit that applies to the model; absent when unknown or billed by use. */
  limit?: TaskChoiceLimit;
  /** Tasks that were running or queued on the subscription. */
  open_tasks: number;
  chosen_at: string;
}

export interface TaskChoiceLimit {
  key: string;
  label: string;
  percent_left: number;
  resets_at?: string;
}

/** ApiError.details of 409 no_headroom: nothing was created. */
export interface NoHeadroomDetails {
  difficulty: TaskDifficulty;
  /** When the first subscription has room again; null when none said. */
  resets_at: string | null;
  /** Used up, the first to reset first. */
  subscriptions: { subscription: UsagePlan; label: string; resets_at: string | null }[];
}

export interface CreateTaskInput {
  title?: string;
  prompt: string;
  /** The selected project scopes the task and supplies its working directory. */
  project_id?: string;
  repo_path?: string;
  agent_kind?: string;
  /** Always applied when set; empty lets the template (same kind) or the CLI decide. */
  agent_model?: string;
  agent_effort?: string;
  /**
   * Claude account id. Absent inherits the template's, then a same-kind
   * parent's, else the default account; "" or "default" pins the default
   * account over both (and "" stores no account on a non-Claude kind). On a
   * template, "" defers while "default" is an explicit Default pin. A non-empty value is only
   * valid on a Claude account (claude, or opencode with a claude-agent/<model>
   * model); a pin naming a removed account is refused with 400 invalid_input
   * rather than falling back.
   */
  agent_account?: string;
  /**
   * Delta Agent chooses the four fields above, which must then be absent. 409
   * no_headroom (NoHeadroomDetails) and no_suitable_model create no task.
   */
  choose?: TaskChoiceRequest;
  /**
   * A PermissionMode id. Omitted or "" inherits: template, then parent
   * task, then the project's permission_mode.
   */
  permission_mode?: string;
  /**
   * Render the task with the Platform core (its replies guide and protocols
   * in the agent's system prompt or instructions). Omitted inherits the
   * parent task's, then [agents] platform_core.
   */
  platform_core?: boolean;
  /**
   * Claude, Codex and OpenCode: the compaction window, 100000 to 300000;
   * the agent compacts before its context reaches it. Omitted inherits the
   * parent's; 0 or none runs under [agents] autocompact_tokens (280000).
   */
  autocompact_tokens?: number;
  autostart?: boolean;
  worktree?: boolean;
  /**
   * The remote runner to run on. Leaving runner_id, runner_pool and
   * runner_labels all out follows the parent task, then the project; ""
   * pins this server's machine.
   */
  runner_id?: string;
  /**
   * Any connected runner carrying every label in runner_labels (any runner
   * when there are none) with a free slot; the queue places the task.
   */
  runner_pool?: boolean;
  runner_labels?: string[];
  /** A template fills any field the request leaves empty. */
  template_id?: string;
  skill_ids?: string[];
  /** Extra memories rendered first, ahead of the automatic ones. */
  memory_ids?: string[];
  /** Definition of done. */
  rubric_id?: string;
  parent_id?: string;
  depends_on?: string;
  /** Project artifacts the agent should read or update. */
  artifact_ids?: string[];
  /** Unclaimed images uploaded with uploadImage, attached to the brief. */
  image_ids?: string[];
  /** Files the task under an issue (its id or identifier). */
  issue_id?: string;
  /**
   * Continue this existing local branch instead of branching a new one: the
   * task runs in the worktree that has it checked out, or checks it out into
   * its own. Refused (409) while a task that is not done still has it.
   */
  start_branch?: string;
  /** Continue the worktree at this path, on a detached HEAD. */
  start_worktree?: string;
  /** Only in a project that runs its tasks in the sandbox. */
  sandbox?: SandboxInput;
}

/** The explicit picks a task's context snapshot was rendered from. */
export interface TaskContextInputs {
  skill_ids: string[];
  memory_ids: string[];
  /** On a task of a schedule or trigger with kept settings: those settings. */
  kept?: KeptSettings;
}

/**
 * PATCH /api/tasks/{id}. Absent fields keep their value. A queued task takes
 * every field; any other status takes `title` only.
 */
export interface UpdateTaskInput {
  title?: string;
  prompt?: string;
  /** "" takes the archived agent or the kept settings off; nothing else is accepted. */
  profile_id?: "";
  /** "" picks the kept settings' kind, else the configured default. */
  agent_kind?: string;
  /** "" is the CLI's default; absent keeps the choice while the kind stays. */
  agent_model?: string;
  agent_effort?: string;
  /**
   * Claude account id; "" or "default" is the default account (and "" stores
   * none on a non-Claude account). On a kind change or a move onto or off a
   * Claude account, absent inherits the template's pin, then the kept
   * settings', then a same-kind parent's account; an explicit value wins.
   */
  agent_account?: string;
  /** A PermissionMode id; omitted keeps the task's mode. */
  permission_mode?: string;
  /** "" removes the dependency. */
  depends_on?: string;
  autostart?: boolean;
  worktree?: boolean;
  /** Replace the explicit picks; the context is rendered again. */
  skill_ids?: string[];
  memory_ids?: string[];
  /** "" is the kept settings' rubric, else none. */
  rubric_id?: string;
  /** Only in a project that runs its tasks in the sandbox. */
  sandbox?: SandboxInput;
}

/**
 * Every named SSE frame the server sends (internal/events/bus.go plus the
 * stream's own `resync`). The union below derives from this list, and
 * useEventStream registers one EventSource listener per entry: a named frame
 * reaches only a listener of its own name, so a type missing here is dropped.
 * The handshake `ready` only seeds the reconnect cursor.
 * internal/api/stream_types_test.go fails when this list and the Go constants
 * disagree; the test parses this declaration, so keep its shape.
 */
export const SERVER_EVENT_TYPES = [
  "thread.updated",
  "task.created",
  "task.updated",
  "task.deleted",
  "queue.updated",
  "run.updated",
  "message.appended",
  "task.needs_input",
  /** A blocked task's new question: the in-tab alert's cue, once per question of a run. */
  "task.question",
  /** A task came into review or failed and that is news: the in-tab alert's cue, once per turn that said something. */
  "task.alert",
  "herdr.status",
  "learning.proposed",
  "learning.updated",
  "artifact.created",
  "artifact.updated",
  "agent_setup.updated",
  "check.updated",
  "issue.created",
  "issue.updated",
  "issue.deleted",
  "settings.updated",
  /** The release check status changed or the running version's notes were seen. */
  "updates.updated",
  "connection.updated",
  "secret.updated",
  "registry_login.updated",
  "agent_login.updated",
  /** A user account was created, changed or deleted. */
  "users.updated",
  /** A remote runner was added, changed, removed, connected or went away. */
  "runner.updated",
  "pause.updated",
  /** A run of the system checks finished: the dashboard's health summary changed. */
  "health.updated",
  /** Every contender of a bake-off settled: sent once, with bake_off_id and a contender's task_id. */
  "bake_off.ready",
  /** A schedule's turn in the reader's private thread ended or was skipped: thread_id, with seq its turn. */
  "agent_schedule.run",
  /** The reader's private thread waits for them after an automatic turn: thread_id. */
  "agent.waiting",
  "resync",
] as const;

export type ServerEventType = (typeof SERVER_EVENT_TYPES)[number];

export interface ServerEvent {
  type: ServerEventType;
  thread_id?: string;
  task_id?: string;
  /** Set on issue.* events. */
  issue_id?: string;
  /** Set on artifact.* events. */
  artifact_id?: string;
  /** Set on bake_off.* events. */
  bake_off_id?: string;
  seq?: number;
}

/** One row of the audit timeline. Issue activity carries issue_id. */
export interface TimelineEvent {
  id: number;
  task_id?: string;
  run_id?: string;
  issue_id?: string;
  type: string;
  payload: Record<string, unknown> | null;
  /** The person behind the event: a user's id, or "operator" for the shared token. */
  actor_id?: string;
  /** Their display name at the time. */
  actor_name?: string;
  created_at: string;
}

/* ── Issues: board, backlog and triage ──────────────────────────────────── */

export type IssueStatus =
  | "triage"
  | "deferred"
  | "backlog"
  | "todo"
  | "in_progress"
  | "in_review"
  | "done"
  | "cancelled";

/** 0 none, 1 urgent, 2 high, 3 medium, 4 low. */
export type IssuePriority = 0 | 1 | 2 | 3 | 4;

/** agent_thread: filed from a private Agent thread; the issue names no thread. */
export type IssueSource = "human" | "agent" | "trigger" | "tracker" | "agent_thread";

/** The compact issue shape embedded in tasks and relations. */
export interface IssueRef {
  id: string;
  identifier: string;
  title: string;
  status: IssueStatus;
  priority: IssuePriority;
}

/** One task linked to an issue. */
export interface IssueTaskSummary {
  id: string;
  title: string;
  status: TaskStatus;
  agent_kind: string;
  parent_id?: string;
  subtask_key?: string;
  profile?: ProfileSummary;
  created_at: string;
  updated_at: string;
}

export interface IssueTaskCounts {
  total: number;
  /** queued, starting, running, needs_input and waiting tasks. */
  active: number;
  needs_input: number;
  review: number;
  done: number;
  failed: number;
}

export interface Issue {
  id: string;
  project_id: string;
  /** Per project, never reused. */
  number: number;
  /** Prefix + "-" + number, e.g. "ABC-42". */
  identifier: string;
  title: string;
  /** Markdown; "" when empty. */
  description: string;
  status: IssueStatus;
  priority: IssuePriority;
  /** Plain text, case kept, unique case-insensitively. */
  labels: string[];
  /**
   * "" nobody, a user id ("usr_…"), or "me": the operator of an instance
   * without accounts. A signed-in person who assigns "me" stores their own
   * user id.
   */
  assignee: string;
  /** When assignee is a user account. */
  assignee_user?: PersonRef;
  /** A sub-issue's parent. */
  parent_id?: string;
  /** Ids of issues that must finish first. */
  blocked_by: string[];
  /** Manual rank; lower first. */
  sort_order: number;
  source: IssueSource;
  /** The task whose agent filed it. */
  source_task_id?: string;
  /** The trigger that filed it. */
  source_trigger_id?: string;
  created_at: string;
  updated_at: string;
  /** First time it reached in_progress. */
  started_at?: string;
  /** Set while done or cancelled. */
  completed_at?: string;
  /** Its copy in the project's external tracker. */
  external?: IssueExternal;
  /** Fields an agent changed that wait for the human's push to the tracker. */
  held_fields?: IssueHeldField[];
  tasks: IssueTaskCounts;
  /** Newest linked task; its status drives the row lamp. */
  latest_task?: IssueTaskSummary;
  sub_issues: { total: number; closed: number };
  /** Blockers that are not done or cancelled yet. */
  blocked_open?: number;
}

export interface IssueDetail extends Issue {
  parent?: IssueRef;
  /** Sub-issues in rank order. */
  children: IssueRef[];
  blocked_by_issues: IssueRef[];
  /** Issues this one blocks. */
  blocking: IssueRef[];
  /** Every linked task, newest first. */
  task_list: IssueTaskSummary[];
  source_task?: IssueTaskSummary;
  /** Activity, oldest first. */
  events: TimelineEvent[];
  /** Comments, oldest first; an issue.comment or issue.fix event names one by id. */
  comments: IssueComment[];
}

/** A comment written in Platform, or pulled from the project's tracker. */
export interface IssueComment {
  id: string;
  issue_id: string;
  source: "platform" | "tracker";
  /** The tracker user on a pulled comment. */
  author?: string;
  body: string;
  /** The task whose fix this comment records. */
  task_id?: string;
  /** Its copy in the tracker: set when pulled, or once a Platform comment was posted. */
  external?: { provider: IssueTrackerProvider; id: string; url?: string };
  pushed_at?: string;
  created_at: string;
  updated_at: string;
}

export type IssueLayout = "list" | "board";
export type IssueGroupBy = "status" | "priority" | "assignee" | "label" | "none";

export interface IssueViewFilters {
  status?: IssueStatus[];
  priority?: IssuePriority[];
  labels?: string[];
  assignee?: string[];
  q?: string;
  /** Include done and cancelled issues. */
  show_closed?: boolean;
}

/** A saved board/backlog view. */
export interface IssueView {
  id: string;
  project_id: string;
  name: string;
  layout: IssueLayout;
  group_by: IssueGroupBy;
  filters: IssueViewFilters;
  created_at: string;
  updated_at: string;
}

export interface IssueViewInput {
  name?: string;
  layout?: IssueLayout;
  group_by?: IssueGroupBy;
  filters?: IssueViewFilters;
}

export type IssueTrackerProvider = "github" | "gitlab" | "linear" | "jira";

/** A tracked field an agent's edit can hold back from the tracker. */
export type IssueHeldField = "title" | "description" | "labels" | "priority";

/** An issue's link to the project's external tracker. */
export interface IssueExternal {
  provider: IssueTrackerProvider;
  /** GitHub number, GitLab iid, Linear UUID or Jira numeric ID. */
  id: string;
  /** "#12" or "ENG-42". */
  key: string;
  url?: string;
  synced_at?: string;
}

/** A project's link to GitHub Issues, GitLab issues, Linear or Jira Cloud. */
export interface IssueTracker {
  project_id: string;
  provider: IssueTrackerProvider;
  /** GitHub owner/name, GitLab project path, Linear team key or Jira project key. */
  repo: string;
  /** Required Jira Cloud site or optional self-hosted GitHub/GitLab URL. */
  base_url?: string;
  /** Name of the secret holding the token (email:API_TOKEN for Jira); "" borrows the gh/glab login. */
  token_secret?: string;
  import: boolean;
  import_status: "triage" | "backlog" | "todo";
  export: boolean;
  enabled: boolean;
  cursor?: string;
  comment_cursor?: string;
  last_sync_at?: string;
  last_error?: string;
  created_at: string;
  updated_at: string;
}

export interface IssueTrackerView {
  project_id: string;
  tracker: IssueTracker | null;
  providers: IssueTrackerProvider[];
}

export type IssueTrackerInput = Partial<
  Pick<
    IssueTracker,
    | "provider"
    | "repo"
    | "base_url"
    | "token_secret"
    | "import"
    | "import_status"
    | "export"
    | "enabled"
  >
>;

export interface IssueTrackerCheck {
  ok: boolean;
  auth?: "secret" | "gh" | "glab";
  error?: string;
}

export interface IssueTrackerSync {
  imported: number;
  updated: number;
  pushed: number;
  /** Tracker comments pulled in; comments posted there count in pushed. */
  comments: number;
  errors: string[];
  at: string;
}

export interface IssueSettings {
  project_id: string;
  /** Starts every identifier: "ABC" makes "ABC-42". */
  prefix: string;
  next_number: number;
}

/** A label in use in the project and how many issues carry it. */
export interface IssueLabel {
  name: string;
  count: number;
}

export interface CreateIssueInput {
  title: string;
  description?: string;
  status?: IssueStatus;
  priority?: IssuePriority;
  labels?: string[];
  assignee?: string;
  parent_id?: string;
  blocked_by?: string[];
  source_task_id?: string;
}

/** Any subset; parent_id "" and blocked_by [] clear. */
export interface UpdateIssueInput {
  title?: string;
  description?: string;
  status?: IssueStatus;
  priority?: IssuePriority;
  labels?: string[];
  assignee?: string;
  parent_id?: string;
  blocked_by?: string[];
}

export interface MoveIssueInput {
  status?: IssueStatus;
  before_id?: string;
  after_id?: string;
}

/** The POST /api/tasks fields an issue start accepts; all optional. */
export interface StartIssueInput {
  prompt?: string;
  title?: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  agent_account?: string;
  /** As CreateTaskInput.permission_mode. */
  permission_mode?: string;
  worktree?: boolean;
  autostart?: boolean;
  rubric_id?: string;
  skill_ids?: string[];
  memory_ids?: string[];
  artifact_ids?: string[];
  image_ids?: string[];
  /** Only in a project that runs its tasks in the sandbox. */
  sandbox?: SandboxInput;
}

export interface ListIssuesParams {
  status?: IssueStatus[];
  priority?: IssuePriority[];
  label?: string[];
  /** "me", "none" or user ids. */
  assignee?: string[];
  /** "none" lists top-level issues only. */
  parent_id?: string;
  q?: string;
  /** Another project than the selected one (one the caller reaches). */
  project_id?: string;
}

export interface IssueList {
  issues: Issue[];
  /** Whole project, unfiltered. */
  counts: Partial<Record<IssueStatus, number>>;
}

/* ── Errors ─────────────────────────────────────────────────────────────── */

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  /** The server's plain explanation of a raw (internal or runtime) error. */
  readonly hint?: string;
  /** The hint as the catalogue words it; older servers omit it. */
  readonly hintMsg?: ServerMessage;
  /** What resolves the error, for the codes that send it (file_sheet_required, no_headroom). */
  readonly details?: unknown;

  constructor(status: number, code: string, message: string, hint?: string, hintMsg?: ServerMessage, details?: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.hint = hint;
    this.hintMsg = hintMsg;
    this.details = details;
  }
}

interface ErrorEnvelope {
  error?: { code?: unknown; message?: unknown; hint?: unknown; hint_msg?: unknown; details?: unknown };
}

/** A server message as the API sent it, or undefined for anything else. */
export function serverMessage(value: unknown): ServerMessage | undefined {
  const msg = value as { code?: unknown; params?: unknown } | null | undefined;
  if (!msg || typeof msg.code !== "string") return undefined;
  const params =
    msg.params && typeof msg.params === "object" ? (msg.params as ServerMessage["params"]) : undefined;
  return { code: msg.code, params };
}

function parseError(status: number, body: unknown, fallback: string): ApiError {
  const envelope = body as ErrorEnvelope | null;
  const code =
    typeof envelope?.error?.code === "string" ? envelope.error.code : "http_error";
  const message =
    typeof envelope?.error?.message === "string" && envelope.error.message.trim()
      ? envelope.error.message
      : fallback;
  const hint =
    typeof envelope?.error?.hint === "string" && envelope.error.hint.trim()
      ? envelope.error.hint
      : undefined;
  return new ApiError(
    status,
    code,
    message,
    hint,
    hint ? serverMessage(envelope?.error?.hint_msg) : undefined,
    envelope?.error?.details ?? undefined,
  );
}

/** A failure in words a person can act on, and the raw error behind it. */
export interface DescribedError {
  message: string;
  /** The raw error, when message replaced it: shown behind a Details toggle. */
  detail?: string;
}

/** Codes whose message is a raw Go error rather than a sentence for people. */
const RAW_ERROR_CODES = new Set(["internal_error", "herdr_unavailable", "herdr_error", "http_error"]);

/**
 * Known raw errors in plain words, by the catalogue key that says it. The
 * server explains most of them itself (the envelope's hint); these cover an
 * older server, the mock and failures that never reached it. Only errors
 * with a raw code are matched: a message written for people keeps its words.
 */
const RAW_ERROR_HINTS: readonly { test: RegExp; key: MessageKey }[] = [
  { test: /herdr: find binary/i, key: "error.raw.herdrMissing" },
  { test: /protocol mismatch/i, key: "error.raw.protocol" },
  { test: /executable file not found|exec: ".*": not found/i, key: "error.raw.notFound" },
  { test: /no space left on device/i, key: "error.raw.diskFull" },
  { test: /database is locked|sqlite_busy/i, key: "error.raw.databaseBusy" },
  { test: /permission denied/i, key: "error.raw.permission" },
  {
    test: /connection refused|herdr: closed|not ready|broken pipe|connection reset/i,
    key: "error.raw.runtimeUnreachable",
  },
  { test: /deadline exceeded|timed out|timeout/i, key: "error.raw.timeout" },
];

/** Raw details of the messages describeError replaced, newest last. */
const errorDetails = new Map<string, string>();
const ERROR_DETAILS_KEPT = 50;

function rememberDetail(message: string, detail: string): void {
  errorDetails.delete(message);
  errorDetails.set(message, detail);
  if (errorDetails.size > ERROR_DETAILS_KEPT) {
    const oldest = errorDetails.keys().next().value;
    if (oldest !== undefined) errorDetails.delete(oldest);
  }
}

/**
 * The raw error behind a message errorMessage or describeError produced, so
 * a toast or banner that only holds the string can still offer Details.
 */
export function errorDetailFor(message: string | null | undefined): string | undefined {
  return message ? errorDetails.get(message) : undefined;
}

/** A raw-coded API error in plain words. */
function describeRaw(error: ApiError, raw: string): string {
  const known = RAW_ERROR_HINTS.find((entry) => entry.test.test(error.message));
  if (known) return t(known.key);
  switch (error.code) {
    case "herdr_unavailable":
      return t("error.raw.runtimeUnreachable");
    case "herdr_error":
      return t("error.raw.runtimeRefused", { detail: raw.replace(/[.\s]+$/, "") });
    case "http_error":
      return error.status >= 500 ? t("error.raw.proxy", { status: String(error.status) }) : sentence(raw);
    default:
      return t("error.raw.unexpected");
  }
}

/** Matches any server text: the English panel shows the server's own words for this code. */
const SERVER_WORDS = /(?:)/;

/**
 * The error codes the UI words itself, by the catalogue key that does it.
 * Each message takes the server's own text as `{detail}`, which stays in
 * English. `already` matches English server text that says it already, so an
 * English panel does not repeat it; another language always leads with its
 * own words. SERVER_WORDS keeps the English panel on the server's text
 * alone. A server text that is only the code ("rubric_incomplete") is
 * dropped, and the lead-in stands alone in every language. A raw code
 * (RAW_ERROR_CODES) never reaches this table: describeRaw words it.
 * Translating a new code is an `error.<code>` entry here and in en.json.
 */
const ERROR_LEAD_INS: Readonly<Record<string, { key: MessageKey; already?: RegExp }>> = {
  queue_full: { key: "error.queue_full", already: /queue is full/i },
  usage_exhausted: { key: "error.usage_exhausted" },
  worktree_dirty: { key: "error.worktree_dirty", already: /uncommitted/i },
  merge_conflict: { key: "error.merge_conflict", already: /conflict/i },
  branch_unmerged: { key: "error.branch_unmerged", already: /not merged|lacks/i },
  paused: { key: "error.paused", already: /paused/i },
  agent_blocked: { key: "error.agent_blocked", already: SERVER_WORDS },
  agent_not_ready: { key: "error.agent_not_ready", already: SERVER_WORDS },
  agent_paused: { key: "error.agent_paused", already: SERVER_WORDS },
  plan_stale: { key: "error.plan_stale", already: SERVER_WORDS },
  plan_state: { key: "error.plan_state", already: SERVER_WORDS },
  agent_pane_busy: { key: "error.agent_pane_busy", already: SERVER_WORDS },
  agent_prompt_stalled: { key: "error.agent_prompt_stalled", already: SERVER_WORDS },
  already_handed_back: { key: "error.already_handed_back", already: SERVER_WORDS },
  automation_budget_reached: { key: "error.automation_budget_reached", already: SERVER_WORDS },
  az_missing: { key: "error.az_missing", already: SERVER_WORDS },
  az_unauthenticated: { key: "error.az_unauthenticated", already: SERVER_WORDS },
  blocked_by_preferences: { key: "error.blocked_by_preferences", already: SERVER_WORDS },
  branch_checked_out: { key: "error.branch_checked_out", already: SERVER_WORDS },
  checkout_busy: { key: "error.checkout_busy", already: SERVER_WORDS },
  clone_failed: { key: "error.clone_failed", already: SERVER_WORDS },
  confirmation_required: { key: "error.confirmation_required", already: SERVER_WORDS },
  consent_denied: { key: "error.consent_denied", already: SERVER_WORDS },
  consent_pending: { key: "error.consent_pending", already: SERVER_WORDS },
  consent_required: { key: "error.consent_required", already: SERVER_WORDS },
  dialog_changed: { key: "error.dialog_changed", already: SERVER_WORDS },
  duplicate_name: { key: "error.duplicate_name", already: SERVER_WORDS },
  fetch_failed: { key: "error.fetch_failed", already: SERVER_WORDS },
  forge_connection: { key: "error.forge_connection", already: SERVER_WORDS },
  gh_missing: { key: "error.gh_missing", already: SERVER_WORDS },
  gh_unauthenticated: { key: "error.gh_unauthenticated", already: SERVER_WORDS },
  glab_missing: { key: "error.glab_missing", already: SERVER_WORDS },
  glab_unauthenticated: { key: "error.glab_unauthenticated", already: SERVER_WORDS },
  human_gate: { key: "error.human_gate", already: SERVER_WORDS },
  illegal_transition: { key: "error.illegal_transition", already: SERVER_WORDS },
  invalid_input: { key: "error.invalid_input", already: SERVER_WORDS },
  invalid_json: { key: "error.invalid_json", already: SERVER_WORDS },
  model_preferences_changed: { key: "error.model_preferences_changed", already: SERVER_WORDS },
  no_branch: { key: "error.no_branch", already: SERVER_WORDS },
  network_offline: { key: "error.network_offline", already: SERVER_WORDS },
  no_remote: { key: "error.no_remote", already: SERVER_WORDS },
  no_upstream: { key: "error.no_upstream", already: SERVER_WORDS },
  session_required: { key: "error.session_required", already: SERVER_WORDS },
  updates_unavailable: { key: "error.updates_unavailable", already: SERVER_WORDS },
  not_a_repository: { key: "error.not_a_repository", already: SERVER_WORDS },
  not_found: { key: "error.not_found", already: SERVER_WORDS },
  oidc_off: { key: "error.oidc_off", already: SERVER_WORDS },
  parent_busy: { key: "error.parent_busy", already: SERVER_WORDS },
  passkey_elsewhere: { key: "error.passkey_elsewhere", already: SERVER_WORDS },
  passkeys_unavailable: { key: "error.passkeys_unavailable", already: SERVER_WORDS },
  parent_not_live: { key: "error.parent_not_live", already: SERVER_WORDS },
  payload_too_large: { key: "error.payload_too_large", already: SERVER_WORDS },
  platform_budget_reached: { key: "error.platform_budget_reached", already: SERVER_WORDS },
  pr_failed: { key: "error.pr_failed", already: SERVER_WORDS },
  project_agent_restricted: { key: "error.project_agent_restricted", already: SERVER_WORDS },
  project_budget_reached: { key: "error.project_budget_reached", already: SERVER_WORDS },
  project_forbidden: { key: "error.project_forbidden", already: SERVER_WORDS },
  project_cost_policy_changed: { key: "error.project_cost_policy_changed", already: SERVER_WORDS },
  provider_error: { key: "error.provider_error", already: SERVER_WORDS },
  provider_unknown: { key: "error.provider_unknown", already: SERVER_WORDS },
  pull_failed: { key: "error.pull_failed", already: SERVER_WORDS },
  push_failed: { key: "error.push_failed", already: SERVER_WORDS },
  resize_unsupported: { key: "error.resize_unsupported", already: SERVER_WORDS },
  rubric_incomplete: { key: "error.rubric_incomplete", already: SERVER_WORDS },
  secret_file: { key: "error.secret_file", already: SERVER_WORDS },
  secret_unreadable: { key: "error.secret_unreadable", already: SERVER_WORDS },
  secrets_locked: { key: "error.secrets_locked", already: SERVER_WORDS },
  sign_in_no_answer: { key: "error.sign_in_no_answer", already: SERVER_WORDS },
  spend_policy_changed: { key: "error.spend_policy_changed", already: SERVER_WORDS },
  strong_sign_in_required: { key: "error.strong_sign_in_required", already: SERVER_WORDS },
  task_in_use: { key: "error.task_in_use", already: SERVER_WORDS },
  task_not_live: { key: "error.task_not_live", already: SERVER_WORDS },
  too_many_attempts: { key: "error.too_many_attempts", already: SERVER_WORDS },
  tracker_failed: { key: "error.tracker_failed", already: SERVER_WORDS },
  unauthorized: { key: "error.unauthorized", already: SERVER_WORDS },
  worktree_exists: { key: "error.worktree_exists", already: SERVER_WORDS },
};

/**
 * A message written for people, with its code's lead-in. A server text that
 * is only the code ("rubric_incomplete") is dropped, and the lead-in stands
 * alone.
 */
function codeMessage(code: string, raw: string): string {
  const human = sentence(raw);
  const leadIn = ERROR_LEAD_INS[code];
  if (!leadIn) return human;
  const detail = raw.toLowerCase() === code ? "" : human;
  if (detail && leadIn.already?.test(detail) && uiLocale() === "en") return detail;
  return t(leadIn.key, { detail }).trim();
}

/**
 * Says what went wrong in plain words. A raw error (an internal or runtime
 * failure, or a request that never reached the server) becomes an
 * explanation with what to do, and the raw text is kept as its detail.
 */
export function describeError(error: unknown): DescribedError {
  let described: DescribedError;
  if (error instanceof ApiError) {
    // The server message repeats the code as a prefix ("queue_full: …"); keep
    // the human part and add a short, code-aware lead-in instead.
    const raw = error.message.replace(/^[a-z_]+:\s*/i, "").trim();
    if (error.hint) {
      described = { message: serverText(error.hintMsg, error.hint), detail: error.message };
    } else if (error.code === "role_forbidden") {
      described = {
        message: /^only an admin\b/i.test(raw)
          ? t("roles.adminRequired")
          : /in this project$/i.test(raw)
            ? t("error.role_forbidden.project")
            : t("error.role_forbidden"),
        detail: error.message,
      };
    } else if (RAW_ERROR_CODES.has(error.code)) {
      described = { message: describeRaw(error, raw), detail: error.message };
    } else {
      described = { message: codeMessage(error.code, raw) };
    }
  } else if (error instanceof Error) {
    if (error.name === "AbortError") return { message: t("error.cancelled") };
    if (error instanceof TypeError && /fetch|network|load failed/i.test(error.message)) {
      described = { message: t("error.raw.serverUnreachable"), detail: error.message };
    } else {
      described = { message: error.message };
    }
  } else {
    described = { message: t("error.unknown") };
  }
  if (described.detail && described.detail !== described.message) {
    rememberDetail(described.message, described.detail);
  } else {
    described.detail = undefined;
  }
  return described;
}

function sentence(raw: string): string {
  return raw ? raw.charAt(0).toUpperCase() + raw.slice(1) : raw;
}

/**
 * A failure as one line for a toast or banner: describeError's message. The
 * raw error it replaced stays available through errorDetailFor.
 */
export function errorMessage(error: unknown): string {
  return describeError(error).message;
}

/** The machine-readable error code, when the failure came from the API. */
export function errorCode(error: unknown): string | null {
  return error instanceof ApiError ? error.code : null;
}

/** The HTTP status, when the failure came from the API. */
export function errorStatus(error: unknown): number | null {
  return error instanceof ApiError ? error.status : null;
}

/** Human copy for a rejected token; other failures keep their server message. */
export function authErrorMessage(error: unknown): string {
  if (error instanceof ApiError && error.code === "link_used") return t("error.signInLinkUsed");
  if (
    error instanceof ApiError &&
    (error.status === 401 || error.code === "unauthorized")
  ) {
    const raw = error.message.replace(/^[a-z_]+:\s*/i, "").trim();
    return raw && !/^(unauthorized|authentication required)$/i.test(raw)
      ? t("error.tokenRejectedDetail", { detail: raw })
      : t("error.tokenRejected");
  }
  return errorMessage(error);
}

/* ── Auth ───────────────────────────────────────────────────────────────── */

export type UserRole = "admin" | "operator" | "viewer";

export interface AuthStatus {
  /** True when a request must sign in: an operator token is configured or a user account exists. */
  required: boolean;
  /** True when this browser already presented a valid credential. */
  authenticated: boolean;
  /** True once user accounts exist: the gate asks for a username and password. */
  accounts?: boolean;
  /** True when [server] token is configured, so the gate can offer it too. */
  token_sign_in?: boolean;
  /** The signed-in person; absent for the operator token, or with sign-in off. */
  user?: User;
  /** What this browser may do: the user's role, else admin (operator token, sign-in off). */
  role?: UserRole;
  /** How the request authenticated. */
  via?: "session" | "api_token" | "operator_token" | "run_token" | "open";
  /** [auth] require: strong refuses a password alone. Older servers omit it. */
  require?: SignInRequire;
  /** The sign-in methods besides a password; present once accounts exist. */
  methods?: SignInMethods;
}

/**
 * [auth] require. any: a password, a passkey or single sign-on
 * signs in. strong: a passkey or single sign-on, or a password followed by
 * a passkey; a password an admin set works alone for 24 hours.
 */
export type SignInRequire = "any" | "strong";

/** How a session signed in, as on user.signed_in. */
export type SignInMethod = "password" | "password+passkey" | "passkey" | "oidc";

/** What the sign-in screen may offer besides a password (GET /api/auth/status). */
export interface SignInMethods {
  /**
   * This address can hold passkeys: a host name (not an IP address) reached
   * over https, or localhost.
   */
  passkey: boolean;
  /** null: single sign-on is not configured. */
  oidc: null | {
    /** The button says "Sign in with <label>". */
    label: string;
    /** false: it cannot run now; reason says why. */
    available: boolean;
    /** Why not; see SingleSignOnUnavailable. */
    reason?: SingleSignOnUnavailable;
  };
}

/**
 * Offline mode blocks identity provider requests. secrets_locked: its client
 * secret is sealed and the secrets key is locked. secret_unreadable: the
 * secret was sealed with another key, so an admin must store it again.
 */
export type SingleSignOnUnavailable = "secrets_locked" | "secret_unreadable" | "network_offline";

/**
 * WebAuthn options in the Level 3 JSON form (every binary field base64url
 * without padding): creation options to add a passkey, request options to
 * sign in with one. lib/webauthn.ts hands them to the browser.
 */
export type PasskeyOptionsJSON = Record<string, unknown>;

/** A WebAuthn challenge the server holds for 5 minutes, used once; flow names it. */
export interface PasskeyChallenge {
  flow: string;
  options: PasskeyOptionsJSON;
}

/**
 * POST /api/auth/login: signed in, or (for an account with a passkey) a
 * second step that POST /api/auth/passkey finishes. No cookie is set until
 * that step is done.
 */
export type PasswordSignInResult = { user: User } | { second_factor: PasskeyChallenge };

/** A passkey an account holds, as its owner sees it (never the key). */
export interface Passkey {
  id: string;
  name: string;
  /** The host name it was added at; it works only there. */
  rp_id: string;
  /** It signs in without a username (a discoverable credential). */
  discoverable: boolean;
  /** Synced by the password manager or platform (iCloud Keychain, Google, …). */
  backed_up: boolean;
  /** Signing in with it opens the secrets key (an admin's passkey only). */
  opens_key?: boolean;
  created_at: string;
  last_used_at?: string;
}

/** A single sign-on identity linked to an account. */
export interface SignInIdentity {
  id: string;
  issuer: string;
  email: string;
  created_at: string;
  last_used_at?: string;
}

/** [auth.oidc]: the team's OpenID Connect provider. */
export interface OIDCConfig {
  /** "" = single sign-on off; https (http only for a loopback host). */
  issuer: string;
  client_id: string;
  /** The button text; "" = the issuer's host. */
  label: string;
  /** openid is always asked; default ["openid","email","profile"]. */
  scopes: string[];
  /** [] = any; else the verified email's domain must be one. */
  allowed_domains: string[];
  /** [] = any; else one of them must be in groups_claim. */
  allowed_groups: string[];
  /** Default "groups". */
  groups_claim: string;
  /** create: a new account on first sign-in; link: only existing accounts. */
  accounts: "link" | "create";
  /** The role of an account single sign-on creates. */
  default_role: "viewer" | "operator";
}

/** GET /api/admin/sign-in (admin). */
export interface SignInSettings {
  require: SettingValue<SignInRequire>;
  oidc: SettingValue<OIDCConfig>;
  /** Never the value. locked: it is sealed and the secrets key is locked. */
  client_secret: { set: boolean; locked: boolean; updated_at?: string };
  /** To register at the provider, for this request's origin. */
  redirect_uri: string;
  /** This request's address can hold passkeys. */
  passkeys: boolean;
  /** label: the sign-in button's name for the provider. */
  oidc_status: { enabled: boolean; label?: string; available: boolean; reason?: SingleSignOnUnavailable };
}

/** PATCH /api/admin/sign-in; oidc is sent whole. */
export interface SignInSettingsPatch {
  require?: SignInRequire;
  oidc?: OIDCConfig;
}

/** POST /api/admin/sign-in/oidc-check: the saved issuer's discovery document and keys. */
export interface OidcCheckResult {
  ok: boolean;
  issuer?: string;
  authorization_endpoint?: string;
  error?: string;
}

/** [voice] without api_key_file: the dictation endpoint Settings overrides. */
export interface VoiceConfig {
  /** "" = dictation off; https (http only for a loopback host). */
  transcribe_url: string;
  /** The name people see for where audio goes; "" = the endpoint's host. */
  provider: string;
  /** The request's model field; hosted APIs need one, whisper.cpp ignores it. */
  model: string;
  /** ISO 639 hint such as "en"; "" lets the engine detect it. */
  language: string;
}

/** Whether a hosted key is held and where it goes; never the key. */
export interface VoiceKeyState {
  /** Settings holds a sealed key. */
  set: boolean;
  /** The endpoint host the sealed key was set for, the only one it goes to. Empty while it cannot be opened. */
  host?: string;
  /** The sealed key was set for another endpoint, so recordings go without it. */
  other_endpoint: boolean;
  /** The secrets key is locked: the sealed key cannot be read until it opens. */
  locked: boolean;
  /** Sealed with another secrets key: set it again. */
  unreadable: boolean;
  /** config.toml names an api_key_file, sent while Settings holds no key for this endpoint. */
  file: boolean;
  /** What a recording carries now. */
  sends: "sealed" | "file" | "none";
  updated_at?: string;
}

/** GET /api/admin/voice (admin). */
export interface VoiceSettings {
  endpoint: SettingValue<VoiceConfig>;
  key: VoiceKeyState;
  /** What the composer sees. */
  status: VoiceStatus;
}

/** PATCH /api/admin/voice: an omitted field keeps its value; transcribe_url "" turns dictation off. */
export type VoiceSettingsPatch = Partial<VoiceConfig>;

/** POST /api/admin/voice/test: what a second of silence sent to the saved endpoint found. Never the URL or key. */
export interface VoiceTestResult {
  /** The endpoint answered with a transcript. */
  ok: boolean;
  /** The silence was sent; false when the key could not be read first. */
  sent: boolean;
  /** The endpoint answered, whatever it answered. */
  reached: boolean;
  /** The endpoint's HTTP status when it refused. */
  status?: number;
  error?: string;
  /** The endpoint is on the server's machine: the silence stayed there. */
  local: boolean;
  /** The sealed key could not be opened, so the test went without it. */
  key_unchecked?: boolean;
  took_ms: number;
}

/** A person who signs in. The password hash never leaves the server. */
export interface User {
  id: string;
  username: string;
  /** Empty means the username stands in. */
  display_name: string;
  /** Optional, unique, lowercase; single sign-on links an account by it. */
  email?: string;
  role: UserRole;
  /**
   * The IANA zone the person chose: Agent Work sources days and Insights
   * weeks are cut in it. Absent or empty follows this browser's zone.
   */
  timezone?: string;
  has_password: boolean;
  /**
   * True when the role applies in every project. False limits the
   * account to `projects`, each with its own role. An admin always has every
   * project. Older servers omit it: every account then has every project.
   */
  all_projects?: boolean;
  /** The account's role per project while it does not have every project. */
  projects?: ProjectGrant[];
  /**
   * Until then a password an admin set signs in alone, even where strong
   * sign-in is required.
   */
  recovery_until?: string;
  /** How many passkeys the account holds (GET /api/users, GET /api/me). */
  passkeys?: number;
  /** How many single sign-on identities are linked to it. */
  identities?: number;
  disabled_at?: string;
  last_seen_at?: string;
  created_at: string;
  updated_at: string;
}

/** An account a row points at: an assignee, a watcher, a device's owner. */
export interface PersonRef {
  id: string;
  /** The display name, else the username. */
  name: string;
  disabled?: boolean;
}

/** Whose task alerts reach a person. */
export type NotifyTasks = "mine" | "unowned" | "all";

/** GET /api/me/notifications: the signed-in person's own preferences. */
export interface NotifyPrefs {
  /**
   * mine: the tasks they briefed and the ones they watch; unowned: those
   * plus tasks nobody briefed (a schedule's, a trigger's); all: every task.
   */
  tasks: NotifyTasks;
  /** The events their open Platform tabs alert about. */
  events: NotificationEvent[];
  /** Their push devices receive anything at all. */
  push: boolean;
  /** Their open Platform tabs raise browser alerts. */
  desktop: boolean;
  /** Their own quiet hours; null follows the server's. */
  quiet_hours: QuietHours | null;
  server_quiet_hours: QuietHours;
  /** Whether the quiet hours they follow hold notifications now. */
  quiet: { active: boolean; until?: string };
  /** False while they have the defaults. */
  saved: boolean;
  updated_at?: string;
}

/** PATCH /api/me/notifications; omitted fields stay. */
export interface NotifyPrefsPatch {
  tasks?: NotifyTasks;
  events?: NotificationEvent[];
  push?: boolean;
  desktop?: boolean;
  /** Sets their own quiet hours. */
  quiet_hours?: QuietHours;
  /** True drops their own quiet hours: the server's apply again. */
  use_server_quiet_hours?: boolean;
}

/** Why something waits on a person. */
export type WaitingWhy = "briefed" | "watching" | "unowned" | "all" | "operator";

/** GET /api/tasks/{id}/watchers. */
export interface TaskWatchers {
  task_id: string;
  /** The account the task acts for; null when nobody briefed it. */
  owner: PersonRef | null;
  watchers: PersonRef[];
  /** The signed-in person watches it. */
  watching: boolean;
  /** Why its alerts reach the signed-in person; absent when they do not. */
  why?: WaitingWhy;
}

/** One task in the waiting-on-me view: a dashboard card plus why. */
export interface WaitingTask extends DashboardRun {
  project_id?: string;
  why: WaitingWhy;
}

export type NotificationKind = "needs_input" | "failed" | "review" | "bake_off_ready";

/** One entry of the notification tray: something that waits in any project. */
export interface Notification {
  /** task:<id> or bake_off:<id>. */
  id: string;
  kind: NotificationKind;
  task_id?: string;
  bake_off_id?: string;
  project_id?: string;
  project_name?: string;
  title: string;
  /** The question a blocked task asks, or why a task failed. */
  text?: string;
  /** When its latest news came. */
  at: string;
  read: boolean;
}

/** GET /api/notifications, by kind and then the newest first. */
export interface Notifications {
  items: Notification[];
  unread: number;
  /** Tasks that ask something, read or not. */
  needs_input: number;
  generated_at: string;
}

/** One bake-off that is ready to compare, plus why it waits on the person. */
export interface WaitingBakeOff extends OpenBakeOff {
  why: WaitingWhy;
}

/** One open issue assigned to the person asking. */
export interface WaitingIssue {
  id: string;
  project_id: string;
  identifier: string;
  title: string;
  status: IssueStatus;
  priority: IssuePriority;
  updated_at: string;
}

/** GET /api/waiting: what needs the person asking. */
export interface WaitingOnMe {
  /** False without a signed-in account: the lists hold everything. */
  personal: boolean;
  tasks?: NotifyTasks;
  questions: WaitingTask[];
  review: WaitingTask[];
  /** Ready to compare; their contenders in review are in review too. Older servers omit it. */
  bake_offs?: WaitingBakeOff[];
  issues: WaitingIssue[];
  counts: { questions: number; review: number; bake_offs?: number; issues: number; total: number };
  generated_at: string;
}

/** What every signed-in person may know about another: enough to name them. */
export interface UserDirectoryEntry {
  id: string;
  username: string;
  display_name: string;
  role: UserRole;
  disabled?: boolean;
}

/** One account's role in one project: viewer or operator, never above its own role. */
export interface ProjectGrant {
  project_id: string;
  role: Exclude<UserRole, "admin">;
}

export interface CreateUserInput {
  username: string;
  display_name?: string;
  email?: string;
  role: UserRole;
  /**
   * Required for the first account (an admin). A later account may have
   * none: it signs in through single sign-on, or after an admin sets one.
   */
  password?: string;
  /** Omitted or true: every project. False: only `projects`. */
  all_projects?: boolean;
  projects?: ProjectGrant[];
}

export interface UpdateUserInput {
  display_name?: string;
  /** "" clears it. */
  email?: string;
  role?: UserRole;
  disabled?: boolean;
  /** Sets a new password and signs the account out everywhere. */
  password?: string;
  /** True gives every project (dropping the grants); false limits the account to its grants. */
  all_projects?: boolean;
  /** Replaces the account's roles per project; only while it is limited to some. */
  projects?: ProjectGrant[];
}

/** A personal API token as its owner sees it: never the token itself. */
export interface UserToken {
  id: string;
  user_id: string;
  name: string;
  /** The token's first characters, to tell tokens apart. */
  prefix: string;
  created_at: string;
  last_used_at?: string;
  expires_at?: string;
}

/** A new personal API token, with its value: shown this once. */
export interface CreatedUserToken extends UserToken {
  token: string;
}

/** A browser's sign-in, as its owner sees it. */
export interface UserSession {
  id: string;
  user_agent?: string;
  /** How it signed in; password for older sessions, absent on older servers. */
  method?: SignInMethod;
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  current?: boolean;
}

/** How a person is named in the UI: their display name, else their username. */
export function userName(user: Pick<User, "username" | "display_name">): string {
  return user.display_name || user.username;
}

/** Dispatched when a non-auth API request is rejected with 401. */
export const UNAUTHORIZED_EVENT = "platform:unauthorized";

const AUTH_PATH_PREFIX = "/api/auth/";

function isAuthPath(path: string): boolean {
  return path.startsWith(AUTH_PATH_PREFIX);
}

function dispatchUnauthorized(): void {
  if (typeof window === "undefined") return;
  window.dispatchEvent(new CustomEvent(UNAUTHORIZED_EVENT));
}

/* ── Mode / base URL ────────────────────────────────────────────────────── */

const MOCK_OVERRIDE_KEY = "platform.mock";

/**
 * The selected project, sent as a header on every API request. Keeping it at
 * the transport layer means no page has to thread a scope through its own
 * fetchers, and a stale closure can never query the wrong project.
 */
let activeProjectId = "";

export function setApiProject(id: string | null): void {
  activeProjectId = (id ?? "").trim();
}

export function apiProject(): string {
  return activeProjectId;
}

const envBase = (import.meta.env.VITE_API_BASE ?? "").trim();
export const API_BASE = envBase.replace(/\/+$/, "");

export function apiUrl(path: string): string {
  return `${API_BASE}${path}`;
}

/**
 * Mock mode serves every request from the built-in fixtures (lib/mock.ts) in
 * the browser. People meet it as the demo (lib/demo.ts): ?demo=1 is
 * the same switch as ?mock=1, and it stays on for the tab.
 */
export function isMockMode(): boolean {
  if (typeof window === "undefined") return import.meta.env.VITE_MOCK === "1";

  try {
    const params = new URLSearchParams(window.location.search);
    const runtime = params.get("mock") ?? params.get("demo");
    if (runtime === "1" || runtime === "0") {
      window.sessionStorage.setItem(MOCK_OVERRIDE_KEY, runtime);
    }
    const override = window.sessionStorage.getItem(MOCK_OVERRIDE_KEY);
    if (override === "1") return true;
    if (override === "0") return false;
  } catch {
    // Storage can be unavailable in privacy modes; fall through to build mode.
  }

  return import.meta.env.VITE_MOCK === "1";
}

/**
 * Turn mock mode on or off for this tab and reload, at path when given (the
 * demo's pages do not exist on a server, nor a server's in the demo).
 */
export function setMockMode(enabled: boolean, path?: string): void {
  try {
    window.sessionStorage.setItem(MOCK_OVERRIDE_KEY, enabled ? "1" : "0");
  } catch {
    // Reload still works in the same tab when storage is unavailable.
  }
  const url = new URL(path ?? window.location.href, window.location.href);
  url.searchParams.delete("mock");
  url.searchParams.delete("demo");
  window.location.assign(url.toString());
}

/** Mock mode is built in (npm run dev:mock, a static demo build): no server to go back to. */
export function mockModeBuiltIn(): boolean {
  return import.meta.env.VITE_MOCK === "1";
}

/* ── Transport ──────────────────────────────────────────────────────────── */

async function request<T>(
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  if (isMockMode()) {
    const { mockRequest } = await loadMock();
    const response: MockResponse = await mockRequest(method, path, body, activeProjectId);
    if (response.status >= 400) {
      throw parseError(
        response.status,
        response.body,
        response.status === 404 ? t("error.fallback.notFound") : t("error.fallback.requestFailed"),
      );
    }
    return response.body as T;
  }

  const headers: Record<string, string> = { Accept: "application/json" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (activeProjectId && path.startsWith("/api/") && !isAuthPath(path)) {
    headers["X-Platform-Project"] = activeProjectId;
  }
  // The person's timezone when their account names none (contracts/api.md,
  // A person's timezone): Insights weeks and Work sources days follow it.
  const zone = browserZone();
  if (zone) headers["X-Platform-Timezone"] = zone;

  const response = await fetch(apiUrl(path), {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    signal,
    credentials: "same-origin",
  });
  return readResponse<T>(response, path);
}

/** This browser's IANA zone, or "" when it names none. */
function browserZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone ?? "";
  } catch {
    return "";
  }
}

/** Parses a JSON response, turning an error envelope into an ApiError. */
async function readResponse<T>(response: Response, path: string): Promise<T> {
  const text = await response.text();
  let parsed: unknown = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      if (response.ok) {
        throw new ApiError(
          response.status,
          "invalid_response",
          t("error.invalidResponse"),
        );
      }
    }
  }

  if (!response.ok) {
    const error = parseError(response.status, parsed, response.statusText || t("error.fallback.requestFailed"));
    // A cookie can expire while the SPA is open. Let the app show the token
    // gate instead of letting every mounted hook retry into another 401.
    // Auth endpoints are exempt so a wrong token does not loop.
    if (error.status === 401 && !isAuthPath(path)) dispatchUnauthorized();
    throw error;
  }

  return parsed as T;
}

function query(params: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === "") continue;
    search.set(key, String(value));
  }
  const encoded = search.toString();
  return encoded ? `?${encoded}` : "";
}

/* ── Projects and the directory browser ─────────────────────────────────── */

export function listProjects(
  includeArchived = false,
  signal?: AbortSignal,
): Promise<{ projects: Project[] }> {
  const path = `/api/projects${query({
    include_archived: includeArchived ? "true" : undefined,
  })}`;
  return request<{ projects: Project[] }>("GET", path, undefined, signal);
}

export interface ProjectCostPolicy {
  monthly_limit_cents: number | null;
  /** Pauses a task of this project at this spend since the last reply. */
  task_limit_cents: number | null;
  allowed_agent_kinds: string[] | null;
  allowed_claude_accounts: string[] | null;
  /** Plans whose extra usage tasks may spend: they start at 100% plan usage. Null is none. */
  extra_usage: UsagePlan[] | null;
}

/** A plan that pays for work, named as in AgentBilling. */
export interface UsagePlan {
  kind: string;
  account: string;
}

export interface ProjectCostUpdate extends ProjectCostPolicy {
  revision: number;
}

export interface ProjectCostStatus extends ProjectCostUpdate {
  project_id: string;
  /** What the monthly limit counts: work on API-key accounts and accounts with no billing mode. */
  spent_usd: number;
  /** List-price value of this month's work on subscription accounts, which no limit counts. */
  subscription_usd: number;
  resets_at: string;
}

/** How an agent account is billed. Spend limits count only API-key work. */
export type BillingMode = "subscription" | "api_key";

/** One plan and its billing mode (GET /api/agent-billing). */
export interface AgentBilling {
  kind: string;
  /** "default" or a Claude account id for Claude; "" for ChatGPT and OpenCode Go; "mistral" or "google" for OpenCode's provider plans. */
  account: string;
  label: string;
  /** "" while no mode is chosen: counted like an API key. */
  billing: BillingMode | "";
  /** The subscription the plan reports, as a hint. */
  plan?: string;
  updated_at?: string;
}

export function listAgentBilling(signal?: AbortSignal): Promise<{ accounts: AgentBilling[] }> {
  return request<{ accounts: AgentBilling[] }>("GET", "/api/agent-billing", undefined, signal);
}

export function setAgentBilling(input: {
  kind: string;
  account: string;
  billing: BillingMode;
}): Promise<AgentBilling> {
  return request<AgentBilling>("PUT", "/api/agent-billing", input);
}

/**
 * A sign-in Platform holds for an agent account: an API key (Anthropic's for a
 * Claude account, a model provider's such as Mistral's or Google's for
 * OpenCode), or "oauth_token", a token from `claude setup-token` stored by an
 * older version, which it deletes at `token_retires_at` and takes no more of.
 */
export type AgentLoginMethod = "oauth_token" | "api_key";

/** Where an account's runs sign in, in one runtime. */
export interface AgentLoginRuntime {
  runtime: "host" | "container" | "agent_user";
  /** The runtime new runs start in now. */
  active: boolean;
  /** "platform": the sign-in Platform holds; "files": the agent's own credentials, including Claude's macOS Keychain item. */
  source: "platform" | "files";
  signed_in: boolean;
  /** The home or config directory the files are read in; absent for a config-less account with no held sign-in. */
  where?: string;
  /** A Claude account with no held sign-in and no folder of its own in a runtime with one home for every account. */
  shared?: boolean;
  /** While a token is held: Claude Code itself is signed in here too, so the token is no longer needed. */
  own_sign_in?: boolean;
  /** Signs Claude Code in for the account in this runtime, in a terminal on the machine. */
  login_command?: string;
  /**
   * An OpenCode provider whose key Platform holds while OpenCode in this
   * runtime stores its own credential for it, in `where`: OpenCode uses that
   * one first, so a task that chose the provider's model does not start there.
   */
  overridden?: boolean;
}

/**
 * One agent account and how its runs sign in (GET /api/agent-logins). The
 * credential itself is write-only and never returned.
 */
export interface AgentLogin {
  kind: string;
  /**
   * "default" or a Claude account id for Claude; "" for Codex and for
   * OpenCode's own sign-in; a model provider's id ("mistral", "google") for the API key
   * Platform can hold for that provider's OpenCode models, or "opencode-go"
   * for OpenCode Go's key used by Claude Code and Codex.
   */
  account: string;
  label: string;
  /** The agents whose runs use the key, when not kind's own (OpenCode Go: claude, codex). */
  used_by?: string[];
  /** The sign-ins Platform can hold for this agent; empty when it holds none for it yet. */
  methods: AgentLoginMethod[];
  /** The held sign-in's method; absent when Platform holds none. */
  method?: AgentLoginMethod;
  updated_at?: string;
  /** When Platform deletes the Claude token it still holds. */
  token_retires_at?: string;
  /** When it deleted that token, while nothing signs the account in where runs start. */
  token_removed_at?: string;
  /** An added Claude account without a config directory. */
  no_folder?: boolean;
  /** The secrets key is locked: runs of this account wait for it to open. */
  locked?: boolean;
  /** This instance's key cannot open the stored credential: enter it again. */
  unreadable?: boolean;
  runtimes: AgentLoginRuntime[];
}

export function listAgentLogins(signal?: AbortSignal): Promise<{ accounts: AgentLogin[] }> {
  return request<{ accounts: AgentLogin[] }>("GET", "/api/agent-logins", undefined, signal);
}

/** Stores an account's sign-in, replacing the one it held. `value` is write-only. */
export function setAgentLogin(input: {
  kind: string;
  account: string;
  method: "api_key";
  value: string;
}): Promise<AgentLogin> {
  return changesAgentModels(request<AgentLogin>("PUT", "/api/agent-logins", input));
}

export function deleteAgentLogin(
  kind: string,
  account: string,
): Promise<{ deleted: true; kind: string; account: string }> {
  const query = new URLSearchParams({ kind, account });
  return changesAgentModels(request("DELETE", `/api/agent-logins?${query.toString()}`));
}

export function getProjectCostStatus(id: string, signal?: AbortSignal): Promise<ProjectCostStatus> {
  return request("GET", `/api/projects/${encodeURIComponent(id)}/cost-policy`, undefined, signal);
}

export function setProjectCostPolicy(id: string, policy: ProjectCostUpdate): Promise<void> {
  return request("PUT", `/api/projects/${encodeURIComponent(id)}/cost-policy`, policy);
}

export function getProjectSandbox(id: string, signal?: AbortSignal): Promise<SandboxView> {
  return request("GET", `/api/projects/${encodeURIComponent(id)}/sandbox`, undefined, signal);
}

/** Changes the sandbox of a project's new runs (admin); absent fields stay. */
export function setProjectSandbox(
  id: string,
  change: Partial<SandboxSettings>,
): Promise<Project> {
  return request("PUT", `/api/projects/${encodeURIComponent(id)}/sandbox`, change);
}

/** Everything that changes when the project moves (admin); changes nothing. */
export function previewSandboxMove(id: string, to: SandboxState, signal?: AbortSignal): Promise<SandboxPreview> {
  return request("GET", `/api/projects/${encodeURIComponent(id)}/sandbox/move?to=${to}`, undefined, signal);
}

/** Makes the move a preview showed; a 409 when something changed since. */
export function moveProjectSandbox(id: string, input: SandboxMoveInput): Promise<Project> {
  return request("POST", `/api/projects/${encodeURIComponent(id)}/sandbox/move`, input);
}

/** The moves a project made, newest first. */
export function listSandboxMoves(id: string, signal?: AbortSignal): Promise<{ moves: SandboxMove[] }> {
  return request("GET", `/api/projects/${encodeURIComponent(id)}/sandbox/moves`, undefined, signal);
}

/**
 * Switches whether the project's sandboxed tasks get a read-only copy of the
 * instructions and skills of the person Delta Agent runs as (admin).
 */
export function setProjectSandboxPersonal(id: string, enabled: boolean): Promise<Project> {
  return request("PUT", `/api/projects/${encodeURIComponent(id)}/sandbox/personal`, { enabled });
}

/** An agent's own one-time warning that an admin accepts once for the server. */
export interface AgentNotice {
  id: string;
  agent: string;
  accepted_by?: string;
  accepted_by_id?: string;
  accepted_at?: string;
}

export function listAgentNotices(signal?: AbortSignal): Promise<{ notices: AgentNotice[] }> {
  return request("GET", "/api/agent-notices", undefined, signal);
}

/** Accepts a warning for the server, or takes the acceptance back (admin). */
export function setAgentNotice(id: string, accepted: boolean): Promise<AgentNotice> {
  return request("PUT", `/api/agent-notices/${encodeURIComponent(id)}`, { accepted });
}

/** The limits that apply to all projects together. Null is no limit. */
export interface SpendPolicy {
  daily_limit_cents: number | null;
  monthly_limit_cents: number | null;
  /** Daily limit for tasks schedules and triggers started, and their subtasks. */
  automation_daily_limit_cents: number | null;
  /** Pauses any task at this spend since a person last replied. */
  task_limit_cents: number | null;
  /** Early warning at this share of each limit (1–99); null warns only at the limit. */
  alert_percent: number | null;
}

export interface SpendPolicyUpdate extends SpendPolicy {
  revision: number;
}

export interface SpendStatus extends SpendPolicyUpdate {
  /** All projects' spend the limits count: API-key accounts and accounts with no billing mode. */
  spent_today_usd: number;
  spent_month_usd: number;
  /** The part of it that Agent chats made. */
  chat_spent_today_usd: number;
  chat_spent_month_usd: number;
  /** List-price value of the work on subscription accounts, which no limit counts. */
  subscription_today_usd: number;
  subscription_month_usd: number;
  automation_spent_today_usd: number;
  day_resets_at: string;
  month_resets_at: string;
}

export function getSpendStatus(signal?: AbortSignal): Promise<SpendStatus> {
  return request("GET", "/api/spend-policy", undefined, signal);
}

export function setSpendPolicy(policy: SpendPolicyUpdate): Promise<void> {
  return request("PUT", "/api/spend-policy", policy);
}

export function getProjectContainerImage(id: string, signal?: AbortSignal): Promise<ProjectContainerImage> {
  return request("GET", `/api/projects/${encodeURIComponent(id)}/container-image`, undefined, signal);
}

export function createProject(input: ProjectInput & { runs_in: SandboxState }): Promise<Project> {
  return request<Project>("POST", "/api/projects", input);
}

/** Where a new project would run: a runner, a pool of them, or without both the server's machine. */
export interface ProjectPlace {
  runner_id?: string;
  runner_pool?: boolean;
  runner_labels?: string[];
}

/** What a person should know there before they choose sandbox or host. */
export interface PlaceOptions {
  /** Whether the sandbox can start. */
  engine: HealthCheck;
  /** It cannot, so the sandbox cannot be chosen. */
  blocked: boolean;
  /** The user that agents run as on the host ([agent_user]); absent is the server's own. */
  agent_user?: string;
  /** [container] is on: tasks on the host run in a container as well. */
  containers: boolean;
}

/** What sandbox and host mean for a new project at place (admin). */
export function getPlaceOptions(place: ProjectPlace, signal?: AbortSignal): Promise<PlaceOptions> {
  const query = new URLSearchParams();
  if (place.runner_pool) {
    query.set("runner_pool", "true");
    if (place.runner_labels?.length) query.set("runner_labels", place.runner_labels.join(","));
  } else if (place.runner_id) query.set("runner_id", place.runner_id);
  const text = query.toString();
  return request("GET", `/api/projects/places${text ? `?${text}` : ""}`, undefined, signal);
}

export function updateProject(id: string, input: ProjectInput): Promise<Project> {
  return request<Project>("PATCH", `/api/projects/${encodeURIComponent(id)}`, input);
}

export function deleteProject(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/projects/${encodeURIComponent(id)}`,
  );
}

export interface DeleteSampleResult {
  deleted: boolean;
  id: string;
  /** How many of the sample's tasks went with it. */
  tasks: number;
}

/**
 * Delete an archived sample project with its tasks, their worktrees and its
 * folder in the data directory (human gate). 409 while it is not archived,
 * is not a sample, or has a task that is not done, failed or stopped.
 */
export function deleteSampleProject(id: string): Promise<DeleteSampleResult> {
  return request<DeleteSampleResult>(
    "DELETE",
    `/api/projects/${encodeURIComponent(id)}/sample`,
  );
}

export function listImportable(
  projectId: string,
  signal?: AbortSignal,
): Promise<{ projects: ImportableProject[] }> {
  return request<{ projects: ImportableProject[] }>(
    "GET",
    `/api/projects/${encodeURIComponent(projectId)}/importable`,
    undefined,
    signal,
  );
}

export function importIntoProject(
  projectId: string,
  input: { skill_ids?: string[] },
): Promise<ImportResult> {
  return request<ImportResult>(
    "POST",
    `/api/projects/${encodeURIComponent(projectId)}/import`,
    input,
  );
}

/**
 * Lists the folders in one folder of this server's machine, or, with a
 * runner id, of that connected runner ("" or "~" is its home; 409
 * runner_offline when it is not connected).
 */
export function listFolders(
  dir?: string,
  signal?: AbortSignal,
  runnerId?: string,
): Promise<FsListing> {
  return request<FsListing>(
    "GET",
    `/api/fs${query({ path: dir, runner_id: runnerId })}`,
    undefined,
    signal,
  );
}

/** Lists one folder of a project; "" is the project root. */
export function getProjectTree(
  projectId: string,
  dir = "",
  signal?: AbortSignal,
): Promise<ProjectTree> {
  return request<ProjectTree>(
    "GET",
    `/api/projects/${encodeURIComponent(projectId)}/tree${query({ path: dir })}`,
    undefined,
    signal,
  );
}

/** Git state of the project folder; `git: false` when it is not a checkout. */
export function getProjectGitStatus(
  projectId: string,
  signal?: AbortSignal,
): Promise<ProjectGitStatus> {
  return request<ProjectGitStatus>(
    "GET",
    `/api/projects/${encodeURIComponent(projectId)}/git-status`,
    undefined,
    signal,
  );
}

/** The project's work tree, its branches and what blocks a switch. */
export function getProjectCheckout(
  projectId: string,
  signal?: AbortSignal,
): Promise<ProjectCheckout> {
  return request<ProjectCheckout>(
    "GET",
    `/api/projects/${encodeURIComponent(projectId)}/checkout`,
    undefined,
    signal,
  );
}

/**
 * Checks out another local branch in the project's work tree. 409
 * `checkout_busy` while an active task works there; git's own refusals
 * (changes it would overwrite, a branch held by another worktree) change
 * nothing.
 */
export function switchProjectBranch(
  projectId: string,
  branch: string,
): Promise<ProjectCheckout> {
  return request<ProjectCheckout>(
    "POST",
    `/api/projects/${encodeURIComponent(projectId)}/checkout`,
    { branch },
  );
}

/**
 * Fetches the checked-out branch's upstream (or, without tracking
 * configuration, its remote's branch of the same name) and fast-forwards to
 * it. Never merges or rebases: 409 `illegal_transition` when the branch has
 * diverged, `no_upstream` when it has no upstream, `checkout_busy` while an active task
 * works there, `worktree_dirty` when it would overwrite changes; 502
 * `pull_failed` when the fetch fails.
 */
export function pullProjectBranch(projectId: string): Promise<ProjectPull> {
  return request<ProjectPull>("POST", `/api/projects/${encodeURIComponent(projectId)}/pull`);
}

/**
 * Fetches the remote the checked-out branch tracks, or for a branch without
 * an upstream the remote it would come from, without touching the work tree,
 * and answers with the git status after, so `behind` reflects the remote.
 * Allowed while tasks work there. 409 `no_upstream` when there is no remote
 * to fetch; 502 `pull_failed` when the fetch fails.
 */
export function fetchProjectBranch(projectId: string): Promise<ProjectGitStatus> {
  return request<ProjectGitStatus>("POST", `/api/projects/${encodeURIComponent(projectId)}/fetch`);
}

/** Aggregated cost, waits, outcomes and schedules over `weeks` local weeks. */
export function getProjectInsights(
  projectId: string,
  weeks = INSIGHTS_DEFAULT_WEEKS,
  signal?: AbortSignal,
): Promise<ProjectInsights> {
  return request<ProjectInsights>(
    "GET",
    `/api/projects/${encodeURIComponent(projectId)}/insights${query({ weeks })}`,
    undefined,
    signal,
  );
}

/** Spend across every project over `weeks` local weeks. */
export function getCrossProjectInsights(
  weeks = INSIGHTS_DEFAULT_WEEKS,
  signal?: AbortSignal,
): Promise<CrossProjectInsights> {
  return request<CrossProjectInsights>(
    "GET",
    `/api/projects/insights${query({ weeks })}`,
    undefined,
    signal,
  );
}

/** Reads one project file; non-text files come back with `text: false`. */
export function getProjectFile(
  projectId: string,
  path: string,
  signal?: AbortSignal,
): Promise<ProjectFile> {
  return request<ProjectFile>(
    "GET",
    `/api/projects/${encodeURIComponent(projectId)}/file${query({ path })}`,
    undefined,
    signal,
  );
}

/* ── Endpoints ──────────────────────────────────────────────────────────── */

export function getHealth(signal?: AbortSignal): Promise<Health> {
  return request<Health>("GET", "/api/health", undefined, signal);
}

/** Public: reports whether the optional token is on and this browser has it. */
export function getAuthStatus(signal?: AbortSignal): Promise<AuthStatus> {
  return request<AuthStatus>("GET", "/api/auth/status", undefined, signal);
}

/**
 * Exchanges the access token for an HttpOnly SameSite=Strict cookie.
 * The token itself is never persisted by the UI.
 */
export function login(token: string): Promise<OperatorSignIn> {
  return request<OperatorSignIn>("POST", "/api/auth/session", { token });
}

/** What a sign-in with the operator token, or a sign-in link's code, answers. */
export interface OperatorSignIn {
  ok: boolean;
  /**
   * The operator token, only for the link of the start that made it: nobody
   * has seen it yet, and the server keeps just its SHA-256.
   */
  operator_token?: string;
}

/**
 * Makes a new operator token, which turns sign-in on when it was off. The
 * answer is the only time it is shown; this browser stays signed in.
 */
export function newOperatorToken(): Promise<{ token: string }> {
  return request<{ token: string }>("POST", "/api/admin/operator-token", {});
}

/**
 * Signs a user account in; the server sets an HttpOnly session cookie. An
 * account with a passkey gets a second step instead (second_factor), which
 * finishPasskeySignIn completes.
 */
export function signInWithPassword(username: string, password: string): Promise<PasswordSignInResult> {
  return request<PasswordSignInResult>("POST", "/api/auth/login", { username, password });
}

/** A challenge to sign in with any passkey this site holds (no username). */
export function passkeySignInOptions(): Promise<PasskeyChallenge> {
  return request<PasskeyChallenge>("POST", "/api/auth/passkey/options", {});
}

/**
 * Finishes a passkey sign-in, passwordless or the second step after a
 * password: the server sets the session cookie.
 */
export function finishPasskeySignIn(flow: string, credential: unknown): Promise<{ user: User }> {
  return request<{ user: User }>("POST", "/api/auth/passkey", { flow, credential });
}

/**
 * Starts single sign-on: navigate the browser to url. The provider sends it
 * back to next (a path on this server) signed in, or with ?sign_in_error=.
 */
export function startOidcSignIn(next?: string): Promise<{ url: string }> {
  return request<{ url: string }>("POST", "/api/auth/oidc/start", next ? { next } : {});
}

/** Ends this browser's session and drops both sign-in cookies. */
export function signOut(): Promise<{ ok: boolean }> {
  return request<{ ok: boolean }>("POST", "/api/auth/logout", {});
}

/* ── Users (admin) and your own account ─────────────────────────────────── */

export function listUsers(signal?: AbortSignal): Promise<{ users: User[] }> {
  return request<{ users: User[] }>("GET", "/api/users", undefined, signal);
}

export function listUserDirectory(signal?: AbortSignal): Promise<{ users: UserDirectoryEntry[] }> {
  return request<{ users: UserDirectoryEntry[] }>("GET", "/api/users/directory", undefined, signal);
}

/** Adds an account. The first must be an admin, and signs this browser in as it. */
export function createUser(input: CreateUserInput): Promise<User> {
  return request<User>("POST", "/api/users", input);
}

export function updateUser(id: string, input: UpdateUserInput): Promise<User> {
  return request<User>("PATCH", `/api/users/${encodeURIComponent(id)}`, input);
}

export function deleteUser(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", `/api/users/${encodeURIComponent(id)}`);
}

/** The signed-in account, with its passkey and identity counts and recovery window. */
export function getMe(signal?: AbortSignal): Promise<User> {
  return request<User>("GET", "/api/me", undefined, signal);
}

/** Changes the person's own display name or timezone ("" follows the browser). */
export function updateMe(input: { display_name?: string; timezone?: string }): Promise<User> {
  return request<User>("PATCH", "/api/me", input);
}

/** Changes your password; every other browser is signed out. */
export function changeMyPassword(currentPassword: string, newPassword: string): Promise<{ ok: boolean }> {
  return request<{ ok: boolean }>("POST", "/api/me/password", {
    current_password: currentPassword,
    new_password: newPassword,
  });
}

export function listMySessions(signal?: AbortSignal): Promise<{ sessions: UserSession[] }> {
  return request<{ sessions: UserSession[] }>("GET", "/api/me/sessions", undefined, signal);
}

export function endMySession(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", `/api/me/sessions/${encodeURIComponent(id)}`);
}

export function endMyOtherSessions(): Promise<{ ended: number }> {
  return request<{ ended: number }>("POST", "/api/me/sessions/sign-out-others", {});
}

export function listMyTokens(signal?: AbortSignal): Promise<{ tokens: UserToken[] }> {
  return request<{ tokens: UserToken[] }>("GET", "/api/me/tokens", undefined, signal);
}

export function createMyToken(input: { name: string; expires_in_days?: number }): Promise<CreatedUserToken> {
  return request<CreatedUserToken>("POST", "/api/me/tokens", input);
}

export function revokeMyToken(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", `/api/me/tokens/${encodeURIComponent(id)}`);
}

/* ── Your sign-in methods: passkeys and single sign-on ────────── */

export function listMyPasskeys(signal?: AbortSignal): Promise<{ passkeys: Passkey[] }> {
  return request<{ passkeys: Passkey[] }>("GET", "/api/me/passkeys", undefined, signal);
}

/** Creation options for a new passkey on this account, at this address. */
export function myPasskeyOptions(): Promise<PasskeyChallenge> {
  return request<PasskeyChallenge>("POST", "/api/me/passkeys/options", {});
}

/**
 * Stores the passkey the browser created for flow. A name is 1–80
 * characters. confirm_key: an admin's passkey that can open the secrets key
 * once it answers secretsKeyPasskeyOptions.
 */
export function addMyPasskey(input: {
  flow: string;
  name: string;
  credential: unknown;
}): Promise<Passkey & { confirm_key?: boolean }> {
  return request<Passkey & { confirm_key?: boolean }>("POST", "/api/me/passkeys", input);
}

export function renameMyPasskey(id: string, name: string): Promise<Passkey> {
  return request<Passkey>("PATCH", `/api/me/passkeys/${encodeURIComponent(id)}`, { name });
}

/**
 * 400 invalid_input when it is the account's last way to sign in, 409 when
 * nothing else opens the secrets key.
 */
export function deleteMyPasskey(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", `/api/me/passkeys/${encodeURIComponent(id)}`);
}

export function listMyIdentities(signal?: AbortSignal): Promise<{ identities: SignInIdentity[] }> {
  return request<{ identities: SignInIdentity[] }>("GET", "/api/me/identities", undefined, signal);
}

/**
 * Starts linking the single sign-on provider's identity to this account:
 * navigate the browser to url. It comes back to next with ?sso_linked=1, or
 * with ?sign_in_error=.
 */
export function linkMyOidcIdentity(next?: string): Promise<{ url: string }> {
  return request<{ url: string }>("POST", "/api/me/identities/oidc", next ? { next } : {});
}

/** 400 invalid_input when it is the account's last way to sign in. */
export function unlinkMyIdentity(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", `/api/me/identities/${encodeURIComponent(id)}`);
}

/* ── Sign-in methods (admin) ───────────────────────────────────── */

export function getSignInSettings(signal?: AbortSignal): Promise<SignInSettings> {
  return request<SignInSettings>("GET", "/api/admin/sign-in", undefined, signal);
}

/**
 * Changes the live auth.require and auth.oidc settings; resetSettings with
 * those keys returns them to config.toml. require "strong" from an account
 * with no passkey and no linked identity is 400 invalid_input.
 */
export function updateSignInSettings(patch: SignInSettingsPatch): Promise<SignInSettings> {
  return request<SignInSettings>("PATCH", "/api/admin/sign-in", patch);
}

/** Seals the provider's client secret (write-only); 503 secrets_locked while the key is locked. */
export function setOidcClientSecret(secret: string): Promise<SignInSettings> {
  return request<SignInSettings>("PUT", "/api/admin/sign-in/oidc-secret", { secret });
}

/** Without a secret Platform is a public client (PKCE only). */
export function deleteOidcClientSecret(): Promise<SignInSettings> {
  return request<SignInSettings>("DELETE", "/api/admin/sign-in/oidc-secret");
}

/** Reads the saved issuer's discovery document and keys. */
export function checkOidcProvider(): Promise<OidcCheckResult> {
  return request<OidcCheckResult>("POST", "/api/admin/sign-in/oidc-check", {});
}

/* ── Dictation (admin) ─────────────────────────────────────────── */

export function getVoiceSettings(signal?: AbortSignal): Promise<VoiceSettings> {
  return request<VoiceSettings>("GET", "/api/admin/voice", undefined, signal);
}

/**
 * Changes the live voice setting (the endpoint's four fields); resetSettings
 * with "voice" returns it to config.toml. Applies without a restart.
 */
export function updateVoiceSettings(patch: VoiceSettingsPatch): Promise<VoiceSettings> {
  return request<VoiceSettings>("PATCH", "/api/admin/voice", patch);
}

/**
 * Seals a hosted endpoint's key for the saved endpoint (write-only); 409
 * conflict while no endpoint is saved, 503 secrets_locked while the key is
 * locked.
 */
export function setVoiceKey(key: string): Promise<VoiceSettings> {
  return request<VoiceSettings>("PUT", "/api/admin/voice/key", { key });
}

/** Removes the sealed key; config.toml's api_key_file, when set, applies again. */
export function deleteVoiceKey(): Promise<VoiceSettings> {
  return request<VoiceSettings>("DELETE", "/api/admin/voice/key");
}

/** Sends a second of silence to the saved endpoint; 409 voice_off, 503 network_offline, 429 voice_busy. */
export function testVoiceEndpoint(): Promise<VoiceTestResult> {
  return request<VoiceTestResult>("POST", "/api/admin/voice/test", {});
}

export function getDashboard(signal?: AbortSignal): Promise<Dashboard> {
  return request<Dashboard>("GET", "/api/dashboard", undefined, signal);
}

/**
 * The system checks `delta-agent doctor` prints. Without fresh the server's last
 * report answers at once; fresh runs them again (a few seconds), and deep
 * adds the probes that start containers.
 */
export function getHealthChecks(
  options: { fresh?: boolean; deep?: boolean } = {},
  signal?: AbortSignal,
): Promise<HealthReport> {
  return request<HealthReport>(
    "GET",
    `/api/health/checks${query({ fresh: options.fresh ? 1 : undefined, deep: options.deep ? 1 : undefined })}`,
    undefined,
    signal,
  );
}

/** What a fix the server performed says it did; message_msg words it for the panel. */
export interface HealthFixResult {
  ok: boolean;
  message: string;
  message_msg?: ServerMessage;
}

/** Runs a fix the server performs itself (a check's fix.action). */
export function runHealthFix(action: string): Promise<HealthFixResult> {
  return request<HealthFixResult>("POST", "/api/health/fix", { action });
}

/** The diagnostics file: versions, paths and the checks as doctor prints them. */
export function diagnosticsDownloadUrl(): string {
  return apiUrl("/api/health/diagnostics");
}

/** GET /api/support/report: what Report a problem fills an issue's form with. */
export interface SupportReport {
  /** The tracker's issues page ([support] issue_url or the release's own); "" for none. */
  issue_url: string;
  /** issue_url is Delta Agent's public tracker: anyone can read the issue. */
  issue_public: boolean;
  /** The environment in Markdown: versions and the checks' counts, redacted. */
  summary: string;
  version: string;
}

export function getSupportReport(signal?: AbortSignal): Promise<SupportReport> {
  return request<SupportReport>("GET", "/api/support/report", undefined, signal);
}

export interface SupportBundleOptions {
  /** A task whose runs and timeline go in the bundle. */
  task?: string;
  /** With task: its title, brief and conversation too. */
  messages?: boolean;
}

/**
 * Builds the bug report bundle (GET /api/support/bundle) and saves it as a
 * download. Returns the file's name. Nothing is sent anywhere: the person
 * attaches the file themselves. The in-browser mock saves a text file.
 */
export async function downloadSupportBundle(options: SupportBundleOptions): Promise<string> {
  const path = `/api/support/bundle${query({ task: options.task, messages: options.messages ? "1" : undefined })}`;
  let blob: Blob;
  let name: string;
  if (isMockMode()) {
    const { mockRequest } = await loadMock();
    const response: MockResponse = await mockRequest("GET", path, undefined, activeProjectId);
    if (response.status >= 400) {
      throw parseError(response.status, response.body, t("error.fallback.requestFailed"));
    }
    const body = response.body as { file_name: string; text: string };
    blob = new Blob([body.text], { type: "text/plain" });
    name = body.file_name;
  } else {
    const response = await fetch(apiUrl(path), {
      headers: { Accept: "application/zip, application/json" },
      credentials: "same-origin",
    });
    if (!response.ok) {
      // Throws the error envelope as an ApiError.
      await readResponse<unknown>(response, path);
    }
    blob = await response.blob();
    name =
      /filename="([^"]+)"/.exec(response.headers.get("Content-Disposition") ?? "")?.[1] ?? "platform-bug-report.zip";
  }
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = name;
  anchor.rel = "noopener";
  anchor.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  return name;
}

/**
 * Plan usage limits for Claude, Codex and OpenCode Go. Claude's are what
 * Claude Code reported in a run; for the others the server reads local agent
 * credentials and state. An unavailable provider is a normal answer.
 * `refresh` bypasses the server's cache for an explicit user refresh.
 */
export function getLimits(
  signal?: AbortSignal,
  refresh = false,
): Promise<LimitsSnapshot> {
  return request<LimitsSnapshot>(
    "GET",
    `/api/limits${refresh ? "?refresh=1" : ""}`,
    undefined,
    signal,
  );
}

export function redeemUsageReset(input: {
  kind: string;
  account?: string;
  reset_id: string;
  remaining: number;
  request_id: string;
}): Promise<ProviderLimits> {
  return request<ProviderLimits>("POST", "/api/limits/reset", input);
}

/** The filters shared by GET /api/tasks and GET /api/tasks/counts. */
export interface TaskListFilters {
  repo?: string;
  /** Tasks an archived named agent worked on. */
  profile_id?: string;
  q?: string;
  agent_kind?: string;
  /** Only questions about the code. */
  question?: boolean;
}

export interface ListTasksParams extends TaskListFilters {
  status?: TaskStatus | string;
  /** "asc" sorts by last update oldest first; default is newest first. */
  sort?: "asc" | "desc";
  limit?: number;
  offset?: number;
}

export function listTasks(
  params: ListTasksParams = {},
  signal?: AbortSignal,
): Promise<{ tasks: TaskSummary[] }> {
  const path = `/api/tasks${query({
    status: params.status,
    question: params.question ? "true" : undefined,
    repo: params.repo,
    profile_id: params.profile_id,
    agent_kind: params.agent_kind,
    q: params.q,
    sort: params.sort,
    limit: params.limit,
    offset: params.offset,
  })}`;
  return request<{ tasks: TaskSummary[] }>("GET", path, undefined, signal);
}

/**
 * How many tasks match the list filters, per status and in total. A question
 * about the code that is in review is in total and questions, not in
 * counts.review, unless the filters ask for questions.
 */
export interface TaskCounts {
  counts: Record<TaskStatus, number>;
  total: number;
  /** Questions about the code, in any status. Absent on older servers. */
  questions?: number;
}

/** GET /api/tasks/counts: segment counts for the Tasks page's filters. */
export function getTaskCounts(
  params: TaskListFilters = {},
  signal?: AbortSignal,
): Promise<TaskCounts> {
  const path = `/api/tasks/counts${query({
    question: params.question ? "true" : undefined,
    repo: params.repo,
    profile_id: params.profile_id,
    agent_kind: params.agent_kind,
    q: params.q,
  })}`;
  return request<TaskCounts>("GET", path, undefined, signal);
}

/** GET /api/tasks/titles?ids=: titles of existing task ids, up to 500. */
export function getTaskTitles(
  ids: string[],
  signal?: AbortSignal,
): Promise<{ titles: Record<string, string> }> {
  const path = `/api/tasks/titles${query({ ids: ids.join(",") })}`;
  return request<{ titles: Record<string, string> }>("GET", path, undefined, signal);
}

export function createTask(input: CreateTaskInput): Promise<Task> {
  return request<Task>("POST", "/api/tasks", input);
}

export function getTask(id: string, signal?: AbortSignal): Promise<Task> {
  return request<Task>("GET", `/api/tasks/${encodeURIComponent(id)}`, undefined, signal);
}

/**
 * Edits a queued task the queue has not admitted, or renames a task in any
 * other status (any other field then answers 409 illegal_transition).
 */
export function updateTask(id: string, input: UpdateTaskInput): Promise<Task> {
  return request<Task>("PATCH", `/api/tasks/${encodeURIComponent(id)}`, input);
}

/**
 * Deletes a queued or finished (done, failed, stopped) task with its runs,
 * conversation and timeline; artifacts survive. 409 task_in_use while other
 * work depends on it, 409 worktree_exists while its worktree is on disk or
 * cannot be inspected.
 */
export function deleteTask(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", `/api/tasks/${encodeURIComponent(id)}`);
}

/**
 * Starts a task now. A queued task whose account is out of plan usage is
 * refused with 409 usage_exhausted unless `force` is set.
 */
export function startTask(id: string, options: { force?: boolean } = {}): Promise<Task> {
  return request<Task>(
    "POST",
    `/api/tasks/${encodeURIComponent(id)}/start`,
    options.force ? { force: true } : {},
  );
}

export function stopTask(id: string): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/stop`, {});
}

export function retryTask(id: string): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/retry`, {});
}

/** Where POST /api/tasks/{id}/move takes a task. */
export interface MoveTaskInput {
  /** A runner's id, or "" for this server. */
  runner_id: string;
  /** The task's folder there; empty is the project's folder there. */
  repo_path?: string;
  /**
   * Move although the machine the task leaves cannot hand over its branch
   * (it answered move_source_away): the new machine starts from its own
   * checkout.
   */
  without_branch?: boolean;
}

/**
 * Move a stopped, failed or done task to another machine and start it there:
 * its branch and uncommitted changes are copied, and the agent starts a new
 * session whose brief carries the conversation so far. A move that happened
 * but did not start answers with the start's error.
 */
export function moveTask(id: string, input: MoveTaskInput): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/move`, input);
}

/** One subscription a usage-limited task may switch to. */
export interface SwitchSubscription {
  kind: string;
  kind_label: string;
  /** "default" or a Claude account id for Claude, empty for other kinds. */
  account: string;
  label: string;
  current: boolean;
  /** For the model a switch starts with there (switchStartingModel). */
  usage: "ok" | "limited" | "unknown";
  plan?: string;
  resets_at?: string;
  windows?: LimitWindow[];
  /** Work there costs money by use: on an API key, or past its reached limit where the project allows that. */
  billing?: "api_key" | "extra_usage";
  /** The project does not allow work billed to an API key. */
  not_allowed?: boolean;
  /** A switch there can keep the agent's session (SwitchTaskInput.keep_session). */
  keeps_session?: boolean;
}

/** What to go on with after a usage limit; the person decides. */
export interface SwitchRecommendation {
  kind: string;
  kind_label: string;
  account: string;
  /** Names the subscription that pays. */
  label: string;
  model: string;
  model_label: string;
  effort?: string;
  /** It is the coding agent the task runs on now. */
  same_agent: boolean;
  headroom: TaskChoice["headroom"];
  limit?: TaskChoice["limit"];
}

/** The payload of GET /api/tasks/{id}/switch-options. */
export interface TaskSwitchOptions {
  subscriptions: SwitchSubscription[];
  /** The rest is there only for a task that a usage limit stopped. */
  limit_stop?: LimitStop;
  recommended?: SwitchRecommendation;
  /** Why nothing is recommended: all is used up, or nothing else may run it here. */
  none_reason?: "no_headroom" | "none_allowed";
  /** Without a recommendation: which subscription has room again first. */
  first_reset?: { label: string; resets_at: string };
}

export interface SwitchTaskInput {
  agent_kind: string;
  /** Claude account id ("default" or a named id); omit for other kinds. */
  agent_account?: string;
  /** Empty is the agent CLI's default. */
  agent_model?: string;
  agent_effort?: string;
  /**
   * The agent's session goes on under the other account, which shares all of
   * it with that account. Without it, or when it cannot go on, a new session
   * starts with the conversation as its brief.
   */
  keep_session?: boolean;
}

/** Subscriptions a task that hit a usage limit may switch to, with usage. */
export function getTaskSwitchOptions(
  id: string,
  signal?: AbortSignal,
): Promise<TaskSwitchOptions> {
  return request<TaskSwitchOptions>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/switch-options`,
    undefined,
    signal,
  );
}

/**
 * Switches a task that hit a usage limit to another subscription, model and
 * effort, and starts it there with the conversation carried over. A switch
 * that changed the task but did not start answers with the start's error.
 */
export function switchTask(id: string, input: SwitchTaskInput): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/switch`, input);
}

export function markTaskDone(id: string, force = false): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/done`, {
    force,
  });
}

/** Keep a task open after its merge, or no longer; the response is the refreshed task view. */
export function keepTaskOpen(id: string, keepOpen: boolean): Promise<Task> {
  return request<Task>("PUT", `/api/tasks/${encodeURIComponent(id)}/keep-open`, { keep_open: keepOpen });
}

/** Which tasks in review are merged already; asks the Git host, so it takes a moment. */
export function getMergedTasks(projectId: string, signal?: AbortSignal): Promise<MergedTasks> {
  return request<MergedTasks>("GET", `/api/projects/${encodeURIComponent(projectId)}/merged-tasks`, undefined, signal);
}

/** Record one rubric verdict; the response is the refreshed task view. */
export function setTaskRubricCheck(
  id: string,
  input: { position: number; state?: RubricState; note?: string },
): Promise<Task> {
  return request<Task>(
    "POST",
    `/api/tasks/${encodeURIComponent(id)}/rubric`,
    input,
  );
}

export function getConversation(
  id: string,
  afterSeq = 0,
  limit = 500,
  signal?: AbortSignal,
): Promise<ConversationResponse> {
  const path = `/api/tasks/${encodeURIComponent(id)}/conversation${query({
    after_seq: afterSeq,
    limit,
  })}`;
  return request<ConversationResponse>("GET", path, undefined, signal);
}

/** The newest finished reply of the task's agent as the one message, or none. */
export function getLastReply(id: string, signal?: AbortSignal): Promise<ConversationResponse> {
  return request<ConversationResponse>("GET", `/api/tasks/${encodeURIComponent(id)}/conversation?last_reply=true`, undefined, signal);
}

export function sendTaskMessage(
  id: string,
  text: string,
  artifactIds: string[] = [],
  imageIds: string[] = [],
): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/messages`, {
    text,
    ...(artifactIds.length ? { artifact_ids: artifactIds } : {}),
    ...(imageIds.length ? { image_ids: imageIds } : {}),
  });
}

/* ── Images ─────────────────────────────────────────────────────────────── */

function readAsDataUrl(file: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result ?? ""));
    reader.onerror = () => reject(reader.error ?? new Error(t("error.imageUnreadable")));
    reader.readAsDataURL(file);
  });
}

/**
 * Uploads one image for a brief or message. The server sniffs the type and
 * keeps an unclaimed upload for a day; send its id once in image_ids to attach
 * it.
 * projectId scopes the image to the task's project when it differs from the
 * active one.
 */
export async function uploadImage(
  file: File,
  projectId?: string,
  signal?: AbortSignal,
): Promise<UploadedImage> {
  const path = `/api/images${query({ project_id: projectId })}`;
  if (isMockMode()) {
    const { mockRequest } = await loadMock();
    const response: MockResponse = await mockRequest(
      "POST",
      path,
      { name: file.name, type: file.type, size: file.size, data_url: await readAsDataUrl(file) },
      activeProjectId,
    );
    if (response.status >= 400) throw parseError(response.status, response.body, t("error.fallback.uploadFailed"));
    return response.body as UploadedImage;
  }
  const form = new FormData();
  form.append("file", file, file.name || "image");
  const headers: Record<string, string> = { Accept: "application/json" };
  if (activeProjectId) headers["X-Platform-Project"] = activeProjectId;
  const response = await fetch(apiUrl(path), {
    method: "POST",
    headers,
    body: form,
    signal,
    credentials: "same-origin",
  });
  return readResponse<UploadedImage>(response, path);
}

/** Where an attached image is served; usable as an img src (cookie auth). */
export function imageUrl(id: string): string {
  const mock = isMockMode() ? loadedMock() : null;
  if (mock) return mock.mockImageUrl(id);
  return apiUrl(`/api/images/${encodeURIComponent(id)}`);
}

/**
 * What /name can reach in the task's conversation: the skills and commands
 * the agent CLIs load for its working directory, and the project's library.
 */
export function getTaskSkills(id: string, signal?: AbortSignal): Promise<{ skills: SlashSkill[] }> {
  return request<{ skills: SlashSkill[] }>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/skills`,
    undefined,
    signal,
  );
}

/**
 * Answers the dialog the agent is blocked on. A 409 with code
 * "dialog_changed" means the agent now shows something else; nothing was sent.
 */
export function answerTask(id: string, answer: DialogAnswer): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/answer`, answer);
}

export function sendTaskKeys(id: string, keys: string[]): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/keys`, {
    keys,
  });
}

export function getTerminal(
  id: string,
  lines = 200,
  signal?: AbortSignal,
): Promise<TerminalSnapshot> {
  const path = `/api/tasks/${encodeURIComponent(id)}/terminal${query({ lines })}`;
  return request<TerminalSnapshot>("GET", path, undefined, signal);
}

/**
 * GET /api/tasks/{id}/screen-capture: the latest run's screen with its ANSI
 * styling, the agent's version and what the dialog parser made of it, for a
 * bug report about a screen Platform cannot read.
 */
export interface ScreenCapture {
  format: string;
  captured_at: string;
  task_id: string;
  run_id: string;
  task_status: TaskStatus;
  /** The runtime's last report: idle, working, blocked, done or unknown. */
  agent_status?: string;
  agent_kind: string;
  agent_version?: string;
  agent_compat?: AgentCompat;
  tested?: AgentVersionRange;
  platform_version?: string;
  os: string;
  arch: string;
  /** "herdr", "direct" (the built-in terminal host) or "runner". */
  runtime: string;
  /** The parser read a dialog on this screen. */
  recognised: boolean;
  dialog_title?: string;
  /** The visible screen with ANSI styling, secrets masked. */
  screen: string;
  /** The same without styling. */
  plain: string;
}

export function captureScreen(id: string): Promise<ScreenCapture> {
  return request<ScreenCapture>("GET", `/api/tasks/${encodeURIComponent(id)}/screen-capture`);
}

/**
 * Resizes the pane of the task's latest run. Only the built-in terminal host
 * can; under herdr the server answers 501 `resize_unsupported`.
 */
export function setTerminalSize(id: string, size: TerminalSize): Promise<TerminalSize> {
  return request<TerminalSize>(
    "POST",
    `/api/tasks/${encodeURIComponent(id)}/terminal/size`,
    size,
  );
}

export function getRepos(signal?: AbortSignal): Promise<{ repos: RepoInfo[] }> {
  return request<{ repos: RepoInfo[] }>("GET", "/api/repos", undefined, signal);
}

/**
 * The configured agents (what tasks may use) and every built-in platform with
 * whether it is configured. Older servers omit platforms.
 */
export function getAgents(
  signal?: AbortSignal,
): Promise<{ agents: AgentInfo[]; platforms?: AgentPlatform[] }> {
  return request<{ agents: AgentInfo[]; platforms?: AgentPlatform[] }>(
    "GET",
    "/api/agents",
    undefined,
    signal,
  );
}

/* Share pending discovery requests. Keep unscoped and Claude account menus
   as long as the server keeps a discovered list, so a page left open names
   the version a family means now. The server caches project menus by
   directory. */
const agentModelsCache = new Map<string, Promise<AgentModels>>();
const AGENT_MODELS_TTL_MS = 5 * 60_000;

/** Drops the kept menus: a setting, a sign-in or a preference changed what they hold. */
export function forgetAgentModels(): void {
  agentModelsCache.clear();
}

/** Forgets the menus once a write that changes them is through. */
function changesAgentModels<T>(write: Promise<T>): Promise<T> {
  return write.then((saved) => {
    forgetAgentModels();
    return saved;
  });
}

/**
 * Model/effort menu for kind. For claude, account is the Claude account the
 * task runs under ("" = default); its settings decide the defaults shown.
 * project supplies the directory for OpenCode's default model and for the
 * models Claude's project settings allow, and what the person blocked for
 * work in it. runner is the remote runner the
 * task would run on ("" = this server).
 */
export function getAgentModels(
  kind: string,
  account = "",
  project = "",
  runner = "",
): Promise<AgentModels> {
  const params = {
    account: kind === "claude" ? account || undefined : undefined,
    project: project || undefined,
    runner: runner || undefined,
  };
  const path = `/api/agents/${encodeURIComponent(kind)}/models${query(params)}`;
  const key = `${isMockMode() ? "mock:" : ""}${path}`;
  const cached = agentModelsCache.get(key);
  if (cached) return cached;
  const pending = request<AgentModels>("GET", path).then(
    (data) => {
      if (params.project || params.runner || data.error) agentModelsCache.delete(key);
      else setTimeout(() => agentModelsCache.delete(key), AGENT_MODELS_TTL_MS);
      return data;
    },
    (error: unknown) => {
      agentModelsCache.delete(key);
      throw error;
    },
  );
  agentModelsCache.set(key, pending);
  return pending;
}

/* The permission-mode catalogue only changes with the server build (and the
   CLIs' own config for cli_defaults), so one answer is kept for the page's
   lifetime. A failed request is not cached. */
const permissionModesCache = new Map<string, Promise<PermissionModes>>();

/** The permission modes, their labels and each agent CLI's flags for them. */
export function getPermissionModes(): Promise<PermissionModes> {
  const key = isMockMode() ? "mock" : "live";
  const cached = permissionModesCache.get(key);
  if (cached) return cached;
  const pending = request<PermissionModes>("GET", "/api/permission-modes").catch(
    (error: unknown) => {
      permissionModesCache.delete(key);
      throw error;
    },
  );
  permissionModesCache.set(key, pending);
  return pending;
}

/**
 * Every agent account tasks can use, with the enabled platforms it can run on
 * and its effective default platform. Accounts with no enabled platform are
 * omitted.
 */
export function listAgentAccounts(
  signal?: AbortSignal,
): Promise<{ accounts: AgentAccount[] }> {
  return request<{ accounts: AgentAccount[] }>("GET", "/api/agent-accounts", undefined, signal);
}

/**
 * Store an agent account's default platform for new tasks, and the model and
 * effort on it. An absent model or effort is kept, or cleared when the
 * platform changes; "" clears it.
 */
export function setAgentAccountDefault(input: {
  kind: string;
  account: string;
  default_agent_kind: string;
  default_model?: string;
  default_effort?: string;
}): Promise<AgentAccount> {
  return request<AgentAccount>("PUT", "/api/agent-accounts", input);
}

export function listClaudeAccounts(
  signal?: AbortSignal,
): Promise<{ accounts: ClaudeAccount[] }> {
  return request<{ accounts: ClaudeAccount[] }>("GET", "/api/claude/accounts", undefined, signal);
}

export function createClaudeAccount(
  input: { label: string; config_dir?: string },
  signal?: AbortSignal,
): Promise<ClaudeAccount> {
  return request<ClaudeAccount>("POST", "/api/claude/accounts", input, signal);
}

/** Gives an account without a config directory one; 409 when it has one. */
export function setClaudeAccountFolder(id: string, config_dir: string): Promise<ClaudeAccount> {
  return request<ClaudeAccount>("PUT", `/api/claude/accounts/${encodeURIComponent(id)}/folder`, { config_dir });
}

export function deleteClaudeAccount(
  id: string,
  signal?: AbortSignal,
): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/claude/accounts/${encodeURIComponent(id)}`,
    undefined,
    signal,
  );
}

/* ── First-run setup ──────────────────────────────────────────── */

/**
 * Where an agent CLI's version falls against the range Platform was tested
 * with: "old" is older than supported, "new" newer than the newest tested.
 */
export type AgentCompat = "ok" | "old" | "new" | "unknown";

export type SignInState = "signed_in" | "signed_out" | "unknown";

/** What an agent CLI says about its own sign-in. Never an account detail. */
export interface AgentSignIn {
  state: SignInState;
  /** How it is signed in: "Claude account (Max)", "API key", "ChatGPT", or OpenCode's providers. */
  method?: string;
  /** The method as the catalogue words it; absent for a method that is only a name ("ChatGPT"). */
  method_msg?: ServerMessage;
  /** Why the state is unknown, or a caveat about it. */
  detail?: string;
  /** The detail as the catalogue words it. */
  detail_msg?: ServerMessage;
}

/** One built-in agent CLI as first-run setup sees it. */
export interface SetupAgent {
  kind: string;
  label: string;
  binary: string;
  /** On the server's PATH (always true with containers: the image has it). */
  installed: boolean;
  path?: string;
  /** Added under Settings › Subscriptions: only configured platforms run tasks. */
  configured: boolean;
  version?: string;
  /** Why version is empty. */
  version_note?: string;
  /** The version note as the catalogue words it. */
  version_note_msg?: ServerMessage;
  compat: AgentCompat;
  /** The oldest version and the newest major.minor Platform was verified with. */
  range: AgentVersionRange;
  sign_in: AgentSignIn;
  /** Signs the CLI in, run in a terminal where the agents run. */
  login_command: string;
  /** How to install a CLI that is not on PATH. */
  install?: { command: string; docs: string };
}

/** The runtime agents run in, and which backend fits this machine. */
export interface SetupRuntime {
  backend: RuntimeBackend;
  health: RuntimeHealth;
  /** The built-in terminal host runs on this operating system (Linux or macOS). */
  host_supported: boolean;
  herdr: {
    binary: string;
    installed: boolean;
    path?: string;
    version?: string;
    /** The oldest release and protocol Platform accepts. */
    min_version: string;
    protocol: number;
    /** The newest release Platform was checked with. Older servers omit it. */
    verified_version?: string;
    /** version against that range. "new": used, but not checked. */
    compat?: "ok" | "old" | "new" | "unknown";
    /** herdr's page on installing and updating it. */
    install_url?: string;
  };
  recommended: RuntimeBackend;
  /** Why that backend is recommended. */
  reason: string;
  /** The reason as the catalogue words it. */
  reason_msg?: ServerMessage;
}

/** How the API is protected. Never carries the token. */
export interface SetupAccess {
  auth: "off" | "token" | "token_sha256";
  addr: string;
  /** The server listens on loopback only. */
  loopback: boolean;
  /** [server] public_url: where other devices reach Platform; "" for this machine only. Older servers omit it. */
  public_url?: string;
  /** [server] tls: "" (Platform serves plain HTTP, maybe behind a proxy), "acme" or "files". */
  tls?: ServerTLS;
}

/** How Platform serves HTTPS itself: "" none, "acme" Let's Encrypt, "files" certificate files. */
export type ServerTLS = "" | "acme" | "files";

/** GET /api/setup. */
export interface SetupStatus {
  agents: SetupAgent[];
  runtime: SetupRuntime;
  access: SetupAccess;
  /** Where agents run, and so where they sign in. */
  isolation: "host" | "agent_user" | "container";
  agent_user?: string;
  /** When the agent CLIs were last asked. */
  checked_at: string;
}

/** What first-run setup checks. refresh asks the agent CLIs again. */
export function getSetup(refresh = false, signal?: AbortSignal): Promise<SetupStatus> {
  return request<SetupStatus>("GET", `/api/setup${refresh ? "?refresh=1" : ""}`, undefined, signal);
}

export interface CloneInput {
  /** Where the project made from the clone will run; the clone does not start without it. */
  runs_in: SandboxState;
  url: string;
  /** The branch to check out; empty is the repository's default. */
  branch?: string;
  /** The folder the clone goes in; empty is the projects root (CloneOptions.root). */
  parent?: string;
  /** The clone's folder; empty takes the repository's name. */
  name?: string;
  /** A connection whose token signs in to the URL's host over https (CloneOptions.credentials). */
  connection_id?: string;
}

/** Where git is in a clone, in the order it goes through them. */
export type ClonePhase = "connecting" | "preparing" | "receiving" | "resolving" | "checkout";

export type CloneState = "running" | "done" | "failed" | "canceled";

/** A clone for a new project, as the server runs it. */
export interface CloneJob {
  id: string;
  url: string;
  branch?: string;
  /** The clone's folder, and its folder name (the suggested project name). */
  path: string;
  name: string;
  /** The connection whose token signed in. */
  connection?: string;
  state: CloneState;
  phase: ClonePhase;
  /** Of the phase, 0 to 100; -1 when git gives none. */
  percent: number;
  /** git's own "1.20 MiB | 2.30 MiB/s" while receiving. */
  transfer?: string;
  /** Why a failed clone failed. */
  error?: string;
  started_at: string;
  ended_at?: string;
}

/** A connection a clone can sign in with; its token is never sent. */
export interface CloneCredentialOption {
  connection_id: string;
  name: string;
  /** The catalogue entry it came from (github, gitlab, …). */
  template?: string;
}

export interface CloneOptions {
  /** Where a clone goes unless another folder is chosen ([git] projects_root, else home). */
  root: string;
  /** The switched-on connections holding a token for the URL's host. */
  credentials: CloneCredentialOption[];
  /** The secrets key is locked: no connection's token can be read until it is unlocked. */
  locked?: boolean;
}

/** The projects root, and the connections that can sign in to url's host (admin). */
export function getCloneOptions(url: string, signal?: AbortSignal): Promise<CloneOptions> {
  const query = url.trim() ? `?url=${encodeURIComponent(url.trim())}` : "";
  return request<CloneOptions>("GET", `/api/projects/clone/options${query}`, undefined, signal);
}

/** Start cloning a repository into a new folder (human gate); create the project from the job's path once done. */
export function startClone(input: CloneInput): Promise<CloneJob> {
  return request<CloneJob>("POST", "/api/projects/clone", input);
}

/** A clone's state and git's progress. */
export function getCloneJob(id: string, signal?: AbortSignal): Promise<CloneJob> {
  return request<CloneJob>("GET", `/api/projects/clone/jobs/${encodeURIComponent(id)}`, undefined, signal);
}

/** Stop a running clone and remove its folder (human gate). */
export function cancelCloneJob(id: string): Promise<CloneJob> {
  return request<CloneJob>("DELETE", `/api/projects/clone/jobs/${encodeURIComponent(id)}`);
}

export interface SampleProjectInput {
  runs_in: SandboxState;
  /** The mode for tasks people start in it; absent keeps the default, cli. */
  permission_mode?: PermissionMode;
}

/**
 * Write a fresh practice repository into the data directory and create its
 * project (human gate). Each call makes a new one: sample-shop, sample-shop-2…
 */
export function createSampleProject(input: SampleProjectInput): Promise<Project> {
  return request<Project>("POST", "/api/projects/sample", input);
}

export function getSettings(signal?: AbortSignal): Promise<Settings> {
  return request<Settings>("GET", "/api/settings", undefined, signal);
}

/** Change live settings; every key applies or none does. */
export function updateSettings(patch: SettingsPatch): Promise<Settings> {
  return changesAgentModels(request<Settings>("PATCH", "/api/settings", patch));
}

/** Drop overrides so config.toml applies again. */
export function resetSettings(keys: string[]): Promise<Settings> {
  return changesAgentModels(request<Settings>("POST", "/api/settings/reset", { keys }));
}

/* ── Updates: release check and What's new ─────────────────────────────── */

/** The current release check status and cached latest release. */
export function getUpdates(signal?: AbortSignal): Promise<UpdateStatus> {
  return request<UpdateStatus>("GET", "/api/updates", undefined, signal);
}

/**
 * Run a manual release check (admin, human gate). A fetch or parse failure is
 * recorded in the returned status's last_error; offline mode is 409 and a build
 * with no manifest URL is 503.
 */
export function checkUpdates(): Promise<UpdateStatus> {
  return request<UpdateStatus>("POST", "/api/updates/check", {});
}

/** The embedded release notes for the running version, and whether unseen. */
export function getWhatsNew(signal?: AbortSignal): Promise<WhatsNew> {
  return request<WhatsNew>("GET", "/api/updates/whats-new", undefined, signal);
}

/** Acknowledge the running version's release notes (operator, not viewer). */
export function markWhatsNewSeen(): Promise<WhatsNew> {
  return request<WhatsNew>("POST", "/api/updates/whats-new/seen", {});
}

/* ── Data: backups and the JSON export ──────────────────────────────────── */

/** Why a copy was taken, from its file name. */
export type BackupKind = "manual" | "migration" | "restore" | "daily" | "weekly" | "other";

/** One database copy in [storage] backup_dir. */
export interface Backup {
  name: string;
  path: string;
  bytes: number;
  modified_at: string;
  kind: BackupKind;
  /** A .db.zst archive, or an older .db.gz copy; false for raw .db files. */
  compressed: boolean;
  /** The newest migration the copy records; 0 when it could not be read. */
  schema_version: number;
  /** For a pre-migration copy: the schema the upgrade went on to. */
  migrated_to?: number;
  /** This build can run the copy: `delta-agent restore` accepts it. */
  restorable: boolean;
  error?: string;
}

export interface BackupList {
  dir: string;
  /** The live database file. */
  db: string;
  /** The live database file's size on disk. */
  db_bytes: number;
  /** Bytes free pages inside the live database file hold; `delta-agent db compact` reclaims them. */
  db_free_bytes: number;
  /** The newest migration this server embeds (the live database's). */
  schema_version: number;
  /** [storage] migration_backups: pre-migration copies kept; 0 takes none. */
  keep_migration_backups: number;
  /** [storage] manual_backups: manual copies kept; 0 keeps all. */
  keep_manual_backups: number;
  /** [storage] backup_time: local HH:MM of scheduled backups; "" = off. */
  backup_time: string;
  /** [storage] daily_backups: scheduled daily copies kept; 0 takes none. */
  keep_daily_backups: number;
  /** [storage] weekly_backups: scheduled weekly copies kept; 0 takes none. */
  keep_weekly_backups: number;
  /** Next scheduled backup run; absent when scheduled backups are off. */
  next_backup_at?: string;
  secrets_key: string;
  /** Newest first. */
  backups: Backup[];
}

export function listBackups(signal?: AbortSignal): Promise<BackupList> {
  return request<BackupList>("GET", "/api/admin/backups", undefined, signal);
}

/** Writes a consistent database copy into the backup directory now. */
export function createBackup(): Promise<Backup> {
  return request<Backup>("POST", "/api/admin/backup", {});
}

/** Deletes one backup file from the backup directory. */
export function deleteBackup(name: string): Promise<{ deleted: boolean; name: string }> {
  return request<{ deleted: boolean; name: string }>(
    "DELETE",
    `/api/admin/backups/${encodeURIComponent(name)}`,
  );
}

/** The download URL of one backup, an attachment the session cookie opens. */
export function backupDownloadUrl(name: string): string {
  return apiUrl(`/api/admin/backups/${encodeURIComponent(name)}`);
}

/** The full JSON export as an attachment; it leaves connections and secrets out. */
export function exportDownloadUrl(): string {
  return apiUrl("/api/admin/export");
}

/* ── Phase 3: queue, worktrees, templates, search ───────────────────────── */

export function getQueue(signal?: AbortSignal): Promise<{ tasks: TaskSummary[] }> {
  return request<{ tasks: TaskSummary[] }>("GET", "/api/queue", undefined, signal);
}

/**
 * Gives the listed queued tasks the listed order within the slots they hold.
 * Admission stays priority band first, so the order applies inside a band.
 * Answers with the queue in its new admission order.
 */
export function reorderQueue(taskIds: string[]): Promise<{ tasks: TaskSummary[] }> {
  return request<{ tasks: TaskSummary[] }>("POST", "/api/queue/order", { task_ids: taskIds });
}

export function getTemplates(signal?: AbortSignal): Promise<{ templates: Template[] }> {
  return request<{ templates: Template[] }>("GET", "/api/templates", undefined, signal);
}

export function createTemplate(input: {
  name: string;
  prompt: string;
  repo_path?: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  /**
   * Claude account pin: "" or omission leaves the template unpinned,
   * "default" explicitly pins Default, and a named id pins that existing
   * account. Non-empty values require an agent_kind that runs on a Claude
   * account (claude, or opencode with a claude-agent/<model> model).
   */
  agent_account?: string;
  worktree?: boolean;
  /** A PermissionMode id; omitted or "" inherits. */
  permission_mode?: string;
}): Promise<Template> {
  return request<Template>("POST", "/api/templates", input);
}

export function updateTemplate(
  id: string,
  input: {
    name?: string;
    prompt?: string;
    repo_path?: string;
    agent_kind?: string;
    agent_model?: string;
    agent_effort?: string;
    /**
     * "" clears the pin and restores deferral; "default" explicitly pins
     * Default; a named id pins that existing account. Non-empty values require
     * an agent_kind that runs on a Claude account (claude, or opencode with a
     * claude-agent/<model> model). Omission preserves the pin unless the kind
     * or model switches off a Claude account. Naming this field revalidates
     * it; unrelated updates may preserve a removed named account, but new
     * tasks remain refused.
     */
    agent_account?: string;
    worktree?: boolean;
    /** A PermissionMode id; "" clears to inherit, omitted keeps. */
    permission_mode?: string;
  },
): Promise<Template> {
  return request<Template>("PATCH", `/api/templates/${encodeURIComponent(id)}`, input);
}

export function deleteTemplate(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/templates/${encodeURIComponent(id)}`,
  );
}

export function getTaskDiff(id: string, signal?: AbortSignal): Promise<DiffResult> {
  return request<DiffResult>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/diff`,
    undefined,
    signal,
  );
}

/** One commit in a list. */
export interface CommitLine {
  id: string;
  subject: string;
  author?: string;
  at: string;
}

/** Why a commit was kept apart from the task's branch; empty for an earlier one. */
export type KeptReason = "rewritten" | "diverged" | "in_use" | "elsewhere";

/** A commit of the agent that is kept apart, compared with the task's branch. */
export interface KeptCommit {
  commit: string;
  ref: string;
  reason?: KeptReason | string;
  /** The branch the agent committed on, when that was another one. */
  branch?: string;
  /** Nothing merges or publishes the task before a person settled it. */
  waiting: boolean;
  subject: string;
  author?: string;
  at: string;
  /** What the branch gets when it is put on this commit, newest first; the lists are capped. */
  gains: CommitLine[];
  gain_count: number;
  /** What is no longer on the branch then. */
  loses: CommitLine[];
  lose_count: number;
  /** The branch was pushed with commits this one lacks: a next push is refused. */
  push_refused?: boolean;
}

export interface KeptCommits {
  /** The task's branch; absent for a detached HEAD. */
  branch?: string;
  /** The commit it is on. */
  tip?: string;
  /** Why the branch cannot be put on any of them: in_use, switched, no_branch or protected. */
  refused?: string;
  refused_by?: string;
  commits: KeptCommit[];
  /** The agent is at work: a person chooses after its turn. */
  busy?: boolean;
}

/** The agent's commits that were kept apart from the task's branch, the waiting ones first. */
export function getKeptCommits(id: string, signal?: AbortSignal): Promise<KeptCommits> {
  return request<KeptCommits>("GET", `/api/tasks/${encodeURIComponent(id)}/kept-commits`, undefined, signal);
}

/** What changes on the branch, seen at tip, when it is put on a kept commit. */
export function getKeptCommitDiff(id: string, commit: string, tip: string, signal?: AbortSignal): Promise<DiffResult> {
  return request<DiffResult>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/kept-commits/${encodeURIComponent(commit)}/diff?tip=${encodeURIComponent(tip)}`,
    undefined,
    signal,
  );
}

/**
 * Puts the task's branch on a kept commit, or drops the commit. branch and tip
 * are what the person saw: 409 kept_commit_changed when either moved, with
 * nothing changed. A human gate.
 */
export function settleKeptCommit(
  id: string,
  commit: string,
  input: { action: "use" | "drop"; branch: string; tip: string },
): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/kept-commits/${encodeURIComponent(commit)}`, input);
}

/**
 * Merges the task's branch: a worktree branch into its recorded base, or a
 * shared-checkout task's branch into the repository's default branch. base
 * overrides the target. A human gate.
 */
export function mergeTask(id: string, base?: string): Promise<MergeResult> {
  return request<MergeResult>(
    "POST",
    `/api/tasks/${encodeURIComponent(id)}/merge`,
    base ? { base } : {},
  );
}

/**
 * The branch a task worked on, compared with its base. 409 no_branch when the
 * task has none (it ran in the shared checkout on the base branch, detached,
 * or never started); 404 when the branch was deleted.
 */
export function getTaskBranch(id: string, signal?: AbortSignal): Promise<TaskBranch> {
  return request<TaskBranch>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/branch`,
    undefined,
    signal,
  );
}

/** Local branches and worktrees of the active project, compared with base. */
export function listBranches(base?: string, signal?: AbortSignal): Promise<BranchReport> {
  const query = base ? `?base=${encodeURIComponent(base)}` : "";
  return request<BranchReport>("GET", `/api/branches${query}`, undefined, signal);
}

/** Merges a branch into base (the repository default when omitted). A human gate. */
export function mergeBranch(input: {
  /** The remote runner the repository is on; absent for this server. */
  runner_id?: string;
  repo: string;
  branch: string;
  base?: string;
}): Promise<MergeResult> {
  return request<MergeResult>("POST", "/api/branches/merge", input);
}

export function getBranchPullRequestTarget(
  input: { runner_id?: string; repo: string; branch: string; base?: string },
  signal?: AbortSignal,
): Promise<PullRequestTarget> {
  const params = new URLSearchParams({ repo: input.repo, branch: input.branch });
  if (input.runner_id) params.set("runner_id", input.runner_id);
  if (input.base) params.set("base", input.base);
  return request<PullRequestTarget>("GET", `/api/branches/pr?${params}`, undefined, signal);
}

/**
 * Pushes a branch and opens a pull/merge request. An empty title uses the
 * owning task's title (one owner) or the branch name. A human gate.
 */
export function openBranchPullRequest(input: {
  runner_id?: string;
  repo: string;
  branch: string;
  base?: string;
  title?: string;
  body?: string;
  provider?: RequestProvider;
  expected?: RequestDestination;
}): Promise<PullRequestResult> {
  return request<PullRequestResult>("POST", "/api/branches/pr", input);
}

/**
 * Removes a branch's worktree and/or deletes the branch. force removes a dirty
 * worktree and deletes a branch with unmerged commits (409 worktree_dirty /
 * branch_unmerged without it). A detached worktree is named by `worktree`.
 */
export function cleanupBranch(input: {
  runner_id?: string;
  repo: string;
  branch?: string;
  worktree?: string;
  base?: string;
  remove_worktree?: boolean;
  delete_branch?: boolean;
  force?: boolean;
}): Promise<BranchCleanupResult> {
  return request<BranchCleanupResult>("POST", "/api/branches/cleanup", input);
}

/**
 * Cleans up the merged rows the human confirmed: removes each one's worktree
 * and deletes its branch, never forced. The server judges every row again and
 * leaves one alone, with a reason, while a task that worked on it is not
 * done, failed or stopped. A human gate.
 */
export function cleanupMergedBranches(input: {
  base?: string;
  items: BranchCleanupItem[];
}): Promise<BranchCleanupMergedResult> {
  return request<BranchCleanupMergedResult>("POST", "/api/branches/cleanup-merged", input);
}

/**
 * The pull and merge requests the active project's tasks opened, newest
 * first, with each one's last read status. Database only: it never waits on
 * gh, glab or az.
 */
export function listPullRequests(signal?: AbortSignal): Promise<PullRequestReport> {
  return request<PullRequestReport>("GET", "/api/pull-requests", undefined, signal);
}

/**
 * Reads one request's status, as getPullRequestStatuses does. project is the
 * project whose task recorded it, when that is not the selected one.
 */
export function getPullRequestStatus(
  url: string,
  refresh = false,
  signal?: AbortSignal,
  project?: string,
): Promise<PullRequestStatus> {
  const params = new URLSearchParams({ url });
  if (project) params.set("project_id", project);
  if (refresh) params.set("refresh", "1");
  return request<PullRequestStatus>("GET", `/api/pull-requests/status?${params}`, undefined, signal);
}

/**
 * Reads requests' state, reviews, comments and CI from their providers (gh,
 * glab or az), at most 50 per call. Requests of one GitHub host or GitLab
 * project share a provider call; az takes seconds per request. A recent status
 * is reused unless refresh is set. A missing or signed-out CLI comes back in a
 * status's `error`, not as a failure.
 */
export function getPullRequestStatuses(
  urls: string[],
  refresh = false,
  signal?: AbortSignal,
): Promise<PullRequestStatusReport> {
  const params = new URLSearchParams(urls.map((url) => ["url", url]));
  if (refresh) params.set("refresh", "1");
  return request<PullRequestStatusReport>("GET", `/api/pull-requests/statuses?${params}`, undefined, signal);
}

/**
 * Previews a task’s push and request target without contacting the forge.
 */
export function getPullRequestTarget(id: string, signal?: AbortSignal): Promise<PullRequestTarget> {
  return request<PullRequestTarget>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/pr`,
    undefined,
    signal,
  );
}

export function openPullRequest(
  id: string,
  input: { title?: string; body?: string; provider?: RequestProvider; expected?: RequestDestination },
): Promise<PullRequestResult> {
  return request<PullRequestResult>("POST", `/api/tasks/${encodeURIComponent(id)}/pr`, input);
}

export function cleanupTask(id: string, force = false): Promise<CleanupResult> {
  return request<CleanupResult>("POST", `/api/tasks/${encodeURIComponent(id)}/cleanup`, {
    force,
  });
}

/* ---------- bake-offs ---------- */

/** One agent configuration of a bake-off. */
export interface BakeOffContenderInput {
  agent_kind: string;
  /** Absent or "" is the CLI's default. */
  agent_model?: string;
  agent_effort?: string;
  /**
   * Claude account id ("default" or a named id); send "" for accounts that
   * store none (ChatGPT, OpenCode Go, Mistral, Google, Antigravity CLI or a
   * custom agent). Absent, "" or "default" is the default account.
   */
  agent_account?: string;
  /** As on a task: absent takes [agents] platform_core. */
  platform_core?: boolean;
  /** As on a task: absent takes [agents] autocompact_tokens. */
  autocompact_tokens?: number;
}

/**
 * POST /api/bake-offs. Everything but the contenders is shared. Each image is
 * copied privately for every contender.
 */
export interface CreateBakeOffInput {
  title?: string;
  prompt: string;
  project_id?: string;
  repo_path?: string;
  skill_ids?: string[];
  memory_ids?: string[];
  rubric_id?: string;
  artifact_ids?: string[];
  image_ids?: string[];
  issue_id?: string;
  depends_on?: string;
  autostart?: boolean;
  /** Every contender's permission mode; absent inherits, as on a task. */
  permission_mode?: string;
  /** Two or three distinct configurations. */
  contenders: BakeOffContenderInput[];
  /** Only in a project that runs its tasks in the sandbox. */
  sandbox?: SandboxInput;
}

/** What keeping or closing a bake-off did. */
export interface BakeOffDecision {
  /** The kept contender; absent when closed. */
  task_id?: string;
  /** The human closed the bake-off without keeping a contender. */
  closed?: boolean;
  /** When the keep or close was recorded; absent on older decisions. */
  decided_at?: string;
  /** The kept branch was merged into the base checkout. */
  merged: boolean;
  branch?: string;
  base_branch?: string;
  discarded: BakeOffDiscard[];
}

/** A contender not kept: stopped when non-terminal, worktree removed, branch kept. */
export interface BakeOffDiscard {
  task_id: string;
  prior_status: TaskStatus;
  stopped: boolean;
  worktree_path?: string;
  branch?: string;
  worktree_removed: boolean;
  /** Why a step failed; the decision stands. */
  error?: string;
}

export interface BakeOff {
  id: string;
  project_id?: string;
  title: string;
  /** The brief every contender received. */
  prompt: string;
  repo_path: string;
  issue_id?: string;
  /** Contenders in creation order; a deleted one keeps its place. */
  task_ids: string[];
  /** Absent when the bake-off was closed without a winner. */
  kept_task_id?: string;
  /** When a contender was kept; absent on a close. */
  kept_at?: string;
  decision?: BakeOffDecision;
  /** When every contender had first settled and its one notification went out. */
  ready_at?: string;
  created_at: string;
  updated_at: string;
}

/**
 * Where a bake-off stands: a contender still works (running), all have
 * settled (ready to compare), or a human decided (kept, closed).
 */
export type BakeOffState = "running" | "ready" | "kept" | "closed";

/** One contender as a lamp and a name. */
export interface BakeOffContenderStatus {
  task_id: string;
  label: string;
  label_msg?: ServerMessage;
  agent_kind?: string;
  /** Absent once the contender's task was deleted. */
  status?: TaskStatus;
  deleted?: boolean;
}

/** How far a bake-off is, outside its comparison page. */
export interface BakeOffProgress {
  state: BakeOffState;
  /** Contenders that left the active states, deleted ones included. */
  settled: number;
  contenders: BakeOffContenderStatus[];
}

/** One row of GET /api/bake-offs. */
export interface BakeOffListItem extends BakeOff, BakeOffProgress {}

/** An undecided bake-off on the dashboard and in the waiting-on-me view. */
export interface OpenBakeOff extends BakeOffProgress {
  id: string;
  project_id?: string;
  title: string;
  repo_path: string;
  ready_at?: string;
  created_at: string;
  last_activity_at: string;
}

export interface BakeOffDiffStats {
  mode: DiffMode | string;
  branch: string;
  base_commit?: string;
  files: DiffFile[];
  additions: number;
  deletions: number;
}

export interface BakeOffUsage {
  cost_usd: number;
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  runs: number;
  /** False while no run reported usage. */
  reported: boolean;
  /**
   * The first measured run's start, the largest peak, the rest summed over
   * runs. Absent while no run has context figures, and on older servers.
   */
  context?: RunContext;
}

/** Seconds. Active is wall-clock minus time spent waiting on the human. */
export interface BakeOffDurations {
  queued_seconds: number;
  wall_seconds: number;
  active_seconds: number;
  waiting_seconds: number;
}

/** One comparison column. */
export interface BakeOffContender {
  task_id: string;
  /** "claude · opus · high · Work". */
  label: string;
  /** The label as the catalogue words it ("default model"); older servers omit it. */
  label_msg?: ServerMessage;
  deleted?: boolean;
  task?: Task;
  /** Stats only; getTaskDiff has the patch. */
  diff?: BakeOffDiffStats;
  diff_error?: string;
  /** diff_error as the catalogue words it, when it is not a raw error. */
  diff_error_msg?: ServerMessage;
  usage: BakeOffUsage;
  durations: BakeOffDurations;
  /** The agent's last reply, capped at 8 KiB. */
  final_reply?: string;
}

export interface BakeOffView extends BakeOff {
  contenders: BakeOffContender[];
}

export function createBakeOff(input: CreateBakeOffInput): Promise<BakeOffView> {
  return request<BakeOffView>("POST", "/api/bake-offs", input);
}

export function listBakeOffs(
  params: { limit?: number } = {},
  signal?: AbortSignal,
): Promise<{ bake_offs: BakeOffListItem[] }> {
  return request<{ bake_offs: BakeOffListItem[] }>(
    "GET",
    `/api/bake-offs${query({ limit: params.limit })}`,
    undefined,
    signal,
  );
}

export function getBakeOff(id: string, signal?: AbortSignal): Promise<BakeOffView> {
  return request<BakeOffView>("GET", `/api/bake-offs/${encodeURIComponent(id)}`, undefined, signal);
}

export interface KeepBakeOffInput {
  /** Required for a keep; invalid when close is true. */
  task_id?: string;
  /** Kept contender only; invalid when close is true. */
  merge?: boolean;
  /** Must be explicitly true to close without a winner. */
  close?: boolean;
}

/**
 * Keeps one contender: a human gate. merge:true merges its branch first (a
 * refused merge changes nothing); the others are stopped and their worktree
 * folders removed, branches kept. Closing requires close:true and no task_id
 * or merge. Nothing is marked done.
 */
export function keepBakeOff(id: string, input: KeepBakeOffInput): Promise<BakeOffView> {
  return request<BakeOffView>("POST", `/api/bake-offs/${encodeURIComponent(id)}/keep`, input);
}

/** Closes a bake-off without a winner through the same human-gated /keep endpoint. */
export function closeBakeOff(id: string): Promise<BakeOffView> {
  return keepBakeOff(id, { close: true });
}

/** The composed outcome of finished subtasks, as the parent's agent would get it. */
export interface HandbackPreview {
  parent_id: string;
  parent_title: string;
  parent_status: TaskStatus;
  /** False when the parent has no live agent; a send answers parent_not_live. */
  parent_live: boolean;
  /** One "## Subtask outcome: <key>" section per subtask. */
  text: string;
  subtasks: SubtaskSummary[];
  /** Passed with the message as referenced artifacts (at most 8). */
  artifacts: ArtifactRef[];
  /** The parent's other finished subtasks whose outcome was not sent yet. */
  ready: SubtaskSummary[];
  /** The parent's subtasks still queued or under way. */
  open_subtasks: number;
  /** What waking the parent's live agent re-reads; absent without one. */
  parent_agent?: HandbackParentAgent;
}

/**
 * The parent's live agent as a handback would wake it: each message starts a
 * turn that sends its whole context again, from the prompt cache while that
 * is warm and written to it again once the agent idled past its lifetime.
 */
export interface HandbackParentAgent {
  /** The agent's last model call, or its run's last activity. */
  idle_since?: string;
  /** The prompt of that call: about what the next turn sends again. */
  context_tokens?: number;
  /** How long the provider keeps the prompt cached; absent when unknown. */
  cache_ttl_seconds?: number;
}

export interface HandbackInput {
  subtask_ids: string[];
  /** The human's edit; empty sends the composed text. */
  text?: string;
  /** Also mark each subtask done once the message is delivered. */
  mark_done?: boolean;
  /** Confirms sending an outcome that was already handed back. */
  resend?: boolean;
}

export interface HandbackResult {
  seq: number;
  parent: Task;
  marked_done?: string[];
  /** Subtask id -> why it could not be marked done after the send. */
  done_errors?: Record<string, string>;
}

/**
 * Compose the outcome of a task's finished subtasks without sending it.
 * addReady adds the parent's other ready subtasks (up to 8 in all).
 */
export function getHandbackPreview(
  parentId: string,
  subtaskIds: string[],
  signal?: AbortSignal,
  addReady = false,
): Promise<HandbackPreview> {
  return request<HandbackPreview>(
    "GET",
    `/api/tasks/${encodeURIComponent(parentId)}/handback${query({
      subtasks: subtaskIds.join(","),
      add_ready: addReady ? "1" : undefined,
    })}`,
    undefined,
    signal,
  );
}

/**
 * Send finished subtasks' outcome to the parent's live agent. 409 codes:
 * parent_busy (mid-turn or at a dialog), parent_not_live (offer a follow-up),
 * already_handed_back (confirm with resend), rubric_incomplete (mark_done).
 */
export function sendHandback(parentId: string, input: HandbackInput): Promise<HandbackResult> {
  return request<HandbackResult>(
    "POST",
    `/api/tasks/${encodeURIComponent(parentId)}/handback`,
    input,
  );
}

export function createFollowup(
  id: string,
  input: {
    prompt: string;
    title?: string;
    depends_on?: string;
    artifact_ids?: string[];
    image_ids?: string[];
  },
): Promise<Task> {
  return request<Task>("POST", `/api/tasks/${encodeURIComponent(id)}/followup`, input);
}

export function searchAll(
  q: string,
  limit = 20,
  signal?: AbortSignal,
): Promise<SearchResult> {
  const path = `/api/search${query({ q, limit })}`;
  return request<SearchResult>("GET", path, undefined, signal);
}

/* ── Archived named agents, skills and memories ─────────────────────────── */

/** What the upgrade that archived the project's named agents did. */
export function getArchivedAgents(signal?: AbortSignal): Promise<ArchivedAgents> {
  return request<ArchivedAgents>("GET", "/api/archived-agents", undefined, signal);
}

export function listProfiles(
  includeArchived = false,
  q?: string,
  signal?: AbortSignal,
): Promise<{ profiles: AgentProfile[] }> {
  const path = `/api/profiles${query({
    include_archived: includeArchived ? "true" : undefined,
    q: q?.trim() || undefined,
  })}`;
  return request<{ profiles: AgentProfile[] }>("GET", path, undefined, signal);
}

export function getProfile(id: string, signal?: AbortSignal): Promise<AgentProfile> {
  return request<AgentProfile>(
    "GET",
    `/api/profiles/${encodeURIComponent(id)}`,
    undefined,
    signal,
  );
}

export function listSkills(
  includeArchived = false,
  q?: string,
  signal?: AbortSignal,
): Promise<{ skills: Skill[] }> {
  const path = `/api/skills${query({
    include_archived: includeArchived ? "true" : undefined,
    q: q?.trim() || undefined,
  })}`;
  return request<{ skills: Skill[] }>("GET", path, undefined, signal);
}

export function getSkill(id: string, signal?: AbortSignal): Promise<Skill> {
  return request<Skill>("GET", `/api/skills/${encodeURIComponent(id)}`, undefined, signal);
}

/** A skill's supporting files: paths, sizes and hashes, without their bytes. */
export function listSkillFiles(id: string, signal?: AbortSignal): Promise<{ files: SkillFile[] }> {
  return request<{ files: SkillFile[] }>(
    "GET",
    `/api/skills/${encodeURIComponent(id)}/files`,
    undefined,
    signal,
  );
}

/** One supporting file: its text, or only its media type when it is binary. */
export function getSkillFile(id: string, path: string, signal?: AbortSignal): Promise<SkillFileView> {
  return request<SkillFileView>(
    "GET",
    `/api/skills/${encodeURIComponent(id)}/file${query({ path })}`,
    undefined,
    signal,
  );
}

export function createSkill(input: SkillInput): Promise<Skill> {
  return request<Skill>("POST", "/api/skills", input);
}

export function updateSkill(id: string, input: Partial<SkillInput>): Promise<Skill> {
  return request<Skill>("PATCH", `/api/skills/${encodeURIComponent(id)}`, input);
}

export function listSkillSources(signal?: AbortSignal): Promise<{ sources: SkillSource[] }> {
  return request<{ sources: SkillSource[] }>("GET", "/api/skill-sources", undefined, signal);
}

/** Clones a GitHub repository and lists its skills. Writes nothing. */
export function scanSkillRepo(url: string, signal?: AbortSignal): Promise<SkillRepoScan> {
  return request<SkillRepoScan>("POST", "/api/skill-sources/scan", { url }, signal);
}

/** Loads the chosen skill folders; a folder loaded before is refreshed. */
export function importSkillRepo(url: string, paths: string[]): Promise<SkillRepoImport> {
  return request<SkillRepoImport>("POST", "/api/skill-sources", { url, paths });
}

/** Pulls a source again and refreshes the skills loaded from it. */
export function pullSkillSource(id: string): Promise<SkillSourcePull> {
  return request<SkillSourcePull>(
    "POST",
    `/api/skill-sources/${encodeURIComponent(id)}/pull`,
  );
}

export function deleteSkill(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/skills/${encodeURIComponent(id)}`,
  );
}

export function listMemories(
  filters: MemoryFilters = {},
  signal?: AbortSignal,
): Promise<{ memories: Memory[] }> {
  const path = `/api/memories${query({
    scope: filters.scope || undefined,
    profile_id: filters.profile_id,
    repo: filters.repo,
    category: filters.category,
    q: filters.q?.trim() || undefined,
    pinned: filters.pinned === undefined ? undefined : filters.pinned ? "true" : "false",
    include_archived: filters.include_archived ? "true" : undefined,
  })}`;
  return request<{ memories: Memory[] }>("GET", path, undefined, signal);
}

export function getMemory(id: string, signal?: AbortSignal): Promise<Memory> {
  return request<Memory>("GET", `/api/memories/${encodeURIComponent(id)}`, undefined, signal);
}

/** Without `projectId` it belongs to the selected project. */
export function createMemory(input: MemoryInput, projectId?: string): Promise<Memory> {
  return request<Memory>("POST", `/api/memories${query({ project_id: projectId })}`, input);
}

export function updateMemory(id: string, input: Partial<MemoryInput>): Promise<Memory> {
  return request<Memory>(
    "PATCH",
    `/api/memories/${encodeURIComponent(id)}`,
    input,
  );
}

export function deleteMemory(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/memories/${encodeURIComponent(id)}`,
  );
}

/* ── Rubrics and learnings ──────────────────────────────────────────────── */

export function listRubrics(
  includeArchived = false,
  q?: string,
  signal?: AbortSignal,
): Promise<{ rubrics: Rubric[] }> {
  const path = `/api/rubrics${query({
    include_archived: includeArchived ? "true" : undefined,
    q: q?.trim() || undefined,
  })}`;
  return request<{ rubrics: Rubric[] }>("GET", path, undefined, signal);
}

export function getRubric(id: string, signal?: AbortSignal): Promise<Rubric> {
  return request<Rubric>("GET", `/api/rubrics/${encodeURIComponent(id)}`, undefined, signal);
}

export function createRubric(input: RubricInput): Promise<Rubric> {
  return request<Rubric>("POST", "/api/rubrics", input);
}

export function updateRubric(id: string, input: Partial<RubricInput>): Promise<Rubric> {
  return request<Rubric>("PATCH", `/api/rubrics/${encodeURIComponent(id)}`, input);
}

export function deleteRubric(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/rubrics/${encodeURIComponent(id)}`,
  );
}

/* ── Checks ─────────────────────────────────────────────────────────────── */

export function listChecks(signal?: AbortSignal): Promise<{ checks: Check[] }> {
  return request<{ checks: Check[] }>("GET", "/api/checks", undefined, signal);
}

export function createCheck(input: CheckInput): Promise<Check> {
  return request<Check>("POST", "/api/checks", input);
}

export function updateCheck(id: string, input: CheckInput): Promise<Check> {
  return request<Check>("PATCH", `/api/checks/${encodeURIComponent(id)}`, input);
}

export function deleteCheck(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/checks/${encodeURIComponent(id)}`,
  );
}

/* ── Auto-answer rules (per project) ────────────────────────────────────── */

function dialogRulesPath(projectId: string, id?: string): string {
  const base = id ? `/api/dialog-rules/${encodeURIComponent(id)}` : "/api/dialog-rules";
  return `${base}${query({ project_id: projectId })}`;
}

export function listDialogRules(
  projectId: string,
  signal?: AbortSignal,
): Promise<{ rules: DialogRule[] }> {
  return request<{ rules: DialogRule[] }>("GET", dialogRulesPath(projectId), undefined, signal);
}

export function createDialogRule(projectId: string, input: DialogRuleInput): Promise<DialogRule> {
  return request<DialogRule>("POST", dialogRulesPath(projectId), input);
}

export function updateDialogRule(
  projectId: string,
  id: string,
  input: DialogRuleInput,
): Promise<DialogRule> {
  return request<DialogRule>("PATCH", dialogRulesPath(projectId, id), input);
}

export function deleteDialogRule(
  projectId: string,
  id: string,
): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", dialogRulesPath(projectId, id));
}

/* ── Connections (instance-wide) and secrets (per project or shared) ────── */

export function listConnections(signal?: AbortSignal): Promise<{ connections: Connection[] }> {
  return request<{ connections: Connection[] }>("GET", "/api/connections", undefined, signal);
}

export function createConnection(input: ConnectionInput): Promise<Connection> {
  return request<Connection>("POST", "/api/connections", input);
}

/** The catalogue of standard connections with a guided setup. */
export function getConnectionCatalog(signal?: AbortSignal): Promise<ConnectionCatalog> {
  return request<ConnectionCatalog>("GET", "/api/connections/catalog", undefined, signal);
}

/** Creates a connection from a catalogue template (201). */
export function createConnectionFromTemplate(
  templateId: string,
  setup: ConnectorSetup,
): Promise<Connection> {
  return request<Connection>(
    "POST",
    `/api/connections/catalog/${encodeURIComponent(templateId)}`,
    setup,
  );
}

export function updateConnection(id: string, input: ConnectionInput): Promise<Connection> {
  return request<Connection>("PATCH", `/api/connections/${encodeURIComponent(id)}`, input);
}

export function deleteConnection(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/connections/${encodeURIComponent(id)}`,
  );
}

/** Switch a connection on (true) or off (false, an opt-out) for one project. */
export function setProjectConnection(
  projectId: string,
  connectionId: string,
  enabled: boolean,
): Promise<Connection> {
  return request<Connection>(
    "PATCH",
    `/api/projects/${encodeURIComponent(projectId)}/connections/${encodeURIComponent(connectionId)}`,
    { enabled },
  );
}

/** What a project decided about a tool; "" is not decided. */
export type ToolSetting = "" | "allow" | "ask" | "refuse";

/**
 * A tool of a connection in one project. Its name, title, description and
 * inputs are the MCP server's words: untrusted text.
 */
export interface ConnectionTool {
  tool: string;
  setting: ToolSetting;
  /** A person's word that it only reads; says_reads is the server's. */
  reads: boolean;
  says_reads: boolean;
  title?: string;
  description?: string;
  inputs?: string;
  /** The form of the tool as listed here, which a decision sends back. */
  fingerprint?: string;
  /** Its form is another than the one that was decided about. */
  changed?: boolean;
  /** The server no longer has it. */
  gone?: boolean;
  decided_by?: string;
  decided_at?: string;
  seen_at?: string;
}

export interface ConnectionToolList {
  tools: ConnectionTool[];
  /** The one setting of an API connection, which has no tools. */
  connection?: ConnectionTool;
  /** Why a sandboxed task does not get the connection, in English. */
  unavailable?: string;
  unavailable_code?: string;
  /** Tools left out of a fresh list: no usable name or input, or a name twice. */
  dropped?: number;
}

export interface ToolSettingInput {
  tool: string;
  setting: ToolSetting;
  reads: boolean;
  fingerprint: string;
}

const connectionToolsPath = (projectId: string, connectionId: string): string =>
  `/api/projects/${encodeURIComponent(projectId)}/connections/${encodeURIComponent(connectionId)}/tools`;

/** A connection's tools as last seen; connects to nothing. */
export function getConnectionTools(projectId: string, connectionId: string, signal?: AbortSignal): Promise<ConnectionToolList> {
  return request<ConnectionToolList>("GET", connectionToolsPath(projectId, connectionId), undefined, signal);
}

/** Asks the MCP server for its tools now. */
export function refreshConnectionTools(projectId: string, connectionId: string): Promise<ConnectionToolList> {
  return request<ConnectionToolList>("POST", `${connectionToolsPath(projectId, connectionId)}/refresh`, {});
}

/** All or none; a tool that changed since it was listed is a 409. */
export function setConnectionTools(projectId: string, connectionId: string, tools: ToolSettingInput[]): Promise<ConnectionToolList> {
  return request<ConnectionToolList>("PUT", connectionToolsPath(projectId, connectionId), { tools });
}

/** The secrets key's state; opens nothing and never returns key material. */
export function getSecretsKey(signal?: AbortSignal): Promise<SecretsKeyStatus> {
  return request<SecretsKeyStatus>("GET", "/api/secrets-key", undefined, signal);
}

/**
 * Opens a locked secrets key with the signed-in admin's own password, for a
 * browser session that outlived a server restart; with the key `lockable`,
 * locks it with that password, or lets the password open it too. Answers
 * with the key's new state. 400 when the password is wrong, 409 when this
 * account's password does not open the key (`own_slot`), 429
 * `too_many_attempts` after repeated failures, and 400 `no_account` for the
 * operator token.
 */
export function unlockSecretsKey(password: string): Promise<SecretsKeyStatus> {
  return request<SecretsKeyStatus>("POST", "/api/me/secrets-key/unlock", { password });
}

/**
 * A challenge for a passkey of the signed-in admin that opens the secrets
 * key: with the key locked one that holds a slot, with it open any of theirs
 * (or the one named), which then opens it from now on. 409 when none can.
 */
export function secretsKeyPasskeyOptions(passkey?: string): Promise<PasskeyChallenge> {
  return request<PasskeyChallenge>("POST", "/api/me/secrets-key/passkey/options", passkey ? { passkey } : {});
}

/** Opens the secrets key with the passkey's answer, or lets the passkey open it from now on. */
export function finishSecretsKeyPasskey(flow: string, credential: unknown): Promise<SecretsKeyStatus> {
  return request<SecretsKeyStatus>("POST", "/api/me/secrets-key/passkey", { flow, credential });
}

/** The current project's secrets and the shared secrets that reach it. */
export function listSecrets(signal?: AbortSignal): Promise<ProjectSecrets> {
  return request<ProjectSecrets>("GET", "/api/secrets", undefined, signal);
}

/** Every shared secret, for the global settings. */
export function listSharedSecrets(signal?: AbortSignal): Promise<{ secrets: Secret[] }> {
  return request<{ secrets: Secret[] }>("GET", "/api/secrets?shared=true", undefined, signal);
}

export function createSecret(input: SecretInput): Promise<Secret> {
  return request<Secret>("POST", "/api/secrets", input);
}

export function updateSecret(id: string, input: SecretInput): Promise<Secret> {
  return request<Secret>("PATCH", `/api/secrets/${encodeURIComponent(id)}`, input);
}

export function deleteSecret(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/secrets/${encodeURIComponent(id)}`,
  );
}

/**
 * The signed-in person's own personal secrets, never a value. No one else,
 * an admin included, lists or reads them. 400 `no_account` for the operator
 * token or without accounts.
 */
export function listMySecrets(signal?: AbortSignal): Promise<{ secrets: Secret[] }> {
  return request<{ secrets: Secret[] }>("GET", "/api/me/secrets", undefined, signal);
}

/**
 * Adds a personal secret (operator or admin). 409 `duplicate_name` when you
 * already have one of that name, 403 `role_forbidden` for a viewer.
 */
export function createMySecret(input: PersonalSecretInput): Promise<Secret> {
  return request<Secret>("POST", "/api/me/secrets", input);
}

/** Changes one of your personal secrets; 404 when it is not yours. */
export function updateMySecret(id: string, input: PersonalSecretInput): Promise<Secret> {
  return request<Secret>("PATCH", `/api/me/secrets/${encodeURIComponent(id)}`, input);
}

export function deleteMySecret(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/me/secrets/${encodeURIComponent(id)}`,
  );
}

/** Every remote runner, connected or not; never a token. */
export function listRunners(signal?: AbortSignal): Promise<{ runners: Runner[] }> {
  return request<{ runners: Runner[] }>("GET", "/api/runners", undefined, signal);
}

/** Human gate. Answers with the runner's token, shown only this once. */
export function createRunner(input: RunnerInput): Promise<RunnerToken> {
  return request<RunnerToken>("POST", "/api/runners", input);
}

/** Human gate. */
export function updateRunner(id: string, input: RunnerInput): Promise<Runner> {
  return request<Runner>("PATCH", `/api/runners/${encodeURIComponent(id)}`, input);
}

/** Human gate. Refused with 409 while a task that has not ended runs on it. */
export function deleteRunner(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/runners/${encodeURIComponent(id)}`,
  );
}

/** Human gate. Replaces the token and disconnects the runner; the new one is shown once. */
export function rotateRunnerToken(id: string): Promise<RunnerToken> {
  return request<RunnerToken>("POST", `/api/runners/${encodeURIComponent(id)}/token`);
}

/** Built-in CLIs on a connected runner, keyed by agent kind. */
export function getRunnerAgentVersions(
  id: string,
  signal?: AbortSignal,
): Promise<{ versions: Record<string, string> }> {
  return request("GET", `/api/runners/${encodeURIComponent(id)}/agent-versions`, undefined, signal);
}

/**
 * The plan usage of the agents signed in on a runner, in GET /api/limits'
 * shape; the queue holds the runner's tasks by it. 409 runner_offline when
 * the runner is not connected, 503 unavailable when it cannot report (an
 * older runner build). `refresh` bypasses the cache.
 */
export function getRunnerLimits(
  id: string,
  refresh = false,
  signal?: AbortSignal,
): Promise<LimitsSnapshot> {
  return request<LimitsSnapshot>(
    "GET",
    `/api/runners/${encodeURIComponent(id)}/limits${refresh ? "?refresh=1" : ""}`,
    undefined,
    signal,
  );
}

/** Every registry login, for the global settings; never a password. */
export function listRegistryLogins(
  signal?: AbortSignal,
): Promise<{ registry_logins: RegistryLogin[] }> {
  return request<{ registry_logins: RegistryLogin[] }>(
    "GET",
    "/api/registry-logins",
    undefined,
    signal,
  );
}

/** Human gate. */
export function createRegistryLogin(input: RegistryLoginInput): Promise<RegistryLogin> {
  return request<RegistryLogin>("POST", "/api/registry-logins", input);
}

/** Human gate. */
export function updateRegistryLogin(id: string, input: RegistryLoginInput): Promise<RegistryLogin> {
  return request<RegistryLogin>("PATCH", `/api/registry-logins/${encodeURIComponent(id)}`, input);
}

/** Human gate. */
export function deleteRegistryLogin(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/registry-logins/${encodeURIComponent(id)}`,
  );
}

/**
 * The secrets the task gets, its project's, shared ones and its owner's
 * personal ones, and whether it may read each.
 */
export function listTaskSecrets(
  taskId: string,
  signal?: AbortSignal,
): Promise<{ secrets: SecretAccess[] }> {
  return request<{ secrets: SecretAccess[] }>(
    "GET",
    `/api/tasks/${encodeURIComponent(taskId)}/secrets`,
    undefined,
    signal,
  );
}

function decideSecretRequest(
  id: string,
  decision: "approve" | "deny" | "revoke",
): Promise<SecretDecision> {
  return request<SecretDecision>(
    "POST",
    `/api/secret-requests/${encodeURIComponent(id)}/${decision}`,
    {},
  );
}

/** Human gate: let the requesting task read the secret until revoked. */
export function approveSecretRequest(id: string): Promise<SecretDecision> {
  return decideSecretRequest(id, "approve");
}

/** Human gate: refuse a pending request. */
export function denySecretRequest(id: string): Promise<SecretDecision> {
  return decideSecretRequest(id, "deny");
}

/** Human gate: take back an approval. */
export function revokeSecretRequest(id: string): Promise<SecretDecision> {
  return decideSecretRequest(id, "revoke");
}

/** Human gate: answer what a sandboxed task asks. notified: its agent heard the answer. */
export function answerSandboxQuestion(
  id: string,
  answer: SandboxAnswer,
): Promise<{ question: SandboxQuestion; notified: boolean }> {
  return request("POST", `/api/sandbox-questions/${encodeURIComponent(id)}/answer`, { answer });
}

/** Run the project's enabled checks on a task, or one check by id. */
export function runTaskChecks(taskId: string, checkId?: string): Promise<Task> {
  return request<Task>(
    "POST",
    `/api/tasks/${encodeURIComponent(taskId)}/checks/run`,
    checkId ? { check_id: checkId } : {},
  );
}

export interface LearningFilters {
  task_id?: string;
  profile_id?: string;
  status?: LearningStatus;
  kind?: LearningKind;
  limit?: number;
}

export function listLearnings(
  filters: LearningFilters = {},
  signal?: AbortSignal,
): Promise<{ learnings: Learning[] }> {
  const path = `/api/learnings${query({
    task_id: filters.task_id,
    profile_id: filters.profile_id,
    status: filters.status,
    kind: filters.kind,
    limit: filters.limit,
  })}`;
  return request<{ learnings: Learning[] }>("GET", path, undefined, signal);
}

export function getTaskLearnings(
  id: string,
  status?: LearningStatus,
  signal?: AbortSignal,
): Promise<{ learnings: Learning[] }> {
  const path = `/api/tasks/${encodeURIComponent(id)}/learnings${query({ status })}`;
  return request<{ learnings: Learning[] }>("GET", path, undefined, signal);
}

export function acceptLearning(
  id: string,
  /**
   * memory_id/skill_id link a row the edit dialog saved. group overrides a
   * skill proposal's suggested group ("" = ungrouped); omit it to keep it.
   * scope is where a memory goes: every task in the project (the default) or
   * the tasks in the checkout it was learned in.
   */
  input: { memory_id?: string; skill_id?: string; group?: string; scope?: "global" | "repo" } = {},
): Promise<AcceptLearningResult> {
  return request<AcceptLearningResult>(
    "POST",
    `/api/learnings/${encodeURIComponent(id)}/accept`,
    input,
  );
}

export function dismissLearning(id: string): Promise<Learning> {
  return request<Learning>(
    "POST",
    `/api/learnings/${encodeURIComponent(id)}/dismiss`,
    {},
  );
}

/* ── Artifacts ──────────────────────────────────────────────────────────── */

export function listArtifacts(
  filters: ArtifactFilters = {},
  signal?: AbortSignal,
): Promise<{ artifacts: ArtifactSummary[] }> {
  const path = `/api/artifacts${query({
    type: filters.type || undefined,
    q: filters.q?.trim() || undefined,
    limit: filters.limit,
    project_id: filters.project_id || undefined,
  })}`;
  return request<{ artifacts: ArtifactSummary[] }>("GET", path, undefined, signal);
}

export function getArtifact(id: string, signal?: AbortSignal): Promise<Artifact> {
  return request<Artifact>(
    "GET",
    `/api/artifacts/${encodeURIComponent(id)}`,
    undefined,
    signal,
  );
}

export function createArtifact(input: ArtifactInput): Promise<Artifact> {
  return request<Artifact>("POST", "/api/artifacts", input);
}

export function updateArtifact(id: string, input: ArtifactInput): Promise<Artifact> {
  return request<Artifact>(
    "PATCH",
    `/api/artifacts/${encodeURIComponent(id)}`,
    input,
  );
}

export function deleteArtifact(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/artifacts/${encodeURIComponent(id)}`,
  );
}

export function getTaskArtifacts(
  id: string,
  signal?: AbortSignal,
): Promise<{ artifacts: ArtifactSummary[] }> {
  return request<{ artifacts: ArtifactSummary[] }>(
    "GET",
    `/api/tasks/${encodeURIComponent(id)}/artifacts`,
    undefined,
    signal,
  );
}

/**
 * Direct sandboxed HTML view for "open in new tab" and downloads, or an image
 * artifact's bytes (usable as an img src: cookie auth). version keeps the
 * browser from showing an earlier image; download asks it to save the file.
 */
export function artifactRawUrl(
  id: string,
  options: { version?: number; download?: boolean } = {},
): string {
  if (isMockMode()) {
    const image = loadedMock()?.mockArtifactImageUrl(id);
    if (image) return image;
  }
  return apiUrl(
    `/api/artifacts/${encodeURIComponent(id)}/raw${query({
      v: options.version,
      download: options.download ? 1 : undefined,
    })}`,
  );
}

/** An artifact's versions, newest first; the first is the current one. */
export function listArtifactRevisions(
  id: string,
  signal?: AbortSignal,
): Promise<ArtifactHistory> {
  return request<ArtifactHistory>(
    "GET",
    `/api/artifacts/${encodeURIComponent(id)}/revisions`,
    undefined,
    signal,
  );
}

export function getArtifactRevision(
  id: string,
  version: number,
  signal?: AbortSignal,
): Promise<ArtifactRevision> {
  return request<ArtifactRevision>(
    "GET",
    `/api/artifacts/${encodeURIComponent(id)}/revisions/${version}`,
    undefined,
    signal,
  );
}

/** One version's sandboxed document, or an image version's bytes. */
export function artifactRevisionRawUrl(id: string, version: number): string {
  if (isMockMode()) {
    const image = loadedMock()?.mockArtifactImageUrl(id, version);
    if (image) return image;
  }
  return apiUrl(`/api/artifacts/${encodeURIComponent(id)}/revisions/${version}/raw`);
}

/** Compares version from with version to (omitted: the current version). */
export function getArtifactDiff(
  id: string,
  options: { from: number; to?: number; mode?: ArtifactDiffMode },
  signal?: AbortSignal,
): Promise<ArtifactDiff> {
  return request<ArtifactDiff>(
    "GET",
    `/api/artifacts/${encodeURIComponent(id)}/diff${query({
      from: options.from,
      to: options.to,
      mode: options.mode,
    })}`,
    undefined,
    signal,
  );
}

/** Makes a new version equal to an earlier one; history is kept. */
export function restoreArtifact(id: string, version: number): Promise<Artifact> {
  return request<Artifact>(
    "POST",
    `/api/artifacts/${encodeURIComponent(id)}/restore`,
    { version },
  );
}

/* ── Schedules and webhooks ─────────────────────────────────────────────── */

export function listSchedules(signal?: AbortSignal): Promise<{ schedules: Schedule[] }> {
  return request<{ schedules: Schedule[] }>("GET", "/api/schedules", undefined, signal);
}

/** When a cadence would run if saved now; the editor's preview. */
export function previewSchedule(
  input: SchedulePreviewInput,
  signal?: AbortSignal,
): Promise<SchedulePreview> {
  return request<SchedulePreview>("POST", "/api/schedules/preview", input, signal);
}

export function getSchedule(id: string, signal?: AbortSignal): Promise<Schedule> {
  return request<Schedule>(
    "GET",
    `/api/schedules/${encodeURIComponent(id)}`,
    undefined,
    signal,
  );
}

export function createSchedule(input: ScheduleInput): Promise<Schedule> {
  return request<Schedule>("POST", "/api/schedules", input);
}

export function updateSchedule(
  id: string,
  input: Partial<ScheduleInput>,
): Promise<Schedule> {
  return request<Schedule>(
    "PATCH",
    `/api/schedules/${encodeURIComponent(id)}`,
    input,
  );
}

export function deleteSchedule(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/schedules/${encodeURIComponent(id)}`,
  );
}

export function runScheduleNow(
  id: string,
): Promise<{ schedule: Schedule; task: Task }> {
  return request<{ schedule: Schedule; task: Task }>(
    "POST",
    `/api/schedules/${encodeURIComponent(id)}/run`,
    {},
  );
}

export function pauseSchedule(id: string): Promise<Schedule> {
  return request<Schedule>(
    "POST",
    `/api/schedules/${encodeURIComponent(id)}/pause`,
    {},
  );
}

export function resumeSchedule(id: string): Promise<Schedule> {
  return request<Schedule>(
    "POST",
    `/api/schedules/${encodeURIComponent(id)}/resume`,
    {},
  );
}

/* ── Triggers ───────────────────────────────────────────────────────────── */

export function listTriggers(signal?: AbortSignal): Promise<{ triggers: Trigger[] }> {
  return request<{ triggers: Trigger[] }>("GET", "/api/triggers", undefined, signal);
}

export function getTrigger(id: string, signal?: AbortSignal): Promise<Trigger> {
  return request<Trigger>("GET", `/api/triggers/${encodeURIComponent(id)}`, undefined, signal);
}

/** The response carries the secret; show it once and never store it. */
export function createTrigger(input: TriggerInput): Promise<TriggerWithSecret> {
  return request<TriggerWithSecret>("POST", "/api/triggers", input);
}

export function updateTrigger(id: string, input: Partial<TriggerInput>): Promise<Trigger> {
  return request<Trigger>("PATCH", `/api/triggers/${encodeURIComponent(id)}`, input);
}

export function deleteTrigger(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/triggers/${encodeURIComponent(id)}`,
  );
}

/** Replaces the secret; the old one stops working at once. */
export function rotateTriggerSecret(id: string): Promise<TriggerWithSecret> {
  return request<TriggerWithSecret>(
    "POST",
    `/api/triggers/${encodeURIComponent(id)}/rotate`,
    {},
  );
}

/** Authenticated fire now: same guards and payload rules as the external call. */
export function runTriggerNow(id: string, input: TriggerRunInput = {}): Promise<TriggerRunResult> {
  return request<TriggerRunResult>(
    "POST",
    `/api/triggers/${encodeURIComponent(id)}/run`,
    input,
  );
}

/** Absolute URL of the external entry point, for the curl example. */
export function triggerFireUrl(id: string): string {
  const path = apiUrl(`/api/triggers/${encodeURIComponent(id)}/fire`);
  if (typeof window === "undefined") return path;
  return new URL(path, window.location.origin).toString();
}

/**
 * Sends a synthetic event to one destination (default: the first configured).
 * It is not logged or retried. With no destination at all the server answers
 * 400 invalid_input; an unknown name is 404 not_found.
 */
export function testWebhook(
  options: { simulateFailure?: boolean; destination?: string } = {},
): Promise<WebhookTestResult> {
  const body: Record<string, unknown> = {};
  if (options.destination) body.destination = options.destination;
  if (options.simulateFailure) body.simulate_failure = true;
  return request<WebhookTestResult>("POST", "/api/webhooks/test", body);
}

export function listWebhookDestinations(
  signal?: AbortSignal,
): Promise<{ destinations: WebhookDestination[] }> {
  return request<{ destinations: WebhookDestination[] }>(
    "GET",
    "/api/webhooks/destinations",
    undefined,
    signal,
  );
}

/** The delivery log, newest first. */
export function listWebhookDeliveries(
  filter: WebhookDeliveryFilter = {},
  signal?: AbortSignal,
): Promise<{ deliveries: WebhookDelivery[] }> {
  return request<{ deliveries: WebhookDelivery[] }>(
    "GET",
    `/api/webhooks/deliveries${query({
      destination: filter.destination,
      state: filter.state,
      task_id: filter.task_id,
      limit: filter.limit,
    })}`,
    undefined,
    signal,
  );
}

/**
 * Sends a delivered or failed delivery again as a new delivery (201). The
 * first attempt has run when it returns. A pending one is 409.
 */
export function redeliverWebhook(id: string): Promise<WebhookDelivery> {
  return request<WebhookDelivery>(
    "POST",
    `/api/webhooks/deliveries/${encodeURIComponent(id)}/redeliver`,
  );
}

/* ── Push devices and held notifications ────────────────────────────────── */

/** The VAPID public key (created on first use) and every push device. */
export function getPush(signal?: AbortSignal): Promise<PushInfo> {
  return request<PushInfo>("GET", "/api/push", undefined, signal);
}

/**
 * Registers this browser's push subscription. The same endpoint again
 * updates its keys and label and answers 200 instead of 201; routing given
 * here replaces the stored one.
 */
export function subscribePush(input: PushSubscribeInput): Promise<PushDevice> {
  return request<PushDevice>("POST", "/api/push/devices", input);
}

export function updatePushDevice(id: string, patch: PushDevicePatch): Promise<PushDevice> {
  return request<PushDevice>("PATCH", `/api/push/devices/${encodeURIComponent(id)}`, patch);
}

export function deletePushDevice(id: string): Promise<void> {
  return request<void>("DELETE", `/api/push/devices/${encodeURIComponent(id)}`);
}

/** Sends one test push at once; not logged or retried. */
export function testPushDevice(id: string): Promise<WebhookTestResult> {
  return request<WebhookTestResult>("POST", `/api/push/devices/${encodeURIComponent(id)}/test`);
}

/** Notifications quiet hours or a digest hold back now, per channel. */
export function getHeldNotifications(signal?: AbortSignal): Promise<HeldNotifications> {
  return request<HeldNotifications>("GET", "/api/notifications/held", undefined, signal);
}

/**
 * Whether this tab may raise its browser notification about a task of
 * projectId now ("" or null for an unfiled task): the server applies the
 * desktop routing and quiet hours it applies to herdr's popup.
 */
export function getDesktopAlert(
  projectId: string | null | undefined,
  signal?: AbortSignal,
  options?: { taskId?: string; event?: NotificationEvent },
): Promise<DesktopAlert> {
  const query = new URLSearchParams({ project_id: projectId ?? "" });
  // A signed-in person's tab alerts only about a task that concerns them,
  // for the events they keep: the server needs to know which.
  if (options?.taskId) query.set("task_id", options.taskId);
  if (options?.event) query.set("event", options.event);
  return request<DesktopAlert>("GET", `/api/notifications/desktop?${query}`, undefined, signal);
}

/** The signed-in person's own notification preferences. */
export function getMyNotifications(signal?: AbortSignal): Promise<NotifyPrefs> {
  return request<NotifyPrefs>("GET", "/api/me/notifications", undefined, signal);
}

export function updateMyNotifications(patch: NotifyPrefsPatch): Promise<NotifyPrefs> {
  return request<NotifyPrefs>("PATCH", "/api/me/notifications", patch);
}

/** What waits on the person asking, in one project or across all of them. */
export function getWaiting(projectId?: string | null, signal?: AbortSignal): Promise<WaitingOnMe> {
  const query = projectId ? `?${new URLSearchParams({ project_id: projectId })}` : "";
  return request<WaitingOnMe>("GET", `/api/waiting${query}`, undefined, signal);
}

/** The notification tray: what waits for the person asking in every project. */
export function getNotifications(signal?: AbortSignal): Promise<Notifications> {
  return request<Notifications>("GET", "/api/notifications", undefined, signal);
}

/** Marks entries of the tray read, each up to the news it was shown with. */
export function markNotificationsRead(items: Pick<Notification, "id" | "at">[]): Promise<Notifications> {
  return request<Notifications>("POST", "/api/notifications/read", { items });
}

/** Who a task's alerts reach by name, and whether the signed-in person watches it. */
export function getTaskWatchers(taskId: string, signal?: AbortSignal): Promise<TaskWatchers> {
  return request<TaskWatchers>("GET", `/api/tasks/${encodeURIComponent(taskId)}/watchers`, undefined, signal);
}

/** Starts or stops the signed-in person watching a task. */
export function watchTask(taskId: string, watching: boolean): Promise<TaskWatchers> {
  return request<TaskWatchers>(watching ? "PUT" : "DELETE", `/api/tasks/${encodeURIComponent(taskId)}/watch`);
}

/** Sends what one channel (or every channel) holds now, as one digest each. */
export function releaseHeldNotifications(channel?: string): Promise<{ released: number }> {
  return request<{ released: number }>(
    "POST",
    "/api/notifications/held/release",
    channel ? { channel } : {},
  );
}

/* ── Issues: board, backlog and triage ──────────────────────────────────── */

function issuePath(id: string, suffix = ""): string {
  return `/api/issues/${encodeURIComponent(id)}${suffix}`;
}

function listParam(values: readonly (string | number)[] | undefined): string | undefined {
  return values && values.length ? values.join(",") : undefined;
}

export function listIssues(
  params: ListIssuesParams = {},
  signal?: AbortSignal,
): Promise<IssueList> {
  const path = `/api/issues${query({
    status: listParam(params.status),
    priority: listParam(params.priority),
    label: listParam(params.label),
    assignee: listParam(params.assignee),
    parent_id: params.parent_id,
    q: params.q?.trim() || undefined,
    project_id: params.project_id,
  })}`;
  return request<IssueList>("GET", path, undefined, signal);
}

export function createIssue(input: CreateIssueInput): Promise<IssueDetail> {
  return request<IssueDetail>("POST", "/api/issues", input);
}

/** id is the iss_ id or the identifier ("ABC-42", case-insensitive). */
export function getIssue(id: string, signal?: AbortSignal): Promise<IssueDetail> {
  return request<IssueDetail>("GET", issuePath(id), undefined, signal);
}

export function updateIssue(id: string, input: UpdateIssueInput): Promise<IssueDetail> {
  return request<IssueDetail>("PATCH", issuePath(id), input);
}

export function deleteIssue(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>("DELETE", issuePath(id));
}

/** Re-ranks before/after a neighbour, optionally into another status. */
export function moveIssue(id: string, input: MoveIssueInput): Promise<IssueDetail> {
  return request<IssueDetail>("POST", issuePath(id, "/move"), input);
}

/** Turns the issue into a task through the normal create path. */
export function startIssue(
  id: string,
  input: StartIssueInput = {},
): Promise<{ issue: IssueDetail; task: Task }> {
  return request<{ issue: IssueDetail; task: Task }>("POST", issuePath(id, "/start"), input);
}

/** Triage or deferred only: moves the issue into the backlog (default) or todo. */
export function acceptIssue(
  id: string,
  status: "backlog" | "todo" = "backlog",
): Promise<IssueDetail> {
  return request<IssueDetail>("POST", issuePath(id, "/accept"), { status });
}

/** Triage or deferred only: cancels the issue. */
export function dismissIssue(id: string): Promise<IssueDetail> {
  return request<IssueDetail>("POST", issuePath(id, "/dismiss"), {});
}

export function linkIssueTask(id: string, taskId: string): Promise<IssueDetail> {
  return request<IssueDetail>("POST", issuePath(id, "/tasks"), { task_id: taskId });
}

export function unlinkIssueTask(id: string, taskId: string): Promise<IssueDetail> {
  return request<IssueDetail>(
    "DELETE",
    issuePath(id, `/tasks/${encodeURIComponent(taskId)}`),
  );
}

export function listIssueLabels(signal?: AbortSignal): Promise<{ labels: IssueLabel[] }> {
  return request<{ labels: IssueLabel[] }>("GET", "/api/issues/labels", undefined, signal);
}

export function getIssueSettings(signal?: AbortSignal): Promise<IssueSettings> {
  return request<IssueSettings>("GET", "/api/issues/settings", undefined, signal);
}

export function updateIssueSettings(input: { prefix: string }): Promise<IssueSettings> {
  return request<IssueSettings>("PATCH", "/api/issues/settings", input);
}

export function getIssueTracker(signal?: AbortSignal): Promise<IssueTrackerView> {
  return request<IssueTrackerView>("GET", "/api/issues/tracker", undefined, signal);
}

export function saveIssueTracker(input: IssueTrackerInput): Promise<IssueTrackerView> {
  return request<IssueTrackerView>("PUT", "/api/issues/tracker", input);
}

export function deleteIssueTracker(): Promise<{ deleted: true }> {
  return request<{ deleted: true }>("DELETE", "/api/issues/tracker");
}

export function testIssueTracker(): Promise<IssueTrackerCheck> {
  return request<IssueTrackerCheck>("POST", "/api/issues/tracker/test", {});
}

export function syncIssueTracker(): Promise<IssueTrackerSync> {
  return request<IssueTrackerSync>("POST", "/api/issues/tracker/sync", {});
}

/** Sends the issue to the tracker, links it to an existing one, or unlinks it. */
export function issueExternalAction(
  id: string,
  action: "push" | "link" | "unlink",
  ref?: string,
): Promise<IssueDetail> {
  return request<IssueDetail>("POST", issuePath(id, "/external"), { action, ref });
}

/** Adds a comment; on a linked issue it is posted to the tracker too. */
export function addIssueComment(id: string, body: string): Promise<IssueDetail> {
  return request<IssueDetail>("POST", issuePath(id, "/comments"), { body });
}

export function listIssueViews(signal?: AbortSignal): Promise<{ views: IssueView[] }> {
  return request<{ views: IssueView[] }>("GET", "/api/issue-views", undefined, signal);
}

export function createIssueView(input: IssueViewInput & { name: string }): Promise<IssueView> {
  return request<IssueView>("POST", "/api/issue-views", input);
}

export function updateIssueView(id: string, input: IssueViewInput): Promise<IssueView> {
  return request<IssueView>("PATCH", `/api/issue-views/${encodeURIComponent(id)}`, input);
}

export function deleteIssueView(id: string): Promise<{ deleted: boolean; id: string }> {
  return request<{ deleted: boolean; id: string }>(
    "DELETE",
    `/api/issue-views/${encodeURIComponent(id)}`,
  );
}

/* ── Pause and Stop everything ──────────────────────────────────────────── */

/** One pause: the whole instance (no project_id) or one project. */
export interface Pause {
  /** Absent for the instance-wide pause. */
  project_id?: string;
  /** Filled for project pauses. */
  project_name?: string;
  paused_at: string;
  reason?: string;
  /** "ui" | "cli" | "api" */
  source: string;
}

/**
 * GET /api/pause. While paused the server admits no queued task, skips
 * schedule occurrences and task-starting trigger fires, refuses new subtasks,
 * and answers Start and Retry with 409 `paused`. Running agents finish their
 * turn.
 */
export interface PauseState {
  /** Set while the whole instance is paused. */
  global: Pause | null;
  /** Projects paused on their own; may coexist with the global pause. */
  projects: Pause[];
}

export interface StopAllTask {
  id: string;
  title: string;
  status: TaskStatus;
  project_id?: string;
  project_name?: string;
  agent_kind: string;
}

/** GET /api/stop-all: what POST /api/stop-all would stop now. */
export interface StopAllPreview {
  tasks: StopAllTask[];
  /** Queued tasks in scope; they stay queued and wait for resume. */
  queued: number;
}

export interface StopAllResult {
  pause: PauseState;
  stopped: StopAllTask[];
  failed: { id: string; title: string; error: string }[];
}

/** Scope and note for a pause or Stop everything. No project_id is the whole instance. */
export interface PauseInput {
  project_id?: string;
  reason?: string;
}

export function getPauseState(signal?: AbortSignal): Promise<PauseState> {
  return request<PauseState>("GET", "/api/pause", undefined, signal);
}

/**
 * Scope comes only from the body: the server ignores X-Platform-Project on
 * these routes, so a project pause names its project. Idempotent.
 */
export function pausePlatform(input: PauseInput = {}): Promise<PauseState> {
  return request<PauseState>("POST", "/api/pause", { ...input, source: "ui" });
}

/** Resuming a project leaves an instance-wide pause on. */
export function resumePlatform(input: { project_id?: string } = {}): Promise<PauseState> {
  return request<PauseState>("POST", "/api/resume", { ...input, source: "ui" });
}

export function getStopAllPreview(
  projectId?: string,
  signal?: AbortSignal,
): Promise<StopAllPreview> {
  return request<StopAllPreview>(
    "GET",
    `/api/stop-all${query({ project_id: projectId })}`,
    undefined,
    signal,
  );
}

/** Pauses the scope, then stops every active task in it. */
export function stopAll(input: PauseInput = {}): Promise<StopAllResult> {
  return request<StopAllResult>("POST", "/api/stop-all", { ...input, source: "ui" });
}

/* ── Packs (portable agents, skills, memories, rubrics, templates) ──────── */

export type PackConflictPolicy = "skip" | "rename" | "replace";

export interface PackFieldDiff {
  field: string;
  before: string;
  after: string;
}

export interface PackPreviewItem {
  kind: "profile" | "skill" | "memory" | "rubric" | "template";
  name: string;
  /** "skip": an agent of a pack, or a memory of one; agents live in Agent mode. */
  action: "add" | "unchanged" | "conflict" | "skip";
  existing_id?: string;
  summary?: string;
  files?: number;
  notes?: string[];
  changes?: PackFieldDiff[];
}

export interface PackPreview {
  name?: string;
  description?: string;
  version: number;
  counts: {
    add: number;
    unchanged: number;
    conflict: number;
    skip: number;
    total: number;
  };
  items: PackPreviewItem[];
  warnings?: string[];
}

export interface PackSource {
  url: string;
  ref?: string;
  path?: string;
}

export interface PackPreviewResponse {
  source?: PackSource;
  commit_sha?: string;
  preview: PackPreview;
}

export interface PackStarterSummary {
  id: string;
  name: string;
  description: string;
  skills: number;
  rubrics: number;
  templates: number;
  memories: number;
}

export interface PackImportRequest {
  url?: string;
  starter?: string;
  content?: string;
  on_conflict?: PackConflictPolicy;
  clear_unavailable_agent?: boolean;
}

export interface PackImportResult {
  name?: string;
  source?: PackSource;
  commit_sha?: string;
  skills: Skill[];
  memories: Memory[];
  rubrics: Rubric[];
  templates: Template[];
  created: number;
  updated: number;
  skipped: number;
  warnings?: string[];
}

/** Download URL for exporting a project's library items as a pack file. */
export function projectPackDownloadUrl(
  projectId: string,
  format: "yaml" | "json" = "yaml",
): string {
  return apiUrl(`/api/packs/export${query({ project_id: projectId, all: "1", format })}`);
}

/** Start a browser download for a same-origin attachment URL. */
export function downloadAttachment(url: string): void {
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = "";
  anchor.rel = "noopener";
  anchor.click();
}

export function listPackStarters(signal?: AbortSignal): Promise<{ starters: PackStarterSummary[] }> {
  return request<{ starters: PackStarterSummary[] }>("GET", "/api/packs/starters", undefined, signal);
}

export function previewPack(
  input: Pick<PackImportRequest, "url" | "starter" | "content">,
  signal?: AbortSignal,
): Promise<PackPreviewResponse> {
  return request<PackPreviewResponse>("POST", "/api/packs/preview", input, signal);
}

export function importPack(input: PackImportRequest): Promise<PackImportResult> {
  return request<PackImportResult>("POST", "/api/packs/import", input);
}

/** Private Agent threads belong to the current identity across all projects. */
export interface AgentThread {
  id: string;
  title: string;
  archived: boolean;
  /** Its turns may search and read the public web; off until turned on. */
  research: boolean;
  /** The agent it is with, fixed at creation; absent for the built-in general one. A deleted agent's ID stays. */
  agent_id?: string;
  /** The name of an agent that is someone else's; absent for the person's own and the built-in one. */
  agent_name?: string;
  /** Why the person cannot use its agent now: the thread is read-only while it is set. */
  agent_off?: AgentOff;
  /** What it runs on; absent follows its agent's default. */
  choice?: ChatChoice;
  created_at: string;
  /** The last write of any kind, a rename too. */
  updated_at: string;
  /** The last new message, or news of a task its agent started. */
  last_activity_at: string;
  /** The one state it has now, decided by the server. */
  state?: ThreadState;
  /** Why it needs the person, with that state only. */
  needs_you?: ThreadNeeds;
  /** A reply arrived they have not seen, or they marked it; apart from `state`. */
  unread?: boolean;
}

export type ThreadState = "needs_you" | "working" | "recent";

/** One thing in a thread that waits for the person. */
export interface ThreadReason {
  /** The last reply ends with answers to choose from, or it failed; a change or a plan waits for approval; or a task the thread started waits. More may be added. */
  reason: "reply" | "reply_failed" | "approval" | "plan" | "question" | "permission" | "spend_limit" | "input" | "usage_limit" | "review" | "task_failed";
  since: string;
  /** The task it is about, for the reasons of a task. */
  task?: AgentTaskRef;
  /** Names this one occurrence for handleThread; absent when only acting on it ends it. */
  handle?: string;
}

/** The reason that has waited longest, how many there are, and the rest. */
export interface ThreadNeeds extends ThreadReason {
  count: number;
  others?: ThreadReason[];
}

export interface ThreadList {
  /** Those that need the person first (longest waiting on top), then working, then recent (newest activity first). */
  threads: AgentThread[];
  /** The person's active threads that need them, whatever the list shows. */
  needs_you: {
    total: number;
    /** With another agent than the one asked for. */
    other_agents: number;
    /** By agent id; BUILTIN_AGENT for the built-in one. */
    agents: Record<string, number>;
  };
  next_cursor?: string;
}

/** The agent CLI, account, model and effort a chat runs on. */
export interface ChatChoice {
  /** The agent kind that writes the replies: "claude" or "codex". */
  kind: string;
  /** "default" or a Claude account's id; "" for Codex, which has one sign-in. */
  account: string;
  /** A family ("claude-opus,newest"), one version's id, or absent for the CLI's own default. */
  model?: string;
  /** Absent for the model's own level. */
  effort?: string;
}

/** What a turn or a report job ran on, as it was then. */
export interface ChatRun {
  kind: string;
  account: string;
  account_label: string;
  /** The exact model; absent when it is not known. */
  model?: string;
  effort?: string;
  /** When the account's plan has room again, for a turn that did not run because it was full. */
  resets_at?: string;
}

/** What a choice comes to now: what would run, or why a turn would be refused. */
export interface ChatOutcome {
  run?: ChatRun;
  /** An API key pays, so every reply costs money. */
  per_turn?: boolean;
  /** `code` is one of CHOICE_PROBLEMS (lib/chatChoice.ts). */
  problem?: { code: string; message: string };
}

/** Whether an account's plan has room for a chat on one model. */
export interface ChatRoom {
  /** No room until `resets_at`, when that is known. */
  full: boolean;
  resets_at?: string;
}

/** A Claude account or Codex. Its own room and efforts are for a chat without a model, for which any full limit counts. */
export interface ChatAccount extends ChatRoom {
  kind: string;
  account: string;
  label: string;
  signed_in: boolean;
  /** An API key pays, so every reply costs money. */
  per_turn: boolean;
  /** A spend limit refuses every reply on it for now. */
  budget_reached: boolean;
  /** No reply can run on it on this server, whoever chooses it: "platform" when its system was not verified. */
  unavailable?: "platform";
  efforts: string[];
  /** `efforts` is absent where they are the account's. */
  families: (Pick<AgentModelFamily, "choice" | "label" | "version"> & { efforts?: string[] } & ChatRoom)[];
  models: ({ id: string; label: string; efforts?: string[] } & ChatRoom)[];
}

export interface ChatChoices {
  /** Without the accounts and models the person blocked or may not use. */
  accounts: ChatAccount[];
  /** Those of a Claude account. */
  efforts: string[];
  /** What runs when nothing is chosen. */
  automatic: ChatOutcome;
  /** What the agent's threads start on. */
  default: ChatOutcome;
  /** What the thread that was asked for runs on next. */
  thread?: ChatOutcome;
}

/** Deleted, no longer shared, linked to no project the person can open, or its owner's account is off. */
export type AgentOff = "deleted" | "not_shared" | "no_access" | "owner_off";

/** Who started a task from a thread. `agent` is absent for the built-in Agent. */
export interface TaskStarter {
  agent?: string;
  thread_id: string;
}

/** What an agent made of finishing a task by itself on Autopilot, or that it judged one done and closed it. */
export interface AgentFinish {
  /** finished: it merged the work and marked the task done. refused: a condition was not met, and a person decides. closed: it judged the task done and marked it so, and merged nothing. */
  state: "finished" | "refused" | "closed";
  /** The agent's name, and whose agent it is. */
  agent: string;
  person?: string;
  /** The condition that was not met. */
  reason?:
    | "working" | "compared" | "subtasks" | "no_checks" | "check_missing" | "check_failed" | "check_unproven" | "rubric"
    | "no_worktree" | "uncommitted" | "base_moved" | "protected" | "merge_refused" | "changed" | "stopped" | "unreadable"
    | "usage_limit";
  /** What the reason is about: checks, a branch, how many criteria. */
  what?: string;
  /** The work is in `base`, also when the task was not marked done after it. */
  merged?: boolean;
  /** The commit the checks passed on, and the branch it went into. */
  commit?: string;
  base?: string;
  /** The checks that passed, and how many criteria a person confirmed. */
  checks?: string[];
  criteria?: number;
  /** closed: why the agent judged it done, in its own words. */
  judgement?: string;
  /** closed: what became of the work. unchanged: it changed nothing; merged: it is in `base` here; request: its request at `url` was merged. */
  evidence?: "unchanged" | "merged" | "request";
  url?: string;
  /** closed: a person accepted that. */
  accepted?: boolean;
  /** closed: the checks that had not passed, by name. */
  not_passed?: string[];
  at: string;
}

/** What follows from the merge of a task's request on its Git host. */
export interface MergeFollow {
  /** A person's choice: the task stays open after its merge. */
  keep_open?: boolean;
  /** The merge Delta Agent noticed. */
  merge?: TaskMerge;
  /** The condition that keeps Delta Agent from marking the task done. */
  held?:
    | "host_unreadable" | "unsupported" | "other_request" | "later_commit" | "uncommitted" | "no_worktree" | "working"
    | "secret_request" | "subtasks" | "rubric" | "unreadable" | "";
  /** What it is about: how many criteria a person confirmed, such as 1/2. */
  what?: string;
}

/** A merged pull or merge request as its Git host reported it. */
export interface TaskMerge {
  url: string;
  provider?: RequestProvider;
  number?: number;
  /** `branch` went into `target`; `commit` was its last commit then. */
  branch?: string;
  target?: string;
  commit?: string;
  merged_at: string;
}

/** What marking tasks done after their merge would do to the tasks in review now. */
export interface MergedTasks {
  /** These would be marked done. */
  tasks: { id: string; title: string; merge: TaskMerge }[];
  /** Merged, but something else keeps them open. */
  held: number;
  /** The Git host did not say. */
  unread: number;
}

/** How far an agent of Agent mode goes in Work without asking. Each person sets it for themselves. */
export type AgentAutonomy = "ask" | "manage" | "autopilot";

/**
 * How much an agent may do by itself for one person. What is left out is the
 * default of its level (`limit_defaults`), and 0 is a number: it always asks.
 */
export interface AgentLimits {
  /** Tasks it started that may be unfinished at the same time. */
  tasks_before_asking?: number;
  /** Tasks it may start in a day. */
  tasks_per_day?: number;
  /** What its tasks may have cost in a day; work on a subscription costs nothing. */
  spend_per_day_cents?: number;
  /** Turns it may start by itself in a day; scheduled questions do not count. */
  turns_per_day?: number;
  /** No limit on those turns, whatever the number says; only a loop without news stops them. */
  turns_unlimited?: boolean;
  /** The share of each subscription, in percent, that its starts leave to the person. */
  kept_free_percent?: number;
}

export type AgentLimitDefaults = Record<AgentAutonomy, Required<AgentLimits>>;

/**
 * An agent of Agent mode: the person's own, or one somebody shares with them
 * (`owner` is set). Of someone else's it holds only what is true for this
 * person. Not a Work agent profile.
 */
export interface ThreadAgent {
  id: string;
  name: string;
  instructions: string;
  /** Goes up by one each time the instructions change. */
  instructions_version: number;
  /** How far it goes for this person. */
  autonomy: AgentAutonomy;
  /** This person's own limits for it. */
  limits: AgentLimits;
  /** It may mark tasks it started done when it judges that they are. Only on the person's own agents. */
  close_tasks?: boolean;
  /** It may close issues as done when it judges that they are. Apart from close_tasks; only on the person's own agents. */
  close_issues?: boolean;
  /** It may push the branch of a task it started and open a request for it. Only on the person's own agents. */
  push_branches?: boolean;
  /** It may fast-forward the branch checked out in a project's main folder. Only on the person's own agents. */
  pull_branches?: boolean;
  /** This person paused it: it changes nothing in Work for them until they resume it. */
  paused?: true;
  /** The members of its projects can use it. */
  shared?: boolean;
  /** Whose agent it is; absent for the person's own. */
  owner?: string;
  /** What its threads start on; absent is the automatic choice. */
  choice?: ChatChoice;
  /** Someone else changed the instructions since the person last saw them. */
  instructions_changed?: boolean;
  /** Those changes ended the Autopilot the person had chosen. */
  autopilot_ended?: boolean;
  /** The Work projects linked to it, the only ones it works with, as this person may see them now. None is no project at all. */
  projects: { id: string; name?: string; access: SourceAccess }[];
  /** It reached every project before links and reaches none now, until its owner links one or dismisses the notice. */
  links_notice?: boolean;
  /** The person's own threads with it, archived ones included. */
  threads: number;
  created_at: string;
  updated_at: string;
}

/** A named group a person made for the agents they use. The groups per project are not among these (lib/agentGroups.ts). */
export interface ThreadAgentGroup {
  id: string;
  name: string;
  /** Its agents, oldest agent first; an agent may be in several groups. */
  agent_ids: string[];
  created_at: string;
  updated_at: string;
}

/** Replaces a whole choice; an empty object clears it. */
export type ChatChoicePatch = ChatChoice | Record<string, never>;

export interface AgentMessage {
  seq: number;
  turn: number;
  role: "user" | "assistant";
  client_id?: string;
  content: string;
  state?: "pending" | "completed" | "failed" | "cancelled";
  draft?: string;
  failure?: string;
  /** The partial reply kept from a turn its reader stopped. */
  stopped?: boolean;
  /** A stopped turn's opener once continued: only then do later turns send its partial reply. */
  continued?: boolean;
  usage?: Usage & { reasoning_tokens: number; cache_read_tokens: number; cache_write_tokens: number };
  created_at: string;
  /** What the turn sent of the Work sources (opening message only). */
  sources?: TurnSources;
  /** What the turn's web research did (opening message only); absent when it was off. */
  research?: TurnResearch;
  /** What it ran on (opening message only); absent for turns from before this was kept. */
  run?: ChatRun;
  /** Set when a schedule started or skipped the turn (opening message only). */
  schedule?: TurnSchedule;
  /** Set on an automatic turn: Delta Agent started it because of these tasks (opening message only). */
  follow_up?: TurnFollowUp;
  /** The changes in Work the turn made or proposes (opening message only). */
  actions?: AgentAction[];
  /** The plans the turn drafted or last revised (opening message only). */
  plans?: AgentPlan[];
  /** The notes the turn was sent (opening message only); absent without any. */
  notes?: NotesUsed;
  /** What the turn recommended for permission requests of its tasks (opening message only). */
  advice?: RequestAdvice[];
}

/** What an agent recommends for one permission request. It answers nothing. */
export interface RequestAdvice {
  id: string;
  task_id: string;
  /** The `request_id` of the dialog it is for. */
  request_id: string;
  /** Index of the recommended option, and its label. */
  option: number;
  label: string;
  /** In the agent's own words. */
  reason: string;
  /** closed: the request went away without an answer that Delta Agent gave. */
  state: "open" | "answered" | "closed";
  /** What it was answered with, once answered. */
  answer?: string;
  /** An auto-answer rule answered it, no person. */
  by_rule?: boolean;
  created_at: string;
}

/** What an issue of a plan says, and the issue it became. */
export interface PlanIssue {
  title: string;
  description?: string;
  priority: IssuePriority;
  labels?: string[];
  issue_id?: string;
  /** That issue as it is now; absent once deleted. */
  issue?: IssueRef;
}

/** Why something of a started plan does not start. More reasons may be added. */
export interface PlanWait {
  why: string;
  /** The issues it waits for. */
  issues?: IssueRef[];
  /** Says more, in Delta Agent's words. */
  text?: string;
}

/** One sub-issue of a plan. */
export interface PlanItem extends PlanIssue {
  /** Its name within the plan; it never changes. */
  id: string;
  /** The items that have to be finished first. */
  blocked_by?: string[];
  difficulty: TaskDifficulty;
  /** Why it is that hard. */
  reason?: string;
  wait?: PlanWait;
  /** What started its work. */
  start?: AgentAction;
}

/** The project a plan creates first. */
export interface PlanProject {
  start: "new_folder" | "existing_folder" | "clone";
  name: string;
  description?: string;
  /** The full path. */
  folder: string;
  url?: string;
  branch?: string;
  /** Name of the connection a clone signs in with. */
  connection?: string;
  /** The agent is someone else's: it gets no link to the project and starts nothing there. */
  unlinked?: boolean;
}

/** A parent issue with ordered sub-issues that an agent drafted. Nothing of it is in Work before the person approves it. */
export interface AgentPlan {
  id: string;
  /** seq of the message that opened the turn that last wrote it. */
  turn: number;
  /** creating: its new project is being made. */
  state: "draft" | "creating" | "created";
  /** What an edit and an approval have to name; an old one is refused (409 plan_stale). */
  revision: number;
  /** The person changed it since the agent last wrote it. */
  edited?: boolean;
  /** Written after reading web pages or files. */
  untrusted?: boolean;
  /** Written after reading what a task's agent wrote. */
  task_output?: boolean;
  /** Where the issues go. Without a name it is out of the reader's reach, and nothing else of the plan is told. */
  project?: { id: string; name?: string; access: SourceAccess };
  new_project?: PlanProject;
  parent: PlanIssue;
  items: PlanItem[];
  /** Why the last approval did not get through. */
  error?: string;
  /** The external tracker an approval would also create the issues in. */
  tracker?: IssueTrackerProvider;
  /** The clone it waits for while creating (getCloneJob). */
  clone_job?: string;
  /** Whether its work starts by itself; absent when the person did not choose it. */
  starts?: "on" | "stopped" | "done";
  /** What keeps all of it from starting. */
  hold?: PlanWait;
  /** How many tasks the agent may have open at a time; absent for none. */
  at_once?: number;
  created_at: string;
  updated_at: string;
}

export type PlanIssueEdit = Pick<PlanIssue, "title" | "description" | "priority" | "labels">;
export type PlanItemEdit = PlanIssueEdit & Pick<PlanItem, "id" | "blocked_by" | "difficulty" | "reason">;

/** The whole plan as the person leaves it. */
export interface PlanEdit {
  revision: number;
  parent: PlanIssueEdit;
  items: PlanItemEdit[];
  new_project?: PlanProject;
}

export type AgentLimitReason = "many_tasks" | "tasks_today" | "spent_today" | "kept_free";

/** The options of a task an agent starts. What is absent follows the project. */
export interface StartOptions {
  template?: string;
  rubric?: string;
  skills?: string[];
  memories?: string[];
  /** The task that has to be done first. */
  depends_on?: string;
  worktree?: boolean;
  start_branch?: string;
  /** A runner's id, "server", "any", or "any:" with labels joined by commas. */
  runner?: string;
}

/** One change in Work an Agent turn made, or proposes and waits for. */
export interface AgentAction {
  id: string;
  /** seq of the message that opened the turn. */
  turn: number;
  /** The action, such as create_issue; more are added over time. */
  name: string;
  title: string;
  /** What is asked, as the action takes it. */
  input: Record<string, unknown>;
  /** Why it needs the person: ask_first (the agent's level), new_project (it creates a project: always, and the person chooses sandbox or host), one of the limits (many_tasks, tasks_today, spent_today, kept_free), open_task (the issue has an unfinished task), untrusted (web pages or files), task_output (what a task's agent wrote), own_words (an answer to a task in the agent's own words), closing (it marks a task done that the agent may not close by itself), cancelling or reopening (it gives up accepted work or opens a closed issue again, which always waits), work_text (a sensitive change in a conversation that holds text from Work, such as an issue), sensitive (no agent does it by itself, at any level, and only a signed-in person with the right role accepts it), setting (it changes a project's settings or a spend limit, which always needs the person), pushing (it pushes a branch, which the agent may not do by itself), pulling (it pulls the main checkout, which the agent may not do by itself), switching (it switches the branch of the main checkout: always), cleaning (it removes merged branches and worktrees: always), check_command (it adds or changes a check, a command that Delta Agent runs: always), bake_off_choice (it keeps one result of a bake-off or closes it: always), library (it changes a skill, memory, template or learning: no agent does that by itself), automation (it creates, changes or resumes a schedule or trigger: always; or runs one whose tasks may do more than the project allows agents), push_failed (a push without a card did not get through: accepting tries again), issue_work (it changes which tasks an issue has, which the agent could close by itself), stop_all (stopping everything in a project, below Autopilot), resuming (lifting a project's pause, at every level) or external (it reaches an issue tracker). */
  approval?: string;
  /** No level or permission skips its card, and accepting it takes a signed-in session. */
  sensitive?: true;
  /** While it waits: the text the person types to accept it; the server compares it. */
  confirm?: string;
  /** The names of the secret values the person has to type to accept it. */
  typed?: string[];
  /** When a person accepted or rejected it, and who; no name without accounts. */
  decided_at?: string;
  decided_by?: string;
  /** The limit it reached, also when it waits for another reason. */
  limit?: AgentLimitReason;
  state: "waiting" | "running" | "done" | "failed" | "rejected";
  /** Why it failed, or why the last acceptance was refused. */
  error?: string;
  /** Where it happens, or the project it created. */
  project?: { id: string; name?: string; access: SourceAccess };
  /** While a start waits: what the ids in input.options are called now. One that is gone has no name. */
  option_names?: Record<string, string>;
  /** The clone that carries it out, while it runs (getCloneJob); rejecting the action stops it. */
  clone_job?: string;
  /** The issue it made or is about, as it is now; absent when gone or out of reach. */
  issue?: IssueRef;
  /** The task it started or is about, or the queued ones it orders, as they are now; absent when gone or out of reach. */
  tasks?: AgentTaskRef[];
  /** While it waits: the external tracker that accepting it would write to now. */
  tracker?: IssueTrackerProvider;
  /** While it waits: what the fields it changes hold now, of an issue (by their timeline names) or of a library record (by their input names). */
  now?: Record<string, unknown>;
  /** While it waits: the next runs of the schedule it saves or resumes, if it were accepted now. */
  next_runs?: string[];
  /** While it waits: the other issues it names. */
  refs?: IssueRef[];
  /** The note a done save_note saved, as it is now; absent once deleted. */
  note?: AgentNote;
  /** While a stop_all_tasks waits or runs: the queued tasks the pause would hold. */
  queued?: number;
  /** Where a done push_task went. */
  request?: ActionRequest;
  /** Done, and undoAgentAction may put it back. */
  can_undo?: true;
  /** When the person put it back. */
  undone_at?: string;
  created_at: string;
  updated_at: string;
}

/** The pull or merge request that the branch of a task went to. */
export interface ActionRequest {
  url: string;
  provider?: string;
  branch?: string;
  target_branch?: string;
  /** It was open already and got `commits` new ones. */
  existing?: boolean;
  commits?: number;
  draft?: boolean;
  conflicts?: boolean;
}

/** A task as an agent's action names it. */
export interface AgentTaskRef {
  id: string;
  title: string;
  status: TaskStatus;
}

/** What marks an automatic turn: the news it was about. */
export interface TurnFollowUp {
  /** Absent for tasks out of the reader's reach. */
  tasks?: TaskNews[];
}

/** A task as it is now, with what had happened to it. More events may be added. */
export interface TaskNews extends AgentTaskRef {
  event: "review" | "failed" | "question" | "stuck" | "answered" | "limit" | "merged" | "checks" | "bake_off" | (string & {});
}

/** News of the agent's tasks that waits for a next automatic turn. */
export interface ThreadFollowUp {
  waiting: number;
  /** Why that turn does not start: in_a_row, loop (turns_unlimited, and nothing new), day (turns_per_day), off (turns_per_day is 0), usage_exhausted or a reason a scheduled run is skipped for. */
  held?: string;
}

/** One turn's web research: what was searched for and read, never page text. */
export interface TurnResearch {
  /** While the turn is pending; absent once the reply is being written. */
  phase?: "searching" | "reading";
  queries?: string[];
  pages?: ResearchPage[];
  problem?: "search_failed" | "search_timeout" | "search_unavailable";
}

export interface ResearchPage {
  url: string;
  /** "reading" only while the turn is pending. */
  state: "reading" | "read" | "refused" | "failed";
  reason?: "private_address" | "unsupported_url" | "unreachable" | "timeout" | "http_status" | "unsupported_type" | "too_many_redirects" | "no_text";
  /** The site's HTTP status when reason is http_status. */
  status?: number;
  truncated?: boolean;
}

export interface AgentThreadView extends AgentThread {
  messages: AgentMessage[];
  /** The owner's Work sources selection; absent without one. */
  sources?: ThreadSourcesView;
  /** The notes made in it that still exist. */
  notes_made?: number;
  /** Absent when no news of its tasks waits. */
  follow_up?: ThreadFollowUp;
}

export type ThreadPatch = Partial<Pick<AgentThread, "title" | "archived" | "research">> & { choice?: ChatChoicePatch };

/** `agent` is an agent's id, or BUILTIN_AGENT. With a `limit`, threads that need the person are all on the first page besides it. */
export function listThreads(options: { archived?: boolean; q?: string; agent?: string; limit?: number; cursor?: string } = {}, signal?: AbortSignal) {
  const { archived, q, agent, limit, cursor } = options;
  const params = query({ archived: archived ? "true" : undefined, q, agent, limit, cursor });
  return request<ThreadList>("GET", `/api/threads${params}`, undefined, signal);
}

/** The thread is open in a visible window, its messages shown up to `seq`; `opened` on the first look. */
export function readThread(id: string, seq: number, opened: boolean) {
  return request<AgentThread>("POST", `/api/threads/${encodeURIComponent(id)}/read`, { seq, opened });
}

export function markThreadUnread(id: string) {
  return request<AgentThread>("POST", `/api/threads/${encodeURIComponent(id)}/unread`);
}

/** Ends a reason with a handle without acting on it; 409 when the thread no longer waits for it. */
export function handleThread(id: string, handle: string) {
  return request<AgentThread>("POST", `/api/threads/${encodeURIComponent(id)}/handled`, { handle });
}

/** `agentId` is an agent the person can use; "" the built-in general one. */
export function createThread(title: string, agentId = "") {
  return request<AgentThread>("POST", "/api/threads", { title, ...(agentId ? { agent_id: agentId } : {}) });
}

export function listThreadAgents(signal?: AbortSignal) {
  return request<{ agents: ThreadAgent[]; builtin: BuiltinAgent; limit_defaults: AgentLimitDefaults; lost_notes?: LostNotes[] }>("GET", "/api/thread-agents", undefined, signal);
}

/** What the person set for the Agent everyone has. */
export interface BuiltinAgent {
  autonomy: AgentAutonomy;
  limits: AgentLimits;
  /** It may mark tasks it started done when it judges that they are. */
  close_tasks?: boolean;
  /** It may close issues as done when it judges that they are. Apart from close_tasks. */
  close_issues?: boolean;
  /** It may push the branch of a task it started and open a request for it. */
  push_branches?: boolean;
  /** It may fast-forward the branch checked out in a project's main folder. */
  pull_branches?: boolean;
  paused?: true;
  /** What the person's threads with it start on; absent is the automatic choice. */
  choice?: ChatChoice;
}

/** What threads with an agent can run on for this person, "" being the built-in one, and what one of them runs on next. */
export function getChatChoices(agentId: string, threadId?: string, signal?: AbortSignal) {
  return request<ChatChoices>("GET", `/api/thread-agents/${encodeURIComponent(agentId || "builtin")}/choices${query({ thread: threadId })}`, undefined, signal);
}

/** What is left out stays as it is; `limits` replaces all of them, and {} is the defaults. */
export function updateBuiltinAgent(input: { autonomy?: AgentAutonomy; limits?: AgentLimits; close_tasks?: boolean; close_issues?: boolean; push_branches?: boolean; pull_branches?: boolean; choice?: ChatChoicePatch }) {
  return request<BuiltinAgent>("PATCH", "/api/thread-agents/builtin", input);
}

export function createThreadAgent(input: { name: string; instructions?: string; project_ids?: string[]; autonomy?: AgentAutonomy; limits?: AgentLimits; close_tasks?: boolean; close_issues?: boolean; push_branches?: boolean; pull_branches?: boolean; shared?: boolean; choice?: ChatChoicePatch }) {
  return request<ThreadAgent>("POST", "/api/thread-agents", input);
}

/** `project_ids` replaces every link; left out, they stay as they are. Only the owner can. */
export function updateThreadAgent(id: string, patch: { name?: string; instructions?: string; project_ids?: string[]; autonomy?: AgentAutonomy; limits?: AgentLimits; close_tasks?: boolean; close_issues?: boolean; push_branches?: boolean; pull_branches?: boolean; shared?: boolean; choice?: ChatChoicePatch }) {
  return request<ThreadAgent>("PATCH", `/api/thread-agents/${encodeURIComponent(id)}`, patch);
}

/**
 * How far an agent somebody shares goes for this person alone, and their own
 * limits for it. The version is the one of the instructions they read;
 * without either it only says so.
 */
export function setThreadAgentLevel(id: string, input: { autonomy?: AgentAutonomy; limits?: AgentLimits; instructions_version: number }) {
  return request<ThreadAgent>("PUT", `/api/thread-agents/${encodeURIComponent(id)}/level`, input);
}

/** Pauses or resumes an agent for this person alone; BUILTIN_AGENT for the built-in one. Tasks that run go on. */
export function pauseThreadAgent(id: string, paused: boolean) {
  return request<{ paused: boolean }>("PUT", `/api/thread-agents/${encodeURIComponent(id)}/pause`, { paused });
}

/** One line of an agent's activity: the action as its thread shows it, and where that is. */
export interface AgentActivityEntry extends AgentAction {
  thread_id: string;
  /** What the turn that did it answered: the person's own words, clipped. */
  why?: string;
  /** A schedule asked that. */
  scheduled?: true;
  /** Nobody asked: the agent went on by itself after news of its tasks. why is then absent. */
  automatic?: true;
  /** Its project is out of reach: what it did and why is left out. */
  hidden?: true;
}

export interface AgentActivity {
  /** Newest first. */
  entries: AgentActivityEntry[];
  /** The projects it did something in for this person, to filter by. */
  projects: { id: string; name?: string; access: SourceAccess }[];
  /** `before` of the next page; absent on the last. */
  next?: string;
}

/** What an agent did or wanted to do for this person; BUILTIN_AGENT for the built-in one. */
export function getAgentActivity(id: string, options: { project?: string; before?: string } = {}, signal?: AbortSignal) {
  return request<AgentActivity>("GET", `/api/thread-agents/${encodeURIComponent(id)}/activity${query(options)}`, undefined, signal);
}

/** Forgets, for good, that agents from before links reach no project now. */
export function dismissAgentLinksNotice() {
  return request<{ dismissed: boolean }>("POST", "/api/thread-agents/links-notice/dismiss");
}

/** Deletes the agent with every thread its owner has with it; those of others become read-only. */
export function deleteThreadAgent(id: string) {
  return request<{ id: string; deleted: boolean }>("DELETE", `/api/thread-agents/${encodeURIComponent(id)}`);
}

/** The person's own groups of agents, in their order. */
export function listThreadAgentGroups(signal?: AbortSignal) {
  return request<{ groups: ThreadAgentGroup[] }>("GET", "/api/thread-agent-groups", undefined, signal);
}

export function createThreadAgentGroup(input: { name: string; agent_ids?: string[] }) {
  return request<ThreadAgentGroup>("POST", "/api/thread-agent-groups", input);
}

/** `agent_ids` replaces all its agents; `position` is its new place among the groups, from 0. */
export function updateThreadAgentGroup(id: string, patch: { name?: string; agent_ids?: string[]; position?: number }) {
  return request<ThreadAgentGroup>("PATCH", `/api/thread-agent-groups/${encodeURIComponent(id)}`, patch);
}

/** Deletes the group; its agents stay. */
export function deleteThreadAgentGroup(id: string) {
  return request<{ id: string; deleted: boolean }>("DELETE", `/api/thread-agent-groups/${encodeURIComponent(id)}`);
}

/** The questions before agents are proposed for a project; every one can stay empty. */
export interface ThreadAgentSetupAnswers {
  goal?: string;
  work?: "software" | "research" | "content" | "operations" | "mixed";
  stage?: "idea" | "building" | "live";
  style?: "options" | "steps" | "thorough";
  /** Autopilot is only ever chosen by hand, on one agent. */
  autonomy?: Exclude<AgentAutonomy, "autopilot">;
}

/** An agent the person can approve. Its id is the one the agent gets. */
export interface ProposedAgent {
  id: string;
  name: string;
  purpose: string;
  instructions: string;
  autonomy: AgentAutonomy;
  limits: AgentLimits;
  /** What its threads start on; absent is no preference. */
  choice?: ChatChoice;
  reason?: string;
  /** A model that was proposed and that this person cannot use, or not without paying per reply. */
  dropped_model?: string;
  dropped_reason?: "per_turn" | "blocked" | "unavailable";
  /** "deleted": created, and deleted by the person since. */
  state: "proposed" | "created" | "deleted";
}

/** One person's way to agents for a project: answers, proposal and what they made of it. Nobody else sees it. */
export interface ThreadAgentSetup {
  project_id: string;
  answers: ThreadAgentSetupAnswers;
  /** Read a few committed files of the repository for the next proposal. */
  scan: boolean;
  scan_offered: boolean;
  /** What the last proposal was sent of the repository: files, and how many names at its top. */
  files: { path: string; truncated?: boolean }[];
  listed: number;
  /** Counts the proposals; 0 before the first. */
  revision: number;
  /** The change that led to this proposal. */
  request?: string;
  summary?: string;
  agents: ProposedAgent[];
  /** The agents created from any proposal here. */
  made: { id: string; name: string; deleted?: boolean }[];
  /** While a proposal is written, and when the last request ended without one. */
  job?: { state: "pending" | "failed" | "cancelled"; request?: string; failure?: string; run?: ChatRun };
  updated_at?: string;
}

/** What became of one approved agent. */
export interface ThreadAgentSetupResult {
  id: string;
  outcome: "created" | "existing" | "failed";
  agent?: ThreadAgent;
  error?: { code: string; message: string };
}

const agentSetupPath = (projectId: string) => `/api/thread-agent-setups/${encodeURIComponent(projectId)}`;

export function getThreadAgentSetup(projectId: string, signal?: AbortSignal) {
  return request<ThreadAgentSetup>("GET", agentSetupPath(projectId), undefined, signal);
}

/** Saves answers, or an edit of one agent in the proposal `revision`. */
export function updateThreadAgentSetup(
  projectId: string,
  patch: { answers: ThreadAgentSetupAnswers; scan: boolean }
    | { revision: number; agent: Pick<ProposedAgent, "id" | "name" | "purpose" | "instructions" | "autonomy" | "limits"> & { choice: ChatChoicePatch } },
) {
  return request<ThreadAgentSetup>("PATCH", agentSetupPath(projectId), patch);
}

/** Proposes agents, or changes the proposal `revision` as `request` says. The same `client_id` starts nothing twice. */
export function proposeAgents(projectId: string, input: { client_id: string; request?: string; revision: number }) {
  return request<ThreadAgentSetup>("POST", `${agentSetupPath(projectId)}/job`, input);
}

/** Stops the proposal being written, or puts away the notice of one that ended without. */
export function stopProposingAgents(projectId: string) {
  return request<ThreadAgentSetup>("PUT", `${agentSetupPath(projectId)}/job`, { state: "cancelled" });
}

/** Creates the proposed agents with these ids; one that was created before is returned as it is. */
export function approveProposedAgents(projectId: string, agents: string[]) {
  return request<{ results: ThreadAgentSetupResult[] }>("POST", `${agentSetupPath(projectId)}/approve`, { agents });
}

/** Erases the answers and the proposal; the agents made from it stay. */
export function deleteThreadAgentSetup(projectId: string) {
  return request<{ project_id: string; deleted: boolean }>("DELETE", agentSetupPath(projectId));
}

/** The built-in Agent, where a path names the agent whose notes are meant. */
export const BUILTIN_AGENT = "builtin";

/** What an agent remembers for this person between threads: a decision or a preference. */
export interface AgentNote {
  id: string;
  text: string;
  /** The project it is about. Used only while access is ok. */
  project?: { id: string; name?: string; access: SourceAccess };
  /** The thread it was made in, while that exists. */
  thread_id?: string;
  created_at: string;
  updated_at: string;
}

export interface AgentNotes {
  on: boolean;
  /** Why the person cannot use the agent now: its notes are not used, but they can read and delete them. */
  agent_off?: AgentOff;
  limit: number;
  max_bytes: number;
  /** Newest first. */
  notes: AgentNote[];
}

/** How many notes went along with a question, and how many did not fit. */
export interface NotesUsed {
  used: number;
  left_out?: number;
}

/** Notes with an agent the person cannot use now. */
export interface LostNotes {
  agent_id: string;
  /** Absent once no thread with it is left. */
  agent_name?: string;
  agent_off: AgentOff;
  notes: number;
}

function notesPath(agent: string, note = "") {
  return `/api/thread-agents/${encodeURIComponent(agent)}/notes${note ? `/${encodeURIComponent(note)}` : ""}`;
}

/** The person's own notes with an agent; BUILTIN_AGENT for the built-in one. */
export function getAgentNotes(agent: string, signal?: AbortSignal) {
  return request<AgentNotes>("GET", notesPath(agent), undefined, signal);
}

/** Off saves and sends nothing; the notes stay. */
export function switchAgentNotes(agent: string, on: boolean) {
  return request<AgentNotes>("PATCH", notesPath(agent), { on });
}

/** `project_id` "" makes it a note about no project. */
export function updateAgentNote(agent: string, note: string, patch: { text?: string; project_id?: string }) {
  return request<AgentNote>("PATCH", notesPath(agent, note), patch);
}

export function deleteAgentNote(agent: string, note: string) {
  return request<{ id: string; deleted: boolean }>("DELETE", notesPath(agent, note));
}

export function deleteAgentNotes(agent: string) {
  return request<{ deleted: number }>("DELETE", notesPath(agent));
}

function threadPath(id: string) {
  return `/api/threads/${encodeURIComponent(id)}`;
}

export function getThread(id: string, signal?: AbortSignal) {
  return request<AgentThreadView>("GET", threadPath(id), undefined, signal);
}

export function updateThread(id: string, patch: ThreadPatch) {
  return request<AgentThread>("PATCH", threadPath(id), patch);
}

/** `notes` deletes the notes made in the thread too; without it they stay. */
export function deleteThread(id: string, notes = false) {
  return request<{ id: string; deleted: boolean }>("DELETE", `${threadPath(id)}${notes ? "?notes=true" : ""}`);
}

/** `continue_turn` names a stopped turn to go on from: its partial reply joins the history. */
export function startThreadTurn(id: string, input: { client_id: string; content: string; continue_turn?: number }) {
  return request<AgentMessage>("POST", `${threadPath(id)}/messages`, input);
}

export function stopThreadTurn(id: string, turn: number) {
  return request<AgentMessage>("PUT", `${threadPath(id)}/turns/${turn}`, { state: "cancelled" });
}

/** Accepts or rejects a change that waits for the person; accepting makes it, with everything checked again. options replaces those of the task it starts; confirm is the text a sensitive one asks to type; typed are the secret values it asks for, by name, which nothing may keep; leaveOut the items taken off its list, by id. */
export function decideAgentAction(id: string, action: string, decision: "accept" | "reject", { options, confirm, typed, leaveOut, runsIn }: { options?: StartOptions; confirm?: string; typed?: Record<string, string>; leaveOut?: string[]; runsIn?: SandboxState } = {}) {
  return request<AgentAction>("POST", `${threadPath(id)}/actions/${encodeURIComponent(action)}`, { decision, options, confirm, typed, leave_out: leaveOut, runs_in: runsIn });
}

/** What the options of a start can name. */
export interface StartChoices {
  rubrics: Rubric[];
  skills: Skill[];
  memories: Memory[];
  templates: Template[];
  /** Those that are not done. */
  tasks: TaskSummary[];
}

/** What a task of this project can be given, whichever project is selected. library is whether that module is on there. */
export async function listStartChoices(project: string, library: boolean, signal?: AbortSignal): Promise<StartChoices> {
  const read = <T>(path: string, more: { status?: string; limit?: number } = {}) =>
    request<T>("GET", `${path}${query({ project_id: project, ...more })}`, undefined, signal);
  const [{ templates }, { tasks }, rubrics, skills, memories] = await Promise.all([
    read<{ templates: Template[] }>("/api/templates"),
    read<{ tasks: TaskSummary[] }>("/api/tasks", { status: "queued,starting,running,needs_input,waiting,review,failed,stopped", limit: 200 }),
    library ? read<{ rubrics: Rubric[] }>("/api/rubrics") : { rubrics: [] },
    library ? read<{ skills: Skill[] }>("/api/skills") : { skills: [] },
    library ? read<{ memories: Memory[] }>("/api/memories") : { memories: [] },
  ]);
  return { templates, tasks, ...rubrics, ...skills, ...memories };
}

/** Puts back what a finished action changed, as the person's own change; refused when someone changed it since. */
export function undoAgentAction(id: string, action: string) {
  return request<AgentAction>("POST", `${threadPath(id)}/actions/${encodeURIComponent(action)}/undo`);
}

const planPath = (id: string, plan: string) => `${threadPath(id)}/plans/${encodeURIComponent(plan)}`;

/** Replaces the content of a draft; refused when the plan changed since `revision`. */
export function editThreadPlan(id: string, plan: string, edit: PlanEdit) {
  return request<AgentPlan>("PUT", planPath(id, plan), edit);
}

/** Creates everything in a plan; repeating it creates nothing twice. `start` lets its work start as blockers finish. */
export function approveThreadPlan(id: string, plan: string, input: { revision: number; start?: boolean; tracker?: string; runs_in?: SandboxState }) {
  return request<AgentPlan>("POST", `${planPath(id, plan)}/approve`, input);
}

/** Lets the work of an approved plan start by itself, or stops further starts. */
export function setThreadPlanStarts(id: string, plan: string, on: boolean) {
  return request<AgentPlan>("POST", `${planPath(id, plan)}/starts`, { on });
}

/** Throws a draft away. */
export function discardThreadPlan(id: string, plan: string) {
  return request<{ deleted: true; id: string }>("DELETE", planPath(id, plan));
}

// --- Reports (/api/threads/{id}/reports) ---------------------------------

/** A report's sections; every revision has all five, in this order (lib/agentReports.ts REPORT_SECTIONS). */
export type ReportSectionKey = "summary" | "evidence" | "tables" | "uncertainties" | "actions";

export interface ReportSection {
  key: ReportSectionKey;
  /** Markdown; rendered without raw HTML. */
  body: string;
}

/** The model call running on a report, or the last one that failed. */
export interface ReportJob {
  kind: "generate" | "refine";
  state: "pending" | "failed";
  section?: ReportSectionKey;
  instruction?: string;
  /** A turn's failure code, or unreadable, too_long, revisions_full. */
  failure?: string;
  /** What it ran on. */
  run?: ChatRun;
  /** The answer so far of a pending job; never stored. */
  draft?: string;
  started_at: string;
}

/**
 * A private report of an Agent thread: it belongs to the thread and is
 * erased with it. No project, artifact list or task holds it.
 */
export interface AgentReport {
  id: string;
  title: string;
  /** Saved revisions; 0 while the first is written. */
  revisions: number;
  job?: ReportJob;
  created_at: string;
  updated_at: string;
}

export interface ReportRevision {
  number: number;
  kind: "generated" | "refined" | "edited" | "restored";
  /** The one section a refine or an edit changed. */
  section?: ReportSectionKey;
  restored_from?: number;
  usage?: AgentMessage["usage"];
  /** What wrote it; absent for an edit, a restore and older revisions. */
  run?: ChatRun;
  created_at: string;
}

/** What a revision was made from. */
export interface ReportBasis {
  /** Answered exchanges read, and the oldest ones left out to fit. */
  turns: number;
  omitted?: number;
  from?: string;
  to?: string;
  files?: { name: string; kind: "csv" | "text"; included: string; truncated?: boolean }[];
  /** Work sources records, re-checked for the reader on every read. */
  work?: TurnSources[];
  /** Notes of the agent it was made with. */
  notes?: NotesUsed;
}

export interface ReportContent extends ReportRevision {
  sections: ReportSection[];
  basis: ReportBasis;
}

export interface AgentReportView extends AgentReport {
  /** The latest revision, or the one asked for; absent before the first. */
  revision?: ReportContent;
  /** Newest first. */
  history: ReportRevision[];
}

function reportPath(thread: string, report: string) {
  return `${threadPath(thread)}/reports/${encodeURIComponent(report)}`;
}

export function listThreadReports(thread: string, signal?: AbortSignal) {
  return request<{ reports: AgentReport[] }>("GET", `${threadPath(thread)}/reports`, undefined, signal);
}

/** Creates a report and starts generating it; a retry with clientId returns the same report. */
export function createThreadReport(thread: string, clientId: string) {
  return request<AgentReportView>("POST", `${threadPath(thread)}/reports`, { client_id: clientId });
}

export function getThreadReport(thread: string, report: string, revision?: number, signal?: AbortSignal) {
  const params = query({ revision: revision ? String(revision) : undefined });
  return request<AgentReportView>("GET", `${reportPath(thread, report)}${params}`, undefined, signal);
}

export function deleteThreadReport(thread: string, report: string) {
  return request<{ id: string; deleted: boolean }>("DELETE", reportPath(thread, report));
}

/** Generates every section again, or refines one as instruction asks. base is the latest revision seen. */
export function startThreadReportJob(
  thread: string,
  report: string,
  input: { kind: "generate"; base: number } | { kind: "refine"; section: ReportSectionKey; instruction: string; base: number },
) {
  return request<AgentReportView>("POST", `${reportPath(thread, report)}/job`, input);
}

/** Stops the running job, or dismisses a failed one. */
export function stopThreadReportJob(thread: string, report: string) {
  return request<AgentReportView>("PUT", `${reportPath(thread, report)}/job`, { state: "cancelled" });
}

/** Saves an edited section, or restores an earlier revision as a new one. */
export function reviseThreadReport(
  thread: string,
  report: string,
  input: { base: number; section: ReportSectionKey; body: string } | { base: number; restore: number },
) {
  return request<AgentReportView>("POST", `${reportPath(thread, report)}/revisions`, input);
}

// --- Schedules (/api/threads/{id}/schedules) ------------------------------

/** What marks a turn a schedule started or skipped. */
export interface TurnSchedule {
  /** May name a schedule deleted since. */
  schedule_id: string;
  /** The occurrence; absent for a run started by hand. */
  due_at?: string;
  /** Earlier occurrences this run stands for. */
  missed?: number;
  /** The report revision the run saved. */
  report_id?: string;
  revision?: number;
}

/** A schedule's newest run: a turn of its thread. A skipped one failed with the reason. */
export interface AgentScheduleRun extends TurnSchedule {
  turn: number;
  state: NonNullable<AgentMessage["state"]>;
  failure?: string;
  /** The account the turn ran on, as on its opener. */
  run?: ChatRun;
  at: string;
}

/** report: the next revision of the schedule's own report; reply: an ordinary answer. */
export type AgentScheduleOutput = "report" | "reply";

/** A question its owner has asked again on a calendar, in one private thread. */
export interface AgentSchedule {
  id: string;
  thread_id: string;
  thread_title: string;
  /** An archived thread's schedules do not run. */
  thread_archived?: boolean;
  question: string;
  output: AgentScheduleOutput;
  weekdays: ScheduleWeekday[];
  times: string[];
  timezone: string;
  missed_run: ScheduleMissedRun;
  enabled: boolean;
  notify: boolean;
  /** The notification carries the answer, in every channel that takes the event. */
  notify_text: boolean;
  /** Runs that failed in a row; stopped when they switched the schedule off. */
  failures: number;
  stopped?: boolean;
  report_id?: string;
  next_run_at: string;
  last_run?: AgentScheduleRun;
  created_at: string;
  updated_at: string;
}

export type AgentScheduleInput = Partial<
  Pick<
    AgentSchedule,
    "question" | "output" | "weekdays" | "times" | "timezone" | "missed_run" | "enabled" | "notify" | "notify_text"
  >
>;

function schedulePath(thread: string, schedule: string) {
  return `${threadPath(thread)}/schedules/${encodeURIComponent(schedule)}`;
}

/** The schedules of one thread, or of every thread the person owns. */
export function listAgentSchedules(thread: string | null, signal?: AbortSignal) {
  const path = thread ? `${threadPath(thread)}/schedules` : "/api/threads/schedules";
  return request<{ schedules: AgentSchedule[] }>("GET", path, undefined, signal);
}

export function createAgentSchedule(thread: string, input: AgentScheduleInput) {
  return request<AgentSchedule>("POST", `${threadPath(thread)}/schedules`, input);
}

export function updateAgentSchedule(thread: string, schedule: string, patch: AgentScheduleInput) {
  return request<AgentSchedule>("PATCH", schedulePath(thread, schedule), patch);
}

export function deleteAgentSchedule(thread: string, schedule: string) {
  return request<{ id: string; deleted: boolean }>("DELETE", schedulePath(thread, schedule));
}

/** Runs a schedule now; its next run stays as it is. */
export function runAgentSchedule(thread: string, schedule: string) {
  return request<AgentSchedule>("POST", `${schedulePath(thread, schedule)}/run`);
}

/** Where audio goes, as the consent dialog names it. */
export interface VoiceDestination {
  /** The name people see for the destination. */
  provider?: string;
  /** The endpoint's host and port. */
  host?: string;
  /** The endpoint is on the server's machine, so audio does not leave it. */
  local: boolean;
}

/** Whether dictation is on and where recordings go (GET /api/voice). */
export interface VoiceStatus extends VoiceDestination {
  /** An admin set [voice] transcribe_url. */
  enabled: boolean;
  /** False while offline mode holds an endpoint on another machine. */
  available: boolean;
  max_seconds: number;
}

export function getVoiceStatus(signal?: AbortSignal) {
  return request<VoiceStatus>("GET", "/api/voice", undefined, signal);
}

/**
 * Turns a recording (16 kHz mono 16-bit WAV) into text for the composer.
 * The server keeps neither, and nothing reaches the Agent. agreed is the
 * destination the person consented to: 409 voice_moved when the endpoint is
 * another one by now, and the recording goes nowhere.
 */
export async function transcribe(
  wav: Uint8Array<ArrayBuffer>,
  agreed: VoiceDestination,
  signal?: AbortSignal,
): Promise<{ text: string }> {
  const { provider, host, local } = agreed;
  const path = `/api/voice/transcriptions${query({ provider, host, local: String(local) })}`;
  if (isMockMode()) {
    const { mockRequest } = await loadMock();
    const response: MockResponse = await mockRequest("POST", path, { bytes: wav.byteLength }, activeProjectId);
    if (response.status >= 400) throw parseError(response.status, response.body, t("error.fallback.requestFailed"));
    return response.body as { text: string };
  }
  const response = await fetch(apiUrl(path), {
    method: "POST",
    headers: { Accept: "application/json", "Content-Type": "audio/wav" },
    body: new Blob([wav], { type: "audio/wav" }),
    signal,
    credentials: "same-origin",
  });
  return readResponse<{ text: string }>(response, path);
}

/**
 * A private CSV or plain-text file of a thread, or one sheet of a workbook
 * read as CSV, analysed once on upload. Its rows go to the model as data
 * with every later message of the thread.
 */
export interface AgentFile {
  id: string;
  name: string;
  kind: "csv" | "text";
  size: number;
  created_at: string;
  profile: AgentFileProfile;
}

export interface AgentFileProfile {
  delimiter: string;
  bom: boolean;
  has_header: boolean;
  lenient_quotes: boolean;
  rows: number;
  rows_in_file: number;
  columns_in_file: number;
  columns?: AgentFileColumn[];
  lines: number;
  problems: AgentFileProblem[];
  /** For a workbook's sheet: the format it was read from, and the sheet. */
  workbook?: "xlsx" | "xls" | "ods";
  sheet?: string;
}

/** A sheet of an uploaded workbook, offered by file_sheet_required. */
export interface AgentFileSheet {
  name: string;
  hidden?: boolean;
  /** Up to the last row and column that hold a value. */
  rows: number;
  columns: number;
  /** Its CSV would be over the size limit: it cannot be attached. */
  too_large?: boolean;
}

/** file_sheet_required's details: the sheets, and the name asked for. */
export interface AgentFileSheetChoice {
  sheet?: string;
  sheets: AgentFileSheet[];
}

/** The sheets an upload refused with file_sheet_required offers, or undefined. */
export function sheetChoiceOf(error: unknown): AgentFileSheetChoice | undefined {
  if (!(error instanceof ApiError) || error.code !== "file_sheet_required") return undefined;
  const details = error.details as { sheet?: unknown; sheets?: unknown } | undefined;
  if (!details || !Array.isArray(details.sheets)) return undefined;
  const sheets = details.sheets.filter(
    (s): s is AgentFileSheet =>
      !!s && typeof s.name === "string" && typeof s.rows === "number" && typeof s.columns === "number",
  );
  return { sheet: typeof details.sheet === "string" ? details.sheet : undefined, sheets };
}

export interface AgentFileColumn {
  name: string;
  type: "number" | "date" | "boolean" | "text" | "empty";
  count: number;
  missing: number;
  /** Exact decimal text, computed on the server. */
  sum?: string;
  mean?: string;
  min?: string;
  max?: string;
  decimal_comma?: boolean;
  distinct?: number;
  distinct_capped?: boolean;
  top?: { value: string; count: number }[];
}

export interface AgentFileProblem {
  code: string;
  row?: number;
  line?: number;
  count?: number;
  limit?: number;
  expected?: number;
  got?: number;
  /** The columns it concerns (ambiguous_numbers). */
  columns?: string[];
  /** First cell (A1) a workbook problem is about. */
  cell?: string;
}

export interface AgentFileView extends AgentFile {
  preview: {
    start: number;
    header?: string[];
    rows: { n: number; line: number; cells?: string[]; text?: string }[];
    more: boolean;
  };
}

export interface AgentFileLimits {
  max_bytes: number;
  max_files: number;
  max_rows: number;
  max_columns: number;
}

export function listThreadFiles(id: string, signal?: AbortSignal) {
  return request<{ files: AgentFile[]; limits: AgentFileLimits }>("GET", `${threadPath(id)}/files`, undefined, signal);
}

export function getThreadFile(id: string, fileId: string, options: { start?: number; limit?: number } = {}, signal?: AbortSignal) {
  const params = query({ start: options.start?.toString(), limit: options.limit?.toString() });
  return request<AgentFileView>("GET", `${threadPath(id)}/files/${encodeURIComponent(fileId)}${params}`, undefined, signal);
}

export function deleteThreadFile(id: string, fileId: string) {
  return request<{ id: string; deleted: boolean }>("DELETE", `${threadPath(id)}/files/${encodeURIComponent(fileId)}`);
}

/**
 * Attaches one file to a thread. The server reads the content, not the name
 * or type: a refusal comes back as file_too_large, file_limit or
 * file_<reason>. A workbook with several sheets is refused with
 * file_sheet_required (see sheetChoiceOf) until sheet names one.
 */
export async function uploadThreadFile(
  id: string,
  file: File,
  options: { sheet?: string; signal?: AbortSignal } = {},
): Promise<AgentFile> {
  const { sheet, signal } = options;
  const path = `${threadPath(id)}/files`;
  if (isMockMode()) {
    const { mockRequest } = await loadMock();
    const bytes = new Uint8Array(await file.arrayBuffer());
    const response: MockResponse = await mockRequest(
      "POST",
      path,
      {
        name: file.name,
        size: file.size,
        head: Array.from(bytes.subarray(0, 16)),
        text: new TextDecoder().decode(bytes),
        sheet,
      },
      activeProjectId,
    );
    if (response.status >= 400) throw parseError(response.status, response.body, t("error.fallback.uploadFailed"));
    return response.body as AgentFile;
  }
  const form = new FormData();
  if (sheet !== undefined) form.append("sheet", sheet);
  form.append("file", file, file.name || "file");
  const response = await fetch(apiUrl(path), {
    method: "POST",
    headers: { Accept: "application/json" },
    body: form,
    signal,
    credentials: "same-origin",
  });
  return readResponse<AgentFile>(response, path);
}

/**
 * One brief selected in a thread. Generate key once per proposal and keep it
 * for retries: the same key and content return the issue filed before.
 */
export interface ThreadProposalInput {
  key: string;
  title: string;
  description?: string;
  priority?: IssuePriority;
  labels?: string[];
}

export interface ThreadProposalResult {
  key: string;
  outcome: "created" | "replayed" | "failed";
  /** created or replayed: the triage issue as it is now. */
  issue?: IssueRef;
  /** failed: proposal_changed, issue_deleted or invalid_input. */
  error?: { code: string; message: string };
}

/**
 * Files 1 to 10 selected briefs as triage issues of one project the caller
 * operates. Only these fields are accepted; each proposal has its own outcome.
 */
export function fileThreadProposals(id: string, projectId: string, proposals: ThreadProposalInput[]) {
  return request<{ project_id: string; results: ThreadProposalResult[] }>(
    "POST",
    `${threadPath(id)}/proposals`,
    { project_id: projectId, proposals },
  );
}

/**
 * What became of one proposal filed from a thread. Without read access to
 * its project any more, only key, filed_at, report_deleted and readable
 * (false) are sent.
 */
export interface ThreadProposalStatus {
  key: string;
  filed_at: string;
  /** The key names a report the thread no longer holds, so no report page lists it. */
  report_deleted?: boolean;
  readable: boolean;
  project?: { id: string; name: string; archived: boolean };
  /** The issue as it is now; absent when it was deleted in Work. */
  issue?: IssueRef;
  /** Fingerprint of the title and description as filed (textHash in agentProposals.ts); only with issue. */
  text_hash?: string;
  /** Cancelled, and its last triage decision was a dismissal. */
  dismissed?: boolean;
  /** A person deleted the issue in Work. */
  issue_deleted?: boolean;
}

/** The proposals the owner filed from a thread, oldest first, with each issue as it is now. */
export function listThreadProposals(id: string, signal?: AbortSignal) {
  return request<{ proposals: ThreadProposalStatus[]; truncated?: boolean }>("GET", `${threadPath(id)}/proposals`, undefined, signal);
}

// --- Work sources (PUT /api/threads/{id}/sources) -------------------------

export type SourcePreset = "today" | "this_week" | "last_week" | "last_7_days" | "last_30_days" | "custom";

/**
 * A Work sources date range; from and to (both included) for custom only.
 * timezone is the zone it was saved in: each turn cuts the days in the
 * person's timezone and in this one only without one.
 */
export interface SourceRange {
  preset: SourcePreset;
  from?: string;
  to?: string;
  timezone: string;
}

/** A range resolved at one moment: its first and last day and [start, end). */
export interface SourceWindow {
  preset: SourcePreset;
  timezone: string;
  from: string;
  to: string;
  start: string;
  end: string;
}

/** not_linked: the thread's agent is not linked to the project (any more). */
export type SourceAccess = "ok" | "no_access" | "archived" | "missing" | "not_linked";

export interface ThreadSourcesView {
  projects: { id: string; name?: string; access: SourceAccess }[];
  range: SourceRange;
  window?: SourceWindow;
}

export interface TurnSourceProject {
  id: string;
  /** Filled on each read; absent once the owner no longer reaches it. */
  name?: string;
  access?: SourceAccess;
  counts?: {
    issues_opened: number;
    issues_closed: number;
    status_changes: number;
    tasks_created: number;
    waiting: number;
    /** The issue part of status_changes and waiting. */
    issue_changes?: number;
    waiting_issues?: number;
    cost_usd?: number;
  };
  usage?: "complete" | "partial" | "missing" | "none" | "unavailable";
  truncated?: boolean;
  stale?: boolean;
  partial?: boolean;
  /** Citation (ABC-12, issue:iss_…, task:tsk_…) to the record id. */
  cites?: Record<string, string>;
}

export interface TurnSources {
  generated_at: string;
  window: SourceWindow;
  projects: TurnSourceProject[];
  dropped?: { id: string; name?: string; reason: "no_access" | "archived" | "missing" | "budget" | "unavailable" | "not_linked" }[];
  bytes: number;
  truncated?: boolean;
}

/**
 * Attaches read-only Work data to a thread: up to 10 projects the caller
 * reads and a date range. No projects clears the selection.
 */
export function setThreadSources(id: string, projects: string[], range?: SourceRange) {
  return request<ThreadSourcesView>("PUT", `${threadPath(id)}/sources`, { projects, range });
}
