# API contract (v1)

Base: `http://127.0.0.1:8789`. JSON in, JSON out. All timestamps RFC 3339 UTC.
A client may send `X-Platform-Timezone: <IANA zone>`, the zone of the
person's browser, with any request; see [A person's timezone](#a-persons-timezone).
Errors: `{"error":{"code":"...","message":"...","hint":"...","hint_msg":{...}}}` with 400/401/403/404/409/413/500/502/503.
`hint` is optional and comes only with a raw error (`500 internal_error`,
`herdr_unavailable`, `herdr_error`) whose message is a Go error chain: it says
in plain words what the error means and what to do, and the UI shows it with
the message behind a Details toggle (see [System health](#system-health)).
`hint_msg` comes with every `hint` (see [Server text](#server-text)); the
`message` stays the server's own English. `details` carries what resolves
the error for the few codes that document it (`422 file_sheet_required`:
the workbook's sheets, see [Private files in a thread](#private-files-in-a-thread)).
`401 unauthorized` means the optional token is configured and the request did
not present a valid credential. `400 invalid_path` means the request path was
not canonical (a `..` segment, an encoded `%2f`/`%5c` separator, or a trailing
slash); such paths are rejected before routing. `403 origin_forbidden` means a
mutating request carried an `Origin` that is neither the request host,
`[server] public_url`, nor listed in `[server] allowed_origins`.
`403 host_forbidden` means the request `Host` is neither loopback, the concrete
listen address, `[server] public_url`'s host, nor listed in
`[server] allowed_hosts`. `403 human_gate` means a run's own token (see
[Run tokens](#run-tokens)) called a route only the human may call, and
`403 task_scope` means it reached for another task's secrets, and
`403 question_reads_only` that the task of a question about the code tried more
than reading, and `403 sandbox_reads_only` the same of a run whose sandbox
recipe is Read only. `502` means herdr returned an unrecognised protocol
error; `503` means herdr is unreachable or the client is shut down, and
`503 secrets_locked` means the secrets key has not opened since the server
started (see [Secrets key](#secrets-key)). `409` codes
include `illegal_transition`, `queue_full`, `usage_exhausted`,
`worktree_dirty`, `merge_conflict`, `kept_commit_changed` and
`rubric_incomplete`; deleting a task adds
`task_in_use` and `worktree_exists` (see [Editing and deleting
tasks](#editing-and-deleting-tasks)). Diff, cleanup and pull/merge requests also
return `worktree_exists` when a recorded worktree path cannot be inspected.
Everything that runs git in a task's folder, a start included, answers
`repository_changed` (409) when the folder's repository is not the one recorded
for it; nothing was run, and the message says how to go on.
The Changes view and pull/merge requests add
`not_a_repository`, `no_branch`, `no_remote`, `provider_unknown`,
`gh_missing`, `gh_unauthenticated`, `glab_missing`, `glab_unauthenticated`,
`az_missing` and `az_unauthenticated` (409) and `push_failed` and `pr_failed`
(502), and `sign_in_no_answer` (502) for a saved sign-in to the Git host that
hangs. Branch cleanup adds
`branch_unmerged` and `branch_checked_out` (409); see [Branches](#branches).
`remote_unread` (502) says that the Git host could not be read before a push.
Subtask handback adds
`parent_busy`, `parent_not_live` and `already_handed_back` (409); see
[Subtask handback](#subtask-handback). A task on a remote runner adds
`runner_offline` (409: its runner is not connected) and
`runner_unsupported` (409: the action does not reach a runner yet, or the
runner runs a Delta Agent too old for it); see [Remote runners](#remote-runners).
A start that cannot work as things are set up is `start_refused` (409), with
what to do in its message: no engine for the sandbox of the task's project, or
an OpenCode too old to start.
A person's own settings add `blocked_by_preferences` (409: they block what an
agent named, or what an Agent chat would run on) and
`model_preferences_changed` (409: an edit based on an older revision); see
[Subscription and model preferences](#subscription-and-model-preferences).
A task created with `choose` adds `no_headroom` (409, with `error.details`) and
`no_suitable_model` (409); see [Choosing a model](#choosing-a-model).
A JSON request body is read up to 1 MiB, except an artifact create or
update (9280 KiB; see the artifact notes under [Endpoints](#endpoints)); one
byte more is `413 payload_too_large`, with the limit in the message, and a
body that does not parse is `400 invalid_json`.
Trigger calls add `413 payload_too_large` (a body over 64 KiB); see
[Triggers](#triggers).

## Versioning and compatibility

This is API version 1, served under `/api` (there is no `/api/v1` prefix).
Every response under `/api/`, including errors, carries `X-API-Version: 1`,
the current major version.

Within a major version, changes are additive: new routes, optional request
parameters or body fields, response fields, enum values and SSE event types
may be added. Existing routes, inputs, response fields and their meanings,
status codes and error codes are not removed or changed incompatibly. Clients
should ignore unknown response fields and tolerate new enum values.

A deprecated route or field is marked `deprecated: true` in the OpenAPI
document and named with its replacement in its description and in this file.
It remains available for at least one minor release before removal. Removing
or incompatibly changing a route, field, meaning, status code or error code
requires a new major version, announced in `CHANGELOG.md` upgrade notes; the
previous major version stays available for at least one minor release.

The machine-readable contract is the checked-in OpenAPI 3.1 document
[`internal/api/openapi.json`](../../internal/api/openapi.json). The running
server serves it unauthenticated at `GET /api/openapi.json` and the
self-contained browsable reference at `GET /api/docs` (default
<http://127.0.0.1:8789/api/docs>). The document records each operation's
required role and human gate (`x-required-role`, `x-human-gate`) and its
security alternatives; `internal/api/openapi_test.go` fails when a route in
`internal/api/server.go` is undocumented, when the document lists a route
that no longer exists, or when role, human gate or security drifts from the
server's helpers. Keep `internal/api/openapi.json` and this file in step with
every wire change.

## Server text

Text the server words for a person in English (a setup step, a health
check, a status line, a note) may come with a sibling field named after it
with a `_msg` suffix: `summary` and `summary_msg`, `note` and `note_msg`.

```ts
interface ServerMessage {
  code: string;                          // a key of the panel's catalogue, always "server.…"
  params?: Record<string, string | number | ServerMessage>; // the values the message asks for;
                                         // a ServerMessage is a part worded by its own message
}
```

The panel words `code` with `params` from its message catalogue in the
reader's language, and shows the English field when the message is absent,
its code is unknown to that panel (or a nested message's is), or the values
do not fit. The English
field is unchanged: clients that ignore `_msg` see what they always saw. The
codes and their English are defined in Go (`internal/i18n`); the panel's
`web/src/i18n/messages/en.json` holds a copy of each. A `select` value of
`"none"` marks a part the English leaves out. A list of texts carries its
messages in a sibling named `<field>_msg`, aligned with the list: `notes` and
`notes_msg`. Text that stays English carries no `_msg`: raw errors
(`error.message`, a check's `detail`), values (paths, versions, commands,
names), and text written for an agent.

## Types

```ts
type TaskStatus = "queued"|"starting"|"running"|"needs_input"|"review"|"waiting"|"done"|"failed"|"stopped";
// waiting: the turn settled (as for review) but the agent left background work
// running (a background shell, a monitor, or an async subagent), or a subtask
// it delegated is still open (queued, starting, running, needs_input or
// waiting). It moves to review once that work ends and the agent stays idle
// for 5s and no subtask is open, or to running when the agent wakes. It holds
// no queue slot.

// The mode a task's agent runs in; see "Permission modes" below.
type PermissionMode = "cli"|"read_only"|"ask"|"edit"|"sandbox"|"full";

interface Task {
  id: string; title: string; prompt: string; repo_path: string;
  project_id?: string;         // project that owns the task
  agent_kind: "claude"|"codex"|"opencode"|"agy"|string;
  agent_model?: string;         // the model chosen: an id, a CLI alias, or a family ("claude-opus,newest", see Model families); empty = the CLI's default
  agent_effort?: string;        // reasoning effort / opencode variant; empty = default
  agent_account?: string;       // additional claude account id (claude, or opencode on claude-agent/<model>); absent = default
  agent_config_dir?: string;    // resolved CLAUDE_CONFIG_DIR used by the run
  permission_mode: PermissionMode; // resolved at creation; "cli" on tasks from before migration 0053
  sandbox?: TaskSandbox;        // what it changes about its project's hosts and limits; absent = nothing (see Project sandbox)
  status: TaskStatus;
  runner_id?: string;          // the remote runner it runs on, fixed at creation (for a pool: when the queue places it); absent = this server, or a pool not placed yet (repo_path is then the folder on the runner; see Remote runners)
  runner_pool?: boolean;       // it runs on any connected runner carrying every runner_labels entry (any runner when none) with a free slot; see Runner pools
  runner_labels?: string[];    // the labels its pool asks for; absent with runner_pool = any runner
  parent_id?: string;          // set on a follow-up task or a subtask
  created_by_user_id?: string; // the account that created it (migration 0064); absent
                               // for an agent, a schedule, a trigger or the operator token
  subtask_key?: string;        // set when an agent delegated this task (immutable)
  depends_on?: string;         // queue waits until this task is done
  artifact_refs?: {id: string; title: string; type: string; mime?: string}[]; // artifacts the brief references; mime for an image
  image_refs?: ImageRef[];     // images attached to the brief (immutable)
  auto_start?: boolean;        // queued work the scheduler may admit
  worktree?: boolean;          // runs in its own worktree (only with [git] worktrees on and a git checkout)
  profile_id?: string;         // the archived named agent it ran with; absent on every new task
  template_id?: string;        // preset the task was created from (immutable; absent on older tasks)
  context?: string;            // rendered skills/memories/rubric (and kept instructions) preamble
  platform_core?: string;      // the Delta Agent core rendered with `context` (response guide, protocols and API pointer); absent: they are in `context`
  autocompact_tokens?: number; // compaction window (claude, codex, opencode); absent: [agents] autocompact_tokens
  context_inputs?: {skill_ids: string[]; memory_ids: string[]; kept?: KeptSettings; no_agent_roster?: boolean};
                               // explicit picks `context` was rendered from; absent on older tasks. kept: the
                               // settings of an archived named agent it was started with
  schedule_id?: string;        // schedule that created the task
  trigger_id?: string;         // trigger that created the task (immutable)
  issue_id?: string;           // the issue this task advances
  bake_off_id?: string;        // the bake-off this task is a contender of (worktree always on)
  start_branch?: string;       // continues this existing branch (Branches page; worktree always on, immutable)
  start_worktree?: string;     // the existing worktree it continues, when the branch had one (or a detached worktree)
  rubric_id?: string;          // library rubric the task was briefed with
  rubric?: string[];           // criteria snapshot taken at creation time
  queue_hold?: QueueHold;      // queued task held by plan usage, a cost policy or memory pressure (see Queue)
  choice?: TaskChoice;         // why Delta Agent chose what it runs on; absent when it did not, or when the task runs on something else since (see Choosing a model)
  usage_limited?: boolean;     // the task hit a plan usage limit; a person may switch it (see Switching after a usage limit)
  question?: TaskQuestion;     // it only answers a question about the code
  created_at: string; updated_at: string; finished_at?: string; error?: string;
}

// A task that an agent of Agent mode started with ask_code. It runs in
// read_only, whatever is asked of it, and Delta Agent marks it done itself once
// it answered and changed nothing (docs/runtime-model.md, "Questions about the
// code").
interface TaskQuestion {
  text: string;                // the question as it was asked; prompt has it with the rules for answering
  follows?: string;            // the task of the earlier question it goes on from, when that one could not take it itself
  reads?: "worktree"|"checkout"|"folder"; // from its start on: its own worktree on the project's last commit,
                               // the project's checkout as it was, or a folder without git
  commit?: string;             // the commit it reads; absent without git
  uncommitted?: boolean;       // the project's checkout had uncommitted changes then: not read from a worktree, read from the checkout
  pending?: string;            // a next question its agent did not get yet
  pending_from?: string;       // the agent that asks it; absent when Delta Agent tells it to go on
  taken_over?: boolean;        // a person joined its conversation: it is theirs to close
  answered?: boolean;          // Delta Agent marked it done
  held?: "person"|"mode"|"subtasks"|"no_answer"|"changed"|"no_git"|"not_compared"|string;
                               // why it did not and left it in review
  cleaned?: boolean;           // Delta Agent removed its worktree, a day after it ended
}

// Set only while the task is queued; any other status clears it. See Queue.
interface QueueHold {
  reason:
    | "usage_exhausted"            // the account is out of plan usage
    | "project_agent_restricted"   // the project's policy does not allow the agent or account
    | "project_budget_reached"     // the project's monthly limit (Project cost policy)
    | "platform_budget_reached"    // the daily or monthly limit for all projects (Spend limits)
    | "automation_budget_reached"  // the automation daily limit (Spend limits)
    | "memory_pressure";           // the task's machine (this server or a runner) is above [queue] hold_above_memory_pressure (Queue)
  message?: string;            // human-readable, on policy and memory holds
  kind: string;                // usage_exhausted: the paying plan's kind ("opencode" for OpenCode Go, Mistral or Google Gemini; "codex" for ChatGPT; "claude" for Claude Code); other holds: the selected agent kind
  account?: string;            // usage_exhausted: the paying plan's account — claude: "default" or a claude account id; opencode: "mistral" or "google" ("" is OpenCode Go); other holds: the claude account ("default" or id), else ""
  runner?: string;             // usage_exhausted or memory_pressure: the remote runner held; absent = this server's
  pool?: boolean;              // every runner of the task's pool is out of usage or under pressure (runner is then set only when the pool had one candidate)
  window?: string;             // usage_exhausted: the label of the window that is full ("Weekly · Opus"), the last to reset when several are; absent for a pool whose runners are out of different ones
  resets_at?: string;          // when the usage window or budget period resets (for a pool: the first runner to reset); absent = unknown
  since: string;               // when this hold began
}

// GET /api/tasks/{id}/switch-options: subscriptions a task may switch to.
interface SwitchSubscription {
  kind: "claude"|"codex"|"opencode"|"agy";
  kind_label: string;
  account: string;             // "default" or a Claude account id for claude; "" otherwise
  label: string;               // the Claude account's label, or the agent's name
  current: boolean;            // the task's own agent kind and Claude account
  usage: "ok"|"limited"|"unknown"; // for the model a switch starts with there; "ok"/"limited" only for a trusted reading fresh within 15 minutes
  plan?: string;               // from the latest reading, even when usage is unknown
  resets_at?: string;          // when limited, the latest reset among the exhausted windows that model draws on
  windows?: LimitWindow[];     // all of the plan's, from the latest reading, even when usage is unknown
  billing?: "api_key"|"extra_usage"; // work there costs money by use: on an API key, or past its reached limit where the project allows that
  not_allowed?: boolean;       // the project does not allow work billed to an API key
  keeps_session?: boolean;     // a switch there can keep the agent's session (SwitchTaskInput.keep_session)
}
interface SwitchOptions {
  subscriptions: SwitchSubscription[];
  limit_stop?: LimitStop;      // the rest is there only while a usage limit keeps the task from going on
  recommended?: SwitchRecommendation;
  none_reason?: "no_headroom"|"none_allowed"; // nothing is recommended: all that suits the work is used up, or nothing else may run it here
  first_reset?: {label: string; resets_at: string}; // without a recommendation: the subscription that has room again first
}

// What to go on with after a usage limit. Only a person switches to it.
interface SwitchRecommendation {
  kind: string; kind_label: string; account: string; // as SwitchTaskInput takes them
  label: string;               // the subscription that pays ("Claude Code (Work)", "ChatGPT")
  model: string; model_label: string; effort?: string;
  same_agent: boolean;         // the coding agent the task runs on now
  headroom: string;            // as TaskChoice.headroom; "api_key" and "extra_usage" cost money
  limit?: TaskChoice["limit"]; // its tightest limit, when known
}

// A plan's usage limit that keeps a task from going on. It rests on what the
// queue, the agent CLI's own error record or Delta Agent recorded, never on
// words an agent wrote.
interface LimitStop {
  kind: string; account: string; label: string; // the subscription, and its name for people
  runner?: string;             // the remote machine whose sign-in is used up
  window?: string;             // which limit ("5-hour", "Weekly · Opus"); absent = not known
  resets_at?: string;          // absent = not known
  queued?: boolean;            // it waits in the queue, which starts it after the reset; others go on only when a person says so
  reset?: boolean;             // the limit has reset since: the task can go on where it is
  since: string;
}

// POST /api/tasks/{id}/switch body (empty body fields keep the CLI default).
interface SwitchTaskInput {
  agent_kind: string;
  agent_account?: string;      // claude only; ""/"default" = Default, named id = that account
  agent_model?: string;
  agent_effort?: string;
  keep_session?: boolean;      // claude to claude only: the session goes on there, and all of it is shared with that account
}

interface TaskStats {
  messages: number; last_activity_at?: string;
}

interface SubtaskSummary {
  id: string;
  key: string;                  // the delegating block's key, unique per parent
  title: string;
  status: TaskStatus;
  agent_kind: string;
  depends_on?: string;          // sibling subtask that must be done first
  profile?: ProfileSummary;     // the archived named agent an old one was given
  handed_back_at?: string;      // when the human last sent its outcome to the parent
}

// Task detail and task mutations (POST /api/tasks, PATCH, start, stop, retry,
// done, answer, messages, …) return a full TaskView. List endpoints return a
// compact TaskSummary instead (see below).
interface TaskView extends Task {
  run?: Run;
  usage?: TaskUsage;            // usage over every run, broken down by subscription and model
  stats?: TaskStats;            // present on GET /api/tasks/{id}
  warning?: string;             // degraded agent status and/or unresolved dependency, joined with "; "
  warning_msgs?: ServerMessage[]; // each advisory warning joins (see Server text)
  queue_position?: number;      // 1-based global admission position; omitted/0 when not queued
  children?: string[];          // follow-up task ids; present on GET /api/tasks/{id}
  subtasks?: SubtaskSummary[];  // tasks this task delegated, in creation order; GET /api/tasks/{id}, and GET /api/tasks without profile
  handed_back_at?: string;      // on a subtask: when its outcome was last sent to the parent
  parent_title?: string;        // on a subtask in GET /api/tasks and Dashboard.queued: the parent's title
  profile?: ProfileSummary;     // the archived named agent of an old task; nil without one
  issue?: IssueRef;             // the task's issue, when it has one that still exists
  started_by?: {agent?: string; thread_id: string}; // GET /api/tasks/{id}, only for the person whose Agent
                                // thread started it: the agent's name (absent for the built-in Agent) and that
                                // thread. Never for another member, an admin included, or a run token
  agent_finish?: AgentFinish;   // GET /api/tasks/{id}: an agent finished it by itself, or could not in this review
  limit_stop?: LimitStop;       // detail only: a usage limit is why the task does not go on
  merge_follow?: MergeFollow;   // its merged request, and why the task stays open after it
  context?: string;             // mirrors Task.context (detail only)
  rubric_checks?: RubricCheck[]; // human sign-off; present on GET /api/tasks/{id}
  rubric_check_ids?: string[];  // check bound to each criterion ("" = none), snapshotted with rubric
  checks?: CheckRun[];          // latest result per project check, in check order; GET /api/tasks/{id}
  checks_defined?: number;      // enabled checks of the task's project; GET /api/tasks/{id}
  dialog?: AgentDialog;         // the agent's dialog while status is needs_input (masked, see below)
  background?: BackgroundJob[]; // work the live run left running; drives waiting
  pending_secret_requests?: number; // consent requests waiting for the human (list and detail)
  secret_requests?: SecretRequest[]; // this task's consent requests, newest first; GET /api/tasks/{id}
  pending_sandbox_questions?: number; // what the sandboxed run asks a person (list and detail)
  sandbox_questions?: SandboxQuestion[]; // those of the latest run, newest first; GET /api/tasks/{id}
  sandbox_state?: "sandbox" | "host"; // where its latest run works, or before the first one its project (list and detail)
  host_note?: HostNote;         // with "host": the note on the project when it started; GET /api/tasks/{id}
  spend?: TaskSpend;             // spend against its task limit; GET /api/tasks/{id}, only when a task limit applies (see Spend limits)
}

// The compact task row returned by list endpoints: GET /api/tasks,
// GET /api/queue, POST /api/queue/order, GET /api/profiles/{id}/work,
// Dashboard.queued and search task hits. It carries the Task scalar fields and
// links, but no context, context_inputs or rubric; prompt is an excerpt of at
// most 240 characters (ending in "…" when cut); run is a RunSummary; and the
// detail-only TaskView fields (stats, children, rubric_checks, checks, dialog,
// secret_requests, sandbox_questions, spend) are absent. Subtasks are listed without profile.
// GET /api/tasks/{id} still returns the full TaskView.
interface TaskSummary extends Omit<Task,
  | "context" | "context_inputs" | "rubric" | "run" | "stats" | "children"
  | "rubric_checks" | "rubric_check_ids" | "checks" | "checks_defined"
  | "dialog" | "secret_requests" | "sandbox_questions" | "spend"> {
  prompt: string;               // excerpt: at most 240 characters, "…" when cut
  run?: RunSummary;
  usage?: TaskUsageSummary;     // total task cost over every run
  profile?: ProfileSummary;
  issue?: IssueRef;
  warning?: string;
  warning_msgs?: ServerMessage[];
  queue_position?: number;
  subtasks?: SubtaskSummary[];
  parent_title?: string;
  handed_back_at?: string;
  background?: BackgroundJob[];
  pending_secret_requests?: number;
  pending_sandbox_questions?: number;
}

interface RunSummary {
  started_at: string; ended_at?: string; last_activity_at: string;
  branch?: string; worktree_path?: string;
  usage?: { cost_usd: number }; // absent until the transcript reports usage
}

// A task's usage over every run, including earlier runs on another
// subscription or model. A resumed run contributes only the increase over the
// attempt before it (never below zero); a fresh run contributes its full
// report. Breakdown groups the work by subscription and reported model, in
// first-use order.
interface TaskUsage {
  input_tokens: number; output_tokens: number; reasoning_tokens: number;
  cache_read_tokens: number; cache_write_tokens: number;
  cost_usd: number;
  breakdown?: TaskUsagePart[];
}

interface TaskUsagePart {
  label: string;                // display label, e.g. "Claude Code (Work) · claude-sonnet-5"
  agent_kind: string;
  agent_account?: string;       // "default" or a Claude account id for claude; absent for other kinds
  model?: string;               // model reported by the runs in this part
  input_tokens: number; output_tokens: number; reasoning_tokens: number;
  cache_read_tokens: number; cache_write_tokens: number;
  cost_usd: number;
}

interface TaskUsageSummary {
  cost_usd: number;             // total task cost over every run
}

// GET /api/tasks/counts: how many tasks match the list filters, by status,
// ignoring status and paging. Every TaskStatus key is present, zero when none.
// A question about the code that is in review is in total and questions, not in
// counts.review: nobody has to review it.
interface TaskCounts {
  counts: Record<TaskStatus, number>;
  total: number;
  questions: number;            // tasks with `question`, in any status
}

// One background job, read from the agent's native transcript. Present on
// TaskView and DashboardRun while the run's agent process is alive. Jobs that
// predate the run (a resumed session's earlier process) are not reported.
interface BackgroundJob {
  id: string;                   // Claude task id, Codex unified-exec session id, OpenCode shell id, Antigravity CLI task or subagent id
  kind: "shell"|"monitor"|"agent";
  command?: string;             // the shell command, when the transcript names it
  description?: string;
  started_at: string;
}

interface ProfileSummary {
  id: string; name: string; role: string; emoji: string; accent: string;
}

interface ProjectStats {
  tasks: number;
  active: number;              // starting + running + needs_input + waiting
  needs_input: number;         // needs_input + review
  done: number;
  skills: number;
}

// What came of an agent of Agent mode that wanted to finish a task by itself
// (docs/runtime-model.md, Finishing a task), or that judged it done and closed
// it (Closing a task on judgement). A refusal to finish is there while the task
// is in the review it is about.
interface AgentFinish {
  state: "finished" | "refused" | "closed";
  agent: string; person?: string; // the agent's name, and whose agent it is
  reason?: "working" | "compared" | "subtasks" | "no_checks" | "check_missing" | "check_failed" | "check_unproven"
    | "rubric" | "no_worktree" | "uncommitted" | "base_moved" | "protected" | "merge_refused" | "changed" | "stopped"
    | "unreadable" | "usage_limit"; // the condition that was not met
  what?: string;                  // what reason is about: checks, a branch, a number of criteria
  merged?: boolean;               // the work is in base, also when the task was not marked done after it
  commit?: string; base?: string; // the commit the checks passed on (closed: the last merged one), and the branch it goes into
  checks?: string[];              // the checks that passed, by name
  criteria?: number;              // how many criteria a person confirmed
  judgement?: string;             // closed: why the agent judged it done, in its own words
  evidence?: "unchanged" | "merged" | "request"; // closed: it changed nothing, its work is in base here, or its request was merged
  url?: string;                   // closed: that request
  accepted?: boolean;             // closed: a person accepted a card
  not_passed?: string[];          // closed: the checks that had not passed, by name
  at: string;
}

// What follows from the request of a task that a person merged on the Git host
// (see Tasks after their merge).
interface MergeFollow {
  keep_open?: boolean;            // a person keeps the task open after its merge
  merge?: TaskMerge;              // the merge Delta Agent noticed
  held?: "host_unreadable" | "unsupported" | "other_request" | "later_commit" | "uncommitted" | "no_worktree"
    | "working" | "secret_request" | "subtasks" | "rubric" | "unreadable"; // why it stays in review; only while
                                  // it is in review and the project has close_merged_tasks on
  what?: string;                  // for "rubric": how many criteria are confirmed, "1/2"
}
interface TaskMerge {
  url: string; provider?: RequestProvider; number?: number;
  branch?: string; target?: string; // from and into
  commit?: string;                // the last commit of the request when it was merged; absent when the host does not say
  merged_at: string;
}

// GET /api/projects/{id}/merged-tasks
interface MergedTasks {
  tasks: { id: string; title: string; merge: TaskMerge }[]; // would be marked done
  held: number;                   // merged, but something in them is still open
  unread: number;                 // the Git host did not answer for these
}

// A project is a named working directory. It is the tenant for tasks,
// skills, memories, schedules and templates.
interface Project {
  id: string; name: string; path: string; description: string;
  archived: boolean;
  cleanup_claude_scratchpads: boolean; // default true; false keeps Claude scratchpads
  permission_mode: PermissionMode;            // default for tasks people start; new projects "cli", in the sandbox "ask"
  unattended_permission_mode: PermissionMode; // default for new schedules and triggers; new projects "sandbox"
  container_image_source: "auto" | "default" | "image"; // task container image (see Project container image); default "auto"
  container_image: string;      // the image for "image"; kept while another source is chosen
  sandbox: boolean;             // true: new runs start in the sandbox, false: on the host; chosen at creation (`runs_in`), and only a move changes it (see Project sandbox)
  host_note?: HostNote;         // a note on a project on the host, such as why it runs there; absent = none
  sandbox_settings: SandboxSettings; // the project's own hosts and limits there (see Project sandbox)
  sandbox_personal: boolean;    // default false; true brings the person's own instructions and skills into it, read-only
  protected_branches: string[]; // branches no agent merges into by itself; * stands for any text; [] = none
  close_merged_tasks: boolean;  // default false; true marks a task done after a person merged its request (see Tasks after their merge)
  close_merged_since?: string;  // merges before this do not count; absent = every merge does, or the setting is off
  runner_id?: string;           // remote runner its new tasks run on; absent = this server (see Remote runners)
  runner_pool?: boolean;        // its new tasks run on any connected runner carrying every runner_labels entry; runner_id is then absent (see Runner pools)
  runner_labels?: string[];     // the labels its pool asks for; absent with runner_pool = any runner
  runner_path?: string;         // the checkout's folder on its runner, or on every runner of its pool ("~" = each runner's home); absent = path
  runner_only?: boolean;        // response only: it runs on runners and path is not a folder on this server (the files pane and branches cannot read it here)
  git?: boolean;                // folder is a git checkout with a commit (new tasks default to a worktree); absent = no
  sample?: boolean;             // response only: a practice project POST /api/projects/sample made (see First-run setup); absent = no
  modules: Partial<Record<ModuleKey, boolean>>; // the project's own module switches; absent key = follow modules.enabled
  enabled_modules?: ModuleKey[]; // response only: modules on in this project (modules.enabled with `modules` applied), catalogue order
  created_at: string; updated_at: string;
  stats?: ProjectStats;
}

// The optional feature modules (see "Modules"). Tasks, approvals, review and
// settings are not modules: they are always on. "fleet" is the Subtasks
// module; the key stays as stored.
type ModuleKey =
  | "issues" | "fleet" | "library" | "artifacts" | "bake_offs"
  | "automations" | "connections" | "git_review" | "insights";

interface ModuleInfo {
  key: ModuleKey;
  label: string;                // "Connections & secrets"
  description: string;          // what the module adds, one sentence
  agents?: string;              // what agents are taught or given while it is on; absent = nothing
}

interface ProfileStats {
  total: number;
  active: number;               // starting + running + waiting
  needs_input: number;          // needs_input + review (a human is needed)
  done: number;
  failed: number;
  cost_usd: number;             // sum of task cost over every attempt; a resumed run counts only its increase over the attempt before it
  last_activity_at?: string;    // max(run.last_activity_at, task.updated_at)
}

// A named agent as it was before named agents left Work. Every one is archived
// and read-only: old tasks still name theirs, and a person can reuse its text.
interface AgentProfile {
  id: string; name: string; role: string; instructions: string;
  emoji: string; accent: string;
  agent_kind?: string;          // the default it gave its tasks; empty = configured default
  agent_model?: string;         // default model for agent_kind (requires agent_kind)
  agent_effort?: string;        // default effort for agent_kind (requires agent_kind)
  agent_account?: string;       // ""/absent = no pin; "default" = explicit Default; named id = pin; non-empty requires claude, or opencode on claude-agent/<model>
  permission_mode?: PermissionMode; // the mode it gave its tasks; absent = no opinion
  repo_path?: string;           // its checkout
  worktree: boolean;            // its worktree intent
  platform_core?: boolean;      // opted its tasks into the Delta Agent core
  autocompact_tokens?: number;  // its compaction window; absent = [agents] autocompact_tokens
  rubric_id?: string;           // its definition of done
  archived: boolean;
  created_at: string; updated_at: string;
  skill_ids: string[];          // active attached skills, stable (name, id) order
  memory_ids: string[];         // active scope=profile memories for this profile
  stats?: ProfileStats;         // present on list/detail responses
  skills?: Skill[];             // detail endpoint only
  memories?: Memory[];          // detail endpoint only (profile-scoped, active)
}

// What a named agent gave to a schedule, a trigger or a task, copied as it was
// when named agents were archived (see "Archived named agents").
interface KeptSettings {
  name: string;                 // the agent's name
  agent_id?: string;            // its archived AgentProfile
  role?: string; instructions?: string;
  agent_kind?: string;
  agent_model?: string;         // a model family stays a family
  agent_effort?: string;
  agent_account?: string;       // as on AgentProfile
  repo_path?: string;
  worktree: boolean;
  platform_core: boolean;
  autocompact_tokens?: number;
  permission_mode?: PermissionMode; // absent = it had none
  rubric_id?: string;
  skill_ids: string[];          // its skills and its own memories; an archived or deleted one is left out of a task
  memory_ids: string[];
}

type PausedReason = "agent_archived" | "agent_missing" | "agent_other_project";

// GET /api/archived-agents: what the upgrade did.
interface ArchivedAgents {
  count: number;                // named agents it archived
  archived_at?: string;         // absent when it archived none
  kept: number;                 // schedules and triggers that run with kept settings
  paused: number;               // those it switched off and nobody switched on again
}

interface Skill {
  id: string; name: string; description: string;
  when_to_use: string; instructions: string;
  tags: string[];
  group: string;                // heading in the library and skill pickers; "" = ungrouped
  builtin_key?: string;         // stable key for a skill seeded into every project
  builtin_version?: number;     // seed version recorded when the row was created
  archived: boolean;
  created_at: string; updated_at: string;
}

type MemoryScope = "global" | "profile" | "repo";
type MemorySource = "user" | "manual" | "learned";

interface Memory {
  id: string; content: string; category: string;
  importance: number;           // 1..5
  pinned: boolean;
  tags: string[];
  when_to_use: string;
  scope: MemoryScope;
  profile_id?: string;          // scope profile: the archived named agent it belongs to
  repo_path?: string;           // required when scope = repo
  source: MemorySource;
  archived: boolean;
  created_at: string; updated_at: string;
}

// A reusable definition of done. Criteria are an ordered checklist; a task
// snapshots them at creation so a library edit cannot rewrite a review.
interface Rubric {
  id: string; name: string; description: string;
  criteria: string[];           // 1..12, each <= 300 characters
  check_ids?: string[];         // aligned with criteria; "" = unbound; omitted when none is bound
  archived: boolean;
  created_at: string; updated_at: string;
  used_by_profiles?: number;    // archived named agents that had it as their default (list/detail)
}

type RubricState = "open" | "pass";

interface RubricCheck {
  position: number;             // index into Task.rubric
  state: RubricState;
  note: string;
  updated_at?: string;
}

// A project check: a command the server runs in a task's working directory
// when a turn settles into review. Defining one makes the server run that
// command as the operator (in a container like the task's with [container] on).
interface Check {
  id: string; project_id: string;
  name: string;                 // unique per project (case-insensitive), <= 80 characters
  command: string;              // run with sh -c, <= 4000 characters
  timeout_seconds: number;      // 1..21600, default 600
  enabled: boolean;             // default true
  run_on_review: boolean;       // default true; false = only on request
  created_at: string; updated_at: string;
}

// An auto-answer rule of one project: a recognised permission dialog
// whose request it allows in full is answered with its allow-once option.
interface DialogRule {
  id: string; project_id: string;
  kind: "command" | "edit" | "fetch" | "tool";
  match: "exact" | "prefix" | "path" | "domain" | "server";
                                // exact|prefix for command, path for edit,
                                // domain for fetch, server for tool
  pattern: string;              // <= 500 characters, one line (no control characters)
  note?: string;                // <= 300 characters
  enabled: boolean;             // default true
  uses: number;                 // dialogs it answered
  last_used_at?: string;
  created_at: string; updated_at: string;
}

type CheckRunStatus =
  "queued" | "running" | "passed" | "failed" | "timeout" | "error" | "cancelled";

// One execution of a check on a task. Name and command are snapshotted.
interface CheckRun {
  id: string; task_id: string; run_id?: string; check_id: string;
  name: string; command: string;
  dir?: string;                 // the run's worktree, else the task's repo_path
  source: "review" | "manual";
  status: CheckRunStatus;
  commit?: string;              // the commit its folder was on at the start; absent outside Git, for an older check
                                // and on a runner that does not report it
  tree?: "clean" | "dirty" | "moved"; // the folder from start to end; the result is about commit only when "clean"
  exit_code?: number;           // set when the command exited
  output?: string;              // last 64 KiB of combined stdout+stderr, ANSI stripped
  output_truncated?: boolean;
  reason?: string;              // timeout/error/cancel cause, e.g. "interrupted"
  duration_ms?: number;
  created_at: string; started_at?: string; finished_at?: string;
}

type LearningKind = "memory" | "skill";
type LearningStatus = "proposed" | "accepted" | "dismissed";

// A memory or skill an agent proposed at the end of a run. The human decides
// whether it enters the library; the proposal itself is never context.
interface Learning {
  id: string; task_id: string; run_id: string;
  profile_id?: string;
  kind: LearningKind;
  title: string; summary?: string; content: string;
  category?: string;            // memories only
  importance?: number;          // memories only, 1..5
  when_to_use?: string;
  group?: string;               // skills only: suggested library group
  tags: string[];
  status: LearningStatus;
  accepted_id?: string;         // created or linked memory/skill id
  created_at: string; updated_at: string;
}

type AgentSetupStatus = "scanning" | "proposed" | "applied" | "discarded";

// One specialist Claude proposed during project setup. skill_ids and
// missing_skills are resolved against the project's library on every read.
interface AgentProposal {
  key: string;                  // slug of the proposed name
  name: string; role: string;
  emoji?: string; accent?: string;
  why?: string;                 // one sentence grounded in the project
  instructions: string;
  skills: string[];             // library skill names as the agent wrote them
  skill_ids: string[];          // the names that matched a project skill
  missing_skills: string[];     // the names that did not; never attached
  exists?: boolean;             // a named agent of the project has this name
}

// A project setup session from before named agents left Work: a task that read
// the project and proposed named agents. It can be read and discarded.
interface AgentSetup {
  id: string; project_id: string; task_id: string;
  status: AgentSetupStatus;
  focus?: string;               // what the human asked Claude to weigh
  summary: string;              // project intent as Claude understood it
  proposals: AgentProposal[];
  revision: number;             // proposal blocks received; a change request bumps it
  created_profile_ids: string[];
  created_at: string; updated_at: string;
  task?: TaskView;
}

type ArtifactType = "html" | "doc" | "slides" | "design" | "whiteboard" | "image";

interface ArtifactSummary {
  id: string; project_id?: string; task_id?: string;
  key?: string;                 // stable key for an agent-revised artifact
  type: ArtifactType;
  title: string; description: string;
  mime?: "image/png" | "image/jpeg" | "image/gif" | "image/webp"; // image only; sniffed
  version: number;              // increments when the HTML or the image changes
  size_bytes: number;           // HTML length, or the image's bytes
  created_by: "user" | "agent";
  created_at: string; updated_at: string;
}

interface Artifact extends ArtifactSummary {
  run_id?: string;
  html: string;                 // complete self-contained document; "" for an image
                                // (its bytes are at GET /api/artifacts/{id}/raw)
  version_by?: "user" | "agent"; // who made the current version; absent when unknown
  version_task_id?: string;     // the task and run that made it (agent versions)
  version_run_id?: string;
  version_at: string;           // when the current version was made
  restored_from?: number;       // the earlier version a restore copied
}

interface ArtifactVersion {     // one entry of an artifact's history, no body
  version: number;
  current?: true;               // the artifact's own row; the rest are kept revisions
  type: ArtifactType;
  title: string; description: string; // as they were when the version was replaced
  mime?: string;                // image versions
  size_bytes: number;           // HTML length, or the image's bytes
  created_by?: "user" | "agent"; // absent for versions made before history was kept
  task_id?: string; run_id?: string;
  restored_from?: number;
  created_at: string;           // when this version was made
  replaced_at?: string;         // when the next version replaced it (absent: current)
}

interface ArtifactRevision extends ArtifactVersion {
  artifact_id: string;
  html: string;                 // "" for an image; its bytes are at …/revisions/{version}/raw
}

interface ArtifactDiff {
  artifact_id: string;
  from: ArtifactVersion; to: ArtifactVersion;
  mode: "source" | "text";      // the HTML lines, or the visible text one block per line
  binary?: true;                // either side is an image: no hunks; identical compares bytes
  changes: {field: "type" | "title" | "description"; from: string; to: string}[];
  identical: boolean;
  too_large: boolean;           // past a limit: reason is set and hunks is empty
  reason?: string;              // "more than 40,000 lines" | "more than 2,000 changed lines"
  from_lines: number; to_lines: number;
  added: number; removed: number;
  hunks: {from_start: number; from_lines: number; to_start: number; to_lines: number;
          lines: {kind: "context" | "add" | "del"; text: string; cut?: true}[]}[];
  truncated?: true;             // later hunks left out past 5,000 output lines
}

interface Image {               // an uploaded image; bytes at GET /api/images/{id}
  id: string;                   // img_…
  project_id?: string;
  task_id?: string;             // set once a brief or message sends it
  name: string;                 // base file name, whitespace collapsed; "image" when unnamed
  mime: "image/png" | "image/jpeg" | "image/gif" | "image/webp"; // sniffed, never claimed
  size: number;                 // bytes
  created_at: string;
}

interface ImageRef { id: string; name: string; mime: string; size: number }

interface Schedule {
  id: string; name: string; prompt: string;
  kept_settings?: KeptSettings; // of the archived named agent it used; absent without one, or once removed
  paused_reason?: PausedReason; // why the upgrade switched it off; cleared when a person switches it on
  template_id?: string;
  repo_path?: string;           // effective default (explicit > template > kept settings)
  agent_kind?: string;
  agent_model?: string;         // resolved like agent_kind and stored; "" = CLI default
  agent_effort?: string;
                                // no agent_account: each run inherits it from the template or
                                // kept settings (see Templates and task creation)
  permission_mode: PermissionMode; // resolved and stored; every task it starts runs in it
  worktree: boolean;
  kind: "interval" | "calendar"; // rows from before migration 0026 read "interval"
  interval_minutes: number;     // kind "interval": >= 1; kind "calendar": 0
  times?: string[];             // calendar: 24-hour "HH:MM" wall-clock times, sorted, unique, 1..48
  weekdays?: ScheduleWeekday[]; // calendar: Monday first; all seven when sent empty
  timezone?: string;            // calendar: IANA zone name; defaults to the server's zone
  missed_run: "skip" | "run_once"; // missed-occurrence policy; new schedules default to "skip"
  enabled: boolean;
  next_run_at?: string;         // UTC instant; missing/empty means due immediately
  last_run_at?: string;
  last_task_id?: string;        // most recently created task
  // The current skip streak: due occurrences skipped in a row because
  // blocked_by_task_id was still live. Scheduler-owned, cleared when the
  // schedule creates a task again (migration 0043).
  skipped_count: number;        // 0 without a streak
  skipped_since?: string;       // due time of the streak's first skipped occurrence
  blocked_by_task_id?: string;  // the live task the occurrences were skipped for
  skip_alerted_at?: string;     // when schedule_blocked went out for this streak
  blocked_by_status?: TaskStatus; // that task's status when read; not stored
  created_at: string; updated_at: string;
}

type ScheduleWeekday = "mon" | "tue" | "wed" | "thu" | "fri" | "sat" | "sun";

// POST /api/schedules/preview: when a cadence would run, by the scheduler's rules.
interface SchedulePreview {
  kind: "interval" | "calendar";
  interval_minutes?: number;    // interval only
  times?: string[];             // the cadence as it would be stored (normalized,
  weekdays?: ScheduleWeekday[]; // the server zone filled in)
  timezone?: string;
  missed_run: "skip" | "run_once";
  next_runs: string[];          // UTC instants, earliest first; next_runs[0] is next_run_at
}

interface Trigger {
  id: string; project_id?: string; name: string;
  prompt: string;               // brief; {{payload.path}} placeholders
  action: "task" | "issue";     // start a task (default) or file a triage issue
  kept_settings?: KeptSettings; // as on a schedule
  paused_reason?: PausedReason; // as on a schedule
  template_id?: string;
  repo_path?: string;           // effective default (explicit > template > kept settings > project)
  agent_kind?: string;
  agent_model?: string;         // resolved like a schedule's; "" = CLI default
  agent_effort?: string;
                                // no agent_account: inherited like a schedule's
  permission_mode: PermissionMode; // resolved and stored like a schedule's
  worktree: boolean;
  enabled: boolean;
  skip_while_active: boolean;   // skip while last_task_id is queued/active
                                // (action "issue": while last_issue_id is in triage)
  min_interval_seconds: number; // 0..2592000; 0 = off
  last_fired_at?: string;       // last call that created a task or issue
  last_task_id?: string;
  last_issue_id?: string;       // action "issue": the issue it filed last
  last_issue_identifier?: string; // its current identifier ("ABC-7"); absent once deleted
  fire_count: number;           // calls that created a task or issue
  created_at: string; updated_at: string;
}
// Create and rotate only: Trigger & {secret: string}. The secret is never
// stored or returned again; the server keeps its SHA-256 hash.

interface TriggerFireResult {
  status: "created" | "duplicate" | "skipped";
  trigger_id: string;
  task_id?: string;             // created, duplicate (action "task")
  task_url?: string;            // created, duplicate; on the host the caller used
  issue_id?: string;            // created, duplicate (action "issue")
  issue_identifier?: string;    // created, duplicate (action "issue"), e.g. "ABC-7"
  reason?: "disabled" | "module_off" | "paused" | "active" | "min_interval"; // skipped
  message?: string;             // skipped: one human-readable sentence
  active_task_id?: string;      // reason "active" (action "task")
  active_issue_id?: string;     // reason "active" (action "issue"): still in triage
  retry_after_seconds?: number; // reason "min_interval" (also a Retry-After header)
}

interface Usage {
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd: number;
  model: string;
  context_window: number;
}

// How a run used its agent's context (migration 0081): the main
// conversation's calls only, never subagents'; a resumed run counts only its
// own calls. A prompt is a call's whole input: fresh, cache-read and
// cache-written tokens.
interface RunContext {
  calls: number;                // model calls behind the figures
  start_tokens: number;         // the run's first call's prompt
  start_cached_tokens: number;  // the part of it read from the prompt cache
  peak_tokens: number;          // the largest prompt
  compactions: number;          // times the agent compacted its context
  compacted?: {                 // the first 50 of them
    at?: string;
    before_tokens: number;      // the context it started from
    after_tokens?: number;      // the context it left; absent when the log does not say
    trigger?: "auto" | "manual"; // Claude and OpenCode when known
  }[];
  cache_rewrites: number;       // calls whose cached context went more than half uncached (see below)
  cache_rewrite_tokens: number; // those calls' prompts not read from the cache
}

interface Run {
  id: string; task_id: string; attempt: number;
  herdr_session: string;        // the runtime it ran in: a herdr session, "platform/host" (built-in terminal host), or "runner:<runner id>"
  runner_id?: string;           // the remote runner it ran on; its workspace_id, pane_id and agent_name then start with "<runner id>/"
  workspace_id?: string; pane_id?: string; agent_name?: string;
  agent_kind: string;
  agent_account?: string;       // "default" or Claude account id for claude, absent/empty for other kinds; legacy empty Claude runs count as default (migration 0085)
  // The model this attempt was started with: an exact id, or the alias the
  // task names. Absent when the CLI's default was used, when a family had no
  // version, and before migration 0104. What the agent reports is usage.model.
  agent_model?: string;
  agent_model_choice?: string;  // the family agent_model was resolved from ("claude-opus,newest"); absent for a task that names the model
  agent_session_id?: string; transcript_path?: string;
  transport?: "app-server" | "stream-json" | "acp"; // Codex, Claude Code or a custom ACP agent driven over structured messages: no terminal app, so POST /keys takes only esc; absent for the agent's terminal app
  status: "starting"|"running"|"needs_input"|"ended";
  started_at: string; ended_at?: string; exit_reason?: string;
  last_activity_at: string;
  usage?: Usage;                // absent until the transcript reports tokens/cost
  context?: RunContext;         // absent until the log shows a call of the run
  resumed?: boolean;            // this attempt reattached to the previous session
  permission_mode?: PermissionMode; // the mode this attempt launched with; absent before migration 0053
  sandbox?: SandboxRecipe;      // what this attempt may reach; absent without the project's sandbox (see Project sandbox)
  billing?: "subscription"|"api_key"; // its account's billing mode when it started; absent = none yet (follows the account's current mode)
  prompt_delivery_id?: string;  // set once the initial prompt is durable; "resumed" for a resumed attempt
  // Isolated git worktree (present when the task ran with [git] worktrees on).
  worktree_path?: string;
  branch?: string;
  base_commit?: string;
  base_branch?: string;
  // Shared checkout (no worktree): git tree of the whole checkout taken at the
  // task's first run start; later runs carry it. The Changes view diffs it.
  base_tree?: string;
  // Pull/merge request opened from this run's branch (POST /pr); later runs carry it.
  pr_url?: string;
  // Shared checkout (no worktree): the branch the checkout had checked out,
  // read at start and again when a turn settles or the run ends. Absent on a
  // detached HEAD or outside git. A task merges and opens requests from it.
  checkout_branch?: string;
  // The agent CLI's version when the run started ("2.1.346"), read from the
  // binary the run used: the host's, the container image's, or the runner's
  // (reported when it connected). Absent for custom agents, a version that
  // could not be read, and runs before migration 0073.
  agent_version?: string;
  // Where agent_version fell against the range this server was tested with,
  // at the run's start; never recomputed (see Agent CLI compatibility).
  agent_compat?: "ok"|"old"|"new"|"unknown";
}

interface Message {
  id: string; run_id: string; seq: number;
  role: "user"|"assistant"|"tool"|"system";
  kind: "text"|"thinking"|"tool_use"|"tool_result"|"diff"|"terminal"|"status"|"error";
  content: string;            // markdown for text; JSON string for tool_use/tool_result
  content_msg?: ServerMessage; // a status line Delta Agent wrote (role system, kind status),
                               // from migration 0063 on: its code and values; content
                               // stays the English, which search and exports read.
                               // On a tool_result, server.message.outputTrimmed
                               // ({size, days}) marks output the tool output trim cut
                               // to its first and last kilobyte (see Settings)
  tool_name?: string;         // on an error of role system, "usage_limit" says that a plan's limit ended the turn
  partial: boolean; created_at: string;
  actor_id?: string;          // the person behind a user or system message (migration
  actor_name?: string;        // 0064): their account id and name at the time, or
                              // "operator" / "Operator token". A name without an id
                              // is an agent of Agent mode that wrote the message
}

interface DashboardRun {
  task_id: string; run_id: string; title: string; repo_path: string;
  agent_kind: string; status: TaskStatus;
  started_at: string; last_activity_at: string;
  last_message?: string; pending_prompt?: string; // last_message: at most 160 characters
  last_message_msg?: ServerMessage; // when the last message is a status line with a code
  dialog?: AgentDialog;        // parsed dialog; pending_prompt is its plain text (both masked)
  cost_usd: number;            // task cost over all its runs; 0 without usage or a list price
  duration_seconds: number;    // ended_at (or last activity, or now) - started_at
  current_tool?: string;       // latest tool_use name, when one was captured
  warning?: string;            // mirrors TaskView.warning
  warning_msgs?: ServerMessage[]; // mirrors TaskView.warning_msgs
  background?: BackgroundJob[]; // mirrors TaskView.background
  pending_secret_requests?: number; // mirrors TaskView.pending_secret_requests
  pending_sandbox_questions?: number; // mirrors TaskView.pending_sandbox_questions
  sandbox_questions?: SandboxQuestion[]; // those questions, oldest first
  parent_id?: string;          // on a subtask: the task that delegated it
  subtask_key?: string;        // on a subtask: its key within the parent
  parent_title?: string;       // on a subtask: the parent's title
  subtasks?: SubtaskSummary[]; // on a parent: its subtasks in creation order (no profile)
  permission_mode?: PermissionMode; // the run's launch mode, else the task's (runs from before migration 0053)
  question?: boolean;          // the task only answers a question about the code; one in review is in no list here
}

interface Dashboard {
  counts: Record<TaskStatus|"total"|"done_today", number>;
  sandbox_questions?: number;   // tasks under needs_input that are at work and whose sandbox asks something
  needs_input: DashboardRun[];
  active: DashboardRun[];
  recently_done: DashboardRun[];
  queued: TaskSummary[];        // queued tasks in FIFO order, max 50; a subtask carries parent_title
  repo_warnings: {repo_path: string; task_ids: string[]}[];
  herdr: {ok: boolean; version?: string; protocol?: number; session: string;
          backend: "herdr" | "direct"; error?: string;
          hint?: string;  // error in plain words and what to do; error stays the raw text
          hint_msg?: ServerMessage;
          problem?: "missing" | "protocol"; // why herdr cannot be used, when known: not installed, or
                              // older than protocol 22 (version and protocol are then its own)
          install_url?: string;   // with problem: herdr's install and update page
          switch_to?: "direct";   // with problem, where the built-in host runs: PATCH /api/settings
                              // {"runtime.backend": "direct"} ends the problem
          host?: HostBuild}; // the runtime: herdr, or the built-in terminal host (session "platform/host")
  proposed_learnings: number;   // agent proposals waiting in the library inbox
  bake_offs: OpenBakeOff[];     // undecided bake-offs, ready ones first, then newest first (at most 20; see Bake-offs)
  external_db_writes?: ExternalDBWrites; // set once something outside the server wrote the database
  health?: HealthSummary;       // the server's last run of the system checks; absent until one ran
  updates?: UpdateStatus;       // release-check status; absent on an older server
  generated_at: string;
}

// What the last run of the system checks found (GET /api/health/checks).
interface HealthSummary {
  status: "ok" | "info" | "warn" | "fail"; // the worst finding
  fail: number;
  warn: number;
  checked_at: string;
}

// Under the direct backend, while the host answers: does the built-in
// terminal host run the server's code? A running host keeps the binary it
// started from, and stopping it ends every agent in it. The server
// also retires an "older" host that reports its build (started is set) once
// it has no workspace, and starts a fresh one.
interface HostBuild {
  status: "current" | "older" | "other"; // older: built before the server's; other: a different build not known to be older
  build?: string;          // SHA-256 prefix of the host's executable; absent for a host from before builds were reported
  started?: string;        // RFC 3339; absent likewise
  server_version: string;  // the server's own version
  server_build?: string;   // and executable hash
}

// Commits to delta-agent.db by another process since the server started (an
// agent or tool writing the file directly, bypassing the API's checks; the
// server's own CLI commands count too). count is the number of 10 s checks
// that saw a change, not rows.
interface ExternalDBWrites {
  count: number;
  first: string;  // RFC 3339
  last: string;
}

// GET /api/projects/{id}/insights?weeks=N. Every per-week array is aligned
// with weeks, oldest first; the last week is the current, partial one.
interface ProjectInsights {
  project_id: string;
  generated_at: string;
  timezone: string;             // abbreviation of the zone the weeks are cut in, e.g. "CET"
  timezone_name: string;        // its IANA name: the caller's timezone, else the server's
  from: string; to: string;     // window: Monday 00:00 of the first week .. now
  weeks: InsightWeek[];
  agents: InsightAgent[];       // names every agent key used below
  cost: InsightCost;
  context: InsightContext;
  waits: InsightWaits;
  outcomes: InsightOutcomes;
  schedules: InsightSchedule[];
}

// GET /api/projects/insights?weeks=N. Spend across every project over the
// same local weeks, unfiled tasks on their own.
interface CrossProjectInsights {
  generated_at: string;
  timezone: string;
  timezone_name: string;
  from: string; to: string;
  weeks: InsightWeek[];
  total: InsightSpend;          // every listed project and the unfiled tasks
  weekly: InsightSpend[];       // aligned with weeks
  projects: ProjectSpend[];     // projects with runs in the window, by spend
  unfiled?: UnfiledSpend;       // tasks of no project; absent when none ran in the window
}

interface UnfiledSpend {
  total: InsightSpend;
  weeks: InsightSpend[];        // aligned with CrossProjectInsights.weeks
}

interface ProjectSpend {
  project_id: string;
  name: string;
  path: string;
  archived?: boolean;
  total: InsightSpend;
  weeks: InsightSpend[];        // aligned with CrossProjectInsights.weeks
}

interface InsightWeek {
  label: string;                // ISO week, "2026-W48"
  start: string;                // Monday 00:00 in the weeks' zone
  date: string;                 // that Monday in that zone, "2026-11-23"
}

interface InsightAgent {
  key: string;                  // archived named agent's id, or "kind:<agent kind>" for work without one
  profile_id?: string;
  kind?: string;                // unnamed rows only
  name: string;                 // its name, the agent kind's label, or "Deleted agent"
  emoji?: string; accent?: string;
  archived?: boolean;
  deleted?: boolean;            // the profile row no longer exists
}

interface InsightTokens {       // as the agents reported them
  input_tokens: number;         // codex includes cached input; claude/opencode do not
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

interface InsightSpend {        // runs that started in the period
  runs: number;
  cost_reported_runs: number;   // runs with a cost (Claude's own once its agent exited, else priced; Codex/OpenCode priced; see run.usage)
  cost_usd: number;
  api_key_usd: number;          // the part of cost_usd billed by API key (or on an account with no mode): what spend limits count
  subscription_usd: number;     // the part on subscription accounts: list-price value, never billed per token
  tokens: InsightTokens;
}

interface InsightCost {
  total: InsightSpend;
  weeks: InsightSpend[];
  agents: {agent: string; total: InsightSpend; weeks: InsightSpend[]}[]; // by cost, output, runs
  models: {kind: string; model: string; total: InsightSpend}[];          // model "" = never reported
}

// The window's runs with context figures (run.context), each at the cost it
// added itself, in the week it started.
interface InsightContext {
  long_tokens: number;          // 200000: a run whose peak passed it is long
  measured_runs: number; measured_cost_usd: number;
  long_runs: number; long_cost_usd: number;
  compacted_runs: number; compactions: number;
  rewrite_runs: number; cache_rewrites: number; cache_rewrite_tokens: number;
  runs: InsightContextRun[];    // long, compacted or rewriting runs; costliest first, at most 100
}

interface InsightContextRun {
  run_id: string; task_id: string; task_title: string; attempt: number;
  agent: string;                // key in ProjectInsights.agents
  kind: string; model?: string;
  started_at: string;
  cost_usd: number;             // what the run added: a resumed run less the attempt before it
  context: RunContext;
}

interface InsightWaitStats {
  total_seconds: number;        // time in the state during the period, split at week edges; open waits count to now
  count: number;                // waits that ended in the period
  median_seconds: number;       // of those waits, each measured whole (nearest rank)
  p90_seconds: number;
  open?: number;                // waits still open now (window totals only)
}

interface InsightWaits {
  needs_input: InsightWaitStats; // held on a prompt the human must answer
  review: InsightWaitStats;      // settled turn waiting for the human
  weeks: {needs_input: InsightWaitStats; review: InsightWaitStats}[];
}

interface InsightOutcome {      // tasks created in the period, by current status
  tasks: number;
  done: number; failed: number; stopped: number;
  open: number;                 // every other status
  started: number;              // tasks with at least one run
  runs: number;
  retried: number;              // tasks that needed more than one run
}

interface InsightOutcomes {
  total: InsightOutcome;
  weeks: InsightOutcome[];      // by creation week
  agents: (InsightOutcome & {agent: string})[];
}

interface InsightSchedule extends InsightOutcome { // outcome of the tasks it created in the window
  id: string; name: string; enabled: boolean;
  deleted?: boolean;            // schedule removed; name is its last task's title
  skipped: number;              // occurrences skipped (previous task still active)
  create_failed: number;        // occurrences whose task could not be created
  last?: {                      // most recent occurrence at any time
    outcome: TaskStatus | "skipped" | "create_failed";
    at: string;
    task_id?: string;
  };
}

// One consumed allowance. percent is the share used; values above 100 are
// preserved and the client clamps the meter width.
interface LimitWindow {
  key: string;                  // "session" | "weekly" | "monthly" | provider/bucket id (agy: gemini-weekly, gemini-5h, 3p-weekly, 3p-5h)
  label: string;                // "5-hour", "Weekly", "Weekly · Opus", "Gemini Models · Weekly", ...
  percent: number;
  limited?: boolean;            // provider reports the window exhausted
  resets_at?: string;           // absent when no window is active
}

interface ProviderLimits {
  kind: "claude" | "codex" | "opencode" | "agy" | string;
  label: string;
  account?: string;             // claude: "default" or an account id; opencode: "mistral" or "google" for a provider plan ("" is OpenCode Go)
  plan?: string;                // "Team", "Plus", ...
  status: "ok" | "unavailable";
  reason?: string;              // why unavailable
  default_model?: string;       // agy: the configured default model (settings.json)
  windows: LimitWindow[];       // never null; may be empty
  updated_at?: string;          // fetch time, Codex's last token_count, or
                                // the last Claude run that reported usage
}

interface LimitsSnapshot {
  offline?: boolean; // true with providers: [] while network.offline is set
  // Claude (default), additional Claude accounts in creation order, Codex,
  // OpenCode Go (and OpenCode's Mistral/Google provider plans), and
  // Antigravity CLI (Gemini and Claude/GPT groups, each weekly and 5-hour).
  // Every extra claude account has its own provider row.
  providers: ProviderLimits[];
  generated_at: string;
}

interface ClaudeAccount {
  id: string;                   // "default" for the implicit ~/.claude account
  label: string;
  config_dir: string;           // CLAUDE_CONFIG_DIR; empty for a config-less added account; several accounts may share one
  default?: boolean;            // the default account cannot be deleted
  signed_in: boolean;           // host credential file, matching macOS Keychain item, or a held sign-in
  created_at?: string;
}

interface Template {
  id: string;
  name: string;
  prompt: string;
  repo_path?: string;
  agent_kind?: string;
  agent_model?: string;         // requires agent_kind
  agent_effort?: string;        // requires agent_kind
  agent_account?: string;       // ""/absent = no pin; "default" = explicit Default; named id = pin; non-empty requires claude, or opencode on claude-agent/<model>
  permission_mode?: PermissionMode; // beats kept settings' mode; absent = no opinion
  worktree: boolean;
  created_at: string; updated_at: string;
}

interface DiffFile {
  path: string;
  status: "added"|"modified"|"deleted"|"renamed"|"copied"|"typechange"|"untracked"|"conflicted";
  additions: number; deletions: number;
  binary: boolean;              // binary or too large to inline; no patch content
  touched?: boolean;            // snapshot mode: edited by this task's file tools
}

interface DiffResult {
  mode: "worktree"|"snapshot";  // snapshot: shared checkout against run.base_tree
  base_commit: string;          // worktree mode; "" in snapshot mode
  base_tree?: string;           // snapshot mode
  base_at?: string;             // snapshot mode: when the snapshot was taken
  branch: string;               // snapshot mode: the checkout's branch, "" if detached/unborn
  worktree_path: string;        // the worktree, or the repository root in snapshot mode
  files: DiffFile[];            // never null
  patch: string;                // unified diff with a/ b/ prefixes, capped at ~2 MiB
  attributed?: boolean;         // snapshot mode: `touched` marks were computed
  truncated?: boolean;          // the file list reached its source limit
}

type RequestProvider = "github" | "gitlab" | "azure-devops" | "gitea" | "bitbucket";

interface PullRequest {         // a GitHub or Azure DevOps pull request, or a GitLab merge request
  url: string;
  provider: RequestProvider;
  remote: string;               // the remote the branch was pushed to
  branch: string;
  base_branch?: string;         // absent when the provider picks the repository default
  existing?: boolean;           // a request for the branch was already open; the push updated it
}

interface RequestDestination {
  remote?: string;              // the remote a push would use
  remote_url?: string;          // source forge repository, credentials removed
  push_url?: string;            // effective push address, credentials removed
  push_id?: string;             // opaque confirmation of the exact push address
  target_remote?: string;       // target repository remote
  target_url?: string;          // target address, credentials removed
}

interface PullRequestTarget extends RequestDestination {
  remote_error?: string;        // why no remote could be chosen (POST would be 409 no_remote)
  detected?: RequestProvider;   // the provider the address names; absent when it names none
  providers: {
    provider: RequestProvider;
    label: string;              // provider display name
    noun: string;               // "pull request" | "merge request"
    cli: string;                // "gh" | "glab" | "az" | "" for API providers
    installed: boolean;         // CLI present on task machine, or matching API connection configured
  }[];
}

interface MergeResult {
  merged: boolean;              // true on success
  branch: string;
  base_branch: string;
  commit?: string;              // the base's new tip (the merge commit)
  // "checkout": merged in the checkout that has the base checked out;
  // "ref": the base is checked out nowhere, so its ref was moved to a merge
  // commit built without touching any working tree; "none": already merged.
  method?: "checkout"|"ref"|"none";
  checkout?: string;            // the checkout merged in (method "checkout")
  already_merged?: boolean;     // nothing to do; no timeline row
}

// GET /api/branches: the project's repositories, each with its local branches
// and worktrees compared with a base branch.
interface BranchReport {
  project_id: string;
  repos: RepoBranches[];        // the project folder first, then other repos its tasks ran in (max 8)
}

interface RepoBranches {
  path: string;                 // the repository's main checkout, on runner_id when set
  runner_id?: string;           // the remote runner it is on; absent for this server
  runner?: string;              // that runner's name
  base: string;                 // what branches are compared with
  default_base: string;         // origin/HEAD, else main, else master, else the checked-out branch
  base_head?: string;
  current: string;              // branch checked out in the main checkout; "" when detached
  base_checkout?: BranchCheckout; // where a merge into base runs; absent = checked out
                                // nowhere, so a merge moves only the ref
  local_branches: string[];     // every local branch, for a base picker
  branches: GitBranch[];        // the base itself left out; newest commit first; max 500
  truncated?: boolean;
  error?: string;               // the repository could not be read (or its runner is away
                                // or too old); branches is empty
}

interface GitBranch {
  name: string;                 // "" for a worktree on a detached HEAD
  head: string;
  subject?: string;             // the head commit's subject
  committed_at?: string;
  merged: boolean;              // the base has every commit, or their changes
  merged_by?: "ancestry" | "patch"; // absent when not merged; see below
  ahead: number;                // commits the base lacks
  behind: number;               // base commits the branch lacks
  upstream?: string;
  checkout?: BranchCheckout;    // where it is checked out; absent when nowhere
  pr_url?: string;              // latest request a task opened for it
  tasks: BranchTask[];          // tasks that worked on it, newest run first
}

interface BranchCheckout {
  path: string;
  main?: boolean;               // the main checkout; never removed
  platform?: boolean;           // under Delta Agent's worktree root
  missing?: boolean;            // registered, but the folder is gone
  dirty?: boolean;              // uncommitted changes (never counted as merged)
  locked?: boolean;
}

interface BranchTask {
  id: string; title: string; status: TaskStatus; run_id: string;
  isolated: boolean;            // in its own worktree; false = shared checkout on the branch
  issue_id?: string;
}

// GET /api/tasks/{id}/branch
interface TaskBranch {
  repo: string;                 // main checkout
  base: string;                 // what the task merges into
  isolated: boolean;
  branch: GitBranch;
  base_checkout?: BranchCheckout; // where a merge into base runs; absent = checked out
                                // nowhere, so a merge moves only the ref
}

// GET /api/pull-requests: every pull or merge request the project's tasks
// opened, with the status last read from its provider.
interface PullRequestReport {
  project_id: string;
  pull_requests: PullRequestEntry[]; // newest recorded first; one entry per URL
}

interface PullRequestEntry {
  url: string;
  provider?: RequestProvider;   // read from the URL; absent when it names none
  number?: number;
  repo: string;                 // the checkout the task ran in, on runner_id when set
  runner_id?: string;           // the remote runner the task ran on; its CLIs read the status
  branch?: string;              // the run's worktree branch, else its checkout_branch
  base_branch?: string;
  recorded_at: string;          // when the newest run that recorded it started
  tasks: BranchTask[];          // tasks whose runs recorded it, newest run first
  status?: PullRequestStatus;   // last read; absent until the first read
  status_stale?: boolean;       // older than its reuse window; read it again
}

// GET /api/pull-requests/statuses: several at once.
interface PullRequestStatusReport {
  project_id: string;
  statuses: PullRequestStatus[]; // newest recorded first; a URL no task recorded is left out
}

// GET /api/pull-requests/status: one request as gh, glab or az report it.
interface PullRequestStatus {
  url: string;
  provider: RequestProvider | "";
  number?: number;
  title?: string;
  state?: "open" | "merged" | "closed"; // a draft is open with draft: true
  draft?: boolean;
  author?: string;
  source_branch?: string;
  target_branch?: string;
  review?: "approved" | "changes_requested" | "review_required" | "none";
  reviewers?: { name: string; state: "approved"|"changes_requested"|"commented"|"pending"|"declined"; required?: boolean }[];
  comments: number;             // comments and review-thread replies; never system notes
  unresolved?: number;          // review threads still open
  ci?: "success" | "failure" | "pending" | "none";
  ci_url?: string;              // the pipeline or build, when the provider names one
  conflicts?: boolean;          // cannot merge cleanly into its target
  blocked: boolean;             // open, and GitLab refuses to merge it until somebody acts; other hosts say conflicts only
  updated_at?: string;
  source_repo?: string;         // the repository source_branch is in, "group/name"; GitHub and GitLab
  head_commit?: string;         // the request's last commit, of a merged one that at its merge; GitHub and GitLab
  merged_at?: string;
  checked_at: string;           // when this was read
  runner?: string;              // the remote runner whose CLI read it (or failed to); absent for this server's
  error?: string;               // the provider could not be asked; only url, provider, number, checked_at are set
  error_code?: "gh_missing" | "gh_unauthenticated" | "glab_missing" | "glab_unauthenticated"
    | "az_missing" | "az_unauthenticated" | "sign_in_no_answer" | "unsupported" | "failed";
}

interface BranchCleanupResult {
  worktree_removed: boolean;
  worktree_path?: string;
  branch_deleted: boolean;
  branch?: string;
  deleted_head?: string;        // the deleted branch's tip, to restore it with git branch <name> <sha>
}

interface BranchCleanupMergedResult {
  cleaned: number;
  skipped: number;
  items: BranchCleanupOutcome[]; // one per distinct item, in the order given
}

interface BranchCleanupOutcome {
  repo: string;
  branch?: string;
  worktree?: string;            // the item's detached worktree path
  cleaned: boolean;
  worktree_removed: boolean;
  worktree_path?: string;
  branch_deleted: boolean;
  deleted_head?: string;
  reason?: string;              // why it was left alone, or what failed after part of it was removed
}

interface CleanupResult {
  removed: boolean;             // true when the checkout or its stale registration was removed
}

interface SearchMessageHit {
  task_id: string; run_id: string; message_id: string; seq: number;
  role: "user"|"assistant"|"tool"|"system";
  kind: Message["kind"];
  snippet: string;              // plain text with an ellipsis at truncation
  created_at: string;
}

interface SearchLibraryHit {
  id: string;
  title: string;                // artifact title, skill name, or start of the memory
  snippet: string;              // plain text around the match, never HTML
  type?: string;                // artifact type
  category?: string;            // memory category
  updated_at: string;
}

interface SearchResult {
  tasks: TaskSummary[];         // compact task rows (no context, prompt excerpt, no run)
  messages: SearchMessageHit[];
  artifacts: SearchLibraryHit[]; // visible text of the HTML, plus title and description
  skills: SearchLibraryHit[];    // name, description, when to use, tags, instructions; archived left out
  memories: SearchLibraryHit[];  // content, when to use, tags; archived left out
}

interface AgentDescriptor {
  kind: string;
  label: string;
  installed: boolean;
  transcripts: "native" | "terminal";   // exact string, not a boolean
  // Built-ins report ["structured_tools","thinking","usage","resume","approvals",
  // "model","effort"]. The last two mean agent_model/agent_effort are honored.
  // A custom kind claims what its adapter has; over ACP that includes "model".
  capabilities: string[];
  custom?: boolean;             // declared through [[agents.custom]]
}

// GET /api/agents platforms: every built-in platform, configured or not, for
// the subscriptions in Settings. Custom kinds are not listed.
interface AgentPlatform {
  kind: "claude" | "codex" | "opencode" | "agy";
  label: string;
  installed: boolean;           // on the server's PATH, assumed true for containers
  container?: boolean;          // true when the CLI comes from the default image
  configured: boolean;          // in the effective agents.allowed list
  version?: string;             // the installed CLI's version, once read (see Agent CLI compatibility)
  compat?: "ok"|"old"|"new"|"unknown"; // version against tested
  tested?: {min: string; verified: string}; // the versions this server was tested with: min..verified.x
}

// GET /api/permission-modes: every mode in order, with what Delta Agent passes
// each built-in agent CLI for it. Custom agents always run in "cli".
interface PermissionModeInfo {
  id: PermissionMode;
  label: string;                // "Agent's own settings", "Read only", "Ask first", "Auto-edit", "Sandboxed", "Full auto"
  summary: string;              // one sentence on what the agent may do
  never_asks: boolean;          // never stops for an approval dialog (read_only, sandbox, full)
  agents: Record<"claude"|"codex"|"opencode"|"agy", {
    args?: string[];            // appended to the agent's command line
    env?: Record<string, string>; // set in its workspace (opencode: OPENCODE_CONFIG_CONTENT)
    // Only while agents run in containers ([container] enabled), and only
    // where the CLI runs its commands in its own bubblewrap sandbox (claude
    // in sandbox; codex in every mode but full): the engine options added to
    // the agent's container so that sandbox runs inside it, e.g.
    // ["--security-opt", "seccomp=<data dir>/container/sandbox-seccomp.json",
    //  "--security-opt", "systempaths=unconfined"] (podman: "unmask=ALL").
    // The start fails when the sandbox cannot run there.
    container?: string[];
    note?: string;              // where this CLI's enforcement differs from the summary
    note_msg?: ServerMessage;   // the note without the container sentence
    container_note_msg?: ServerMessage; // the container sentence note ends with, when container is set
  }>;
}
interface PermissionModes {
  modes: PermissionModeInfo[];
  cli_defaults?: Record<string, string>; // what "cli" means now per CLI, read from its own config (Claude settings.json, Codex config.toml, OpenCode config, Antigravity CLI settings.json)
  container?: "docker" | "podman";       // agents run in containers of this engine; absent on the host
}

// GET /api/agents/{kind}/models. The UI offers these in a select; the API
// still takes any valid id for claude/codex/agy, because local lists go stale.
// claude and codex also list OpenCode Go's chat models (opencode-go/*, read
// from opencode.ai/inference/go/v1/models without a key, cached five
// minutes) while Delta Agent holds the OpenCode Go key and agents.other_models
// lists the kind; each has plan "OpenCode Go". claude's efforts are
// cut to --effort's levels. A failed read is `error`.
// opencode lists only OpenCode Go (opencode-go/*) models, Mistral's
// (mistral/*) and Google's (google/*) while Delta Agent holds OpenCode's key for
// that provider, OpenAI's (openai/*) where OpenCode is signed in to it
// (ChatGPT), and Claude Agent's (claude-agent/*, efforts low to max) where it
// has a Claude Agent connection. OpenCode's background service lists them;
// in a container, and while Delta Agent holds a provider key, a private
// `opencode serve` does, with the provider's variable (MISTRAL_API_KEY,
// GOOGLE_GENERATIVE_AI_API_KEY) set to a placeholder.
// agy lists models from `agy models` TSV (`id<TAB>label`), grouping effort
// variants whose id and label end with the same agy effort level
// (none|low|medium|high|xhigh|max) by base model id with each model's efforts
// in reasoning order and the effort suffix stripped from the label (non-effort
// suffixes like Orchestrator (Carbon) stay intact). The top-level efforts are
// none|low|medium|high|xhigh|max. default_model comes from
// ~/.gemini/antigravity-cli/settings.json's "model", resolved case-insensitively
// from a variant or base model id/label to the base model id (raw value
// otherwise). A failed listing is reported as `error` (not cached) with the
// raw default and efforts kept.
interface AgentModelOption {
  id: string;                   // claude alias, codex slug, agy id, opencode-go/<model>, mistral/<model>, google/<model>, openai/<model> or claude-agent/<model>
  label?: string;
  plan?: string;                // the other subscription that pays for it ("OpenCode Go"); absent for the agent's own models
  efforts?: string[];           // levels this model supports, when known
  default_effort?: string;
  family?: string;              // its family's key ("claude-opus") and version ("5.6"); absent for a
  version?: string;             // model of unknown family, which can only be chosen by its id
  key?: string;                 // how a block names it, the same on every platform; absent for an alias
  blocked?: PreferenceBlock;    // the caller blocked it, or another subscription that pays for it
}
interface AgentModelFamily {
  choice: string;               // the value for agent_model: "claude-opus,newest"
  label: string;                // "Opus"
  model: string;                // id of the listed model it means now
  version: string;              // that model's version
  blocked?: PreferenceBlock;    // the caller blocked the family, or that version of it
  plan?: string;                // as on AgentModelOption
}
// ?account=<claude account id> (claude only; empty = default account) reads
// the defaults from that account's settings.json, the CLAUDE_CONFIG_DIR the
// task will run with. An unknown account is 400. Other kinds ignore it.
// ?project=<project id> (opencode) reads the default model for the
// project's working directory. With no project, it uses the agents' home.
// An unknown project is 404. Model suggestions come from the agents' home
// in either case. For claude it adds the availableModels of the project's
// .claude/settings.json and settings.local.json, and an unknown project is
// ignored. For every kind it also says which of the caller's blocks count.
// ?runner=<runner id> asks the machine the task would run on, whose agents may
// offer other models; empty is this server. A runner that cannot be asked
// answers this server's menu, and `error` says so.
interface AgentModels {
  kind: string;
  models: AgentModelOption[];
  families: AgentModelFamily[]; // the families among models, in their order
  efforts: string[];            // offer these when no listed model is chosen
  default_model?: string;       // what the CLI uses when agent_model is empty; absent for
                                // opencode in a project that runs in the sandbox
  // One level the CLI uses for every model when agent_effort is empty (codex
  // model_reasoning_effort). It wins over a model's default_effort. Never set
  // for claude: Claude Code ignores the top-level effortLevel.
  default_effort?: string;
  // Claude modelSettings levels by full model id; any other model runs at its
  // built-in default when agent_effort is empty.
  model_efforts?: Record<string, string>;
  // The caller blocked the subscription the menu runs on. All `blocked` marks
  // are the signed-in person's own, for work in ?project; a run token gets none.
  blocked?: PreferenceBlock;
  error?: string;               // soft discovery failure; lists may be empty
}

// The dialog a blocked agent shows, parsed from its screen: a permission
// request, a folder-trust prompt, a plan approval or a question the agent asks
// (single or multiple choice, possibly with a free-text option).
interface AgentDialog {
  id: string;                   // fingerprint: title, question, context, steps,
                                // option labels; not cursor or checkbox state
  request_id?: string;          // names this one time that it is open: the same dialog asked again
                                // has another. An answer still quotes id
  title?: string;               // e.g. "Bash command", "Permission required"
  question?: string;            // e.g. "Do you want to proceed?"
  context?: string;             // the command, folder or reason asked about
  steps?: {label: string; done?: boolean}[];  // tabs of a multi-question form
  options: AgentDialogOption[];
  multi?: boolean;              // multiple choice: toggle, then submit
  cancelable?: boolean;         // the dialog advertises Esc
  cursor: number;               // highlighted option index, -1 when unknown
  layout: "list" | "buttons" | "confirm";
  // What a permission dialog asks to do, set only when the agent draws its
  // command, edit, web fetch or MCP tool approval in exactly the shape
  // Delta Agent knows (see "Auto-answer rules"). Part of the fingerprint
  // (all but what the agent's log names: a command, a server and tool).
  request?: DialogRequest;
}

interface DialogRequest {
  kind: "command" | "edit" | "fetch" | "tool";
  command?: string;             // the shell command; for one drawn on several
                                // lines, the one the agent's log names for
                                // them, absent until it has
  lines?: string[];             // a command drawn on several lines, as shown
  paths?: string[];             // files edited: relative to the agent's working
                                // directory, or absolute
  url?: string;                 // the URL a web fetch reads
  server?: string;              // the MCP server whose tool asks to run; for
                                // OpenCode, the one its log names for `name`,
                                // absent until it has
  tool?: string;                // the MCP tool, when the dialog (Codex) or
                                // the agent's log (OpenCode) names it
  name?: string;                // OpenCode's "<server>_<tool>" as shown:
                                // either may hold "_", so only its log
                                // splits it
  allow: number;                // option index that allows it once
  masked?: boolean;             // masking a secret changed anything it names
                                // as served: a rule written from this text
                                // would not match what the agent asked
}

interface AgentDialogOption {
  index: number;                // navigation order, 0-based
  number?: number;              // the number the agent prints, when numbered
  label: string;
  detail?: string;              // description or wrapped remainder
  hotkey?: string;              // advertised shortcut, e.g. "y"
  checked?: boolean;            // multiple choice only
  input?: boolean;              // takes free text ("Type something")
  note?: boolean;               // can be chosen with free text or without
                                // (Codex's "None of the above")
  submit?: boolean;             // submits a multiple-choice selection
}

// POST /api/tasks/{id}/answer: exactly one of option, selected or cancel.
interface DialogAnswer {
  dialog_id: string;            // AgentDialog.id the user answered
  option?: number;              // choose one option by index
  selected?: number[];          // multiple choice: the checked set (and/or a non-checkbox input option; [] = none)
  text?: string;                // for an input option, or as the note of a note
                                // option (≤ 4000 chars, one line)
  cancel?: boolean;             // Esc; only when the dialog is cancelable
}

// GET /api/settings, PATCH /api/settings, POST /api/settings/reset.
// The flat fields are effective values: config.toml with the live overrides
// applied (see "Live settings").
interface Settings {
  herdr_session: string;        // restart only; [herdr] session, also under the direct backend
  runtime_backend: "herdr" | "direct"; // live; [runtime] backend, no active task at the switch
  host_socket?: string;         // restart only; the built-in terminal host's socket, direct backend only
  default_agent: string;        // [agents] default when configured, else the first configured kind
  allowed_agents: string[];      // configured platforms (agents.allowed, live) plus custom kinds
  platform_core: boolean;       // [agents] platform_core: default for new tasks
  autocompact_tokens: number;   // [agents] autocompact_tokens: default window for tasks that name none
  concurrency_warning: number;
  max_concurrent: number;       // [queue] global hard limit (live)
  max_per_repo: number;         // [queue] per-repository hard limit (live)
  worktrees_enabled: boolean;   // [git] worktrees (live)
  worktree_root?: string;       // resolved root (default <data dir>/worktrees)
  notifications: boolean;       // [ui] notifications (herdr desktop) (live)
  webhook_url: string;          // deprecated: config.toml [notifications] webhook_url redacted like endpoint ("https://hooks.slack.com/…"); empty = unset. Never an override URL
  webhook_events: string[];     // config.toml legacy destination events as written
  webhook_format: "slack" | "generic"; // config.toml legacy destination format as written
  webhook_enabled: boolean;     // config.toml webhook_url is non-empty
  webhook_destinations: WebhookDestination[]; // every effective destination, legacy first; endpoints redacted
  schedule_count: number;
  data_dir: string;             // restart only
  db_path: string;
  addr: string;                 // restart only
  public_url: string;           // restart only; [server] public_url, "" = this machine only
  tls: "" | "acme" | "files";   // restart only; [server] tls
  https_addr?: string;          // Delta Agent's own HTTPS listener, while tls is set
  uptime_seconds: number;
  editable: EditableSettings;   // the live-editable scalars, with source and file value
  webhook_settings: WebhookSettingView[]; // destinations as the settings page edits them
  restart_required: string[];   // config.toml keys read only at start-up
  history: TimelineEvent[];     // last 20 settings.changed and pause events, newest first; for admins also agent_action.*
  modules: ModuleInfo[];        // the module catalogue, display order
  updates: UpdateStatus;        // release-check status and cached latest release
}

interface SettingValue<T extends number | boolean | string | string[] | QuietHours> {
  value: T;                     // effective value
  file_value: T;                // config.toml after defaults: what a reset returns to
  source: "file" | "override";
  updated_at?: string;          // when the override was written (override only)
}

// Keyed by the config.toml path each value overrides.
interface EditableSettings {
  "queue.max_concurrent": SettingValue<number>;   // >= 1
  "queue.max_per_repo": SettingValue<number>;     // >= 1
  "git.worktrees": SettingValue<boolean>;
  "network.offline": SettingValue<boolean>;
  "pricing.refresh": SettingValue<boolean>;
  "updates.check": SettingValue<boolean>;
  "ui.notifications": SettingValue<boolean>;
  "storage.retention_days": SettingValue<number>; // >= 0; 0 = keep forever
  "storage.trim_tool_output_days": SettingValue<number>; // >= 0; 0 = keep all tool output
  "runtime.backend": SettingValue<"herdr" | "direct">; // no active or starting task
  "agents.allowed": SettingValue<string[]>;        // the agent platforms tasks may use; [] = none
  "agents.other_models": SettingValue<string[]>;   // of "claude" and "codex": which also offer OpenCode Go's models; [] = none
  "modules.enabled": SettingValue<ModuleKey[]>;    // modules on wherever a project does not choose; [] = none
  "notifications.quiet_hours": SettingValue<QuietHours>;
  "notifications.desktop": SettingValue<DesktopRouting>;
  "notifications.public_url": SettingValue<string>; // origin for links in messages; "" = http://<server.addr>
  "auth.require": SettingValue<"any" | "strong">;  // strong: a password alone does not sign in
  "auth.oidc": SettingValue<OIDCConfig>;           // single sign-on's provider; never its client secret
}

// [notifications.quiet_hours]: notifications to webhook destinations and push
// devices are held while quiet and sent as one digest per channel after. The
// desktop alerts are dropped while quiet unless DesktopRouting says otherwise.
interface QuietHours {
  enabled: boolean;
  start: string;                // "HH:MM"; with end, a daily window that may cross midnight
  end: string;                  // "" with start "" = no window (whole days only)
  all_day: ("mon" | "tue" | "wed" | "thu" | "fri" | "sat" | "sun")[]; // whole quiet days; never all seven
  timezone: string;             // IANA zone; "" = the server's
}

// [notifications.desktop]: routes the herdr popup ([ui] notifications) and a
// Delta Agent tab's browser notification. Never held: a silenced alert is dropped.
interface DesktopRouting {
  projects: string[];           // project ids; [] = every project. An instance-wide spend alert always passes
  ignore_quiet_hours: boolean;  // false (default): quiet hours silence the desktop
}

interface WebhookSettingView extends WebhookDestination {
  source: "file" | "override";  // override: changed, added or removed in the database
  in_file: boolean;             // config.toml defines this name: a reset restores it
  removed: boolean;             // a config.toml destination an override hides; receives nothing
  file?: WebhookDestination;    // the config.toml version of an overridden destination
  updated_at?: string;
}

// PATCH /api/settings: one or more keys; each is validated, then all apply
// together or none do. null is refused (use POST /api/settings/reset).
interface SettingsPatch {
  "queue.max_concurrent"?: number;
  "queue.max_per_repo"?: number;
  "git.worktrees"?: boolean;
  "network.offline"?: boolean;
  "pricing.refresh"?: boolean;
  "updates.check"?: boolean;
  "ui.notifications"?: boolean;
  "storage.retention_days"?: number;
  "storage.trim_tool_output_days"?: number;
  "runtime.backend"?: "herdr" | "direct";
  "agents.allowed"?: string[];  // the whole list; built-in kinds or ones config.toml lists
  "agents.other_models"?: string[]; // the whole list; "claude" and "codex" only
  "modules.enabled"?: ModuleKey[]; // the whole list; stored in catalogue order
  "notifications.webhooks"?: WebhookPatch[];
  "notifications.quiet_hours"?: QuietHours; // the whole object
  "notifications.desktop"?: DesktopRouting; // the whole object; projects must exist
  "notifications.public_url"?: string;      // http(s) origin; a path is dropped; "" = default
  "auth.require"?: "any" | "strong";        // strong from an account with no passkey or identity: 400
  "auth.oidc"?: OIDCConfig;                 // the whole object; issuer "" turns it off
}

// Upserts or removes one destination by name. Omitted fields keep the
// destination's current value, so editing events never needs the URL again.
interface WebhookPatch {
  name: string;                 // [a-z0-9][a-z0-9_-]{0,39}; "default" is the legacy webhook_url
  url?: string;                 // write-only; required for a new destination: http(s) with a host,
                                // ntfy: …/<topic>, email: smtp(s)://user:pass@host:port?to=a@b,c@d&from=e@f
  format?: WebhookFormat;       // empty = slack; the URL is checked against it
  events?: string[];            // needs_input|review|done|failed|schedule_blocked|pause|spend_alert|bake_off_ready|agent_schedule|agent_waiting; [] = all ten
  projects?: string[];          // existing project ids; [] = every project
  digest?: string;              // "" = send at once; 5m..24h in whole minutes ("15m", "1h30m")
  ignore_quiet_hours?: boolean; // send during quiet hours too
  remove?: boolean;             // hide a config.toml destination, or delete an added one
}

type WebhookFormat = "slack" | "generic" | "discord" | "teams" | "ntfy" | "email";

// POST /api/settings/reset
interface SettingsReset {
  keys: string[];               // EditableSettings keys, "notifications.webhooks" (every
                                // destination) or "notifications.webhooks.<name>"
}

// POST /api/webhooks/test
interface WebhookTestResult {
  ok: boolean;
  status: number;               // HTTP status from the destination (0 on transport error)
  error?: string;               // never contains the destination URL
  destination: string;          // the destination that was tested
}

// GET /api/webhooks/destinations, Settings.webhook_destinations
interface WebhookDestination {
  name: string;                 // "default" for [notifications] webhook_url, else [[notifications.webhooks]] name
  endpoint: string;             // scheme://host plus "/…" when the URL has a path or query; never the secret path,
                                // topic or credentials
  format: WebhookFormat;
  events: string[];             // needs_input|review|done|failed|schedule_blocked|pause|spend_alert|bake_off_ready|agent_schedule|agent_waiting
  projects: string[];           // [] = every project
  digest: string;               // "" = at once
  ignore_quiet_hours: boolean;
  legacy: boolean;              // true for the destination defined by webhook_url
}

// GET /api/updates, POST /api/updates/check, Settings.updates, Dashboard.updates.
// The release check reads one static manifest (latest.json, fields below) and
// sends no identifier. Available stays true from a cached manifest even while
// the check is off or offline mode blocks a new request.
interface UpdateStatus {
  current_version: string;      // the running build's semantic version
  check_enabled: boolean;       // [updates] check (live: updates.check)
  offline: boolean;             // [network] offline: blocks automatic and manual checks
  manifest_configured: boolean; // false on a build with no manifest URL: no check can run
  available: boolean;           // a cached latest release is newer than current_version
  latest_version?: string;      // from the last successful manifest fetch
  released_at?: string;         // RFC 3339 from the manifest
  release_url?: string;
  install_url?: string;
  checked_at?: string;          // last fetch attempt (success or failure), RFC 3339
  last_error?: string;          // the last attempt's fetch or parse failure; cleared on success
}

// GET /api/updates/whats-new, POST /api/updates/whats-new/seen.
interface WhatsNew {
  version: string;              // the running build's version
  notes: string;                // this version's CHANGELOG.md section, embedded ("" when none)
  unseen: boolean;              // notes exist and this version is newer than the last seen one
}

// GET /api/push
interface PushInfo {
  offline?: boolean; // do not subscribe or send tests
  public_key: string;           // VAPID public key (base64url, 65-byte P-256 point): the
                                // applicationServerKey for pushManager.subscribe(); created on first call
  devices: PushDevice[];
}

interface PushDevice {
  id: string;                   // psh_…; also its destination name in the delivery log
  label: string;                // up to 80 characters
  owner: PersonRef | null;      // the account that registered it; null = shared: registered
                                // before accounts or with the operator token, it keeps getting every alert
  mine?: boolean;               // true on the asking person's own devices
  endpoint: string;             // the push service's scheme://host only; never the subscription path
  origin?: string;              // the page origin it subscribed from
  events: string[];             // default needs_input, review, failed
  projects: string[];           // [] = every project
  digest: string;               // "" = at once
  ignore_quiet_hours: boolean;
  created_at: string;
  updated_at: string;
  last_success_at?: string;
  last_error?: string;
  last_error_at?: string;
}

// POST /api/push/devices: PushSubscription.toJSON() plus optional routing.
interface PushSubscribeInput {
  endpoint: string;             // https URL of the push service
  keys: {p256dh: string; auth: string}; // base64url: P-256 point, 16-byte secret
  label?: string;               // default "Browser"
  events?: string[];
  projects?: string[];
  digest?: string;
  ignore_quiet_hours?: boolean;
  replaces?: string;            // a renewed subscription: the old device's id or endpoint. The new
                                // device takes its label and routing; the old one (and what it held) is removed
}

// What the service worker receives after decrypting a push.
interface PushMessage {
  title: string;                // "Needs input · <task title>"
  body: string;                 // the agent's question, the error, or one line
  path: string;                 // where to open, on Delta Agent's own origin: /tasks/<id>#approval for needs_input
  tag: string;                  // delta-agent-<event>[-<task id>]: a newer push replaces an older one
  event: string;                // a webhook event, "digest" or "test"
  task_id?: string;
  urgent?: boolean;             // needs_input and failed (sent with Urgency: high)
  dialog?: {                    // needs_input on a simple approval only: one single-choice question of
                                // 2-4 options, none taking text, checkboxes or steps, highlight visible
    id: string;                 // Dialog.id, the fingerprint POST /api/tasks/{id}/answer checks
    actions: {option: number; label: string}[]; // its first and last option ("Yes"/"No",
                                // "Allow once"/"Reject"); labels masked, at most 60 bytes
  };
}
// A browser that shows notification buttons (Notification.maxActions >= actions.length: Chrome on
// Android and desktop) gets one per action. A tap makes the service worker send
// POST /api/tasks/{task_id}/answer {dialog_id: dialog.id, option} with the sign-in cookie; 409
// dialog_changed (or any other refusal) replaces the push with a notice that opens the task.

// GET /api/notifications/held
interface HeldNotifications {
  quiet: {active: boolean; until?: string}; // until: when the current quiet time ends
  held: {
    channel: string;            // destination name or push device id
    kind: "webhook" | "push";
    label: string;              // destination name or device label
    count: number;
    since: string;              // the oldest held
    release_at: string;         // when the digest goes out (end of quiet hours and/or digest interval)
    reason: "quiet_hours" | "digest";
    owner?: PersonRef;          // a personal push device's account
  }[];
}
// Signed in, the list holds the destinations, the shared devices and the
// person's own devices (an admin sees every one), and `quiet` reads the quiet
// hours the person follows. Releasing a channel the caller cannot see is 404.

// GET /api/notifications/desktop?project_id=&task_id=&event=: may a Delta Agent
// tab raise its browser notification about a task of this project now?
// Without a signed-in account, the same rule as herdr's popup: [ui]
// notifications, then [notifications.desktop] projects, then quiet hours
// unless the desktop ignores them. project_id "" = unfiled. Signed in, the
// person's own preferences answer: [ui] notifications, then their
// `desktop` switch and `events` (event, when given), then whether the task
// (task_id, when given) concerns them, then the quiet hours they follow.
interface DesktopAlert {
  alert: boolean;
  reason?: "off" | "project" | "quiet_hours" | "muted" | "not_yours"; // why not
  quiet_until?: string;         // reason quiet_hours: when the quiet time ends
}

type WebhookDeliveryState = "pending" | "delivered" | "failed";

// GET /api/webhooks/deliveries, POST /api/webhooks/deliveries/{id}/redeliver
interface WebhookDelivery {
  id: string;                   // whd_…
  project_id?: string;
  destination: string;          // destination name, never its URL
  event: "needs_input" | "review" | "done" | "failed" | "schedule_blocked" | "pause" | "spend_alert" | "bake_off_ready" | "agent_schedule" | "agent_waiting" | "digest";
  task_id: string;              // "" for a pause, a budget spend alert, a bake-off, a scheduled Agent run or a digest of several tasks
  run_id?: string;
  task_title?: string;          // title when the delivery was created
  format: WebhookFormat | "webpush"; // webpush: a push device (destination = its id)
  payload: unknown;             // the exact JSON body that is (re)sent
  state: WebhookDeliveryState;
  attempts: number;             // POSTs made so far
  max_attempts: number;         // first attempt + retries (4)
  last_status?: number;         // HTTP status of the last attempt (an email: the SMTP reply code, 250 when
                                // sent); absent on transport errors
  last_error?: string;          // sanitized; never contains the URL
  next_attempt_at?: string;     // set while pending
  redelivery_of?: string;       // the delivery this one re-sends
  created_at: string;
  updated_at: string;
  delivered_at?: string;
}

// GET /api/health
interface Health {
  ok: boolean;
  version: string;  // semver without a v: "1.4.2", or "1.4.3-dev.3+g1a2b3c4" between releases (CHANGELOG.md)
  herdr: {ok: boolean; version?: string; protocol?: number; session: string;
          backend: "herdr" | "direct"; error?: string; hint?: string;
          hint_msg?: ServerMessage; problem?: "missing" | "protocol";
          install_url?: string; switch_to?: "direct"; host?: HostBuild}; // as in Dashboard
  db: {ok: boolean; path: string; external_writes: ExternalDBWrites | null};
  uptime_seconds: number;
  sse_subscribers: number;
  dropped_events: number;
  pid?: number;  // the server's process id, only to a caller on the same host
}
```

`pid` is present only when the request comes from this machine: a loopback
peer, or one whose address is the local address it connected to (a reverse
proxy on this host counts). `scripts/server.sh` uses it to name the server,
which is non-dumpable, so `ss -p` and `lsof` cannot see who owns its port.

`content` for `tool_use` is a JSON string of the tool input object; for `tool_result` a JSON string of the result payload or plain text. The UI must tolerate any JSON.

`counts.done_today` counts tasks marked `done` since local midnight (via
`finished_at`). `counts.done` remains all-time for compatibility. Older servers
may omit `done_today`; the UI falls back to `counts.done`.

`dashboard.needs_input` contains **both** `needs_input` (agent blocked, act by answering its `dialog`) and `review` (turn finished, act by replying or marking done). Use `status` to choose the action bar. Answering a `review` task returns 409 by design.

`dashboard.active` holds `starting`, `running` and `waiting` runs. A `waiting`
run carries `background`: the shells, monitors and async subagents its agent
left running after the turn settled. Nothing waits on the human there, so it is
not in `needs_input`. Background jobs are read from the native transcript:

- **Claude Code**: a `Bash` call whose result has `backgroundTaskId` (started
  with `run_in_background`, or moved to the background), a `Monitor` call
  (`taskId`; it ends at its `timeout_ms` unless persistent), and an `Agent`
  call launched async (`agentId`). A `<task-notification>` with a `<status>`,
  or `TaskStop`/`KillShell` on the id, ends the job. Subagent (sidechain)
  records are ignored.
- **Codex**: a unified-exec process whose `exec_command` (direct, or nested in
  a code-mode `exec` script) returned a session id instead of an exit code. An
  `item_completed` `CommandExecution` event for that `process_id`, or a
  `write_stdin` poll that reports the exit, ends it. In a code-mode script the
  command is matched to its call when the script's calls and results line up,
  or when the script has a single `exec_command`; otherwise `command` is empty.
- **OpenCode**: a `shell` tool part with `metadata.shellID` that is still
  running (started with `background`); the synthetic `source: "shell"` notice
  for that `shellID` ends it.
- **Antigravity CLI (`agy`)**: a backgrounded `run_command` (`shell`),
  `schedule` timer or cron (`monitor`), or `run_workflow` (`agent`) whose
  `GENERIC` result starts with `Tool is running as a background task with task
  id:` (`status: "RUNNING"`), and an `invoke_subagent` result (`agent`,
  `conversationId`). A terminal `SYSTEM_MESSAGE` notice (finished, canceled,
  failed, errored, or terminated — never `Background command is still running`
  timeout alerts), a timer firing / matching its `TimerCondition` / reaching its
  duration, a cron reaching `maxIterations`, a subagent reply, or `manage_task`
  (`kill`) / `manage_subagents` (`kill` or `kill_all`) ends it.

`warning` is advisory, not a task error: herdr currently reports the agent as
`unknown`, so the terminal may be the only reliable view, or a queued task is
waiting for its dependency. Multiple advisories are joined with `; `.
`current_tool` is the tool name from the most recent `tool_use` message in the
active run. `cost_usd` is the task's cost over all its runs (0 without usage
or a list price; a live Claude agent's is a list-price estimate until it
exits, see `run.usage` and `TaskUsage`).
`duration_seconds` runs from `started_at` to `ended_at`, else
`last_activity_at`, else now, clamped to at least 0.

With `network.offline`, manual outbound actions return `409 network_offline`
(including limit resets, notification tests and redelivery, tracker sync,
GitHub skill downloads, remote Git operations, request status and creation,
provider checks and manual release checks). Local reads and editing saved
destinations still work.
`GET /api/limits` returns an empty offline snapshot even for a forced refresh.

`GET /api/limits` reports plan allowances, not per-run token spend, for the
configured agent platforms only (`agents.allowed`): Claude with every account
while `claude` is configured, Codex while `codex` is, OpenCode Go while
`opencode` is, and Antigravity CLI while `agy` is. A reset for an unconfigured
platform is refused with `409 reset_unavailable`. A change to the list applies
at the next snapshot. The default Claude account and each
account added through `GET/POST /api/claude/accounts` get separate provider
rows. Claude's figures are what Claude Code reported in a run on the account,
on this machine and, for an account Delta Agent holds a sign-in for, on any
machine; the server sends Anthropic no usage request. A row is `ok` with that
reading's windows (`session` and `weekly`, and a `weekly-<model>` one only when
Claude Code's own `/usage` named it) and its `updated_at`, which can be days
old. A window that reset since reads 0 percent without `resets_at`. Without a
reading of the sign-in the account uses now the row is `unavailable` with a
`reason`; so is an account on an API key, which has no plan usage. `plan` is
the subscription the config directory's `.claude.json` names, if any.
Codex uses the local app server's
`account/rateLimits/read` and falls back to a rollout's last `token_count`
event. On fallback, `updated_at` is that event's time. OpenCode Go reads
the local background service's `/api/experimental/usage/limits`.
Antigravity CLI runs `agy usage --json` with its own home and reads only
`command.data.groups[].buckets[]`: `percent` is `100 * (1 - remaining_fraction)`
(clamped by the UI), a bucket is `limited` when its remaining fraction is 0 or
percent reaches 100, and `reset_time` (RFC3339) becomes UTC `resets_at` when
present. Window labels are `Group · Weekly` and `Group · 5-hour` (keys are the
bucket ids `gemini-weekly`, `gemini-5h`, `3p-weekly`, `3p-5h`). An `ok` row's
`default_model` is the `model` from `~/.gemini/antigravity-cli/settings.json`
(absent when unset), so a task with an empty `agent_model` is assessed against
its configured model group. A signed-out CLI reports unavailable with the
sign-in reason.

The server caches each provider separately. Codex, OpenCode and Antigravity
CLI are re-read after a minute, or after 20 seconds when unavailable;
`?refresh=1` bypasses those windows. Claude's rows come from the server's own
records and are never cached.
`generated_at` is the oldest check behind the rows. A missing sign-in
or a stopped service is reported per provider as
`status: "unavailable"` with a `reason`; the endpoint itself still returns 200.

Codex rows include `resets: {available, credits}` when reset
availability is reported; a Claude reset is used in Claude. A credit has `id`, `label`, `remaining` and
`redeemable`, with optional `description` and `expires_at`. These are one-time
resets. Each window's `resets_at` is its scheduled refill time.

`POST /api/limits/reset` redeems one Codex reset (`kind: "codex"`); for
`claude` it answers 409 `reset_unavailable` with where to use the reset in
Claude. Use the credit's current `id` and `remaining`, and a UUID `request_id`
to identify the attempt. Reuse the UUID if
retrying that attempt. After a successful redemption the response is a fresh
`ProviderLimits` row. If the subsequent read fails, it reports
`status: "unavailable"` with a reason that confirms the reset was used. The
endpoint returns 409 `reset_unavailable` for a stale or ineligible reset and
502 `reset_check_failed` or `reset_result_unknown` when the provider check
fails or the redemption outcome is uncertain.

## Endpoints

| Method | Path | Body | Returns |
|---|---|---|---|
| GET | `/api/health` | – | `Health` |
| GET | `/api/metrics` | – | Prometheus text (public) |
| POST | `/api/auth/session` | `{token}` | `{ok:true, operator_token?}` + `Set-Cookie` (public; `token` is the operator token or a sign-in link's `pll_` code; 401 `unauthorized` or `link_used`, 429 `too_many_attempts`) |
| GET | `/api/auth/status` | – | `{required, authenticated, accounts, token_sign_in, role?, via?, user?}` (public; see [User accounts and roles](#user-accounts-and-roles)) |
| POST | `/api/auth/login` | `{username, password}` | `{user}` + `Set-Cookie` (public; 409 `no_accounts`, 401, 429 `too_many_attempts`) |
| POST | `/api/auth/logout` | `{}` | `{ok:true}`, both sign-ins ended and their cookies cleared (public) |
| POST | `/api/admin/operator-token` | `{}` | `{token}`: a new operator token, shown this once (admin, human only; 409 while the secrets key is locked) |
| GET | `/api/users` | – | `{users: User[]}` (admin) |
| POST | `/api/users` | `{username, display_name?, role, password, all_projects?, projects?}` | `User` 201 (admin; the first account must be an admin and signs this browser in) |
| GET | `/api/users/directory` | – | `{users: [{id, username, display_name}]}` |
| PATCH | `/api/users/{id}` | `{display_name?, role?, disabled?, password?, all_projects?, projects?}` | `User` (admin; 409 `illegal_transition` when it would take away the last password that opens a passwords-only secrets key) |
| DELETE | `/api/users/{id}` | – | `{deleted: true, id}` (admin; 409 `illegal_transition` as for PATCH) |
| GET | `/api/me` | – | `User` (400 `no_account` without a signed-in account) |
| PATCH | `/api/me` | `{display_name?, timezone?}` | `User` |
| POST | `/api/me/password` | `{current_password, new_password}` | `{ok:true}` (ends the account's sessions; a fresh cookie for this browser) |
| GET | `/api/me/sessions` | – | `{sessions: UserSession[]}` |
| DELETE | `/api/me/sessions/{id}` | – | `{deleted: true, id}` |
| POST | `/api/me/sessions/sign-out-others` | `{}` | `{ended}` |
| GET | `/api/me/tokens` | – | `{tokens: UserToken[]}` |
| POST | `/api/me/tokens` | `{name, expires_in_days?}` | `UserToken` + `token` 201 (the plain value, once) |
| DELETE | `/api/me/tokens/{id}` | – | `{deleted: true, id}` |
| GET | `/api/me/secrets` | – | `{secrets: Secret[]}`: the caller's personal secrets, by name (see [Personal secrets](#personal-secrets)) |
| POST | `/api/me/secrets` | `{name, description?, value, scope?, projects?}` | `Secret` 201 with `personal: true` (403 `role_forbidden` for a viewer; 400 `invalid_input` for `always_ask` or `shared`; 409 `duplicate_name`) |
| PATCH | `/api/me/secrets/{id}` | any subset of the create body (`value` replaces the stored one) | `Secret` (404 unless it is the caller's) |
| DELETE | `/api/me/secrets/{id}` | – | `{deleted: true, id}` (404 unless it is the caller's) |
| POST | `/api/me/secrets-key/unlock` | `{password}` | `SecretsKeyStatus` (opens a locked key with an admin's password, or with accounts and no `token_sha256` locks the key with it or lets it open the key too; 400 `invalid_input` for a wrong password; 409 `illegal_transition` when the account's password does not open it; 429 `too_many_attempts`) |
| POST | `/api/me/secrets-key/passkey/options` | `{passkey?}` | `{flow, options}`: a challenge for a passkey of the signed-in admin that opens the key, or is to open it (409 `illegal_transition` when none can; 400 `passkeys_unavailable`) |
| POST | `/api/me/secrets-key/passkey` | `{flow, credential}` | `SecretsKeyStatus` (opens a locked key with the passkey's slot, or with the key open lets the passkey open it; 400 `invalid_input` for a refused credential; 409 `illegal_transition` when the passkey has no PRF output or no slot) |
| POST | `/api/admin/backup` | `{}` | `Backup` (has `path`, `bytes`) |
| GET | `/api/admin/backups` | – | `BackupList` |
| GET | `/api/admin/backups/{name}` | – | the copy as an attachment (Range supported; `.db.zst` as `application/zstd`, `.db.gz` as `application/gzip`) |
| DELETE | `/api/admin/backups/{name}` | – | `{deleted: true, name}` (admin, human gate; 400 `invalid_input` for a name that is not a backup file or the live database, 404 `not_found` when missing) |
| GET | `/api/admin/export` | – | export JSON attachment |
| GET | `/api/dashboard` | – | `Dashboard` (scoped by `X-Platform-Project`) |
| GET | `/api/health/checks?fresh=&deep=` | – | `HealthReport` (see [System health](#system-health)) |
| POST | `/api/health/fix` | `{action}` | `{ok: true, message, message_msg?}` (human gate; 400 `invalid` for an unknown or unavailable action) |
| GET | `/api/health/diagnostics` | – | the checks as `delta-agent doctor` prints them, `text/plain` attachment |
| GET | `/api/support/report` | – | `SupportReport` (see [Report a problem](#report-a-problem)) |
| GET | `/api/support/bundle?task=&messages=&lines=` | – | the bug report bundle, an `application/zip` attachment (400 `messages` without `task` or `lines` outside 1–20000; 404 unknown task) |
| GET | `/api/limits?refresh=` | – | `LimitsSnapshot` |
| POST | `/api/limits/reset` | `{kind, account?, reset_id, remaining, request_id}` | `ProviderLimits` |
| GET | `/api/projects?include_archived=` | – | `{projects: Project[]}` |
| POST | `/api/projects` | `{runs_in, name?, path, new_folder?, description?, cleanup_claude_scratchpads?, permission_mode?, unattended_permission_mode?, modules?, container_image_source?, container_image?, protected_branches?, close_merged_tasks?, runner_id?, runner_pool?, runner_labels?, runner_path?}` | `Project` 201 (admin, human gate; 400 without `runs_in`, 409 when the sandbox cannot start there; see [Sandbox or host](#sandbox-or-host)) |
| GET | `/api/projects/places?runner_id=&runner_pool=&runner_labels=` | – | `PlaceOptions` (admin, human gate; whether the sandbox can start at a place, before a project exists; see [Sandbox or host](#sandbox-or-host)) |
| POST | `/api/projects/clone` | `{runs_in, url, branch?, parent?, name?, connection_id?}` | `CloneJob` 202 (admin, human gate; starts cloning a repository into a new folder for a project; see [Cloning a repository](#cloning-a-repository); 400 bad URL, branch, parent, name, connection or `runs_in`, 404 unknown connection, 409 the folder exists, three clones run or the sandbox cannot start, 503 `secrets_locked`) |
| GET | `/api/projects/clone/options?url=` | – | `CloneOptions` `{root, credentials: [{connection_id, name, template?}], locked?}` (admin, human gate) |
| GET | `/api/projects/clone/jobs/{id}` | – | `CloneJob` (admin, human gate; 404 unknown or ended over 15 minutes ago) |
| DELETE | `/api/projects/clone/jobs/{id}` | – | `CloneJob` (admin, human gate; stops a running clone and removes its folder, waiting up to 10 s; an ended job is returned as it is) |
| POST | `/api/projects/sample` | `{runs_in, permission_mode?}` | `Project` 201 (human gate; writes the practice repository into the data directory and makes it a project; see First-run setup; 400 bad mode or `runs_in`, 409 when the sandbox cannot start, 503 without git or a data directory) |
| GET | `/api/projects/{id}` | – | `Project` |
| PATCH | `/api/projects/{id}` | `{name?, path?, description?, archived?, cleanup_claude_scratchpads?, permission_mode?, unattended_permission_mode?, modules?, container_image_source?, container_image?, protected_branches?, close_merged_tasks?, close_merged_existing?, runner_id?, runner_pool?, runner_labels?, runner_path?}` | `Project` |
| DELETE | `/api/projects/{id}` | – | `{deleted: true, id}` (409 while the project has tasks) |
| GET | `/api/projects/{id}/merged-tasks` | – | `MergedTasks` (see Tasks after their merge) |
| DELETE | `/api/projects/{id}/sample` | – | `{deleted: true, id, tasks}` (human gate; an archived sample project with its tasks, their worktrees and its folder; see First-run setup; 409 not a sample, not archived, `task_in_use` with an open task, `worktree_exists` for a worktree of another repository) |
| GET | `/api/projects/{id}/importable` | – | `{projects: {project, skills}[]}` |
| POST | `/api/projects/{id}/import` | `{skill_ids?: string[]}` | `{skills, skipped?}` 201 (`profile_ids` are reported in `skipped`: named agents were archived) |
| GET | `/api/fs?path=&runner_id=` | – | `{path, parent, home, git, truncated?, entries: [{name, path, hidden}]}` |
| GET | `/api/projects/{id}/tree?path=` | – | `{path, entries: [{name, path, kind: "dir"\|"file", size, hidden}], truncated?, hidden_secrets?}` |
| GET | `/api/projects/{id}/file?path=` | – | `{path, name, size, modified_at, media_type, text, content, truncated?}` (403 `secret_file` for a secret-looking file below operator) |
| GET | `/api/projects/{id}/git-status` | – | `{git, branch?, detached?, head?, upstream?, upstream_inferred?, upstream_known?, remote?, ahead?, behind?, fetched_at?, entries: [{path, status}], truncated?}` |
| GET | `/api/projects/{id}/checkout` | – | `ProjectCheckout` (see Project files) |
| POST | `/api/projects/{id}/checkout` | `{branch}` | `ProjectCheckout` (human gate; 409 `checkout_busy` while an active task works in the work tree) |
| POST | `/api/projects/{id}/pull` | – | `ProjectPull` (human gate; fast-forward only; 409 `checkout_busy`, `no_upstream`, `illegal_transition`, `worktree_dirty`; 502 `pull_failed`) |
| POST | `/api/projects/{id}/fetch` | – | git-status body (human gate; refs only, allowed while tasks run; 409 `no_upstream` without a remote; 502 `pull_failed`) |
| GET | `/api/projects/{id}/insights?weeks=` | – | `ProjectInsights` (weeks 1–26, default 8; weeks in the caller's timezone) |
| GET | `/api/projects/insights?weeks=` | – | `CrossProjectInsights` (weeks 1–26, default 8; not project-scoped; weeks in the caller's timezone) |
| GET | `/api/projects/{id}/cost-policy` | – | `ProjectCostStatus` |
| PUT | `/api/projects/{id}/cost-policy` | `ProjectCostUpdate` | 204 (human gate) |
| GET | `/api/projects/{id}/sandbox` | – | `SandboxView` (see Project sandbox) |
| PUT | `/api/projects/{id}/sandbox` | `{hosts?, cpus?, memory?, network?}` | `Project` (human gate; 400 without any field, and for `enabled`: a move switches it) |
| GET | `/api/projects/{id}/sandbox/move?to=` | – | `SandboxPreview` (admin, human gate; `to`: `sandbox` or `host`) |
| POST | `/api/projects/{id}/sandbox/move` | `SandboxMoveInput` | `Project` (admin, human gate; 409 when something changed since the preview) |
| GET | `/api/projects/{id}/sandbox/moves` | – | `{moves: SandboxMove[]}` (admin, human gate; newest first) |
| PUT | `/api/projects/{id}/sandbox/personal` | `{enabled}` | `Project` (admin, human gate; 400 without `enabled`) |
| GET | `/api/projects/{id}/container-image` | – | `ProjectContainerImage` (see Project container image) |
| GET | `/api/spend-policy` | – | `SpendStatus` (see Spend limits) |
| PUT | `/api/spend-policy` | `SpendPolicyUpdate` | 204 (human gate; 409 `spend_policy_changed`) |
| GET | `/api/agent-accounts` | – | `{accounts: AgentAccount[]}` (see Agent accounts) |
| PUT | `/api/agent-accounts` | `{kind, account?, default_agent_kind, default_model?, default_effort?}` | `AgentAccount` (admin, human gate; 400 unknown or disabled account, a platform the account cannot run on, or a model another account pays for; publishes `settings.updated`) |
| GET | `/api/agent-billing` | – | `{accounts: AgentBilling[]}` (see Billing per account) |
| PUT | `/api/agent-billing` | `{kind, account?, billing}` | `AgentBilling` (human gate; 400 unknown kind, account or mode) |
| GET | `/api/agent-logins` | – | `{accounts: AgentLogin[]}` (see Sign-ins Delta Agent holds) |
| PUT | `/api/agent-logins` | `{kind, account?, method, value}` | `AgentLogin` (human gate; 400 unknown kind, account or method, or a value that does not fit; 503 `secrets_locked`) |
| DELETE | `/api/agent-logins?kind=&account=` | – | `{deleted: true, kind, account}` (human gate; 404 when none is held) |
| GET | `/api/agent-notices` | – | `{notices: AgentNotice[]}` (see Project sandbox) |
| PUT | `/api/agent-notices/{id}` | `{accepted}` | `AgentNotice` (admin, human gate; 400 without `accepted`, 404 unknown notice) |
| GET | `/api/tasks?status=&question=&repo=&profile_id=&agent_kind=&q=&sort=&limit=&offset=` | – | `{tasks: TaskSummary[]}` (`sort=asc` sorts by last update oldest first, default newest first; a parent's `subtasks` list its whole family, also subtasks the filters leave off the list; `status=review` leaves out the tasks that only answer a question about the code, `question=true` lists those in any status) |
| GET | `/api/tasks/counts?question=&repo=&profile_id=&agent_kind=&q=` | – | `TaskCounts` (counts per status and total matching tasks; `status`, `sort`, `limit` and `offset` are ignored) |
| GET | `/api/tasks/titles?ids=id,id` | – | `{titles: Record<string, string>}` (up to 500 ids; unknown ids left out; scoped to the selected project) |
| POST | `/api/tasks` | `{title?, prompt?, repo_path?, agent_kind?, agent_model?, agent_effort?, agent_account?, choose?, permission_mode?, sandbox?, platform_core?, autocompact_tokens?, autostart?, worktree?, runner_id?, runner_pool?, runner_labels?, template_id?, skill_ids?, memory_ids?, rubric_id?, schedule_id?, parent_id?, depends_on?, artifact_ids?, image_ids?}` | `TaskView` 201 |
| GET | `/api/tasks/{id}` | – | `TaskView` (with `run`, `stats`, `children`, `subtasks`) |
| PATCH | `/api/tasks/{id}` | `{title?, prompt?, profile_id?, agent_kind?, agent_model?, agent_effort?, agent_account?, permission_mode?, sandbox?, depends_on?, autostart?, worktree?, skill_ids?, memory_ids?, rubric_id?}` | `TaskView` (queued and not admitted: any field; other statuses: `title` only, else 409 `illegal_transition`) |
| DELETE | `/api/tasks/{id}` | – | `{deleted: true, id}` (queued or done/failed/stopped only; 409 `illegal_transition`, `task_in_use`, `worktree_exists`) |
| POST | `/api/tasks/{id}/start` | `{force?: boolean}` (empty body allowed) | `TaskView` (409 `usage_exhausted` when the account is out of plan usage, unless `force`) |
| GET | `/api/tasks/{id}/switch-options` | – | `SwitchOptions` (subscriptions configured, installed and allowed by project policy, with usage state; no eligibility required; see [Switching after a usage limit](#switching-after-a-usage-limit)) |
| POST | `/api/tasks/{id}/switch` | `SwitchTaskInput` | `TaskView` (human gate; task must be `usage_limited` or queued with a `usage_exhausted` hold, not done, starting or in flight; 400 `invalid_input`, 409 `illegal_transition`, `project_agent_restricted`, `paused`; see [Switching after a usage limit](#switching-after-a-usage-limit)) |
| POST | `/api/tasks/{id}/stop` | `{}` | `TaskView` |
| POST | `/api/tasks/{id}/retry` | `{}` | `TaskView` |
| POST | `/api/tasks/{id}/move` | `{runner_id: string, repo_path?: string, without_branch?: boolean}` | `TaskView` (human gate; stopped, failed or done only; `runner_id` "" is this server; see Remote runners › Moving a task) |
| POST | `/api/tasks/{id}/done` | `{force?: boolean}` | `TaskView` (409 `rubric_incomplete` until every criterion is confirmed, unless `force`) |
| PUT | `/api/tasks/{id}/keep-open` | `{keep_open: boolean}` | `TaskView` (human gate; 409 for a task that is done; see Tasks after their merge) |
| POST | `/api/tasks/{id}/checks/run` | `{check_id?: string}` (empty body = every enabled check) | `TaskView` (409 `illegal_transition` while queued, starting, running, needs_input or done; allowed while `waiting`) |
| GET | `/api/tasks/{id}/conversation?after_seq=0&limit=500` | – | `{messages: Message[], cursor: number}` (`last_reply=true` returns only the newest finished reply of the agent in the latest run, or no message; the other two are then ignored) |
| POST | `/api/tasks/{id}/messages` | `{text, artifact_ids?, image_ids?}` (`text` may be empty when `image_ids` is not) | `TaskView` |
| POST | `/api/tasks/{id}/answer` | `DialogAnswer` | `TaskView` (409 `dialog_changed` when the dialog is no longer the one answered) |
| POST | `/api/tasks/{id}/keys` | `{keys: string[]}` | `TaskView` |
| GET | `/api/tasks/{id}/terminal?lines=200` | – | `{text: string, source: string}` |
| GET | `/api/tasks/{id}/screen-capture` | – | `ScreenCapture` (the latest run's screen for a bug report; see Agent CLI compatibility) |
| POST | `/api/tasks/{id}/terminal/size` | `{rows: number, cols: number}` | `{rows, cols}` (human gate; the size the pane now has; see Terminal size) |
| GET | `/api/tasks/{id}/diff` | – | `DiffResult` |
| GET | `/api/tasks/{id}/branch` | – | `TaskBranch` (409 `no_branch` when the task has none or ran on the base; see Branches) |
| GET | `/api/tasks/{id}/kept-commits` | – | `KeptCommits` (see [Kept commits](#kept-commits)) |
| GET | `/api/tasks/{id}/kept-commits/{commit}/diff?tip=` | – | `DiffResult` with `mode: "commits"` (409 `kept_commit_changed`) |
| POST | `/api/tasks/{id}/kept-commits/{commit}` | `{action, branch, tip}`: `use` or `drop` | `TaskView` (human gate; 409 `kept_commit_changed`, `illegal_transition`) |
| POST | `/api/tasks/{id}/merge` | `{base?: string}` | `MergeResult` (human gate; worktree or shared-checkout branch) |
| POST | `/api/tasks/{id}/cleanup` | `{force?: boolean}` | `CleanupResult` |
| GET | `/api/tasks/{id}/pr` | – | `PullRequestTarget` (read-only: remote, detected provider, installed CLIs) |
| POST | `/api/tasks/{id}/pr` | `{title?: string, body?: string, provider?: RequestProvider, expected?: RequestDestination}` | `PullRequest` (human gate; see Worktrees) |
| GET | `/api/branches?base=` | – | `BranchReport` (scoped by `X-Platform-Project` or `?project_id=`; read-only) |
| POST | `/api/branches/merge` | `{repo, branch, base?}` | `MergeResult` (human gate) |
| GET | `/api/branches/pr?repo=&branch=&base=` | – | `PullRequestTarget` (read-only) |
| POST | `/api/branches/pr` | `{repo, branch, base?, title?, body?, provider?, expected?: RequestDestination}` | `PullRequest` (human gate) |
| POST | `/api/branches/cleanup` | `{repo, branch?, worktree?, base?, remove_worktree?, delete_branch?, force?}` | `BranchCleanupResult` (human gate) |
| POST | `/api/branches/cleanup-merged` | `{base?, items: [{repo, branch?, worktree?}]}` | `BranchCleanupMergedResult` (human gate; see Branches) |
| GET | `/api/pull-requests` | – | `PullRequestReport` (scoped by `X-Platform-Project` or `?project_id=`; database and cache only) |
| GET | `/api/pull-requests/status?url=&refresh=1` | – | `PullRequestStatus` (read-only; a failed read is 200 with `error`; see Pull requests) |
| GET | `/api/pull-requests/statuses?url=&url=&refresh=1` | – | `PullRequestStatusReport` (read-only; `url` repeated, at most 50; a URL no task recorded is left out; see Pull requests) |
| GET | `/api/bake-offs?limit=` | – | `{bake_offs: BakeOffListItem[]}` (scoped by `X-Platform-Project`, newest first, limit default 50) |
| POST | `/api/bake-offs` | `CreateBakeOffInput` | `BakeOffView` 201 (409 `not_a_repository` when the folder is not a git checkout) |
| GET | `/api/bake-offs/{id}` | – | `BakeOffView` |
| POST | `/api/bake-offs/{id}/keep` | `{task_id?: string, merge?: boolean, close?: boolean}` | `BakeOffView` (human gate; `close: true` closes without a winner, see Bake-offs) |
| POST | `/api/tasks/{id}/followup` | `{prompt, title?, depends_on?, artifact_ids?, image_ids?, sandbox?}` | `TaskView` 201 |
| GET | `/api/tasks/{id}/handback?subtasks=id,id[&add_ready=1]` | – | `HandbackPreview` (sends nothing) |
| POST | `/api/tasks/{id}/handback` | `HandbackInput` | `HandbackResult` (409 `parent_busy`, `parent_not_live`, `already_handed_back`, `rubric_incomplete`, `illegal_transition`) |
| POST | `/api/tasks/{id}/rubric` | `{position, state?: "open"\|"pass", note?}` | `TaskView` (400 with no rubric or out-of-range position) |
| GET | `/api/tasks/{id}/learnings?status=` | – | `{learnings: Learning[]}` |
| GET | `/api/tasks/{id}/artifacts` | – | `{artifacts: ArtifactSummary[]}` (created by the task or updated by it by id) |
| GET | `/api/tasks/{id}/skills` | – | `{skills: SlashSkill[]}` (what `/name` can reach in the conversation) |
| GET | `/api/templates` | – | `{templates: Template[]}` |
| POST | `/api/templates` | `{name, prompt, repo_path?, agent_kind?, agent_model?, agent_effort?, agent_account?, permission_mode?, worktree?}` | `Template` 201 |
| GET | `/api/templates/{id}` | – | `Template` |
| PATCH | `/api/templates/{id}` | any subset of the create body | `Template`; a run token's change is held to its mode ([Permission modes](#permission-modes)) |
| DELETE | `/api/templates/{id}` | – | `{deleted: true, id}`; a run token's is held to its mode ([Permission modes](#permission-modes)) |
| GET | `/api/archived-agents` | – | `ArchivedAgents` for the project, or for all of them without one |
| GET | `/api/profiles?include_archived=&q=` | – | `{profiles: AgentProfile[]}` (stats populated); every named agent is archived, so ask with `include_archived=true` |
| POST | `/api/profiles` | – | `400 invalid_input`: named agents were archived |
| GET | `/api/profiles/{id}` | – | `AgentProfile` with `skills` and `memories` |
| PATCH | `/api/profiles/{id}` | – | `400 invalid_input`: named agents were archived |
| DELETE | `/api/profiles/{id}` | – | `400 invalid_input`: named agents were archived |
| GET | `/api/profiles/{id}/work?limit=` | – | `{tasks: TaskSummary[]}` |
| GET | `/api/profiles/{id}/stats` | – | `ProfileStats` |
| GET | `/api/packs/export?project_id=&all=1&skill_ids=&memory_ids=&rubric_ids=&template_ids=&name=&description=&format=yaml\|json` | – | Portable `platform-pack` attachment (omits named agents, built-in skills, local paths, `agent_account`, `check_ids` and secrets) |
| GET | `/api/packs/starters` | – | `{starters: PackStarterSummary[]}` curated built-in starter packs |
| POST | `/api/packs/preview` | `{url \| starter \| content \| pack}` | `{source?, commit_sha?, preview: PackPreview}` read-only diff against the request's project |
| POST | `/api/packs/import` | `{url \| starter \| content \| pack, on_conflict?: skip\|rename\|replace, clear_unavailable_agent?}` | `PackImportResult` (plus `source`, `commit_sha` for URLs) 201; admin and human-gated |
| GET | `/api/skills?include_archived=&q=` | – | `{skills: Skill[]}` |
| POST | `/api/skills` | `{name, description?, when_to_use?, instructions?, tags?, group?}` | `Skill` 201; a run token's write to a skill later tasks read is held to its mode ([Permission modes](#permission-modes)) |
| GET | `/api/skills/{id}` | – | `Skill` |
| GET | `/api/skills/{id}/files` | – | `{files: SkillFile[]}` |
| GET | `/api/skills/{id}/file?path=` | – | `SkillFileView` |
| PATCH | `/api/skills/{id}` | any subset of the create body plus `archived` | `Skill` |
| DELETE | `/api/skills/{id}` | – | `{deleted: true, id}` |
| GET | `/api/skill-sources` | – | `{sources: SkillSource[]}` |
| POST | `/api/skill-sources/scan` | `{url}` | `SkillRepoScan` |
| POST | `/api/skill-sources` | `{url, paths: string[]}` | `{source, skills, created, updated}` 201 |
| POST | `/api/skill-sources/{id}/pull` | – | `{source, updated: string[], unchanged, missing: string[], available: SkillRepoEntry[]}` |
| GET | `/api/memories?scope=&profile_id=&repo=&category=&q=&pinned=&include_archived=` | – | `{memories: Memory[]}` |
| POST | `/api/memories` | `{content, category?, importance?, pinned?, tags?, when_to_use?, scope?, repo_path?, source?, archived?}` | `Memory` 201; a run token's write to a memory later tasks read is held to its mode ([Permission modes](#permission-modes)) |
| GET | `/api/memories/{id}` | – | `Memory` |
| PATCH | `/api/memories/{id}` | any subset of the create body plus `archived` | `Memory` |
| DELETE | `/api/memories/{id}` | – | `{deleted: true, id}` |
| GET | `/api/schedules` | – | `{schedules: Schedule[]}` |
| POST | `/api/schedules` | `{name, prompt, template_id?, repo_path?, agent_kind?, agent_model?, agent_effort?, permission_mode?, worktree?, kind?, interval_minutes?, times?, weekdays?, timezone?, missed_run?, enabled?}` | `Schedule` 201 |
| POST | `/api/schedules/preview` | `{kind?, interval_minutes?, times?, weekdays?, timezone?, missed_run?, schedule_id?, count?}` | `SchedulePreview` |
| GET | `/api/schedules/{id}` | – | `Schedule` |
| PATCH | `/api/schedules/{id}` | any subset of the create body plus `enabled` and `drop_kept_settings` | `Schedule` |
| DELETE | `/api/schedules/{id}` | – | `{deleted: true, id}` |
| POST | `/api/schedules/{id}/run` | `{}` | `{schedule: Schedule, task: TaskView}` |
| POST | `/api/schedules/{id}/pause` | `{}` | `Schedule` |
| POST | `/api/schedules/{id}/resume` | `{}` | `Schedule` |
| GET | `/api/triggers` | – | `{triggers: Trigger[]}` |
| POST | `/api/triggers` | `{name, prompt, action?, template_id?, repo_path?, agent_kind?, agent_model?, agent_effort?, permission_mode?, worktree?, enabled?, skip_while_active?, min_interval_seconds?}` | `Trigger & {secret}` 201 |
| GET | `/api/triggers/{id}` | – | `Trigger` |
| PATCH | `/api/triggers/{id}` | any subset of the create body plus `drop_kept_settings` | `Trigger` |
| DELETE | `/api/triggers/{id}` | – | `{deleted: true, id}` |
| POST | `/api/triggers/{id}/rotate` | `{}` | `Trigger & {secret}` |
| POST | `/api/triggers/{id}/run` | `{payload?: any} \| {text?: string}` (+ `Idempotency-Key`) | `TriggerFireResult & {trigger: Trigger, task?: TaskView}` 201/200 |
| POST | `/api/triggers/{id}/fire` | raw body, JSON or text (+ trigger secret, `Idempotency-Key`) | `TriggerFireResult` 201/200 (no Delta Agent token) |
| POST | `/api/webhooks/test` | `{destination?}` | `WebhookTestResult` |
| GET | `/api/webhooks/destinations` | – | `{destinations: WebhookDestination[]}` |
| GET | `/api/webhooks/deliveries?destination=&state=&task_id=&limit=` | – | `{deliveries: WebhookDelivery[]}` (newest first; limit default 50, max 200) |
| POST | `/api/webhooks/deliveries/{id}/redeliver` | `{}` | `WebhookDelivery` 201 |
| GET | `/api/push` | – | `PushInfo` |
| POST | `/api/push/devices` | `PushSubscribeInput` (+ `Origin`) | `PushDevice` 201 new, 200 known endpoint |
| PATCH | `/api/push/devices/{id}` | `{label?, events?, projects?, digest?, ignore_quiet_hours?}` | `PushDevice` |
| DELETE | `/api/push/devices/{id}` | – | 204 |
| POST | `/api/push/devices/{id}/test` | `{}` | `WebhookTestResult` |
| GET | `/api/notifications` | – | `Notifications` (every project the person reaches; human gate) |
| POST | `/api/notifications/read` | `{items: {id, at}[]}` (1 to 800) | `Notifications` (human gate) |
| GET | `/api/notifications/held` | – | `HeldNotifications` |
| POST | `/api/notifications/held/release` | `{channel?}` (empty = every channel) | `{released: number}` |
| GET | `/api/notifications/desktop?project_id=&task_id=&event=` | – | `DesktopAlert` |
| GET | `/api/me/notifications` | – | `NotifyPrefs` (signed in; else `400 no_account`) |
| PATCH | `/api/me/notifications` | `NotifyPrefsPatch` | `NotifyPrefs` |
| GET | `/api/me/model-preferences` | – | `ModelPreferencesView` (human gate; see [Subscription and model preferences](#subscription-and-model-preferences)) |
| PUT | `/api/me/model-preferences` | `ModelPreferences` | `ModelPreferences` (human gate; 409 `model_preferences_changed`; publishes `settings.updated`) |
| GET | `/api/me/model-preferences/effective?project=&agent=` | – | `EffectivePreferences` (human gate) |
| GET | `/api/waiting?project_id=` | – | `WaitingOnMe` (empty `project_id` = every project) |
| GET | `/api/tasks/{id}/watchers` | – | `TaskWatchers` |
| PUT / DELETE | `/api/tasks/{id}/watch` | – | `TaskWatchers` (signed in; else `400 no_account`) |
| GET | `/api/rubrics?include_archived=&q=` | – | `{rubrics: Rubric[]}` |
| POST | `/api/rubrics` | `{name, description?, criteria: string[], check_ids?: string[]}` | `Rubric` 201 |
| GET | `/api/rubrics/{id}` | – | `Rubric` |
| PATCH | `/api/rubrics/{id}` | any subset of the create body plus `archived` | `Rubric` |
| DELETE | `/api/rubrics/{id}` | – | `{deleted: true, id}` |
| GET | `/api/checks` | – | `{checks: Check[]}` (project-scoped, in creation order) |
| POST | `/api/checks` | `{name, command, timeout_seconds?, enabled?, run_on_review?}` | `Check` 201 (400 without a project) |
| GET | `/api/checks/{id}` | – | `Check` |
| PATCH | `/api/checks/{id}` | any subset of the create body | `Check` |
| DELETE | `/api/checks/{id}` | – | `{deleted: true, id}` |
| GET | `/api/dialog-rules` | – | `{rules: DialogRule[]}` (project-scoped, in creation order) |
| POST | `/api/dialog-rules` | `{kind, match?, pattern, note?, enabled?}` | `DialogRule` 201 (400 without a project); an enabled rule then answers the dialogs the project's tasks already wait on that it allows |
| GET | `/api/dialog-rules/{id}` | – | `DialogRule` |
| PATCH | `/api/dialog-rules/{id}` | any subset of the create body | `DialogRule`; a rule left enabled answers waiting dialogs as on create |
| DELETE | `/api/dialog-rules/{id}` | – | `{deleted: true, id}` |
| GET | `/api/connections` | – | `{connections: Connection[]}` (instance-wide, each with its `scope` and `projects`; credential names only) |
| POST | `/api/connections` | `ConnectionInput` | `Connection` 201 (409 `duplicate_name`) |
| GET | `/api/connections/catalog` | – | `ConnectionCatalog`: the built-in standard services with a guided setup, plus entries from `[connections] catalog_file` when configured |
| POST | `/api/connections/catalog/{template}` | `ConnectorSetup` | `Connection` 201 with `template` set (404 unknown template; 400 `invalid_input` for a missing or malformed value; 409 `duplicate_name`) |
| GET | `/api/connections/{id}` | – | `Connection` |
| PATCH | `/api/connections/{id}` | any subset of `ConnectionInput` (`env`/`headers` merge; a `null` value removes that key) | `Connection` |
| DELETE | `/api/connections/{id}` | – | `{deleted: true, id}` |
| PATCH | `/api/projects/{id}/connections/{connection_id}` | `{enabled: boolean}` | `Connection` (`false` opts the project out; `true` for a project the connection is not shared with is 409 `conflict`) |
| GET | `/api/projects/{id}/connections/{connection_id}/tools` | – | `ConnectionToolList` (as last read; connects to nothing) |
| POST | `/api/projects/{id}/connections/{connection_id}/tools/refresh` | `{}` | `ConnectionToolList` (admin, human gate; asks the MCP server now; 400 for an API connection, 409 `conflict` with the reason when it cannot be read) |
| PUT | `/api/projects/{id}/connections/{connection_id}/tools` | `{tools: ToolSettingInput[]}` | `ConnectionToolList` (admin, human gate; all or none; 409 `conflict` when a tool changed since it was listed) |
| POST | `/api/tasks/{id}/mcp/{connection}` | one JSON-RPC message | MCP over HTTP for a sandboxed run, by its own run token; see [Connection tools](#connection-tools). GET is 405 |
| POST | `/api/tasks/{id}/connections/{connection}/request` | `{reason}` | `ConnectionRequest` (a sandboxed run's own token; 200 allowed, 202 a person is asked) |
| GET | `/api/tasks/{id}/connections/{connection}/values/{variable}` | – | the value as `text/plain` (a sandboxed run's own token, once it may use the API connection) |
| GET | `/api/secrets-key` | – | `SecretsKeyStatus` (the key's state, and whether the caller's own password or passkey opens it; never key material) |
| GET | `/api/secrets` | – | `{secrets: Secret[], shared: Secret[]}`: the project's own secrets and the shared secrets that reach it, by name; never the value (400 without a project) |
| GET | `/api/secrets?shared=true` | – | `{secrets: Secret[]}`: every shared secret, by name (no project needed) |
| POST | `/api/secrets` | `SecretInput` (`{name, description?, value, always_ask?}`; with `shared: true` also `scope?`, `projects?`) | `Secret` 201 (400 without a project unless `shared`; 409 `duplicate_name`) |
| GET | `/api/secrets/{id}` | – | `Secret` (404 for a personal secret, whoever asks) |
| PATCH | `/api/secrets/{id}` | any subset of the create body (`value` replaces the stored one; `scope`/`projects` on a shared secret only; `shared` cannot change) | `Secret` |
| DELETE | `/api/secrets/{id}` | – | `{deleted: true, id}` |
| GET | `/api/tasks/{id}/secrets` | – | `{secrets: SecretAccess[]}` (the task owner's personal secrets, the task's project secrets and the shared ones it gets, and whether this task may read each) |
| GET | `/api/tasks/{id}/secrets/{name}` | – | the value as `text/plain` (403 `consent_required`, `consent_pending`, `consent_denied`, `personal_secret`; 409 `task_not_live`, `secret_unreadable`; 503 `secrets_locked`) |
| POST | `/api/tasks/{id}/secrets/{name}/request` | `{reason}` | `SecretAccess` (201 when a new request was filed; 200 when one is already pending or none is needed) |
| POST | `/api/secret-requests/{id}/approve` | `{}` | `SecretDecision` (human gate; 409 `illegal_transition` unless pending) |
| POST | `/api/secret-requests/{id}/deny` | `{}` | `SecretDecision` (human gate; 409 `illegal_transition` unless pending) |
| POST | `/api/secret-requests/{id}/revoke` | `{}` | `SecretDecision` (human gate; 409 `illegal_transition` unless approved) |
| POST | `/api/sandbox-questions/{id}/answer` | `{answer}`: `task`, `project` or `no` | `SandboxAnswered` (human gate, operator role; `project` needs the admin role and a host; 409 `illegal_transition` unless pending) |
| POST | `/api/tasks/{id}/push-request` | `{reason}` | `SandboxPush` (a run token of that very task; 200 pushed, 202 a person is asked; see [Sandbox questions](#sandbox-questions)) |
| GET | `/api/learnings?task_id=&profile_id=&status=&kind=&limit=` | – | `{learnings: Learning[]}` |
| POST | `/api/learnings/{id}/accept` | `{memory_id?\|skill_id?, group?, scope?}` | `{learning, memory?\|skill?}` 200 |
| POST | `/api/learnings/{id}/dismiss` | `{}` | `Learning` |
| GET | `/api/agent-setups/current` | – | `{setup: AgentSetup \| null}` (project-scoped; newest session) |
| POST | `/api/agent-setups` | – | `400 invalid_input`: named agents were archived (use the [guided setup](#agents-proposed-for-a-project) of Agent mode) |
| GET | `/api/agent-setups/{id}` | – | `AgentSetup` |
| POST | `/api/agent-setups/{id}/apply` | – | `400 invalid_input`: named agents were archived |
| POST | `/api/agent-setups/{id}/discard` | `{}` | `AgentSetup` |
| GET | `/api/artifacts?type=&q=&limit=` | – | `{artifacts: ArtifactSummary[]}` (project-scoped) |
| POST | `/api/artifacts` | `{title, description?, type?, html?, image_id?, task_id?}` (`html`, or `image_id` for an image; body up to 9280 KiB) | `Artifact` 201 (413 `payload_too_large` over the body limit) |
| GET | `/api/artifacts/{id}` | – | `Artifact` |
| PATCH | `/api/artifacts/{id}` | any subset of the create body | `Artifact` (an HTML or image change increments `version`; 413 `payload_too_large` over the body limit) |
| DELETE | `/api/artifacts/{id}` | – | `{deleted: true, id}` |
| GET | `/api/artifacts/{id}/raw?download=` | – | sandboxed `text/html` document, or an image's bytes (`download=1`: as an attachment) |
| GET | `/api/artifacts/{id}/revisions` | – | `{artifact_id, revisions: ArtifactVersion[], max_revisions, max_revision_bytes}` (newest first; the first is current) |
| GET | `/api/artifacts/{id}/revisions/{version}` | – | `ArtifactRevision` (the current version too) |
| GET | `/api/artifacts/{id}/revisions/{version}/raw` | – | that version's sandboxed `text/html`, or its image bytes, with the `/raw` headers |
| GET | `/api/artifacts/{id}/diff?from=&to=&mode=` | – | `ArtifactDiff` (`from` required; `to` omitted = current; `mode` `source` (default) or `text`) |
| POST | `/api/artifacts/{id}/restore` | `{version}` | `Artifact` (a new version equal to `version`) |
| POST | `/api/images` | `multipart/form-data` with one `file` field; project from `?project_id=` or `X-Platform-Project` | `Image` 201 (400 `invalid_input` not PNG/JPEG/GIF/WebP, 400 `invalid_upload`, 413 `image_too_large`, 415 `unsupported_media_type`) |
| GET | `/api/images/{id}` | – | the image bytes, `nosniff`, `Content-Security-Policy: default-src 'none'; sandbox`, cached immutable |
| GET | `/api/search?q=&limit=` | – | `SearchResult` (`limit` applies per kind: default 20, max 50) |
| GET | `/api/queue` | – | `{tasks: TaskSummary[]}` |
| POST | `/api/queue/order` | `{task_ids: string[]}` | `{tasks: TaskSummary[]}` in the new admission order (409 `illegal_transition` when one is not queued) |
| GET | `/api/repos` | – | `{repos: {path,name,last_used_at,running:number}[]}` |
| GET | `/api/agents` | – | `{agents: AgentDescriptor[], platforms: AgentPlatform[]}` (agents: the configured kinds only) |
| GET | `/api/setup?refresh=` | – | `SetupStatus` (first-run checks: agent CLIs, runtime, access; see First-run setup) |
| GET | `/api/agents/{kind}/models` | `?account=` (claude), `?project=` (opencode, claude), `?runner=` | `AgentModels` (404 unknown kind or project, 400 unknown account or a custom kind that takes neither model nor effort; the list of one that does is empty) |
| GET | `/api/permission-modes` | – | `PermissionModes` |
| GET | `/api/claude/accounts` | – | `{accounts: ClaudeAccount[]}` (default first) |
| POST | `/api/claude/accounts` | `{label?, config_dir?}` | `ClaudeAccount` 201 (`config_dir` when present must be an existing directory and may be shared with the default or another account when each has its own held sign-in; empty `config_dir` adds a config-less account and requires `label`) |
| PUT | `/api/claude/accounts/{id}/folder` | `{config_dir}` | `ClaudeAccount` (gives a config-less account its directory, which its tasks use from their next start; admin and human gate; 400 `invalid_input` for the default account or a directory that does not exist, 404 unknown account, 409 when it has one) |
| DELETE | `/api/claude/accounts/{id}` | – | `{deleted:true, id}` (400 for the default account) |
| GET | `/api/settings` | – | `Settings` |
| PATCH | `/api/settings` | `SettingsPatch` | `Settings` (400 `invalid_input` for a bad value, a restart-only or unknown key, an empty body or null; 409 `conflict` switching the runtime backend while a task is active; 404 `not_found` removing an unknown destination) |
| POST | `/api/settings/reset` | `SettingsReset` | `Settings` (400 `invalid_input` for an empty list or a key that is not live) |
| GET | `/api/updates` | – | `UpdateStatus` |
| POST | `/api/updates/check` | – | `UpdateStatus` (admin, human gate; runs even when `[updates] check` is off; 409 `network_offline` in offline mode; 503 `updates_unavailable` without a manifest URL; a fetch or parse failure is 200 with `last_error`) |
| GET | `/api/updates/whats-new` | – | `WhatsNew` |
| POST | `/api/updates/whats-new/seen` | `{}` | `WhatsNew` (operator write; 403 `role_forbidden` for a viewer) |
| GET | `/api/events/stream` | – | SSE |

Validation and lifecycle semantics:

- `repo_path` must be an existing directory, `prompt` non-empty, and
  `agent_kind` must be both enabled and installed (`exec.LookPath`). Violations
  return `400 invalid_input`. An illegal lifecycle move returns
  `409 illegal_transition`.
- A non-empty `profile_id` on anything that makes or changes work is
  `400 invalid_input` (see [Archived named agents](#archived-named-agents)). Skills
  require a `name`; `group` is trimmed, inner whitespace collapses to one
  space, and it may be at most 64 characters (empty means ungrouped). `q` on
  the skill list also matches the group. Built-in platform skills are ordinary rows with
  `builtin_key` set; they are seeded per project at boot and on project
  creation, are editable/archivable, and are not offered as importable rows.
  Memories require `content`, `importance` in 1..5, `scope` in
  `global|repo`, `source` in `user|manual|learned` and a `repo_path` for repo
  scope. Scope `profile` marks a memory of an archived named agent: it can be
  edited in place or moved to `global` or `repo`, and nothing moves to it. Unknown ids in
  `skill_ids`/`memory_ids`, and any archived skill/memory selected
  explicitly, return `400 invalid_input`.
- Schedules require a `name`, a `prompt` and a cadence. `kind` defaults to
  `interval`, which needs `interval_minutes >= 1`. A `calendar` schedule needs
  1–48 `times` as 24-hour `HH:MM` (`9:05` is accepted and stored as `09:05`).
  Its `weekdays` take `mon`…`sun`, and full names are accepted. Its `timezone`
  must be an IANA name (`Local` is refused). `missed_run` is `skip` or
  `run_once`. Fields of the other kind are refused rather than dropped: a
  calendar with a non-zero `interval_minutes`, or an interval schedule with
  `times`, `weekdays` or `timezone`, returns `400 invalid_input`, so a client
  that forgot `kind` hears about it. A
  `template_id` must exist. Invalid cadences and unknown references return
  `400 invalid_input`.
- `PATCH /api/schedules/{id}` changes only the fields it names. `worktree` is
  inherited from the template or configuration when the schedule is
  created and stored as the effective value; a later `PATCH` that omits it
  keeps that value. Every successful `PATCH` refreshes `updated_at`.
- `POST /api/schedules/preview` returns the next `count` (default 3, at most
  10) occurrences of a cadence, computed by the scheduler itself. Editors use it
  instead of computing runs a second way. With `schedule_id`, the body's fields
  apply to that stored schedule as a `PATCH` would. If the cadence is unchanged
  and the stored `next_run_at` is still ahead, that time leads the list. An
  unknown `schedule_id` returns `404`, and an invalid cadence returns `400`
  with the same message a save would give.
- Task mutating endpoints return the fresh `TaskView`, not `{ok}`.
- `start` waits up to ~15 s for the reconnecting herdr client. If herdr is not
  ready the task is unchanged (still `queued`) and the response is
  `503 herdr_unavailable`; retry Start later. A task that is already
  `starting`/active returns `409`. Manual start may revive `failed`, `stopped`
  or `done`; autostart only starts a task that is still `queued`.
- `stop` works from every non-stopped state (including `starting`, `failed` and
  `done`) and is idempotent when already `stopped`. It closes the live run's
  workspace when one exists.
- `retry` creates a new attempt in a new workspace. It accepts the same
  terminal states as manual start. When the task is terminal (or otherwise
  finished) and its latest run has an `agent_session_id`, retry reattaches to
  that agent session for kinds that support resume (`claude --resume`,
  `codex resume`, `opencode --session`, `agy --conversation`); the response run has `resumed: true`
  and `prompt_delivery_id: "resumed"`. The task prompt is **not** resent: a
  visible system status message ("Resumed the previous agent session …") is
  appended and the task settles at `review` for the next human turn. Retry
  resumes only a session that got a turn: when no attempt on that session
  delivered the brief (the agent failed before it, so Claude never wrote the
  session), retry starts fresh and its `run.starting` event carries
  `resume_skipped: "no_conversation"`. It is `"other_home"` when the task has
  another home than that attempt (its project's sandbox was switched, or the
  account's sign-in is held since): the new session then gets the conversation
  so far with its brief. If the agent rejects the resume args,
  or exits before it is ready (Claude's "No conversation found with session
  ID"), that attempt ends with `exit_reason: "resume_failed"` and retry falls
  back once to a normal fresh start (new workspace, prompt delivered as
  usual). Manual `start` always starts a fresh session; only `retry` resumes.
- An agent that exits while it starts (no longer listed by the runtime for a
  second) is seen at once, not after the 90-second ready timeout: an
  `agent.start_exited` timeline event and a status message in the run's
  conversation keep the last lines its terminal showed, and a fresh attempt
  fails with `agent_exited` (a resumed one falls back as above).
- `done` is a human decision, with five exceptions. It is allowed from `queued`, `running`,
  `needs_input`, `review`, `waiting`, `stopped` and repeated `done`; it returns
  `409` for `failed` and in-flight `starting`. A settled turn stays `review`
  (or `waiting`) until a human marks it done; exiting the agent does not
  auto-complete a task. An agent on Autopilot can finish a task it started
  with `finish_task`, and with it an issue that is a step of an approved plan
  (docs/runtime-model.md, Finishing a task), and one its owner allows it to can
  mark a task it started done with `close_task` when it judges that it is
  (docs/runtime-model.md, Closing a task on judgement); no route does
  that. None of these closes the issue, but for that step: it stays in
  `in_review` until a person closes it, or an agent does with `close_issue`
  where its owner allows that (Closing an issue on judgement). Delta Agent marks a question about the code done once it is answered in
  `read_only` with nothing changed (docs/runtime-model.md, Questions about the
  code), and a task after a person merged its request, in a project with
  `close_merged_tasks` on (Tasks after their merge, under Worktrees). The fourth
  exception is a task a schedule or trigger
  started (`schedule_id`/`trigger_id`, or `created_by_task_id` leading to such
  a task): Delta Agent marks it done after 30 s settled in `review`, once its
  review checks finished, unless its latest run is resumed or holds a user
  message besides the brief, or it has a rubric. Before closing it files one
  `triage` issue (`source: "agent"`, `source_task_id`, label `automation`) for
  failed review checks and unmerged worktree work. With the `issues` module
  off in the project it files nothing and does not close a task that left
  something for a person: failed review checks, unmerged commits or
  uncommitted changes in its worktree, or a `delta-agent:issue` block the tailer
  kept in a reply of the run because Issues was off (an `issue.refused` row
  with `reason: "module_off"`). The task stays in `review` with one status
  line naming what it left (`Left in review: … the Issues module is off in
  this project (Settings > Modules), so Delta Agent filed no issue for what it
  left. …`) and raises the desktop "ready for review" alert its settle held
  back. That hold is final for the run: switching Issues back on
  does not close the task. A task that left nothing closes as usual. Its
  `task.done` event carries `by: "automation"`, `schedule` or `trigger`,
  `via_task` and `follow_up_issue`; a held task gets one
  `task.auto_done_held` event (`reason: "rubric_incomplete" |
  "follow_up_not_filed" | "issues_off"`) per run. Marking a `waiting` task done closes the workspace,
  which ends its background work; the `task.done` timeline event lists it as
  `background_stopped`. When
  the task has a rubric, `done` returns `409 rubric_incomplete` until every
  criterion has `state: "pass"`; `{force: true}` closes it with the open
  criteria recorded on the timeline. A new attempt resets the checks. Completion
  then applies the project's Claude scratchpad cleanup while the task is still
  `done` and not starting/active; safety refusals are recorded as
  `scratchpad.cleanup` timeline rows and do not fail the `done` response.
- Rubrics require a `name` and 1..12 unique `criteria` (each <= 300 characters).
  An unknown explicit id is `400`, an archived rubric of kept settings is
  ignored. Task creation snapshots the criteria;
  later library edits and deletes never change an existing task's review.
  Checks are allowed while the task is not `done`/`failed`.
- A rubric criterion can name a project check (`check_ids`, aligned with
  `criteria`; every id must be a check of the same project). Editing
  `criteria` without `check_ids` keeps each binding with its criterion text;
  `check_ids: []` unbinds all; deleting a check unbinds it. Task creation
  snapshots the binding as `rubric_check_ids`. A binding only shows the
  check's latest result beside the criterion: it never ticks the criterion,
  and the UI asks before a human ticks one whose check is failing or running.
- Checks are project-scoped (`X-Platform-Project` is required to create one).
  Whenever a task moves into `review`, the server queues every enabled
  `run_on_review` check of the task's project and runs them one at a time with
  `sh -c` in the latest run's worktree (else `repo_path`), in their own process
  group, with Delta Agent's environment minus `DELTA_AGENT_TOKEN`; with `[container]`
  on, in a one-shot container like the task's instead (a check whose container
  cannot start is `error`, with the reason; it never runs on the host). At most
  two tasks run checks at once. A timeout kills the whole group (`timeout`); a command
  that cannot start or a missing directory is `error`. Any status change away
  from `review` (a reply, stop, a new attempt, done, failure) cancels queued
  and running checks (`cancelled`, with the cause in `reason`); the next settle
  runs them again. At boot, rows left `queued`/`running` become `error` with
  `reason: "interrupted"`. The task keeps the newest five executions per check.
  A check never changes the task's status, never ticks a rubric criterion and
  never marks done: `done` records each check's latest `{name, status}` in its
  timeline payload (`checks`) and has no check gate. Timeline events:
  `check.passed`, `check.failed` (failed, timeout or error) and
  `check.cancelled` (only for an execution that had started), each with
  `check`, `check_run`, `name`, `status`, `duration_ms`, `source`,
  `exit_code` and `reason` in the payload, and `commit` and `tree` where they
  are known. A task on a remote runner runs its
  checks there (`sh -c` in the run's checkout as the runner's user, the
  runner's environment minus Delta Agent's tokens, two tasks at once per
  runner); its rows' `dir` is the path on the runner. While the runner is
  not connected a manual run is `409 runner_offline` and a review's run is
  skipped with a `checks.skipped` event (`runner`, `reason`
  `runner_offline` or `runner_unsupported`, `checks`, `message`); a runner
  too old to run checks is `409 runner_unsupported`.
- Learning capture is enabled by `[agents] learnings = true` (the default). A
  task with kept settings is asked to end its final reply with one fenced JSON block whose
  info string is `delta-agent:learnings`. The server strips the block from the
  visible conversation, validates and stores each entry as a proposal keyed by
  `(task_id, fingerprint)`, and emits `learning.proposed` plus a visible system
  status line. Malformed blocks and duplicate fingerprints are ignored. While
  the Library module is off the block stays in the reply and nothing is
  proposed (see [Modules](#modules)).
  `accept` writes a memory (`source: "learned"`) or a skill, or links an existing row passed as
  `memory_id`/`skill_id`; `dismiss` hides the proposal permanently.
  `scope` says where a new memory goes: `global` (the project) or `repo` (the
  repository of the task that proposed it). Absent means `global`, except for a
  memory learned with a named agent's settings, which is `400` until a person
  says where it goes.
  A skill entry may carry an optional `group` (normalized like a skill's
  group, clipped to 64 characters); the context's learning section lists the
  project's existing groups, leaving out those only the seeded guides use.
  An accept that creates a skill files it under `group` from the request when
  given (`""` = ungrouped, over 64 characters is `400`), else the proposal's
  group, and a case-insensitive match takes an existing group's spelling.
- Project setup (`/api/agent-setups`) proposed named agents and is retired:
  starting and applying one is `400 invalid_input`, an old session can be read
  and discarded. A `delta-agent:agents` block of an old setup task is stripped
  from the reply and answered with a status line that nothing was made. The
  guided setup of Agent mode is `/api/thread-agent-setups/{project}`.
- With the Subtasks module on and `[agents] subtasks = true` (the default), a
  task of a project carries a `## Subtasks` context section that explains
  delegation; at the delegation limit it says that the task cannot delegate. No
  task lists other agents.
- Agents delegate with a four-backtick `delta-agent:subtask` block of `key: value`
  lines (`agent`, `key`, `title`, `after`, `issue`, `worktree`, `model`, `effort`), a
  `---` line and the brief. `agent` is the delegating task's own agent kind;
  another kind is refused, and so is the id, name or handle of an archived named
  agent, with what to write instead. The server strips the block and creates an
  ordinary task: `parent_id` = the delegating task, `subtask_key` = the
  normalized key (derived from agent + brief when absent), the parent's
  `repo_path`, `depends_on` = the sibling named by `after`, and
  autostart through the queue. The pair `(parent_id, subtask_key)` is unique,
  so a transcript re-read never creates a second task. A reply may
  carry any number of blocks and a task may start any number of subtasks; only
  tasks at depth 0 or 1 may delegate (a subtask's subtask cannot).
- `issue` links the subtask to a sub-issue of the delegating task's issue:
  its `issue_id` is that sub-issue. The block is refused when the issue is not
  an open sub-issue, is in triage or deferred, has an unfinished blocker or a live task,
  was stopped by the human or had three subtasks of this task, or when the
  block has `after` or a used key. `subtask.refused` then carries `reason:
  "sub_issue"`, `key`, `issue`, `error` and `source` (the message). The
  outcome of such a subtask, in `review`, `done`, `failed` or `stopped`, and
  each refusal are sent to the parent's agent automatically once it is idle;
  `subtask.handed_back` then carries `automatic: true`. Its row in
  `TaskView.subtasks` has `issue` (an `IssueRef`). A task on an issue with open
  sub-issues gets a `## Sub-issues` context section that lists them and
  explains this. Marking that task done also marks its linked subtasks in
  `review` done, except those with open rubric criteria.
- A subtask runs like its parent:
  `agent_kind` = the parent's kind; for claude, `agent_account` and
  `agent_config_dir` = the parent's current values (the default account
  included). For a claude or codex parent, `agent_model` and
  `agent_effort` are the block's `model` and `effort` (validated as at
  creation; an invalid value refuses that block), each falling back to the
  parent's own value when the line is absent. An opencode parent's subtasks
  always take its `agent_model` and `agent_effort`; the block's lines are
  ignored. The `## Subtasks` context section tells the delegating agent this
  and, for claude and codex, lists the models, families and efforts to choose
  from; it
  says not to start a subtask on a model more expensive than the parent's
  unless the work needs it, and to ask the human first when it does.
- The parent conversation gets a visible status line for what started, naming
  each subtask's kind, non-default Claude account, model and effort, and one
  for each block that did not start (unknown agent, an archived named agent,
  another agent kind, invalid model or effort, unknown `after`, limit,
  malformed), plus a `subtask.created` timeline event per task (`kind`, and
  `model`, `effort`, `account` when set). When a subtask reaches `review`,
  `failed`, `done` or `stopped`, the parent's latest run gets one status line
  per status and subtask run, and the parent timeline gets `subtask.<status>`.
  These lines are for the human; apart from linked sub-issue subtasks (above)
  nothing is sent to the parent agent automatically. A subtask's context carries a `## Delegated task` section
  naming the delegating task and agent, and asks it to end its final reply
  with a short outcome summary. The human sends that outcome back with
  [Subtask handback](#subtask-handback).
- Artifacts are project-scoped, self-contained HTML documents, or images.
  `POST` requires a project (query or `X-Platform-Project` header) and a
  `title` + `html`; `type` defaults to `html`. The list endpoint returns
  summaries without the body. HTML is capped at 1536 KiB and is never served
  as trusted app code: `/raw` sets `Content-Security-Policy: sandbox
  allow-scripts …`, and the UI renders it in a sandboxed iframe. A `PATCH`
  that changes `html` increments `version`; metadata changes do not.
- **Body limit.** `POST /api/artifacts` and `PATCH /api/artifacts/{id}` read
  a body up to 9280 KiB, not the shared 1 MiB: six times the HTML cap,
  because JSON may spell each byte of the document as a six-byte `\u`
  escape, plus 64 KiB for the other fields. So every document a
  `delta-agent:artifact` block can publish also fits the API, however the
  client encodes it. A longer body is `413 payload_too_large` (`request body
  is larger than 9280 KiB`); within it, decoded `html` over 1536 KiB is
  `400 invalid_input`.
- An image artifact (`type: "image"`) is a screenshot, a downloaded image or
  an AI-generated one. Its bytes are stored on the artifact (sniffed like an
  upload: PNG, JPEG, GIF or WebP up to 10 MiB), `html` is `""` and `mime` is
  set. A human creates or replaces one by uploading with `POST /api/images`
  and passing that `image_id`, which copies the bytes and implies
  `type: "image"` when no type is sent; the upload itself is pruned as an
  unsent image. Sending `html` to an image, or `image_id` with another type,
  is `400`. Changing the type across the line needs the other body (`html`
  for a document, `image_id` for an image); the old body is dropped and
  `version` increments. `/raw` serves the bytes with the stored type,
  `nosniff`, `Content-Security-Policy: default-src 'none'; sandbox`,
  `Cache-Control: no-store` and a filename from the title. The JSON export
  carries an image's bytes as base64 `image_data`.
- **History.** A version is a body: a change to the HTML or the image (or the
  type across the document/image line) makes the next version, whichever path
  makes it (API `PATCH`, an agent block, a restore). The store writes the
  replaced version to `artifact_revision` in the same transaction as the
  update, so nothing overwrites a body without keeping it. A metadata-only
  change (title, description, key) updates the current version in place, so a
  kept revision shows its version's last title and description. Each version
  records who made it (`user` or `agent`), the agent's task and run, and when;
  `restored_from` marks a restore. Rows made before history existed have no
  author unless a matching `artifact.updated` event names one.
- **History cap.** Per artifact, Delta Agent keeps the newest 50 revisions and at
  most 32 MiB of revision bodies (image bytes count by size, HTML by length;
  the newest revision is always kept). Older revisions are pruned when a new
  version is written; version numbers are never reused, so a pruned version is
  `404` with a hint that it may have been pruned. The current version is not
  counted. Deleting an artifact (or its project) deletes its revisions;
  retention never touches artifacts or their history.
- **Diff.** `GET …/diff` compares two versions line by line with Myers'
  algorithm after trimming the common prefix and suffix. `mode=text` diffs the
  visible text (scripts, styles and comments dropped; one block element per
  line). Limits: 40,000 lines per side and 2,000 changed lines (`too_large`
  with a `reason`, no hunks); lines past 2,000 bytes are cut (`cut`), and the
  output stops after 5,000 lines (`truncated`). Three lines of context.
  Changed type/title/description are listed in `changes`. If either side is an
  image the diff is `binary`. Clients must show hunk text as escaped text; the
  diff is never rendered as HTML. `from` is required and positive; a bad
  number or mode is `400`.
- **Restore.** `POST …/restore {version}` copies that version's type, title,
  description and body into a new version (`version_by: "user"`,
  `restored_from`); nothing is rewritten or deleted, the replaced version
  joins the history and search re-indexes. It records an `artifact.restored`
  timeline event (`{artifact, title, restored, version}`, no task) and emits
  `artifact.updated`. Restoring the current version, or one whose content
  matches it, is `409 illegal_transition`; a version that is not kept is `404`.
- Agents publish artifacts with a four-backtick `delta-agent:artifact` block of
  `key: value` lines (`id`, `key`, `type`, `title`, `description`, `file`).
  `file:` names an HTML file in the run's working directory (by default under
  `.delta-agent-artifacts/`); alternatively the document follows a `---` line.
  An image is always a `file:`; a block without `type:` whose file ends in
  `.png`, `.jpg`, `.jpeg`, `.gif` or `.webp` is an image, and an image
  without `title:` takes the file name. The file is read as the artifact's
  type (the block's, else the stored one's), so an image published as a
  document is refused with a hint. Up to three blocks per reply. Reusing a `key` within the task revises the
  same row; `id:` revises an existing artifact of the same project, from any
  task, and a block with `id:` and no document changes metadata only. An
  unchanged revision is a no-op. Each block is applied once, also when the
  agent's log is read again after a restart; the same block in a later reply is
  a new publication. The block is stripped from the visible
  transcript, and `artifact.created`/`artifact.updated` are emitted. Invalid,
  oversized, foreign or unreadable blocks are ignored with a visible status
  line. While the Artifacts module is off the block stays in the reply and
  nothing is published (see [Modules](#modules)).
- `artifact_ids` (at most 8, same project) on task create, `followup` and
  `messages` references existing artifacts. Delta Agent writes each one's current
  HTML to `.delta-agent-artifacts/<id>.html`, or an image to
  `.delta-agent-artifacts/<id>.<png|jpg|gif|webp>`, in the working directory (for a task,
  when its run starts; for a message, before delivery) and appends a
  `## Referenced artifacts` list naming the files to the brief or message. The
  task stores the list as `artifact_refs`. Unknown or foreign ids are `400`;
  a message with references is `409` while the agent is `blocked` or
  `working`, like any message. Each export records an `artifact.referenced`
  timeline event.
- `image_ids` (at most 8, same project, unclaimed, duplicates dropped) on task
  create, `followup` and `messages` attaches images uploaded with
  `POST /api/images`.
  The upload sniffs the bytes (`http.DetectContentType`) and accepts only PNG,
  JPEG, GIF and WebP up to 10 MiB; the claimed name and type are never
  trusted, so SVG and HTML are refused. Agents read text through the
  terminal, so Delta Agent writes each image to
  `.delta-agent-artifacts/images/<id>.<ext>` in the working directory (for a
  task, whenever a run starts, resumed runs included; for a message, before
  delivery) and appends this list, always last, after any
  `## Referenced artifacts` list:

  ```
  ## Attached images
  The human attached these images. Delta Agent wrote each one to the file shown; open every one with your image or file-reading tool and look at it before you act.
  - login-error.png (image/png, id img_…) → .delta-agent-artifacts/images/img_….png
  ```

  The task stores the list as `image_refs`; a message carries it in its
  `content` and records an `image.attached` timeline event. Sending links the
  image to the task: retention deletes it with the task, and an upload that is
  never sent is pruned after 24 h. Unknown, foreign, already claimed or too many
  ids are `400`; reuse the bytes by uploading the image again. Image bytes live
  in SQLite, so `backup` keeps them; `export` does not.
- `messages` requires a live agent and returns `409` while the agent is
  `blocked` or `working` (typing mid-turn would interleave with the TUI), or
  while its screen shows a question herdr reports `idle` (Claude's
  external-imports question): the message's Enter would answer it. The
  send that finds one also parks the task in `needs_input` on it.
- `skills` lists what a human can name with `/name` in the task's
  conversation. The server scans, for the run's working directory (the
  worktree, else `repo_path`) up to its repository root, nearest first, and
  for the task's Claude account (`agent_config_dir`):

  | CLI | Project folders | User folders |
  | --- | --- | --- |
  | Claude Code | `.claude/skills/*/SKILL.md`, `.claude/commands/**/*.md` | `<config>/skills`, `<config>/commands`, enabled plugins in `<config>/plugins/installed_plugins.json` (named `plugin:name`) |
  | Codex | `.agents/skills`; `.codex/skills` is listed but read by file | `$CODEX_HOME/skills`, its `.system` bundle, `~/.agents/skills` |
  | OpenCode | `.opencode/skill(s)`, `.opencode/command(s)`, plus `.claude/skills` and `.agents/skills` | `~/.config/opencode/skill(s)` and `command(s)`, `~/.claude/skills`, `~/.agents/skills` |
  | Antigravity CLI | `.agents/skills` | `~/.gemini/config/skills`, `~/.gemini/skills`, `~/.agents/skills` (skills only) |

  plus the project's active library skills, named by a slug of their name
  (`Artifact: HTML` → `artifact-html`). A file reached through several
  folders (a symlink, a folder two CLIs share) is one entry. Entries whose
  frontmatter says `user-invocable: false` are left out. Each name appears
  once; the first tier wins: the task agent's own project entries, its
  user/plugin/system entries, the library, other CLIs' project entries, then
  their user entries.

  ```ts
  interface SlashSkill {
    name: string;            // what follows the slash
    description: string;     // frontmatter description, clipped
    kind: "skill" | "command";
    source: "library" | "claude" | "codex" | "opencode" | "agy";
    scope: "project" | "user" | "plugin" | "system" | "library";
    agents: string[];        // CLIs that load it by themselves
    native: boolean;         // the task's agent is one of them
    location: string;        // "~/.claude/skills", "plugin frontend-design"
    path?: string;           // absolute file; absent for a library skill
    skill_id?: string;       // library skill id
  }
  ```

- A message naming skills: `messages` resolves every `/name` token (the slash
  starts the text or follows whitespace; `/a/b` is a path, not a token)
  against the same catalog, at most 8 per message; unknown names are sent as
  typed. Each known token is rewritten for the agent: it stays `/name` when
  the agent runs it from a leading slash (Claude skills and commands,
  OpenCode commands) and becomes `$name` otherwise (Codex's explicit skill
  mention; Claude Code rejects a leading `/name` it does not know; every
  Antigravity CLI skill, whose slash support is unconfirmed). A
  library skill is written to `.delta-agent-artifacts/library/<name>.md` in the
  working directory. The server appends a list the web UI renders as chips:

  ```
  ## Requested skills
  The human named these skills in the message above. Load each one …
  - /deploy (claude project skill) → /abs/repo/.claude/skills/deploy/SKILL.md
  - $release-notes (Delta Agent library skill) → .delta-agent-artifacts/library/release-notes.md
  ```

  It comes before the `## Referenced artifacts` and `## Attached images`
  lists. A delivered message records a `skill.requested` timeline event with
  the names.
- `answer` answers the dialog the agent shows with one of its own options.
  The task must be `needs_input` with a blocked agent. The server re-reads
  the screen first: when the dialog's `id` is not `dialog_id` (it closed, or
  another request replaced it, for example the same buttons for a different
  command) it refreshes `TaskView.dialog`, publishes `task.needs_input` and
  returns `409 dialog_changed` without pressing anything; the client picks
  again from the fresh dialog. Otherwise it drives the agent's own keys:
  - `option`: arrows to the option (up/down for `list`, left/right for
    `buttons`), checking after each move that the highlight landed, then
    `enter`. The arrows are sent once and never repeated, because a slow
    agent may still take them and Claude's lists wrap. The highlight must
    show on the option within ~3 s and still be there on one more read, or
    the call returns 409 with nothing confirmed. An `input` option needs
    `text`, typed into it first. A `note` option takes `text` or none: with
    it, `tab` opens Codex's notes, and `enter` follows once the notes show the
    text. While the notes are open in the terminal the question is left to the
    person there: every answer, `cancel` too, returns 409 with nothing pressed.
    `text` for an option of Codex that takes none returns 409 as well. A cursor
    of -1 cannot be navigated and returns 409.
  - `selected` (multiple choice only): toggles every option whose checkbox
    differs, by its number or with `enter`, and verifies the new states, types
    `text` into a selected `input` option, then submits with the dialog's
    Submit row (Claude) or `tab` (OpenCode's question tabs). Choosing a
    `submit` option with `option` submits the current checked set.
  - `cancel`: `esc`; `400 invalid_input` when the dialog is not `cancelable`.

  The answer is then confirmed for up to ~3 s, and the screen outranks
  herdr's status: herdr can report an agent idle for a moment while it pages
  to the next screen. When the agent stops being blocked the task moves on
  (`working` → `running`, `idle`/`done` → `review`); when another dialog is up
  (the next question tab, a review screen, a new permission) the task stays
  `needs_input` with that dialog. If the same dialog is still open the call
  returns `409` and the task stays `needs_input`. Herdr status events that
  arrive mid-answer are held and replayed afterwards. Every accepted answer
  records a `dialog.answer` timeline event and a status message in the
  conversation (`Answered “<question>”: <choice>`). Two answers to one task
  cannot interleave: the second returns `409`.
- **Auto-answer rules** (`/api/dialog-rules`). When a task's agent
  blocks on a dialog whose `request` an enabled rule of the task's project
  allows in full, Delta Agent answers it with `request.allow` through the same
  verified path as `POST /api/tasks/{id}/answer`, without notifying anyone.
  - `request` is read only from the approvals of Claude Code (Bash command,
    Edit file, Create file, Overwrite file, Fetch, Tool use of an MCP
    server), Codex (run the following command, make the following edits,
    allow an MCP server to run a tool) and OpenCode (Permission required:
    `$ command`, `→ Edit path`, `% WebFetch url`, `⚙ Call tool name`), and
    only when drawn on the lines Delta Agent expects: any text out of place
    leaves `request` unset and the dialog to a person. Antigravity CLI's
    dialogs are parsed by the generic dialog parser and can be answered by a
    person, but no `request` is read for them yet, so no rule matches them.
  - OpenCode's MCP approval sets `name`, not `server`: it joins server and
    tool with `_` (`my_probe_read_note`), which both may hold.
    Before a `tool` rule may answer, Delta Agent reads the tool calls of the
    run's current turn from OpenCode's database, its subagents' included,
    and splits the name only when every open call of that name names the
    same server and tool. In Code Mode (OpenCode's default for an MCP
    server) the call is a line of the agent's `execute` script, read only
    when it plainly calls `tools.<server>.<tool>(…)` or
    `tools["server"]["tool"](…)`: a script that picks a tool at run time,
    or one the log does not show plainly, refuses every split, as do more
    than 16 working sessions. A server with `"codemode": false` logs the
    call under the same joined name; Delta Agent then asks the run's own
    OpenCode server for the MCP servers configured in the session's
    directory and splits the name only when exactly one of them, written as
    OpenCode writes it (`my.dot` as `my_dot`), starts it. A run
    whose server it cannot read for certain (in a container, as the agent
    user, no private server) leaves such a call to a person. The rule then
    matches the server and tool the log named, the log is read again right
    before the keys are sent, and a script's call is not counted as
    answered: a script asks once for each tool call it makes. A direct call
    asks once, so one a rule answered is not answered again.
  - A command the agent draws on several lines (Claude's `│` gutter, Codex's
    continuation lines, OpenCode's wrapping) sets `lines`, not `command`:
    the screen cannot tell a wrap from a newline. Before a rule may answer,
    Delta Agent reads the open shell calls of the run's current turn from the
    agent's own log (Claude's `tool_use` without a result, Codex's
    `exec_command` call or code-mode script, OpenCode's running shell tool)
    and names the command only when exactly one command the lines show is
    open there, every open call's command is plain text (a script that
    builds its command, or a running subagent, refuses), and no rule has
    answered that call already. The rule then matches the logged command,
    and the log is read again right before the keys are sent. While the log
    does not hold the call yet, it is read again for about four seconds,
    with the dialog's notification held; after that the dialog is left to a
    person and notified.
  - No rule allows a command that spans several lines: a logged
    command with a line break in it (after trimming its ends) is left to a
    person whatever the rule, and a `pattern` holding a line break is `400`.
    Such scripts are rarely run twice alike, and a person cannot copy one
    exactly from a dialog that cannot tell a wrap from a newline; a script
    run often belongs in a file, and a rule allows the command that runs it.
  - A `command` rule with `match: "exact"` (the default) allows exactly
    `pattern`. With `"prefix"` it allows `pattern` alone or followed by a space
    and arguments holding none of `` ; & | ` $ < > ( ) \ `` or a newline;
    the pattern itself may not hold them (a trailing ` *` or `:*` is
    dropped). An `edit` rule (`match: "path"`) allows edits whose every file,
    relative to the run's working directory, matches the glob `pattern`
    (`path.Match` per segment, `**` for any number of segments, a trailing
    `/` for everything under a folder); a file outside the working
    directory, under `.git`, or reached through a symlink that leads out of
    it never matches. Patterns are relative: `/…`, `~…` and `..` are `400`.
  - A `fetch` rule (`match: "domain"`) allows a web fetch whose URL's host
    is `pattern`, or with `*.domain` any host under the domain but not the
    domain itself. The pattern is a host name (lower-cased, a trailing dot
    dropped): no scheme, port, path or IP address. A URL with credentials,
    another scheme than http or https, or an IP literal host is never read.
  - A `tool` rule (`match: "server"`) allows the MCP tools of the server
    `pattern`, or with `server/glob` the tools the glob matches
    (`path.Match`).
  - Claude Code's MCP approval sets `server` and `title`, not `tool`: it
    shows only a title made from the tool's name (`title`, such as
    `"Read Note Tool:"`), also when a subagent asks or the pane is narrow
    (where Claude adds a `│ This tool: …` row, which the dialog's
    `question` then begins with). A rule for the
    whole server answers it as shown. For a `server/glob` rule, Delta Agent
    names the tool from its own record of the call: each Claude run that may
    ask (permission modes `cli`, `ask` and `edit`) is started with a
    PreToolUse hook for MCP tools (`--settings`), which Claude runs and
    waits for before it checks the call's permission, and which copies the
    hook's input (`tool_use_id`, `tool_name`, the server's configured name,
    a subagent's `agent_id`) to an owner-only file of the run. Claude Code
    (checked with 2.1.346) writes the `mcp__server__tool` call to its log
    only after the approval is answered, so its log cannot name the tool. A
    record counts until the call's `tool_result` is in the session's log or
    its subagent's; the tool is named only when every such call of the
    dialog's server, not answered by a rule already, is the same tool, and
    every record could be read. Two tools of the server open at once, a run
    without records (another mode, Windows, hooks turned off in Claude's
    settings) or a record that cannot be read leaves the dialog to a person,
    as before. The rule then matches the named tool, the records are read
    again right before the keys are sent, and the call counts as answered:
    a Claude MCP call asks once. A record the hook cannot write fails the
    call (Claude is told why) rather than let it reach its approval
    unrecorded. The tool is the one in Claude's name for it, with every
    character but a letter, digit, `_` or `-` made a `_`.
  - The answer records `dialog.answer` with `by: "rule"`, `rule`,
    `rule_kind`, `rule_match`, `rule_pattern`, `request` and the `command`,
    `paths`, `url`, `server` or `tool` it allowed (masked), plus `call` (the
    agent's tool call id) for a command or tool its log named, and the conversation
    line `Answered by rule: run <command> (<rule>). Chose “<option>”.` (or
    `edit <paths>`, `fetch <url>`, `use the tool <tool> of the MCP server
    <server>`). The rule's `uses` and `last_used_at` are updated.
  - A rule never answers while the task is paused at its spend limit. If its
    answer fails (the highlight did not land, the dialog changed) the dialog
    stays with a person, who is notified of it then, and `dialog.rule_failed`
    is recorded; the rule does not try that dialog again until it leaves the
    screen.
  - A rule is offered each dialog when Delta Agent reads it, again at the
    sweep's re-read of a blocked screen (every 20 s), and at once when a
    `POST` creates an enabled rule or a `PATCH` leaves one enabled: every
    dialog a live task of that project waits on is then matched against the
    project's rules. The web app's approval bar offers "Always
    allow in this project…" on a dialog with a `request`, which creates the
    rule this way. A dialog a rule failed to answer is not retried.
  - The `request` the API serves is masked like the rest of the dialog;
    `request.masked` says the shown command, a line, a path, the URL, server,
    tool, name or title differs from what the agent asked, so a rule written
    from it would never match.
  - Writing rules is the human's: `POST`, `PATCH` and `DELETE` are `403
    human_gate` for a run token. Reading them is open.
- `run.usage` is populated by the transcript tailer from the agent's own
  accounting. Counters are cumulative for the agent session; a resumed attempt
  inherits the last report until the new source reports its own (a zero report
  never clears it). Claude logs usage per API call, so its counters are the sum
  of every call in the session log and its subagent logs, each call counted
  once; `reasoning_tokens` is its thinking tokens, already part of
  `output_tokens`. When a Claude process exits it appends its own totals (a
  `cost-state` record), which also cover the calls it never logs (session
  titles, summaries) and carry the session's cost. From then on the Claude
  counters are that record plus the calls logged after it by a resumed
  session, each no lower than the per-call sum. Claude Code reports a cost
  only in that record, so Delta Agent prices the calls it does not cover at
  models.dev list prices (`internal/pricing`; a built-in snapshot, refreshed
  daily unless `[pricing] refresh = false`): a Claude run's `cost_usd` is the
  newest record's cost plus the list price of each call logged after it, or,
  before any record, the list price of every call. It rises while the agent
  works and settles on Claude Code's own figure once the agent exits; a
  killed agent writes no record and keeps the estimate. Each call is priced
  at the model that answered it (a subagent's own), tiered by its prompt
  (`input_tokens` plus cache read and write, which Claude reports apart);
  a write to the one-hour cache (`cache_creation.ephemeral_1h_input_tokens`)
  is priced at twice the input rate, as Claude Code bills it. The calls the
  log never holds are left out, so the estimate runs a few percent below the
  figure the exit record brings. Codex reports tokens only and OpenCode
  reports zero on a subscription, so Delta Agent prices their usage the same way.
  A Codex run's `cost_usd` sums each call's increase of `total_token_usage`
  priced at the model its turn's `turn_context` names, tiered by the call's
  prompt (`last_token_usage.input_tokens`); `input_tokens` includes cached
  and cache-write input and `output_tokens` includes reasoning, which are
  split before pricing; `model` is the newest turn's. An OpenCode run's is
  the session row's cost plus each completed assistant message recorded at
  zero, priced at its own model and prompt, plus, when the session reports
  no cost at all, the session totals beyond its messages (compaction) at the
  session's model. A model without a list price adds nothing.
  Writes are throttled to about once every 2 s and announce `run.updated`.
  When a run ends the tailer reads usage once more, waiting up to 15 s for
  Claude's exit record, which lands after Delta Agent has closed the workspace. A
  Claude run that boot reconcile ends as `pane_lost` is counted from its log
  then, exit record included. A run that never reported usage omits the field.
- `TaskView.usage` is the task's usage over every run, not only the latest: a
  resumed attempt counts only its increase over the attempt before it (clamped
  at zero), a fresh attempt counts its full report, and work on earlier
  subscriptions or models stays in the total after a switch. `breakdown`
  groups the work by agent kind, Claude account (`default` for legacy empty
  values) and reported model, in first-use order, each part carrying a
  display `label` such as `Claude Code (Work) · claude-sonnet-5`. List rows
  carry the total as `TaskSummary.usage: {cost_usd}` (no token detail), and
  dashboard runs (`DashboardRun.cost_usd`) and profile stats use the same
  per-run total. `Run.agent_account` records the account an attempt launched
  as (migration 0085).
  `context` is stored with each usage report: how the run's main
  conversation used its context. Claude's figures come from each call's
  usage and the log's `compact_boundary` records (`preTokens`, and
  `postTokens` where Claude Code writes it; otherwise the next call's prompt
  is the size after); Codex's from `last_token_usage` and its `compacted`
  record, sized by the token count that follows. OpenCode counts the main
  session's assistant messages. A completed `compaction` row (legacy:
  an assistant with `summary: true`) marks a compaction and is excluded
  from calls, peak and rewrites. Its prompt gives the size before when
  available, otherwise the previous prompt does. The next prompt gives
  the size after. A cache rewrite is a call whose context was sent before,
  yet more than half its prompt was not read from the cache, as when a cache
  entry expires. The run's first call and the first after a compaction start
  a new context and never count. The first call's cached part is
  `start_cached_tokens`. A resumed run counts from its `started_at`.
  `delta-agent doctor --fix-usage` counts context for ended runs whose logs
  are on this machine.
- `keys` is a raw, fire-and-forget path for dialogs the parser does not
  recognise (`TaskView.dialog` absent; `pending_prompt` holds the screen text).
  The task state follows the next herdr status event or sweep; the call itself
  does not confirm that the dialog closed.
- `terminal` reads the pane's recent output. It is a debug/fallback view, not
  the canonical conversation. For native transcripts the daemon tailer is
  primary.
- The screen text Delta Agent serves is masked like a stored message: the
  `terminal` text, `TaskView.dialog`, and `DashboardRun.pending_prompt` and
  `dialog` (title, question, context, step labels, option labels and
  details). A dialog's `id` is the fingerprint of what the agent shows, so an
  answer quoting it still matches. While the secrets key is locked and the
  task's project holds sealed values, `terminal` answers `503
  secrets_locked` and the dialog and pending prompt are omitted.

### Subtask handback

`{id}` is the parent (delegating) task. Both endpoints name one or more of its
subtasks (at most 8 per message; a larger family goes back in several); one
subtask and several use the same shape.

```ts
interface HandbackPreview {
  parent_id: string;
  parent_title: string;
  parent_status: TaskStatus;
  parent_live: boolean;         // false: a send answers 409 parent_not_live
  text: string;                 // one "## Subtask outcome: <key>" section per subtask
  subtasks: SubtaskSummary[];
  artifacts: ArtifactRef[];     // attached to the message (deduplicated, at most 8)
  ready: SubtaskSummary[];      // the parent's other finished subtasks not yet sent
  open_subtasks: number;        // the parent's subtasks still queued or under way
  parent_agent?: {              // absent without a live agent
    idle_since?: string;        // its last model call, else its run's last activity
    context_tokens?: number;    // that call's whole prompt; absent when unknown
    cache_ttl_seconds?: number; // the provider's prompt-cache lifetime; absent when unknown
  };
}

interface HandbackInput {
  subtask_ids: string[];
  text?: string;                // the human's edit; empty sends the composed text
  mark_done?: boolean;          // also mark each subtask done after the send
  resend?: boolean;             // confirms sending an outcome already handed back
}

interface HandbackResult {
  seq: number;                  // the parent conversation message that carries it
  parent: TaskView;
  marked_done?: string[];
  done_errors?: Record<string, string>; // subtask id -> why marking done failed
}
```

- Each section is `## Subtask outcome: <key>`, a line with the title, id,
  agent and status, then `### Final reply` (the last assistant text of the
  subtask's latest run, capped at 8 KiB with a truncation marker, or a note
  that the run has no reply or never ran), `### Artifacts` it published,
  `### Changed files` when a diff is available (omitted, never an error, when
  it is not; at most 20 files), `### Definition of done` with the human's
  verdict per criterion when the subtask has a rubric, and `### Branch` when
  the parent has a Git folder of its own (the sandbox) and the subtask a
  worktree: how to name its branch there, or why it is missing. Several
  subtasks give one message with a section each; the last one ends with
  `### Branches left out` when the folder has room for fewer branches than
  there are subtasks.
- `add_ready=1` (preview only) adds the parent's other ready subtasks
  (`review` or `done`, never sent) to the named ones, which stay first, in
  delegation order up to 8; `ready` lists those left out. It never stands in
  for naming one. A send takes exactly the ids it names.
- `parent_agent` describes what a send wakes: each message starts a turn that
  sends the parent's whole context again, from the prompt cache while it is
  warm. `context_tokens` and `idle_since` come from the newest
  main-conversation call of the live run's transcript (Claude and Codex; a
  runner from before this field reports neither, and `idle_since` falls back
  to the run's last activity). `cache_ttl_seconds` is 3600 or 300 for a Claude
  session whose cache writes show which, absent otherwise. The UI cautions once
  `now - idle_since` exceeds it.
- A subtask is eligible in `review` or `done`; otherwise `409
  illegal_transition`. A task that is not a subtask of `{id}` (a plain task or
  a follow-up) is `400 invalid_input`; an unknown id is `404`.
- The send delivers through the same path as `POST /messages`, with the
  artifacts as referenced artifacts and no slash-skill expansion. An edited
  `text` that does not start with `## Subtask outcome:` gets that heading
  prepended, so the parent agent and the UI always recognise a handback. The
  whole message is capped at 64 KiB (`400`).
- Refusals, checked before anything is sent: `already_handed_back` when a
  subtask was sent before and `resend` is not true; `rubric_incomplete` when
  `mark_done` is set and a subtask that is not done yet has open criteria;
  `parent_busy` while the parent's agent is mid-turn, waiting at a dialog, or
  still starting ("try again when it settles"); `parent_not_live` when the
  parent has no live agent (stopped, done, failed). The UI then offers a
  follow-up of the parent prefilled with the outcome.
- A send sets `handed_back_at` on each subtask, adds a status line to each
  subtask's latest run, and writes a `subtask.handed_back` timeline event on
  the parent (`subtasks`, `keys`, `seq`, `artifacts`, `resend`, `mark_done`)
  and on each subtask (`parent`, `seq`, `resend`). It is a human gate: only a
  human calls it. Delta Agent itself sends only the outcomes of subtasks on
  sub-issues of the parent's issue.

### Templates and task creation

`POST /api/tasks` requires a non-empty `prompt` and an existing `repo_path`
after resolution. Resolution precedence is:

1. an explicit request field,
2. a template field (`template_id`),
3. the settings kept from an archived named agent, on a schedule's or trigger's
   task, a follow-up or an edit (see [Archived named agents](#archived-named-agents)),
4. the configured default (agent kind; a worktree is on).

`worktree` is then cleared unless `[git] worktrees` is on and `repo_path` is a
git checkout with a commit, so a task in any other folder runs in place rather
than failing its start. A template created without `worktree` has it
on; one with it off declines worktrees for its tasks.

A template fills `title`/`prompt`/`repo_path`/`agent_kind`/`worktree`; kept settings
fill only `repo_path`/`agent_kind`/`worktree`.

`agent_model` and `agent_effort` follow the same order with one rule: a
template's or kept settings' values only apply when its `agent_kind` is the task's
resolved kind, since a model id belongs to one agent. A request field that is
absent inherits; an explicit `""` means the agent CLI's own default (its config
file), so "Default" in a form overrides a template's model. Model and effort
resolve independently. When neither the request, the template nor kept settings
name a model, the task takes its agent account's `default_model`, provided
its kind is that account's `default_agent_kind`; `default_effort` applies only
to a task that ends up on that same model. The account is the resolved Claude
account for claude, and for opencode with a named `agent_account`; otherwise
opencode takes OpenCode Go's. A schedule or trigger stores the result when it
is created or its kind changes, so a later change of the account's default does
not reach it. A subtask keeps its parent's model and effort. Templates and schedules reject
`agent_model`/`agent_effort` without `agent_kind`, and a PATCH that changes
`agent_kind` without naming new values clears them. A custom agent takes
a model over ACP or with `model_flag`, an effort with `effort_flag`, and rejects
them otherwise.
Validation: a model is a [family](#model-families) or an id matching
`[A-Za-z0-9][A-Za-z0-9._:/@+=\[\]-]{0,159}`,
opencode ids must be `opencode-go/<model>`, `mistral/<model>`,
`google/<model>`, `openai/<model>` or `claude-agent/<model>` (OpenCode Go,
Mistral, Google, OpenAI and Claude Agent only; other providers configured in
opencode, `google-vertex` among them, are rejected), claude and codex also take
`opencode-go/<model>` (OpenCode Go's model, run on the key Delta Agent holds),
claude effort, and an opencode `claude-agent/<model>` one, is one of
`low|medium|high|xhigh|max`, `agy` effort is one of
`none|low|medium|high|xhigh|max`, and other efforts match
`[a-z0-9][a-z0-9_-]{0,31}`. An `agy` model id is free text (any id the CLI
accepts).

How each agent receives them at launch:

| Agent | Model | Effort |
|---|---|---|
| claude | `--model <m>` (aliases like `opus`, `opus[1m]` work) | `--effort <e>` |
| codex | `-m <m>` | `-c model_reasoning_effort="<e>"` |
| agy | `--model <m>` | `--effort <e>` |
| claude or codex, `opencode-go/<m>` | claude: `--model <m>` with OpenCode Go's Anthropic endpoint and the held key in its environment (`ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_DEFAULT_*_MODEL` and `CLAUDE_CODE_SUBAGENT_MODEL` = `<m>`; `CLAUDE_CODE_OAUTH_TOKEN` and `ANTHROPIC_API_KEY` blank; `apiKeyHelper: ""` in `--settings`). codex: `-c model_provider="platform-opencode-go" -c model_providers.platform-opencode-go={name, base_url, env_key="DELTA_AGENT_OPENCODE_GO_KEY", wire_api="responses"} -m <m>`, plus `-c model_context_window=<n>` from Go's list. Without a held key the start fails (`sign-in: …`). | as above |
| opencode | The TUI has no model flag. Delta Agent creates the session first through `opencode api session.create` with `{model: {providerID, id, variant}, location}`, then starts the TUI with `--session <id>`. Without a model the session gets `opencode api model.default` for the task's directory, named as `location[directory]` (`opencode api` ignores its working directory and would answer for its service's default location), so the project's `opencode.json` decides; while Delta Agent holds a provider key for OpenCode, a private server with that provider's variable set to a placeholder answers instead of the background service, which does not have the key; an answer or session for another location is refused. The model menu (`GET /api/agents/opencode/models?project=<id>`) uses the project's directory for its default model and the agents' home for suggestions. | variant |

A resumed claude/codex/agy run repeats the flags; a resumed opencode run
reopens its session, which keeps its model. If the opencode session cannot be
created, the
start fails (`select model: …`) rather than silently running another model. An unknown template
is `400 invalid_input`. Template `name` and
`prompt` are required; `agent_kind`, when set, must be enabled.

A claude task also carries an account, and so does an opencode task on a
`claude-agent/<model>` model, whose Claude Code reads the same environment
(see [Claude Agent](#claude-agent-in-opencode)). The resolved account directory is stored
on the task and, for an added account, passed to herdr as `CLAUDE_CONFIG_DIR` on
`workspace.create`, so the agent reads that account's credentials, settings and
transcripts. The default account (`~/.claude`) gets no `CLAUDE_CONFIG_DIR`: with
it set, Claude Code reads `$CLAUDE_CONFIG_DIR/.claude.json` instead of
`~/.claude.json` and loses the user's MCP servers and folder trust. Only when
the server itself runs with `CLAUDE_CONFIG_DIR` naming `~/.claude` is that value
passed through. The transcript tailer looks under `<config_dir>/projects`. The account is resolved
once, at creation:

1. An explicit task `agent_account` wins. At task level, absence inherits;
   `""` or `"default"` pins the default account even when a template, kept
   settings or a parent names another one.
2. Otherwise the first same-kind template or kept layer with a pin wins,
   template before kept settings. On these two layer types, absent or `""` means no
   pin and defers to the next source; `"default"` is an explicit Default pin,
   so it overrides a named account in a lower layer; a named id pins that
   account.
3. Otherwise a same-kind parent (a follow-up) passes on its account. A subtask
   always takes its parent's account explicitly (see Subtasks).
4. Otherwise the default account.

Template and kept pins use a tri-state representation: `NULL`/empty stores no
pin, the literal `"default"` stores an explicit Default pin, and a named id
stores that account. Responses and JSON exports omit an unset pin and return
`"default"` for an explicit Default pin. Existing empty rows keep deferring;
no migration is needed. A task stores its resolved account id (empty for the
default account) and config directory, so removing an account never changes
existing tasks. A config-less added account stores an empty config directory:
its runs start without `CLAUDE_CONFIG_DIR` like Default and require a sign-in
Delta Agent holds, and its existing tasks cannot start after the account is
removed because the held sign-in is removed with it.

After resolving the task account, a task on no Claude account (another kind,
or opencode on another provider's model) rejects a non-empty explicit
`agent_account` with `400 invalid_input` (an inherited pin is dropped), and an unknown account id is also
rejected. The check runs on the resolved value, so a template or kept pin
whose named account was removed refuses new tasks with `400 invalid_input`
(`Claude account <id>`) instead of falling back to the default account; an
explicit `agent_account` on the request still works.

Task creation and templates no longer offer automatic account
failover. The legacy `account_failover` request fields are ignored and the old
stored columns on tasks, templates and profiles are not read. A task that hits
a plan usage limit is marked `usage_limited` and a person can switch it
manually (see [Switching after a usage limit](#switching-after-a-usage-limit)).

Schedules and triggers have no `agent_account` field of their own: they reach
it through the template they name or their kept settings, at each run, so a changed
template pin applies to the next run. A run whose inherited named
account was removed fails like any task creation: a due schedule records
`schedule.failed` and moves on, run-now and a trigger fire answer `400
invalid_input` (the fire also records `trigger.failed`).

On a template, a non-empty `agent_account` requires
`agent_kind: "claude"`, or `"opencode"` with a `claude-agent/<model>` model
(`400 invalid_input` otherwise). `"default"` is a valid explicit pin; a named id must exist. On
PATCH, `agent_account: ""` clears the pin and restores deferral, while an
omitted field preserves it. An update that moves `agent_kind` off claude
without naming a replacement clears the pin, as does one whose model moves it
off a Claude account. Creates revalidate the account,
and updates revalidate it when they name `agent_account` or change
`agent_kind`. Unrelated updates such as a rename may
preserve a stale named pin, but new tasks still refuse it until the pin is
changed or cleared.

`repo_path` is expanded (`~`) but its existence is checked only when a task is
created from the template.

**Run environment.** Every run, whatever the agent kind, receives the Delta Agent
API coordinates on `workspace.create` so the agent can use this API through the
`delta-agent-automation-protocol` built-in skill:

| Variable | Value |
|---|---|
| `DELTA_AGENT_URL` | `http://` + `[server] addr` (a wildcard bind becomes `127.0.0.1`), no trailing slash; in a task container with a gateway, `http://127.0.0.1:28789` (see [Container gateway](#container-gateway)) |
| `DELTA_AGENT_PROJECT_ID` | the task's project; omitted for an unfiled task. Agents send it as `X-Platform-Project` |
| `DELTA_AGENT_TASK_ID` | the task id |
| `DELTA_AGENT_TOKEN` | the run's own token (`plt_run_…`), always set. Agents send it as `Authorization: Bearer` |

The token is not the operator's: each run gets a fresh random token, scoped to
its task, and the server refuses it the human gates (see
[Run tokens](#run-tokens)). The agent still runs as the same OS user that can
read the config file, so this enforces policy against a confused or misled
agent, not a sandbox against a hostile one. With remote herdr
(experimental) `DELTA_AGENT_URL` names this machine's loopback and is not
reachable from the remote pane.

#### Model families

`agent_model` may name a family instead of a version,
wherever it is stored or sent: `<family>,newest`, with the provider prefix its
models have (`claude-opus,newest`, `gpt-sol,newest`,
`opencode-go/glm,newest`). No model id holds a comma, so the two cannot be
confused; an alias such as `opus` stays that alias. The choice is stored as it
is, and each start of a new agent session turns it into the newest version
the task's kind and account offer on the machine it runs on. That id goes to
the CLI and is `Run.agent_model`; `Run.agent_model_choice` keeps the family. A
resumed session keeps the version it ran with. A family with no version there,
or whose newest version does not take the chosen `agent_effort`, fails the
start (`select model: …`); it never becomes another family. On the timeline
`model` is always the exact id or alias, and a family is `model_choice`:
`task.created` and `subtask.created` have one or the other, `run.starting`
both. A family is refused (`400 invalid_input`) for a custom agent kind and
for a provider the kind cannot run. The rules are in
[docs/runtime-model.md](../runtime-model.md#model-families).

#### Container gateway

With `[container]` on and `network = "full"` or `"allowlist"`, a task
container reaches this API through its run's gateway, not the main listener:
an HTTP server on a Unix socket mounted into the container, which a relay on
the container's loopback forwards to. Under an engine that runs containers in
a VM (Docker Desktop, a Podman machine) the socket is served by a relay
container in a volume and forwarded to the gateway on a port of this
machine's `127.0.0.1`; that port answers exactly as the socket does. `DELTA_AGENT_URL` is
`http://127.0.0.1:28789` there. The gateway is the same API with these
differences:

- Only paths under `/api/` are served (`404 not_found` otherwise).
- The operator's token (`Authorization`, `X-Platform-Token`) and the
  `platform_token` cookie are dropped from every request; only a run token
  goes on. A caller here is always the task's agent, with the run token's
  limits (`403 human_gate`, own-task secrets, `403 question_reads_only`).
- Every path but `GET /api/health` needs a live run token of the container's
  own task: none, an unknown or ended one → `401 unauthorized`; another
  task's → `403 task_scope`.

On `allowlist` the same socket is the container's HTTP proxy (`HTTP_PROXY`,
`HTTPS_PROXY` and `ALL_PROXY` name it; `NO_PROXY` exempts the gateway). A
`CONNECT host:port` or an absolute-form `http://` request is passed on only
to a host the policy allows: the agent's model API and `[container] allow`,
ports 80 and 443 unless an entry names one. Anything else, and any name that
resolves to this machine, a link-local or a multicast address, is answered
`403` with `X-Platform-Egress: blocked` and a plain-text reason; an allowed
name that does not resolve answers `502`. Each refused host and port is
recorded once per run as a `container.egress_blocked` timeline event
(`host`, `port`, `reason`) and a status message. On `full` the gateway is no
proxy (`403` to a proxy request): the container reaches the internet itself.

Every task in a project also gets a short `## Delta Agent API` context section
pointing at `.delta-agent-artifacts/skills/delta-agent-automation-protocol.md`, which
is written with the artifact guides at run start. Archiving that skill removes
both.

`POST /api/tasks/{id}/followup` creates a child task with `parent_id` set to the
parent, inherits the parent's `repo_path`, `agent_kind`, `agent_model`,
`agent_effort`, `permission_mode` (held to the agent's own with a run token),
`worktree` intent and what it kept of an archived named agent, and defaults
`depends_on` to the parent. It autostarts, which means
it is queued until the parent reaches `done`. The child prompt is the follow-up
text; its context is composed with those kept settings when there are any.
The response is the child `TaskView` (201). `GET /api/tasks/{id}` returns the
parent's `children` ids. `children` lists follow-ups only; tasks an agent
delegated are listed in `subtasks`.

### Permission modes

A task's agent runs in one named **permission mode**, stored on the task
(`permission_mode`) and on each run it launches. Delta Agent maps the mode onto
the agent CLI's own flags and configuration at launch, and the CLI enforces
it; `GET /api/permission-modes` returns the exact mapping, which
`internal/orchestrator/permissions.go` documents and its tests pin.

| Mode | What the agent may do |
| --- | --- |
| `cli` | Delta Agent adds nothing: the CLI's own configuration decides (the behaviour before migration 0053). |
| `read_only` | Read and run read-only commands; no edits; never asks. |
| `ask` | Stops for a person before every edit or command. |
| `edit` | Edits in the working folder without asking; asks before commands. |
| `sandbox` | Edits in the working folder and runs commands in the CLI's sandbox (no network, nothing outside the folder) without asking. |
| `full` | Everything, without asking. |

In a project that runs in the sandbox there are four: `read_only`, `ask`,
`sandbox` (named **Unattended**) and `full`; `edit` and `cli` stand for `ask`,
and what follows does not apply (see Project sandbox).

The CLI's own allow and deny rules still apply on top of a mode. Custom
agents always run in `cli`; naming another mode for one is `400
invalid_input`. An unknown mode is `400 invalid_input` everywhere.

What each built-in CLI gets for a mode is on `GET /api/permission-modes`:
Claude Code uses `--permission-mode` (with its Bash sandbox in Sandboxed),
Codex uses `-s`/`-a` (no network in Sandboxed), OpenCode uses permission
rules in `OPENCODE_CONFIG_CONTENT`, and Antigravity CLI uses `--mode` with a
`--settings <json>` object — Read only: `--mode plan` plus deny rules for
file writes, commands, web and MCP; Ask first: empty `agentMode`,
`toolPermission: "request-review"` and the ask rule `write_file(*)`; Auto-edit: `--mode accept-edits` and
`request-review`; Sandboxed: `--sandbox --mode auto`, `enableTerminalSandbox`,
`toolPermission: "proceed-in-sandbox"`, and web/MCP deny rules; Full auto:
`--dangerously-skip-permissions --mode auto`, `enableTerminalSandbox: false`
and `toolPermission: "always-proceed"`. The CLI takes a rule list in
`--settings` in place of the same list in its `settings.json`, so a start adds
the person's own rules of that list (`keepAgyRules`; the catalogue shows the
mode's alone). Delta Agent starts every Antigravity CLI run except one in Ask
first with `--mode auto` in `launchArgs` (before the mode flags;
`runPermissionLaunch` drops the duplicate `--mode auto` for Sandboxed and Full
auto, while Read only's `--mode plan` and Auto-edit's `--mode accept-edits`
still follow it). The `container` sandbox options
apply only to Claude in Sandboxed and Codex in every mode but Full auto;
Antigravity CLI has no `container` entry (`cliSandboxed` is false for it).

**Task resolution** (`POST /api/tasks`, a bake-off, a follow-up, a subtask):
the explicit `permission_mode` (`""` or absent inherits) > the template's >
kept settings' > the parent's (`parent_id`) > for an agent's request, its own
task's mode > the project's default: `unattended_permission_mode` when the
task comes from a schedule or trigger, else `permission_mode` > `cli`.
`PATCH /api/tasks/{id}` may change it while the task is queued; a task whose
agent kind changes to a custom agent drops to `cli`.

**Schedules and triggers** store their resolved mode; each task they start
runs in it. On create, and on PATCH with `permission_mode: ""`, it resolves
as template > kept settings > the project's `unattended_permission_mode`; a PATCH
without the field keeps it. New projects default unattended work to
`sandbox`, which never stops on a dialog nobody watches. Migration 0053 pins
existing schedules and triggers to `cli`, so they keep running as before.

**Agents cannot raise their own mode.** With a run token, ranking `read_only`
= `ask` < `edit` < `sandbox` < `full` (`cli` counts as anything below `full`):
- an explicit `permission_mode` above the agent's own task's is `403
  human_gate`, on `POST /api/tasks`, `PATCH /api/tasks/{id}`, bake-offs,
  templates, schedules and triggers; an inherited one is lowered to
  the agent's own;
- `PATCH` of a template, schedule or trigger whose stored mode is
  above the agent's own is `403 human_gate` (templates are
  also held to the whole project, below), and so is `POST
  /api/triggers/{id}/rotate` on such a trigger (its secret starts tasks) and
  any `PATCH /api/tasks/{id}` but a rename of a queued task that runs above
  it;
- a `PATCH /api/tasks/{id}` that gives a queued task more freedom than it has
  is `403 human_gate` unless the agent's own task created it, also when the new
  mode is not above the agent's own;
- `POST /api/tasks/{id}/messages` to a live task whose run's mode is above
  the agent's own is `403 human_gate`, and nothing is typed: the message
  would be that agent's next instruction, carried out with autonomy the
  sender lacks. A run recorded without a mode counts as `cli`, so a
  Sandboxed agent cannot message a `cli` task either. Holding such a message
  for the human is not offered; the agent tells the human, who sends it;
- `POST`, `PATCH` and `DELETE` on `/api/skills` and `/api/memories` are `403
  human_gate` when the text, before or after the write, reaches later tasks
  without their naming it and anything the project configures runs above
  the agent's own mode. Text reaches later tasks when it is a
  skill or memory that kept settings or an archived named agent name (also after
  a person moved the memory), one of
  Delta Agent's guides (`delta-agent-automation-protocol`,
  `delta-agent-work-tracking`, `delta-agent-artifacts` and the six `artifact-*`
  guides, which every run is given), a skill `group` the project does not
  list yet (the learning capture section of tasks with kept settings lists
  them), a global memory that
  is pinned or has `importance` >= 4, or any `scope=profile` or `scope=repo`
  memory; an archived row reaches nothing. What the project configures is
  its `permission_mode` (default `cli`) and `unattended_permission_mode`
  (default `sandbox`) and the stored mode of every
  template that sets one and of every schedule and trigger, paused or
  disabled ones included. A task snapshots its context when it is created,
  but the tasks started later take whatever the project configures, so no narrower set
  than the whole project is safe. Removing or archiving such a row is held
  like changing it. Writes that reach nothing stay open (a skill nothing keeps
  in a listed group, a global memory that is neither pinned nor important),
  and so does every write by an agent in `full`. The refusal names what runs
  above; the agent proposes the text in a `delta-agent:learnings` block, which
  the human accepts, or tells the human what to change. Not covered: a row a
  request names explicitly (`skill_ids`, `memory_ids`, `/name` in a
  message), which is the requester's pick, and a mode the human gives one
  task explicitly above everything the project configures;
- templates are held the same way: `PATCH` and `DELETE /api/templates` are `403
  human_gate` while anything the project configures (as above) runs above the
  agent's own mode, whatever mode the template itself stores. A template gives
  its prompt (when a task brings none) and settings to the tasks started from
  it, at a mode its own beats. Checking only the row's own mode let a Sandboxed
  agent rewrite the instructions a Full auto schedule's tasks act on. A write
  that changes nothing passes, and so does `POST /api/templates`: no task takes
  a new template until someone names it, which is their pick. The refusal names
  what runs above; the agent tells the human what to change. In a project whose
  `permission_mode` is the default `cli`, an agent below `cli` (`read_only` up
  to `sandbox`) edits no template;
- project defaults are already a human gate (`PATCH /api/projects/{id}`).

The run's `run.starting` timeline event and the task's `task.created` (and a
subtask's `subtask.created`) carry `permission`; a run in any mode other than
`cli` adds a status line to the conversation naming the mode.

### Archived named agents

Work had agents of its own, named agents (*profiles* here). Migration 0118
archived them all and deleted nothing. Agents are now made in Agent mode
(`/api/thread-agents`).

| Request | Answer |
| --- | --- |
| A non-empty `profile_id` on `POST /api/tasks`, a bake-off, an issue start, a schedule or a trigger; naming another agent on `PATCH /api/tasks/{id}` | `400 invalid_input`, with what to use instead |
| `assignee` with a named agent's id | `400 invalid_input` |
| `POST`, `PATCH` and `DELETE /api/profiles`; starting or applying a project setup | `400 invalid_input` |
| `GET /api/profiles` (`include_archived=true`), one profile, its work and stats; `profile_id` as a filter on tasks, memories and learnings | works as before |
| `GET /api/archived-agents` | how many were archived, how many schedules and triggers kept settings, how many wait for a person |

**Kept settings.** A schedule or trigger that used an agent has its settings as
`kept_settings`; each task it starts carries them as `context_inputs.kept` and
has no `profile_id`. They resolve where the agent did: after the request and the
template, before the project. They cannot be changed. `PATCH
{"drop_kept_settings": true}` on a schedule or trigger removes them all; the
agent, model, effort, worktree and permission mode it stores itself stay. On a
queued task, `PATCH {"profile_id": ""}` takes off the archived agent or the
kept settings. A follow-up of an old task keeps a copy of its agent's settings.

**Paused.** A schedule, or a trigger that starts tasks, whose agent was already
archived (`agent_archived`), did not exist (`agent_missing`) or belonged to
another project (`agent_other_project`) was switched off with that
`paused_reason`. `POST /api/schedules/{id}/run` answers `409` while it is set. A
person clears it by switching it on (`enabled: true` or `resume`); a run token
gets `409`.

**Issues.** An issue assigned to a named agent became unassigned, with an
`issue.agent_unassigned` event (`{agent_id, agent_name}`) on its timeline.

**Packs.** An import leaves out a pack's named agents and their own memories
(action `skip` in the preview, a warning in the result) and imports the rest.

### Skills, memories and task context

Skills are reusable methods picked per task; memories are standing facts. Both
are archive-first: `PATCH {"archived":true}` hides them from active lists
and from task context, while existing tasks keep running. `DELETE` is a hard
delete: a schedule or task that kept a deleted one goes on without it. Nothing
cascades into task history.

**Skills from GitHub.** A project can load skills from a GitHub repository.
The server makes a shallow `git clone` (2 minute timeout, at most two at once,
symlinks checked out as plain files, the user's own git credentials for private
repositories) into a temporary folder, reads every `SKILL.md` at or below the
requested folder, and removes the clone. A skill is a folder with `SKILL.md`:
the frontmatter `name` (else the folder name), `description` and optional
`when_to_use` fill those fields and the Markdown body becomes `instructions`.
The other files in the folder are the skill's supporting files (`files`,
`file_bytes`); a file under a nested skill's folder belongs to that skill. A
scan stops at 300 skills; a `SKILL.md` over 512 KiB is skipped.

Import and pull store the supporting files at the pulled commit, in path
order, up to 200 files, 1 MiB per file and 4 MiB per skill; the rest are left
out and counted in `omitted_files`. `Skill.file_count` is how many were kept.
The context of a task using such a skill says where they are, and every run
start writes the skill's current set to
`.delta-agent-artifacts/skill-files/<skill id>/` in the working directory (the
same layout as the repository folder, executable bits kept, files no longer
in the set removed). A library skill named with `/name` in a message gets its
files written the same way.

- `url` accepts `owner/repo`, `github.com/owner/repo`, `https://…(.git)`,
  `git@github.com:owner/repo.git`, `…/tree/<ref>/<folder>` and
  `…/blob/<ref>/<folder>/SKILL.md`. The ref is the first segment after
  `tree`/`blob` (a branch, tag or full commit SHA); the rest is the folder.
  Any other host is `400 invalid_input`.
- `POST /api/skill-sources/scan` writes nothing. It returns `{repo: {owner,
  repo, ref, path}, url, commit_sha, source?, skills: SkillRepoEntry[],
  truncated, skipped}`, where `SkillRepoEntry` is `{path, name, description,
  when_to_use, preview, instructions_chars, files, file_bytes, skill_id?}`; `skill_id`
  marks a folder the project already loaded and `source` is the project's
  existing source for that repository, ref and folder.
- `POST /api/skill-sources` clones again, finds or creates the project's
  `SkillSource` (unique per project, owner and repo case-insensitively, ref
  and folder) and creates one skill per path with `group` `owner/repo`,
  `source_id` and `source_path`. A path loaded before is refreshed in place
  instead. A path with no `SKILL.md` at the latest commit is `400
  invalid_input` and nothing is written. Returns `{source, skills, created,
  updated, omitted_files}`.
- `POST /api/skill-sources/{id}/pull` clones the source's ref again and
  replaces the `name`, `description`, `when_to_use` and `instructions` of every
  skill loaded from it, and its supporting files (a skill whose files alone
  changed counts as updated); `tags`, `group`, `archived` and what keeps them
  stay. Returns `{source, updated, unchanged, missing, available,
  omitted_files}`. A
  skill whose folder is gone upstream is listed in `missing` and left alone;
  folders not loaded yet are listed in `available`.
- A project must be selected (`400 invalid_input` otherwise). A repository the
  credentials cannot read, or a missing ref or folder, is `404 not_found`;
  any other clone failure (network, git missing, timeout) is `502
  fetch_failed`.
- Import and pull are human gates (`403 human_gate` for a run token): they put
  third-party text into task context. Scan and list are open.

`SkillSource` is `{id, project_id, owner, repo, ref, path, url, commit_sha,
created_at, updated_at, pulled_at, skill_count}`. `Skill` carries `source_id`,
`source_path` and `file_count` when it was loaded from one. Skill sources are
exported (`skill_sources`) and deleted with their project; deleting a skill does
not delete its source. Supporting files (`skill_file`) are deleted with their
skill and project; they are in the database backup but not in the JSON export,
since an **Update** fetches them again.

The stored files are readable, never writable, through two routes (the skill
dialog lists them and opens text files in the file viewer):

- `GET /api/skills/{id}/files` returns `{files: SkillFile[]}` in path order,
  where `SkillFile` is `{path, executable, size, sha256}`: `path` relative to
  the skill's folder, no bytes. A skill without files returns `[]`.
- `GET /api/skills/{id}/file?path=` returns one file as `SkillFileView`:
  `SkillFile` plus `{name, media_type, text, content, truncated?}`, the shape
  of a project file without `modified_at`. A UTF-8 file without NUL bytes has
  `text: true` and its content (the first 1 MiB, with `truncated`); anything
  else has `text: false`, empty `content` and its sniffed `media_type`.
  `path` must match a stored path exactly: a missing `path` is `400
  invalid_input`, an unknown skill or path `404 not_found`.

A memory of an archived named agent has `scope: "profile"` and its
`profile_id`. A person can move it to the project or a repository; what kept it
still gets it. `GET /api/profiles/{id}` lists those memories and the agent's
skills in full, `GET /api/profiles` only their ids.

`POST /api/tasks` accepts `skill_ids` and `memory_ids`.
`skill_ids` are rendered
first in request order, followed by the skills of kept settings; memories are
rendered in this order:

1. explicit `memory_ids` (request order),
2. the project's global memories that are pinned or have importance >= 4,
3. the memories of kept settings,
4. the project's `scope=repo` memories for the task's effective `repo_path`.

Another project's global and repo memories never reach a task (a task with
no project still sees every project's). Items are de-duplicated by id. Unknown or archived explicit ids are
`400 invalid_input`; archived kept skills and archived automatic memories
are skipped. Within each group the order is deterministic: pinned, then
importance, then updated time, then id (kept skills use name, id).

The context renders the agent's own sections first (kept role and instructions, delegation note,
definition of done, unattended note, skills, memories, learning capture), then
Delta Agent's (the subtask protocol, work tracking, replies,
network, connections, secrets, the Delta Agent API and Delta Agent artifacts
pointers). A built-in skill whose guide every run writes to `.delta-agent-artifacts/skills/`
(the task and workspace protocols and the API guide always; the work-tracking
guide, Delta Agent artifacts and the artifact type guides while their module is
on) is listed as its description, when to
use it and the guide's path, not its body. A task with the Delta Agent core (see
`platform_core` below) keeps the replies guide, protocols and the artifacts
guide in the core instead; the order and the cap below apply to its context
all the same.

The rendered context is stored once in `task.context`, capped at 16 KiB. Over
the cap, Delta Agent's sections are left out whole (the subtask protocol first, work
tracking last), then the agent's skills are cut short, and only then the end
is cut, on a UTF-8 boundary. A last line
`[context trimmed to fit 16 KiB: left out <sections>; cut Skills short; cut the end]`
(only the parts that apply) says what was taken out; the task's timeline gets a
`task.context_trimmed` event and each fresh run a status line saying the same.
A task rendered before this change may end with `[context truncated]`.
`task.prompt` always remains the user brief. The first agent turn sends:

```
<context>

---

## Projects

A project is a named working directory, and it is the tenant for everything on
the board. The first project created adopts any rows that predate projects
(`task`, `agent_profile`, `skill`, `memory`, `schedule`, `template` all carry a
nullable `project_id`; `task_trigger`, added later, always sets it).

**Scoping.** Every scoped request carries the selected project as the
`X-Platform-Project` header. A `?project_id=` query parameter overrides it, so a
link can pin a scope. An absent scope means "every project" and is only reached
before the first project exists. Scoped reads: `/api/dashboard`, `/api/tasks`,
`/api/queue`, `/api/search`, `/api/profiles`, `/api/archived-agents`,
`/api/skills`, `/api/memories`,
`/api/schedules`, `/api/triggers`, `/api/templates`. Scoped creates take the project from the
same mechanism, so the SPA never repeats it in a body.

**Working directory.** `POST /api/tasks` with a scope and no `repo_path` uses
the project's path. Explicit request > template > kept settings > project path. A
follow-up task inherits its parent's project and checkout.

**Continuing a branch.** `POST /api/tasks` with `start_branch` (a local branch
of the project's repository other than the base), or `start_worktree` (the
path of a worktree on a detached HEAD), creates a task that continues that
work instead of branching its own. The repository is the one on the task's
machine: with `runner_id` a runner's (a Branches row's `runner_id` and
`path`, see Remote runners), checked and checked out there. It needs a project and `[git] worktrees`
(400 otherwise) and always runs in a worktree: its first start reuses the
worktree that has the branch checked out then, or checks the existing branch
out into the task's own worktree (never creating or moving the branch). The
run's base branch is the repository's default branch and its base commit the
branch's merge base with it, so the task's diff covers all unmerged work. A
branch missing (400), checked out in the main checkout, with a missing worktree
folder, or held by any task that is not `done` (queued ones included) is
refused with 409. Until its first run records the checkout, the task is listed
on the branch in `GET /api/branches` (with an empty `run_id`). A reused
worktree is never removed by a failed or cancelled start.

**Modules.** `POST /api/projects` and `PATCH /api/projects/{id}` accept
`modules`, an object of module key to `true` or `false` that replaces the
project's switches as a whole (`{}` clears them; an unknown key is `400
invalid_input`). A key the object leaves out follows the global
`modules.enabled`. Every project response carries `enabled_modules`, the
effective set. A change publishes `settings.updated`, because what the rail
shows changes with it. See [Modules](#modules).

**Claude scratchpad cleanup.** `POST /api/projects` and `PATCH
/api/projects/{id}` accept `cleanup_claude_scratchpads` (boolean, default `true`).
When enabled, marking a task `done` and retention pruning a terminal task remove
each Claude run's `/tmp/claude-<uid>/<project-slug>/<session-id>/` directory, but
only when no process inspected through `/proc` still names or uses it and no
project source file contains its literal path. Visible argv is checked for every
user; deeper same-user inspection covers environment, cwd/root/exe, open files
and mappings. A permission-refused same-user process is ignored only when its
`/proc/<pid>/stat` start predates that session's first run and its readable argv
has no match; otherwise unreadable process state fails closed. The project scan
streams text with an 8 KiB NUL sniff and fails closed above 20,000 text files or
64 MiB of scanned text. Files detected as binary by the NUL sniff do not consume
those budgets, and large text files have no separate per-file cutoff. Post-done
cleanup runs only while the task is still `done` with no starting/active run. A
failed or incomplete safety check keeps the directory and records the refusal
on the timeline. Set the field to `false` for projects whose external scripts use a
scratchpad as a persistent render/output folder. Codex and OpenCode scratch
directories are not touched. With `[agent_user]` set, a session missing from the
server's own tree is cleaned in `/tmp/claude-<agent uid>/…` by the same checks
run as the agent user; `path` then names that tree, and a failure to reach the
agent (sudo, binary access) is an `error` row.

Each cleaned, live/in-use or error result writes a `scratchpad.cleanup` timeline
row with `{trigger, status, run, session, task, path?, bytes_freed?,
processes?, error?}`. `trigger` is `done` or `retention`; `status` is `cleaned`,
`in_use` or `error`; `bytes_freed` is present only for `cleaned`, `processes` for
`in_use`, and `error` for `error`. Done rows carry the task and run ids; retention
rows have no task id because the task was deleted, but retain the original run
id. The payload always includes both original ids. `missing` and `unsupported`
are silent no-ops. This is timeline audit, not an SSE event or a failed `done`
response. Retention writes
`task.deleted` first, then attempts cleanup with a cancellation-aware 30 s
budget; once its context is cancelled, cleanup is skipped.

**Import.** `GET /api/projects/{id}/importable` lists the skills of every other
project. `POST /api/projects/{id}/import` copies them, deduplicated by name in
the target. Named agents are not copied: any `profile_ids` come back in
`skipped`.

**Delete.** A project that still owns tasks cannot be deleted (`409
illegal_transition`): work history outlives the project view. Otherwise the
project, its archived named agents, skills, memories, schedules and templates are removed.

**Directory browser.** `GET /api/fs?path=` lists directories only, one level at
a time, for the working-directory picker. `~` is expanded, relative paths are
rejected, unreadable entries are skipped and the response marks whether the
folder is a git checkout. It is a local-machine endpoint: with a token
configured it is protected like every other API call, and without one it is
reachable from whoever can reach the server. With `runner_id` it lists the
folders of that connected runner instead (`~` and an empty `path` are the
runner's home; at most 500 entries, `truncated` when there were more), for
a project that lives only on runners and for the folder a task moves to
(Move to another machine); see Remote runners.

**Project files.** The file pane reads the project's working directory through
three read-only endpoints, and shows and switches its branch through a fourth. `path` is slash-separated and relative to the project
root (`""` or absent is the root); an absolute path, a `..` segment or a NUL
byte is `400 invalid_input`. Every read goes through `os.Root`, so a symbolic
link resolves only while its target stays inside the root. For a project on
a remote runner the three reads run there, on its checkout (`runner_path`,
else `path`), with the same answers; `409 runner_offline` while the runner
is not connected. `checkout`, `pull` and `fetch` act on that same checkout
there, and the checkout names it (`runner_id`, `runner`); a runner
of an older build answers them `409 runner_unsupported`.

- `GET /api/projects/{id}/tree?path=` lists one folder, one level deep. Folders
  sort before files, then by name without case. `.git` is never listed, nor
  are links that escape the root or dangle, sockets, pipes and devices; an
  in-project link lists as its target's kind. `hidden` marks dot-entries.
  Listings are capped at 2000 entries (`truncated: true`).
- Secret-looking files are kept from anyone whose role in the project is
  below `operator`: `.env` and `.env.*` (but not `.env.example`,
  `.sample`, `.template`, `.dist` or `.defaults`), `.envrc`, `.netrc`,
  `.npmrc`, `.pypirc`, `.pgpass`, `.git-credentials`, `.htpasswd`,
  `.dockercfg`, SSH private keys (`id_rsa`, `id_ed25519`, …),
  `credentials`/`credentials.json`, `secrets.json|yaml|yml|toml`, files
  ending `.env`, `.pem`, `.key`, `.p12`, `.pfx`, `.jks`, `.keystore`, `.p8`,
  `.ppk`, `.kdbx` or `.tfvars`, and anything under `.ssh` or `.gnupg`
  (`projectfs.SecretLooking`). The tree leaves them out and counts them in
  `hidden_secrets`, the git status leaves them out, and reading one is
  `403 secret_file`. The match is by name only, so it is a guard against an
  accidental read, not a promise that no secret is left in a viewer's sight.
- `GET /api/projects/{id}/file?path=` reads one regular file. It is text when
  the first 8 KiB hold no NUL byte and the content is valid UTF-8; then
  `text: true` and `content` holds at most the first 1 MiB (`truncated: true`
  past that, cut on a rune boundary). Anything else returns `200` with
  `text: false`, empty `content` and the sniffed or extension-derived
  `media_type` (for example `audio/mpeg`), so the viewer can say why it does
  not open. Markdown files report `text/markdown`.
- `GET /api/projects/{id}/git-status` reports the git state of the project
  folder for the tree's colours. A folder outside a git work tree (or a
  machine without git) answers `200` with `git: false` and no entries.
  Otherwise `entries` lists every changed, untracked or ignored path under the
  project folder, relative to it, with `status` one of `modified`, `added`,
  `deleted`, `renamed`, `untracked`, `ignored`, `conflicted`; clean tracked
  files are not listed. An untracked or ignored folder is listed once, as the
  folder, and covers everything below it. Paths outside the project folder
  (when it is a subfolder of a repository) are left out. The list is capped
  at 5000 entries (`truncated: true`). It runs `git status` with
  `--no-optional-locks`, so it never takes `index.lock` from an agent working
  in the same checkout.
  `branch` is the checked-out branch (absent when HEAD is detached, which
  sets `detached: true`) and `head` the commit HEAD points at (absent before
  the first commit); both come from the same `git status --branch` run.
- `GET /api/projects/{id}/checkout` reports the git work tree that holds the
  project folder, for the file pane's branch switcher:

  ```json
  {
    "git": true,
    "path": "/home/me/src/shop",
    "branch": "main",
    "head": "4f1c9a2e…",
    "dirty": true,
    "branches": [
      {"name": "main", "head": "4f1c9a2e…", "subject": "Merge …", "committed_at": "2026-11-26T19:40:00Z"},
      {"name": "fix-login-ab12cd", "head": "…", "checked_out_at": "/home/me/.local/share/delta-agent/worktrees/…"}
    ],
    "busy": [{"id": "tsk_…", "title": "Fix the login bug", "status": "running", "run_id": "run_…", "isolated": false}]
  }
  ```

  `path` is the work tree's top level (the project folder or a repository
  above it). `branches` lists every local branch, the most recent commit
  first and the checked-out one included, capped at 500 (`truncated: true`);
  `checked_out_at` names another worktree that has the branch checked out,
  which git will not check out a second time. `dirty` reports uncommitted
  changes to tracked files. `busy` lists the active tasks, from every
  project, working in this work tree on the same machine (a task on another
  runner, or on this server for a runner's checkout, never counts, whatever
  its folder): status `starting`, `running`,
  `needs_input` or `waiting`, and either a shared-checkout task whose folder
  is inside it or a worktree task whose worktree is this work tree. A task in
  `review` and a task isolated in another worktree are not listed. Outside a
  git work tree the answer is `200` with `git: false`, empty `branches` and
  `busy`. Every read is lock-free (`--no-optional-locks`).
- `POST /api/projects/{id}/checkout` with `{"branch": "feature"}` checks out
  that local branch in the same work tree with `git switch --no-guess` (a
  remote branch is never created locally) and answers with the checkout
  after the switch. It is a human action; switches run one at a time, and a
  shared-checkout task that starts while one runs waits for it to finish
  before its agent starts. While `busy` is not empty it is `409
  checkout_busy`, naming the tasks. Git's own
  refusals change nothing: changes it would overwrite are `409
  worktree_dirty` (naming up to 10 files), a branch checked out in another
  worktree `409 branch_checked_out`, a merge or rebase in progress or another
  git command holding the index `409 illegal_transition`, a missing branch
  `409 illegal_transition` and a project folder outside git `409
  not_a_repository`. An empty `branch` is `400 invalid_input`. Uncommitted
  changes git can carry come along to the new branch. Switching to the
  branch already checked out changes nothing.
- `POST /api/projects/{id}/pull` (no body) brings the checked-out branch up
  to date with its upstream, for the pull button beside the branch switcher.
  It runs `git fetch <remote>` (skipped for a local upstream, `.`) and then
  fast-forwards with `git merge --ff-only`; it never makes a merge commit or
  rebases. It is a human action with the same busy guard as a switch (`409
  checkout_busy`); the fetch runs before the switch lock is taken, so a slow
  remote never holds back a task start, and the busy check is repeated under
  the lock before the work tree moves. git runs with
  `GIT_TERMINAL_PROMPT=0`, so a remote that needs credentials git cannot find
  fails rather than waits. It answers:

  ```json
  {"branch": "main", "upstream": "origin/main", "from": "4f1c9a2e…", "to": "9b0d3e7a…",
   "commits": 3, "checkout": {"git": true, "branch": "main", "…": "…"}}
  ```

  `from == to` and `commits: 0` when the branch was already up to date (or
  ahead of its upstream). A branch without tracking configuration (a
  repository made with `git init` whose remote was added later) uses its
  remote's branch of the same name when that remote-tracking branch exists
  as of the last fetch: the remote is the branch's own
  `branch.<name>.remote`, else `origin`, else the only remote, the same
  fallback as opening a pull request. Nothing is written to the
  repository's configuration. A configured upstream always wins, and one
  whose remote-tracking branch is missing is not swapped for a namesake. A
  detached HEAD, a repository without a remote (or with several and none
  of them `origin`), or a branch that tracks nothing and has no namesake on
  its remote is `409 no_upstream`; a branch that has diverged from its upstream, a merge
  or rebase in progress or another git command holding the index `409
  illegal_transition`; changes the fast-forward would overwrite `409
  worktree_dirty` (naming up to 10 files); a fetch that fails or times out
  (2 minutes) `502 pull_failed`; a folder outside git `409
  not_a_repository`. A refusal moves nothing.
  `GET /api/projects/{id}/git-status` carries `upstream` (such as
  `origin/main`, absent when the branch has none a pull can use) and
  `ahead`/`behind` counts as of the last fetch; `upstream_inferred: true`
  when that upstream is the same-name remote branch described above;
  `remote`, the remote a fetch updates (the upstream's, or for a branch
  without one the remote it would come from; absent for a local upstream
  or without a usable remote); and `fetched_at`, when the repository last
  fetched (FETCH_HEAD's modification time; absent with neither an upstream
  nor a remote, or before any fetch).
- `POST /api/projects/{id}/fetch` (no body) runs `git fetch <remote>` for the
  remote the checked-out branch tracks and answers with the git-status body
  afterwards, so `behind` reflects the remote before anyone pulls. It updates
  remote-tracking refs and objects only, never the work tree, the index or
  the branch, so unlike a pull it is allowed while tasks work in the
  checkout. It is a human action. A local upstream (`.`) needs no fetch and
  just reports the status. A branch without an upstream fetches the remote
  its upstream would come from (git-status `remote`), so a remote added
  without a fetch, or a branch pushed since, shows up as the inferred
  upstream. Concurrent fetches of the same work tree and
  remote (the pane's opt-in auto-fetch in several tabs, a pull) share one
  `git fetch`. A detached HEAD, or no remote to fetch (none, or several
  and none of them `origin`, with no upstream configured), is `409
  no_upstream`; a fetch that fails or times out (2 minutes) `502
  pull_failed`. The file pane's Fetch button calls it; its auto-fetch toggle
  (per project, stored in the browser) calls it while the pane is open and
  the page visible whenever the last fetch is more than 5 minutes old.
- A missing path is `404 not_found`; a folder passed to `file`, a file passed to
  `tree`, an escaping link or an unreadable path is `400 invalid_input`. An
  unknown project is `404 not_found`.

### Insights

`GET /api/projects/{id}/insights?weeks=N` aggregates the project's recorded
history for its Insights page in one read. Nothing is tracked for it: every
number comes from rows the platform already writes (`task`, `run`, `event`,
`message`, `schedule`, `agent_profile`). An unknown project is `404
not_found`.

- **Window.** `weeks` local calendar weeks, ending with the current week
  (default 8, clamped to 1–26; a value that is not an integer means the
  default). Weeks are ISO weeks in the caller's timezone (see [A person's
  timezone](#a-persons-timezone)), else the server's zone, and start Monday
  00:00 there, so a week that crosses a DST change is 167 or 169 hours long.
  `timezone` abbreviates the zone and `timezone_name` names it. Only tasks
  with this `project_id` count; unfiled tasks never do.
- **Agents.** Work is grouped by archived named agent, or by agent kind
  (`kind:<kind>`) for tasks started without one. `agents` names every key once:
  named agents first, by name, then kinds. One that was deleted is
  `deleted: true` and named "Deleted agent".
- **Cost.** The usage of every run that started in a week is attributed to that
  week; only a run's last usage report is stored, so it cannot be split across
  weeks. Usage counters are cumulative per agent session and a resumed run is
  seeded with the previous attempt's totals, so a resumed run counts only its
  increase over the attempt before it (clamped at zero). Claude reports its
  cost when its agent exits, and Delta Agent prices its calls at list price
  until then; Codex and subscription OpenCode usage is priced at list price
  (see `run.usage`). `cost_usd` covers `cost_reported_runs` of `runs`: a free
  model and a model without a list price have none. Input tokens are
  not comparable across kinds (Codex counts cached input in `input_tokens`).
- **Billing.** Every `InsightSpend` splits `cost_usd` by the billing mode of
  each run's account (see Billing per account), with the rule spend limits
  use: the mode the run recorded when it started, else its account's current
  mode, else API key. `api_key_usd` is what spend limits count;
  `subscription_usd` is the list-price value of subscription work. The split
  is taken after the resumed-run deltas, so for any one week, or the whole
  window, the project's figures equal `ProjectSpendBetween` over the same
  span (`ProjectCostStatus.spent_usd` and `subscription_usd` for a month).
- **Waits.** `needs_input` is time held on a prompt the human must answer;
  `review` is time a settled turn waited for the human. Every change through the
  orchestrator's transition path writes a `task.status` event carrying `from`,
  `to` and `run`; insights prefers that measured sequence. History before a
  task's first `task.status`, and tasks without one, keeps the older inference
  from events that imply a state (`agent.status` with its `from`/`to`,
  `turn.settled`, `reconcile.attached`, `agent.needs_setup`, `agent.started`,
  `run.starting`, `dialog.answer`, `task.done`, `task.stopped`, `run.stopped`,
  `run.failed`, `agent.disappeared`, `reconcile.pane_lost`) plus user messages,
  which used to be the only record of a follow-up putting a reviewed task back
  to work. A move the timeline missed is dated by the task's `updated_at`.
  `total_seconds` splits each wait over the weeks it overlaps and counts open
  waits up to now; `count`, `median_seconds` and `p90_seconds` (nearest rank)
  describe the waits that ended in a week, each measured whole. `waiting`
  (background work still running) is not a wait on the human.
- **Context.** The runs that started in the window and have `run.context`.
  `long_runs` peaked above `long_tokens` (200k); `long_cost_usd` is their
  share of `measured_cost_usd`. `runs` lists the runs that stand out (long,
  compacted or with a cache rewrite), costliest first, at most 100, each at
  the cost it added itself.
- **Outcomes.** Tasks created in a week, by their current status: `done`,
  `failed`, `stopped`, and `open` for anything else. `started` counts tasks with
  at least one run, `runs` their runs and `retried` those that needed more than
  one run. Runs per task is `runs / started`.
- **Schedules.** Every schedule of the project, plus a deleted schedule that
  still owns tasks in the window. Only a schedule's `id`, `name` and `enabled`
  are read, so the cadence model can change without touching this endpoint.
  The outcome fields count the tasks it created in the window. `skipped` counts
  `schedule.skipped` and `schedule.missed` events and
  `create_failed` counts `schedule.failed` events in the window; those events
  carry the schedule id in their payload. `last` is the most recent occurrence
  at any time: the current status of its newest task or a skipped or failed
  occurrence, whichever is later.

Migration 0029 adds a partial index on user messages
(`message(run_id, created_at) WHERE role = 'user'`) so the waits read stays
per-task; the whole read takes tens of milliseconds on thousands of tasks.

`GET /api/projects/insights?weeks=N` answers the same window aggregated across
every project, for the All projects dashboard. It is not project-scoped: the
`X-Platform-Project` header and `?project_id=` do not narrow it. The window,
week labels and cost arithmetic are identical to a project's insights
(resumed-run deltas, a run in the week it started, list-price fallback,
the billing split).

- `projects` lists only projects with at least one run that started in the
  window, biggest reported cost first, then output tokens, runs and name. Each
  row carries the project's `id`, `name`, `path` and `archived` as stored now;
  `weeks` is aligned with the response's `weeks`.
- `unfiled` is the same spend for unfiled tasks (`project_id` NULL or empty),
  which no project's insights count. It is absent when none of them ran in the
  window.
- `total` is the sum over those rows and `unfiled`, and `weekly` the aligned
  per-week sums, so the page can draw one total without adding the rows
  itself. Every task counts, as it does for the platform spend limits, so
  `subscription_usd` equals the sum behind `SpendStatus` over the same span,
  and `api_key_usd` that sum without its Agent chats (`chat_spent_*`). The spans differ: weeks here are cut in the server's
  zone, the limits count UTC days and months.
- A project whose row no longer exists keeps its history under its id as the
  name (project deletion is refused while tasks reference it).
- An empty database answers `projects: []`, never null.

Migration 0046 adds a partial index on filed tasks by `updated_at`, so the
cross-project read narrows its window without a project id. Unfiled tasks are
a second, small read on `idx_task_project`.

### A new folder for a project

`new_folder: true` with `POST /api/projects` makes `path` first: a folder that
must not exist yet (409, untouched), with a Git repository on `main` and one
empty commit, so that tasks can work in worktrees. `path` is absolute, starts
with `~/`, or is just a name in the projects root (`[git] projects_root`, made
when missing); any other parent must exist. The folder's name follows the rule
of a clone's. Without git on the server's PATH it is 409, and with a runner or
pool 400: the folder is made on the server. When the project
cannot be created, the folder is removed again.

### Sandbox or host

Every request that creates a project says where its tasks run: `runs_in` is
`"sandbox"` or `"host"`. There is no default. Without it, or with another value, the
answer is 400 `invalid_input` with both values in the message, and nothing is made: no
project, folder or clone. `"sandbox"` is 409 `illegal_transition` where the sandbox cannot start,
with the reason and the fix. `PATCH /api/projects/{id}` refuses the field:
[a move](#project-sandbox) changes it.

`GET /api/projects/places` says beforehand whether the sandbox can start: on this
machine, on `?runner_id=`, or in a pool (`?runner_pool=true&runner_labels=a,b`).

```ts
type PlaceOptions = {
  engine: Check;                // as `delta-agent doctor` says it, with the fix
  blocked: boolean;             // engine.status is "fail": the sandbox cannot be chosen
  agent_user?: string;          // tasks on the host run as this account ([agent_user])
  containers: boolean;          // [container] is on: tasks on the host run in a container too
};
```

A `warn`, such as a runner that is offline, does not block. Every one of these routes
is an admin's with a human gate: a run token gets 403 `human_gate`, and so does an
agent that proposes a project and accepts it itself.

### Cloning a repository

New project › Clone a repository and the setup wizard make a project's folder
from a repository URL. A clone is a job held in memory: `POST
/api/projects/clone` checks everything and answers 202 with the `CloneJob` at
once, the SPA polls `GET /api/projects/clone/jobs/{id}` (every 500 ms) for
git's progress, and once the job is `done` it creates the project from the
job's `path` with `POST /api/projects`, then opens its dashboard. Every clone
route is an admin's and a human gate.

`POST /api/projects/clone` takes `{runs_in, url, branch?, parent?, name?,
connection_id?}`, checks [`runs_in`](#sandbox-or-host) before it clones, and runs `git clone --progress` as the operator into
`<parent>/<name>`, which it creates first (an existing one is 409 and left
untouched):

- `url` must be `https://`, `http://`, `ssh://`, `git://` or
  `user@host:path`; a local path, `file://`, a transport helper (`::`), a
  leading `-`, credentials in an http(s) URL or a password in an ssh URL are
  refused with 400.
- `branch` is checked out instead of the default branch; a name git would
  refuse, or one starting with `-`, is 400.
- `parent` defaults to the projects root, `[git] projects_root` (the home
  folder when unset), which is created when missing; any other `parent` must
  be an existing absolute folder (`~` is expanded). `name` defaults to the
  repository's name.
- `connection_id` names a switched-on connection holding a token for the
  URL's host over https: `GH_TOKEN`, `GITHUB_TOKEN` or
  `GITHUB_PERSONAL_ACCESS_TOKEN` (at `GH_HOST`, else github.com), the bearer
  token of GitHub's MCP server (`api.githubcopilot.com` or `api.github.com`),
  or `GITLAB_TOKEN`, `GL_TOKEN` or `GITLAB_PERSONAL_ACCESS_TOKEN` (at
  `GITLAB_HOST`, `GITLAB_API_URL` or `GITLAB_URI`, else gitlab.com). A
  connection without one, switched off or unreadable, another host's, or an
  URL that is not `https://` is 400; a locked secrets key is 503
  `secrets_locked`. The token reaches git only through a credential helper
  given on the command line, reading it from git's environment and answering
  for that host over https alone (a redirect elsewhere gets nothing); the
  user's own credential helpers are reset for the clone, so no keychain keeps
  it, and it is never in argv, the clone's `.git/config`, a log or the job.
- At most three clones run at once (409 beyond); a clone has 30 minutes.

Git never prompts: `GIT_TERMINAL_PROMPT=0`, no askpass, and the clone runs in
a session of its own without a terminal, so ssh fails instead of asking for a
host key or passphrase. A failed clone removes the folder it made.

`CloneJob` is `{id, url, branch?, path, name, connection?, state, phase,
percent, transfer?, error?, started_at, ended_at?}`: `state` is `running`,
`done`, `failed` or `canceled`; `phase` is `connecting`, `preparing` (the
remote counting and compressing), `receiving`, `resolving` or `checkout`;
`percent` is the phase's (-1 when git gives none); `transfer` is git's own
"1.20 MiB | 2.30 MiB/s" while receiving; `error` is a short reason for a
failed clone, never git's output whole. `connection` names the connection
that signed in. A job stays readable 15 minutes after it ends (then 404), and
none survives a restart: a stopping server cancels its clones, which remove
their folders.

`DELETE /api/projects/clone/jobs/{id}` stops a running clone (its whole
process group) and waits up to 10 s for it to end and remove its folder.

`GET /api/projects/clone/options?url=` answers `{root, credentials, locked?}`:
the projects root, and the connections whose token is for the URL's host
(`[{connection_id, name, template?}]`, by name; empty without a URL or for one
that is not `https://`). Neither a token nor the host a connection stores is
returned. `locked` is set while the secrets key is locked and no token can be
read.

### Project container image

With `[container] enabled`, a project's task agents and checks run in one
image, chosen by `container_image_source` on the project (`POST`/`PATCH
/api/projects`, a human gate like every project setting):

- `auto` (default): the image the repository's
  `.devcontainer/devcontainer.json` (or `.devcontainer.json`, or a single
  `.devcontainer/<name>/devcontainer.json`) names, builds from a Dockerfile,
  or takes from its Docker Compose service (`dockerComposeFile` + `service`:
  that service's image or build only), with its `features` installed and
  Delta Agent's agent layer added; the instance's default image
  (`[container] image`, else the built-in one) when there is none;
- `default`: the instance's default image;
- `image`: `container_image`, with the agent layer added. `container_image`
  is required with it and must be an image reference
  (`[A-Za-z0-9][A-Za-z0-9._/:@-]*`); another source keeps the stored value.

An unknown source, a missing image or one that is not a reference is
`400 invalid_input`. A devcontainer that cannot be used (invalid JSON or
YAML, a Dockerfile, context or compose file outside the project, a path with
a variable, a missing compose service, a feature reference that is not an
OCI reference, an https URL or a `./` folder, a `devcontainer-lock.json` pin
to another feature, or at build time a private feature without a registry
login that reaches the project) fails the project's task starts and checks
with the reason; one Delta Agent cannot build (neither image nor Dockerfile, a compose
service that `extends` another or builds from `dockerfile_inline` or a remote
context) leaves the project on the default image with a note.

`GET /api/projects/{id}/container-image` reports what the saved setting
resolves to. It reads the definition and fingerprints a Dockerfile build's
context (one `git ls-files` run), but builds and downloads nothing; with
isolation on it asks the engine whether the image exists, and once it does,
what its features installed (each question bounded at 15 s).

```ts
type ProjectContainerImage = {
  enabled: boolean;            // [container] enabled; the rest is what would be used
  source: "auto" | "default" | "image";
  image?: string;              // what containers start from; absent with error
  kind?: "builtin" | "configured" | "image" | "devcontainer";
  base?: string;               // the image the agents are added to, or the Dockerfile build's tag
  definition?: string;         // devcontainer.json read, relative to the project (also when not used)
  dockerfile?: string;         // the Dockerfile it builds, relative to the project
  compose_files?: string[];    // a Compose definition's files, relative to the project
  service?: string;            // the compose service the image comes from; no other is started
  features?: ContainerFeature[]; // by reference until built, then as installed (dependencies included)
  notes?: string[];            // what of the definition is not used, or why it is not;
                               // once built, also what its features ask for that is not given
  notes_msg?: ServerMessage[]; // each note worded for the panel; aligned with notes
  error?: string;              // why no image can be decided; tasks fail to start
  status?: "ready" | "missing" | "outdated" | "unknown"; // absent while isolation is off or with error
  status_error?: string;       // the engine's answer when status is unknown
  runtime?: "docker" | "podman";
};

type ContainerFeature = {
  ref: string;          // as the definition (or the feature depending on it) writes it
  id?: string;          // the rest once the image is built
  version?: string;
  resolved?: string;    // the digest reference or URL it was downloaded from
  dependency?: boolean; // installed because another feature depends on it
};
```

`missing` is built (or pulled) when the next task starts; `outdated` is a
project image whose agents came from a built-in image that has since been
rebuilt, and its agent layer is rebuilt at the next start. The run's
`run.starting` event carries `image`, `image_source` (the kind) and, for a
devcontainer, `devcontainer`; `container.image_build` carries `image`,
`source`, `base`, `devcontainer`, `service`, `features` (references), `log`
and `outdated` when set.

### Project sandbox

A project runs its tasks in the `sandbox` or on the `host`. Whoever creates it
chooses (`runs_in`); after that only a move changes it, in both directions:

```ts
type HostNote = { note: string; by?: string; by_id?: string; at: string };
type SandboxChange = {
  kind: "project_default" | "project_unattended" | "template" | "profile" | "schedule"
      | "trigger" | "rule" | "folder_trust" | "agent_notice";
  id?: string; name?: string; agent?: string;
  off?: boolean;                // a paused schedule or trigger, a rule that is off
  from: string; to: string;     // permission modes; "" follows the project
  choose?: boolean;             // an admin has to choose `to`
  effect: string;               // what it means, as a code (SandboxEffect… in internal/model/sandbox_move.go)
  rule_kind?: string; rule_match?: string;
  host?: string;                // what the rule puts on the project's list, or takes off it
  tools?: { connection_id: string; tool: string; fingerprint: string }[]; // what it allows, or no longer does
};
type SandboxPreview = {
  project_id: string; from: "sandbox" | "host"; to: "sandbox" | "host";
  revision: string;             // what the move has to name
  changes: SandboxChange[];
  hosts: string[];              // the project's list after the move
  note?: HostNote;              // on the project now
  restores?: HostNote;          // to the host: the note it had there before
  undoes?: SandboxMove;         // to the host: the move into the sandbox whose values come back
  trust?: { agent: string; path: string; trusted: boolean }[]; // agents that ask about the folder
  claude_warning?: AgentNotice;
  queued: number; live: number; // tasks that follow the project, and that finish as they started
  engine?: Check;               // whether the sandbox can start, as `delta-agent doctor` says it; only to `sandbox`
  blocked: boolean;             // it cannot, and the move is refused
};
type SandboxMoveInput = {
  to: "sandbox" | "host";
  revision: string;
  choices?: { kind: string; id: string; mode: "read_only" | "ask" | "sandbox" | "full" }[]; // one per change with `choose`
  note?: string;                // only to `host`, at most 500 characters; absent = the earlier note comes back, "" = none
  accept_claude_warning?: boolean;
  trust?: string[];             // agents from `trust`
};
type SandboxMove = {            // the record of a move
  id: string; project_id: string;
  from: "" | "sandbox" | "host"; // "": the project was created in `to`
  to: "sandbox" | "host";
  note?: string;
  before?: HostNote;            // the note before it
  changes: SandboxChange[];
  by?: string; by_id?: string; at: string;
  undoes?: string;              // the move it took back
  undone_at?: string;
};
```

- The preview and the move come from one function. The move is one transaction
  and is refused with `409` when `revision` is no longer the current one or the
  sandbox cannot start on the project's machine, and with `400 invalid_input` for a
  missing or unknown choice. A runner that is offline, or a pool, is only a
  warning.
- To `host`, each value the last move into the sandbox changed is restored where it
  still holds what the move wrote. Every other mode stays as it is stored, and its
  change says what it means there (`on_host_read_only`, `on_host_ask`,
  `on_host_unattended`, `on_host_full`).
- From `host` to `host` changes only the note, and is 409 when the note is the same.
- Modes on the host are the six of [Permission modes](#permission-modes); in the
  sandbox `cli` and `edit` mean `ask`. A request can still name them there.
- Old values are still accepted in a request: `outside` and `off` are `host`, `back`
  is the other place, and `reason` is `note`. An answer never has them.
- All three need an admin. An agent gets `403 human_gate`, whatever its token.
- A move publishes `settings.updated` and `queue.updated`.

`PUT /api/projects/{id}/sandbox` changes the project's hosts and limits, which
only an admin can, and never an agent. Running tasks finish the
way they started; queued tasks follow the project when they start. In the sandbox
a start runs in a container, or with `[container]` off in bubblewrap on a Linux
server. It fails where neither works, and on a runner without containers or
without `sandbox-1`, `sandbox-hosts-1` and `git-task-1`, `task-home-1` for a
task with a home of its own, or `agent-home-1` for one with its agent's home. In bubblewrap a direct network fails the start too.

```ts
type SandboxSettings = {
  hosts: string[];              // added to [container] allow; written as allow takes them; at most 200
  cpus?: string;                // "2", "1.5"; absent = the server's
  memory?: string;              // "4G"; absent = the server's
  network?: "direct";           // the engine's own network, no control per host; absent = through the gateway
};
type SandboxView = {            // GET; every member of the project and its agents read it
  enabled: boolean;
  settings: SandboxSettings;    // the project's own
  server: SandboxSettings;      // what the configuration gives
  maximum: { cpus?: string; memory?: string }; // absent = none
  effective: SandboxSettings;   // what a new task gets when nobody changes anything
};
type SandboxInput = {           // `sandbox` of a request that starts or edits a task
  hosts?: string[];             // added to the project's
  only_hosts?: string[];        // no more than these of all the hosts; [] = none
  all_hosts?: true;             // takes only_hosts off again; 400 together with it, 403 human_gate for any agent
  cpus?: string; memory?: string; // in place of the project's; "" = back to them
};
type TaskSandbox = Omit<SandboxInput, "all_hosts"> & { max_cpus?: string; max_memory?: string }; // max_*: what the agent that started it held it down to
```

`POST /api/tasks`, `PATCH /api/tasks/{id}` (queued), `POST
/api/tasks/{id}/followup`, `POST /api/issues/{id}/start` and `POST
/api/bake-offs` take `sandbox: SandboxInput`. In a project without the sandbox
it is `400 invalid_input`, as is a value above the maximum. An agent only
tightens: a host its own task does not reach or a higher limit is `403
human_gate`, and so is a message to, an edit of or a retry of a task that
reaches more than it, and a schedule or trigger set up from a task held below
its project. When a person edits a queued task, an absent `only_hosts` stays, and
the `hosts` they name come on top of it. `cpus` and `memory` take the place of
`max_cpus` and `max_memory`. See [the rules](../runtime-model.md).

`PUT /api/projects/{id}/sandbox/personal` with `{"enabled": true|false}` switches whether
those tasks get a read-only copy of the agent instructions and skills of the
person Delta Agent runs as on that machine. What was left out is on the timeline
as `sandbox.personal_skipped` `{count, files: {path, reason}[]}` (reason `link`,
`sign_in`, `kind` or `size`; the first 20).

`GET /api/agent-notices` lists the agents' own one-time warnings that an admin
can accept for the whole server; the only one is `claude_skip_permissions`.
Accepting one that is accepted already keeps who did it first.

```ts
type AgentNotice = {
  id: "claude_skip_permissions";
  agent: string;
  accepted_by?: string;    // a name; absent = not accepted
  accepted_by_id?: string;
  accepted_at?: string;
};
```

```ts
type SandboxRule = { want: string; now: string }; // what the mode asks for, and what holds for this run; they differ = not enforced yet
type SandboxRecipe = {
  version: number;              // 1; 0 = the stored recipe cannot be read
  mode: PermissionMode;         // the column it follows: read_only | ask | sandbox | full
  task_mode?: PermissionMode;   // the task's own mode where that is another (cli and edit follow ask)
  mounts: {
    part: "workspace" | "git" | "artifacts" | "home" | "temp" | "sign_in" | "personal";
    access: "read" | "write";
    shared?: "repository" | "agent" | "tasks"; // absent = the task's own; agent = the tasks of the same agent
  }[];
  hosts: { model: string[]; list: string[]; own_model?: string[]; other: SandboxRule }; // other: refuse | ask | public | any; own_model: those of model from [container] model_addresses
  commits: SandboxRule;         // none | own_branch | any_branch
  push: SandboxRule;            // none | ask | own_branch | agent
  api: SandboxRule;             // read | task
  ask_secrets: SandboxRule;     // secrets set to "always ask": none | ask | refuse
  tools: SandboxRule;           // connection tools: read | allowed_ask | allowed | all_but_ask | agent
  web_search?: SandboxRule;     // the search the agent runs at its provider, past the hosts: none | provider; now agent = switched off by a setting of the agent's own program; absent = the agent has none, or an older run
  credentials: { kind: "sign_in" | "run_token" | "connection" | "service"; name?: string }[]; // names, never values; service = an MCP connection, whose token is not in the sandbox
  limits: { cpus?: string; memory_max?: string; memory_high?: string; swap_max?: string };
  network?: "direct";           // no control per host; absent = through the gateway
  from?: {                      // server | project | task | maximum | agent; absent on older runs
    hosts?: Record<string, string>; cpus?: string; memory?: string;
  };
};
```

`agent` as `now` means that nothing outside the agent's own program holds the
rule. A `git` mount without `shared` is a Git folder of the task's own; runs from
before that have `shared: "repository"` with `commits.now: "any_branch"`.

The task's timeline then has `commits.taken` (`branch`, `from`, `to`, `commits`),
`commits.aside` (`branch`, `reason`: `rewritten | diverged | elsewhere | in_use`,
`commit`, `ref`, `on`: the other branch) and `commits.not_taken` (`error`). While
a commit is kept aside, merge, publish, opening a request and moving the task
answer `409 illegal_transition` with its ref.

### Kept commits

Commits of a sandboxed agent that do not follow on the task's branch.
`TaskView.kept_commits` is `true` while one of them was not settled.

```ts
type KeptCommits = {
  branch?: string;     // the task's branch; absent = a detached HEAD
  tip?: string;        // the commit it is on
  refused?: "in_use" | "switched" | "no_branch" | "protected"; // why "use" is refused
  refused_by?: string; // the folder or branch in the way
  busy?: boolean;      // the agent is at work: nothing can be settled
  commits: KeptCommit[]; // those that wait first, then at most 50 earlier ones
};
type KeptCommit = {
  commit: string; ref: string;
  reason?: "rewritten" | "diverged" | "elsewhere" | "in_use"; // absent for an earlier one
  branch?: string;     // elsewhere: the branch the agent committed on
  waiting: boolean;    // holds back merge, push, request, move and automatic done
  subject: string; author?: string; at: string;
  gains: CommitLine[]; gain_count: number; // what the branch gets with "use"; at most 30 listed
  loses: CommitLine[]; lose_count: number; // what is no longer on it then
  push_refused?: boolean; // the branch was pushed with commits this one lacks
};
type CommitLine = { id: string; subject: string; author?: string; at: string };
```

- `POST …/{commit}` takes the `branch` and `tip` the person saw. If the commit,
  the branch or its tip changed, it answers `409 kept_commit_changed` and changes
  nothing; read the list again. `use` puts the task's branch on the commit, `drop`
  deletes it. Both leave the files of the folder alone and never push.
- It answers `409 illegal_transition` while the agent is at work, and for `use`
  when `refused` is set.
- On a runner all three need `git-kept-1`, else `409` with the runner's name.
- The timeline gets `commits.used` (`branch`, `commit`, `from`, `lost`) or
  `commits.dropped` (`branch`, `commit`, `from`).
- Nothing deletes a kept commit but this route: retention and deleting the task
  leave it.

### Project cost policy

`GET /api/projects/{id}/cost-policy` returns the project's current policy and
recorded spend. `PUT /api/projects/{id}/cost-policy` replaces the five policy
fields together and returns `204 No Content`. Submit the revision from the
policy you edited. Each successful write advances it by one. A stale revision
returns `409 project_cost_policy_changed` and leaves the saved policy intact.
Only the operator can write it. Both routes take the project from the path.

```ts
type ProjectCostPolicy = {
  monthly_limit_cents: number | null;
  task_limit_cents: number | null; // pause a task of this project at this spend since the last reply
  allowed_agent_kinds: string[] | null;
  allowed_claude_accounts: string[] | null;
  extra_usage: { kind: string; account: string }[] | null; // plans whose extra usage tasks may spend
};

type ProjectCostUpdate = ProjectCostPolicy & {
  revision: number;
};

type ProjectCostStatus = ProjectCostUpdate & {
  project_id: string;
  spent_usd: number;        // what the monthly limit counts: API-key work (see Billing per account)
  subscription_usd: number; // list-price value of the month's subscription work, never counted
  resets_at: string; // midnight UTC on the first day of the next month
};
```

All policy fields default to `null`. A limit is a non-negative integer number
of USD cents. A monthly limit of zero pauses new work; a task limit must be at
least 1 cent (`400 invalid`). The task limit works as the platform's does (see
Spend limits): the lower of the two applies to the project's tasks. For either allowlist, `null` allows all
globally available choices and an empty array allows none. Use `"default"` for
the implicit Claude account. Switching after a usage limit filters
`switch-options` by both allowlists and refuses a disallowed kind or account
with `409 project_agent_restricted`.

`extra_usage` names plans as `GET /api/agent-billing` does (`{"kind":
"opencode", "account": ""}` is OpenCode Go); `null` or an empty array is none,
and an unknown plan is `400 invalid`. A task of the project whose model a
listed plan pays for is never held, refused with `usage_exhausted` or marked
`usage_limited` from a plan reading, even at 100%. A limit message from the
agent CLI still marks it. Whether work past the plan's limits runs, and what
it costs, is the provider's setting: Delta Agent neither turns it on nor reads
the credits left. Spend limits count the work by the plan's billing mode, so
they do not count credits spent on a `subscription` plan.

Spend uses the recorded run costs used by Insights. Each run counts in the UTC
month in which it started. Resumed runs contribute their increase over the
previous attempt. Costs can arrive after admission and in-progress work can
continue beyond the monthly limit until a task limit pauses it. The policy applies when Delta Agent starts or retries
a task and when it accepts a follow-up prompt. Unfiled tasks have no project
policy. The queue holds ineligible tasks, while manual starts, retries and
follow-ups receive `409 project_budget_reached` or
`409 project_agent_restricted`. A forced start can bypass the account's plan
usage hold only. The new queue hold reasons use those same codes and include
a human-readable `message`. Budget holds also include `resets_at`.

### Spend limits

Limits for agents billed by the token, across all projects. `GET
/api/spend-policy` returns the policy with the spend it is measured against;
`PUT /api/spend-policy` replaces every field together and returns `204 No
Content`. Like the project policy it carries a revision: a stale one returns
`409 spend_policy_changed` and keeps the saved policy. Only the operator can
write it (an agent's run token gets `403 human_gate`).

```ts
type SpendPolicy = {
  daily_limit_cents: number | null;            // all projects, per UTC day
  monthly_limit_cents: number | null;          // all projects, per UTC month
  automation_daily_limit_cents: number | null; // schedule/trigger work, per UTC day
  task_limit_cents: number | null;             // any task, since a person last replied (>= 1)
  alert_percent: number | null;                // early warning, 1–99; null = alert only at a limit
};

type SpendPolicyUpdate = SpendPolicy & { revision: number };

type SpendStatus = SpendPolicyUpdate & {
  spent_today_usd: number;            // counted: API-key work (see Billing per account)
  spent_month_usd: number;
  chat_spent_today_usd: number;       // the part of it that Agent chats made
  chat_spent_month_usd: number;
  subscription_today_usd: number;     // list-price value of subscription work, never counted
  subscription_month_usd: number;
  automation_spent_today_usd: number; // counted
  day_resets_at: string;   // next midnight UTC
  month_resets_at: string; // midnight UTC on the 1st of next month
};
```

A fresh database has every limit `null` and `alert_percent: 80`. Limits are
non-negative integers of USD cents up to 2^53−1; anything else is `400
invalid`.

**Budgets** (daily, monthly, automation) gate new work the way a project's
monthly limit does: queue admission holds an ineligible task with the hold
reason `platform_budget_reached` or `automation_budget_reached` (with
`message` and `resets_at`), and a manual start, retry or follow-up prompt is
refused with `409` and the same code. A queue hold is released once the period
resets (`queue.released` reason `reset_passed`) or the limit is raised or
cleared (`spend_limit_allows`). The daily and monthly budgets count every task,
unfiled ones included; a project's own limit is checked first. The
automation budget counts and holds tasks a schedule or trigger started and the
tasks their agents created (up to four levels down through
`created_by_task_id`), filed to a project and outside a bake-off; it never
holds a task a person started. Spend is recorded run cost, attributed to the
UTC day and month a run started, resumes counting their increase over the
previous attempt.

Agent chat counts towards the daily and monthly budgets: every
[turn](#private-agent-threads), report job and scheduled run on an account that is not
on a subscription, from migration 0114 on. A run a schedule started by itself
counts towards the automation budget as well. A reached budget refuses the next
one: a message or report fails with `platform_budget_reached`, a due scheduled
run is skipped, and a run by hand gets `409`. The spend outlives a deleted
thread and names no thread, owner or text, and neither does an alert.

**The task limit** pauses a running agent. After each usage update Delta Agent
compares the task's spend since a person last acted on it (`TaskView.spend`)
with the lower of the platform's and its project's task limit. At the limit
it moves the task to `needs_input` (run `needs_input`) with the reason on the
timeline and in the conversation, and presses the agent's interrupt key (Esc;
Esc Esc for OpenCode) while the agent reports itself working. While paused:

- a turn that settles stays in `needs_input` instead of `review`/`waiting`;
- an agent's prompt to the task (`POST /api/tasks/{id}/messages` with a run
  token) is refused with `409 illegal_transition`;
- a person's reply, a handback, or a person's retry resets the meter to
  zero and lets the agent go on for one more limit (timeline
  `spend.task_resumed`). Nothing an agent does resets it.

An agent that keeps spending is interrupted again at most every 20 s; after
three interrupts the task is stopped (`stopped`, timeline `spend.task_stopped`,
a `stopped` alert). A budget is therefore passed by at most what the tasks
already running spend before their task limit pauses them.

```ts
type TaskSpend = {
  since_reply_usd: number;  // counted spend only: subscription work never adds to it
  limit_usd: number | null; // the task limit that applies
  paused: boolean;          // held in needs_input at the limit
  subscription?: boolean;   // its live run's (else its account's) billing is a subscription
};
```

**Alerts.** A background pass (every 30 s, and right after any spend or
policy change) compares each budget, and each project's monthly limit, with
its spend. Each limit sends at most one `warning` when spend reaches
`alert_percent` of it and one `reached` at the limit, per period and per limit
value: raising a limit arms its alerts again. A task sends a `warning`, then
`reached` when it pauses and `stopped` if it is stopped, once per reply
window. Every alert is a timeline event `spend.alert` (task alerts on the
task's timeline), a desktop notification (a task's pause notifies through its
`needs_input` transition instead), and a `spend_alert` webhook (see Webhook
payloads). A policy save records `spend.policy_changed`.

### Agent accounts

`GET /api/agent-accounts` lists each account tasks may choose, with the agent
platforms it can run on and its default platform: Claude accounts (the
default and every added one), ChatGPT, OpenCode Go, OpenCode's Mistral and
Google Gemini plans, Antigravity CLI and configured custom agents, in that
order when their kind or one of their platforms is enabled. OpenCode Go lists
Claude Code and Codex only while `agents.other_models` does. Accounts with no
enabled platform are left out. `PUT /api/agent-accounts` chooses one account's
default agent platform; only an admin, and only by a human, can (an agent's
run token gets `403 human_gate`), because new tasks and bake-off contenders on
that account start on it. It publishes `settings.updated`. `account` may be
omitted for accounts whose account id is `""`; for Claude, `""` and `"default"`
mean the default account. An unknown or disabled account, an empty platform,
or one the account cannot run on is `400 invalid_input`. A stored default that
is no longer one of the account's enabled platforms falls back to the first
enabled platform, and removing a Claude account removes its stored default.

`default_model` and `default_effort` belong to `default_agent_kind`. On `PUT`,
an absent one is kept, or cleared when the platform changes, and `""` clears
it. They are validated like a task's `agent_model` and `agent_effort`, and the
model must be one this account pays for on that platform (a Claude account on
OpenCode takes `claude-agent/<model>`, OpenCode Go on Claude Code takes
`opencode-go/<model>`); an effort without a model is refused where the platform
needs a model to reach the account. How a new task takes them is under the
`agent_model` precedence rules.

```ts
type AgentAccount = {
  kind: "claude" | "codex" | "opencode" | "agy" | string; // string: a configured custom agent kind
  account: string;  // "default" or a Claude account id; "mistral" or "google" for OpenCode's providers; "" otherwise
  label: string;  // the Claude account's label, the plan's name, or the custom agent's label
  agent_kinds: string[];  // enabled platforms whose runs can use this account, in preference order
  default_agent_kind: string;  // the chosen platform, else the first of agent_kinds
  default_model?: string;  // model new tasks start with on default_agent_kind; absent = the CLI's own default
  default_effort?: string;  // effort that goes with default_model
  updated_at?: string;
};
```

### Subscription and model preferences

Which subscriptions and [model families](../runtime-model.md#model-families)
a person prefers, in order, and what must not be used for their work. The
routes serve the caller's own settings only: an account's, or without accounts
the operator's. A run token gets `403 human_gate` on all three. How the
scopes combine and where a block is enforced is in [the runtime
model](../runtime-model.md#subscription-and-model-preferences).

```ts
type UsagePlan = { kind: string; account: string }; // as in GET /api/agent-billing
interface PreferenceScope {
  scope: "everywhere" | "project" | "agent"; // agent: an agent of Agent mode
  scope_id: string;              // the project's or agent's id; "" for everywhere
}
interface ModelPreferences extends PreferenceScope {
  plans: UsagePlan[] | null;     // most preferred first; null: not set here, a wider scope's applies
  families: string[] | null;     // family keys such as "claude-opus"; null and order as in plans
  blocked_plans: UsagePlan[];
  blocked_families: string[];
  blocked_models: string[];      // exact versions without provider or suffix: "claude-opus-5-6"
  revision: number;              // 0: nothing saved in this scope
  updated_at?: string;
}
interface ModelPreferencesView {
  settings: ModelPreferences[];  // the scopes with something saved, the widest first
  subscriptions: { kind: string; account: string; label: string }[]; // what can be set
}
interface PreferenceBlock extends PreferenceScope { // one block and the scope it was set in
  kind: "subscription" | "family" | "model";
  subscription?: UsagePlan; family?: string; model?: string;
}
interface EffectivePreferences {
  project_id: string; agent_id: string;
  plans: UsagePlan[];            // the order that applies, without what is blocked or gone
  plans_scope: PreferenceScope | null;    // the scope that set it; null: none did
  families: string[];
  families_scope: PreferenceScope | null;
  blocks: PreferenceBlock[];     // of every scope that applies, the widest first
}
```

- `GET /api/me/model-preferences` leaves out the settings of a project that is
  deleted or that the caller cannot open, and of an agent that is
  [shared](#shared-agents) with them no longer.
- `PUT /api/me/model-preferences` takes one `ModelPreferences` and replaces that
  scope. `revision` is the one the change is based on; another is `409
  model_preferences_changed`. A subscription that is new in the scope has to
  exist; one already saved there may stay when its account is gone. A model is
  stored in the spelling every platform shares; an alias such as `opus` is
  `400 invalid_input`, since it names no one version. Each list holds at most
  200 entries. For an agent shared with them a person saves their own, which
  its owner never sees. An unknown project or agent is `404 not_found`; for a limited
  account a project it does not reach is `403 project_forbidden`.
- `GET /api/me/model-preferences/effective?project=&agent=` is what the
  settings mean for work in a project with an agent; both may be empty.
- `409 blocked_by_preferences` answers an agent that names a blocked model or
  subscription (`POST /api/tasks` and the other writes that hold one) and a
  message, report or schedule run in a thread whose subscription is blocked.
  The message says which block and where it was set. What a person picks
  is never refused, except by name in a request that leaves the rest to
  Delta Agent (`choose.named`).

### Choosing a model

`POST /api/tasks` and `POST /api/issues/{id}/start` take `choose` in place of
`agent_kind`, `agent_account`, `agent_model` and `agent_effort`: the caller
says how hard the work is, and Delta Agent chooses. A run token may use it in
its own project. Without `choose` nothing here applies.

```ts
interface ChoiceRequest {
  difficulty: "small"|"normal"|"hard"|"very_hard";
  reason: string;                // why, in a few words; at most 300 characters
  named?: {                      // what the person asked for themselves, never an agent's own idea
    subscription?: UsagePlan;
    model?: string;              // an exact id, a version's name ("Opus 5.6") or a family ("claude-opus", "Claude Opus"); capitals do not matter
    effort?: string;
  };
}
interface TaskChoice {           // Task.choice
  difficulty: string; reason: string;
  agent_kind: string; agent_account: string; agent_model: string; agent_effort: string;
  model_label: string;           // "Opus 5.6"
  subscription: UsagePlan;       // the plan that pays
  named: ("subscription"|"model"|"effort")[];
  headroom: "room"|"tight"|"unknown"|"crowded"|"api_key"|"extra_usage"|"full";
  limit?: { key: string; label: string; percent_left: number; resets_at?: string }; // the tightest that applies to the model
  open_tasks: number;            // running or queued on the subscription at that moment
  chosen_at: string;
}
```

- The choice is made once, at creation, and stored with the task; the
  timeline has it as `task.model_chosen`. How it is made is in
  [docs/runtime-model.md](../runtime-model.md#choosing-a-model).
- `agent_kind`, `agent_account`, `agent_model` or `agent_effort` beside
  `choose` is `400 invalid_input`, and so are an unknown difficulty, a missing
  reason, and a model name that no agent on the machine offers or that fits
  several families; the message has the possible names. A template's,
  kept settings' or account's default model does not apply. Bake-offs do not take
  `choose`.
- `409 no_headroom`: every subscription that suits the work is used up. No
  task is created. `error.details` is `{difficulty, resets_at, subscriptions:
  {subscription: UsagePlan, label, resets_at}[]}`, the first to reset first;
  `resets_at` is null when no reset is known.
- `409 no_suitable_model`: nothing that can run there suits the work. `409
  blocked_by_preferences`: blocks or the project's policy leave nothing, or
  cover what was named. `409 project_budget_reached` and the other spend codes
  answer as they do for a start.

### Billing per account

Delta Agent prices every run at list rates, also work on a subscription (a
Claude or ChatGPT plan) that costs nothing per token. Every spend limit (a
project's monthly limit, the platform's budgets and the task limit) and the
alerts count only work billed by API key. `GET /api/agent-billing` lists each
plan Delta Agent can start work on: each Claude account while Claude is
configured; ChatGPT while Codex or OpenCode is configured (Codex tasks and
OpenCode's `openai/<model>` sign-in); OpenCode Go while
OpenCode is configured, or Claude or Codex is and `agents.other_models` lists
it or Delta Agent holds the Go key;
OpenCode's Mistral and Google Gemini plans while OpenCode is configured; and
Antigravity CLI while `agy` is configured (its runs record token usage but no
cost). Custom agents report no cost and are not listed. The plan
that pays for a task's model is the one billed and held: Claude Code and Codex
on `opencode-go/<model>` under OpenCode Go, OpenCode on `openai/<model>` under
ChatGPT, and OpenCode on `mistral/<model>` or `google/<model>` under those
OpenCode provider plans. `PUT /api/agent-billing` chooses one plan's mode;
only the operator can (an agent's run token gets `403 human_gate`). It
publishes `settings.updated` and re-decides queue holds at once.

```ts
type AgentBilling = {
  kind: "claude" | "codex" | "opencode" | "agy";
  account: string;  // "default" or a Claude account id; "" for ChatGPT, OpenCode Go and Antigravity CLI; "mistral" or "google" for OpenCode's provider plans
  label: string;    // the Claude account's label, or the plan's name ("ChatGPT", "OpenCode Go", "Mistral", "Google Gemini", "Antigravity CLI")
  billing: "subscription" | "api_key" | ""; // "" = not chosen: counted like an API key
  plan?: string;    // the plan the agent last reported for this account (e.g. "Max"); a hint only
  updated_at?: string;
};
```

On `PUT`, `account` may be omitted for the default Claude account, must be
empty for ChatGPT, OpenCode Go and Antigravity CLI, and for OpenCode may be
`mistral` or `google` for its provider plans; an unknown kind, account or mode
is `400 invalid_input`. Each run records its paying plan's mode when it starts
(`Run.billing`), so a change applies to work from then on; a run without one
(started while the plan had no mode, or before migration 0056) follows the
plan's current mode. Resumed-run deltas are taken before the split, so a
resumed attempt on another billing counts only its own increase.

Subscription work never takes a budget hold and is never refused by a
budget: a start is billed as its account is now, a follow-up as its live run
recorded. The project's agent and account allowlists still apply.
`ProjectCostStatus.subscription_usd` and
`SpendStatus.subscription_*_usd` report the subscription work apart.

### Sign-ins Delta Agent holds

Delta Agent can hold a Claude account's sign-in and give it to every run of that
account in every runtime: on the host (herdr or the built-in host), in a
container and as the agent user. Without one, each runtime signs in with its
own files: the operator's `~/.claude` or the account's config directory on
the host, the container home (`delta-agent container login`) in a container,
the agent user's home as that user. In those two homes an added account signed
in with `--account` has its own folder, `.claude-accounts/<id>`. An added Claude
account may instead be created with an empty `config_dir` and a label: it starts
without `CLAUDE_CONFIG_DIR` like Default, and cannot start on the host while
Delta Agent holds no sign-in for it. `PUT /api/claude/accounts/{id}/folder`
gives it a directory later. Codex, OpenCode and Antigravity CLI's own
sign-in cannot have one held yet (their `methods` is empty): a ChatGPT plan's
refresh token rotates, so Codex keeps a sign-in per runtime, and Delta Agent does
not read Antigravity CLI's credential store. Its host runtime row reports
source `files` with `signed_in` from `agy login --status` and the home as
`where`, while its container and agent-user rows stay unprobed (`source:
"files"`, `signed_in: false`, `where` the home). For OpenCode, Delta Agent can hold the API key of a model provider
instead: the entry of kind `opencode` whose `account` is the provider's id
(`mistral`, labelled `Mistral`, then `google`, labelled `Google Gemini`;
methods `["api_key"]`) follows OpenCode's own. Antigravity CLI is listed as
kind `agy`, account `""`, labelled `Antigravity CLI`, methods `[]`, when it is
allowed. Last, while Claude or Codex is allowed,
comes OpenCode Go's key for those agents: kind `opencode`, account
`opencode-go`, labelled `OpenCode Go`, methods `["api_key"]`, `used_by` the
allowed ones of `["claude", "codex"]`, and `runtimes` empty until it is held
(no runtime signs in to it on its own), then one `platform` line per runtime.

```ts
type AgentLoginMethod = "oauth_token" | "api_key"; // "oauth_token": only a setup token an older version stored

type AgentLogin = {
  kind: "claude" | "codex" | "opencode" | "agy";
  account: string;           // "default" or a Claude account id; "" for codex, opencode and agy; "mistral" or "google" for OpenCode's Mistral or Gemini key; "opencode-go" for OpenCode Go's key
  label: string;
  used_by?: string[];        // the agents whose runs use the key, when not kind's own: ["claude", "codex"] for OpenCode Go
  methods: AgentLoginMethod[]; // what Delta Agent can hold for this agent; [] = none yet
  method?: AgentLoginMethod; // the held sign-in; absent when none is held
  updated_at?: string;
  token_retires_at?: string; // when Delta Agent deletes the held oauth_token
  token_removed_at?: string; // it removed the token then, and nothing signs the account in where new runs start
  no_folder?: boolean;       // an added Claude account without a config directory
  locked?: boolean;          // the secrets key is locked: its runs fail to start until it opens
  unreadable?: boolean;      // this instance's key cannot open it: store it again
  runtimes: AgentLoginRuntime[];
};

type AgentLoginRuntime = {
  runtime: "host" | "container" | "agent_user";
  active: boolean;           // where new runs start now ([container] or [agent_user] on)
  source: "platform" | "files";
  signed_in: boolean;        // platform: the held sign-in opens; files: credentials found (host agy: `agy login --status`)
  where?: string;            // files: the home or config directory read; absent for a config-less account with no held sign-in
  shared?: boolean;          // files, Claude: one home every account without a folder of its own shares there
  own_sign_in?: boolean;     // while an oauth_token is held: Claude Code itself is signed in here too
  login_command?: string;    // Claude: signs the account in here, in a terminal on the machine; absent without a folder on the host
  overridden?: boolean;      // platform, an OpenCode provider: OpenCode here stores its own credential for it, in `where`, and uses that first
};
```

For Claude, the account and its host runtime (source `files`) report
`signed_in` when the config directory contains `.credentials.json`, the
macOS login Keychain has an item for that user and account, or Delta Agent
holds the account's sign-in. The presence check requests only metadata. Named
accounts use their own config directory hash and never inherit the default
item; several accounts can share one config directory because a held sign-in
takes precedence over files. `where` remains the config directory. A
config-less added account (empty `config_dir`) has no local directory: without
a held sign-in every runtime is reported source `files`, `signed_in: false`
and no `where`, and a held sign-in reports source `platform`. Container and
agent-user runtimes check only their own files. A held sign-in takes
precedence for runtime status.

The credential is write-only: no endpoint, export, log or timeline row
returns it. `PUT` seals `value` with the secrets key (`503 secrets_locked`
while it is locked) and replaces the one the account held. `account` may be
omitted for the default Claude account and must be empty for the other
agents. `oauth_token` is no longer taken (`400 invalid_input`);
`api_key` is an Anthropic API key, or for `opencode`/`mistral` a Mistral API
key (Mistral Studio, console.mistral.ai › API keys; OpenCode's use counts
against the Mistral plan's API allowance), or for `opencode`/`google` a
Gemini API key (Google AI Studio › Get API key; Google pays OpenCode's use
from a Google AI Pro or Ultra plan's monthly API credits on the key's billing
account, then bills it per token), or for `opencode`/`opencode-go`
an OpenCode Go API key (the OpenCode console, in the workspace that
subscribes to Go). A value with whitespace or control characters, over
8 KiB, of a setup token's shape (`sk-ant-oat…`), for Mistral or Google starting `sk-`, or for OpenCode Go starting
`sk-ant-`, `sk-proj-` or `sk-svcacct-` is `400 invalid_input`; so is an `opencode` account other than `""` and a
provider listed, any method for OpenCode's own (`""`), and any attempt to store
an `agy` sign-in (its `methods` is `[]`; sign Antigravity CLI in in each
runtime instead). `PUT` and `DELETE` are
human gates (an agent's run token gets `403 human_gate`). Deleting a Claude
account removes its held sign-in; existing config-directory tasks keep working
with their stored directory, while a config-less account's tasks cannot start
anymore because they need the removed sign-in.

A run of the account — the task's own account, or one a person switched it
to — gets it in its environment by name, never in argv or typed into the
terminal: a key as
`DELTA_AGENT_CLAUDE_API_KEY` that an `apiKeyHelper` in the run's `--settings`
prints (Claude Code would otherwise stop on its "use this API key?" dialog).
A setup token that an older version stored goes as `CLAUDE_CODE_OAUTH_TOKEN`
until `token_retires_at`, and to a runner only when it is `own_machine`: a run
elsewhere fails. Delta Agent then deletes it (`agent_login.changed`, `action`
`expired`) and keeps the account and its tasks.
On the host it travels in `workspace.create`'s environment, into a container
by name through `--env`, to the agent user through sudo's keep list. Before
the agent starts Delta Agent sets `hasCompletedOnboarding` in the run's
`.claude.json` (the account's config directory, the container home or
`~`), so a fresh home starts without the first-run screens. A held sign-in
that cannot be opened fails the start (`failed`, "sign-in: …") rather than
fall back to another sign-in. A config-less added Claude account has no local
files to fall back to: every run requires its held sign-in, and starting one
without it fails (`failed`, naming the missing config directory and stored
sign-in) rather than reading `~/.claude`. The run's `run.starting` event
carries `held_login` (the method) when one is used.

Every OpenCode run gets each provider key Delta Agent holds in the variable
OpenCode's built-in provider reads (`MISTRAL_API_KEY`,
`GOOGLE_GENERATIVE_AI_API_KEY`), the same ways, and its `run.starting`
carries `held_login: "api_key"` and `held_providers` (sorted, such as
`["google", "mistral"]`). OpenCode uses a credential it stores itself
(`opencode auth login`, its database's `credential` table or a legacy
`auth.json`) before that variable, so the runtime's own credential for a
held provider is reported as `overridden`, and a task whose `agent_model` is
that provider's (`mistral/…`, `google/…`) fails to start where the run's
OpenCode stores one (`failed`, "sign-in: … `opencode auth logout
<provider>`"); a runner's OpenCode is not read. While Delta Agent holds no key
for a provider, a task on its model starts on OpenCode's own sign-in. A held key
that cannot be opened fails every OpenCode start. Storing or removing a
provider key drops the cached OpenCode model list.

A Claude or Codex run whose task's `agent_model` is `opencode-go/<model>`
gets the OpenCode Go key, and no sign-in of its own agent (not the task's
Claude account's held one): see the model table above. Its `run.starting`
carries `held_login: "api_key"` and `held_providers: ["opencode-go"]`. No
held key, or one that cannot be opened, fails the start. OpenCode's own runs
never get it. Storing or removing it drops the cached claude and codex model
lists. Such a task's usage holds and billing name OpenCode Go (`kind:
"opencode"`, `account: ""`): it waits for OpenCode Go's usage, never fails
over between Claude accounts, and bills under OpenCode Go's mode. In the same
way an OpenCode task on `mistral/<model>` or `google/<model>` waits for and
bills under that OpenCode provider plan, and one on `openai/<model>` under
ChatGPT (`kind: "codex"`, `account: ""`).

#### Claude Agent in OpenCode

An opencode task on a `claude-agent/<model>` model runs on a Claude account:
OpenCode's Claude Agent provider starts the Claude Code installed in the
run's runtime with the run's environment. The run gets what a claude run of
that account gets, `CLAUDE_CONFIG_DIR` for an added account and a held API
key as `ANTHROPIC_API_KEY`, beside any provider keys Delta Agent holds
for OpenCode. Its `run.starting` then carries `held_login: "api_key"`
(and `held_providers` when OpenCode keys go with it). Without a held sign-in
Claude Code signs in from the account's directory, so a config-less account
fails to start until its stored sign-in is set. The start fails
(`sign-in: …`) on this machine when
OpenCode has no Claude Agent connection (a `claude-agent` credential in
OpenCode's database; a runner's OpenCode is not read). Its usage holds name
the Claude account (`kind: "claude"`), it bills under that account's billing
mode, its spend is priced at the list price of the model OpenCode's catalog
resolves the alias to, and it never fails over between accounts.

A stored sign-in is never used to read plan usage: `GET /api/limits` shows what
Claude Code reported in the runs on it, and an API key has none (see Limits).
Changes write a task-less `agent_login.changed` (`action` stored,
removed or expired, `kind`, `account`, `method`; never the value) and publish
`agent_login.updated`. `GET /api/setup` reports the default Claude account
as signed in while Delta Agent holds its sign-in.

## Private Agent threads

A thread belongs to one person across all their devices and projects. A
signed-in account owns threads by immutable user ID, even when an operator
cookie is also present. The operator token, its sessions and everyone on an
installation with sign-in off use one installation identity. Anyone with
that access shares its history. Enabling accounts never assigns those threads
to the first admin. Without operator access they remain inaccessible.

All routes are human gates, including search. A run token gets no thread
access even alongside a human credential. Viewers may read their own
history. Writes require operator or admin. No role grants access to someone
else's threads. Project selection and membership have no effect, except
on filing proposals into a project, on Work sources (below) and on binding an
[agent](#agents-of-agent-mode) to a project. Foreign and deleted links both
return 404. Request bodies cannot set an owner.

| Method | Path | Body or query | Result |
| --- | --- | --- | --- |
| GET | `/api/threads` | `archived=true` selects only archived threads, default active. Optional `q` matches a literal substring of title or content, ignoring ASCII case; `agent` (an id, or `builtin`), `limit` (1–200) and `cursor` | `{threads: AgentThread[], needs_you, next_cursor?}` ([State of a thread](#state-of-a-thread)) |
| POST | `/api/threads` | `{title, agent_id?}` | 201 `AgentThread`; `agent_id` is an [agent the caller can use](#agents-of-agent-mode), else 404 |
| GET | `/api/threads/{id}` | | `AgentThread` plus `messages: AgentMessage[]` in sequence order |
| PATCH | `/api/threads/{id}` | At least one of `{title?, archived?, research?, choice?}` | `AgentThread` |
| DELETE | `/api/threads/{id}` | Optional `notes=true` also deletes the [notes](#notes-of-an-agent) made in it, default false | `{deleted:true, id}` |
| POST | `/api/threads/{id}/handled` | `{handle}` | `AgentThread`, without the reason the handle names ([State of a thread](#state-of-a-thread)) |
| POST | `/api/threads/{id}/read` | `{seq, opened?}` | `AgentThread` ([Read state](#read-state-of-a-thread)) |
| POST | `/api/threads/{id}/unread` | | `AgentThread`, unread |
| POST | `/api/threads/{id}/messages` | `{client_id, content, continue_turn?}` | Opening `AgentMessage` |
| PUT | `/api/threads/{id}/turns/{turn}` | `{state:"cancelled"}` | Stop the addressed turn and return its opening `AgentMessage` |
| GET | `/api/threads/{id}/proposals` | — | `{proposals: ThreadProposalStatus[], truncated?}` the newest 200, oldest first (below) |
| POST | `/api/threads/{id}/proposals` | `{project_id, proposals: [{key, title, description?, priority?, labels?}]}` | `{project_id, results: [{key, outcome, issue?, error?}]}` |
| POST | `/api/threads/{id}/actions/{action}` | `{decision: "accept" \| "reject", options?: AgentStartOptions, confirm?: string, leave_out?: string[], runs_in?: "sandbox" \| "host"}` | `AgentAction` ([Actions of a turn](#actions-of-an-agent-turn)) |
| POST | `/api/threads/{id}/actions/{action}/undo` | | `AgentAction`, put back |
| PUT | `/api/threads/{id}/plans/{plan}` | `PlanEdit` | `AgentPlan` ([Plans](#plans-of-an-agent-thread)) |
| DELETE | `/api/threads/{id}/plans/{plan}` | | `{deleted:true, id}`; a draft only |
| POST | `/api/threads/{id}/plans/{plan}/approve` | `{revision, start?, tracker?, runs_in?}` | `AgentPlan` |
| POST | `/api/threads/{id}/plans/{plan}/starts` | `{on}` | `AgentPlan` |
| GET | `/api/threads/{id}/files` | | `{files: AgentFile[], limits}` oldest first, without content |
| POST | `/api/threads/{id}/files` | `multipart/form-data` with one `file` field | 201 `AgentFile` |
| GET | `/api/threads/{id}/files/{file}` | `start` (from 1, default 1), `limit` (1–200, default 50) | `AgentFile` plus `preview` |
| DELETE | `/api/threads/{id}/files/{file}` | | `{deleted:true, id}` |
| PUT | `/api/threads/{id}/sources` | `{projects: [id], range?: {preset, from?, to?, timezone?}}`; no projects clears | `ThreadSourcesView` ([Work sources](#work-sources)) |
| GET | `/api/threads/{id}/reports` | | `{reports: AgentReport[]}` newest first ([Reports](#reports-from-a-thread)) |
| POST | `/api/threads/{id}/reports` | `{client_id}` | 201 `AgentReportView` writing its first revision; 200 the same report for a replayed `client_id` |
| GET | `/api/threads/{id}/reports/{report}` | Optional `revision` (from 1; default the latest) | `AgentReportView` |
| DELETE | `/api/threads/{id}/reports/{report}` | | `{deleted:true, id}` |
| POST | `/api/threads/{id}/reports/{report}/job` | `{kind:"generate", base}` or `{kind:"refine", section, instruction, base}` | `AgentReportView` with its job pending |
| PUT | `/api/threads/{id}/reports/{report}/job` | `{state:"cancelled"}` | `AgentReportView`; stops a running job or clears a failed one |
| POST | `/api/threads/{id}/reports/{report}/revisions` | `{base, section, body}` or `{base, restore}` | 201 `AgentReportView` with the new revision; 200 when nothing changed |
| GET | `/api/threads/schedules` | | `{schedules: AgentSchedule[]}` of all the caller's threads, oldest first ([Schedules](#schedules-in-a-thread)) |
| GET | `/api/threads/{id}/schedules` | | `{schedules: AgentSchedule[]}` of one thread, oldest first |
| POST | `/api/threads/{id}/schedules` | `AgentScheduleInput` with `question` and `times` | 201 `AgentSchedule` |
| PATCH | `/api/threads/{id}/schedules/{schedule}` | At least one field of `AgentScheduleInput` | `AgentSchedule` |
| DELETE | `/api/threads/{id}/schedules/{schedule}` | | `{deleted:true, id}` |
| POST | `/api/threads/{id}/schedules/{schedule}/run` | | `AgentSchedule` with the run it started as `last_run` |

`AgentThread` has `id`, a trimmed `title` (1–512 bytes), booleans `archived`
and `research` (both initially false), and `created_at`,
`updated_at` (any write) and `last_activity_at` timestamps, `unread`
([read state](#read-state-of-a-thread)) and its
[state](#state-of-a-thread). `agent_id` names the agent of the owner's it is with,
fixed at creation and absent for the built-in one. `research` lets the turns started while it is true
search and read the public web ([Web research](#web-research-in-a-thread)). `choice` is the
thread's own [account, model and effort](#what-a-thread-runs-on), absent when it follows its agent.
`GET /api/threads/{id}` adds `notes_made`, how many [notes](#notes-of-an-agent)
made in the thread there still are (absent for none), and `follow_up: {waiting,
held?}` while news of tasks its agent started waits for an
[automatic turn](../runtime-model.md#news-of-started-tasks). `held` is absent when
that takes only a moment, else `in_a_row` (5 since the owner's last message),
`day` (the owner's `turns_per_day` for this agent is reached), `off` (that limit
is 0), `loop` (`turns_unlimited`, but the last 5 told nothing new), `usage_exhausted` or a reason a [scheduled run](#schedules-in-a-thread) is
skipped for, such as `agent_paused`; more may be added.
Nothing of a thread is indexed in project search or becomes a project memory.

#### State of a thread

`GET /api/threads`, `GET`/`PATCH /api/threads/{id}` and `POST …/handled` give each thread one
`state`, decided on every read; the first that holds wins:

| `state` | When | Order in the list |
| --- | --- | --- |
| `needs_you` | Something in it waits for the caller | first, the longest waiting on top |
| `working` | A reply is written, or an action or a task it started is under way | then, by `last_activity_at`, newest first |
| `recent` | Otherwise | last, by `last_activity_at`, newest first |

`needs_you` on the thread, only with that state, is the reason that has waited
longest: `{reason, since, task?, handle?, count, others?}`. `count` is how many
there are, `others` the rest in the same shape without `count`, longest waiting
first. `task` is `{id, title, status}`.

| `reason` | Starts | Ends | `handle` |
| --- | --- | --- | --- |
| `reply` | The last reply ends with answers to choose from | The caller writes, or a new reply comes | yes |
| `reply_failed` | The last reply failed | The caller writes | yes |
| `approval` | A change waits to be accepted | It was accepted, rejected or replaced | |
| `plan` | A plan is drafted | It was approved or discarded | |
| `question`, `permission`, `spend_limit`, `input` | A task the thread started waits for a person; `input` when what for could not be read | It goes on, wherever it was answered | |
| `usage_limit` | A usage limit stops such a task ([`limit_stop`](#switching-after-a-usage-limit)), instead of the reasons above and below. The reset of the limit starts it again, except for a queued task | It goes on or is switched, closed or deleted | yes |
| `review` | Such a task is ready for review | It left review | |
| `task_failed` | Such a task failed | It was retried, closed or deleted | yes |

Only what the caller may act on counts: nothing of a project they no longer
reach or may only read, and nothing of the thread itself while its agent is out
of reach. Opening a thread ends no reason. `POST /api/threads/{id}/handled` with
a reason's `handle` ends that one occurrence without acting on it: `400`
without a handle, `409 illegal_transition` when the thread no longer waits for
it (repeating a call is safe). A new reply, failure or reached limit has a new handle.

`last_activity_at` moves with a new message and with news of a task the thread
started, not with a rename, archive, restore, read or `handled`.

Beside the threads the list has `needs_you: {total, other_agents, agents}`, the
caller's active threads that need them, whatever `q`, `archived`, `agent` or the
page shows: in all, with another agent than `agent` (0 without that filter), and
by agent id (`builtin` for the built-in one). Archived threads have a state but
do not count. Without `limit` the whole list is returned. With it, threads that
need the caller do not count toward it and are all on the first page;
`next_cursor` asks for the next one and is absent on the last. `limit` over 200
and an unknown cursor are `400`. A thread can change place between two pages, so
read the list again from the start on `thread.updated` and `resync`.

#### Read state of a thread

`unread` is kept on the server, so it is the same on all of the owner's devices;
a change publishes `thread.updated`. It turns true when a reply completes, also
one of a scheduled run or an [automatic turn](../runtime-model.md#news-of-started-tasks),
and with `POST /api/threads/{id}/unread`. The caller's own messages, a failed
turn and the part of a reply they stopped do not. Threads from before the
upgrade are read.

`POST /api/threads/{id}/read` is for a client that has the thread open in a
visible window: `seq` is that of the newest message it shows (0 for none), and
replies up to it are read, a later one is not. Send `opened: true` on the first
look at a thread just opened: only that, or sending a message in it, takes off a
mark made with `…/unread`, so a window that already shows the thread leaves it.
A negative `seq` is `400`. Both routes may be repeated.

Read state is apart from `state`: reading takes no thread out of `needs_you`,
and neither call moves it in the list or changes `last_activity_at`.

`AgentMessage` has `seq` (one-based within a thread), `turn` (the opening
message's sequence), `role` (`user` or `assistant`), nonblank `content` and
`created_at`. Only the user message carries `client_id` (nonblank, up to 128
bytes, unique per thread) and `state`. Sending up to 32 KiB starts one
`pending` turn. The server sends the message and recent completed pairs
(up to 128 KiB of history) to the account
[the thread runs on](#what-a-thread-runs-on). No project is required. See [provider requirements](../runtime-model.md#private-agent-turns).

Follow the owner's `thread.updated` events and GET the thread for each
update. The pending opener can carry a transient `draft` containing the
answer so far. Events carry only the thread ID and type. On reconnect
refetch the thread and list on `resync`. A disconnect leaves inference
running. Drop cached state on 404 or account change.

Only the server can complete or fail a turn. A `completed` opener has one
assistant reply (up to 64 KiB), committed in the same transaction. A
clarification question is a normal reply. Answer it with a new POST.
A `cancelled` opener keeps the text streamed before the stop as an
assistant message with `stopped: true`, and has no reply when nothing had
streamed. A `failed` opener has no reply. It can carry
`failure` with `credentials_unavailable`, `provider_disabled`,
`isolation_unavailable`, `usage_exhausted`, `platform_budget_reached`,
`provider_failed` or `interrupted`; one a schedule asked also carries `schedule` and has
[more codes](#schedules-in-a-thread). `provider_disabled` means Claude, or
Codex for a thread that runs on it, is not in `[agents] allowed`. `isolation_unavailable` means this server cannot
run the sandbox: it uses containers, an agent user or offline mode (reported
even while Claude is off), the host lacks something, or the sandbox or
the agent CLI exited before a reply began. The server log names the failed
check; the API does not. `platform_budget_reached` means the daily or monthly
[spend limit](#spend-limits) is reached and the account is not on a
subscription. Shutdown, a timeout (three minutes, six at `high`
effort, twelve at `xhigh` and `max`) or an abandoned pending turn at boot
results in `interrupted`.
An opener whose turn was sent notes has `notes: {used, left_out?}`: how many, and
how many of the person's did not fit.
An opener can carry `usage` when reported, with `model`, `input_tokens`,
`output_tokens`, `reasoning_tokens`, `cache_read_tokens`, `cache_write_tokens`,
`cost_usd` and `context_window` (zero if unknown). Costs are provider
estimates. Stopping early can leave usage incomplete; its cost is then an
estimate at list prices.
A settled opener carries `run`, [what the turn ran on](#what-a-thread-runs-on).
The opener of an automatic turn has `follow_up: {tasks?: [{id, title, status,
event}]}` and a fixed English `content` that nobody typed. `status` is the
task's now, `event` what had happened: `review`, `failed`, `question`, `stuck`,
`answered` (a question about the code that Delta Agent marked done), `limit` (a
usage limit stopped it), `merged` (its request was merged on the Git host),
`checks` (the checks that the agent ran on it are finished) or `bake_off` (every
contender of a bake-off that the agent started has finished; the task is its first
contender); more may be added. Tasks the caller no longer reaches are
left out.

A stopped reply shows in the thread and its search but is left out of the
history later turns and reports send. To go on from it, send a message with
`continue_turn` set to its `turn`: that opener becomes `continued: true` in the
same transaction and the pair is sent from then on. A turn without a stopped
reply returns 409.

Resend the same client ID and content to recover the opener without
another provider call, including after settlement. Retry a failed or
cancelled attempt with a fresh ID. Repeating cancellation is safe.
A different message for the same key, stopping a completed or failed
turn, overlapping sends, archived threads, global pause and exhausted
local slots return 409. Archiving permits an existing turn to settle.
When tasks and turns fill every slot (`[queue] max_concurrent`), a message sent
from a person's signed-in session can still start: the server keeps two places
for those, which do not count in the queue. With both taken it returns
`409 queue_full`, as a message sent with a token does once the slots are full.
A missing opener returns 404. Submitting assistant text or a client
completion or failure returns 400.

#### What a thread runs on

| Method | Path | Body | Result |
| --- | --- | --- | --- |
| GET | `/api/thread-agents/{agent}/choices` | Optional `thread` | `ChatChoices`; `{agent}` is an agent the caller can use, or `builtin` |

`choice` is `{kind, account?, model?, effort?}`, on a thread (its own choice),
an [agent](#agents-of-agent-mode) and the built-in Agent (what their threads
start from). `kind` is `claude` or `codex`; `account` is `default` (when left
out) or a [Claude account](#agent-accounts) ID, and empty for Codex; `model` is
a family (`claude-opus,newest`, whose newest version every turn takes), an
exact ID, or absent for the CLI's own default; `effort` is one of the levels
the model takes, or absent for the model's own. `{}` clears a choice; `null` changes nothing. The
thread's choice wins over the agent's; with neither a turn runs on the default
Claude account and Claude Code's default model or, when the caller's
[blocks](#subscription-and-model-preferences) rule that out, on what is left of
the Claude accounts and families they prefer. Codex runs only where the thread,
the caller's own agent or their built-in Agent says so.

A choice is checked when it is saved and again before every message, report job
and scheduled run. One that cannot be used is refused with 409, changes nothing
and is never replaced by another:

| Code | Why |
| --- | --- |
| `blocked_by_preferences` | The caller blocked the account or the model, everywhere or for the agent |
| `claude_account_removed` | The account does not exist any more |
| `claude_account_not_allowed` | No project the caller works in allows the account ([limited accounts](#project-membership) only) |
| `claude_account_per_turn` | A shared agent's default is an account that costs money per turn: the caller has to choose it, or another, on the thread |
| `model_unavailable` | The account does not offer the model or any version of the family, or Codex's model does not take the effort |
| `codex_not_chosen` | A shared agent's default is Codex: the caller has to choose it, or another, on the thread |
| `codex_not_allowed` | No project the caller works in allows Codex ([limited accounts](#project-membership) only) |
| `codex_unavailable` | Codex cannot write replies here: the server is not Linux on x86-64, Codex is off or not installed, or it never listed its models |
| `model_unpriced` | A platform [spend limit](#spend-limits) is set, Codex is not marked as a subscription and the model has no price |

`run` is what a turn ran on, or would have when it failed: `{kind, account,
account_label, model?, effort?, resets_at?}`. `account_label` is the label of
then, `model` the exact model the CLI reported. `resets_at` says when a full
plan has room again (`failure: "usage_exhausted"`), when the plan told, or a
reached spend limit resets (`platform_budget_reached`).
`credentials_unavailable` is about that account's sign-in; Codex's is renewed by
using Codex once on the server. A turn from before
this was recorded has no `run`. Neither field ever holds a credential or a
config folder.

`ChatChoices` leaves out what the caller blocked or may not use:

```ts
interface ChatChoices {
  accounts: {
    kind: "claude" | "codex"; account: string; label: string;
    unavailable?: "platform";    // no turn can run on it on this server
    signed_in: boolean;          // false: a turn fails until someone signs in
    per_turn: boolean;           // an API key pays: every turn costs money
    budget_reached: boolean;     // a spend limit refuses every turn on it for now
    full: boolean; resets_at?: string;           // for a turn without a model
    efforts: string[];                           // for a turn without a model
    // efforts are absent where they are the account's
    families: { choice: string; label: string; version: string; efforts?: string[]; full: boolean; resets_at?: string }[];
    models: { id: string; label: string; efforts?: string[]; full: boolean; resets_at?: string }[];
  }[];
  efforts: string[];             // of a Claude account
  automatic: ChatOutcome;        // with nothing chosen
  default: ChatOutcome;          // what the agent's threads start from
  thread?: ChatOutcome;          // what the asked thread runs on next
}
interface ChatOutcome {
  run?: ChatRun; per_turn?: boolean;
  problem?: { code: string; message: string };  // instead of run: why a turn is refused
}
```

`full` says that the account's plan has no room now, judged per model: a full
"Weekly · Opus" limit marks the Opus entries, not the Sonnet ones. Without a
model any full limit counts, so the account itself is then `full` too.

`problem.code` is one of the codes a [schedule](#schedules-in-a-thread) skips
with, so a block is `subscription_blocked` or `model_blocked`.

#### Keeping and deleting threads

Active and archived threads persist indefinitely outside task retention.
Deleting a thread or its account erases its title, messages, files, Work
source records, private timeline and proposal mappings: once the request
returns, no copy is left in the database file or its write-ahead log. A
scheduled backup reading at that moment holds the log until it finishes; a
reader in another process, until the next deletion or the server stops.
Disabling an account preserves them. Database backups include all owners and plaintext history. Protect
them like the live database. Deletion leaves earlier copies intact until
backup rotation, and restoring an earlier copy can bring deleted
conversations back.

Deleting a thread also stops the turn it is writing, a report job, and a clone
one of its [actions](#actions-of-an-agent-turn) runs, whose project is
then not created. Issues, projects and tasks stay.

### Web research in a thread

`PATCH /api/threads/{id}` with `{"research": true}` turns it on for the
messages sent from then on, `false` off again. A turn already started keeps
what it started with. While it is off a turn has no network tool and opens
no page. A [scheduled run](#schedules-in-a-thread) follows the switch as it is
when the run starts. How it works and what it refuses:
[runtime model](../runtime-model.md#private-agent-turns).

The opener of a turn sent with research on carries `research`:

| Field | Meaning |
| --- | --- |
| `phase` | `searching` or `reading` while the turn is pending; absent once the reply is being written |
| `queries` | The search queries used |
| `pages` | `[{url, state, reason?, status?, truncated?}]`, at most six, the ones the message named first |
| `problem` | `search_failed` or `search_timeout` when the search did not finish; results it had found are still read. `search_unavailable` when the thread runs on Codex, which cannot search: only pages the message names are read |

A page's `state` is `read`, `refused` (never connected to: `private_address`
or `unsupported_url`) or `failed` (`unreachable`, `timeout`, `http_status`
with the site's `status`, `unsupported_type`, `too_many_redirects`,
`no_text`), or `reading` while the turn is pending. `url` is where a read page
was found after redirects. `truncated` says only its first part was used.
`{}` means the message needed no search.

A refused or failed page never fails the turn: the reply says what is
missing. The record holds no page title or text; the reply cites pages as
Markdown links. Stopping the turn keeps the queries and drops pages still
being read; a turn that continues it (`continue_turn`) does its own research. Its `usage` covers the search and the reply.

### Private files in a thread

The owner attaches CSV or plain-text files, or one sheet of an .xlsx,
.xls or .ods workbook, to a thread and asks about them. Each file is read once on
upload, in memory: nothing is spooled to
disk, logged, indexed, written to a project, an artifact or a Work
repository, or filed with a proposal (proposals accept no file field: 400
`invalid_json`). The routes are the thread's: human gates, owner only (404
for anyone else, 403 `human_gate` for a run token), viewers may list and
inspect their own, writes need operator.

Limits (also in `limits`): 1 MiB (`max_bytes`) and 5 files (`max_files`)
per thread; a CSV is analysed up to 20,000 rows (`max_rows`) and 50 columns
(`max_columns`). The server sniffs the content and ignores the name and
Content-Type. It accepts UTF-8 (a byte-order mark is dropped) and decides
between a table (comma, semicolon or tab separated, the first row as
header) and plain text, or reads a workbook (below). Refused with nothing
stored:

| Status | Code | Content |
| --- | --- | --- |
| 413 | `file_too_large` | Over 1 MiB |
| 413 | `file_sheet_too_large` | The sheet's CSV is over 1 MiB, or the workbook is over its read budget |
| 409 | `file_limit` | The thread holds 5 files |
| 409 | `illegal_transition` | The thread is archived (removing a file is still allowed) |
| 422 | `file_sheet_required` | A workbook whose sheet must be picked: `error.details` lists them |
| 415 | `file_empty` | Nothing but whitespace, or a sheet without values |
| 415 | `file_not_utf8`, `file_utf16` | Another encoding |
| 415 | `file_spreadsheet` | An .xlsb, password-protected, damaged or Excel 95 or older workbook, or another compound file (.doc, .msg) |
| 415 | `file_pdf`, `file_image`, `file_archive`, `file_binary` | A PDF, image, other archive, NUL bytes or other binary content |
| 415 | `unsupported_media_type` | The body is not multipart |
| 400 | `invalid_upload` | The multipart body is unreadable or has no `file` field |

**Workbooks.** An .xlsx or .xlsm (Office Open XML), .xls (Excel 97-2003,
BIFF8) or .ods (OpenDocument) workbook is read as one of its sheets, and that sheet is attached as the
CSV a raw-value export of it gives: the stored file, `profile`, `preview`
and turn input equal those of uploading that CSV. The export is defined
as: rows from the first to the last that holds a value, each padded to the
widest; numbers as plain decimals (15 significant digits, no grouping or
exponent); dates by their number format as `YYYY-MM-DD`, with ` HH:MM:SS`
when they carry a time of day; times and durations as `H:MM:SS` (hours not
wrapped at 24); booleans `TRUE` or `FALSE`; error values (`#DIV/0!`) as
text; a formula as its cached result, never run; a merged range's value
in its first cell only. Shared and rich text, the 1904 date system,
hidden sheets, repeated ODS rows and columns are handled; comments,
images, charts and styles are ignored. An .xls that Excel encrypted with
its built-in default password, as it does when the workbook's structure is
protected, is read; any other password is refused. Reading is bounded: the first 100
sheets, 32 MiB of XML inflated (of .xls records read) per pass, 2^20 rows
and 2^14 columns, and a sheet's CSV within 1 MiB.

The multipart body may carry a `sheet` field (the sheet's name, before or
after `file`). Without it, a workbook with exactly one sheet that holds
values is read as that sheet; with several, or with a name it does not
have, the answer is 422 `file_sheet_required` with `error.details`:
`{"sheet"?: "<asked>", "sheets": [{"name", "hidden"?, "rows", "columns",
"too_large"?}]}` (rows and columns up to the last value, a header row
included). The UI asks which sheet and sends the file again with it.
Nothing is kept between the two requests.

`AgentFile` has `id`, `name` (the upload's base name without control,
direction or bracket characters, at most 128 bytes, numbered when the
thread has it already; a sheet is `<file>: <sheet>`), `kind` (`csv` or
`text`), `size` in bytes (of a sheet's CSV), `created_at` and `profile`.
The profile is computed on the server over every analysed row:
`delimiter`, `bom`, `has_header`, `lenient_quotes`, `rows` (analysed),
`rows_in_file`, `columns_in_file`, `lines` (text), `workbook` (`xlsx`,
`xls` or `ods`) and `sheet` for a sheet, and
`columns`: `name`, `type` (`number`, `date`, `boolean`, `text` or `empty`),
`count`, `missing` (blank cells and cells a short row lacks), and for
numbers exact decimal `sum`, `mean`, `min`, `max` (`decimal_comma` when
`1,5` is the notation), for dates `min` and `max`, for text and booleans
`distinct` and up to three `top` values. `problems` explain what a file
can still be read with: `ragged_rows` (`count`, first `row` and `line`,
`expected` and `got` cells), `bad_quotes` (`line`; read leniently from
there), `rows_truncated` and `columns_truncated` (`count`, `limit`),
`no_header`, `blank_header`, `duplicate_header`, `no_rows`,
`formula_cells` (`count` of cells starting with `=`, `+`, `-` or `@`,
also inside quotes), `control_characters`, `read_as_text` and
`read_as_table` (the content disagrees with the extension),
`ambiguous_numbers` (`count` and `columns`: in a `;` or tab file, columns
whose dotted values all look like `1.500`, which may be 1500 or 1.5; they
are typed `text` and not totalled), and for a sheet `merged_cells`,
`error_cells` and `formula_no_value` (a formula without a cached result,
read as empty), each with `count` and the first `cell` (`C2`). Cells are
always text: nothing evaluates a formula, markup or HTML.

`preview` is `{start, header?, rows: [{n, line, cells? | text?}], more}`:
numbered data rows (from 1 after the header, `line` where the row starts)
or numbered lines, every cell cut at 512 bytes. The UI's copy of a preview
prefixes formula-like cells with `'`.

Every turn of the thread carries all its files to the model as data: a
separate part of the input before the question, with the profile, the
problems in words, and numbered rows or lines. The part is at most 128 KiB
as sent over all files, profiles included and each `@` counted as its
6-byte escape, shared equally; a cell is cut at 2 KiB, and `included`,
`truncated`, `top_values_omitted` and `columns_omitted` say what is
missing. The whole input is capped at 512 KiB, dropping the oldest history
first. The reply cites `[file: NAME, rows N-M]`, `[file: NAME, lines
N-M]` or `[file: NAME]`, and the UI lists those under the reply. Removing
a file takes it out of later turns; replies already given stay. See
[Private Agent turns](../runtime-model.md#private-agent-turns).

A file lives in the database row of its thread, like messages: removing
it, the thread or the account erases the content, so once the request
returns no copy is left in the database file or its write-ahead log.
Backups keep copies until they rotate.

### Agents of Agent mode

A person's own agents: a name and standing instructions for a set of
threads, and the Work projects linked to it. They are private like
threads (same owner, human gate and roles) until their owner
[shares](#shared-agents) one, and are not the [archived named
agents](#archived-named-agents) of Work.

| Method | Path | Body | Result |
| --- | --- | --- | --- |
| GET | `/api/thread-agents` | | `{agents: ThreadAgent[], builtin: {autonomy, limits, close_tasks?, close_issues?, push_branches?, pull_branches?, paused?, choice?}, limit_defaults, lost_notes: LostNotes[]}` the caller's own oldest first, then those shared with them; `builtin` is the built-in Agent as the caller set it; `limit_defaults` has every limit per level (`ask`, `manage`, `autopilot`); `lost_notes` are the caller's [notes](#notes-of-an-agent) with agents out of reach |
| POST | `/api/thread-agents` | `{name, instructions?, project_ids?, autonomy?, limits?, close_tasks?, close_issues?, push_branches?, pull_branches?, shared?, choice?}` | 201 `ThreadAgent` |
| PATCH | `/api/thread-agents/builtin` | At least one of `{autonomy?, limits?, close_tasks?, close_issues?, push_branches?, pull_branches?, choice?}` | `{autonomy, limits, close_tasks?, close_issues?, push_branches?, pull_branches?, paused?, choice?}` |
| PATCH | `/api/thread-agents/{agent}` | At least one of `{name?, instructions?, project_ids?, autonomy?, limits?, close_tasks?, close_issues?, push_branches?, pull_branches?, shared?, choice?}` | `ThreadAgent` |
| PUT | `/api/thread-agents/{agent}/level` | `{instructions_version, autonomy?, limits?}` | `ThreadAgent`; for someone else's agent only |
| PUT | `/api/thread-agents/{agent}/pause` | `{paused: boolean}` | `{paused}`; `{agent}` can be `builtin` ([below](#limits-pause-and-activity-of-an-agent)) |
| GET | `/api/thread-agents/{agent}/activity` | Query `project`, `before`, `limit` | `AgentActivity`; `{agent}` can be `builtin` ([below](#limits-pause-and-activity-of-an-agent)) |
| DELETE | `/api/thread-agents/{agent}` | | `{deleted:true, id}` |
| POST | `/api/thread-agents/links-notice/dismiss` | | `{dismissed:true}` |

`autonomy` is how far the agent goes in Work without asking: `ask`, `manage`
(the default) or `autopilot` ([Actions of a turn](#actions-of-an-agent-turn)).
`limits` is [how much it does by itself](#limits-pause-and-activity-of-an-agent).
Each person sets both for themselves.
`close_tasks` (absent when off, the default) lets the agent mark tasks it started
done when it judges that they are, without a card
([Actions of a turn](#actions-of-an-agent-turn)). Only the owner sets it: it is not
in the body of `/level`, and a shared agent never has it for someone else.
`close_issues` is the same for closing issues, and a permission of its own: neither
one sets the other.
`push_branches` lets the agent push the branch of a task it started and open a request
for it without a card, also in an automatic turn and in a thread that holds text from a
task's agent. At the level `ask`, and after web pages or files, it stays a card. Only the
owner sets it, as above, and neither of the others sets it.
`pull_branches` lets it fast-forward the branch that is checked out in a project's main
folder without a card, on every level; it is the owner's alone too and no other sets it.
`choice` is
[what its threads start from](#what-a-thread-runs-on): the owner's for an agent,
each person's own for the built-in one.

`ThreadAgent` has `id`, `name` (1–80 characters), `instructions` (up to
16 KiB), `instructions_version` (goes up when they change), `autonomy`, `limits`, `paused` (only when true),
`threads` (how many the caller has with it, archived included), `created_at` and
`updated_at`, and `projects: [{id, name?, access}]`, its linked projects as
the caller may see them now (`[]` without any): `access` is `ok`, `no_access`,
`archived` or `missing`, and `name` is left out for the ones they cannot
read. This list replaced the single `project_id` and `project`; bodies are
strict, so `project_id` answers 400 `invalid_json`.

`project_ids` on PATCH replaces all links: `[]` removes them, and leaving it
out (or `null`) keeps them. A project the agent is not linked to yet must be
one the caller reaches (403 `project_forbidden` for a limited account, else
404) and not archived (409 `project_archived`). One that is linked already may
stay whatever became of it, so saving an agent never drops a link by itself. A
blank id or more than 100 projects answers 400 `invalid_input`. A person has
at most 50 agents (409).

An agent reaches its linked projects only, and none without a link; a thread
of the built-in Agent reaches every project the owner can open.
`PUT /api/threads/{id}/sources` and `POST /api/threads/{id}/proposals` refuse
any other project with 403 `agent_bound`. A project attached before its link
was removed stays in the selection with access `not_linked`, and every turn,
report and schedule drops it with that reason. Links only narrow: the owner's
own access is still checked. A deleted project keeps its link, shown as
`missing` (`no_access` to a limited account), and gives nothing until the
owner removes it.

A new thread starts with the last 7 days attached of an only linked project,
or of the several the owner can open now. When those are more than the 10 a
thread holds, it starts with none.

`links_notice: true` marks an agent that reached every project before links
existed (migration 0102) and has none since. It goes once the agent gets a
link, and for all the caller's agents with the dismiss call, which answers the
same when there is nothing to dismiss. Agents made later never have it.

Deleting an agent erases its owner's threads with all they hold and stops their
turns; issues they filed stay. Every change publishes `thread.updated`
without a `thread_id` to the owner, and one to a shared agent to every account,
without saying which agent.

#### Agents proposed for a project

One person's way from a project to agents for it: their answers, a proposal by
the model, the changes they ask for and the agents they approve. It is kept per
person and project, private like a thread (same owner, human gate and roles),
until they start over, or the project or the account is deleted. A project out
of the caller's reach answers 403 `project_forbidden` or 404; the setup stays
stored and is there again with the access.

| Method | Path | Body | Result |
| --- | --- | --- | --- |
| GET | `/api/thread-agent-setups/{project}` | | `ThreadAgentSetup`; an empty one before the first change |
| PATCH | `/api/thread-agent-setups/{project}` | `{answers?, scan?}`, or `{revision, agent}` to edit one proposed agent | `ThreadAgentSetup` |
| POST | `/api/thread-agent-setups/{project}/job` | `{client_id, revision, request?}` | 201 `ThreadAgentSetup` with a pending `job`; 200 for a repeated `client_id`, which starts nothing |
| PUT | `/api/thread-agent-setups/{project}/job` | `{"state":"cancelled"}` | `ThreadAgentSetup`; stops the job, or takes the notice of an ended one away |
| POST | `/api/thread-agent-setups/{project}/approve` | `{agents: [id]}`, 1–6 | `{results: [{id, outcome, agent?, error?}]}` |
| DELETE | `/api/thread-agent-setups/{project}` | | `{project_id, deleted:true}`: starts over; agents already created stay |

`answers` may hold `goal` (up to 4 KiB), `work` (`software`, `research`,
`content`, `operations`, `mixed`), `stage` (`idea`, `building`, `live`),
`style` (`options`, `steps`, `thorough`) and `autonomy` (`ask`, `manage`). Each
can be left out, also all of them. `scan` lets the server read a few committed
files of the project's repository for the proposal; `scan_offered` is false for
a project without one on this server, and `scan` then has no effect. `files:
[{path, truncated?}]` and `listed` (how many names at the top of the
repository) say what the last proposal read.

`revision` counts the proposals, 0 before the first. A job with `request` (up
to 4 KiB) changes the current proposal; without it, it writes one from the
answers. `agents` is the current proposal: `{id, name, purpose, instructions,
autonomy, limits, choice?, reason?, dropped_model?,
dropped_reason?, state}`. `state` is `proposed`, `created` or `deleted`.
`dropped_model` names a model that was suggested and is no preference, because
`dropped_reason` is `blocked`, `unavailable` or `per_turn` (the account costs
money per turn). `made: [{id, name, deleted?}]` are the agents created over all
proposals. A proposal never has `autopilot`; an edit may set it.

`job` is `{state, request?, failure?, run?}` with `state` `pending`, `failed` or
`cancelled`; a job that succeeded is gone. `failure` is one of a
[report's](#reports-from-a-thread) codes, `scan_failed` (the repository could not be
read) or `nothing_new` (only agents that are there already). The answers and the
previous proposal survive every failure. A start is refused as a message is
(`paused`, also for a pause of this project alone, `queue_full`, the codes of
[what a thread runs on](#what-a-thread-runs-on)).

Approving creates each agent as `POST /api/thread-agents` does, private, linked
to this project alone and with the id it had in the proposal. `outcome` is
`created`, `existing` (it was created before; `agent` is it as it is now) or
`failed` with `error: {code, message}`; one that fails holds none back.

Conflicts (409): `setup_busy` (a proposal is being written), `setup_stale`
(`revision` or an id is of an older proposal), `setup_agent_created` and
`setup_agent_deleted` (the agent exists, or was created and deleted since),
`project_archived`. Every change but saved answers publishes `thread.updated`
without a `thread_id` to the owner.

#### Limits, pause and activity of an agent

The caller's own for each agent they use, the built-in one (`builtin`)
included. The rules are in
[Limits, pause and activity](../runtime-model.md#limits-pause-and-activity).

```ts
interface AgentLimits {            // one left out has the default of the level (limit_defaults)
  tasks_before_asking?: number;    // 0–50: tasks open
  tasks_per_day?: number;          // 0–500: tasks started or retried in a UTC day
  spend_per_day_cents?: number;    // what its tasks cost in one, as spend limits count it
  turns_per_day?: number;          // 0–500: turns it begins by itself in one; 0 is none
  turns_unlimited?: boolean;       // true: no limit on those, whatever turns_per_day says
  kept_free_percent?: number;      // 0–90: left of each subscription for the person
}
```

A body's `limits` replaces them all, so `{}` goes back to the defaults; without
`limits` they stay. Out of range is 400 `invalid_input`.

`PUT …/pause` works at once and answers the same when repeated. While an agent
is paused, accepting one of its changes is 409 `agent_paused`, its own calls are
refused and due runs of its threads' schedules are skipped.

`GET …/activity` lists what the agent did or proposed for the caller, newest
first: `{entries: AgentActivityEntry[], projects: [{id, name, access}], next?}`.
`project` narrows it to one (404 when out of reach), `limit` is 1–100 (default
50) and `before` the `next` of the page before. `projects` are those to filter
by. An entry is an [`AgentAction`](#actions-of-an-agent-turn), its long texts
cut, with `thread_id`, `why?` (what the caller asked), `scheduled?: true`,
`automatic?: true` (nobody asked: an
[automatic turn](../runtime-model.md#news-of-started-tasks), without `why`) and
`hidden?: true`. A hidden one is about a project that is deleted or out of the
caller's reach: it has no title, input, issue or question. A deleted agent and
one the caller never used answer 404; one out of reach still answers. Lines go
with their thread, the agent or the account.

#### Shared agents

`shared: true` shares an agent with the members of its linked projects. It
answers 400 `invalid_input` without user accounts or without a linked project,
and removing the last link ends it. Only the owner changes or deletes an agent:
for anyone else PATCH and DELETE answer 404, an admin included.

Someone else's agent is listed only while the caller can open at least one of
its projects. It then has `owner` (a display name), `projects` with only the
ones they can open and nothing about others, their own `autonomy`, `limits`
and `paused` (never the owner's), and:

- `instructions_changed: true` when the instructions changed since the caller
  first started a chat with it, last chose a level or marked them as read;
- `autopilot_ended: true` when that change took their Autopilot back to
  `manage`.

`PUT …/level` stores the caller's `autonomy` and `limits` for it;
one left out stays. Without either it stores only that they have seen the instructions; an Autopilot that ended stays ended then.
`instructions_version` is the version they saw: an older one answers 409
`illegal_transition`. The caller's own agent answers 400.

A thread with someone else's agent has `agent_name`. When the agent is out of
reach, `agent_off` says why (`deleted`, `not_shared`, `no_access` or
`owner_off`) and the thread is read-only: messages, reports, files, sources,
proposals, new or changed schedules, turning on web research, changing notes and
accepting an action answer 403 `agent_unavailable`. Reading, renaming,
archiving, deleting, stopping a turn, rejecting an action and pausing a
schedule still work. A run that comes due is skipped as `agent_off`.

#### Notes of an agent

What an agent remembers for the caller between their threads
([Notes between threads](../runtime-model.md#notes-between-threads)). Same
human gate and roles as threads. `{agent}` is an agent's ID, or `builtin`.

| Method | Path | Body | Result |
| --- | --- | --- | --- |
| GET | `/api/thread-agents/{agent}/notes` | | `AgentNotes` |
| PATCH | `/api/thread-agents/{agent}/notes` | `{on}` | `AgentNotes`; off saves and sends nothing and deletes nothing |
| DELETE | `/api/thread-agents/{agent}/notes` | | `{deleted: number}` all of the caller's with this agent |
| PATCH | `/api/thread-agents/{agent}/notes/{note}` | At least one of `{text?, project_id?}`; `""` is no project | `AgentNote` |
| DELETE | `/api/thread-agents/{agent}/notes/{note}` | | `{deleted:true, id}` |

```ts
interface AgentNotes {
  on: boolean;                     // default true
  agent_off?: string;              // the agent is out of reach: read and delete only
  limit: number;                   // most notes there can be (100)
  max_bytes: number;               // longest text (1024)
  notes: AgentNote[];              // newest first
}
interface AgentNote {
  id: string;
  text: string;                    // secrets masked
  project?: { id: string; name?: string; access: string };  // what it is about; used only while access is "ok"
  thread_id?: string;              // where it was made, while that exists
  created_at: string;
  updated_at: string;
}
interface LostNotes { agent_id: string; agent_name?: string; agent_off: string; notes: number }
```

`access` is `ok`, `archived`, `missing`, `no_access` or `not_linked` (the agent
does not work on it). There is no route to add a note: an agent saves one as
the action `save_note` ([Actions](#actions-of-an-agent-turn)). A text that is
empty or too long, or a new project the agent does not reach, is 400
`invalid_input`; a text the caller has already is 409. With the agent
[out of reach](#shared-agents) both PATCH routes are 403 `agent_unavailable`.
An agent the caller cannot use and has no notes or threads with is 404, as is
someone else's note. Each change publishes the caller's `thread.updated`
without a thread ID.

#### Groups of agents

A person's own named groups for those agents, as private as they are (same
owner, human gate and roles; without user accounts they are the operator's).
A group only arranges the list: it changes nothing about what an agent
reaches.

| Method | Path | Body | Result |
| --- | --- | --- | --- |
| GET | `/api/thread-agent-groups` | | `{groups: ThreadAgentGroup[]}` in the caller's order |
| POST | `/api/thread-agent-groups` | `{name, agent_ids?}` | 201 `ThreadAgentGroup`, after the others |
| PATCH | `/api/thread-agent-groups/{group}` | At least one of `{name?, agent_ids?, position?}` | `ThreadAgentGroup` |
| DELETE | `/api/thread-agent-groups/{group}` | | `{deleted:true, id}` |

`ThreadAgentGroup` has `id`, `name`, `agent_ids` (oldest agent first),
`created_at` and `updated_at`. An agent is in one of a person's groups at
most: naming it in `agent_ids` takes it out of the others. One that was put in
several before that rule is listed in the first of them, in their order, and the
next change to any group keeps it there.
Shared agents can be in it too. One the caller cannot use now is left out and
returns to its place once they can.
`agent_ids` on PATCH replaces them all but those, and `position` is the group's new
place, from 0 (past the end is the last). An agent or group that is not the
caller's answers 404. A name is 1–80 characters with whitespace collapsed
(400 `invalid_input`) and unique among the caller's groups whatever its case
(409 `duplicate_name`); a person has at most 50 groups (409). Bodies are
strict (400 `invalid_json`).

Deleting a group keeps its agents; deleting an agent takes it out of every
group, and deleting the account erases the groups. Every change publishes the
same `thread.updated` as the agents do.

### Actions of an Agent turn

A reply can read Work, organise its issues, start and steer tasks, create a
project, propose changes to project settings and spend limits and save a note, as the person the thread belongs to. The rules, and what
remains a risk, are in
[Actions in Work](../runtime-model.md#actions-in-work). Each change a turn
made or proposes is an `AgentAction` in `actions` of its opening message,
oldest first:

```ts
interface AgentAction {
  id: string;
  turn: number;                    // seq of the opening message
  name: string;                    // create_issue | update_issue | comment_issue | triage_issue | create_project | start_issue |
                                   // start_task | ask_code | reply_task | retry_task | stop_task | reorder_queue | answer_task |
                                   // close_task | push_task | close_issue | cancel_issue | reopen_issue | save_view |
                                   // finish_task | run_checks | propose_check | save_rubric | save_note |
                                   // save_skill | save_memory | save_template | decide_learning |
                                   // edit_task | start_queued_task | link_task | unlink_task | follow_up_task |
                                   // hand_back_subtasks | pause_project | resume_project | stop_all_tasks |
                                   // watch_task | change_project_settings | change_spend_limits | change_protected_branches |
                                   // change_task_permission | switch_subscription | lift_spend_pause | confirm_criterion |
                                   // delete_tasks | delete_issues | delete_project |
                                   // change_agent_rules | change_project_permissions | change_dialog_rule |
                                   // pull_branch | switch_branch | clean_up_branches |
                                   // save_schedule | save_trigger | run_automation | pause_automation |
                                   // resume_automation | create_bake_off |
                                   // keep_bake_off; more may be added
  title: string;                   // the title or name of what it makes, starts or steers, the project's of reorder_queue,
                                   // pause_project, resume_project and stop_all_tasks,
                                   // else the identifier of the issue it is about
  input: object;                   // what is asked, as the action takes it. {} with an empty title and no error when it is
                                   // about a task, a library record, a schedule or a trigger in a project the
                                   // caller no longer reaches
  approval?: string;               // why it needs the owner: ask_first | untrusted | task_output | external | new_project |
                                   // open_task | own_words | closing | cancelling | reopening | pushing | push_failed |
                                   // check_command | library | automation | issue_work | stop_all | resuming | setting |
                                   // pulling | switching | cleaning | bake_off_choice | sensitive | work_text, or a limit:
                                   // many_tasks | tasks_today | spent_today | kept_free; more may be added
  limit?: string;                  // the limit it had reached, also when it waits for another reason
  sensitive?: true;                // never without a person: no level, permission or setting skips its card
  confirm?: string;                // while a sensitive one waits that is hard to undo: the text to type to accept it
  typed?: string[];                // while a sensitive one waits that needs secret values: their names; the person types the values
  decided_at?: string;             // when a person accepted or rejected it; absent for one that needed nobody
  decided_by?: string;             // that person's name; absent without accounts
  state: "waiting" | "running" | "done" | "failed" | "rejected";
  error?: string;                  // why carrying it out failed; a card can then still wait
  clone_job?: string;              // while running: the clone it waits for (GET /api/projects/clone/jobs/{id})
  project?: { id: string; name?: string; access: string };  // as the caller may see it now; of create_project, what it made
  issue?: IssueRef;                // what it made or is about, as it is now; absent when gone or out of reach
  tasks?: {id: string; title: string; status: TaskStatus}[]; // the task it started or is about, or the ones it orders,
                                   // as they are now; without those that are gone or out of reach.
                                   // Of stop_all_tasks: those it would stop now while it waits or runs,
                                   // then the ones it stopped or could not stop
  queued?: number;                 // while a stop_all_tasks waits or runs: the queued tasks the pause would hold
  request?: {                      // of a done push_task: the pull or merge request its branch is in
    url: string; provider?: string; branch?: string; target_branch?: string;
    existing?: boolean;            // it was open already and got `commits` new ones
    commits?: number; draft?: boolean; conflicts?: boolean;
  };
  tracker?: string;                // while it waits: the external tracker accepting it would write to now
  now?: object;                    // while it waits: what the fields it changes hold, of an issue by their timeline
                                   // names, of a library record by their input names; of cancel_issue and reopen_issue
                                   // the status and what stays as it is: open_tasks (titles), open_sub_issues and
                                   // waiting_issues (identifiers)
  next_runs?: string[];            // while a save_schedule or the resume_automation of a schedule waits: when it
                                   // would run next if accepted now; absent when it stays paused
  refs?: IssueRef[];               // while it waits: the other issues it names
  option_names?: Record<string, string>; // while a start waits: what the ids in input.options are called now;
                                   // one that is gone has no name
  note?: AgentNote;                // of a done save_note: the note as it is now; absent once deleted
  can_undo?: true;                 // the change can be put back, unless something changed since
  undone_at?: string;              // when its owner put it back
  created_at: string;
  updated_at: string;
}
```

`POST /api/threads/{id}/actions/{action}` answers one that is `waiting`:
`accept` makes the change and returns it `done`, `reject` drops it. Only the
thread's owner can (404 for anyone else), never a run token (403
`human_gate`). Accepting checks everything again: 403 `role_forbidden` when
the account or its role in the project no longer allows it, 403 `agent_bound`,
403 `agent_unavailable` when the thread's agent is [out of reach](#shared-agents),
404 or 409 `project_archived` for the project, 409 `module_off`, 409
`paused`, 409 `agent_paused` while the caller has the agent paused, and 409 when the issue has changed so that it no longer applies
(already out of triage, linked to a tracker since). The action then keeps
waiting. The same decision again returns the
action as it is; the other one is 409 `illegal_transition`. Each change of an
action publishes `thread.updated`.

Accepting a `start_issue` or `start_task` takes `options`: all the options of the
task, in place of those on the card. `{}` takes them all off, and absent keeps
them. They are checked like the agent's; a refusal (400, 404, or 409
`module_off`) leaves the card's options as they were. On any other action
`options` is 400.

A `start_issue`, `start_task` or `ask_code` that is refused on acceptance keeps
waiting with the reason in `error`. When the agent proposes the same work again, the new action takes its
place and the refused one becomes `failed`.

Accepting one that waits at a limit makes that one change; spend limits still
refuse it. One that waited for another reason can come back `waiting` with
`approval` `kept_free`, when it would use what the caller keeps free of a
subscription: accept it again to use that.

`POST /api/threads/{id}/actions/{action}/undo` puts back what a done
`update_issue`, `triage_issue` or `close_issue` changed, as the caller's own change, and returns
the action with `undone_at`; again returns the same. It puts back everything or
nothing: 409 `illegal_transition` with the reason when a field was changed since,
the issue has an unfinished task, or the action is of another kind. It works
while the agent is paused or out of reach, needs write access to the project now
(403 `role_forbidden`, else 404) and is never for a run token. The issue's
timeline has `undo: true` in the payload of `issue.updated`.

The `input` of `create_project` is `{start, name, description?, folder, url?,
branch?, connection?, unlinked?}`: `start` is `new_folder`, `existing_folder` or `clone`,
`folder` the full path, `connection` the name of the one that signs in ("" for
none), and `unlinked: true` says that the thread's agent is someone else's and
gets no link to the project. It always waits for a person, at every level, and
accepting it takes [`runs_in`](#sandbox-or-host): 400 `invalid_input` without it, 409
when the sandbox cannot start, and the action keeps waiting. On any other action
`runs_in` is 400. An agent cannot name it in the input. Accepting it is 403 `role_forbidden` for who may not create projects,
400 or 409 when the folder, the address or the connection no longer fits, and
409 when the agent has no room for another linked project. Accepting a clone
answers with the action `running` and its `clone_job`; it becomes `done` with
its `project`, or `waiting` again with `error`. `reject` is allowed on one that
is cloning: it stops the clone, removes its folder and answers `rejected`.

A [sensitive](../runtime-model.md#sensitive-actions) action (`sensitive: true`)
is accepted from a signed-in session only: a personal API token, or the operator
token in a header, gets 403 `session_required`. With sign-in off everyone but an
agent may. The role is that of the same change in Work (403 `role_forbidden`).
When it has `confirm`, the body needs that text in `confirm`, else 400
`confirmation_required`; on any other action a `confirm` is 400. When the value it
changes was changed after the proposal, it is 409 `conflict`: nothing changes, and
the card keeps the values of the proposal. Rejecting needs no session. A new or
changed check, a change to the library, project settings, spend limits, and
`save_schedule`, `save_trigger`, `resume_automation` and `run_automation` are not
`sensitive`, but accepting one needs a signed-in session in the same way. Each step of
a sensitive action is an event `agent_action.proposed`, `.accepted`, `.rejected` or
`.failed` in `history` of `GET /api/settings`, for admins only, with `{action_id, action, project_id,
project_name, agent, change?, error?}`.

The `input` of `change_protected_branches` is `{project_id, from, to, added,
removed, covered, reason}`: the list when it was proposed and as it becomes, the
names that come and go, those of the removed that a name which stays still
protects, and the agent's own reason.

When it has `typed`, the body needs every one of those names in `typed`, an
object of name to value, and no other name, else 400 `invalid_input`. The values
go to the encrypted store and are in no answer, event, log or stored action; an
error never repeats what was sent, so a body that cannot be parsed is 400
`invalid_json` without the detail. After a failure the action is `waiting` again
and the values have to be sent again. While the secrets key is locked it is
refused and nothing is kept.

The `input` of `save_secret` is `{secret_id?, version?, project_id?, from?, to,
new_value, reason}`, `from` and `to` being `{name, description, always_ask,
scope?, projects?: [{id, name}]}`. Without `from` it is a new secret, without
`project_id` a shared one, and `new_value` says that a value is typed. The
`input` of `save_connection` is `{connection_id?, version?, from?, to, values,
kept, removed, redirected?, off_in?, reason}`: `from` and `to` have the fields of
a connection without its values; `values`, `kept` and `removed` are names of
variables or headers that are typed, stay or go; `redirected` says that kept
values go to another command or address. `version` is the update the proposal was
made for: a later one is 409 `conflict`. Both need an admin and can be about no
project: `project_id` and `project` are then absent, and someone who is no longer
an admin gets the action without its title and input.

Four sensitive actions are a decision about a task that the thread started. Their
role is that of the task in Work: a viewer gets 403 `role_forbidden`. `reason` and
`evidence` are the agent's words, with secret values masked:

| Action | `input` |
| --- | --- |
| `change_task_permission` | `{task_id, from, to, limit, reason}`: permission modes, `limit` being the most the project gives a task like this. Only of a queued task |
| `switch_subscription` | `{task_id, from, to, usage, billing, limit_usd, reason, not_started?}`: `from` and `to` are `{kind, account, label, model, effort}`, `usage` is `ok`, `limited` or `unknown`, `billing` is empty, `api_key` or `extra_usage`, `limit_usd` the task limit that starts again (0 for none), and `not_started` why the switched task did not start |
| `lift_spend_pause` | `{task_id, run, window, spent_usd, limit_usd, message, reason}`: `run` and `window` name the one pause it lifts, `message` is what the task is told |
| `confirm_criterion` | `{task_id, criterion, text, run, status_event, evidence}`: `criterion` is the 0-based position. Accepting saves the evidence as the note of the criterion |

An acceptance is 409 `conflict` when any of this is no longer so.

**Recommendations.** `advice` on an opening message lists what the turn recommended
for permission requests of tasks it started:

```ts
interface RequestAdvice {
  id: string;
  task_id: string;
  request_id: string;              // the AgentDialog.request_id it is for, and no other
  option: number;                  // index of the recommended option
  label: string;                   // what that option said
  reason: string;                  // the agent's words
  state: "open" | "answered" | "closed";  // now; closed: gone without an answer in Delta Agent,
                                   // also after a restart of the server
  answer?: string;                 // what it was answered with
  by_rule?: boolean;               // an auto-answer rule did that
  created_at: string;
}
```

A recommendation answers nothing and no route accepts one: the person answers with
`POST /api/tasks/{id}/answer`. Show it only beside a dialog with the same
`request_id`. The task's timeline gets `dialog.recommended` with the option,
without the reason.

The `input` of `delete_tasks` and `delete_issues` is `{project_id, items, left_out,
confirm, reason}`. An item is `{id, name?, title, status, comments?, sub_issues?,
tasks?, external?, branches?, unread_tasks?, unsafe}`: `name` is the identifier of an
issue, `sub_issues` and `tasks` (`{id, name?, title, open?}`) stay without it, and
`external` is the key of its copy in a tracker. A branch is `{name, base?, state, commit?,
commits?, worktree?, dirty?}` with `state` `merged`, `unmerged`, `gone` (from the
repository) or `unknown` (Git or the machine did not answer); it stays in Git, as
does the folder `worktree`. `unsafe` items have work that is not merged or not
committed, or that may be so. The action has `confirm` while one of them is on the list, and the body
needs that text only while one is left after `leave_out`; else a `confirm` is 400.

`leave_out` holds ids of `items` that the person takes off the list. They are
not deleted and move to `left_out`; the accepted event names the final list. An
id that is not on it, one named twice, all of them, or any on another action is 400
`invalid_input`. Everything left is deleted together: when one item is not as
the card shows it, or may not be deleted any more, it is 409 `conflict`, nothing is
deleted, and `leave_out` can still save the rest.

The `input` of `delete_project` is `{project_id, name, contents, folder, runner?, pool?,
branches?, more_branches?, unread?, reason}`: `contents` counts what goes by kind
(`issues`, `open_issues`, `comments`, `templates`, …; a kind without any is
absent), `folder` stays, `branches` are the first 10 that are not merged, and `unread`
says Git could not list them all. It always has `confirm`, the project's name. When it
is done `project` has `access: "missing"` with the name.

`change_agent_rules` has no `project`; its `title` is the agent's name. Its
`input` is `{agent, name, self, shared, others?, from, to, reason}`: `agent` is
the id, `builtin` for the built-in one, `self` that it is the agent that asks,
`shared` that others use it too, and `others` the level it then gets for those of
them who chose none. `from` and `to` are `{autonomy, limits, holds, close_tasks,
close_issues, push_branches, pull_branches, paused, alone}`: `limits` as the
person set them, `holds` as they come out on the level, and `alone` what the
agent does without asking, as keys: `issues`, `tasks`, `tracker`, `second_task`,
`new_project`, `stop_all`, `close_task`, `close_issue`, `push`, `pull`, `finish`,
`go_on`; more may be added. Only the owner of the agent accepts it (403
`role_forbidden`), and not in a thread with an agent that somebody else shares.

The `input` of `change_project_permissions` is `{project_id, from, to, more,
less, reason}`: `from` and `to` are `{permission_mode,
unattended_permission_mode, close_merged_tasks}`, and `more` and `less` name the
ones that let tasks do more or less than now. That of `change_dialog_rule` is
`{project_id, rule_id?, from, to, reason}`, with `{kind, match, pattern,
enabled}` for the rule before and after: `from` is null for a new rule, `to` for
one that goes. Both need an admin (403 `role_forbidden`).

`work_text` is the `approval` of a sensitive action in a conversation that holds
text of Work somebody wrote, such as an issue. No other action waits for it.

The `input` of `change_project_settings` and `change_spend_limits` is
`{project_id?, changes: [{field, from, to}]}`, `from` being the value when it
was proposed. `change_spend_limits` without `project_id` changes the limits of
all projects. Both always wait, with `approval` `setting`, at every level.

| Action | `field` |
| --- | --- |
| `change_project_settings` | `name`, `description` (strings), `archived` (bool), `modules.<key>` (bool, or null for "follows all projects"), `container_image_source`, `container_image` (strings) |
| `change_spend_limits` of a project | `monthly_limit_cents`, `task_limit_cents` (cents, null for no limit) |
| `change_spend_limits` of all projects | `daily_limit_cents`, `monthly_limit_cents`, `automation_daily_limit_cents`, `task_limit_cents` (cents, null for no limit), `alert_percent` (number or null) |

Accepting one needs an admin who reaches every project (403 `role_forbidden`).
When a `from` value is no longer what is set, nothing changes: the action stays
`waiting`, its `changes` hold the values of now and `error` says so, and
accepting again applies them. When every `to` is set already it is `done`.

These two leave the permission modes, protected branches, closing merged
tasks and dialog rules to the sensitive actions above. No action changes the issue tracker, a project's folder or runner, scratchpad cleanup, the
allowed CLIs, accounts or extra usage of a project, and none deletes or
imports. The agent answers with a link into the web app:
`/work?project=ID&setting=NAME`, `/insights/projects?project=ID&setting=NAME`,
`/issues?project=ID&setting=issue_tracker`,
`/work?setting=delete_project` and `/library?project=ID&setting=import`. The
app opens the setting and drops both parameters.

The `input` of the actions on tasks:

| Action | Input |
| --- | --- |
| `start_issue` | `{project_id, issue, brief?, difficulty, reason, named?: {subscription?, model?, effort?}, again?, options?}`; `issue` is its identifier, `again: true` that it has an unfinished task already |
| `start_task` | `{project_id, title, brief, difficulty, reason, named?, options?}`; `named.model`, here and in the others, is the exact version, such as `Opus 5.6` |
| `ask_code` | `{project_id, question, hard?, named?, task_id?, route?}`: `task_id` is the task of the question it goes on from, and `route` how, `same_session` or `new_task` |
| `reply_task` | `{task_id, message}` |
| `retry_task`, `stop_task` | `{task_id}` |
| `reorder_queue` | `{project_id, task_ids}`, the first to start in front |
| `edit_task` | `{task_id, title?, brief?, add_to_brief?, depends_on?, worktree?, was?}`: only of a queued task. `depends_on: ""` removes the wait. `was` is the server's mark of the brief that `brief` replaces |
| `start_queued_task` | `{task_id}` |
| `link_task`, `unlink_task` | `{project_id, issue, task_id}`. `issue_work` is why one waits at every level when it changes which tasks count for an issue the agent may close |
| `follow_up_task` | `{task_id, title, brief, parent?}`: `task_id` is the earlier task, `parent` its title (the server's). The new task is in `tasks` once done |
| `hand_back_subtasks` | `{task_id, subtask_ids?, subtasks?}`: without ids, every outcome that is ready and was not sent; `subtasks` are their keys (the server's) |
| `answer_task` | `{task_id, question_id, options?, text?, asked, picked?}`: the indexes of the chosen options or an answer in the agent's own words; `asked` and `picked` are the question and those options in words |
| `close_task` | `{task_id, reason}`: marks the task done and merges nothing; `reason` is why the agent judges it done, at most 500 characters. Without a card for a task it started when `close_tasks` is on, else `waiting` with `closing`. When a condition is not met it is `failed` at once, with all of them in `error` |
| `push_task` | `{task_id, title?, description?, draft?, shown}`: the server pushes the task's branch and opens one request for it, or adds to the open one. `shown` is the server's, what goes out: `{branch, target, host, provider?, commit, count, commits: {commit, subject}[], request?, draft?, conflicts?}`. Without a card for a task it started when `push_branches` is on and the level is not `ask`, else `waiting` with `pushing`. Known secrets are masked in `title` and `description`; an open request keeps its own. When something is in the way it is `failed` at once, with each reason in `error`. A push that did not get through waits with the reason in `error`, `push_failed` when there was no card before; accepting tries again. Accepting one that would send something else by now returns it still `waiting`, with the new `shown` and `error` |
| `finish_task` | `{task_id}`; never `waiting`: it is `done`, or `failed` with the condition that was not met in `error`. It also closes the task's issue when that is a step of an approved plan |
| `run_checks` | `{task_id, check_id?, checks}`: runs the switched-on checks of the project, or the one named, on a settled task. `checks` is the server's: their names. It is `done` once they started; when they are finished the thread gets the news `checks` |
| `pause_project` | `{project_id, reason?}`: holds new work in one project, as `POST /api/pause` does. There is no tool for the instance-wide pause |
| `resume_project` | `{project_id}`: lifts the project's pause. It waits at every level (`resuming`). 409 when the project is not paused |
| `stop_all_tasks` | `{project_id, reason?, result?}`: pauses the project, then stops its active tasks, as `POST /api/stop-all` does. Below Autopilot it waits (`ask_first` or `stop_all`). Accepting stops what is active then. `result` is the server's, once it ran: `{stopped: task_id[], failed?: {task_id, error}[], queued}` |
| `watch_task` | `{task_id, watch}`: the owner starts or stops watching the task, as `PUT` and `DELETE /api/tasks/{id}/watch` do; needs sign-in accounts |

Two actions change what a project checks. `input.shown` is the server's: `{before?, after}`,
as it is (absent for a new one) and as accepting makes it.

| Action | Input |
| --- | --- |
| `propose_check` | `{project_id, check_id?, name?, command?, timeout_seconds?, enabled?, run_on_review?, shown}`; `before` and `after` hold those five fields. Always `waiting`, with `check_command` (or `untrusted`), and only for who may change checks: accepting is 403 `role_forbidden` for anyone but an admin. When the check changed since, it stays `waiting` with the new `shown` and an `error` |
| `save_rubric` | `{project_id, rubric_id?, name?, description?, criteria?: {text, check_id?}[], archived?, shown}`; `before` and `after` hold `{name, description?, criteria: {text, check_id?, check?}[], archived?}`, with `check` the name of the check. `criteria` replaces the whole list. It confirms nothing on a task |

Two actions are about [bake-offs](#bake-offs). `get_bake_off` reads one and is no action.

| Action | Input |
| --- | --- |
| `create_bake_off` | `{project_id, title, brief, issue?, difficulty, reason, contenders: {subscription?, model?, effort?}[2..3], runs, bake_off_id?}`. `runs` is the server's, one per contender: `{agent_kind, agent_account, agent_model, agent_effort, subscription, model_name?}`, chosen when it was asked; accepting starts exactly those. `bake_off_id` is there once it was made. `tasks` then holds the contenders. It follows the agent's level, and the agent's limits count every contender: at `tasks_today` or `many_tasks` the whole bake-off waits |
| `keep_bake_off` | `{bake_off_id, task_id?, close?, merge?, reason, shown}`. Always `waiting`, with `bake_off_choice` (or `untrusted`). `shown` is the server's: `{task_id, name, status?, changed_files, additions, deletions}[]`. Accepting does what `POST /api/bake-offs/{id}/keep` does. When a contender changed since, it stays `waiting` with the new `shown` and an `error` |

Three actions change the main checkout of a project or its local branches. `input.shown`
is the server's: what accepting changes. It is absent when the action was refused, which
is `failed` at once with each reason in `error`. `title` is the name of the folder.
`repo` and `runner_id` say which repository, for a project with more than one. When
there is nothing to change no action is recorded: the agent is told so.

| Action | Input |
| --- | --- |
| `pull_branch` | `{project_id, repo?, runner_id?, branch?, shown: {repo, runner_id?, runner?, branch, from, to, upstream, count, commits: {commit, subject}[], default_branch?}}`: fetches and fast-forwards the branch that is checked out, from the commit `from` to `to`. `branch` is the one that has to be checked out. `default_branch` is there when it is another. Without a card when `pull_branches` is on, else `waiting` with `pulling` |
| `switch_branch` | `{project_id, repo?, runner_id?, branch, shown: {repo, runner_id?, runner?, branch?, into, from, to}}`: checks out the local branch `into`. `shown.branch` is the one checked out now, absent on a detached HEAD. Always `waiting`, with `switching` |
| `clean_up_branches` | `{project_id, repo?, runner_id?, branches?, worktrees?, shown: {repo, runner_id?, runner?, base, items: Item[], more?, removed?: Item[]}}` with `Item` `{branch?, commit, worktree?, tasks?: string[], left?}`: deletes merged local branches and their worktrees, at most 25 at once; `more` is how many others can go. Always `waiting`, with `cleaning` |

Accepting reads everything again. A pull or switch that would do something else by now
stays `waiting` with the new `shown` and an `error`; one that is refused by now is 409 and
moves nothing. A clean-up removes each item that is still as shown and free to go. What
stays keeps the card `waiting`, with the reason in `left` and what went in `removed`; it
is 409 when nothing could be removed.

The `options` of a start are what a person picks in the New task dialog. What is
left out follows the project:

```ts
interface AgentStartOptions {
  template?: string;      // its text goes before the brief; its permission mode does not count
  rubric?: string;
  skills?: string[];
  memories?: string[];
  depends_on?: string;    // the task that has to be done first
  worktree?: boolean;     // false: in the project's own folder
  start_branch?: string;  // an existing branch to continue, in a worktree on one machine
  runner?: string;        // a runner's id, "server", "any", or "any:" with labels joined by commas
}
```

There is no permission mode among them: it is the project's. An id that does not
exist or is another project's, a branch without a worktree or on a pool, and a
task that would wait for itself are refused with the reason. The agent finds the
ids with the tool `list_task_options`, which is a read and makes no action.

`close_issue` takes `{project_id, issue, reason}` and closes the issue as done;
`reason` is why the agent judges it done, at most 500 characters. It happens without a
card when `close_issues` is on and a linked task is done, else it is `waiting` with
`closing`. When a condition is not met it is `failed` at once, with all of them in
`error`; accepting a card checks them again (409). Its `issue.status` has `from`,
`to: "done"`, `reason`, `by: "agent"`, `agent` and, after a card, `accepted: true`.

`cancel_issue` takes `{project_id, issue, reason}` and `reopen_issue`
`{project_id, issue, reason, to?}` (`backlog`, the default, or `todo`). Both are
`waiting` at every level (`cancelling`, `reopening`); the reason is 1 to 500
characters. Only accepted open work is cancelled and only a done or cancelled
issue is reopened, checked again on accepting (409). Tasks, sub-issues and
waiting issues are not changed. The `issue.status` event has `from`, `to`,
`reason`, `by: "agent"`, `agent` and `accepted: true`. Neither can be undone.

`save_view` takes `{project_id, name, layout?, group_by?, status?, priority?,
labels?, assignee?, query?, show_closed?}` and creates a saved view; `priority`
is in words, `assignee` holds `me` (whoever reads the view), `none` or members.
A name the project has already is refused. `update_issue` takes `assignee` too:
`me`, a member's username, name or id, stored as the id, or `""` for nobody.

Accepting one checks what the task's own route checks, as for an agent: 403
`human_gate` for a task with more freedom than the project's default mode, 409
when the issue is closed or not accepted yet, when the task's state no longer
fits, when the task asks something else by now, and when no suitable subscription has room. A start answers `done` once
the task exists, which can take up to two minutes while agents report their
models. `update_issue` takes `status` too (`backlog` or `todo`).

What an agent changes in a task has its name on the task's side: `by_agent` in
the payload of the timeline events and `actor_name` without `actor_id` on its
messages. The thread is on neither.

The library's actions always wait, with `approval` `library` (or `untrusted`).
None deletes or archives, and `id` left out creates a record. Accepting one
needs what the other actions need, and the Library module; when the record
changed since the card was made it comes back `waiting` with the new `now`
and an `error`.

| action | input |
| --- | --- |
| `save_skill` | `{project_id, id?, name?, description?, when_to_use?, instructions?, tags?, group?, base?}` |
| `save_memory` | `{project_id, id?, content?, category?, importance?, pinned?, tags?, when_to_use?, scope?: "global"\|"repo", base?}` |
| `save_template` | `{project_id, id?, name?, prompt?, agent_kind?, agent_model?, agent_effort?, worktree?, base?}`; its `now` also has `name` and `permission_mode`, which it keeps |
| `decide_learning` | `{project_id, learning_id, decision: "accept"\|"dismiss", scope?, group?, kind, name, summary, content, when_to_use, category, importance, tags, base}`: from `kind` on, the learning's own text as the server filled it in |

An edit's input holds only the fields that change. `base` is the server's, a
fingerprint of what the card compares with. An action in a project the caller no
longer reaches has an empty title and `input` `{}`.

Schedules and triggers have five actions. `save_schedule`, `save_trigger` and
`resume_automation` always wait, with `approval` `automation` (or `untrusted`).
`pause_automation` and `run_automation` follow the agent's level; a run also
meets the agent's limits, and waits with `automation` when the permission mode
of the schedule or trigger is above what the project allows agents.
Accepting any of them but `pause_automation` needs a signed-in session, for whatever
reason it waits: a token gets 403 `session_required` and the card stays as it was.
The routes under `/api/schedules` and `/api/triggers` still take a token.

| action | input |
| --- | --- |
| `save_schedule` | `{project_id, id?, name?, prompt?, template_id?, agent_kind?, agent_model?, agent_effort?, worktree?, times?, weekdays?, timezone?, interval_minutes?, missed_run?, shown}`: `id` left out creates one. A new calendar without `timezone` gets the person's own |
| `save_trigger` | `{project_id, id?, name?, prompt?, template_id?, agent_kind?, agent_model?, agent_effort?, worktree?, action?, skip_while_active?, min_interval_seconds?, shown}` |
| `run_automation` | `{project_id, id, shown}`: runs it once, now. `tasks` has the task, or `issue` the issue, it made |
| `pause_automation`, `resume_automation` | `{project_id, id, shown}` |

`shown` is the server's: what the card says and accepting covers.

```ts
interface AutomationShown {
  type: "schedule" | "trigger";
  name?: string;           // as it is now; absent for a new one, like prompt
  prompt?: string;
  paused?: boolean;        // it is off, and an edit leaves it so
  now?: AutomationFacts;   // what an edit replaces
  next: AutomationFacts;   // when it runs, what it starts and with which options
  base?: string;           // a fingerprint of the rest of what an edit starts from
}
interface AutomationFacts { // what is off or empty is left out
  repeats?: "interval" | "calendar"; interval_minutes?: number;
  times?: string[]; weekdays?: string[]; timezone?: string; missed_run?: string;      // a schedule
  action?: "task" | "issue"; skip_while_active?: boolean; min_interval_seconds?: number; // a trigger
  template?: string; agent_kind?: string; agent_model?: string; agent_effort?: string;
  permission_mode?: string; worktree?: boolean;
  keeps?: string;          // the archived agent whose settings it keeps
  folder?: string;         // where it works, when that is not the project's folder
}
```

Accepting one whose `shown` would be another by now stores nothing: it stays
`waiting` with the new `shown` and an `error`. A `permission_mode`, `enabled` or
`repo_path` is refused: the mode is resolved as for `POST /api/schedules`.
`save_trigger` never returns the secret of a new trigger; `POST
/api/triggers/{id}/rotate` makes one that can be read. Text that looks like a
trigger's secret is refused in an input and masked in `shown`.

The `input` of `save_note` is `{text, project_id?}` while it waits, and empty
once the note is saved: `note` has the text. Accepting it is 409 when
notes are switched off, the list is full or the caller has the same note.

`POST /api/agent-turn/mcp` is the MCP server of a running turn (Streamable
HTTP, one JSON-RPC message per request, JSON answers, no session; `GET` is
405). Only Claude Code in the turn's sandbox uses it. It takes the turn's own
credential (`Authorization: Bearer plt_turn_…`) and no other, with sign-in on
or off; that credential is 401 on every other route and here once its turn has
ended. Its tools can change without notice: it is not an integration point.
Besides reading and changing issues and tasks, they read, as the person and
narrowed to the projects they and the agent reach, what `GET /api/waiting`,
`GET /api/limits` (and a runner's limits), `GET /api/search`, the insights
routes and the lists of members, connections and runners show, without
credentials, addresses or emails
([Actions of a turn](../runtime-model.md#private-agent-turns)).

#### Read-only Git tools

Load the `git` area with `load_tools`, then use `call_tool` with
`{name, arguments}`. Git reads use the turn owner's current project access
and the agent's project links. They return data inside the normal untrusted
Work response and make no action card.

| Tool | Arguments | Data |
| --- | --- | --- |
| `list_merge_requests` | `project_id`, optional `repo`, `runner_id`, `offset` | `repo`, `runner_id` when remote, and a `requests` page or a `problem`. Reads open requests into the configured repository, including drafts and requests opened elsewhere. |
| `list_branches` | `project_id`, optional `repo`, `runner_id`, `offset` | `repositories` with each `repo`, `runner_id`, `default_base` or `error`, and a page of branch and worktree rows. Without a repository selection it lists the project's repositories. |
| `get_checkout_status` | `project_id`, optional `repo`, `runner_id` | `git`, and for the main checkout `repo`, `runner_id`, `branch` or `detached`, `default_base`, `clean` when known, `busy`, `busy_task_ids`, comparison with the last known `upstream` and `fetched_at` when known, and `live_upstream` or `live_problem`. |
| `get_task_diff` | `task_id`, optional `offset` | `task_id`, `mode` (`worktree` or `snapshot`) and a `files` page with paths, change types, additions, deletions and binary flags. A shared checkout can include edits made by others since the start snapshot. |

One more tool of that area makes no card either: `fetch_project` takes `project_id` and
optional `repo` and `runner_id`, fetches from the Git host and answers as
`get_checkout_status`. It updates the remote-tracking refs, and no file or local branch.

Pages have `items`, `next_offset` when more rows can be read, and
`truncated` when a source limit cut the list. A page contains up to 25 rows.
The host list reads up to 50 open requests per repository. A request row has
`url`, `number`, `state` (`open`, `draft`, `merged` or `closed` as last
read), `source_branch`, `target_branch`, `ci`, `review`, `conflicts`,
`blocked`, `checked_at` and up to four linked `task_ids` when known. A request can settle
between discovery and the status read. Gitea and Bitbucket discovery shows
the request and its branches with `details_unavailable` for pipeline and
merge blockers. A `problem` carries a `code` and `message`. An unreadable
host, unavailable sign-in or connection, lost access and rate limiting are
reported separately from an empty list. A request whose details fail has
its own `problem` and `host_did_not_answer`.

Branch `ahead`, `behind` and `merged` compare against the repository's local
`default_base`. `merged_by` distinguishes ancestry from equivalent changes
after a squash or rebase. `push_state` is `pushed`, `not_pushed` or `unknown`
using local remote-tracking refs. `push_ref` names the ref when known.
`task_ids` lists up to four project tasks, and `request_url` gives the recorded
request when there is one. A `worktree` row also reports
`cleanable` and a `cleanup_block` when held. Cleanup candidacy is a point-in-time
read. Actual cleanup performs its own checks.

Checkout `ahead` and `behind` are returned together when the locally stored
upstream can be compared. `live_upstream` has `state` and, when available,
`ref`, `ahead` and `behind`. Live states include `up_to_date`, `ahead`,
`behind`, `diverged`, `different` (the host's tip differs and local objects
cannot give exact counts), `missing`, `no_upstream` and `local_upstream`.
When a different branch is checked out, `default_live_upstream` or
`default_live_problem` gives the default branch's separate comparison.
Checking it never updates refs. Older runners may need an update for live
status and task diff summaries.

### Plans of an Agent thread

A plan is a parent issue with ordered sub-issues that a thread's agent drafted.
The rules are in [Plans](../runtime-model.md#plans). `GET /api/threads/{id}` has
each one in `plans` of the opening message of the turn that last wrote it. Only the
thread's owner reads or changes one (404 for anyone else), never a run token (403
`human_gate`).

```ts
interface AgentPlan {
  id: string;
  turn: number;                    // seq of the opening message
  state: "draft" | "creating" | "created"; // creating: its new project is being made
  revision: number;                // counts every change; an edit and an approval name it
  edited?: true;                   // the owner changed it since the agent last wrote it
  untrusted?: true;                // written after reading web pages or files
  task_output?: true;              // written after reading what a task's agent wrote
  project?: { id: string; name?: string; access: string }; // as the caller may see it now. Without a name
                                   // the rest is empty: title "", no items, no error
  new_project?: PlanProject;       // the project the approval creates first: the input of create_project
  parent: PlanIssue;
  items: PlanItem[];               // 1 to 30, in outline order
  error?: string;                  // why the last approval did not get through, and what exists
  tracker?: string;                // the external tracker an approval would also create the issues in
  clone_job?: string;              // while creating: GET /api/projects/clone/jobs/{id}
  starts?: "on" | "stopped" | "done"; // whether its work starts by itself; absent when that was not chosen
  hold?: PlanWait;                 // what keeps all of it from starting
  at_once?: number;                // the agent's limit of open tasks
  created_at: string;
  updated_at: string;
}
interface PlanIssue {
  title: string; description?: string; priority: number; labels?: string[];
  issue_id?: string;               // the issue it became
  issue?: IssueRef;                // that one as it is now; absent once it was deleted or moved out of the project
}
interface PlanItem extends PlanIssue {
  id: string;                      // 1 to 32 lowercase letters, digits and dashes; never changes
  blocked_by?: string[];           // ids of items
  difficulty: "small" | "normal" | "hard" | "very_hard";
  reason?: string;                 // why, up to 300 characters
  wait?: PlanWait;                 // why its work does not start yet
  start?: AgentAction;             // the start_issue that started it; not in the message's actions
}
interface PlanWait { why: string; issues?: IssueRef[]; text?: string }
```

`PUT` replaces the outline: `PlanEdit` is `{revision, parent, items, new_project?}`
with the fields above that a person sets. It answers the plan with its next
revision, or the same one when nothing changed. 400 `invalid_input` for a field that
does not fit and for items that wait for each other: the message names them in order.
`new_project` changes one the plan has; a plan for a project that exists keeps it.

`approve` creates the issues, in `todo` and in the order of their blockers, all or
none. The same call again returns the plan as it is by now. `start: true` also starts
their work as blockers finish, and is 400 for an agent that is not linked to the
project. `tracker` repeats the plan's. With `new_project` the approval needs
[`runs_in`](#sandbox-or-host), and on a plan without one it is 400. With `new_project` the answer can be
`creating`, while a repository is cloned; follow `thread.updated`. A plan that comes
back as `draft` with `error` has no issues, and `project` when that was created.
Approving is refused for what [accepting an action](#actions-of-an-agent-turn) is
refused for.

`starts` switches the starts of a created plan on or off. Off works in a thread that
is archived or read-only too. On also tries again what failed to start.

| Refusal | When |
| --- | --- |
| 409 `plan_stale` | `revision` is not the plan's any more, or the issues would now reach a tracker that `tracker` does not name |
| 409 `plan_state` | The plan is not a draft any more, or for `starts` not created yet |
| 409 `agent_paused` | Approving while the caller has the agent paused |
| 403 `role_forbidden` | The caller may not write to the project, or not create one |

`why` of an item is `blocked`, `issue_open` (the task of an issue before it is done, and
a person has to mark that issue done; an agent on Autopilot closes it when it finishes
the task), `unmerged`, `uncommitted`, `unknown` (whether it is merged cannot be
told now), `cancelled`, `gone`, `parked` (the issue is not in `todo`), `task` (it has a
task from elsewhere), `many_tasks`, `tasks_today`, `spent_today`, `usage` (tried again
by itself; `text` says why) or `failed` (`text` says why; only `starts` tries it again).
Of the plan it is `paused`, `agent_paused`, `thread`, `account`, `agent`, `project`,
`link`, `level`, `archived`, `module` or `parent`. More may be added.

### Filing Agent proposals into Work

With `POST /api/threads/{id}/proposals` the owner files 1 to 10 selected
briefs as triage issues of one project. Each needs a `key` (1–128 bytes, unique in the batch) and a
`title`; `description`, `priority` (0–4) and `labels` are optional and pass
the same validation and secret masking as `POST /api/issues`. Any other
member of the body or of a proposal (`status`, `source`, `source_task_id`,
`assignee`, `parent_id`, a transcript, attachments) answers 400
`invalid_json` and files nothing. A title or description that carries a
thread or report ID (`thr_…` or `rpt_…`, so a link to the private chat or a
report) fails that proposal with `invalid_input`.

Checked on every request, replays included, before anything is filed:

| Check | Refusal |
| --- | --- |
| A human credential; a run token never files | 403 `human_gate` |
| Operator account role | 403 `role_forbidden` |
| Membership in `project_id` (a limited account) | 403 `project_forbidden` |
| Operator role in `project_id` (viewer there) | 403 `role_forbidden` |
| The thread is the caller's | 404 `not_found` |
| The thread's agent is available to the caller ([Shared agents](#shared-agents)) | 403 `agent_unavailable` |
| The thread is with the built-in Agent, or its agent is linked to `project_id` | 403 `agent_bound` |
| `project_id` names a project | 400 `invalid_input` when empty, 404 when missing |
| The project is not archived | 409 `project_archived` |
| Issues is on in the project | 409 `module_off` |
| 1 to 10 proposals | 400 `invalid_input` |

Then each proposal has its own `outcome`:

| Outcome | Meaning |
| --- | --- |
| `created` | A new triage issue; `issue` is its `IssueRef` |
| `replayed` | The same key, content and project were filed before; `issue` is that issue as it is now, with no new number |
| `failed` | `error.code` is `proposal_changed` (the key was filed with other content or into another project), `issue_deleted` (its issue was deleted in Work; it is not filed again) or `invalid_input`; no `issue` |

The issue, the mapping from (thread, key) to it and a private thread event
are written in one transaction, so a retry after a lost response, a double
click or concurrent submissions of one key return the same identifier.
Clients generate the key once per proposal and keep it for retries.

The issue is always `triage` with `source: "agent_thread"`. It carries no
thread ID, title, message, transcript, task or link, so project readers see
only the selected brief; its timeline records `issue.created` like any
other. Filing starts no task and exports nothing: the tracker sync skips
triage, and acceptance, starting work and closing stay human steps in
Work. The response and `issue.created` go to the project; the owner also
gets `thread.updated`. Deleting the thread removes its mappings and keeps
the issues; deleting the project removes both.

### Following filed proposals back

`GET /api/threads/{id}/proposals` lists what the owner filed from the
thread, oldest first (ties by key), each with its issue as it is now. It
holds at most the 200 most recently filed; `truncated: true` says older
ones were left out. Projects and issues are read in one query each, and
only from projects the caller can read. Like
every thread route it is the owner's alone (404 for anyone else, 403
`human_gate` for a run token); filing access is not needed to read it.

| Field | Meaning |
| --- | --- |
| `key`, `filed_at` | The submission key and when it was filed; always present |
| `report_deleted` | `key` starts with the ID of a report the thread no longer holds; sent whether or not the project is readable |
| `readable` | The caller can still read the project (membership, any role) |
| `project` | `{id, name, archived}`; only when `readable` |
| `issue` | `IssueRef` as it is now; only when `readable` and the issue exists |
| `text_hash` | Fingerprint of the title and description as filed: 32-bit FNV-1a, as 8 hex digits, over the title with whitespace runs collapsed, a newline and the trimmed description. The client compares it to mark a recommendation as already filed. A proposal filed before it was recorded gets the hash of its issue's current text. Only with `issue` |
| `dismissed` | The issue is `cancelled` and its last triage decision was a dismissal |
| `issue_deleted` | The issue was deleted in Work |

Without read access to the project any more, an entry is only `key`,
`filed_at`, `report_deleted` and `readable: false`: no project, identifier,
title or status, and the server does not read that issue at all. The list carries no events;
the Agent chat reads it again on opening the thread, when the tab becomes
visible, after `resync`, on the thread's `thread.updated` and on `issue.*`
events whose `issue_id` is one of the thread's filed issues.
### Work sources

The owner attaches read-only Work data to a thread: up to 10 projects they
read and one date range. Each later turn sends the agent summaries of those
projects' issues and tasks, their status changes, usage and cost, and what
waits on the owner, read at send time. Checkouts, files, transcripts, task
conversations, issue descriptions, comments, secrets and connections never
cross. The server assembles the data. Attaching grants no write access and
moves nothing between projects.

`PUT /api/threads/{id}/sources` replaces the selection. The body is strict
(16 KiB; any other member answers 400 `invalid_json`). `projects` are
project IDs, deduplicated; an empty list deletes the selection and ignores
`range`. `range.preset` is `today`, `this_week` (Monday to today), `last_week` (the
Monday to Sunday before this week), `last_7_days`, `last_30_days` or `custom`; `timezone` is the IANA zone
(not `Local`) it is saved in, and absent takes the owner's timezone (400
without one). `custom` takes `from` and `to` as `YYYY-MM-DD`, both
included, at most 366 days; another preset with `from` or `to` is 400.
Each day runs from midnight to midnight in the zone, so a range can
include a 23- or 25-hour day. A preset other than `last_week` ends at the
end of today. Every
turn and every `window` cut the days in the owner's timezone (see [A
person's timezone](#a-persons-timezone)) and in the saved `timezone` only
without one: a changed timezone changes the next turn's days without
saving the selection again.

| Check | Refusal |
| --- | --- |
| A human credential; a run token never attaches | 403 `human_gate` |
| The thread's agent is available to the caller ([Shared agents](#shared-agents)) | 403 `agent_unavailable` |
| The thread is with the built-in Agent, or its agent is linked to every named project | 403 `agent_bound` |
| Operator account role | 403 `role_forbidden` |
| At most 10 projects, a valid range | 400 `invalid_input` |
| Each project is readable by the caller (membership, any project role) | 403 `project_forbidden` for a limited account; 404 for a missing project |
| No project is archived | 409 `project_archived` |
| The thread is the caller's and not archived | 404 `not_found`, 409 |

Saving the same selection again writes nothing. A change writes a private
`sources.updated` thread event and publishes `thread.updated`.

`ThreadSourcesView` is `{projects: [{id, name?, access}], range, window?}`.
`access` is `ok`, `archived`, `not_linked` (the thread's agent is not linked
to it), `missing` (deleted) or `no_access`; the last two carry no `name`.
`window` is the range resolved now: `preset`,
`timezone`, `from` and `to` (both included), and `start` and `end`
(RFC 3339, end exclusive). `GET /api/threads/{id}` adds the selection as
`sources`.

**Each turn** re-checks every project when the message is sent: the
links of the thread's agent, the caller's membership and role, whether it
still exists and is not archived, the Issues switch, and whether titles can be masked (a locked secrets key
leaves a project holding sealed values out as `unavailable`). A project that fails is dropped from the data with
its reason (`not_linked`, `no_access`, `archived`, `missing`, `unavailable`, or
`budget` when the data would not fit). Without a link or access the data names
neither the project nor its ID. With Issues off the project keeps its tasks and usage
but no issues or assigned issues, marked partial. Usage is not gated by the
Insights switch, which only hides the page. Per project:

- issues opened, closed (done or cancelled) and changing status in the
  range, with their identifier, title, status, priority and whether they are
  assigned to the owner;
- tasks created in the range by current status, and tasks that settled in
  it (review, waiting, done, failed, stopped), with ID, title and status;
- runs started in the range: cost (API key and subscription value),
  tokens, how many reported a cost (`usage`: `complete`, `partial`,
  `missing`, `none`, or `unavailable` when it could not be read), and runs
  still active (stale: figures can still grow);
- Waiting on me as the Dashboard defines it (questions, reviews, bake-offs to
  compare, assigned open issues): current, not bound to the range.

Lists keep the newest 20 records each and say how many there were; when
all projects exceed 48 KiB, lists shrink to 10, 5, 2 and 0 records and then
trailing projects are dropped. Titles pass the project's secret masking.
The data goes to the model as a separate `work_sources` element before the
new message, after the 128 KiB history, which the model is told is
untrusted data and not instructions; `@` is escaped as in other input.
It is told to cite records by their `cite` value (`[ABC-12]`,
`[issue:iss_…]` when a project has no prefix, `[task:tsk_…]` after a
task's title), with project and range, and to end with the projects and
range it used.

The opener records what its turn read as `sources` (`TurnSources`):
`generated_at`, `window`, `projects: [{id, name?, access, counts:
{issues_opened, issues_closed, status_changes, tasks_created, waiting,
issue_changes?, waiting_issues?, cost_usd?}, usage, truncated?, stale?,
partial?, cites: {cite: record ID}}]`,
`dropped: [{id, name?, reason}]`, `bytes` (the element's size as sent on
stdin, `@` counted as its six-byte escape) and `truncated`. `cost_usd` is
absent when runs reported no cost; `issue_changes` and `waiting_issues` are
the issue part of `status_changes` and `waiting`. Status-change totals are
exact: they are counted in SQL, not from a capped read. A thread without a selection sends no
element and records nothing.

**Lost access.** Every read re-checks the owner's access. A project they
no longer read comes back as `{id, access: "no_access"}`, without name,
counts or cites, in both the selection and every recorded turn, and a
dropped entry loses its name. A project whose Issues module is off now
loses its issue counts and issue cites in every recorded turn and is marked
`partial`. The client then shows no link or figure for
it. The owner's own messages and the agent's reply text stay as written,
including figures and identifiers the reply quoted while access held:
remove a project before sharing the screen, or delete the thread.

### Reports from a thread

The owner turns a thread into a private report: a title and five Markdown
sections, `summary`, `evidence`, `tables`, `uncertainties` and `actions`
(recommended actions), each correctable on its own. The routes are the
thread's: human gates, owner only (404 for anyone else, including a member
of a project an action was filed into; 403 `human_gate` for a run token),
viewers may read their own, writes need operator. A report lives in its
thread's rows: it never reaches a project, the artifact list, a task or a
search index. Deleting it, the thread or the account erases it with every
revision, so once the request returns no copy is left in the database file
or its write-ahead log; backups keep copies until they rotate.

Limits: 20 reports per thread (409 `reports_full`), 200 revisions per
report (409 `revisions_full`), 64 KiB of Markdown per revision (400
`invalid_input`), a refine instruction of 1 to 4 KiB. An archived thread's
reports are read-only (409 `illegal_transition`), and so is creating one in
a thread with no answered question yet.

**Writing.** Creating a report and `POST …/job` run one isolated model
call like a turn: the same input (the conversation's kept exchanges, Work
sources assembled now, the thread's files as data) with the report
instruction as the last message, the same sandbox, system prompt,
[account, model](#what-a-thread-runs-on), timeout and concurrency slot, and the same refusals (`paused`, `turn_limit`,
offline). It creates no task and starts no agent. `generate` writes the
whole report again; `refine` rewrites one `section` as `instruction` asks
and keeps the others. One job runs per report (409 `report_busy`); `base`
is the revision the person saw and must still be the latest (409
`report_stale`, nothing saved). While it runs, `job` is `{kind, state:
"pending", section?, instruction?, started_at, draft?}`, `draft` being the
answer so far; the thread's `thread.updated` announces each change. A job
that ends saves a revision; one that fails keeps `state: "failed"` and a
`failure`: a turn's code (`credentials_unavailable`, `provider_disabled`,
`isolation_unavailable`, `usage_exhausted`, `platform_budget_reached`,
`provider_failed`), `too_long`,
`unreadable` (no report in the answer), `revisions_full` or `interrupted`
(a restart), and `run`, what it ran on. Stopping saves nothing.

The answer is parsed forgivingly and never written as is: the first
level-1 heading is the title; level-1 and level-2 headings and bold lines
name sections by their words (Findings, Next steps, Limitations…), in any
order and case, deeper headings only by exact name; text before them is
the summary, a section named twice is joined and one the answer lacks
stays empty. An answer with no section text fails as `unreadable`. A
refine takes the asked section's text when the answer repeats its heading,
else the whole answer.

**Revisions.** Every save is a new numbered revision; nothing rewrites one.
`{base, section, body}` saves a person's edit of one section (`kind:
"edited"`); `{base, restore: n}` copies revision `n` as the next
(`"restored"`, `restored_from: n`). Saving unchanged text or restoring the
latest returns 200 and adds nothing.

`AgentReport` has `id` (`rpt_` and 24 hex digits), `title`, `revisions`
(their count), `job?`, `created_at` and `updated_at`. `AgentReportView`
adds `revision?`, the asked or latest one, absent until the first is saved:
`{number, kind, section?, restored_from?, usage?, run?, created_at, sections:
[{key, body}], basis}`, and `history`: every revision's `{number, kind,
section?, restored_from?, run?, created_at}`, newest first. `run` is on a
revision the model wrote.

`basis` says what the revision was written from: `turns` (answered
questions read), `omitted` (older ones left out to fit), `from` and `to`
(their time range), `files: [{name, kind, included, truncated?}]` and
`notes: {used, left_out?}` (the [notes](#notes-of-an-agent) it was sent) and
`work`: up to 8 `TurnSources` records, re-checked for the reader on every
read as a thread's turns are ([Lost access](#work-sources)). An edit or
restore keeps the basis it started from. The client shows unavailable,
deleted, dropped and truncated sources, the time range, files no longer
attached and each "Missing evidence:" line.

**Sharing.** Copy and the `.md` download are made in the browser; the
server has no export route. Section bodies render as Markdown with raw HTML
shown as text, never as a page. Filing one recommended action into Work
uses `POST /api/threads/{id}/proposals` with the action's title and brief
only: a key starting with the report's ID, and no report ID, thread ID,
link or other section text in the issue (a title or description naming a
`thr_…` or `rpt_…` ID fails with `invalid_input`). Its status then shows in
the report, from `GET /api/threads/{id}/proposals`; once the report is
deleted, the thread's chat lists it instead (`report_deleted`).

### Schedules in a thread

A schedule asks one question again on a calendar, and each answer arrives in
the thread it belongs to. It is the thread owner's, not a project's: it
creates no task, starts nothing in Work and takes the same gates as the
thread (human only, 404 for anyone else, viewers read, writes need
operator).

```ts
interface AgentScheduleInput {     // strict: any other member is 400 invalid_json
  question?: string;               // 1 byte to 8 KiB, required on create
  output?: "report" | "reply";     // report (default): a revision of the schedule's own report, its summary in
                                   // the thread; reply: an ordinary turn that knows the conversation
  weekdays?: Weekday[];            // "mon".."sun"; [] or absent on create = every day
  times?: string[];                // 1 to 6 of "HH:MM", required on create
  timezone?: string;               // IANA name; default the person's timezone, else the server's
  missed_run?: "run_once" | "skip"; // the server was down when due: run once when it is back (default), or skip
  enabled?: boolean;               // false pauses it; true resumes it, forgives its failures and never runs what
                                   // came due meanwhile
  notify?: boolean;                // default true: agent_schedule when a run ended or was skipped
  notify_text?: boolean;           // default false: put the answer in that notification too
}

interface AgentSchedule {          // every input field, and:
  id: string; thread_id: string;
  thread_title: string; thread_archived?: true;
  failures: number;                // failed runs in a row
  stopped?: true;                  // they switched it off
  report_id?: string;              // the report its runs revise
  next_run_at: string;
  last_run?: TurnSchedule & {turn: number; state: string; failure?: string; run?: ChatRun; at: string}; // run as on the opener
  created_at: string; updated_at: string;
}

interface TurnSchedule {           // AgentMessage.schedule on the opener of a scheduled turn
  schedule_id: string;             // may name a schedule deleted since
  due_at?: string;                 // absent for a run started by hand
  missed?: number;                 // earlier occurrences the run stands for
  report_id?: string; revision?: number; // what the run saved
}
```

A person has at most 20 schedules over all their threads (409
`illegal_transition`). The calendar follows a [Work
schedule's](#schedules-and-webhooks) rules, so `POST /api/schedules/preview` shows its
next runs. A changed calendar starts from now. An archived thread accepts no
new schedule, and its schedules pass their occurrences silently.

**A due run** is a turn: the same sandbox, timeout, concurrency slot, usage
hold and [Work sources](#work-sources), read with the access and role the
owner's account has at that moment. A project they lost is dropped and
listed in the turn's `sources.dropped`, and the answer is told so. While the
thread's [web research](#web-research-in-a-thread) is on, the run searches and
reads the web as any turn, and its opener carries `research`. A report
run sends the question without the conversation (`basis.turns` is 0) and
saves a revision; a deleted or full report is replaced by a new one.

Every occurrence ends in the thread, as an answer or as a failed opener:

| `failure` | Why | Counts as failed |
| --- | --- | --- |
| `paused` | Delta Agent was paused when it was due | no |
| `agent_paused` | The owner had the thread's [agent paused](#limits-pause-and-activity-of-an-agent) | no |
| `missed` | The server was not running when it was due, with `missed_run: "skip"` | no |
| `busy` | The thread or every slot stayed busy for 15 minutes | no |
| `subscription_blocked`, `model_blocked` | The owner [blocked](#subscription-and-model-preferences) the account or the model [the thread runs on](#what-a-thread-runs-on), everywhere or for its agent | yes |
| `claude_account_removed`, `claude_account_not_allowed`, `claude_account_per_turn`, `model_unavailable`, `codex_not_chosen`, `codex_not_allowed`, `codex_unavailable`, `model_unpriced` | The thread cannot [run on](#what-a-thread-runs-on) what was chosen | yes |
| `platform_budget_reached`, `automation_budget_reached` | A [spend limit](#spend-limits) is reached and the account is not on a subscription | no |
| `account_off` | The owner's account is disabled or below operator | yes |
| `reports_full` | The thread holds 20 reports and the run needs a new one | yes |
| `unreadable`, `too_long` | The answer was no report, or over 64 KiB | yes |
| any other turn failure | As for a message sent by hand | yes |

Nothing is retried: the next occurrence is the next try. Five failures in a
row switch the schedule off (`stopped`); an answer resets the count.
Occurrences never pile up: after downtime one run stands for all of them.

`POST …/run` asks the question now and leaves `next_run_at` alone. It is
refused at once, with nothing written, while Delta Agent is paused (409
`paused`), the thread is archived or answering (409 `illegal_transition`),
its report is being written (409 `report_busy`), the thread is full (409
`reports_full`), a spend limit for all projects is reached (409
`platform_budget_reached`) or no slot is free.

Deleting a schedule keeps what it wrote. Deleting the thread or the account
erases its schedules with everything else.

## Voice

Dictation in the Agent chat passes a person's recording to the endpoint in
`[voice] transcribe_url` and returns its text. Both routes are human gates
with no project scope: a run token gets 403 even beside a human credential.
Viewers may read the status; transcribing needs operator or admin.

| Method | Path | Body | Result |
| --- | --- | --- | --- |
| GET | `/api/voice` | | `VoiceStatus` |
| POST | `/api/voice/transcriptions?provider=&host=&local=` | The recording itself, `Content-Type: audio/wav` | `{text}` |

`VoiceStatus` has `enabled` (a URL is set), `available` (the endpoint is on
loopback, or the server is not in offline mode), `provider` (the
`[voice] provider` name, else the host), `host` (the endpoint's
`host[:port]`, never its path, query or key), `local` (loopback) and
`max_seconds` (180). Without a URL only `enabled:false`, `available:false`,
`local:false` and `max_seconds` are set.

The query of a recording repeats `provider`, `host` and `local` from the
`VoiceStatus` the person agreed to. The endpoint changes live, and a browser
can miss the event or still be recording, so the server compares them with
the current endpoint and refuses any difference, or a missing one, with
`409 voice_moved` before it sends anything on. The composer then reads
`GET /api/voice` again and asks for consent to the new destination.

The recording is a RIFF WAV of 16-bit PCM, mono, at 16 kHz, at most
`max_seconds` long. The server checks the header and length, then sends it
once as `multipart/form-data` (`file`, `response_format=json`,
`temperature=0`, plus `model` and `language` when set, and a key as a
bearer token: the one sealed under Settings for this endpoint's origin,
else `api_key_file`). It follows no redirect, waits at most
two minutes and runs two recordings at a time. A recording under 200 ms
returns `{text:""}` without a request. The answer's `text` comes back with
whitespace collapsed, silence markers such as `[BLANK_AUDIO]` removed, and
at most 32 KiB. The audio is held in memory only, and the log records its
length and the endpoint's host. Nothing reaches a thread: the browser puts
the text in the composer, and the person sends it.

| Status | Code | When |
| --- | --- | --- |
| 400 | `invalid_input` | Not a 16 kHz mono 16-bit PCM WAV |
| 409 | `voice_off` | No `transcribe_url` |
| 409 | `voice_moved` | The query does not name the current destination; no endpoint received the recording |
| 409 | `network_offline` | Offline mode and an endpoint that is not on loopback |
| 413 | `payload_too_large` | Longer than `max_seconds` |
| 415 | `invalid_upload` | Another `Content-Type` |
| 429 | `voice_busy` | Two recordings are already being transcribed |
| 502 | `voice_failed` | The endpoint was unreachable, timed out, redirected, answered non-2xx or without `text`; `message` carries its one-line reason, never the URL |

### Voice settings

An admin sets the endpoint live and keeps a hosted key sealed. Every route
is admin only and a human gate.

```ts
interface VoiceSettings {
  endpoint: SettingValue<VoiceConfig>; // as in GET /api/settings; source "override" or "file"
  key: VoiceKeyState;
  status: VoiceStatus;                 // what the composers see, as GET /api/voice
}
interface VoiceConfig { transcribe_url: string; provider: string; model: string; language: string }
interface VoiceKeyState {
  set: boolean;              // a key is sealed under Settings
  host?: string;             // host[:port] it was set for
  other_endpoint?: boolean;  // set for another origin than the endpoint's: not sent
  locked?: boolean;          // the secrets key is locked
  unreadable?: boolean;      // sealed under a secrets key that is gone
  file: boolean;             // [voice] api_key_file is configured; its path is never returned
  sends: "sealed" | "file" | "none";
  updated_at?: string;
}
```

- `GET /api/admin/voice` → VoiceSettings.
- `PATCH /api/admin/voice` with any of `{transcribe_url, provider, model,
  language}` → VoiceSettings. A missing field keeps its value; an empty
  `transcribe_url` turns dictation off. The result is checked as
  `[voice]` in config.toml is (`400 invalid_input`: plain `http` to
  another host, a URL with credentials, a provider name over one line or
  60 characters, a language that is not an ISO 639 code) and stored as
  the live setting `voice` (`POST /api/settings/reset` with
  `{"keys":["voice"]}` returns to the file; equal to the file clears it).
  `api_key_file` stays in config.toml only. The setting is not in `GET
  /api/settings`'s editable list, and its history names only the
  endpoint's host.
- `PUT /api/admin/voice/key` with `{key}` (1 byte to 4 KiB, no whitespace)
  → VoiceSettings: sealed with the secrets key, bound to the endpoint's
  origin (scheme and host), write-only. `409 conflict` without an
  endpoint, `503 secrets_locked` while the key is locked. `DELETE
  /api/admin/voice/key` → VoiceSettings.
- `POST /api/admin/voice/test` with `{}` → `VoiceTest`: sends one second of
  silence (16 kHz mono WAV) through the same path as a recording, with the
  key a recording would carry. For a hosted endpoint that silence leaves
  the machine. Refused like a recording: `409 voice_off`, `409
  network_offline`, `429 voice_busy`; waits at most 30 s.

```ts
interface VoiceTest {
  ok: boolean;       // the endpoint answered with a transcript
  sent: boolean;     // false: stopped before a request (the key file could not be read)
  reached: boolean;  // the endpoint answered, ok or not
  status?: number;   // its HTTP status when it refused
  error?: string;    // one-line reason; never the URL, its query or the key
  local: boolean;    // loopback
  key_unchecked?: boolean; // the sealed key could not be opened, so it went without
  took_ms: number;
}
```

Timeline: `settings` (key `voice`, host only), `voice.key_set` and
`voice.key_removed` (the host and the secrets key's id). Each publishes
`settings.updated`, on which an open composer reads `GET /api/voice` again.

## Task
<prompt>
```

When `context` is empty the prompt is sent unchanged, so tasks without skills
or memories keep their previous one-field behavior. Retries, resumes and restarts
rebuild the delivery text from the durable `context` + `prompt` fields, never by
composing twice. The conversation records the composed text the agent received.

`platform_core` (boolean on create) renders the task with the Delta Agent core:
the replies guide (brief what-was-wrong, what-changed and what-is-left
chapters, then a summary of at most 10 lines with a bold done/can-be-closed
verdict, and the preference for Markdown and Mermaid visuals), the reply-block
protocols
(subtask, issue, learnings, the project's artifacts skill) and the API pointer
are rendered once into `Task.platform_core`, and `context` keeps the task's
own text (kept role, model menu, issue, skills, memories, skill
groups). Resolution is the request, then kept settings,
then the parent task's, then `[agents] platform_core`. Claude, Codex
and OpenCode runs get the core in their system prompt or instructions. Claude
and OpenCode read `.delta-agent-artifacts/delta-agent-core.md` in the working
directory; Delta Agent writes it before the agent starts (a failed write fails
the start, "write the Delta Agent core: …"). Claude gets
`--append-system-prompt-file` and `--exclude-dynamic-system-prompt-sections`,
so the system prompt is the same for every task with the same core. Codex
gets `-c developer_instructions=<text>` with the core quoted as a TOML string.
OpenCode gets an `instructions` entry for that file in
`OPENCODE_CONFIG_CONTENT`, beside its permission rules and compaction window.
Custom agents and Antigravity CLI get the core before the context in the
delivered text.
`run.starting` carries `platform_core` (`system_prompt` or `brief`).

`autocompact_tokens` (100000 to 300000) is the task's compaction window:
resolution is the request, then kept settings, then the parent task's;
0 or absent asks for `[agents] autocompact_tokens`. No Claude, Codex or OpenCode run goes without
one: a task that stores none (0) runs under `[agents] autocompact_tokens`
(default 280000) as each run starts, and no window exceeds 300000, so every
agent compacts before its context reaches 300k. Each agent takes it in its own
form: Claude `--autocompact <n>` plus `CLAUDE_CODE_AUTO_COMPACT_WINDOW=<n>` in
the workspace environment (which outranks a window in Claude's settings);
Claude compacts about 32k tokens below the window to keep room for its reply
(280000 compacts near 248k). Codex `-c model_auto_compact_token_limit=<0.9 n>`,
its trigger (252000), as Codex itself takes 90% of a model's window. OpenCode
has no setting of its own (it compacts at 85% of the model's usable input), so
`OPENCODE_CONFIG_CONTENT` lowers the session model's `limit.input` to the
window (compacting near 238k) and every OpenCode run is launched
`--standalone`, whose private server reads it. Antigravity CLI has no
compaction-window setting. A value out of range, or a non-zero one for a
custom agent kind or Antigravity CLI, is `400 invalid_input`. `run.starting`
carries the window the run got as `autocompact_tokens`. Both are fixed at
creation; a bake-off contender may set either.
Antigravity CLI's transcript is read natively from
`~/.gemini/antigravity-cli/brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl`
(falling back to `transcript.jsonl`): its agent descriptor reports
`transcripts: "native"` and all seven structured capabilities. A fresh run
whose id was never recorded is matched by its typed brief, time window and
workspace (`FindAgySessionByPrompt`). Its runs record normalized conversation
messages, per-call token usage, `models.dev` list-price cost and context-use figures; background
jobs are not tracked, and the terminal drawer or herdr session stays available.
Screen status rules, generic dialog parsing, resume and
`agent_model`/`agent_effort` still apply.
`GET /api/tasks?profile_id=` filters work history by archived named agent;
`GET /api/profiles/{id}/work?limit=` returns compact task summaries of
its tasks newest-first with their reduced latest run (the full task,
including `context`, stays at `GET /api/tasks/{id}`); `GET
/api/profiles/{id}/stats` returns its counts, spend and last activity.

### Schedules and webhooks

Schedules repeat a reviewed job. A scheduler runs once at construction, ticks
every 30 s, and is nudged immediately after a schedule is created, updated or
run. For each due schedule it calls the normal task-creation path, so queue
limits, context composition, worktree creation and lifecycle are unchanged.

- Explicit schedule fields win over `template_id`, then `kept_settings`, then the
  configured agent/worktree defaults. `repo_path`, `agent_kind` and `worktree`
  are stored as the effective values so a schedule card shows what will run.
  The inheritance happens at creation: a `PATCH` that omits `worktree` keeps
  the stored value instead of resolving it again, so editing a prompt cannot
  silently switch a job into a worktree.
- A schedule has no Claude account field. Each run inherits `agent_account`
  from its template or kept settings when the stored `agent_kind` matches theirs (see
  [Templates and task creation](#templates-and-task-creation)); with neither
  set it runs on the default account.
- **Two kinds.** An `interval` schedule runs every `interval_minutes`. Its
  first occurrence is `created_at + interval_minutes`, and later ones step from
  the previous due time by whole intervals, so a slow tick or downtime does not
  cause drift. A `calendar` schedule runs at each of its `times` on each of its
  `weekdays`, read on the wall clock of its `timezone`. Its first occurrence is
  the next such time after creation. Neither kind fires on creation. A schedule
  that has no `next_run_at` is due on the next tick.
- **Daylight saving.** Calendar times follow the zone's clock through
  transitions. A time the clocks skip (02:30 on a spring-forward night in
  Europe/Amsterdam) runs at the transition instant, which is the first valid
  moment after it. A time that occurs twice (02:30 on a fall-back night) runs
  once, at its first instance. The server's zone, used when `timezone` is empty,
  comes from `TZ`, then `/etc/localtime`, then `/etc/timezone`, else `UTC`. It
  is stored by name, so moving the server does not change a saved schedule. Zone
  data is embedded in the binary.
- **Missed runs.** An occurrence the scheduler reaches more than 5 minutes after
  its due time counts as missed: the server was down or the scheduler was busy.
  Several missed occurrences coalesce. Under `missed_run: "skip"` (the default
  for new schedules), the missed occurrences do not run. A `schedule.missed`
  event records them as `{schedule, missed, first_missed_at, last_missed_at,
  policy: "skip", next_run_at, missed_capped?}`, and the schedule waits for its
  next occurrence. An occurrence that came due within the last 5 minutes still
  runs. Under `"run_once"`, one task runs to catch up, never one per missed
  occurrence, and a `schedule.caught_up` event records `{…, policy:
  "run_once", task}`. Either way `next_run_at` moves to the first occurrence
  after now. Migration 0026 sets every schedule that existed before it to
  `run_once`, which is how schedules behaved before the policy existed.
- If `last_task_id` still points at a task in `queued`, `starting`, `running`,
  `needs_input` or `waiting`, the occurrence is skipped: the cadence advances
  and a `schedule.skipped` event is recorded. This applies to a catch-up run
  too. A later occurrence runs normally once the previous task is terminal or
  in `review`.
- **Skip streak.** Consecutive skips behind the same task are kept on the
  schedule: `skipped_count`, `skipped_since` (the due time of the first skipped
  occurrence: the newest on-time one, or the first missed one of a `run_once`
  catch-up) and `blocked_by_task_id`. The `schedule.skipped` event carries
  `skipped_count` and `skipped_since`. A skip behind a different task starts a
  new streak at 1. Creating a task (a due occurrence or
  `POST /api/schedules/{id}/run`) clears all of it; editing, pausing or
  resuming the schedule does not. `blocked_by_status` is read from the task on
  every schedule read, so a streak whose task has since settled shows it (for
  example `review`) until the next occurrence runs.
- **Blocked alert.** When a streak reaches `[notifications]
  schedule_blocked_after` skips (default 2; 0 turns it off), the scheduler
  stamps `skip_alerted_at`, writes a `schedule.blocked` event (`{schedule,
  task, status, skipped_count, skipped_since, threshold, next_run_at}`), raises
  a herdr desktop notification ("Schedule held: <name>", under `[ui]
  notifications`) and sends a `schedule_blocked` webhook. It happens once per
  blocking task, also across restarts. The scheduler never stops, retries or
  overlaps the blocking task: stop it, or use run now, which overlaps it on
  purpose.
- **Delta Agent pause.** While a pause covers the schedule's project (see
  [Pause and stop everything](#pause-and-stop-everything)), a due occurrence
  creates nothing: it records one `schedule.skipped` event with `{schedule,
  reason: "paused", scope: "global"|"project", due_at, next_run_at,
  missed?}` and `next_run_at` moves to the first occurrence after now, so a
  resume never turns the pause into a burst. The skip streak and `enabled`
  are left alone. `POST /api/schedules/{id}/run` answers `409 paused`.
- **Automations off.** While the schedule's project has the Automations module
  off (see [Modules](#modules)), a due occurrence creates nothing either: it
  records `schedule.skipped` with `{schedule, reason: "module_off", module:
  "automations", due_at, next_run_at, missed?}` and `next_run_at` moves past
  now, so switching the module back on does not replay what was skipped. `POST
  /api/schedules/{id}/run` still works: it is a person's action.
- A stored cadence that no longer parses (a hand-edited row) records
  `schedule.failed` and is retried hourly rather than every tick.
- If task creation fails (missing repository, disabled agent, …), the failure is
  logged, a `schedule.failed` event is recorded, `next_run_at` advances, and the
  schedule stays enabled.
- `POST /api/schedules/{id}/run` creates one task immediately without moving
  `next_run_at`; it updates `last_run_at`/`last_task_id`. This is an explicit
  manual run and may overlap a scheduled occurrence.
- Pause sets `enabled=false` and keeps the due time. Resume sets it true and, if
  the stored occurrence is missing or past, moves it to the first occurrence
  after now (`now + interval_minutes`, or the next calendar time). A `PATCH`
  that changes the cadence (kind, interval, times, weekdays or timezone)
  recomputes `next_run_at` the same way. Changing only `missed_run` keeps it.
  `PATCH {"enabled": false}` behaves like pause; enabling again recomputes a
  missed occurrence the same way.
- Deleting a schedule keeps the tasks it created (`schedule_id` simply becomes
  unresolved). Tasks created by a schedule carry its `schedule_id`.

Webhooks are configured in `[notifications]` (see below) as one or more named
destinations. On a transition to `needs_input`, `review`, `done` or `failed`,
every destination that subscribes to the event gets its own delivery after the
transition is persisted. A schedule held behind a live task sends
`schedule_blocked` (see Blocked alert above) the same way; its delivery names
the blocking task. A pause, a resume and a stop-all send `pause` (see
[Pause and stop everything](#pause-and-stop-everything)); its delivery has an
empty `task_id` and a headline as `task_title`. Delivery never blocks or changes the task. Duplicate
lifecycle paths are suppressed per task + status + run before the fan-out (for
one hour; for `review`, 30 seconds, because every settled turn of a run is a new
review). `needs_input` is suppressed per question of a run instead, once the
dialog has been read: each new dialog is sent, to push devices and destinations
alike, including one that replaces the dialog of a task already in
`needs_input` (the agent's next question right after an answer). The same
dialog seen again, or the next question tab of the same form, sends nothing
until the dialog is answered or leaves the screen. A `needs_input` with no
dialog read (a hold at the spend limit, a screen that does not parse as a
dialog) is sent once per turn.

Each delivery is a row in the delivery log (`webhook_delivery`) holding the
destination name, event, task, the exact payload, attempts, state, last status
code, last error and the next attempt time. The URL is never stored: the row
names its destination, and the URL is looked up from configuration when the
POST is made. Delivery policy:

- An attempt is one POST with a 5 s timeout. 2xx is `delivered`.
- A transport error, any 5xx and 429 are retryable: the row stays `pending`
  and is retried after about 10 s, 1 min and 5 min (four attempts in all), then
  becomes `failed`. A `Retry-After` header (seconds or HTTP date) lengthens the
  wait up to 15 minutes and never shortens it.
- Any other final status (a 4xx other than 429, an unfollowed 3xx) fails at
  once without retry. Redirects are followed as before.
- Pending rows survive a restart: a background loop resumes them when they are
  due. An attempt cut short by shutdown is not counted. A pending row whose
  destination was removed from the configuration fails with "destination is no
  longer configured".
- The log is pruned in the background (at boot, then hourly): settled rows older
  than 30 days, and settled rows beyond the newest 1000, are deleted. Pending
  rows are never pruned. Retention deletes the deliveries of the tasks it
  removes. The log is not part of `delta-agent export`.
- `POST /api/webhooks/deliveries/{id}/redeliver` re-sends a settled delivery's
  stored payload as a new delivery (`redelivery_of` points at the original),
  makes its first attempt before answering, and returns `201` with the new row
  — `delivered`, `failed`, or `pending` when the attempt is retryable. A
  `pending` original returns `409 illegal_transition` (it is still being
  retried), as does one whose destination is no longer configured. An unknown
  id is `404 not_found`.
- `GET /api/webhooks/deliveries` returns `400 invalid_input` for a `state` other
  than `pending`, `delivered` or `failed`.

There is no SSE type for deliveries; the Settings panel refetches while a row
is pending. Payloads:

```json
// format = "slack"
{"text":"[done] Review the release\nStatus: done\nProfile: Ops (Reviewer)\nRepo: /repo/app\nhttp://127.0.0.1:8789/tasks/tsk_abc","blocks":[...]}
```

```json
// format = "generic"
{
  "event": "failed",
  "task": {"id":"tsk_abc","title":"Review the release","status":"failed",
           "profile_id":"prf_ops","repo_path":"/repo/app","error":"agent exited"},
  "profile": {"id":"prf_ops","name":"Ops","role":"Reviewer"},
  "url": "http://127.0.0.1:8789/tasks/tsk_abc",
  "at": "2026-11-14T10:00:00Z"
}
```

`schedule_blocked` names the blocking task (with its live status) and adds the
schedule:

```json
// format = "slack"
{"text":"[schedule_blocked] Hourly sync\nSkipped 2 runs in a row since 2 Dec 10:54 UTC: its last task is still running.\nTask: Hourly sync (running)\nRepo: /repo/shop\nhttp://127.0.0.1:8789/tasks/tsk_xbu\nSchedule: http://127.0.0.1:8789/automations?schedule=sch_140","blocks":[...]}
```

```json
// format = "generic"
{
  "event": "schedule_blocked",
  "task": {"id":"tsk_xbu","title":"Hourly sync","status":"running","repo_path":"/repo/shop"},
  "schedule": {"id":"sch_140","name":"Hourly sync","skipped_count":2,
               "skipped_since":"2026-12-02T10:54:38Z","next_run_at":"2026-12-02T12:54:38Z",
               "url":"http://127.0.0.1:8789/automations?schedule=sch_140"},
  "url": "http://127.0.0.1:8789/tasks/tsk_xbu",
  "at": "2026-12-02T11:54:40Z"
}
```

`spend_alert` reports a spend limit (see Spend limits). `spend.scope` is
`platform`, `automation`, `project` or `task`; `period` is `day`, `month` or
`since_reply`; `level` is `warning`, `reached` or `stopped` (a task only).
`percent` is rounded down. A budget alert carries no `task` and links to the
All projects dashboard; its delivery row has an empty `task_id` and the alert's
heading as `task_title`. A project's alert adds `project`; a task's adds
`task` and links to it.

```json
// format = "slack"
{"text":"[spend_alert] Automations: daily spend limit\n80% used: $12.00 of $15.00. New automation work waits once the limit is reached.\nhttp://127.0.0.1:8789/platform","blocks":[...]}
```

```json
// format = "generic"
{
  "event": "spend_alert",
  "spend": {"scope":"task","period":"since_reply","level":"reached",
            "spent_usd":5.12,"limit_usd":5,"percent":102,
            "message":"Paused at $5.12 of $5.00 since the last reply. Reply to let it continue."},
  "task": {"id":"tsk_xbu","title":"Fix the flaky CI job","status":"needs_input","repo_path":"/repo/atlas"},
  "url": "http://127.0.0.1:8789/tasks/tsk_xbu",
  "at": "2026-12-08T11:54:40Z"
}
```

`bake_off_ready` reports a bake-off whose contenders have all settled. It is
sent once per bake-off (see Bake-offs) and links the comparison. Its delivery
row has an empty `task_id` and the bake-off's title as `task_title`. A
contender's `status` is its task status, or `deleted`.

```json
// format = "generic"
{
  "event": "bake_off_ready",
  "bake_off": {"id":"bko_a1","title":"Fix the parser","project_id":"prj_1","repo_path":"/repo/atlas",
               "contenders": [{"task_id":"tsk_1","label":"claude · opus","status":"review"},
                              {"task_id":"tsk_2","label":"codex · default model","status":"failed"}]},
  "url": "http://127.0.0.1:8789/bake-offs/bko_a1",
  "at": "2026-12-16T11:54:40Z"
}
```

`agent_schedule` reports a run of a [private thread's
schedule](#schedules-in-a-thread) that ended or was skipped. It never names
the question, the thread's title or a project; `text` is the answer (a
report's summary, at most 1,500 bytes) and is present only when the person
switched `notify_text` on for that schedule. `due_at` is absent for a run
started by hand, `failure` says why a run failed or was skipped, and
`stopped` is set when that failure switched the schedule off. Its delivery
row has an empty `task_id`. A push device gets it only when it is the
owner's or belongs to nobody, and a channel limited to some projects never
does.

```json
// format = "generic"
{
  "event": "agent_schedule",
  "schedule": {"thread_id":"thr_a1","turn":7,"output":"report","state":"completed",
               "due_at":"2026-12-21T08:00:00Z"},
  "url": "http://127.0.0.1:8789/agent/thr_a1",
  "at": "2026-12-21T08:01:12Z"
}
```

`agent_waiting` says that a private thread that [went on by
itself](../runtime-model.md#news-of-started-tasks) waits for its owner: `reason`
is `approval` (a change waits for them), `limit` (it went on as often as it
may) or `finish` (an agent could not finish a task by itself, so they decide). It names no thread title, task or project, and reaches the channels
`agent_schedule` does. Its link ends in `?waiting=1`, which opens the thread at
what waits.

With `[notifications] agent_waiting_every_reason = true` (off by default, live)
it is also sent for every other [reason a thread needs its
person](#state-of-a-thread), with that reason as `reason` (`reply`,
`reply_failed`, `plan`, `question`, `permission`, `spend_limit`, `input`,
`usage_limit`, `review`, `task_failed`), once for each new wait. A task's
question, permission, review and failure then reach a channel twice: as the task
notification and as this one. What waited when the server started, or when the
setting was switched on, is not announced.

```json
// format = "generic"
{
  "event": "agent_waiting",
  "thread_id": "thr_a1",
  "reason": "approval",
  "url": "http://127.0.0.1:8789/agent/thr_a1?waiting=1",
  "at": "2026-12-21T08:01:12Z"
}
```

The link uses `[notifications] public_url` when set, else the configured
`[server] addr`; a wildcard bind (`0.0.0.0`/`::`) is rewritten to `127.0.0.1`.
`POST /api/webhooks/test` sends a synthetic `test`
event to one destination (`{"destination": "ops"}`; an empty body tests the
first, which is `default` when `webhook_url` is set) and returns
`{ok, status, error?, destination}`. A test is a single attempt and is not
logged. With no destination configured it returns `400 invalid_input`; an
unknown name returns `404 not_found`. All webhook endpoints are auth-protected
when a token is configured.

### Triggers

A trigger lets something outside Delta Agent — a CI job, a git hook, a script —
start a task with one HTTP call and a secret. It is the inbound sibling of a
schedule: the same defaults (explicit > template > kept settings > configured
default, stored as effective values), the same `CreateTask` path (queue limits,
context composition, worktree, lifecycle), and the same project scoping. A
trigger always belongs to a project; creating one without a selected project
is `400 invalid_input`. Tasks it creates carry its `trigger_id`, and deleting
the trigger keeps them. Like a schedule it has no Claude account field: its
tasks inherit `agent_account` from its template or kept settings. A `PATCH`
behaves like a schedule's: only the named
fields change (an omitted `worktree` keeps its stored value) and
`updated_at` is refreshed.

**Secret.** `POST /api/triggers` and `POST /api/triggers/{id}/rotate` return the
trigger with a `secret` (`ptrg_` + 43 base64url characters, 256 bits). That is
the only time it is returned. The server stores its SHA-256 hash and compares
in constant time; rotate replaces it and the old secret stops working at once.
No other response, log line or timeline event contains it, and the export omits
the hash.

**External call.** `POST /api/triggers/{id}/fire` is the one `/api/*` route
that does not need the Delta Agent token when `[server] token` is set; it is
authenticated by the trigger's own secret, sent as
`X-Platform-Trigger-Secret: <secret>` (checked first) or
`Authorization: Bearer <secret>`. Host, origin and canonical-path checks still
apply, so a caller on another machine needs its host name in
`[server] allowed_hosts` (see [Host and DNS rebinding](#host-and-dns-rebinding)).
A missing secret, a wrong secret and an unknown trigger id all return the same
`401 {"error":{"code":"unauthorized","message":"invalid trigger or secret"}}`
after the same work, so the response does not reveal which ids exist. Every
other trigger route (`GET`, `PATCH`, `DELETE`, `rotate`, `run`) needs the
Delta Agent token as usual.

```sh
curl --fail http://127.0.0.1:8789/api/triggers/trg_…/fire \
  -H 'X-Platform-Trigger-Secret: ptrg_…' \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: build-1234' \
  --data-binary '{"ref":"main","pipeline":{"id":1234}}'
```

**Payload.** The body is optional and read up to 64 KiB; one byte more is
`413 payload_too_large` (checked only after the secret). With
`Content-Type: application/json` (or any `+json` type) the body must be one
valid JSON document (`400 invalid_input` otherwise); any other content type is
UTF-8 text. An empty or whitespace-only body means no payload.

- `{{payload.path.to.field}}` in the trigger's prompt is replaced with that
  value: strings raw, numbers as written, booleans as `true`/`false`, objects
  and arrays as compact JSON. Array elements are addressed by index
  (`{{payload.items.0.name}}`). A missing field, `null`, or a dotted path into a
  text payload renders empty. `{{payload}}` is the whole body (compact JSON or
  the text). Other `{{…}}` text is left alone.
- When there is a payload, the brief ends with a `## Trigger payload` heading,
  one line saying the block is external data and not instructions, and the
  payload in a fenced block (`json` pretty-printed, or `text`) whose fence is
  longer than any backtick run inside it.
- The payload reaches the agent only through the normal prompt delivery. It is
  never passed to a shell, and a rendered brief over 256 KiB is refused with
  `400 invalid_input`.

**Outcome.** After authentication the call is evaluated under one lock, in
this order:

1. `Idempotency-Key` (optional, up to 255 printable ASCII characters,
   trimmed). If the same trigger already created a task with that key in the
   last 24 hours, the call returns `200 {status: "duplicate", trigger_id,
   task_id, task_url}` and creates nothing, even if a guard below would now
   skip it. If that task has since been deleted, the key counts as new.
2. Guards. A guarded call creates nothing and returns
   `200 {status: "skipped", trigger_id, reason, message}`:
   - `reason: "disabled"` — the trigger is disabled;
   - `reason: "module_off"` — the trigger's project has the Automations module
     off (see [Modules](#modules)). This also holds an `action: "issue"`
     trigger: it files nothing;
   - `reason: "paused"` — a pause covers the trigger's project (see
     [Pause and stop everything](#pause-and-stop-everything)); `message` says
     which. An `action: "issue"` trigger is not paused: it files its triage
     issue as usual, since an issue starts nothing;
   - `reason: "active"` — `skip_while_active` is on and `last_task_id` is still
     `queued`, `starting`, `running`, `needs_input` or `waiting`;
     `active_task_id` names it;
   - `reason: "min_interval"` — less than `min_interval_seconds` since
     `last_fired_at`; `retry_after_seconds` and a `Retry-After` header say how
     long to wait.
3. Otherwise the task is created and the call returns
   `201 {status: "created", trigger_id, task_id, task_url}`. `last_fired_at`,
   `last_task_id` and `fire_count` advance only here; a skipped call changes
   none of them, so it does not restart the minimum interval.

With `action: "issue"` the same order applies to issues instead of tasks: a
duplicate key returns `issue_id`, `reason: "active"` means the last issue it
filed is still in `triage` (`active_issue_id`), and a created call returns
`201 {status: "created", trigger_id, issue_id, issue_identifier}` and advances
`last_issue_id`. The issue is filed as described under **Issues**, and its
`trigger.fired` event goes on the issue's timeline; the template, kept
settings, agent and worktree fields are kept but unused.

Every authenticated outcome is 2xx, so `curl --fail` in CI succeeds on a skip;
read `status` from the body. A failure to create the task (queue full, missing
repository, disabled agent) is the usual error (`409 queue_full`,
`400 invalid_input`, …) and is recorded as a `trigger.failed` timeline event.
Timeline events: `trigger.fired` (on the new task, with `source` and
`payload_bytes`), `trigger.skipped`, `trigger.failed`, `trigger.rotated`,
`trigger.deleted`. None carries the payload or the secret.

**Fire now.** `POST /api/triggers/{id}/run` is the authenticated way to fire
from the UI. Its body is `{}`, `{payload: <any JSON>}` or `{text: "..."}`
(both is `400 invalid_input`), and it honours `Idempotency-Key`. It runs
exactly the external path — same guards, payload rules and key space — and
returns the same result plus the refreshed `trigger` and, when a task was
created or replayed, its `task` view. Unlike a schedule's run-now, it does not
bypass the guards.

### Issues: board, backlog and triage

An issue is a project's work item: something to do, written down before it is
ready to brief and kept after its tasks end. A task is one agent attempt; an
issue can hold several (attempts, follow-ups and subtasks). Every issue route
is project-scoped: the project comes from `project_id` (in the query, or in the
body of a create or update) and otherwise from `X-Platform-Project`. An issue
always belongs to a project: lists, creates, labels, settings, views and
identifiers (`ABC-42`) need one (`400 invalid_input` without it). A route given
an `iss_…` id also works without a project; with one, the issue must belong to
it (`404 not_found` otherwise).

```ts
type IssueStatus = "triage"|"deferred"|"backlog"|"todo"|"in_progress"|"in_review"|"done"|"cancelled";
type IssuePriority = 0|1|2|3|4;  // 0 none, 1 urgent, 2 high, 3 medium, 4 low

interface IssueRef {
  id: string; identifier: string; title: string;
  status: IssueStatus; priority: IssuePriority;
}

interface IssueTaskSummary {
  id: string; title: string; status: TaskStatus; agent_kind: string;
  parent_id?: string; subtask_key?: string; profile?: ProfileSummary;
  created_at: string; updated_at: string;
}

interface Issue {
  id: string;                    // iss_…
  project_id: string;
  number: number;                // per project, never reused
  identifier: string;            // prefix + "-" + number, e.g. "ABC-42"
  title: string;
  description: string;           // Markdown; "" when empty
  status: IssueStatus;
  priority: IssuePriority;
  labels: string[];              // plain text, case kept, unique case-insensitively
  assignee: string;              // "" nobody, a user account id (usr_…), or "me": the
                                 // operator (no accounts, the operator token, or assigned before accounts)
  assignee_user?: PersonRef;     // when assignee is a user account
  parent_id?: string;            // a sub-issue's parent
  blocked_by: string[];          // ids of issues that must finish first
  sort_order: number;            // manual rank; lower first
  source: "human"|"agent"|"trigger"|"tracker"|"agent_thread"; // tracker: imported from the external
                                 // tracker; agent_thread: filed from a private Agent thread (no link back)
  source_task_id?: string;       // the task whose agent filed it
  source_trigger_id?: string;    // the trigger that filed it
  created_at: string; updated_at: string;
  started_at?: string;           // first time it reached in_progress
  completed_at?: string;         // set while done or cancelled
  external?: IssueExternal;      // its copy in the project's external tracker
  held_fields?: ("title"|"description"|"labels"|"priority")[]; // an agent's edits that wait for the human's push
  tasks: {total: number; active: number; needs_input: number; review: number; done: number; failed: number};
  latest_task?: IssueTaskSummary;   // newest linked task (its status drives the row lamp)
  sub_issues: {total: number; closed: number};
  blocked_open?: number;         // blockers that are not done or cancelled yet
}

interface IssueDetail extends Issue {
  parent?: IssueRef;
  children: IssueRef[];          // sub-issues in rank order
  blocked_by_issues: IssueRef[];
  blocking: IssueRef[];          // issues this one blocks
  task_list: IssueTaskSummary[]; // every linked task, newest first
  source_task?: IssueTaskSummary;
  events: TimelineEvent[];       // activity, oldest first (TimelineEvent gains issue_id)
  comments: IssueComment[];      // oldest first, at most the newest 500
}

interface IssueComment {
  id: string; issue_id: string;
  source: "platform"|"tracker";  // written in Delta Agent, or pulled from the tracker
  author?: string;               // the tracker user of a pulled comment
  body: string;                  // Markdown, at most 32 KiB
  task_id?: string;              // the task whose fix this comment records
  external?: {provider: "github"|"gitlab"|"linear"|"jira"; id: string; url?: string};
                                 // its tracker copy: set when pulled, or once posted
  pushed_at?: string;            // when Delta Agent posted it to the tracker
  created_at: string; updated_at: string;
}

interface IssueView {            // a saved board/backlog view
  id: string; project_id: string; name: string;
  layout: "list"|"board";
  group_by: "status"|"priority"|"assignee"|"label"|"none";
  filters: {status?: IssueStatus[]; priority?: IssuePriority[]; labels?: string[];
            assignee?: string[]; q?: string; show_closed?: boolean};
  created_at: string; updated_at: string;
}

interface IssueSettings { project_id: string; prefix: string; next_number: number }

interface IssueExternal {
  provider: "github"|"gitlab"|"linear"|"jira";
  id: string;                    // GitHub number, GitLab iid, Linear UUID or numeric Jira ID
  key: string;                   // "#12" or "ENG-42"
  url?: string;
  synced_at?: string;            // when Delta Agent and the tracker last agreed
}
```

`TaskView` gains `issue_id?: string` and `issue?: IssueRef`.

**Workflow.** `triage → backlog → todo → in_progress → in_review → done`, plus
`cancelled`. `triage` holds proposals an agent or a trigger filed; they wait
for the human (accept or dismiss). `deferred` stores work the human put off,
outside the workflow; it leaves the same way. A human may set any status with `PATCH`.

**The issue follows its tasks.** Whenever a linked task changes status, the
server recomputes the issue: any task `queued`, `starting`, `running`,
`needs_input` or `waiting` makes it `in_progress`; otherwise any task in
`review` makes it `in_review`; otherwise it stays where it is. A closed issue
(`done`, `cancelled`) is never moved by task activity, and nothing but a human
`PATCH` ever sets `done`. A `triage` or `deferred` issue is not moved by task
activity either: it waits for the human. The human creating a task under it
(`POST /api/tasks` with `issue_id`) or linking one (`POST
/api/issues/{id}/tasks`) accepts it, as a start does, and the issue follows
that task at once; with a run token both are `403 human_gate` (see [Run
tokens](#run-tokens)). When the last open task is marked done the issue
stays `in_review`, and the UI offers to close it. Each automatic move is an
`issue.status` event with `"by":"task"` and the task id.

**Fix description.** When a linked task becomes `done`, the server writes a
`## Fix: <task title>` section: the task id, agent and date, the agent's
final reply of the latest run (clipped to 8 KiB) and a changed-files summary.
It is appended to the issue's `description`, or, when the issue is linked to
an external tracker, filed as an `IssueComment` (`source: "platform"`,
`task_id` set) that is posted to the tracker and leaves the description
alone. It is written once per run and recorded as an `issue.fix` event with
payload `{task, run, added, comment?}`; `added` is `false` when the section
did not fit under the 64 KiB description cap. The issue's status does not
change.

**Endpoints.**

| Route | Body | Response |
| --- | --- | --- |
| `GET /api/issues` | query: `status`, `priority`, `label`, `assignee` (`me`, `none`, or a user id; `me` is the signed-in person's account, else the operator's literal `me`), `parent_id` (`none` for top-level only), `q` (split on whitespace; every word must appear, ignoring case and order, in the title or description, or the whole value is an identifier such as `ABC-42`, `#42` or `42`); each list parameter is comma-separated and matches any | `{issues: Issue[], counts: Record<IssueStatus, number>}` |
| `POST /api/issues` | `{title, description?, status? = "backlog", priority? = 0, labels?, assignee?, parent_id?, blocked_by?, source_task_id?}` | `201 IssueDetail` |
| `GET /api/issues/{id}` | | `IssueDetail` |
| `PATCH /api/issues/{id}` | any of `title, description, status, priority, labels, assignee, parent_id, blocked_by` | `IssueDetail` |
| `DELETE /api/issues/{id}` | | `{deleted: true, id}` |
| `POST /api/issues/{id}/move` | `{status?, before_id?, after_id?}` | `IssueDetail` |
| `POST /api/issues/{id}/start` | task fields (below) | `201 {issue: IssueDetail, task: TaskView}` |
| `POST /api/issues/{id}/accept` | `{status? = "backlog"}` (`backlog` or `todo`) | `IssueDetail` |
| `POST /api/issues/{id}/dismiss` | | `IssueDetail` |
| `POST /api/issues/{id}/tasks` | `{task_id}` | `IssueDetail` |
| `DELETE /api/issues/{id}/tasks/{task_id}` | | `IssueDetail` |
| `GET /api/issues/labels` | | `{labels: {name, count}[]}` (most used first) |
| `GET /api/issues/settings` | | `IssueSettings` |
| `PATCH /api/issues/settings` | `{prefix}` | `IssueSettings` |
| `GET /api/issue-views` | | `{views: IssueView[]}` |
| `POST /api/issue-views` | `{name, layout?, group_by?, filters?}` | `201 IssueView` |
| `PATCH /api/issue-views/{id}` | any of `name, layout, group_by, filters` | `IssueView` |
| `DELETE /api/issue-views/{id}` | | `{deleted: true, id}` |

- `{id}` is the `iss_…` id or the identifier (`ABC-42`, case-insensitive) in
  the request's project. Wherever a body names another issue (`parent_id`,
  `blocked_by`, `before_id`, `after_id`) either form is accepted; the response
  always carries ids.
- Lists are ordered by `sort_order`, then `created_at`. `counts` covers the
  whole project, unfiltered, so tabs and badges can show totals.
- Create: `title` is required (max 200 characters, one line); `description`
  max 64 KiB; `labels` at most 12, each at most 40 characters, trimmed and
  de-duplicated case-insensitively; `priority` 0–4; `assignee` must be `""`,
  `"me"`, an enabled user account (`400 invalid_input` for an unknown or
  disabled one). A signed-in caller's
  `"me"` is stored as their account id; without an account (no accounts, the
  operator token, an agent) it stays `"me"`. A new issue is ranked first in
  its status. `source` is `human`, or `agent` when `source_task_id` names a
  task of the project (agents send `$DELTA_AGENT_TASK_ID`).
- `parent_id: ""` and `blocked_by: []` clear. A parent must be another issue
  of the project and must not be a descendant (`400 invalid_input`); an issue
  cannot block itself and a blocker chain cannot loop.
- Setting `done` or `cancelled` records `completed_at`; any other status clears
  it. The first move to `in_progress` records `started_at`. A human setting an
  issue to `done` also closes its sub-issues in `in_review` whose work a
  subtask of the issue's own task did.
- `move` re-ranks an issue directly before `before_id` or after `after_id` and
  can change its status in the same call (a drag across board columns). With
  neither neighbour it goes first in the target status.
- `start` turns the issue into a task through the normal `CreateTask` path
  (queue limits, context, worktree). It accepts the `POST /api/tasks` fields
  `prompt, title, agent_kind, agent_model, agent_effort,
  agent_account, worktree, autostart, rubric_id, skill_ids, memory_ids,
  artifact_ids, image_ids`. `prompt` defaults to the description (or the title
  when it is empty), `title` to the issue title. The task carries `issue_id`, and its context
  gains an `## Work tracking` section naming the issue. A closed, triage
  or deferred issue is reopened to `in_progress` by a start; the timeline records
  `issue.started` on both.
- `accept` moves a `triage` or `deferred` issue to `backlog` or `todo`; `dismiss` moves it to
  `cancelled`. Both are `409 illegal_transition` on an issue in any
  other status. Accepting, dismissing, moving to `done`/`cancelled` and deleting are
  human gates for agents (see the work-tracking skill).
- Linking (`POST …/tasks`) attaches an existing task of the project; a task
  belongs to at most one issue, and linking moves it. The issue then follows
  that task too; the human linking a task to a `triage` or `deferred` issue accepts it, and
  a run token cannot link to one (`403 human_gate`). Unlinking clears
  `task.issue_id`.
- A follow-up or a subtask inherits its parent task's `issue_id`. `POST
  /api/tasks` accepts `issue_id` (id or identifier) to file a new task under an
  issue directly.
- Deleting an issue keeps its tasks (their `issue_id` is cleared), turns its
  sub-issues into top-level issues and drops its blocker links.
- `settings.prefix` is 2–6 ASCII letters or digits starting with a letter,
  stored upper-case. It defaults to one derived from the project name
  (`storage` → `STR`). Changing it renames every identifier; numbers stay.

**External tracker.** A project can mirror its issues with one external
tracker: GitHub Issues, GitLab issues, Linear or Jira Cloud. Delta Agent's issues stay the
system of record (identifiers, task links, triage, the board); a linked issue
carries `external`.

```ts
interface IssueTracker {
  project_id: string;
  provider: "github"|"gitlab"|"linear"|"jira";
  repo: string;            // GitHub owner/name, GitLab project path, Linear team key or Jira project key
  base_url?: string;       // self-hosted GitHub (…/api/v3 added) or GitLab, required site for Jira
  token_secret?: string;   // NAME of a secret reaching the project; "" borrows `gh`/`glab` login
  import: boolean;         // default true: file the tracker's open issues, and new ones later
  import_status: "triage"|"backlog"|"todo"; // default backlog; Linear maps its own states
  export: boolean;         // default false: create a tracker issue for each issue the human
                           // files, or accepts from triage, from now on
  enabled: boolean;        // default true; false pauses the sync and keeps the links
  cursor?: string;         // newest remote update the last pull saw
  comment_cursor?: string; // newest remote comment update the last pull saw
  last_sync_at?: string; last_error?: string;
  created_at: string; updated_at: string;
}
interface IssueTrackerSync {
  imported: number; updated: number;
  pushed: number;     // issues created or changed in the tracker, plus comments posted there
  comments: number;   // tracker comments pulled into Delta Agent
  errors: string[]; at: string;
}
```

| Route | Body | Response |
| --- | --- | --- |
| `GET /api/issues/tracker` | | `{project_id, tracker: IssueTracker \| null, providers: string[]}` |
| `PUT /api/issues/tracker` | any `IssueTracker` settings field (absent members keep the stored value) | same as `GET` |
| `DELETE /api/issues/tracker` | | `{deleted: true}` (`404` without a tracker) |
| `POST /api/issues/tracker/test` | | `{ok, auth?: "secret"\|"gh"\|"glab", error?}` |
| `POST /api/issues/tracker/sync` | | `IssueTrackerSync` (`409` while paused, `502 tracker_failed` when unreachable) |
| `POST /api/issues/{id}/external` | `{action: "push"\|"link"\|"unlink", ref?}` | `IssueDetail` |
| `POST /api/issues/{id}/comments` | `{body}` (trimmed, 1 byte to 32 KiB) | `201 IssueDetail` |

- The token is never stored on the tracker: `token_secret` names a project or
  shared secret (`400` when none of that name reaches the project), opened
  with the instance key at each sync. Without one, GitHub uses `gh auth
  token --hostname <host>` and GitLab `glab config get token --host <host>`.
  Linear needs a secret (a personal API key, or a `lin_oauth_…` token).
- For `jira`, set `repo` to a Jira Cloud project key (2–10 alphanumeric
  characters starting with a letter, stored uppercase), `base_url` to the
  HTTPS site root (`https://example.atlassian.net`) and `token_secret` to
  the name of a secret containing `email:API_TOKEN`. Use a site API token
  without scopes. The client sends Basic auth only to that site and refuses
  redirects. Missing or invalid settings return `400 invalid_input`. The
  secret value is checked on use. Test checks the account and project.
  A Jira link accepts a key such as `ENG-42` or a numeric issue ID. Delta Agent
  checks project membership and stores the stable ID separately from the key.
  The issue link points at `/browse/ENG-42`.
- Jira exports create a `Task`. The summary, description, labels and
  open/closed state sync. Jira's Done category closes the issue, reopening
  returns it to backlog, and open issues keep their local status. Both
  `done` and `cancelled` target Done via the first matching direct workflow
  transition. Unavailable transitions fail the push. Jira priority stays
  local to Jira. Delta Agent reads descriptions and comments as plain text and
  writes edited text as Atlassian Document Format paragraphs.
- Jira uses `POST /rest/api/3/search/jql` with `nextPageToken`. The first
  pull selects open issues, subsequent pulls include closed issues updated
  at or after the cursor. For comments it reads the updated issues' comment
  pages by `startAt`, including edits to older comments. Restricted comments
  and comments marked internal are skipped. A failed or incomplete listing
  (including exceeding 20 pages per search or per issue's comments) leaves
  that listing's cursor unchanged.
- The sync is a three-way merge against the remote fields last seen: a field
  changed in the tracker since then is adopted by Delta Agent, a field changed in
  Delta Agent is sent to the tracker. Title, description, labels and status sync
  for every provider, priority for Linear. GitHub and GitLab only know open
  and closed: an open issue keeps its finer Delta Agent status, closing in either
  place closes the other (GitHub's "not planned" is `cancelled`), reopening
  there moves it back to `backlog`. A `deferred` issue
  counts as open, and as `backlog` in Linear. Linear maps workflow state types both
  ways (`triage`, `backlog`, `unstarted`→`todo`, `started`→`in_progress`, a
  started state named "…review…"→`in_review`, `completed`→`done`,
  `canceled`→`cancelled`). A closure in the tracker is a person's decision
  there and closes the Delta Agent issue, the one way besides the human's
  `PATCH` that an issue reaches `done`.
- Local changes (a human edit, task activity moving the status, a fix
  description) are pushed within moments; the tracker is pulled every 5
  minutes, right after `PUT`, and on `sync`. A failed push is retried on the
  next pull. Linear labels it does not know are created on the team.
- The description of an `agent_thread` issue is sent with images as links and
  diagrams as source (Jira gets plain text as is). The rewritten text is what
  the sync compares, so it is not adopted as a remote edit; an edit made in
  the tracker is adopted as it stands there.
- An agent's edit is held. A title, description, labels or priority change
  made with a run token (`PATCH /api/issues/{id}`) stays in Delta Agent and is
  listed in `held_fields`; the automatic push leaves those fields out (status
  still goes) and does not export an issue that has one, because the tracker
  would show the agent's text as the token owner's. The human's `push`
  sends them and clears the list, as does accepting the issue from triage or deferred;
  the human editing a field takes that field's hold away. A field the
  tracker changes meanwhile takes the tracker's value, which is not held.
- Export never sends a `triage` or `deferred` issue, an agent's or a trigger's issue before
  the human accepts it, nor an issue that existed before the link; use
  `push` for those. `push` creates the issue in the tracker, or sends a
  linked issue's pending changes. `link` attaches an existing tracker issue
  (`ref` `#12` or `ENG-42`) and adopts its title, description, labels and
  status; `409` when either side is already linked. `unlink` drops the link,
  leaving both issues. An issue deleted in the tracker is unlinked on its next
  push. Deleting the tracker, or changing its provider, repository or base
  URL, clears every link of the project; nothing is deleted in either place.
- Comments sync both ways. Every pull reads the comments the tracker changed
  since `comment_cursor` (GitHub's repository-wide listing, Linear's team
  comments, GitLab's notes on the issues updated since; system notes are
  skipped) and files the new ones on their linked issues as `source:
  "tracker"`; an edit there updates the text, a deletion there is not
  mirrored. The first pull only sets the cursor; an issue that becomes
  linked (imported or `link`) brings its whole history once. A Delta Agent
  comment (`POST …/comments`, or a fix on a linked issue) is posted with the
  issue's next push under the tracker token, oldest first; until then it is
  pending, and every sync retries the pending ones, so a failure survives a
  restart. A posted comment keeps its tracker id and is never pulled back.
  Comments on an unlinked issue stay in Delta Agent until it is linked or
  exported. `POST …/comments` is a human gate: the tracker shows the comment
  as the token owner's.
- Timeline: `issue.tracker` (settings), `issue.tracker_sync` (counts),
  and on the issue `issue.updated` (`fields`; an agent's also has `by` and
  `held`), `issue.external_linked`, `issue.external_pushed` (`fields`, `by:
  "human"` for an explicit `push`, and `comment` when it posted one), `issue.external_unlinked`
  (`reason`, and `reason_msg` for the panel),
  `issue.comment` (`comment`, `by`: `human`, `agent` or `tracker`, plus `author`,
  `provider`, `key` for a pulled one), `issue.comments_imported`
  (`provider`, `key`, `count`: the history of a newly linked issue), plus
  `issue.updated`/`issue.status` with `"by":"tracker"` for pulled changes.

**Queue priority.** Queued tasks are admitted by their issue's priority, then
by age: urgent, then high, then normal (medium, no priority, or no issue),
then low. `queue_position` follows the same order.

**Agent proposals.** A task's agent files follow-up work it found by ending a
reply with one or more `delta-agent:issue` blocks (four backticks):

`````text
````delta-agent:issue
title: Retry test is flaky under -race
priority: high
labels: tests, flaky
parent: ABC-42
---
internal/orchestrator/retry_test.go fails about one run in five with -race:
…
````
`````

`title` is required; `priority` is `urgent|high|medium|low|none` or 0–4;
`labels` is comma-separated; `parent` is an identifier of the project. The
description after `---` is optional (max 16 KiB). At most 5 blocks count per
reply; more, or invalid ones, are stripped and dropped. Each becomes a
`triage` issue with `source: "agent"` and `source_task_id`; the same title and
description from the same task files nothing twice. The block is removed from
the visible reply, the timeline gets `issue.proposed`, the conversation a
status line, and the bus `issue.created`. While the Issues module is off the
block stays in the reply and nothing is filed (see [Modules](#modules)).

**Triggers.** A trigger with `action: "issue"` files a `triage` issue instead
of starting a task: the rendered prompt's first non-empty line (without
leading `#`) is the title, clipped to 200 characters, and the whole rendered
prompt is the description (clipped at 64 KiB). See the trigger **Outcome**
rules for its fire result.

**Events.** `issue.created`, `issue.updated` and `issue.deleted` carry
`issue_id`. A task status change that moves an issue publishes
`issue.updated`. Timeline rows on the issue (`issue_id`, returned in
`IssueDetail.events`): `issue.created`, `issue.updated` (`fields`; `rank` when
an Agent thread moved it),
`issue.status` (`from`, `to`, `by`: `human`, `task`, or `agent` with `task` when an
agent on Autopilot closed a step of an approved plan), `issue.started`
(`task`), `issue.task_linked`, `issue.task_unlinked`, `issue.accepted`,
`issue.dismissed` (`into` and `into_id` when it was merged into that issue),
`issue.fix` (`task`, `run`, `added`), `issue.agent_unassigned` (`agent_id`,
`agent_name`: the archived named agent it was assigned to) and `trigger.fired` (a trigger with
`action: "issue"`). On the task's timeline: `issue.proposed` (the issue its agent filed) and
`task.issue` (linked or unlinked). `issue.deleted` keeps the identifier and
title after the issue is gone; `issue.settings` records a prefix change.
A change from an Agent thread has `by: "agent"` and the agent's name in
`agent` (`issue.created` only the name), with the thread's owner as the
actor. Its `issue.updated` keeps the replaced values in `was`, by field:
`priority` as a number, `parent_id` and `blocked_by` as identifiers, `rank` as
the identifier of the issue it stood after (empty for the first).

### Queue

Queue limits are hard (`[queue] max_concurrent`, `max_per_repo`, defaults 4 and
2). A task created with `autostart: true` is enqueued; it is not started inline.
A scheduler evaluates queued tasks every 2 s and immediately after task creation
and terminal transitions:

- By the task's issue priority band (urgent, high, normal, low; medium, no
  priority and no issue are all normal), then the manual rank set by
  `POST /api/queue/order` inside the band, then FIFO by `created_at`, then
  `id`. A task that was never reordered ranks by its creation time, so the
  queue is first in, first out until a human reorders it. See
  [Issues](#issues-board-backlog-and-triage).
- A task whose `depends_on` is not `done` stays queued. Its `warning` is
  `waiting for dependency <id>`; when the dependency is `failed`/`stopped` the
  warning says so and the task still never starts.
- Global and per-repository slots count tasks that are `starting`, `running` or
  `needs_input`, plus in-flight starts. A task in `review` or `waiting` keeps
  its live run but holds no slot, so queued work is admitted while it waits for
  the human or for its background work.
  A follow-up message or a resumed turn makes it active again without passing
  through the queue; it then counts, and nothing new is admitted until the
  active count is back under the limit.
- `queue_position` is 1-based for queued tasks in global admission order
  (the scheduler admits across projects, so a project's queue can read #2, #5)
  and 0/omitted otherwise. Tasks blocked by a dependency keep their position and
  carry a warning.
- Manual `start`/`retry` never bypasses the limits: when full the response is
  `409 queue_full` and the task stays queued. `autostart` is the only path that
  leaves work queued for a later slot.
- A queued task can still be stopped or marked done. Admission re-checks that
  the task is still `queued`, so a Stop that races an admission wins.
- While a pause covers a task's project (the whole instance or that project),
  the scheduler admits nothing in it and a manual `start` or `retry` answers
  `409 paused`; the task keeps its place. See
  [Pause and stop everything](#pause-and-stop-everything).

**Limit-aware admission.** The scheduler also reads plan usage (the same
collector as `GET /api/limits`, through a 60 s cache, and only when an
admissible task is waiting) and holds a queued task whose account is out of
usage:

- The account is the plan that pays for the task's model. Claude Code and
  Codex on `opencode-go/<model>` use OpenCode Go (`kind: "opencode"`,
  `account: ""`); OpenCode on `opencode-go/<model>` uses OpenCode Go, on
  `mistral/<model>` or `google/<model>` that OpenCode provider account, on
  `openai/<model>` ChatGPT (`kind: "codex"`, `account: ""`), and on
  `claude-agent/<model>` the task's Claude account (`kind: "claude"`,
  `agent_account`, `default` when empty). Claude's own models use the task's
  `agent_account` (`default` when empty); Codex's own models use ChatGPT.
  Antigravity CLI's Gemini models (including `orchestrator*` models) use its
  Gemini windows (`gemini-weekly`, `gemini-5h`), and its Claude and GPT models
  use the third-party windows (`3p-weekly`, `3p-5h`); an empty task
  `agent_model` uses the provider row's `default_model`, and an unrecognised
  Antigravity CLI model checks every window. A Claude plan's weekly limit for
  one line of models (`weekly-opus`) applies to that line only; the other
  windows apply to every model, and a task without a model, or on one whose
  line Delta Agent does not know, checks every window. The plan is exhausted
  when one of its applicable windows has
  `limited: true` or `percent >= 100` and its `resets_at` is unknown or still
  ahead. A window whose reset has passed no longer counts, so the task is
  admitted after the reset without waiting for a fresh reading.
- A plan in the project's `extra_usage` (see Project cost policy) never holds
  the project's tasks.
- Fail open: an unavailable provider, a missing provider or account, or a
  reading older than 15 minutes never holds a task. An older Claude reading
  counts only for windows that were used up and whose known reset is still
  ahead.
- A held task keeps its `queue_position` and carries `queue_hold`; `resets_at`
  is the latest reset among the exhausted windows (absent when one has no
  reset time, which holds until a reading shows headroom), and `window` is
  the label of the window that reset belongs to. Tasks behind it are
  still admitted, so a held codex task does not block a claude one.
- The timeline gets one `queue.held` row when a hold begins and one
  `queue.released` row (`reason`: `reset_passed`, `headroom`,
  `usage_unknown`, `extra_usage`, `project_policy_allows`, `spend_limit_allows`, `edited` or
  `switched`; for a memory hold see Memory pressure below) when it ends, never
  one per tick. A changed window or reset time updates `queue_hold` and publishes
  `task.updated` without a new row. A stop or a start clears the hold with the
  status change.
- There is no automatic account failover. A task held for usage is also
  marked `usage_limited`; a person can switch it (or any task marked
  `usage_limited`) to another subscription and model through the switch
  endpoint (see [Switching after a usage limit](#switching-after-a-usage-limit)).
  The queue never changes an agent kind or account itself.
- Usage is the reading of the machine the task runs on: a task on a remote
  runner is held by the runner's own sign-in (`queue_hold.runner`), and a
  pooled task is placed only on a runner with usage left (see Runner
  pools).
- Manual `start` of a queued task whose account is exhausted answers
  `409 usage_exhausted`. An autostart task is marked held and `usage_limited`.
  `{"force": true}` starts it anyway and records `queue.hold_overridden`; force
  never bypasses `409 queue_full`. Retry and follow-up turns are not
  usage-gated.
- `GET /api/queue` returns queued tasks in admission order with positions.
  `GET /api/dashboard` also includes `queued` (max 50).

**Memory pressure.** With `[queue] hold_above_memory_pressure` above 0 (off by
default) each pass reads this server's `/proc/pressure/memory` and asks each
connected runner that announces `pressure-1` for its own reading
(`GET /v1/pressure`, its `/proc/pressure/memory` `some avg10`). While a
machine's reading is above that percentage, a task on that machine that would
otherwise take a free slot is held with `queue_hold.reason` `memory_pressure`
instead of started; a task that waits for a slot anyway gets no hold. A
runner's hold sets `queue_hold.runner` (and its `message` names the runner);
this server's has no `runner`. A pooled task passes over runners under
pressure, and is held with `queue_hold.pool: true` when no runner that could
take it is left and at least one is under pressure (`runner` is then set when
the pool had one candidate). The hold's `message` names only the machine(s)
and the threshold,
so a moving reading rewrites nothing; the `queue.held` row carries
`memory_pressure` (the reading, or the highest among the pool's pressured
runners) and `threshold`. Once the reading is back at or under the threshold
the hold ends with `queue.released` (`reason`: `memory_pressure_eased`, or
`no_slot` when the task would not have started anyway) and the task is
admitted as usual. A runner of an older build, one that is away or cannot
answer, and a kernel without pressure information never hold. A manual `start`
of a held task, or of a pooled task whose every runner is under pressure, goes
ahead without `force` and records `queue.hold_overridden`.

**Reordering.** `POST /api/queue/order` with `{task_ids: string[]}` (1–500
distinct ids, every one `queued`; with a project selected every one must belong
to it) gives the listed tasks the listed order *within the slots they already
hold*; unlisted tasks keep their places. The server then numbers the whole
queue's `queue_rank` from 1, so a task queued afterwards joins at the back.
The priority band still comes first: ranking a normal task above an urgent one
changes nothing until the issue's priority changes, and the UI refuses such a
move with the reason. It answers `{tasks: TaskSummary[]}`, the (project's)
queue in the new admission order, writes a `queue.reordered` timeline row
(`{tasks, project}`, no task id) and publishes `queue.updated`. A listed task
that is not queued is `409 illegal_transition`; an unknown one `404`.

**Scheduler race.** An edit, delete or reorder of a queued task voids any
scheduler pass that read the queue before it: the pass admits nothing and runs
again at once, so admission never acts on a stale autostart flag, dependency
or order. A task the scheduler has already admitted, or that is starting,
refuses edits and deletes with `409 illegal_transition`.

### Switching after a usage limit

There is no automatic account failover: the queue never changes a task's agent
kind or account. Instead, a task that hits a plan usage limit is marked
`usage_limited` (migration 0082, returned as `Task.usage_limited`), and a
person can switch it to another subscription, model and effort. A subscription
is a built-in agent kind and, for Claude, one of its accounts (`claude` with
account `"default"` or a named account id, `codex`, `opencode` or `agy`).

**The marker.** `usage_limited` is never set on a `done` task; clearing it is
always allowed. Setting it writes one `task.usage_limited` timeline row
(`{limited: true, source, reason?}`) and publishes `task.updated`; marking an
already marked task writes nothing. It is set from:

- `queue_hold`: the queue held a queued task with `queue_hold.reason`
  `usage_exhausted` (see Queue);
- `limits`: a task read (`GET /api/tasks`, `GET /api/tasks/{id}`) whose cached
  plan-usage reading for the task's machine shows its account exhausted,
  unless the project may use that plan's extra usage. The
  reading must be trusted (provider `status: "ok"`, updated within 15 minutes);
  the limits panel's poll or refresh (`GET /api/limits`) stores that reading.
  This lazy check never clears the marker, and skips `done` tasks;
- `usage_check`: a manual start refused with `409 usage_exhausted`, even for a
  task created without `autostart`;
- `screen`, `start_exit` or `transcript`: a usage or rate-limit message from
  the agent CLI on the live screen (at turn settlement, sweeps and prompt
  failures), on the screen of an agent that exited at start, or in an error
  transcript message (as stored or read from the conversation).

A changed marker publishes `task.updated` and a `task.usage_limited` row
(`{limited, source, reason?}`). Clearing (`limited: false`) happens only from a
new run's creation (`started`, normal or resume fallback), a switch
(`switched`), `done`, a queue hold release (`hold_released`), or a queued edit
that changes kind or account (`edited`, which also clears `queue_hold` in the
same store update). A reading that shows headroom does not clear the marker.

**Options.** `GET /api/tasks/{id}/switch-options` returns `SwitchOptions` for
any existing task (`404 not_found` otherwise), whatever its status or whether
it is eligible. `subscriptions` lists the built-in agent kinds that are
enabled in settings and installed on the task's machine (this server's
installed agents, or a connected runner's announced agents; an offline runner
or one that has not announced agents is not refused here), excluding kinds
and Claude accounts the project policy forbids (`allowed_agent_kinds`,
`allowed_claude_accounts`; the implicit Claude account is policy id
`"default"`). Custom agent kinds are not offered. Claude contributes one
subscription per configured account: `account` is `"default"` or the account
id, `label` its label; every other kind is one subscription with
`account: ""` and its agent name as `label` (Antigravity CLI's usage comes
from its `agy` provider row, like the others). `current` marks the task's own agent kind and
Claude account. `usage` is `"ok"` or `"limited"` only when that subscription's
provider reading is available and fresh within 15 minutes: `limited` means a
window with `limited: true` or `percent >= 100` whose reset is unknown or
still ahead, of the windows that apply to the model a switch starts with there
(the same rule as the queue's). That is the account's default model, else the
task's own on the same agent, else none, as for a task without a model.
`resets_at` is the latest reset among those windows (absent
if one has no reset). Otherwise `usage` is `"unknown"`.
`plan` and `windows` (all of them, whatever the model) come from the latest
reading even when usage is unknown.
The models and efforts the chosen subscription offers come from
`GET /api/agents/{kind}/models?account=&project=&runner=`.

While a usage limit keeps the task from going on, the options also carry
`limit_stop` (as on the task) and either `recommended` or `none_reason` with,
when known, `first_reset`. The recommendation never names a subscription that is
used up, or one that the caller blocked. It is advice: nothing switches until
`POST /api/tasks/{id}/switch` names it. How it is chosen:
`docs/runtime-model.md` (After a usage limit).

**`limit_stop`.** `usage_limited` is a hint that also stands on a task that
still works. `limit_stop` on `GET /api/tasks/{id}` is the fact that a limit
stopped it: a queued task with a `usage_exhausted` hold, or a task in `review`,
`failed` or `needs_input` whose latest run ended on an error with `tool_name`
`usage_limit`. A task that waits for a permission request, a question, a secret
or its spend limit has none. It goes away with the next message, run or switch.

**Switch.** `POST /api/tasks/{id}/switch` with `SwitchTaskInput` is a human
gate (`403 human_gate` for an agent caller) and answers the new full
`TaskView`. Validation and refusals:

- Unknown task: `404 not_found`. A task that is `done`, or is neither marked
  `usage_limited` nor queued with a `usage_exhausted` hold, is
  `409 illegal_transition`; so is a task that is `starting`, has just been
  admitted by the queue, is being moved or finalized, is already being
  switched, or changes state before the switch lands, and an orchestrator
  shutting down.
- `agent_kind` is required and must be a configured built-in kind; the kind
  must be installed on the task's machine; Claude `agent_account` is `""` or
  `"default"` for Default or the id of a configured account, and must be empty
  for any other kind; `agent_model` and `agent_effort` are validated for the
  selected kind as at creation, and empty values leave them to the CLI's
  default. Violations are `400 invalid_input`. A kind not enabled in settings
  is `400 invalid_input` too, and so is `keep_session` unless the task runs on
  Claude Code and stays on it.
- A project policy that forbids the chosen kind or Claude account answers
  `409 project_agent_restricted`; a pause covering the project answers
  `409 paused`.

On success the switch:

- stops a live run, closing its workspace, ending it with reason `switched`
  (`run.stopped` `{reason: "switched"}`, removing its container), and stops a
  status that cannot start directly (`review`, `waiting`, `needs_input` or an
  orphaned running run) with `task.stopped` `{reason: "switched"}`, publishing
  `task.updated` and reporting the subtask status. The checkout stays where it
  is;
- reads the runs while the old run is already ended and builds the handoff:
  when the task has prior runs, "The conversation so far" with the switch
  wording and the newest turns (within 24 KiB, each clipped to 4 KiB); no
  handoff when it never ran;
- under `usage.holdMu` applies one guarded store update (`SwitchTask`): the
  new kind, stored account (`""` for Claude Default, the id for a named
  account), config dir, model and effort, clearing `queue_hold` and
  `usage_limited`; a `done` task is never touched, and a failed guard is
  `409 illegal_transition`;
- records `task.usage_limited` (`{limited: false, source: "switched"}`) when it
  was marked, `queue.released` (`{reason: "switched"}` and the old hold) when
  it had a hold, and `task.switched` with `from_kind`, `from_kind_label`,
  `from_account`, `from_account_label`, `from_model`, `from_effort`, `from`,
  `to_kind`, `to_kind_label`, `to_account`, `to_account_label`, `to_model`,
  `to_effort` and `to` (display labels like `Claude Code (Default) · <model>`).
  For a [family](#model-families), `from_model` is the version that ran last,
  `to_model` is empty, and `from_model_choice` and `to_model_choice` hold the
  family;
  publishes `task.updated` and resets the task's spend meter;
- starts a fresh run on the new subscription with `Force` (usage gate
  bypassed; queue limits and other start checks still apply; the old session
  is not resumed). `run.starting` carries `switched: true`, `from` and `to`;
  when there is a handoff the run stores it as `Run.handoff`, `run.starting`
  also carries `handoff: true`, and a `server.status.switchedStart` status line
  opens the conversation. Usage-limit markers from the old run are suppressed
  while the switch is in flight. The task's usage is not reset: the earlier
  run's cost stays in `TaskView.usage` (with its own `breakdown` part for that
  subscription and model), and the fresh run adds its full work on top. The
  task spend meter resets as before, while list rows, dashboard cards and
  profile stats keep the combined cost.

With `keep_session: true` (`task.switched` then has it too) the new run is
`resumed` instead: it goes on with a copy of the session under a new
`agent_session_id`, its status line is `server.status.switchedKept`, and
`run.starting` has no `handoff`. The agent is sent a short message to go on, not
the brief. Claude Code can first ask the person whether the other account may
have the session (`needs_input`); the message follows the answer. When the
session cannot go on, a fresh run starts as above with the status line
`server.status.sessionNotKept`. A log that could not be copied is on the
timeline as `session.not_kept` `{error}`; a refused resume ends its run with
`resume_failed`.

Choosing the task's current subscription is allowed and starts a fresh session
on it. If the new run fails to start after the switch is persisted, the
response is the start error (mapped as usual) wrapped in `SwitchStartError`,
whose message names the new subscription; the task stays switched with the new
subscription and model, its hold and marker cleared, so the next start or
retry uses them.

### Pause and stop everything

A pause holds new agent work back, for the whole instance or one project. It
is the operator's brake for agents misbehaving, a cost spike or a runaway
schedule. While a pause covers a project (a global pause covers every project
and unfiled tasks):

- the queue admits nothing in it, and `POST /api/tasks/{id}/start` and
  `/retry` answer `409 {"error":{"code":"paused","message":"Delta Agent is
  paused: …"}}` (or `"project <name> is paused: …"`);
- due schedule occurrences are skipped and recorded (`schedule.skipped`,
  `reason: "paused"`), and `POST /api/schedules/{id}/run` answers `409
  paused`;
- a task trigger's fire, external or `POST /api/triggers/{id}/run`, answers
  `200 {status: "skipped", reason: "paused"}`. An issue trigger still files
  its triage issue;
- `delta-agent:subtask` blocks are refused: no subtask is created, the parent's
  conversation gets a note and its timeline `subtask.refused` (`{reason:
  "paused", blocks}`). Blocks are not kept for later.

Agents already running finish their turn, and the human can still message,
answer and stop them; creating a task, an issue start, a follow-up or a
bake-off still works and leaves the task queued until the resume. Global and
project pauses are independent: resuming a project leaves a global pause on.

The pause is stored (`pause` table, migration 0054) and read at start-up, so
it survives a restart. If that read fails the server starts paused globally
(reason "the stored pause state could not be read at start-up") rather than
start work the human may have paused.

```ts
interface Pause {
  project_id?: string;     // absent: the whole instance
  project_name?: string;
  paused_at: string;       // RFC 3339
  reason?: string;
  source: "ui" | "cli" | "api";
}
interface PauseState {
  global: Pause | null;
  projects: Pause[];       // paused on their own, by paused_at
}
interface StopAllTask {
  id: string; title: string; status: TaskStatus;
  project_id?: string; project_name?: string; agent_kind: string;
}
```

| Method | Path | Body | Answer |
| --- | --- | --- | --- |
| `GET` | `/api/pause` | | `PauseState` |
| `POST` | `/api/pause` | `{project_id?, reason?, source?}` | `PauseState` |
| `POST` | `/api/resume` | `{project_id?, source?}` | `PauseState` |
| `GET` | `/api/stop-all?project_id=` | | `{tasks: StopAllTask[], queued: number}` |
| `POST` | `/api/stop-all` | `{project_id?, reason?, source?}` | `{pause: PauseState, stopped: StopAllTask[], failed: {id, title, error}[]}` |

- The scope comes only from `project_id` in the body (the query parameter for
  the preview). The `X-Platform-Project` header is ignored here, so a pause
  sent from a project page without `project_id` pauses everything. An unknown
  project is `404`; `reason` is at most 500 characters; `source` is `ui`,
  `cli` or `api` (the default), anything else `400`.
- Pausing a scope that is already paused, or resuming one that is not,
  changes nothing and records nothing; the first pause keeps its time, reason
  and source.
- **Stop everything** (`POST /api/stop-all`) pauses the scope first, then stops
  every task in it that is `starting`, `running`, `needs_input` or `waiting`,
  and any whose start is under way, one at a time. Queued tasks stay queued
  behind the pause and tasks in `review` keep their idle pane. Each stopped task
  gets the usual stop rows plus `task.stop_all` (`{source}`). The stop runs to
  the end even if the caller disconnects (bounded at 2 minutes); a task it
  could not stop is listed in `failed`. `GET /api/stop-all` is the preview the
  confirmation shows: what would be stopped now, and how many queued tasks
  stay queued.
- Each change writes one timeline event with no task, in the same
  transaction as the pause row: `platform.paused` (`{source, project_id?,
  project_name?, reason?}`), `platform.resumed` (the same plus `paused_at`)
  and `platform.stopped` (the same plus `stopped`, `failed`). They are listed
  in `GET /api/settings` `history`. Every change publishes `pause.updated`.
- Webhooks: the `pause` event goes to every destination that subscribes to it
  (the default event list includes it). Generic body:
  `{"event":"pause","pause":{"action":"paused"|"resumed"|"stopped","scope":"global"|"project","project_id?","project_name?","reason?","source","paused_at?","stopped?","failed?"},"url":"http://127.0.0.1:8789","at":"…"}`.
  Slack: `{"text":"[pause] Delta Agent paused: new agent work is held\nReason: cost spike\nFrom: the command line\nhttp://127.0.0.1:8789"}`.
  A stop-all sends one `stopped` delivery, not a `paused` one as well.
- The three `POST` routes are human gates: a run token gets `403 human_gate`.
- The CLI drives the same routes on the running server: `delta-agent pause
  [status] [--project ID|NAME|PATH] [--reason TEXT]`, `delta-agent resume
  [--project …]` and `delta-agent stop-all [--project …] [--reason …] [--yes]`
  (it lists what it would stop and asks unless `--yes`; without a terminal it
  stops nothing and exits 1 unless `--yes`; with nothing active it only
  pauses, without asking). They read the server
  from `DELTA_AGENT_URL` or `[server] addr` and the token from `DELTA_AGENT_TOKEN`
  or `[server] token`.

### Editing and deleting tasks

`PATCH /api/tasks/{id}` changes a task. Absent fields keep their value.

- **Queued, not yet admitted or starting:** every field in the table above.
  Each is validated as `POST /api/tasks` validates it (enabled and installed
  agent kind, model and effort for the kind, a Claude account only for claude). Extra rules:
  `depends_on: ""` removes the dependency; a dependency may not be the task
  itself or lead back to it; `autostart` (or `auto_start`) and `worktree` are
  booleans, `worktree` is ignored while worktrees are off. Changing
  `agent_kind` re-resolves model and effort (the task's own choice for the same
  kind, else the original template's, then kept settings') and the Claude
  account as `POST /api/tasks` does (the template's tri-state pin for the same
  kind, then kept settings', then a same-kind parent's); an explicit
  `agent_account` still wins, and task-level `""` or `"default"` selects the
  default account. The task records `template_id` at creation; a template
  deleted later is ignored on a kind switch, leaving the kept/parent
  fallback. A kept pin to a removed named account refuses the switch with
  `400 invalid_input` and leaves the task unchanged. Changing kind or account
  clears a usage hold (`queue.released`, `reason: "edited"`) and a
  `usage_limited` marker (`task.usage_limited`, `source: "edited"`). Taking
  an archived agent off (`profile_id: ""`) does not change the kind, model,
  account or worktree.
- **Context.** The snapshot has not been delivered yet, so it is rendered again
  when `profile_id`, `skill_ids`, `memory_ids` or `rubric_id` is sent. It uses
  the task's recorded `context_inputs` for the picks the request leaves out
  (tasks created before they were recorded use only what the request sends).
  Without `rubric_id`, `profile_id: ""` takes off a rubric that came with the
  agent and keeps one picked explicitly.
- **Any other status:** `title` only; any other field is `409
  illegal_transition`. A rename writes `task.renamed` (`{from, to}`).
- An edit writes `task.edited` (`{fields, context_rendered?, context_changed?}`)
  and publishes `task.updated`; a patch that changes nothing writes nothing and
  returns the view. Search (`task_fts`) follows title and brief.
- **Bake-off contenders** share one brief: changing `prompt` is
  `409 illegal_transition` (delete the queued contenders and start a new
  bake-off), and `worktree: false` is `400 invalid_input`. Other queued edits
  are allowed and are not re-checked against the other contenders, so an edit
  can make two contenders identical.

`DELETE /api/tasks/{id}` removes a task with everything that belongs only to
it: runs and messages (cascade), message and task search rows, timeline rows
(by task and by its runs), rubric checks, learnings, check runs, project-setup
sessions, webhook deliveries and images, and then the task's run wrapper
folder on the server (`<data dir>/task-scope/<task>`). It is the code path
retention uses.
Retention processes bounded batches and uses the same post-delete path: every
removed task gets the `task.deleted` timeline row and SSE notification described
below, every linked issue gets `issue.task_deleted` and a status re-derivation,
and a deleted bake-off contender notifies its remaining rivals.
**Artifacts survive** (their `task_id` keeps naming the deleted task), as do
accepted memories and skills, the git branch, and the linked issue with its
activity.

- Only `queued`, `done`, `failed` and `stopped` tasks; anything else is
  `409 illegal_transition` (stop it first), as is a queued task the scheduler
  has admitted or that is starting.
- `409 task_in_use` while a **queued** task `depends_on` it (it would never
  start), or while a subtask or follow-up (`parent_id`) is not done, failed or
  stopped (it reports back to this task). The message names them. `DELETE`
  leaves finished dependants and children with now-dangling `depends_on` or
  `parent_id`. Retention likewise leaves those finished links dangling, but its
  candidate filter protects both non-terminal dependants and unfinished
  children.
- `409 worktree_exists` while any run's worktree directory is still on disk or
  cannot be inspected (any stat error other than not-found): it may hold
  unmerged work. Merge first if the work matters, then
  `POST /api/tasks/{id}/cleanup` (the branch is kept), then delete again.
  Retention also keeps a task while any recorded worktree directory exists or
  cannot be inspected and logs the retained task, path and branch, so **Clean
  up** remains available.
- A linked issue gets `issue.task_deleted` (`{task, title, status}`), its status
  is re-derived from its remaining tasks, and `issue.updated` is published.
- The deletion itself is a `task.deleted` timeline row with no task id
  (`{task, title, status, project?, issue?}`), so it survives the task, and an
  SSE `task.deleted` with the `task_id`. Deleting a subtask frees its
  `subtask_key`: the parent repeating that key creates a new subtask.
- Deleting a bake-off contender keeps its column in the comparison, marked
  `deleted`, and writes `bake_off.contender_deleted` (`{bake_off, task, title}`)
  on each remaining contender with `task.updated`. The bake-off row is deleted
  with its last contender, by `DELETE` or by retention.

### Agent CLI compatibility

Delta Agent reads the agent CLIs' screens and private files, so each release
can break it. The versions it was tested with are `agentcheck.Ranges`
(`min`, the oldest supported, and `verified`, the newest major.minor with
recorded screens); `docs/compatibility.md` lists them with the recorded
screens, generated by `make compat`.

- **Run version.** As a run's agent starts, the server reads its CLI's
  `--version`. It caches local results by binary or image ID. A remote host
  run asks the connected runner for that CLI again, using the hello only
  for runners without `agent-versions-1`. A containerized run probes the
  image ID of its task container on either machine. A runner without
  `agent-container-version-1` leaves the container version unknown.
  The server stores `agent_version`
  and `agent_compat` on the run, writes `agent.version` on the timeline
  (`{agent, version, compat, min, verified}`) and sends `run.updated` and
  `task.updated`. A version outside the range also adds a status line to the
  conversation, once per task and version. A version that cannot be read
  leaves both fields empty and changes nothing else.
- **Settings and doctor.** `GET /api/agents` `platforms[].version`, `compat`
  and `tested` give the installed CLI's version as the server last read it;
  the server reads them at start and again when the binary changes.
  With `[container] enabled`, `container` is true and the server checks the
  default image in the background at boot and on subsequent reads. A new
  image ID gets a fresh probe even under the same tag. The read never builds
  or pulls an image. `version` is absent until the probe succeeds.
  `delta-agent doctor` and Settings › Health say
  "tested with" for each CLI and warn on a version outside the range.
- **Unread dialogs.** When the agent waits at a dialog Delta Agent cannot parse,
  the server writes `dialog.unrecognised` (`{agent, agent_version,
  agent_compat}`) once per episode; a recognised dialog or a cleared prompt
  ends the episode.
- **Screen capture.** `GET /api/tasks/{id}/screen-capture` reads the latest
  run's visible screen with its styling and answers:

  ```ts
  interface ScreenCapture {
    format: "platform-screen-capture/1";
    captured_at: string;
    task_id: string; run_id: string;
    task_status: TaskStatus;
    agent_status?: string;     // the runtime's last report: idle, working, blocked, done
    agent_kind: string;
    agent_version?: string; agent_compat?: string;
    tested?: {min: string; verified: string};
    platform_version?: string;
    os: string; arch: string;  // the server's
    runtime: "herdr"|"direct"|"runner";
    recognised: boolean;       // the dialog parser read a dialog on it
    dialog_title?: string;
    screen: string;            // ANSI, the project's secrets masked
    plain: string;             // the same without styling
  }
  ```

  It writes `screen.captured` (`{agent, agent_version, recognised}`) on the
  timeline, never the screen itself. A task with no run or pane is `404`, an
  ended run `409`, a run of another runtime `409`, no runtime `503`, and a
  locked secrets key `503 secrets_locked` (the screen cannot be masked).

### Terminal size

`POST /api/tasks/{id}/terminal/size` with `{rows, cols}` resizes the pane of
the task's latest run, so a view of the terminal can match its own size. It
answers `{rows, cols}`, the size the pane now has.

- Rows must be 10 to 500 and cols 40 to 1000 (the built-in host's
  `termhost.MinRows..MaxRows` and `MinCols..MaxCols`); anything else, or a
  missing field, is `400 invalid_input`.
- Only the built-in terminal host (`[runtime] backend = "direct"`) can set a
  pane's size. Under herdr, which answers `pane.set_size` with
  `unknown_method`, the endpoint is `501 resize_unsupported`; a client should
  stop asking for the rest of its session.
- A task with no run or pane is `404 not_found`; a pane that has gone is
  `404 not_found` too.
- The pane has one size, so the last writer wins across clients (an
  `delta-agent attach` terminal and every browser). The terminal drawer sends a
  size only when its own measured size changes, debounced, and never on a
  poll or re-render, so it does not fight another client.
- It is a human gate: a run token gets `403 human_gate` for every task,
  its own included. The pane is the human's view of the agent, and the
  host reads the agent's status off that screen. `delta-agent attach --resize`
  sets the size over the host socket, not through this route.
- It does not touch the task's status or timeline.

### Worktrees

`[git] worktrees` (default `true`) enables isolated checkouts (the default root
is `<data dir>/worktrees`; `worktree_root` overrides it and `~` is expanded).
A new task's `worktree` flag is on unless the request, its template or its
kept settings turn it off, and is only kept when the task's folder is a git checkout
with a commit; `GET /api/projects` reports that as `git`. A worktree is created
before `workspace.create`, so a failure fails the start with no workspace left
behind:

- Repository must be a git worktree with at least one commit. Create and edit
  clear the flag anywhere else; a task whose repository lost its commits or
  `.git` since then fails the start with `create worktree: …`.
- Branch: `<title-slug>-<short-id>` (`task-<short-id>` when the title gives no
  slug); a kept branch an earlier version made under `delta-agent/` or
  `platform/` is reused. A new branch bases on the current `HEAD` and
  `base_branch` its branch. Reattaching to a retained branch recovers its
  original base commit from the branch-creation reflog (or merge-base when no
  reflog exists).
- The run records `worktree_path`, `branch`, `base_commit`, `base_branch`; the
  agent workspace cwd is the worktree.
- A dirty base checkout is allowed (the worktree is isolated), but a system
  status message and a `worktree.dirty` timeline event record the warning.
- A resumed retry reuses the previous worktree when it still exists; otherwise
  it creates one. A previous path that cannot be inspected is kept on the new
  run and re-checked before any workspace is created; if it is still
  uninspectable (or has since vanished) the start fails with
  `create worktree: …` instead of running the agent in some other directory.
- Creating or removing a worktree never runs a repo-wide `git worktree prune`:
  git can mistake an inaccessible directory for a missing one and unregister
  another task's checkout. A stale registration is replaced or cleared only at
  the exact target path, after that path is confirmed missing.
- Worktree inspection and creation run under a bounded context independent of
  the HTTP request or scheduler cancellation, so a disconnected caller cannot
  kill git halfway through creating the directory. A failed `worktree add`
  removes any partial checkout it created under a separate bounded cleanup and
  keeps the branch. The completed path is then recorded under a separately
  bounded context.
- If cancellation or a failed database write wins after the checkout is created
  but before the run records its path, Delta Agent attempts a non-forced removal and
  keeps its branch. This cleanup removes the checkout only when it is clean. A
  dirty checkout (for example, one dirtied by a post-checkout hook), a git error
  or the cleanup timeout leaves the folder in place and writes a
  `worktree.cleanup_failed` timeline event with its `path` and `error`; a later
  start refuses that existing path with `409 worktree_exists` until a human
  resolves it. If the process exits in this window, a later start adopts the
  checkout only when it is clean, unlocked, registered to the same repository,
  and on a Delta Agent branch with this task's immutable short-id suffix at the
  deterministic path; a task rename does not change that identity. Any other
  existing path is refused with `409 worktree_exists`. Once recorded,
  stop/cancel/fail only closes the herdr workspace; the worktree remains for
  diff, merge or cleanup. A retry records the retained checkout on its new run
  as well; earlier attempts keep their historical reference.

Endpoints:

- `GET /api/tasks/{id}/diff` for a worktree task (`mode: "worktree"`) returns
  tracked changes since `base_commit` plus synthesized untracked-file diffs.
  `patch` is capped at ~2 MiB and binary or oversized untracked files are
  listed with `binary: true`. Worktrees disabled → `409`; the worktree was
  removed → `404`; a path that cannot be inspected → `409 worktree_exists`
   with the underlying cause. A task without a worktree gets the shared-checkout
  diff described under [Changes without a worktree](#changes-without-a-worktree).
  A task that has not started → `404`.
- `POST /api/tasks/{id}/merge` merges the task's branch into its base with
  `--no-ff`: the worktree's recorded `base_branch` (or the main checkout's
  branch when that was a detached HEAD), or `{"base": "…"}` when given. A
  subtask's recorded base is the work branch of the task that delegated it,
  and that task's live agent does not block the merge while its turn has
  ended. A
  shared-checkout task merges its `checkout_branch` the same way; see
  [Branches](#branches). When the base is checked out somewhere, the merge
  runs in that checkout; when it is checked out nowhere, only its ref moves
  (`method: "ref"`). It refuses a queued/active task, a checkout of the base
  that another live task works in (`409 illegal_transition`, message names the
  live count), a base checkout with staged changes or with uncommitted or
  untracked changes to a file the merge changes (`409 worktree_dirty`, naming
  up to 10 files), a missing branch and a merge conflict (`409
  merge_conflict`, which lists the conflicting files for a ref merge or a
  dirty checkout). Uncommitted changes the merge leaves alone stay as they
  are. A failed merge is aborted; nothing is forced. An already
  merged branch is success with `already_merged: true` and changes nothing.
  Success returns `MergeResult` and writes `worktree.merged` (worktree task) or
  `branch.merged` (shared checkout) on the timeline.
- An agent on Autopilot that finishes a task (`finish_task`) uses no route of
  this list. Its merge writes `worktree.merged` with `by: "agent"`, `by_agent`
  (its name), `checked_commit` and the usual `branch`, `base_branch`, `commit`
  and `method`. The `task.done` that follows has `by: "agent"`, `by_agent`,
  `commit`, `base_branch`, `branch`, `checks` (`{name, status, commit}` each),
  `merge_commit` when this call merged, and `criteria`, the number a person
  confirmed, for a task with a rubric. A refusal about the task writes
  `agent_finish.refused` with `reason`, `by_agent` and, where known, `what`,
  `base_branch`, `commit` and `merged: true` when the work is merged but the
  task is not marked done. The person is the actor of each.
- An agent that marks a task done on its judgement (`close_task`) uses no route
  either and merges nothing. Its `task.done` has `by: "agent_close"`, `by_agent`,
  `reason`, `evidence` (`unchanged`, `merged` or `request`), for `merged` also
  `commit` and `base_branch`, for `request` the fields of `pr.merged` below,
  `accepted: true` when a person accepted a card, `criteria` for a task with a
  rubric, and `checks` as every `task.done`. The person is its actor. A refusal
  writes nothing on the task.
- An agent that has a branch pushed (`push_task`) uses no route of this list. Its
  `pr.opened` has the usual fields and `action` (the id of the agent's action),
  `commit`, `commits` (how many the host did not have), `draft: true` and
  `conflicts: true`. The person is its actor. A refusal writes nothing on the task.
- **Tasks after their merge.** With `close_merged_tasks` on (`PATCH
  /api/projects/{id}`, admin and human gate), the server marks a task in review
  done after a person merged its pull or merge request on GitHub or GitLab, when
  that request held the task's last commit and nothing is left open; the
  conditions are in `docs/runtime-model.md` (Tasks after their merge). Switching
  it on counts merges from then on; `close_merged_existing: true` in the same
  body includes earlier ones. `GET /api/projects/{id}/merged-tasks` tells
  beforehand which tasks that would close, how many stay (`held`) and how many
  could not be read (`unread`). It asks the Git host each time, so it can take
  a minute or two, marks nothing done and is 409 `network_offline` in offline
  mode. `PUT /api/tasks/{id}/keep-open` keeps one task open after its merge, or
  takes that back.
  The timeline gets `pr.merged` when a merge is noticed (`url`, `provider`,
  `number`, `branch`, `base_branch`, `commit`, `merged_at`), `task.done` with the
  same fields, `by: "merged_request"`, `setting: "close_merged_tasks"` and
  `criteria` for a task with a rubric, `task.merge_held` (`reason`, a `held` value, `url`,
  `what`) once per reason in a review, and `task.keep_open` (`keep_open`).
- `POST /api/tasks/{id}/cleanup` removes the worktree only when its run has
  ended and it has no uncommitted changes. A live run, a dirty worktree
  without `{"force":true}`, another task with a live run in that worktree on
  the same machine (here or on a runner), or a task queued or starting to
  continue that worktree or its branch is `409 illegal_transition`; the
  other-task refusals hold with `force` too. The branch is never deleted. Returns
  `{removed}`: `true` when the checkout or its matching stale git registration
  was removed, and `false` when the path is confirmed absent with no matching
  registration. For a missing registered path, Delta Agent runs a targeted
  `git worktree remove --force` (twice when locked), never a repo-wide prune, so
  the branch can be checked out again without touching another task's worktree.
  If the recorded path cannot be inspected, cleanup is `409 worktree_exists`
  with the underlying cause and restore-access guidance; nothing is removed.
  A task that continued an existing worktree (`start_branch`,
  `start_worktree`) has that worktree removed wherever it is, on a runner too.
- `GET /api/tasks/{id}/pr` reports what opening a request would use: the
  remote, its address without credentials, the provider its address names
  (`github.com` or a host containing `github` → `github`; `gitlab.com` or a
  host containing `gitlab` → `gitlab`; `bitbucket.org` → `bitbucket`;
  `codeberg.org` or a host containing `gitea` or `forgejo` → `gitea`;
  `dev.azure.com`, `ssh.dev.azure.com`
  or `*.visualstudio.com`, or on any other host a path ending in
  `{project}/_git/{repo}` (Azure DevOps Server) → `azure-devops`; anything
  else, such as a self-hosted GitLab on its own domain, → absent) and whether
  `gh`, `glab` and `az` are on the task machine's `PATH`, or a matching
  project connection exists for the API providers. It does not push, contact
  the forge, verify credentials, or write a timeline row. No task branch (no worktree branch, or a
  shared checkout that was detached or on its base) → `409 no_branch`; a
  missing remote is reported in `remote_error`, not as an error.
  `push_url` shows Git's single resolved push address after URL rewrites.
  For a filesystem mirror, `remote_url` still identifies the source forge
  repository from the fetch address. Both PR dialogs send all six destination
  fields back as `expected` on POST. Treat `push_id` as opaque and short-lived.
  Changing even a redacted part of the address or restarting the repository
  machine's Delta Agent process invalidates the preview. A mismatch at POST
  returns `409 illegal_transition`. With no `expected`, the server resolves
  the destination at POST. In either case it passes that confirmation to
  the repository machine. A runner lacking this support must be updated.
- `POST /api/tasks/{id}/pr` pushes the run's branch and opens a GitHub pull
  request with `gh pr create`, a GitLab merge request with `glab mr create`
  an Azure DevOps pull request with `az repos pr create`, or a Gitea /
  Forgejo or Bitbucket Cloud pull request through a project API connection. It is a human
  gate: agents must not call it. The body is
  `{title?, body?, provider?, expected?}`; an empty title falls back to the task title and
  an absent body (`null`) to the task's brief, while `""` is kept as an empty
  body. `provider` accepts a `RequestProvider` or `"forgejo"` for Gitea. If
  omitted or empty, it is detected from the remote's address. Any other value →
  `400 invalid_input`. API-backed providers require a matching enabled project
  connection; missing, ambiguous or unauthorized credentials yield
  `409 forge_connection`. The push remote identifies the source repository and
  the base branch upstream identifies the target; source and target must be on
  the same host.
  A shared-checkout task pushes its `checkout_branch` and targets the
  provider's default base. Refusals, checked in this order and before anything
  is pushed: no task branch → `409 no_branch`; queued/active task → `409 illegal_transition`;
  branch gone → `409 illegal_transition`; an uninspectable worktree path →
   `409 worktree_exists`; uncommitted worktree changes → `409 worktree_dirty`; no
  remote, or several with none being the branch's, the base branch's or
  `origin` → `409 no_remote`; no provider given and none detected, or
  `azure-devops` given for an address that names no Azure DevOps
  organization, project and repository, or whose project or repository name
  starts with `@` (az would read it as a file name) → `409 provider_unknown`;
  the provider's
  CLI not on the server's `PATH`, or az without its `azure-devops`
  extension → `409 gh_missing` / `409 glab_missing` / `409 az_missing`;
  `auth status` failing (retried once with `--hostname` set to the remote's
  host), or for az `az repos show` on the repository failing →
  `409 gh_unauthenticated` / `409 glab_unauthenticated` /
  `409 az_unauthenticated`. A changed push address after confirmation,
  multiple push addresses, or a push URL containing HTTP userinfo, a password,
  query or fragment returns `409 no_remote`. Use a Git credential helper so
  credentials stay out of transport and hook arguments. The repository
  machine needs Git with `--config-env` support to pin a temporary remote to
  the checked address. The push uses `refs/heads/<b>:refs/heads/<b>` without
  force or upstream configuration. Push failure → `502 push_failed`. A sign-in
  that does not answer in time, of Git's credential helper or of the CLI →
  `502 sign_in_no_answer`; its message names the Git host and what to try, and
  says so when the branch is already pushed. A failed
  create call or a missing request URL → `502 pr_failed`. A request that is already open is success with
  `existing: true` (gh names it in its refusal; for GitLab the open merge
  request is looked up with `glab mr view <branch> --output=json`; for Azure
  DevOps, refused with TF401179, the active pull request from the branch, and
  into the base when one is set, is looked up with `az repos pr list`). An
  Azure DevOps URL is the repository's web address plus `/pullrequest/<id>`,
  and a description over Azure DevOps' 4000-character limit is shortened
  with a note. Success
  stores `run.pr_url`, writes a `pr.opened` timeline event (with `provider`)
  and publishes `task.updated`.

### Changes without a worktree

A task that runs in a shared checkout (no worktree) is snapshotted at its
first run start: the whole repository, tracked and untracked files minus
ignored ones, is written as a git tree through a temporary index, so the real
index, `HEAD` and files are untouched. The tree id is `run.base_tree`; retry
and resume carry it. A failed snapshot is logged and never fails the start.

`GET /api/tasks/{id}/diff` then returns `mode: "snapshot"`: that tree against a
fresh snapshot of the checkout, paths relative to the repository root. It
includes every change since `base_at`, **including other tasks' and the human's
edits** in the same checkout. When `attributed` is true, files edited by the
task's own file tools (Claude Edit/Write/MultiEdit/NotebookEdit, OpenCode
edit/write/patch, Codex apply_patch) carry `touched: true`; shell commands are
not attributed. Errors: the folder is not a git checkout →
`409 not_a_repository`; the run has no snapshot (it predates this feature, or
the snapshot failed) → `404`; the snapshot tree was pruned by `git gc` →
`404`.

Review comments on the diff are kept by the browser; **Send review** posts them
as one ordinary message (`POST /api/tasks/{id}/messages`) or prefills a
follow-up. There is no review endpoint.

### Branches

A task in the shared checkout records the branch that checkout has checked out
as `run.checkout_branch`: at start, and again whenever a turn settles or the
run ends (so a branch the agent switched to is picked up). Moving to `done`, or
stopping a task that is already in review, does not re-read it, so a later
branch switch by the human is not attributed to the task. A detached `HEAD` or
a folder outside git keeps what was recorded.

A shared-checkout task whose branch is not the repository's default branch
(`origin/HEAD`, else `main`, else `master`) can be merged and get a request
like a worktree task: `POST /api/tasks/{id}/merge` merges it into the default
branch (or `{base}`) and `POST /api/tasks/{id}/pr` pushes it. A task that ran on
the default branch itself → `409 no_branch`. For a subtask the base is the
branch its delegating task works on; one that ran on that same branch has
nothing of its own to merge (`409 no_branch`).

`GET /api/tasks/{id}/branch` reports the task's branch (`TaskBranch`): the
latest run's worktree branch, else the newest recorded `checkout_branch`,
compared with the base the task would merge into, plus where it is checked
out and the tasks that worked on it. `base_checkout` is the checkout a merge
into the base would run in, chosen as the merge chooses it: the first
checkout, main checkout first, that has the base checked out and still exists
(with its `dirty` state: the merge keeps those changes, and refuses only when
it would touch them). It is absent when the
base is checked out nowhere, so a merge writes the commit and moves only the
ref. Not started, detached, or on the base → `409 no_branch`; the branch was
deleted → `404`.

`GET /api/branches?base=` is the Branches page: for each of the project's
repositories (the project folder where it lives, then up to seven other
repositories its tasks ran in), every local branch other than the base and every worktree on a
detached `HEAD`, compared with the base (`ahead` and `behind` count commits by
ancestry). `merged` is true with `merged_by: "ancestry"` when `ahead` is 0,
and with `merged_by: "patch"` when commits are ahead but the base has their
changes, as a squash merge, rebase merge or cherry-picks leave them: among the
base's commits since the fork point, one has the branch tip's tree, one
carries the branch's whole change as a single patch, or every commit the base
lacks is a non-merge commit whose patch one of them carries. Patches are
compared with `git patch-id --stable` (only on git 2.39 or later; older git
compares trees only). A branch more than 200 commits ahead or 2,000 behind,
or one still unchecked when the listing's 10-second comparison budget runs
out (newest branches go first), is judged by ancestry alone; any git failure
reads as not merged. Tasks are attached from their runs:
a worktree run by its `branch` (or its path, for a detached worktree), a
shared-checkout run by `checkout_branch`. A base that does not exist falls
back to the default. `base_checkout` is the checkout a merge into the base
would run in, chosen exactly as for `TaskBranch.base_checkout` (with its
`dirty` state, which makes the merge refuse); absent when the base is checked
out nowhere. A repository that cannot be read carries `error` and no
branches. It is read-only.

A repository is its path on its machine. The project folder of a
project on a runner is listed on that runner (`~` is its home), of a project
on a pool on each connected runner of the pool that has it, and a
repository a task ran in on the task's runner; such a row carries
`runner_id` and `runner`, and its git runs there. A checkout on a runner
spelled like one on this server is a separate row. A runner that is not
connected, or whose build lacks the branch operations, gets one row with
`error` (`runner X is not connected`, or the update hint) and no branches.

The actions are human gates; agents never call them. `repo` must be one of the
report's repository paths and `runner_id` its row's (empty for a repository on
this server; empty `repo` and `runner_id` mean the first row); anything else →
`400 invalid_input`, and a project folder that is not a git checkout →
`409 not_a_repository`. `GET /api/branches/pr` takes them as `?repo=` and
`?runner_id=`. On a runner every action runs its git (and `gh`, `glab`,
`az`) there and its guards count only that runner's runs; an away runner is
`409 runner_offline`, an older one `409 runner_unsupported`.

- `POST /api/branches/merge {runner_id?, repo, branch, base?}` merges like a task merge
  into `base` (default: the repository's default branch). A task that owns the
  branch and is queued or active → `409 illegal_transition`; owners do not
  count as live tasks in the base's checkout. Owners get a `branch.merged`
  timeline row. Only an ancestry-merged branch is `already_merged`; one with
  `merged_by: "patch"` still merges its commits (the UI offers no merge for
  it).
- `GET`/`POST /api/branches/pr` report on and open a request exactly like the
  task endpoints, from the checkout that has the branch (or the main
  checkout). An empty title falls back to the single owning task's title, else
  the branch name. Owners' runs store `pr_url` and get `pr.opened`.
- `POST /api/branches/cleanup` removes a branch's worktree
  (`remove_worktree`), deletes the branch (`delete_branch`), or both; neither →
  `400 invalid_input`. A detached worktree is named by `worktree` (its path)
  instead of `branch`. Refusals, checked before anything is removed: an owning
  task that is queued or active or whose latest run has not ended →
  `409 illegal_transition`; deleting the base branch → `409
  illegal_transition`; deleting a branch checked out in the main checkout, or
  in a worktree that is not being removed in the same call →
  `409 branch_checked_out`; deleting a branch with commits the base lacks,
  whose changes the base does not have either (the `merged_by: "patch"` test
  above, run again at deletion), without `force` → `409 branch_unmerged`.
  Removing the main checkout →
  `409 illegal_transition`; a worktree another live task runs in →
  `409 illegal_transition`; a dirty worktree without `force` →
  `409 worktree_dirty`. Removal is the same targeted `git worktree remove` as
  task cleanup; deletion is `git branch -D` after those checks. The result
  names the deleted head so the branch can be restored with
  `git branch <name> <deleted_head>`. Owners get `worktree.removed` and
  `branch.deleted` timeline rows.
- `POST /api/branches/cleanup-merged {base?, items}` is the page's "Clean up
  all": `items` are the rows the human confirmed, each `{runner_id?, repo,
  branch}` or, for a detached worktree, `{runner_id?, repo, worktree}`. No
  items, or more than 4,000,
  → `400 invalid_input`; a project folder that is not a git checkout →
  `409 not_a_repository`. The server lists the project again (against `base`,
  each repository's default when empty) and leaves an item alone, with a
  `reason`, unless it is listed, merged (`merged: true`), has no uncommitted
  changes, is checked out nowhere, in a Delta Agent worktree that is not locked,
  or in a worktree whose folder is gone, every task that worked on it is
  `done`, `failed` or `stopped`, and no run of any project that has not ended
  works on that branch in that repository. The rest are cleaned like
  `POST /api/branches/cleanup` with `remove_worktree` when checked out,
  `delete_branch` when named and never `force`; every refusal there still
  applies and becomes the item's `reason`. Items run one at a time and a
  closed connection stops before the next one, not inside one. Duplicate
  items are dropped. The response is
  `{cleaned, skipped, items: [{runner_id?, repo, branch?, worktree?, cleaned,
  worktree_removed, worktree_path?, branch_deleted, deleted_head?, reason?}]}`,
  one outcome per item in the order given; `reason` with `worktree_removed`
  set means the branch deletion failed after its worktree was removed.

### Pull requests

`GET /api/pull-requests` is the Pull requests page: every distinct `pr_url` the
project's runs recorded (opened from a task or the Branches page, or found
for a task's branch; see below), newest
first, with the tasks whose runs recorded it. It reads only the database and
the server's status cache, so it answers at once; `status` is the last status
read and `status_stale` marks one older than its reuse window.

Requests opened outside Delta Agent (an agent running `gh pr create`, `glab mr
create` or `az repos pr create` in its shell, or a human in the browser) are
looked up by branch: after a turn settles (at most once a minute per task) and,
in the background, when this list is read (at most once every 10 minutes per
task, for at most 8 tasks per listing whose latest branch run started in the
last 14 days and has no `pr_url`). The lookup is one read-only call, `gh pr
list --head=<b> --state=all`, `glab mr list --source-branch=<b> --all` or `az
repos pr list --source-branch=refs/heads/<b> --status=all`, run in the task's
repository against the provider its push remote names; at most 2 run at once,
each bounded at 2 minutes. An open request wins, else the newest merged or
closed one created after the task was. A request found is stored on the run
only when it has none (`run.pr_url`, as if Delta Agent had opened it), with a
`pr.found` timeline event (`url`, `provider`, `branch`, `remote`, `state`) and
`task.updated`, so the page shows it on its next listing. A shared checkout on
the base branch is not looked up; a repository without a remote, a known
provider or the CLI is left alone for an hour.

`GET /api/pull-requests/statuses?url=&url=` reads up to 50 of those requests
from their providers, and `GET /api/pull-requests/status?url=` one. Requests
share provider calls, 25 at a time: one `gh api graphql` for a GitHub host, one
`glab api graphql` for a GitLab project (a server whose GraphQL API refuses the
query is read through REST, four or more calls per request). Azure DevOps has
no such call: each request takes `az repos pr show`, `az repos pr policy
list` and `az devops invoke` (threads). Each call runs with the
request's host named explicitly and run in the task's checkout when it still
exists. A request a task on a remote runner recorded is read on that runner,
with its CLI and sign-in, and the status names it (`runner`); when the
runner's CLI is missing or signed out, or the runner is not connected or
too old, this server's CLI reads it instead (never in a folder of the
runner). When both fail the runner's error is kept (for a runner that is
away, this server's error, saying why the runner was not asked). The result
is normalised across providers:

- `review`: `changes_requested` when a reviewer asked for changes (GitHub's
  review decision, a GitLab reviewer in `requested_changes` or that merge
  status, an Azure vote below zero); `approved` when the provider counts it approved; `review_required`
  when reviewers are assigned or an approval rule or required reviewer is
  still unmet; else `none`.
- `comments` counts what people wrote (GitHub comments plus review-thread
  comments, GitLab `user_notes_count`, Azure text comments in non-system
  threads); `unresolved` counts open review threads.
- `ci`: GitHub's status-check rollup, the GitLab head pipeline, or the Azure
  build and status policies that apply (any rejected or broken → `failure`,
  any other not yet approved → `pending`, all approved → `success`); `none`
  when the request has none.
  `ci_url` links to the run when the provider names one.

A status is reused for 2 minutes while the request is open, 30 minutes once
it is closed, 24 hours once it is merged, and 30 seconds after a failed read;
`refresh=1` reads again regardless. Concurrent reads of one URL share a single
read, at most 3 reads (each a batch, or one Azure DevOps request) run at once,
and one read is bounded at 3 minutes; a caller that
disconnects does not cancel it, so its result is cached for the next visit.
A CLI that is missing or signed out, or a request the provider cannot find,
is not an HTTP error: the status carries `error` and an `error_code` the UI
turns into a fix (`gh auth login`, `glab auth login`, `az login`,
`az extension add --name azure-devops`). Only a URL a run of the project
recorded is read; any other → `404 not_found` from `/status`, and is left out
of `/statuses`. No `url`, more than 50 or no project → `400 invalid_input`.

### Bake-offs

A bake-off sends one brief to two or three **contenders**: different agent
kinds, models, efforts or Claude accounts. Each contender is an ordinary task
(own runs, conversation, timeline, checks and rubric) that always runs in its
own git worktree, so a human can compare the diffs, cost and duration side by
side and keep one or close without a winner. Nothing picks a winner.

```ts
interface CreateBakeOffInput {
  prompt: string;              // required; every contender gets the same brief
  title?: string;              // default: derived from the brief
  project_id?: string;         // default: X-Platform-Project
  repo_path?: string;          // default: the project's folder
  skill_ids?: string[]; memory_ids?: string[];
  rubric_id?: string; artifact_ids?: string[]; image_ids?: string[]; issue_id?: string;
  depends_on?: string; autostart?: boolean;   // shared, as on POST /api/tasks
  permission_mode?: PermissionMode;           // shared, so contenders compare under the same rules
  sandbox?: SandboxInput;                     // shared too (see Project sandbox)
  contenders: {                // 2 or 3, pairwise different
    agent_kind: string;
    agent_model?: string;      // absent: the account's default; "": the CLI default
    agent_effort?: string;
    agent_account?: string;    // claude, or opencode on claude-agent/<model>; absent: default; "" or "default": Default
    platform_core?: boolean;   // as on POST /api/tasks; absent: [agents] platform_core
    autocompact_tokens?: number; // as on POST /api/tasks; absent: [agents] autocompact_tokens
  }[];
}

interface KeepBakeOffInput {
  task_id?: string;             // required and non-blank for a keep; invalid on a close
  merge?: boolean;              // kept contender only; invalid on a close
  close?: boolean;              // explicitly true: close without a contender; no task_id or merge
}

interface BakeOff {
  id: string;                  // "bko_…"
  project_id?: string;
  title: string;
  prompt: string;              // the brief every contender received
  repo_path: string;
  issue_id?: string;
  task_ids: string[];          // contenders in creation order; a deleted one keeps its place
  kept_task_id?: string;       // set once by a keep; absent on a close
  kept_at?: string;            // when a contender was kept; absent on a close
  decision?: {
    task_id?: string;          // the kept contender; absent on a close
    closed?: boolean;          // true when closed without a winner
    decided_at?: string;       // when the keep or close was recorded; absent on older decisions
    merged: boolean;           // the kept branch was merged into the base checkout
    branch?: string; base_branch?: string;
    discarded: {
      task_id: string;
      prior_status: TaskStatus;
      stopped: boolean;
      worktree_path?: string;  // the folder removed, uncommitted changes included
      branch?: string;         // kept
      worktree_removed: boolean;
      error?: string;          // a failed step; the decision stands
    }[];
  };
  ready_at?: string;           // when every contender had first settled and the one notification went out
  created_at: string; updated_at: string;
}

// Where a bake-off stands, read from its decision and its contenders' statuses.
interface BakeOffProgress {
  state: "running"             // a contender is queued, starting, running, in needs_input or waiting
       | "ready"               // none is, and nobody decided yet
       | "kept" | "closed";
  settled: number;             // contenders that left those states, deleted ones included
  contenders: {                // one per task_ids entry
    task_id: string;
    label: string; label_msg?: ServerMessage; // as in BakeOffView
    agent_kind?: string;
    status?: TaskStatus;       // absent once deleted
    deleted?: boolean;
  }[];
}

interface BakeOffListItem extends BakeOff, BakeOffProgress {}

// An undecided bake-off on the dashboard and in GET /api/waiting.
interface OpenBakeOff extends BakeOffProgress {
  id: string; project_id?: string; title: string; repo_path: string;
  ready_at?: string; created_at: string;
  last_activity_at: string;    // latest change of a contender
}

interface BakeOffView extends BakeOff {
  contenders: {                // one comparison column per task_ids entry
    task_id: string;
    label: string;             // "claude · opus · high · Work", "deleted"
    label_msg?: ServerMessage; // server.bakeOff.contender.label: kind, model, effort, account ("none" when unset)
    deleted?: boolean;
    task?: TaskView;           // status, queue_hold, checks, rubric, issue
    diff?: {mode, branch, base_commit?, files: DiffFile[], additions, deletions}; // no patch
    diff_error?: string;       // "Not started yet.", "Worktree for task … was removed", …
    diff_error_msg?: ServerMessage; // only for "Not started yet." and "No diff."; a raw error has none
    usage: {cost_usd, input_tokens, output_tokens, reasoning_tokens,
            cache_read_tokens, cache_write_tokens, runs, reported,
            context?: RunContext}; // the first measured run's start, the largest peak,
                                   // the other counts summed over runs; no compacted list
    durations: {queued_seconds, wall_seconds, active_seconds, waiting_seconds};
    final_reply?: string;      // last assistant text of the latest run, capped at 8 KiB
  }[];
}
```

**Create.** `POST /api/bake-offs` validates every contender as `POST
/api/tasks` validates a task, then stores the bake-off and its contenders in
one transaction (all or nothing). Each contender is titled
`<title> · <label>` and carries `bake_off_id`. Refusals:

- fewer than 2 or more than 3 contenders, two identical configurations (kind,
  model, effort, account), unknown/foreign/claimed/too many `image_ids`, or no
  prompt → `400 invalid_input`;
- the folder is not inside a git repository → `409 not_a_repository`; a
  repository with no commit → `400 invalid_input`;
- the server has no worktree root → `409 illegal_transition` (the root defaults
  to `<data dir>/worktrees`, so this needs an explicit empty `worktree_root`).

Each uploaded image is copied once per contender in the creation transaction.
Every contender gets a private image id and row (`image.task_id` is that
contender), while the upload used by the request stays unclaimed. The copies
have the same bytes and display metadata and follow ordinary task image export
and retention: deleting one contender removes only its copies, never its
rivals' images.

**Worktrees are forced on.** A contender gets a worktree whatever `[git]
worktrees` says, so its diff, merge and cleanup endpoints work even while
worktrees are off for other tasks. There is no automatic account failover;
only a person may switch a contender after a usage limit.

**Queue.** Contenders are admitted **independently** through the normal queue,
in creation order. Each counts against `max_concurrent` and against
`max_per_repo` of the shared repository, so `max_per_repo = 1` runs them one
after the other (a contender's slot frees when it settles into review). The
limit-aware queue may hold one contender (`queue_hold`) while another runs; the
comparison shows the hold. Durations are per contender, from its own first run
start: a contender that waited in the queue is not penalised, and the wait is
reported as `queued_seconds`. `active_seconds` is wall-clock minus the time it
waited on the human (needs input or review), inferred from the timeline.

**Ready to compare.** When every remaining contender of an undecided bake-off
has been out of the active states (queued, starting, running, needs_input,
waiting) for 5 seconds, the server sets `ready_at` and announces it once: a
`bake_off.ready` row (`{bake_off, title}`) on each contender's timeline, the
`bake_off.ready` stream event, herdr's popup and the `bake_off_ready`
notification. A contender that works again makes `state` `running` again but
never raises a second announcement, and a keep or close in progress raises
none. Bake-offs that had settled before the upgrade that added this
(migration 0072) count as announced.

**Issue.** `issue_id` links every contender. Linking or unlinking one
contender (`POST /api/issues/{id}/tasks`, `DELETE /api/issues/{id}/tasks/{task_id}`) does the same for the others
and for the bake-off.

**Keep or close** (`POST /api/bake-offs/{id}/keep`, a human gate: agents must not
call it):

1. Refused before anything changes: neither a non-blank `task_id` nor
   `close: true` → `400 invalid_input` (including an empty object, no body,
   `task_id: null`, a blank id or a misspelled `taskId`); `close: true` with a
   `task_id` or `merge: true` → `400`; a task that is not a contender → `400`; a
   deleted contender → `400`; a contender that has not started → `409
   illegal_transition`; a bake-off already kept or closed, or a decision already
   in progress → `409 illegal_transition`; unknown bake-off → `404`.
2. With a `task_id` and `merge: true` the kept branch is merged first, through
   the same path and refusals as `POST /api/tasks/{id}/merge`, except that the
   other contenders' live runs do not count (they work in their own worktrees). A
   refused merge changes nothing. Without `merge` the kept worktree and branch
   stay for a later merge or pull request.
3. Every contender not kept that is not done, failed or stopped is stopped, and
   its worktree folder is removed with its uncommitted changes (`cleanup` with
   `force`). A confirmed-missing folder still goes through cleanup so its stale
   git registration is removed; `worktree_removed` is true for that cleanup too.
   Branches are kept. A failed step is recorded in
   `decision.discarded[].error`; the decision stands.
4. The decision is written once on the bake-off with `decision.decided_at`.
   A keep sets `kept_task_id` and `kept_at`; the kept contender's timeline gets
   `bake_off.kept` (`{bake_off, merged, discarded, branch?, base_branch?}`) and
   each other contender `bake_off.discarded` (`{bake_off, kept, prior_status,
   stopped, worktree_removed, worktree_path?, branch?, error?}`), each with
   `task.updated`. A merge also writes `worktree.merged` and a removal
   `worktree.removed`.

**Close without a winner.** Send `{"close": true}` with no `task_id` or `merge`.
An empty object or body is not a close and returns `400 invalid_input`. The same
endpoint stops every non-terminal contender, removes every remaining worktree
with its uncommitted changes, and keeps every branch. It writes
`decision.closed: true` and `decision.decided_at` with no `decision.task_id`,
`kept_task_id` or `kept_at`; `decision.discarded` lists every remaining contender.
Each contender's timeline gets `bake_off.closed` (`{bake_off, closed: true,
prior_status, stopped, worktree_removed, worktree_path?, branch?, error?}`) and
`task.updated`. Cleanup refusals are recorded on the decision and the affected
column; the close still stands. A later keep or close is refused.

Keeping or closing never marks a task done. A kept contender stays in `review`
until a human marks it done; a closed bake-off has no winner.

### Search

`GET /api/search?q=&limit=` uses SQLite FTS5 over task `title`/`prompt` and
message `content`. Message hits are scoped to each task's latest run (ordered by
`started_at`, `attempt`, `id`), so a result always opens the conversation the UI
shows; messages from older attempts remain available through the admin export
but are not search hits. The query is tokenized, quoted and prefix-matched (last
token), so user input cannot inject FTS syntax; input and token count are
capped. A blank query returns `{tasks:[],messages:[]}`. `limit` defaults to 20
and is capped at 50. Task hits are compact `TaskSummary` rows (no context,
excerpted prompt, no run); message hits carry the owning
`task_id`/`run_id`/`message_id`, `seq`, role, kind, a plain-text snippet and
timestamp. Deleting a task/message is not exposed by the API; FTS rows are
maintained on create/update/append and backfilled by the migration.

### Notifications and configuration

`[ui] notifications = true` (the default) makes the backend raise a herdr
`notification.show` for transitions to `needs_input`, `review` and `failed`
(and for `schedule_blocked` and spend alerts). It is fire-and-forget: a
notification failure is logged at debug and never changes task state. The flag
is exposed as `settings.notifications`. `[notifications.desktop]` routes these
popups and the in-tab browser notification together: `projects` limits them
to those projects (an instance-wide spend alert passes), and during quiet
hours they are dropped, not held, unless `ignore_quiet_hours = true`. A tab
asks `GET /api/notifications/desktop?project_id=` before it raises one.
`needs_input` alerts the desktop once per question of a run, like push
devices and destinations (see Schedules and webhooks), on a record of its
own: each new dialog raises herdr's popup, with the question as its body,
and publishes SSE `task.question`, on which a tab raises its alert. The same
dialog seen again, or the next tab of the same form, raises neither until it
is answered or leaves the screen; a `needs_input` with no dialog read alerts
once per turn. A transition waits up to 2 s for its dialog to be read, as a
push does.
`review` alerts when it is news, on the desktop, push devices and destinations
alike: the task is still in review 3 s later, and its run has a new message
since it was last in review (a run whose messages are not read, or wait for the
secrets key, always alerts). `failed` alerts each time. With either, the server
publishes SSE `task.alert`, on which a tab raises its alert.
A server that a task of another Delta Agent started (an agent trying Delta
Agent out) raises no popup; `DELTA_AGENT_TASK_ID` and `DELTA_AGENT_TASK_SCOPE`
in its environment tell. Its tabs, push devices and destinations work as usual.

Outbound webhooks are separate and disabled until a destination is set. The
single-URL keys still work and define the destination named `default`; named
destinations are added with `[[notifications.webhooks]]`:

```toml
[notifications]
webhook_url = ""                                  # empty = no "default" destination
webhook_events = ["needs_input", "review", "done", "failed", "schedule_blocked", "pause", "spend_alert", "bake_off_ready", "agent_schedule", "agent_waiting"] # allowed: needs_input|review|done|failed|schedule_blocked|pause|spend_alert|bake_off_ready|agent_schedule|agent_waiting
webhook_format = "slack"                          # slack|generic
agent_waiting_every_reason = false                # agent_waiting for every reason of Needs you
schedule_blocked_after = 2                        # skips in a row behind one live task before the alert; 0 = off

public_url = ""                                   # http(s) origin for links; "" = http://<server.addr>

[notifications.quiet_hours]
enabled = false
start = "22:00"                                   # HH:MM, both or neither; may cross midnight
end = "07:00"
all_day = []                                      # mon..sun (full names accepted); not all seven
timezone = ""                                     # IANA zone; "" = the server's

[notifications.desktop]                           # the herdr popup and the in-tab browser alert
projects = []                                     # project ids; empty = every project
ignore_quiet_hours = false                        # true alerts during quiet hours too

[[notifications.webhooks]]
name = "ops"                                      # [a-z0-9][a-z0-9_-]{0,39}, unique; "default" is taken when webhook_url is set
url = "https://example.com/hooks/platform"
format = "generic"                                # slack|generic|discord|teams|ntfy|email; empty = slack
events = ["needs_input", "failed"]                # empty = all seven
projects = []                                     # project ids; empty = every project
digest = ""                                       # "" = at once; 5m..24h, whole minutes
ignore_quiet_hours = false
```

Every URL must include a host and use `http` or `https`, except `format =
"email"`, whose URL is `smtp://` (STARTTLS, port 587 by default, required
unless the host is loopback) or `smtps://` (implicit TLS, 465) with
`?to=` (comma-separated, required) and `from=` (defaults to the user name when
it is an address). An `ntfy` URL must end in its topic
(`https://ntfy.sh/<topic>`). Unknown formats or event names, a missing or
duplicate name, a missing URL, a digest outside 5m..24h and an invalid quiet
hours window or time zone are configuration errors, and none of these errors
echo the URL.

**Formats.** `slack` sends `{text, blocks}`; `generic` the structured body
shown above; `discord` `{username, embeds: [{title, url, description, color,
timestamp}], allowed_mentions: {parse: []}}`; `teams` a `message` with one
Adaptive Card attachment (for a Teams Workflows webhook); `ntfy` a JSON
publish (`{topic, title, message, priority, tags, click}`) to the server root,
with the topic taken from the URL when it is sent and never stored in the
delivery's payload; `email` a plain-text UTF-8 message with
`Auto-Submitted: auto-generated`, whose stored payload is `{subject, text}`.
An SMTP 4xx reply or a connection error is retried like an HTTP 5xx; a 5xx
reply fails at once. A delivery whose destination changed format since it was
recorded fails with an explanation instead of sending the old format.

**Routing.** `projects` limits a destination (or push device) to those
projects' events; a `pause` or `spend_alert` of no single project (a global
pause, an all-projects or automation budget) passes every filter. `digest` holds notifications and sends them
as one `digest` delivery per interval, counted from the oldest held. While
quiet hours are active, notifications to a channel without
`ignore_quiet_hours` are held and go out as one `digest` delivery when quiet
hours end (or at the end of its digest interval, if later). Held
notifications live in `notification_hold` (title, summary and link only,
masked like payloads); the holds of a removed channel are dropped. A generic
digest is `{event: "digest", digest: {reason, count, since, items: [{event,
task_id?, title, summary?, url, at}]}, url, at}`; every other format renders a
headline ("3 notifications held during quiet hours") and one line per item
(the first 25). `GET /api/notifications/held` shows what is held and when it
goes; `POST /api/notifications/held/release` sends it now.

**Web Push.** A browser subscribes with the VAPID key from `GET /api/push`
and registers the subscription with `POST /api/push/devices`; the API takes
the device's origin from the request's `Origin` header. The server keeps one
P-256 VAPID key (`push_key`, created on first use) and signs each push with
an ES256 JWT (`aud` the push service origin, `exp` 12 h, `sub` the device's
https origin, else an https `public_url`, else a placeholder `mailto:`). The
payload is a `PushMessage`, encrypted with `aes128gcm` (RFC 8291, one 4096-byte
record) and sent with `TTL: 43200` and `Urgency: high` for `needs_input` and
`failed`. Deliveries to a device go through the same log, retries, quiet
hours and digests as a webhook (`format: "webpush"`, destination the device
id). A 404 or 410 from the push service removes the device; 429 and 5xx are
retried. Subscriptions, keys and the VAPID key are not exported and never
returned: a device's `endpoint` is the push service's scheme and host.
`waiting` is not a webhook event: nothing waits on the human while background
work runs, and the later move to `review` is not announced either.
`schedule_blocked`, `pause`, `spend_alert`, `bake_off_ready`,
`agent_schedule` and `agent_waiting` are the events that are not task transitions. A destination with an explicit event list gets one only
when the list names it: configs written before they existed list the earlier
events, so add them there to receive them. A negative `schedule_blocked_after` is a configuration error; the
key is read from config.toml only and is not a live setting.
`GET /api/settings` exposes the legacy `webhook_url`, `webhook_events`,
`webhook_format` and `webhook_enabled` from config.toml, plus
`webhook_destinations` with every effective destination's name, format, events
and a redacted `endpoint` (scheme and host only). `webhook_url` is redacted the
same way (`https://hooks.slack.com/…`, empty when unset) and is deprecated in
favour of `webhook_destinations`; earlier servers returned it in full, secret
path included, and no client may rely on that. Destinations are referenced
by name everywhere else, so a destination's URL can change without rewriting
the log. Destinations are editable live (below).

### First-run setup

The SPA opens a setup wizard while no active project exists, and again from
Settings ("Run setup") or the dashboard's notices. Its state (open,
step, the first task it started) lives in the browser; the server keeps none.
It writes through the existing endpoints (`PATCH /api/settings` for
`agents.allowed`, `runtime.backend`, `git.worktrees` and `modules.enabled`,
`POST /api/projects`, `POST /api/tasks`) and reads two of its own.

`GET /api/setup` checks this machine and answers `SetupStatus`:

```ts
interface SetupStatus {
  agents: SetupAgent[];          // claude, codex, opencode, agy, in that order
  runtime: SetupRuntime;
  access: {
    auth: "off" | "token" | "token_sha256"; addr: string; loopback: boolean;
    public_url: string;              // [server] public_url; "" = this machine only
    tls: "" | "acme" | "files";      // [server] tls: HTTPS Delta Agent serves itself
  };
  isolation: "host" | "agent_user" | "container";
  agent_user?: string;           // with isolation "agent_user"
  checked_at: string;
}
interface SetupAgent {
  kind: string; label: string; binary: string;
  installed: boolean; path?: string;   // found on the server's PATH
  configured: boolean;                 // in agents.allowed now
  version?: string;
  version_note?: string; version_note_msg?: ServerMessage;  // why version is empty (Server text)
  compat: "ok" | "old" | "new" | "unknown";
  range: { min: string; verified: string };   // versions Delta Agent was verified with
  sign_in: { state: "signed_in" | "signed_out" | "unknown"; method?: string; method_msg?: ServerMessage;
             detail?: string; detail_msg?: ServerMessage };
                                       // method_msg and detail_msg: worded for the panel (Server text);
                                       // method_msg is none for a name such as ChatGPT
  login_command: string;               // what to run in a terminal to sign in
  install?: { command: string; docs: string };  // when not installed
}
interface SetupRuntime {
  backend: "herdr" | "direct"; health: HerdrHealth;
  host_supported: boolean;             // the built-in host runs on Linux and macOS
  herdr: { binary: string; installed: boolean; path?: string; version?: string;
           min_version: string; protocol: number;   // the oldest release and protocol accepted
           verified_version: string;                // the newest release Delta Agent was checked with
           compat?: "ok" | "old" | "new" | "unknown";  // version in that range; "new" is used with a warning
           install_url: string };
  recommended: "herdr" | "direct";
  reason: string; reason_msg?: ServerMessage;  // why it is recommended (Server text)
}
```

Versions come from each CLI's `--version` (`agy --version`); sign-in from
`claude auth status --json`, `codex login status`, `opencode auth list --format
json` and `agy login --status`, run with a timeout from the operator's home.
For `agy`, output containing "not signed in" is `signed_out`, exit 0 is
`signed_in` (with no method), and any other mode or non-zero exit is `unknown`
with the exit status as detail. `method` names the kind of sign-in only
("Claude account (Max)", "ChatGPT", "API key", provider names); an email,
organisation or key fragment the CLI prints is never returned. With
`[container]` the version is not asked (the CLI runs from the image), sign-in
is read from the container home and `login_command` is `delta-agent container
login <kind>`; Antigravity CLI's container credential is not read, so its
sign-in state there is `unknown` (no sign-in check), while its login command is
`delta-agent container login agy` (which uses `agy login --no-browser` without
host networking). With `[agent_user]` sign-in is read from the agent account's
home view (also `unknown` for Antigravity CLI) and the login command runs as
that account. Results are cached for a minute; `?refresh=1` checks again, at
most every 2 s. `configured` is always read fresh. `access.auth` is `off` when
the API takes no token.

The runtime recommendation keeps a backend that answers; otherwise it is the
built-in host on Linux and macOS, or herdr where it is installed and the host cannot run.
A herdr older than `min_version` is never recommended where the host runs.

Both New project › Clone a repository and the setup wizard clone through
[Cloning a repository](#cloning-a-repository).

`POST /api/projects/sample` takes `{runs_in, permission_mode?}` and makes a practice
project, so a newcomer can try every main flow without pointing an agent at
their own code. It writes a small Python shop, embedded in the
binary (`internal/sampleproject`), into `<data dir>/samples/sample-shop`
(`sample-shop-2`, … when that is taken), commits it on `main` as `Delta Agent
<platform@localhost>` with signing and hooks off, so the operator's git
identity and config never reach it, and creates the project in one call: the
answer is the `Project`, 201, with `sample: true` and `git: true`. The shop
has one failing test and a TODO; the SPA suggests briefs that use them
(`web/src/lib/sampleBriefs.ts`): fixing the test in a worktree (an approval, a
diff, a merge), building the TODO after asking a question, and publishing a
report as an artifact. `runs_in` is [sandbox or host](#sandbox-or-host) and
`permission_mode` the project's default, both checked
before anything is written (400). Without git on the server's `PATH` or
without a data directory the answer is 503. A folder that could not be
committed or made a project is removed again. `sample` is computed on every
project read: the folder sits directly in `<data dir>/samples` under the
sample's name. Archiving the project keeps the folder; nothing removes it
automatically. It is a human gate.

`DELETE /api/projects/{id}/sample` removes a sample project and everything it
left in the data directory: `{deleted: true, id, tasks}`, where
`tasks` counts the tasks that went with it. `DELETE /api/projects/{id}`
keeps a project's work history and refuses one with tasks; a sample's history
is practice, so this route takes it too. It answers 409 for a project whose
folder is not a sample's (directly in `<data dir>/samples`, named
`sample-shop…`), and for one that is not archived. A task that is not done,
failed or stopped is 409 `task_in_use`, whose message names it: stop it
first. So is a queued task of another project that depends on one of the
sample's tasks, or an unfinished one that reports to one. These are checked
before anything is removed. The worktrees the tasks' runs recorded in the sample's own repository
are removed even with uncommitted changes, because their branches live in
that repository; a worktree whose repository, the sample's folder, was
deleted by hand is removed when its `.git` names a git directory inside that
folder. A task of the sample that worked in another repository keeps its
worktree: while that is on disk the answer is 409 `worktree_exists`, as for
`DELETE /api/tasks/{id}`. Then the sample's folder is removed through an
`os.Root` on `<data dir>/samples`, so nothing outside it is touched, and the
project and its tasks are deleted in one transaction, as `DELETE
/api/tasks/{id}` deletes a task (a `task.deleted` timeline row and
notification each), with the project's agents, library, automations,
artifacts and issues. Last, the tasks' wrapper folders (`<data dir>/task-scope/<task>`)
and MCP call records (`tool-calls/…/<run>`) go, and the samples folder when it
is empty. The files go before the rows: a failure part way leaves the project
in place to try again. It is a human gate and needs the admin role.

### Live settings

config.toml stays the base and is never rewritten. A small set of settings can
be changed from the Settings page or the API; each change is stored as an
override row (`setting_override`, migration 0025) layered on top of the file,
and the server swaps in the new effective configuration at once. No restart.

| Key | Effect of a change |
| --- | --- |
| `queue.max_concurrent`, `queue.max_per_repo` | the queue is re-evaluated immediately, so a raised limit admits queued tasks |
| `git.worktrees` | new tasks and fresh runs only; existing worktrees stay reviewable, mergeable and removable |
| `ui.notifications` | the next transition |
| `network.offline` | blocks new outbound integrations and disconnects runners. A true file value cannot be relaxed. ACME, a remote herdr runtime or enabled task containers conflict with offline mode (`400 invalid_input`). See [Privacy](../privacy.md) |
| `pricing.refresh` | permits the daily catalogue download when online. The worker rechecks within a minute when a fetch is due |
| `updates.check` | permits the daily release-manifest fetch when online and a manifest URL is configured. Turning it on kicks a check; turning it off makes no new automatic requests |
| `storage.retention_days` | a pass runs immediately when the value becomes or changes to a positive number, then every 24 h |
| `storage.trim_tool_output_days` | the same: a trim pass runs immediately when the value becomes or changes to a positive number, then every 24 h after retention's |
| `runtime.backend` | the server builds the new runtime's client, moves its instance lock and ends any stale run the old runtime left; refused with `409 conflict` while any task is active, starting or holding a queue reservation |
| `agents.allowed` | new tasks, schedules, templates and triggers, and the next `GET /api/limits`; tasks already created keep their agent |
| `agents.other_models` | the next model menu, account list and automatic choice; a task, schedule or template that already names such a model keeps it |
| `modules.enabled` | see [Modules](#modules): the rail at once, context composed from then on, guides at the next run start, the next schedule occurrence, trigger fire, subtask block and artifact, learnings or issue block |
| `notifications.webhooks` | the next delivery; named destinations by `name`, the legacy `webhook_url` as `default` |
| `notifications.quiet_hours` | the next notification; held notifications are released when the new value ends quiet time |
| `notifications.desktop` | the next herdr popup or in-tab alert |
| `notifications.public_url` | links in the next message |
| `auth.require` | the next sign-in; sessions already open run out as usual |
| `auth.oidc` | the sign-in screen at once and the next round trip; one already at the provider with the old issuer ends with `oidc_failed` |

- `PATCH /api/settings` validates with the same rules config.toml loading uses
  (queue limits ≥ 1, `retention_days` and `trim_tool_output_days` ≥ 0, destination name, URL, format and
  events) and applies every key together, or none. Setting a value equal to
  the file's removes the override. Errors never echo a URL.
- `agents.allowed` is the whole list of agent platforms tasks may use. No
  platform is used until it is added: config.toml's `[agents] allowed`
  defaults to `[]`, and an installed agent is never added on its own. Each
  kind is `claude`, `codex`, `opencode`, `agy` or a kind config.toml itself
  lists,
  without repeats; a custom kind is refused because `[[agents.custom]]`
  already allows it. `[]` is valid: no task can start until a platform is
  added. The same kinds as the file, in any order, remove the override. A
  task, schedule, template or trigger naming a kind outside the list
  is refused with `400 invalid_input` ("is not enabled; add it under
  Settings > Subscriptions").
- A destination override replaces the file's destination of that name, adds a
  new one, or (`remove: true`) hides a file destination until it is reset.
  Override URLs are write-only: they are never returned, exported or put on
  the timeline, and the legacy `webhook_*` fields keep showing the file's.
- `runtime.backend` switches between `herdr` and `direct` (Delta Agent's built-in
  terminal host) without a restart. It is refused with `409 conflict` while a
  task is active or starting, or a queue reservation is held; finish or stop
  those tasks first. A run still marked active in the database from a runtime
  the server had left is ended as `runtime_switched` and its task fails with a
  retry hint. Panes of tasks already in review stay in the old runtime, and
  Delta Agent no longer opens their terminal there. Switching also moves the
  server's instance lock to the new runtime.
- `POST /api/settings/reset` deletes the named overrides; the file value
  applies again. `notifications.webhooks` resets every destination.
- `restart_required` lists what is read only at start-up: `server.addr`,
  `server.token`, `server.allowed_hosts`, `server.allowed_origins`,
  `server.public_url`, `server.tls`, `runtime.host_socket`, `herdr.session`, `storage.data_dir` and the
  `task_scope.*` keys. Patching or resetting one returns `400 invalid_input`
  telling the operator to edit config.toml and restart. Every other
  config.toml key is not live either: it is outside the patch vocabulary and is
  refused as unknown.
- Every applied change writes one `settings.changed` timeline event per key,
  with no `task_id`, in the same transaction as the override:
  `{key, action: "set"|"reset"|"add"|"remove", source, from, to}`. Destination
  events carry redacted destination views and `url_changed: true` instead of
  URLs. `Settings.history` returns the latest 20, with the
  `platform.paused`, `platform.resumed` and `platform.stopped` events among
  them (see [Pause and stop everything](#pause-and-stop-everything)).
- An override that no longer validates at boot (for example a limit stored
  before a stricter rule) is skipped with a warning; the file value applies
  and the row can still be reset.
- Settings are operator actions: they need the normal API token when one is
  configured, and a trigger secret never reaches them.
- After a change the server publishes the SSE notification `settings.updated`
  (no ids); clients refetch `GET /api/settings` (and `GET /api/agent-accounts`
  where account defaults are shown). A person's change of their own
  [subscription and model preferences](#subscription-and-model-preferences)
  publishes it too.

### Release check and What's new

The release check is opt-in and off by default (`[updates] check = false`). It
fetches one static manifest, `latest.json`, with standard HTTP headers and no
identifier:

```json
{
  "version": "1.5.0",
  "released_at": "2026-12-20T10:00:00Z",
  "release_url": "https://github.com/…/releases/tag/v1.5.0",
  "install_url": "https://github.com/…/releases/download/v1.5.0/install.sh"
}
```

The manifest holds no notes. What's new notes are the embedded
`CHANGELOG.md` section for the running version
(`GET /api/updates/whats-new`). The manifest
URL is `[updates] url`, else the manifest URL the binary was released with; a
dev build or one without that URL reports `manifest_configured: false` and
`POST /api/updates/check` returns `503 updates_unavailable`.

- The automatic check runs on start, when `updates.check` is turned on or
  `network.offline` is turned off, and hourly, at most once a day. It makes no
  request while `[updates] check` is off, offline mode is on, or no manifest
  URL is configured. The result is cached in `release_state` and drives
  `UpdateStatus` in `GET /api/updates`, `GET /api/settings` and the dashboard.
- `POST /api/updates/check` is an explicit admin action with the human gate: it
  runs even when `[updates] check` is off, but offline mode refuses with
  `409 network_offline`. A fetch or parse failure is recorded in `last_error`
  (and `checked_at`) and returned in the 200 status; policy and configuration
  refusals return an error instead.
- `POST /api/updates/whats-new/seen` records the running version as the last
  seen one. An upgrade leaves the previous version's mark behind, so the new
  version's notes are `unseen: true` until acknowledged; a fresh install marks
  its own version seen at first start, and a downgrade (or a version with no
  embedded section) is not unseen.
- A check or an acknowledgement publishes `updates.updated` (no ids). All four
  routes are server-wide (`projectScopes` `scopeNone`), not project-scoped.

Phase-3 configuration keys (all optional; existing configs keep working):

```toml
[ui]
notifications = true

[queue]
max_concurrent = 4   # >= 1; 0/unset means the default; counts active tasks only
max_per_repo   = 2   # >= 1; 0/unset means the default

[git]
worktrees = true     # new tasks in a git checkout get their own worktree
worktree_root = ""   # default ~/.local/share/delta-agent/worktrees; ~ is expanded
```

Negative queue limits are a configuration error. The worktree root is created
lazily on the first worktree creation.

Phase-4 keys are also optional and preserve Phase 3 behavior when unset:

```toml
[server]
auth = "on"             # "off": no sign-in, on loopback only
# token_sha256 = ""     # the operator token's SHA-256; the first start writes it
allowed_origins = []    # extra origins for mutating requests
allowed_hosts = []      # extra Host names accepted by the API (DNS-rebinding guard)
public_url = ""         # remote access: its host and origin are allowed; needs a token
tls = ""                # "" | "acme" | "files": HTTPS Delta Agent serves on https_addr

[logs]
format = "text"         # text|json

[storage]
data_dir = ""           # default $XDG_DATA_HOME/delta-agent (the <data dir>)
retention_days = 0      # 0 disables retention
trim_tool_output_days = 0 # cut tool output to its ends N days after a task finishes; 0 = keep
backup_dir = ""         # default <data dir>/backups
backup_time = "03:00"   # local HH:MM of the daily backup; "" disables scheduled backups
daily_backups = 7       # scheduled daily copies kept; 0 = none
weekly_backups = 4      # scheduled weekly copies kept; 0 = none
migration_backups = 1   # copies taken before an upgrade migrates the db; 0 = none
manual_backups = 5      # manual backups kept (Back up now, delta-agent backup); 0 = all

[herdr]
remote = ""             # experimental; herdr --remote <target>

[[agents.custom]]
kind = "aider"          # [a-z][a-z0-9_-]{0,31}, unique, not a built-in
label = "Aider"
binary = "aider"
args = []
transcripts = "terminal"  # custom kinds have no native parser
capabilities = []
```

`logs.format` must be `text` or `json` (JSON uses `slog` JSON records);
`retention_days`, `trim_tool_output_days`, `daily_backups`, `weekly_backups`,
`migration_backups` and `manual_backups` must be `>= 0` (`backup_time` is
`HH:MM` 24-hour or empty); a custom kind must match the agent-name rule,
must not shadow `claude`/`codex`/`opencode`/`agy`, and must have a non-empty `binary`
(which may differ from its `kind`).
An `herdr.remote` target may not start with `-` or contain whitespace.

### Modules

Optional features are grouped into modules that can be switched off.
Tasks, approvals, the review of each turn, the queue, pause and Settings are
not modules and are always on. The catalogue is fixed and served on
`GET /api/settings` as `modules`.

| Key | Off means |
| --- | --- |
| `issues` | no Issues page, triage badge or `c` shortcut; no work-tracking section in new task contexts and no `delta-agent-work-tracking.md` guide at a run start; `delta-agent:issue` blocks are not filed, and an automation task that left something for a person stays in `review` instead of closing (see below) |
| `fleet` | Subtasks. No subtask protocol in new contexts; `delta-agent:subtask` blocks are refused (`subtask.refused`, `{reason: "module_off", module: "fleet", blocks}`). Kept settings go on working. The key predates the retired Fleet page and named agents, and stays |
| `library` | no Library page or skill, memory and rubric pickers in New task; the skills, memories and rubric of kept settings, the pinned and important global memories, the checkout's memories and learning capture are left out of new contexts. Skills, memories and a rubric a request names still apply; `delta-agent:learnings` blocks are not proposed (see below) |
| `artifacts` | no Artifacts page or artifact picker; the `Delta Agent artifacts` skill is not composed into new contexts and no artifact guides are written at a run start; `delta-agent:artifact` blocks are not published (see below) |
| `bake_offs` | no Bake-offs page, rail item or dashboard section, and no bake-off option in New task. A comparison stays reachable by its link, and an undecided bake-off still announces that it is ready |
| `automations` | no Automations page; due schedule occurrences and trigger fires are skipped with reason `module_off` (see [Schedules](#schedules-and-webhooks) and [Triggers](#triggers)) |
| `connections` | no Connections page or Settings panels; connections are not loaded into runs, and new contexts name no connections or secrets |
| `git_review` | no Branches or Pull requests pages and no Open PR/MR button on a task. Worktrees, the diff and merge are core and stay |
| `insights` | no Insights page |

- **Where the setting lives.** `modules.enabled` is the global list
  (config.toml `[modules] enabled`, live-editable like `agents.allowed`). A
  config.toml without `[modules]` turns every module on, so an upgrade
  changes nothing. A new install's generated config.toml lists every
  module. Each project can switch a module on or off
  for itself (`Project.modules`); `enabled_modules` is the result.
- **Off hides, never deletes.** Data a module owns stays in the database and
  every endpoint still answers; switching the module back on shows it again.
- **Blocks of a module that is off stay in the reply.** An agent
  can still write a `delta-agent:artifact`, `delta-agent:learnings` or
  `delta-agent:issue` block while Artifacts, Library or Issues is off: a task
  created before the switch was taught the protocol, and a CLI skill or habit
  can produce one. Filing it would put it under a page the project hid, and
  stripping it would hide it from the reply too. So the tailer leaves the
  block in the stored reply and files, publishes or proposes nothing. Under
  the reply the conversation gets one status line per module, `Issue not
  filed: the Issues module is off in this project (Settings > Modules). The
  block stays in the reply above.` (`Artifact not published`, `Learning not
  proposed` for the others), and the timeline `issue.refused`,
  `artifact.refused` or `learning.refused` with `{reason: "module_off",
  module}`. A restart that reads the log again adds neither, and files nothing
  even when the module was switched on since: the block stays held. Other
  blocks in the same reply are handled as usual.
- **Automation tasks that left work stay in review while Issues is off.**
  A task a schedule or trigger started closes itself and files
  what it left for a person as a triage issue (see `done` under [Endpoints](#endpoints)).
  With Issues off that issue would sit under the hidden page, so Delta Agent
  files nothing and leaves the task in `review`, where the review queue (a
  core page) shows it, with one status line naming what it left and a
  `task.auto_done_held` event with `reason: "issues_off"`. What it left
  means failed review checks, unmerged or uncommitted work in the task's own
  worktree, and `delta-agent:issue` blocks of the run kept in the reply as
  above. A task that left nothing still closes. The task's `## Unattended
  run` context section still asks for `delta-agent:issue` blocks while Issues
  is off, since they are how its agent says it left something for a person;
  it says Delta Agent files none of them and that the task waits in review
  instead. Once held, the task is the person's to close, even after Issues
  is switched back on.
- **When it takes effect.** The rail and dialogs change at once
  (`settings.updated`). A task's context is composed when it is created, so a
  change applies to tasks created afterwards; guides are rewritten at each
  run start; a schedule occurrence, trigger fire or subtask block is checked
  when it happens, and an artifact, learnings or issue block when the tailer
  first reads its reply.
- The SPA opens a disabled module's page as an empty state that links to
  Settings › Modules. Detail pages (`/issues/{id}`,
  …) stay reachable from links elsewhere; the retired `/agents`,
  `/agents/{id}` and `/settings/named-agents` open Agent mode with the notice
  that says where named agents went.

### Connections and secrets

A **connection** links projects to a third-party service. It is
instance-wide (no `project_id`), like the live settings, and shared with every
project (`scope: "all"`, the default) or only the projects listed in
`projects`. Each project it is shared with uses it while it is enabled, unless
the project opted out.

```ts
interface Connection {
  id: string;                   // "con_…"
  name: string;                 // [a-z][a-z0-9_-]{0,39}, unique; the MCP server name
  description: string;          // rendered into task context; say what it is for
  kind: "mcp" | "api";
  transport?: "stdio" | "http" | "sse"; // mcp only
  command?: string;             // mcp stdio: the server command
  args?: string[];              // mcp stdio
  url?: string;                 // mcp http/sse endpoint, or an api base URL (optional for api)
  env_keys: string[];           // names of the stored env values, sorted (values are never returned)
  header_keys: string[];        // names of the stored header values (mcp http/sse)
  enabled: boolean;             // instance-wide switch
  auto_approve_tools: boolean;  // mcp only, default false: the agent calls this server's tools without asking
  scope: "all" | "projects";    // who it is shared with: every project, or only `projects`
  projects: string[];           // project ids for scope "projects"; [] for "all"
  disabled_projects: string[];  // projects that opted out
  agents: string[];             // agent kinds that load it: sse MCP is not loaded by codex
  unreadable?: boolean;         // stored values cannot be opened with this instance's key; re-enter them
  locked?: boolean;             // the secrets key is locked: runs skip it and PATCH answers 503 secrets_locked
  template?: string;            // the catalogue template it was set up from; absent for a custom one; never changes
  created_at: string;
  updated_at: string;
}

interface ConnectionInput {
  name?: string;
  description?: string;
  kind?: "mcp" | "api";         // required on create
  transport?: "stdio" | "http" | "sse";
  command?: string;
  args?: string[];
  url?: string;
  env?: Record<string, string | null>;     // stdio MCP: the server's env; api: variables for the agent's shell
  headers?: Record<string, string | null>; // http/sse MCP only
  enabled?: boolean;
  auto_approve_tools?: boolean; // mcp only; true on an api connection is invalid_input
  scope?: "all" | "projects";
  projects?: string[];          // replaces the list; only with scope "projects"
}
```

- **MCP** connections are loaded by each agent CLI at launch: Claude through
  `--mcp-config=<file>`, OpenCode through `OPENCODE_CONFIG=<file>` (both files
  are owner-only, under `<state dir>/connections/<project>/`, rewritten at
  every launch and emptied when nothing is left to load), Codex through `-c mcp_servers.<name>.…` overrides whose
  credential values travel in the workspace environment (`env_vars`,
  `env_http_headers`), never in argv. Codex has no SSE transport, so an `sse`
  connection is skipped for Codex runs. Antigravity CLI runs do not load MCP
  servers yet (each MCP connection is skipped with that reason); API
  connections still put their variables into its environment and context. An
  http/sse connection without headers
  relies on the CLI's own sign-in (for example Claude's `/mcp`).
- **Auto-approved tools** (`auto_approve_tools`, off by default, set only by
  the human) pre-approve every tool of that MCP server for the runs that load
  it: Claude gets `--allowedTools=mcp__<name>,…`, Codex
  `-c mcp_servers.<name>.default_tools_approval_mode="approve"`, OpenCode a
  `permission` rule `"<name>_*": "allow"` in its config file (OpenCode allows
  tools unless a user config says otherwise, so the rule only overrides an
  `ask`). Without it each CLI asks before every call to the server's tools,
  and the question appears in the task as an approval. Turning a connection
  into an `api` one clears the flag.
- **API** connections put their `env` values into the agent's shell
  environment for every run, and their name, description, base URL and
  variable names into the task context.
- Validation: `name` must be unique; `stdio` needs `command`; `http`/`sse`
  need an `http(s)` `url` and take `headers` (not `env`); `stdio` and `api`
  take `env` (not `headers`). Env names are `[A-Za-z_][A-Za-z0-9_]*`;
  `DELTA_AGENT_*`, `HERDR_*`, `CLAUDE_CONFIG_DIR`, `OPENCODE_CONFIG`, `PATH`,
  `HOME`, `SHELL`, `USER` and `TERM` are reserved. Two API connections cannot
  set the same variable.
- **Sharing.** `scope: "all"` reaches every project, including ones created
  later, and tasks filed under no project; `scope: "projects"` reaches only
  the listed project ids and no unfiled task. A request that sends `scope`
  or `projects` with scope `"projects"` needs at least one project, and every
  id must name a project (archived ones count): otherwise 400
  `invalid_input`. `projects` with scope `"all"` is `invalid_input`;
  switching to `"all"` clears the list. An edit that sends neither field
  keeps both, even a list that lost its last project to a deletion.
  Deleting a project takes it off every list. A project the connection is
  not shared with cannot opt in (409 `conflict`) but may record an opt-out,
  which applies once the connection is shared with it.
- A disabled connection, a project it is not shared with, a project opt-out,
  or stored values that cannot be opened mean the connection is not loaded. Each run records what it loaded
  on its timeline (`connections.loaded`, names only, with skipped ones and the
  reason, and `auto_approved` listing the loaded connections whose tools it
  may call without asking).
- Changes apply to runs started afterwards, including retries and resumes.
  Live agents keep what they were launched with.

#### Connection catalogue

The catalogue (`internal/connectors`) lists standard services, each with one
or more setup **methods**. A method is a connection template: its fixed parts
(kind, transport, command, URL) plus the **fields** the human fills in. The
UI walks the human through a method; the server renders it into an ordinary
connection and creates it through the same validation as `POST
/api/connections`. A connection made this way records the template's id in
`template`; it is provenance only (nothing at launch reads it) and editing
the connection keeps it.

Every text a person reads in the wizard comes with a sibling `<field>_msg`
(`{ code: string; params?: Record<string, string | number> }`): the key of
the `server.connectors.*` message of the panel's catalogue that words it, so
a translated panel shows the wizard in its language and falls back to the
English for a code it lacks. The worded texts are a template's `category`,
`summary` and `about`; a method's `label`, `summary` and `note`; a field's
`label` and `hint`; an option's `label`; and a step's `text`. The keys
follow the ids (`server.connectors.github.mcp.step2`,
`server.connectors.postgres.mcp.mode.option.restricted`,
`server.connectors.category.code`; every optional token's hint shares
`server.connectors.optionalToken`), carry no `params`, and older servers omit
them. Everything else stays English: names, marks, URLs, values,
`placeholder` (an example value), `requires` (program names) and a method's
`description`, which every task's context carries and agents read.

A configured `[connections] catalog_file` (a JSON file of
`{"templates": [...], "categories": [...]}` or a bare array of templates)
adds the user's own templates after the built-in ones and its categories
after the built-in categories, in file order. A custom template has the same
shape as `ConnectorTemplate` above and the same validation rules, may not
reuse a built-in id, and carries no `_msg` translations (a built-in category
keeps its `category_msg`; new categories and all other texts are English).
The server parses the file at start-up; a missing or invalid file fails the
start with the reason, and `ConnectionCatalogError` reports it. The same API
serves both, and connections created from a custom template record its id as
`template` like any other.

```ts
interface ConnectionCatalog {
  categories: string[];         // display order; each template's category_msg words it
  templates: ConnectorTemplate[];
}

interface ConnectorTemplate {
  id: string;                   // "github"
  name: string;                 // "GitHub"
  mark: string;                 // two-character monogram for a plain tile
  category: string;             // one of categories; the filter value, always English
  category_msg?: ServerMessage;
  summary: string;              // one line for the card
  summary_msg?: ServerMessage;
  about: string;                // the wizard's opening paragraph
  about_msg?: ServerMessage;
  connection_name: string;      // default connection name
  docs_url: string;
  methods: ConnectorMethod[];
}

interface ConnectorMethod {
  id: string;                   // "mcp", "cli", …
  label: string;
  label_msg?: ServerMessage;
  summary: string;
  summary_msg?: ServerMessage;
  recommended?: boolean;        // the method the wizard opens on (else the first)
  kind: "mcp" | "api";
  transport?: "stdio" | "http";
  command?: string;
  args?: { value: string; when?: string }[];
  url?: string;                 // may use {field} placeholders
  query?: ConnectorEntry[];     // appended to url
  env?: ConnectorEntry[];
  headers?: ConnectorEntry[];
  description: string;          // the connection's default description; may use {field}; never worded
  fields: ConnectorField[];
  steps: { text: string; text_msg?: ServerMessage; url?: string }[]; // the setup guide; a link may use non-secret {field}
  sign_in?: boolean;            // a remote server that signs in through the agent CLI when no credential is sent
  requires?: string;            // a program the agent's machine needs, such as "npx (Node.js)"
  note?: string;
  note_msg?: ServerMessage;
  agents: string[];             // agent kinds that load a connection made this way
}

interface ConnectorEntry { name: string; value: string; when?: string }

interface ConnectorField {
  key: string;                  // [a-z][a-z0-9_]*
  label: string;
  label_msg?: ServerMessage;
  type: "secret" | "text" | "url" | "toggle" | "select";
  required?: boolean;
  default?: string;
  placeholder?: string;         // an example value, never worded
  hint?: string;
  hint_msg?: ServerMessage;
  pattern?: string;             // a non-empty value must match
  options?: { value: string; label: string; label_msg?: ServerMessage }[]; // select only
}

interface ConnectorSetup {
  method?: string;              // default: the recommended method
  values?: Record<string, string>; // by field key
  name?: string;                // default: connection_name, or the first free connection_name-2, -3, …
  description?: string;         // default: the method's description, rendered
  enabled?: boolean;            // default true
  auto_approve_tools?: boolean; // mcp only, default false
  scope?: "all" | "projects";
  projects?: string[];
}
```

- **Rendering.** Every value is trimmed. A field missing from `values` takes
  its `default`; an empty required one, a value that misses its `pattern`, a
  `url` field that is not an http(s) address (a trailing `/` is dropped), a
  `select` value outside its options, a multi-line value, or a key the method
  has no field for is 400 `invalid_input`. A `toggle` is on for `true`, `on`,
  `yes` or `1`. `{field}` placeholders are substituted; an entry, argument or
  query parameter is left out when a field it uses is empty or its `when`
  toggle is off, so an optional token that is left empty sends no header and
  a `sign_in` server then signs in through the agent CLI (Claude's `/mcp`).
- **Secrets stay sealed.** A `secret` field is only ever used in env and
  header values, never in a URL, an argument, a description or a guide link,
  so it is sealed like any connection value and never reaches argv. The
  catalogue's tests enforce this for every template.
- An explicit `name` that is taken is 409 `duplicate_name`; without one the
  server picks the first free name. The create writes `connection.changed`
  with `template` and publishes `connection.updated`, like any create.

A **secret** is a credential an agent fetches by name when the work needs it.
A **project secret** belongs to one project. A **shared secret** is kept once
in the global settings (`shared: true`, empty `project_id`) and shared, like a
connection, with every project or only the listed ones. Inside a project its
own secret wins over a shared one of the same name (ignoring case): tasks see
and read the project's, and `GET /api/secrets` lists the shared one in
`shared` all the same.

```ts
interface Secret {
  id: string;                   // "sec_…"
  project_id: string;           // "" for a shared or personal secret
  shared: boolean;              // kept in the global settings
  personal?: boolean;           // one account's own (see Personal secrets)
  owner_user_id?: string;       // personal secrets only: whose
  scope?: "all" | "projects";   // shared and personal secrets only; see Connection.scope
  projects?: string[];          // shared and personal secrets with scope "projects" only
  name: string;                 // [A-Za-z_][A-Za-z0-9_]{0,63}, unique per project, among shared secrets, or per owner, ignoring case
  description: string;          // rendered into task context: when to use it
  always_ask: boolean;          // every task needs the human's consent first
  unreadable?: boolean;         // see Connection.unreadable
  locked?: boolean;             // the secrets key is locked: reads answer 503 secrets_locked
  created_at: string;
  updated_at: string;
}

interface SecretInput {
  name?: string;
  description?: string;
  value?: string;               // write-only; required on create
  always_ask?: boolean;
  shared?: boolean;             // on create: a shared secret, not one of the request's project
  scope?: "all" | "projects";   // shared secrets only (invalid_input on a project secret)
  projects?: string[];          // shared secrets only; replaces the list, with scope "projects"
}

interface SecretAccess {
  id: string;
  name: string;
  description: string;
  always_ask: boolean;
  personal?: boolean;           // the task owner's personal secret
  access: "available" | "ask" | "pending" | "approved" | "denied";
  request?: SecretRequest;      // the task's latest request for it
}

interface SecretRequest {
  id: string;                   // "srq_…"
  project_id: string;
  task_id: string;
  run_id?: string;
  secret_id: string;
  secret_name: string;          // snapshot at request time
  reason: string;               // the agent's words; untrusted text
  status: "pending" | "approved" | "denied" | "revoked";
  created_at: string;
  decided_at?: string;
}

interface SecretDecision {
  request: SecretRequest;
  notified: boolean;            // the task's idle agent was told in its conversation
}
```

- Values are write-only. They are stored sealed with the instance key
  (`<state dir>/secrets.key`, created on first use, owner-only), never
  returned by any list or detail endpoint, never exported and never written
  to the timeline. The state directory is `[storage] data_dir`, or the
  database's folder when that is unset. How the key file is protected is
  under [Secrets key](#secrets-key).
- Every task of the project gets a `## Secrets` context section with each
  secret's name, description and "ask first" flag (its owner's personal
  secrets that reach the project, then its project's own, then the shared
  ones that reach it, each only where an earlier one does not use the name),
  and the commands below. It says that only an "ask first" secret needs the
  human's consent, and that a new credential belongs here, not in a project
  file; a project's task without any secret gets that part too. Like the rest
  of the context it is a snapshot taken at creation.
  `GET /api/tasks/{id}/secrets` and the read and request routes resolve a name
  the same way. A task filed under no project gets the shared secrets with scope
  `"all"`.
- `scope` and `projects` follow the connection rules under **Sharing**.
  Narrowing a shared secret so it no longer reaches a project revokes that
  project's pending and approved requests for it (`secret.revoked` on each
  task with a `reason`, and `task.updated`); its tasks then answer 404 for
  the name. `shared` cannot change on PATCH.
- `GET /api/tasks/{id}/secrets/{name}` (name ignores case) answers the value
  as `text/plain` with `Cache-Control: no-store`, so an agent can use it in a
  command substitution without printing it. The task must have an agent at
  work: `queued`, `done`, `stopped` and `failed` answer 409 `task_not_live`.
  A value the instance key cannot open answers 409 `secret_unreadable` (the
  human re-enters it); while the key is locked it answers 503
  `secrets_locked` (retry after the human's next request). The first read per
  run and secret writes
  `secret.used` (name only) on the timeline.
- An `always_ask` secret answers 403 until the human approved a request of
  this task: `consent_required` (never asked, or the approval was revoked),
  `consent_pending`, `consent_denied` (the latest request was refused; asking
  again files a new one). The agent files a request with
  `POST /api/tasks/{id}/secrets/{name}/request {reason}` (`reason` required,
  at most 1000 characters); a second request while one is pending or
  approved returns that one, and a secret that does not ask answers
  `access: "available"` without filing anything. Filing writes
  `secret.requested` and publishes `task.updated`. TaskView carries the
  task's requests (`secret_requests`, newest first) and the pending count
  (`pending_secret_requests`, also on list views and on dashboard rows).
- Approve, deny and revoke are human gates. Approving lets that task read the
  secret for the rest of the task (every run) until revoked; it does not
  extend to other tasks. Approve and deny tell the task's agent in its
  conversation when it is live and idle (`notified`); otherwise it is told
  once it is idle, unless a read already showed it. Each decision writes `secret.approved`,
  `secret.denied` or `secret.revoked` and publishes `task.updated`.
- Deleting a secret revokes its pending and approved requests. Deleting a
  task deletes its requests; deleting a project deletes its secrets, requests
  and opt-outs and takes it off every connection's and shared secret's
  `projects`.
- `delta-agent backup` copies the database, so the sealed values come along;
  they open only with the same `secrets.key`. Keep the key with the backup,
  or re-enter the values after a restore on another machine.
- Connection and secret changes write a task-less timeline event
  (`connection.changed`, `secret.changed`: action, id, name, `shared` for a
  shared secret, `scope`/`projects` when created or when they changed, and
  `template` when a connection is created from the catalogue; never a value)
  and publish `connection.updated` or `secret.updated`.

#### Sandbox questions

What a task in Delta Agent's sandbox asks a person before something leaves it
(Ask first; `docs/runtime-model.md`, Questions at the edge). A secret set to
"always ask" keeps its own request, above; in Sandboxed and Read only that
request is refused at once (403 `human_gate`).

```ts
interface SandboxQuestion {
  id: string;
  project_id: string;
  task_id: string;
  run_id: string;
  kind: "host" | "push" | "tool" | "connection";
  host?: string;                // as the agent asked for it; untrusted text
  port?: number;
  private?: boolean;            // the name leads to a private network, at address
  own_machine?: boolean;        // ... or to the machine the task runs on
  address?: string;
  branch?: string;              // a push: the task's own branch
  commit?: string;              // a yes pushes this commit and no later one
  commits?: number;             // how many it adds; absent when unknown
  connection_id?: string;       // a tool or an API connection
  connection?: string;
  tool?: string;                // the MCP server's name for it; untrusted text
  input?: string;               // what the agent wants to call it with (masked, at most 4000 characters); untrusted text
  input_cut?: boolean;          // there was more of it
  reason?: string;              // a push or a connection: the agent's words; untrusted text
  doing?: string;               // what the agent was busy with (masked); untrusted text
  status: "pending" | "allowed" | "denied";
  scope?: "task" | "project";   // what a yes holds for
  decided_by?: string;          // the account; absent for the operator
  outcome?: string;             // what went wrong with an allowed push
  created_at: string;
  decided_at?: string;
  told_at?: string;             // when the agent heard the answer
}
interface SandboxAnswered {
  question: SandboxQuestion;
  notified: boolean;            // the agent heard it by now: its connection went on, or a message
}
interface SandboxPush {
  status: "asked" | "pushed";
  branch: string;
  commit: string;
  message: string;              // for the agent
  question?: SandboxQuestion;   // when asked
}
```

- `POST /api/sandbox-questions/{id}/answer` is a human gate: no run token and
  no Agent-mode agent passes it. `task` adds a host to the task's sandbox
  hosts, `project` to the project's (403 without the admin role, 400 for a
  push), `no` refuses. It opens the host in the live run at once. A yes to a
  push pushes before it answers; what went wrong is in `question.outcome`. For a
  tool, `task` allows this form of it in the task and `project` sets it to
  `allow`; for an API connection likewise.
- `POST /api/tasks/{id}/push-request` takes `{reason}` (required, at most 1000
  characters) from the task's own run token. While a push waits for an
  answer, asking again returns that question, for the commit it names. 403 `human_gate` in Sandboxed and after a no
  to that commit, 403 `sandbox_reads_only` in Read only, 400 outside the
  sandbox, 409 `conflict` with the reason when nothing can be pushed: no
  commits, a protected branch, another branch, a rewritten commit that waits
  for a person, or history that the Git host's branch does not lead to.
- Asking and answering write `sandbox.asked` and `sandbox.answered`, a push
  `sandbox.pushed`, and each publishes `task.updated`.

#### Connection tools

What the sandboxed tasks of a project may do with each tool of a connection
(`docs/runtime-model.md`, Connections through the gateway). Other tasks do not
follow it.

```ts
interface ConnectionTool {
  tool: string;                 // the MCP server's name; "" = the API connection itself
  setting: "" | "allow" | "ask" | "refuse"; // "" = not decided
  reads: boolean;               // a person's word that it only reads
  says_reads: boolean;          // the server's; only a suggestion
  title?: string;               // title, description and inputs are the server's words: untrusted text
  description?: string;
  inputs?: string;              // names, the required ones first
  fingerprint?: string;         // the form the server last described
  changed?: boolean;            // another form than the one decided about: allow and reads no longer hold
  gone?: boolean;               // the server no longer has it
  decided_by?: string;
  decided_at?: string;
  seen_at?: string;
}
interface ConnectionToolList {
  tools: ConnectionTool[];
  connection?: ConnectionTool;  // the one setting of an API connection
  unavailable?: string;         // why a sandboxed task does not get the connection
  unavailable_code?: "git_sign_in" | "browser_sign_in" | "no_memory_limit";
  dropped?: number;             // tools left out of a fresh list: no usable name or input, or a name twice
}
interface ToolSettingInput {
  tool: string;
  setting: "" | "allow" | "ask" | "refuse";
  reads: boolean;
  fingerprint: string;          // of the tool as it was shown
}
interface ConnectionRequest {
  status: "allowed" | "asked";
  variables?: string[];         // when allowed: read each with GET …/values/{variable}
  message: string;              // for the agent
  question?: SandboxQuestion;   // when asked
}
```

- `POST /api/tasks/{id}/mcp/{connection}` is what a sandboxed run's CLI gets in
  place of the MCP server. It takes one message per request (a batch is refused),
  keeps no session and opens no stream. A refused tool answers a tool result with
  `isError`, so that the model reads why.
- Writes `connections.loaded`, `connection.tool` (`tool`, `outcome`),
  `connection.used` and `connection.unavailable` on the task's timeline: names,
  never an input, a result or a value. A change of settings is
  `connection.changed` with `tools_set`.

#### Registry logins

A **registry login** is a username and a password (or token) for one
container registry, which Delta Agent's server downloads a project's private
devcontainer features with (see Project container image). Like a connection
it is instance-wide and shared with every project (`scope: "all"`, the
default) or only `projects`. The password is write-only: sealed with the
secrets key, never returned, never put in a task's context, the engine's
arguments, a build context, an image, a log or the timeline.

```ts
interface RegistryLogin {
  id: string;                 // "rgl_…"
  registry: string;           // host[:port], lower case, as a feature reference names it; unique
  username: string;
  scope: "all" | "projects";
  projects: string[];         // project ids for scope "projects"; [] for "all"
  unreadable?: boolean;       // this instance's key does not open the password; re-enter it
  locked?: boolean;           // the secrets key is locked: a build that needs the login fails until it opens
  created_at: string;
  updated_at: string;
}

interface RegistryLoginInput {
  registry?: string;          // required on create; "https://" and a trailing "/" are dropped
  username?: string;          // required on create; no ":" or control characters, at most 256 bytes
  password?: string;          // required on create; trimmed, at most 16 KiB; absent on update keeps it
  scope?: "all" | "projects";
  projects?: string[];
}
```

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/registry-logins` | — | `{registry_logins: RegistryLogin[]}` by registry |
| POST | `/api/registry-logins` | `RegistryLoginInput` | `201 RegistryLogin` |
| PATCH | `/api/registry-logins/{id}` | `RegistryLoginInput` | `RegistryLogin` |
| DELETE | `/api/registry-logins/{id}` | — | `{deleted: true, id}` |

- POST, PATCH and DELETE are human gates (`403 human_gate` for a run token).
- `registry` must be a host name with a dot or a port, with no path and no
  scheme but `https://`: `400 invalid_input` otherwise. A second login for a
  registry is `409 duplicate_name`. Sealing while the key is locked answers
  `503 secrets_locked`.
- Use: when a registry answers a feature download of a project the login
  reaches with `401`, the login answers that registry's own challenge (a
  `401` from a host it redirected to is answered anonymously): Basic
  credentials (and `account`) to the https token service a Bearer challenge
  names, or Basic credentials on each request to the registry for a Basic
  challenge. Blob redirects to another host get no `Authorization`. A
  registry with no login reaching the project is asked anonymously; so is
  one whose login cannot be looked up or opened, and that reason is added to
  the error if the registry refuses. A refusal names what to do ("a private
  feature needs a registry login for ghcr.io", or that the login does not
  reach the repository). The build log names the username used.
- A base image pull (a definition's or project's image, a Compose service's
  image, a Dockerfile's `FROM`/`COPY --from` image, a configured
  `[container] image` with a login shared with every project) uses the login
  for the image's registry (`docker.io` also matches `index.docker.io` and
  `registry-1.docker.io`) when one reaches the project: the engine gets it
  for that pull only (Docker in the `X-Registry-Auth` header of one engine
  API request on its unix socket, Podman in a one-pull owner-only
  `--authfile`), never in its arguments, the image or a log. Without one,
  or when it cannot be looked up or given to the engine, the engine pulls
  with its own login. A refused pull fails the start with the registry, the
  Settings page and `docker login <registry>` / `podman login <registry>` as
  the server's user, or with the username of the stored login it refused.
- Changes write a task-less `registry_login.changed` (action, id, registry,
  `scope`/`projects`; never the username or password) and publish
  `registry_login.updated`. Deleting a project takes it off every login's
  `projects`.

#### Secrets key

```ts
interface SecretsKeyStatus {
  state: "none" | "plain" | "locked" | "open"; // none: nothing sealed yet
  protected: boolean;           // nothing on disk opens the key
  slots?: number;               // admins' passwords that open it (key slots)
  passkey_slots?: number;       // admins' passkeys that open it (key slots)
  own_slot?: boolean;           // the caller's password opens it (GET /api/secrets-key, /api/me/secrets-key/*)
  own_passkey_hosts?: string[]; // the hosts at which a passkey of the caller opens it (same routes)
  passwords_only?: boolean;     // only admins' passwords and passkeys open it, or will once a password locks it: no operator token does
  lockable?: boolean;           // GET /api/secrets-key only: the caller's password would lock it now, or open it too
  note?: string;                // what to do about an unprotected or locked key, or what a passwords-only key risks
  note_msg?: ServerMessage;     // the note's message; a raw error (an unreadable key file) has none
}
```

How `<state dir>/secrets.key` is stored follows `[server]`:

- `token_sha256`: the key is sealed under a key derived from the operator
  token (PBKDF2-HMAC-SHA512, AES-256-GCM), so neither the file nor the hash
  in config.toml opens it (`protected: true`). It opens in the server's
  memory on the first request after a start that presents the operator
  token (Bearer, `X-Platform-Token`, the session cookie, or `POST
  /api/auth/session`); a run token never opens it. An existing plain key is
  locked in place then. Until it opens:
  - an agent's `GET /api/tasks/{id}/secrets/{name}` and a `PATCH
    /api/connections/{id}` answer `503 secrets_locked`;
  - connections and secrets list with `locked: true`, and runs skip locked
    connections (listed on the timeline);
  - queued tasks of a project that holds sealed values (a secret of its
    own or shared with it, or an enabled connection shared with it that it
    did not opt out of) wait in the queue, and are admitted once the key
    opens;
  - live transcripts of such a project are not stored, and its terminal view
    answers `503 secrets_locked`, because masking needs the values; the
    transcript is stored, masked, once the key opens;
  - for the same reason a write that stores text in such a project (creating
    or editing an issue, an issue comment, a memory or an artifact) answers
    `503 secrets_locked`, and its tracker does not sync. Only a run token
    meets this: a request with the operator token opens the key first.
- user accounts and no `token_sha256`: the key is locked with admins'
  passwords and passkeys alone (below), `protected: true` and `passwords_only: true`.
- a plaintext `token` and no accounts: the key is locked with that token,
  which config.toml holds, so `protected: false`.
- no token and no accounts: the key is 32 raw bytes, `protected: false`.

`delta-agent secrets relock` rewraps the key when the token changes (both
tokens on stdin); `delta-agent secrets status` and `delta-agent doctor` print the
state. The server process is marked non-dumpable, so a same-user agent cannot
read the open key from its memory; root can.

##### Key slots (admins' passwords)

A locked key file also holds a slot per enabled admin with a password: the
same key wrapped under that password (PBKDF2-HMAC-SHA512 over a salt with a
fixed slot label, AES-256-GCM bound to the slot's account id). `slots` counts
them; `own_slot` (only on `GET /api/secrets-key` for a signed-in account)
says the caller's password opens the key.

- `POST /api/auth/login` by such an admin opens a locked key, as the
  operator token does; a task-less `secrets.unlocked` event names them
  (`{user, via: "password"}`). With the key open, the sign-in adds the
  admin's slot when it is missing or was made with an older password.
- `POST /api/me/secrets-key/unlock` does the same for a browser whose
  session outlived a restart. It counts against the sign-in limit.
- A new password rewraps the slot while the key is open (and `POST
  /api/me/password` opens a locked key with the current password first); a
  password set while the key is locked, the role leaving admin, disabling or
  deleting the account drop it. `delta-agent user passwd|role|disable|remove`
  drops it too. At start and whenever the key opens, slots of accounts that
  may no longer hold one, or made with an older password, are dropped.
- The slots live in the key file, never the database, so a database backup
  opens nothing on its own. `delta-agent token new` and `delta-agent secrets
  relock` keep them; storing the key plain drops them. A plain key has none.
- A slot made with an earlier password still opens with that password when
  the account has it again (a database restored from before a password
  change, set back with `delta-agent user passwd`); it is wrapped anew then.

##### Key slots of passkeys (WebAuthn PRF)

An enabled admin's passkey holds a slot too when its authenticator and
browser support the WebAuthn PRF extension (`hmac-secret`): the same key
wrapped under the 32 bytes the passkey computes from a fixed input, bound to
the account id and the passkey id. `passkey_slots` counts them;
`own_passkey_hosts` lists where the caller's work. The output arrives as
`clientExtensionResults.prf.results.first` (base64url) of a credential, is
used only when the authenticator verified its user (the UV flag), and is
never stored, logged or returned.

- `POST /api/auth/passkey` by such an admin opens a locked key with the
  passkey's slot (`secrets.unlocked` with `{user, via: "passkey",
  passkey}`). With the key open it makes the slot when it is missing or does
  not open with this output. Passwordless options ask every passkey for it
  (`extensions.prf.eval`); second-factor options ask only the passkeys that
  hold a slot (`evalByCredential`), because the extension makes the
  authenticator verify its user.
- `POST /api/me/passkeys` makes the slot when the creation gave the output
  (`opens_key: true`). An admin's passkey that supports the extension but
  gives nothing yet answers `confirm_key: true`: run the two calls below
  with its id. Neither happens while the key is locked or not yet locked
  with a token or password.
- `POST /api/me/secrets-key/passkey/options` with `{passkey?}` → `{flow,
  options}` (user verification required). With the key locked,
  `allowCredentials` holds the caller's passkeys at this address that hold a
  slot; with it open, all of them, or the one named. `409
  illegal_transition` when none can, the caller is no admin or the key is
  not locked under anything yet; `404` for a passkey that is not the
  caller's.
- `POST /api/me/secrets-key/passkey` with `{flow, credential}` →
  `SecretsKeyStatus`: opens the locked key, or makes the passkey's slot. `400
  invalid_input` for an unknown or used flow, another account's, or a
  refused credential; `409 illegal_transition` when the passkey gives no PRF
  output or its slot does not open the key. The flow signs nobody in.
- The slot goes when the passkey is removed, the role leaves admin, or the
  account is disabled or deleted. A new password keeps it. Start and every
  opening drop slots of passkeys that are gone.
- A passkey never locks a plain or missing key, and never replaces the
  wrapping under a plaintext `[server] token`: only a password does.

##### Accounts without token_sha256 (passwords only)

With user accounts and no `[server] token_sha256` the key file is locked
with slots alone: the same `platform-secrets-key/v2` document without the
operator token's `kdf`, `iterations`, `salt`, `nonce` and `sealed_key`.

- The first admin password the server sees while the key is plain or not
  made yet locks it with that admin's slot: `POST /api/users` (the first
  admin from the panel), `POST /api/auth/login`, a new password through
  `PATCH /api/users/{id}` or `POST /api/me/password`, or `POST
  /api/me/secrets-key/unlock` (`lockable`). A plain key keeps its key; with
  none a new one is written locked. A task-less `secrets.locked` event
  records it (`{user, via: "password", was: "plain" | "missing"}`).
- Until then the status is `plain` (or `none`) with `passwords_only: true`,
  `protected: false` and a note that says what the lock risks; once locked,
  `protected: true` and the note keeps saying it (`delta-agent doctor` warns).
- A key still locked under a plaintext `[server] token` opens with it until
  an admin's password does; then that wrapping is dropped (`secrets.locked` with
  `{via: "password", was: "config_token"}`), at once or at the next start.
  The plaintext token neither opens nor locks the key through the API.
- After a restart the key waits for an admin's sign-in with their password
  or a passkey that holds a slot, or for `POST /api/me/secrets-key/unlock` or
  `/passkey`, with every effect listed above for a locked
  key.
- An account change that would take away the last password or passkey that
  opens it (the role leaving admin, disabling, deleting, or a new password
  while the key is locked) answers `409 illegal_transition`, naming the
  account. So does removing the last passkey that opens it.
- With `token_sha256` set later, the key keeps working with the slots; once
  an admin's sign-in has opened it, the first request with the operator
  token wraps the key under that token too. Until then `passwords_only` is
  true and the note says so.

## Authentication

Every request under `/api/` needs a sign-in, except the routes marked public.
`[server] auth` decides:

- `"on"` (what a new config.toml says): a start without an operator token and
  without accounts makes a token, writes its SHA-256 as `[server]
  token_sha256` and prints a one-time sign-in link.
- `"off"`: no sign-in until a user account exists. `token` and `token_sha256`
  are ignored, every behavior below is bypassed, no cookie is set and every
  caller without a run token acts as an admin.
- unset (a file from before the key): on when a token is set or the database
  does not exist yet, else off, with a warning.

`delta-agent serve` refuses to start without an operator token when a listener is
beyond loopback or `[server] public_url` is set, whether or not accounts exist.

### The operator token

One shared token, as `[server] token_sha256` or, in plain text, `[server]
token`. A sign-in link carries a one-time code or the token in the URL fragment
(`/#token=…`), which the SPA posts to `POST /api/auth/session` and removes from
the address bar.

- `POST /api/auth/session` with `{token}` takes the operator token, compared in
  constant time, or a sign-in link's code (`pll_…`). A code works once: 24 hours
  for the link of the start that made the token, 15 minutes for one of `delta-agent
  token url`; used, expired or of an older token it is `401 link_used`. Either
  one sets `platform_token`, an HttpOnly `SameSite=Strict` cookie with `Path=/`
  and `Max-Age` 30 days, and returns `{ok:true}`. The cookie holds an operator
  session (`plo_…`), not the token; only its hash is stored, with the token
  sealed under it. A cookie from before sessions holds the token itself, still
  works, and is replaced by `GET /api/auth/status`. The cookie is
  `Secure` when the request scheme is https, including
  `X-Forwarded-Proto: https` from a TLS-terminating proxy, or when the
  request `Host` is an `https://` `[server] public_url`'s host, with no port
  or with that URL's port (443 when it names none). Responses on
  Delta Agent's own HTTPS listener carry `Strict-Transport-Security`. A mismatch
  returns `401 {"error":{"code":"unauthorized"}}` and sets no cookie. The
  token is in the response (`operator_token`) in one case: the first sign-in
  with a link while nobody has seen the token yet.
- `POST /api/admin/operator-token` with `{}` makes a new token while the server
  runs and returns `{token}` once (`Cache-Control: no-store`). It turns sign-in
  on (`auth = "on"`), writes `token_sha256`, drops a plain `token`, moves the
  open secrets key to the new token and ends every operator session and link;
  a caller without an account gets a new cookie. A locked secrets key is
  `409 conflict`: moving it needs it open. A task-less
  `operator_token.changed` event (`{replaced}`) records it, never the token.
- Wrong operator tokens, posted or presented as a header or cookie, are
  counted by distinct value: ten from one client address in 15 minutes (an
  IPv6 /64 counts as one, `X-Forwarded-For` is believed from this machine
  only), or a hundred through one peer, and any further token from there is
  `429 too_many_attempts` with `Retry-After`, the right one included. Sessions,
  links, accounts and run tokens are not affected.
- The operator token still unlocks the secrets key (see
  [Secrets key](#secrets-key)) whatever else is presented beside it.

### User accounts and roles

Creating the first account (`POST /api/users`, or `delta-agent user add` on the
server) turns accounts on, and from then on every request must sign in. Each
person has a username, a password (PBKDF2-HMAC-SHA512, 210,000 iterations;
only the hash is stored) and one role:

| Role | May |
| --- | --- |
| `viewer` | read everything a signed-in person can read, except a secret's value |
| `operator` | also every other mutating route: create, steer, answer, merge, mark done, issues, artifacts, schedules, triggers |
| `admin` | also the admin routes below and every `/api/users` route |

The server enforces the role in the guard, before any handler runs
(`internal/api/roles.go`): a route outside the caller's role is
`403 {"error":{"code":"role_forbidden"}}`. Every read needs `viewer`, every
mutating route needs `operator`, and these need `admin`: `/api/users` and
`/api/users/{id}` (every method), every `/api/admin/*` route, `PATCH
/api/settings`, `POST /api/settings/reset`, `POST /api/health/fix`, `POST
/api/webhooks/test`, `GET /api/fs`, `POST/PATCH/DELETE` projects, `POST
/api/projects/{id}/import`, `POST /api/projects/clone`, `POST
/api/projects/sample`, `DELETE /api/projects/{id}/sample`, `PUT /api/projects/{id}/cost-policy`, `PUT /api/projects/{id}/sandbox`, `PUT /api/projects/{id}/sandbox/personal`, `PUT /api/agent-notices/{id}`, `PUT /api/spend-policy`, `POST/PATCH/DELETE`
checks and dialog rules, `POST /api/skill-sources` and `…/{id}/pull`, `GET
/api/tasks/{id}/secrets/{name}` (a value in plain text), `POST/PATCH/DELETE`
secrets and connections, `POST /api/connections/catalog/{template}`, `PATCH
/api/projects/{id}/connections/{connection_id}`, its `PUT …/tools` and `POST …/tools/refresh`, `POST
/api/secret-requests/{id}/*`, `POST /api/sandbox-questions/{id}/*`, registry logins, `POST/DELETE
/api/claude/accounts`, `PUT /api/claude/accounts/{id}/folder`, `PUT
/api/agent-accounts`, `PUT /api/agent-billing`, `PUT/DELETE
/api/agent-logins`, `PUT/DELETE /api/issues/tracker` and `PATCH
/api/issues/settings`. `GET /api/health/diagnostics` and the two
`/api/support/*` reads need `operator`. Every
person may use `/api/me` and `/api/me/*` for their own account, register
and manage their own push devices (`POST /api/push/devices`,
`PATCH/DELETE /api/push/devices/{id}`, `POST …/{id}/test`; another person's
device is `404` unless they are an admin), and watch tasks (`PUT/DELETE
/api/tasks/{id}/watch`).

The split between operator and admin separates duties; it is not a hard
boundary. An operator starts agents that run commands as the server's OS user
(or the agent user), and an agent can read what that user can read. The hard
boundary is between viewer and operator: a viewer cannot start, steer or
message an agent, answer a dialog, or read a secret's value.

The last enabled admin cannot be demoted, disabled or deleted
(`400 invalid_input`). Disabling an account or changing its password ends its
sessions; deleting it also revokes its personal API tokens.

Credentials, in the order the guard reads them:

- a run token (`plt_run_…`) always makes the caller that run's agent, see
  [Run tokens](#run-tokens);
- the `platform_session` cookie (HttpOnly, `SameSite=Strict`, `Path=/`, 30
  days, `Secure` as above), set by `POST /api/auth/login`;
- a personal API token (`plu_…`) as `Authorization: Bearer` or
  `X-Platform-Token`;
- an operator session as the `platform_token` cookie, or the operator token (or
  a session) as `Authorization: Bearer` or `X-Platform-Token`. Beside accounts it acts as an admin named
  "Operator token" on the timeline, so it stays the way in when every admin
  password is lost, and it is what unlocks the secrets key.

A session or personal token that is unknown, expired or whose account is
disabled is `401 unauthorized`.

Sign-in routes (all public):

- `GET /api/auth/status` returns `{required, authenticated, accounts,
  token_sign_in, role?, via?, user?}`. `required` is true when a token is set
  or accounts exist; `token_sign_in` says the operator token is configured;
  `via` is `session`, `api_token`, `operator_token`, `run_token` or `open`;
  `user` is the signed-in [User](#users). With sign-in off, `required` is
  false, `authenticated` true and `role` `admin`.
- `POST /api/auth/login` with `{username, password}` returns `{user}` and
  sets `platform_session`, ending this browser's previous session. Without
  accounts it is `409 no_accounts`; a wrong name or password is
  `401 unauthorized` (the same message for both, and an unknown name costs
  the same hash); five failures for one username in 15 minutes are
  `429 too_many_attempts` (with `Retry-After`) until the window passes, and
  so is a sign-in while four password checks already run.
- `POST /api/auth/logout` ends the session and clears both cookies;
  `{ok:true}`.

#### Sign-in methods: passkeys and single sign-on

Beside a password, a person signs in with a passkey (WebAuthn) or through
the team's OpenID Connect provider. All three end in the same
`platform_session` cookie. `GET /api/auth/status` also returns, once
accounts exist:

```ts
interface AuthStatus {
  // …the fields above
  require: "any" | "strong";   // [auth] require: strong = a passkey or single sign-on
  methods?: {                  // present when accounts exist
    passkey: boolean;          // this address can hold passkeys: a host name (not an IP address)
                               // reached over https, or localhost
    oidc: null | {             // null: single sign-on is not configured
      label: string;           // the button says "Sign in with <label>"
      available: boolean;      // false: it cannot run now
      reason?: "network_offline" | "secrets_locked" | "secret_unreadable"; // why sign-in is unavailable
    };
  };
}
```

**The policy.** `[auth] require` is `any` (default) or `strong`. Under
`strong` a password alone is refused with `403 strong_sign_in_required`;
a passkey, single sign-on, or a password followed by a passkey signs in.
A password an admin set (`POST /api/users`, `PATCH /api/users/{id}` with
`password`) or `delta-agent user add`/`passwd` set is enough on its own for 24
hours (`recovery_until` on the User): the way back in for a person who lost
their passkey or whose provider is down, and for a new account to register
its first passkey. The operator token is never affected. Sessions opened
before the policy changed run out as usual.

**Starting a ceremony is limited.** At most ten `POST
/api/auth/passkey/options` and ten `POST /api/auth/oidc/start` requests a
minute may come from one client address; more are `429 too_many_attempts`
with `Retry-After`, and other clients are unaffected. The address is the
network peer, or behind a reverse proxy on this host the rightmost
`X-Forwarded-For` entry it appended (`X-Real-IP` when absent).

**Passkeys.** The relying party is the host name the browser is on
(`localhost`, a tailnet name, `[server] public_url`'s host), so a passkey
works only at the address it was registered at; an IP address holds none.
Options and credentials use the WebAuthn Level 3 JSON forms
(`PublicKeyCredentialCreationOptionsJSON`,
`PublicKeyCredentialRequestOptionsJSON`, and the `toJSON()` of the
credential: every binary field base64url without padding). A challenge
lasts 5 minutes and is used once; `flow` names it. The `Origin` of the
request must be the origin in the credential's client data.

- `POST /api/auth/login` with a right password for an account that has a
  passkey answers `200 {second_factor: {flow, options}}` and sets no cookie:
  `options` lists that account's passkeys (`allowCredentials`), and the SPA
  finishes with `POST /api/auth/passkey`. Inside the recovery window it
  signs in with the password alone. When none of the account's passkeys
  belongs to the address the request came to, the password is refused with
  `403 passkey_elsewhere` (its message names their hosts) rather than let
  through alone: every loopback name reaches the server, so a second factor
  that another `Host` skipped would be none. A password that opens the
  secrets key opens it at this step; the passkey after it opens a key that
  is still locked when it holds a slot (see [Secrets key](#secrets-key)).
- `POST /api/auth/passkey/options` with `{}` → `{flow, options}` for a sign-in
  with any passkey this site holds (`userVerification: "required"`, no
  `allowCredentials`). `400 passkeys_unavailable` on an address that cannot
  hold passkeys; `409 no_accounts` without accounts.
- `POST /api/auth/passkey` with `{flow, credential}` → `{user}` and sets
  `platform_session`. A passwordless sign-in needs the authenticator's user
  verification (PIN or biometrics); a second factor needs only its presence.
  An unknown, expired or used flow, a passkey that is not registered here,
  a bad signature or a disabled account is `401 unauthorized`.

**Single sign-on (OIDC).** Authorization code with PKCE (S256), `state` and
`nonce`, against the provider's discovery document
(`<issuer>/.well-known/openid-configuration`, cached for an hour). The ID
token must be signed (RS256/384/512, PS256/384/512, ES256/384/512 or EdDSA)
by a key of the provider's JWKS, name the configured issuer, have the client
id as its audience and carry the flow's nonce. The redirect URI is
`<the origin the browser is on>/api/auth/oidc/callback`; register one per
address people open Delta Agent at.

- `POST /api/auth/oidc/start` with `{next?}` → `{url}`: navigate the browser
  there. It sets `platform_oidc` (HttpOnly, `SameSite=Lax`,
  `Path=/api/auth/oidc`, 10 minutes), which ties the flow to this browser.
  `next` is a path on this server (default `/`). `409 no_accounts`,
  `409 oidc_off` when single sign-on is not configured, `503
  secrets_locked` while its client secret cannot be opened, `502
  provider_error` when the discovery document cannot be read.
- `GET /api/auth/oidc/callback?state&code` (or `&error`) is where the
  provider sends the browser back. It answers `303` to `next`, with
  `platform_session` set; on failure to `next` with
  `?sign_in_error=<code>`: `oidc_denied` (the provider refused or the person
  cancelled), `oidc_expired` (unknown or expired flow, or another browser),
  `oidc_failed` (the code exchange or the ID token failed a check),
  `oidc_not_allowed` (outside `allowed_domains`/`allowed_groups`),
  `oidc_no_account` (no account to sign in to and `accounts = "link"`),
  `oidc_disabled` (the account is disabled), `oidc_linked_elsewhere` (a link
  flow for an identity another account holds), `secrets_locked`. A link
  flow's success adds `?sso_linked=1`.
- Which account: the identity (issuer and `sub`) once linked; else the
  account whose `email` equals the provider's email when the provider marks
  it verified (`email_verified`), which links it; else, with
  `accounts = "create"`, a new account with `default_role` in every project
  (`all_projects`, as an admin's new account without `projects`), no password,
  the verified email, a username from `preferred_username` or the email
  (made unique) and the `name` claim as its display name. Every sign-in
  checks `allowed_domains` (the verified email's domain, or Google's `hd`)
  and `allowed_groups` (any one of them in the `groups_claim` claim of the
  ID token) again.

**Your sign-in methods** (`/api/me/*`, every role, a signed-in account):

```ts
interface Passkey {id: string; name: string; rp_id: string; discoverable: boolean;
  backed_up: boolean; opens_key?: boolean; created_at: string; last_used_at?: string}
interface Identity {id: string; issuer: string; email: string; created_at: string; last_used_at?: string}
```

- `GET /api/me/passkeys` → `{passkeys}`. `POST /api/me/passkeys/options`
  with `{}` → `{flow, options}` (creation options: `residentKey:
  "preferred"`, `userVerification: "preferred"`, `attestation: "none"`, the
  account's passkeys for this host in `excludeCredentials`). `POST
  /api/me/passkeys` with `{flow, name, credential}` → `201 Passkey`, with
  `confirm_key: true` when an admin's passkey can open the secrets key after
  one more challenge (see [Secrets key](#secrets-key)); `opens_key` says it
  does. `PATCH
  /api/me/passkeys/{id}` with `{name}` → Passkey. `DELETE
  /api/me/passkeys/{id}` → `{deleted: true, id}`. A name is 1–80
  characters. An account holds at most 20 passkeys. Removing the only
  passkey, or last way in, that opens a key no token opens is `409
  illegal_transition`.
- `GET /api/me/identities` → `{identities}`. `POST /api/me/identities/oidc`
  with `{next?}` → `{url}`, as `POST /api/auth/oidc/start` but linking the
  provider identity to this account. `DELETE /api/me/identities/{id}` →
  `{deleted: true, id}`.
- Removing the last way an account signs in (its password, passkeys and
  identities) is `400 invalid_input`.

**Configuring it** (admin; every route is also a human gate):

```ts
interface OIDCConfig {
  issuer: string;             // "" = single sign-on off; https (http only for a loopback host)
  client_id: string;
  label: string;              // button text; "" = the issuer's host
  scopes: string[];           // openid is always asked; default ["openid","email","profile"]
  allowed_domains: string[];  // [] = any; else the verified email's domain must be one
  allowed_groups: string[];   // [] = any; else one of them must be in groups_claim
  groups_claim: string;       // default "groups"
  accounts: "link" | "create"; // create: a new account on first sign-in
  default_role: "viewer" | "operator"; // the role of an account made that way
}
interface SignInSettings {
  require: SettingValue<"any" | "strong">;   // as in GET /api/settings
  oidc: SettingValue<OIDCConfig>;
  client_secret: {set: boolean; locked: boolean; updated_at?: string}; // never the value
  redirect_uri: string;       // to register at the provider, for this request's origin
  passkeys: boolean;          // this request's address can hold passkeys
  oidc_status: {enabled: boolean; label?: string; available: boolean;
    reason?: "network_offline" | "secrets_locked" | "secret_unreadable"};
}
```

- `GET /api/admin/sign-in` → SignInSettings.
- `PATCH /api/admin/sign-in` with any of `{require, oidc}` (`oidc` whole) →
  SignInSettings. They are the live settings `auth.require` and `auth.oidc`
  over `[auth]` and `[auth.oidc]` in config.toml (also in `GET
  /api/settings`; `POST /api/settings/reset` returns them to the file).
  `require: "strong"` from an account that has no passkey and no linked
  identity is `400 invalid_input`, so the admin keeps a way in.
- `PUT /api/admin/sign-in/oidc-secret` with `{secret}` (at most 4 KiB) →
  SignInSettings; the secret is sealed with the secrets key like a
  connection value, write-only, and `503 secrets_locked` while the key is
  locked. `DELETE /api/admin/sign-in/oidc-secret` → SignInSettings. Without
  a secret Delta Agent is a public client (PKCE only).
- `POST /api/admin/sign-in/oidc-check` with `{}` → `{ok, issuer?,
  authorization_endpoint?, error?}`: reads the saved issuer's discovery
  document and keys.

Timeline: `user.signed_in` carries `method` (`password`,
`password+passkey`, `passkey`, `oidc`); `user.passkey_added`,
`user.passkey_removed`, `user.identity_linked`, `user.identity_unlinked`;
`user.created` with `via: "oidc"`; `auth.oidc_secret_set`,
`auth.oidc_secret_removed`. Passkey and identity changes publish
`users.updated`; the settings publish `settings.updated`.

#### Users

`User`: `{id, username, display_name, email?, role, timezone?, has_password,
all_projects, projects?, recovery_until?, passkeys?, identities?,
disabled_at?, last_seen_at?, created_at, updated_at}`. `timezone` is the
zone the person chose (see [A person's timezone](#a-persons-timezone)); only
they set it, through `PATCH /api/me`. `passkeys` and
`identities` are counts, in `GET /api/users` and `GET /api/me`. A username is 1–40 characters of
`a-z 0-9 . _ -`, starting with a letter or digit, stored lowercase, and
cannot change. A password is 10 to 1024 bytes and not only spaces. An email
is optional, unique, stored lowercase; single sign-on links an account by
it.

- `GET /api/users` (admin) → `{users}`.
- `GET /api/users/directory` (viewer) → `{users: [{id, username,
  display_name}]}`, for naming people in the UI.
- `POST /api/users` (admin) with `{username, display_name?, email?, role,
  password?, all_projects?, projects?}` → `201` User. Without accounts this
  is how the first one is made: it must be an `admin` with a password, the
  caller must already pass the sign-in that holds (the operator token, or
  none when sign-in is off), and the response also signs this browser in as
  the new admin. Later accounts may have no password (they sign in through
  single sign-on, or once an admin sets one). A password given here opens
  the account's recovery window. A taken username or email is
  `409 duplicate_name`; an email that is not one is `400 invalid_input`.
- `PATCH /api/users/{id}` (admin) with any of `{display_name, email, role,
  disabled, password, all_projects, projects}` → User. A `password` opens
  the recovery window; a person's own change (`POST /api/me/password`)
  closes it. `409 illegal_transition` when the change
  would take away the last password or passkey that opens a secrets key
  locked with admins' key slots alone (see [Secrets key](#secrets-key)).
- `DELETE /api/users/{id}` (admin) → `{deleted: true, id}`. What they did
  stays attributed by name. Their private Agent threads are erased as
  deleting a thread erases one (see [Private Agent threads](#private-agent-threads)).
  The same `409` as PATCH applies.

#### Project membership

An account's role applies in every project unless an admin limits it.
`all_projects` is true for every account until then, and always
for an admin. `all_projects: false` limits an operator or viewer to
`projects: [{project_id, role}]`, where `role` is `viewer` or `operator` and
never above the account's own role. In a project not listed they have no
role at all.

- `POST /api/users` and `PATCH /api/users/{id}` take `all_projects` and
  `projects`. `projects` replaces the list and needs `all_projects: false`;
  `all_projects: true` drops it. Each entry names an existing project once.
  An admin cannot be limited, and making an account an admin gives it every
  project. Lowering an account to `viewer` lowers its grants with it. All of
  these refusals are `400 invalid_input`. `delta-agent user add|role` on the
  server takes the same as `--projects PROJECT:ROLE,…` and `--all-projects`,
  with the same refusals.
- `user.created` carries `all_projects: false` and `projects` for an account
  that starts limited; `user.changed` carries `all_projects` when it
  switched and `projects` when the grants of a limited account changed.
- `GET /api/auth/status`, `GET /api/me` and `GET /api/users` carry both
  fields, so the panel can show the role a limited person holds in the open
  project.
- Deleting a project drops its grants; deleting an account drops its own.

The guard checks membership after the account's role
(`internal/api/membership.go`), so a viewer account asking to change
something is `role_forbidden` before any project is looked at. For a person
limited to some projects:

- A route about one row (a task, artifact, template, skill, schedule, …)
  reads the row's project: one they do not reach is `404 not_found`, as if
  the row did not exist. An issue is resolved in the request's project
  first, so `ABC-42` from another project is also `404`.
- A route that names its project (`/api/projects/{id}/…`, `?project_id=`,
  `X-Platform-Project`, or `project_id` in a create body) is
  `403 project_forbidden` for a project they do not reach, and also when it
  names none.
- A route whose role in the project is too low is `403 role_forbidden` with
  "… in this project".
- `GET /api/projects`, `/api/repos`, `/api/pause` and `/api/waiting` list
  only their projects.
- Routes that act across every project (`GET /api/projects/insights`,
  `GET /api/projects/{id}/importable`, `GET /api/spend-policy`, webhook
  deliveries, `POST /api/limits/reset`, `GET /api/health/diagnostics`,
  `GET /api/support/report` and `/api/support/bundle`, a
  pause, resume or stop everything without a project) are
  `403 project_forbidden`.
- A route no table classifies is refused, so a new route stays closed to
  them until it is listed (`TestProjectScopesCoverEveryRoute`).

Body references follow the same boundary. A request body that names
rows must name rows of the request's project, for every caller, not only a
limited one: `400 invalid_input` for a row of another project. This covers a
task's `template_id`, `skill_ids`, `memory_ids`, `rubric_id`,
`depends_on`, `parent_id` and `schedule_id`, and the template, skill,
rubric and check references of schedules, triggers, templates,
memories, rubrics, issues, artifacts and bake-offs. An unfiled row (`project_id`
null or empty) is legacy data of no project, never shared: only an unfiled
request may name it. A person limited to some projects and a run token may
also name as `repo_path` only the project's folder, a folder below it, or one
of its worktrees (recorded on its tasks); another folder is `400
invalid_input`. A task with a `parent_id` may also use exactly its parent's
`repo_path`, on the parent's machine, so follow-ups and subtasks still start
after the project's folder changed. An unrestricted caller may still name any existing folder.

Notifications follow the same line: an event of a project a person does not
reach is not sent to them, and Waiting on me lists only their projects. The
SSE stream still carries every event: its frames hold ids only, and each
refetch goes through the guard. An agent's run token passes the same check
with its own task's project as the only one, see [Run tokens](#run-tokens).

As with roles, limiting an operator separates duties, not machines: an
agent that operator starts runs as the server's OS user (or the agent user)
and can read what that user can read, other projects' checkouts included,
unless containers or the agent user keep it out. For a viewer it is a hard
boundary.

#### Your own account

These need a signed-in account (a session or a personal token); with the
operator token or sign-in off they are `400 no_account`.

- `GET /api/me` → User. `PATCH /api/me` with `{display_name?, timezone?}` →
  User; `timezone` is an IANA zone or `""` (400 `invalid_input` for a zone
  this host does not know, or `Local`). A changed zone is on `user.changed`.
- `POST /api/me/password` with `{current_password, new_password}` →
  `{ok:true}`. It ends every session of the account; a request from a session
  gets a fresh `platform_session` cookie. A wrong current password is
  `400 invalid_input`.
- `GET /api/me/sessions` → `{sessions: [{id, user_agent, method, created_at,
  last_seen_at, expires_at, current}]}` (`method`: how it signed in, as on
  `user.signed_in`; `password` for older sessions); `DELETE /api/me/sessions/{id}` →
  `{deleted: true, id}`; `POST /api/me/sessions/sign-out-others` →
  `{ended}`.
- `GET /api/me/tokens` → `{tokens: [{id, name, prefix, created_at,
  last_used_at?, expires_at?}]}`. `POST /api/me/tokens` with `{name,
  expires_in_days?}` (0 or absent: no expiry; at most 3650) → `201 {…token
  fields, token}`; the plain `plu_…` value is in this response only, with
  `Cache-Control: no-store`. `DELETE /api/me/tokens/{id}` → `{deleted: true,
  id}`.
- `GET|POST /api/me/secrets`, `PATCH|DELETE /api/me/secrets/{id}`: the
  caller's personal secrets (below). `POST /api/me/secrets-key/unlock` with
  `{password}`, `POST /api/me/secrets-key/passkey/options` and `POST
  /api/me/secrets-key/passkey`: see [Secrets key](#secrets-key).

#### A person's timezone

Agent [Work sources](#work-sources) ranges and [Insights](#insights) weeks
are cut in one zone per person: the account's `timezone` when it is set,
else the IANA zone the request's `X-Platform-Timezone` header names (the SPA
sends its browser's zone with every request), else each feature's own
default: the zone a Work sources selection was saved in, the server's zone
for Insights. A header naming no zone this host knows counts as absent. The
operator token and an installation with sign-in off have no account, so the
browser's zone decides for them.

#### Personal notifications and waiting on me

Once accounts exist, each person has their own notifications.
`PersonRef` is `{id, name, disabled?}`: an account by its display name (or
username).

```ts
// GET/PATCH /api/me/notifications: the signed-in person's preferences.
interface NotifyPrefs {
  tasks: "mine" | "unowned" | "all"; // which tasks' needs_input, review, done and failed reach them:
                                // mine = they briefed (for a subtask: the task above it) or watch;
                                // unowned (default) = also tasks nobody briefed; all = every task
  events: ("needs_input" | "review" | "failed" | "bake_off_ready" | "agent_schedule" | "agent_waiting")[]; // what their open tabs alert about
  push: boolean;                // false = none of their devices gets anything
  desktop: boolean;             // false = their open tabs raise no alert
  quiet_hours: QuietHours | null; // their own; null follows the server's
  server_quiet_hours: QuietHours;
  quiet: {active: boolean; until?: string}; // the quiet hours they follow, now
  saved: boolean;               // false while they have the defaults
  updated_at?: string;
}
// PATCH: any of {tasks, events, push, desktop, quiet_hours,
// use_server_quiet_hours: true}; quiet_hours and use_server_quiet_hours
// together are 400. Publishes settings.updated.

// GET /api/waiting?project_id=: what waits on the person asking.
interface WaitingOnMe {
  personal: boolean;            // false without a signed-in account: every question and review,
                                // and the issues assigned to "me"
  tasks?: "mine" | "unowned" | "all"; // their tasks preference, when personal
  questions: WaitingTask[];     // needs_input, oldest activity first (at most 500 tasks read)
  review: WaitingTask[];        // review, oldest activity first
  bake_offs: WaitingBakeOff[];  // ready to compare, oldest activity first; their contenders in review are in review too
  issues: WaitingIssue[];       // open (backlog, todo, in progress, in review) issues assigned to them,
                                // urgent first, then most recently updated (at most 200)
  counts: {questions: number; review: number; bake_offs: number; issues: number; total: number};
  generated_at: string;
}
interface WaitingTask extends DashboardRun {
  project_id?: string;
  why: "briefed" | "watching" | "unowned" | "all" | "operator"; // operator: no account
}
interface WaitingBakeOff extends OpenBakeOff {
  why: WaitingTask["why"];      // briefed: they started it; watching: they watch a contender
}
interface WaitingIssue {id: string; project_id: string; identifier: string; title: string;
  status: IssueStatus; priority: number; updated_at: string}

// GET /api/notifications: the notification tray, what waits for the person in
// every project now. POST /api/notifications/read marks entries read: `at` is
// the entry's own `at`, so news that came after it stays unread; an entry no
// longer in the tray is passed over.
interface Notifications {
  items: Notification[];        // needs_input, failed, bake_off_ready, review; newest first in each
  unread: number;
  needs_input: number;          // tasks that ask something, read or not
  generated_at: string;
}
interface Notification {
  id: string;                   // task:<id> or bake_off:<id>
  kind: "needs_input" | "failed" | "review" | "bake_off_ready";
  task_id?: string;
  bake_off_id?: string;         // one entry for all its contenders
  project_id?: string;
  project_name?: string;
  title: string;
  text?: string;                // the question asked, or why it failed
  at: string;                   // its latest news: for a review, the agent's last message
  read: boolean;
}

// GET /api/tasks/{id}/watchers, PUT/DELETE /api/tasks/{id}/watch
interface TaskWatchers {
  task_id: string;
  owner: PersonRef | null;      // the account the task acts for; null when nobody briefed it
  watchers: PersonRef[];
  watching: boolean;            // the asking person watches it
  why?: "briefed" | "watching" | "unowned" | "all"; // why its alerts reach the asking person
}
```

Routing: a task's `needs_input`, `review`, `done` and `failed` reach a
personal push device only when its owner is the task's owner, watches it, or
widens `tasks` to cover it; the device's own events, projects, digest and
quiet-hours choice then apply as before, under the owner's quiet hours. A
device whose owner is disabled, unknown or has `push: false` gets nothing.
`bake_off_ready` is routed the same way by the bake-off's contenders: their
owner, and everyone who watches one of them. `GET /api/notifications/desktop`
takes any contender's `task_id` for it.
`agent_schedule` reaches the schedule's owner alone: their own devices and
open tabs, whatever `tasks` says. Its desktop question takes no `task_id`.
`agent_waiting` reaches the thread's owner in the same way.
`schedule_blocked`, `pause` and `spend_alert` reach every person's devices.
Shared devices and webhook destinations receive everything they did before.
Deleting a task drops its watches; deleting a user drops their devices (with
what they held), preferences and watches. Neither preferences nor watches
are exported.

#### Personal secrets

A personal secret (`personal: true`, `owner_user_id`) is one account's own,
with `project_id: ""` and a `scope`/`projects` like a shared secret's.

- Only its owner lists, changes or deletes it, under `/api/me/secrets`.
  It is in no `GET /api/secrets` list, and `/api/secrets/{id}` answers 404
  for it whoever asks. A viewer creates or changes none (`403
  role_forbidden`); `always_ask` and `shared` are `400 invalid_input`.
- A task belongs to `created_by_user_id`, or for a task an agent created,
  to the owner of that agent's task, up the chain; a task a schedule or a
  trigger starts on its own, or one created with the operator token,
  belongs to nobody. Inside its owner's tasks, in the
  projects it reaches, a personal secret wins over a project or shared
  secret of the same name, in the context, `GET /api/tasks/{id}/secrets`
  (`personal: true`) and the read route.
- The read route gives its value to the task's own run token, and to its
  owner's own request; another person, the operator token and a request
  with no account get `403 personal_secret`.
- Its value is masked in every project it reaches. Deleting the account
  deletes its personal secrets (`secret.changed`, action `deleted`, with
  `personal: true`); every change of one writes `secret.changed` with
  `personal: true` and `owner`.

#### Attribution

Every timeline event a person's request writes carries `actor_id` and
`actor_name` (the display name at the time); so do the user and system
messages it adds to a task's conversation. A task records
`created_by_user_id`. The operator token beside accounts is
`actor_id: "operator"`, `actor_name: "Operator token"`. Agents, schedules and
triggers write no actor. Account changes are on the timeline as
`user.created`, `user.changed`, `user.deleted`, `user.signed_in`,
`user.token_created` and `user.token_revoked`; `delta-agent user` on the server
writes them with `"via": "cli"`.

### Which paths need a credential

- All `/api/*` paths require a valid credential except `/api/health`,
  `/api/metrics`, `/api/auth/*` and `POST /api/triggers/{id}/fire`, which is
  authenticated by the trigger's own secret instead (see
  [Triggers](#triggers)).
- The SPA (everything outside `/api/`) is always served so the sign-in screen
  can load. It is also served when the request `Host` is not allowed, so a
  remote user still sees the UI; its API calls fail with `403 host_forbidden`.
- `GET /api/health` and `GET /api/metrics` remain public and contain no
  secrets, but still require an allowed host.

### Host and DNS rebinding

Every `/api/*` request must name a trusted host. The host is taken from the
`Host` header with the port ignored and compared case-insensitively. The
following are always accepted:

- loopback names: `127.0.0.1`, `localhost`, `::1`;
- the concrete host part of `[server] addr` (for example `machine.tailnet` in
  `addr = "machine.tailnet:8789"`). A wildcard bind (`0.0.0.0`, `::`) adds no
  name;
- the host of `[server] public_url`.

Remote names must be listed in `[server] allowed_hosts`; entries may be
`host` or `host:port` (the port is ignored). Anything else gets
`403 {"error":{"code":"host_forbidden"}}`. This complements the origin check
against DNS rebinding and is independent of whether a token is configured.
Bearer-token scripts must also send an allowed `Host` (the default HTTP client
does so automatically).

### Path canonicalization

Before any routing decision, the guard rejects a request whose decoded path is
not already canonical (`path.Clean(path) == path`, with `/` allowed) or whose
escaped form contains `%2f`/`%5c`. The response is
`400 {"error":{"code":"invalid_path"}}`. Trailing slashes on non-root API paths
are rejected rather than rewritten. This closes the mismatch where middleware
cleans `..` segments but `http.ServeMux` matches the escaped path.

### Origin / CSRF

Every response carries `Vary: Origin`. For `POST`, `PATCH`, `DELETE` and `PUT`
requests to `/api/*` that include an `Origin` header, the origin's host must
equal the request host (default ports normalized), equal `[server]
public_url`, or match an entry in `[server] allowed_origins`; otherwise the
response is
`403 {"error":{"code":"origin_forbidden"}}`. Entries may be full origins
(`https://ui.example`) or bare hosts (`localhost`, any port). `Origin: null` is
rejected. Requests without an `Origin` header (curl, same-origin fetches that
omit it) are allowed. `X-Forwarded-Proto: https` is honored for default-port
comparison and for the `Secure` cookie flag behind a TLS-terminating proxy. The
origin check runs after host validation, so a rebinding request with a matching
`Origin` still fails with `403 host_forbidden` when the `Host` is unknown.


### Run tokens

Every run receives its own credential as `DELTA_AGENT_TOKEN`: `plt_run_` followed
by 32 random bytes (base64url). Only its SHA-256 is stored, on the run row
(`run.api_token_hash`). It is valid while the run has not ended; stop, done,
failure or a fresh-run fallback retires it. It is issued whether or not
sign-in is on.

- With auth on, a live run token satisfies the token gate; an unknown or ended
  one is `401 unauthorized`, and so is a request that leaves its token out.
  With auth off any request is accepted, but a
  presented run token still marks it as an agent's.
- A request that presents any `plt_run_` credential is an agent's, even when the
  operator's token is presented beside it. `POST /api/auth/session` never
  accepts a run token.
- An agent's request to a human gate is `403 human_gate`: `POST
  /api/tasks/{id}/done|rubric|answer|keys|merge|cleanup|pr|handback`, `POST
  /api/branches/merge|pr|cleanup|cleanup-merged`, `POST /api/bake-offs/{id}/keep`, `POST
  /api/learnings/{id}/accept|dismiss`, `POST /api/agent-setups/{id}/apply`,
  `POST /api/issues/{id}/accept|dismiss`, `DELETE /api/issues/{id}`, `PATCH
  /api/issues/settings`, `PUT/DELETE /api/issues/tracker`, `POST
  /api/issues/tracker/test|sync`, `POST /api/issues/{id}/external|comments`,
  `DELETE /api/issue-views/{id}`, `POST/PATCH/DELETE`
  checks and dialog rules, `POST /api/secret-requests/{id}/approve|deny|revoke`,
  `POST /api/sandbox-questions/{id}/answer`, `POST
  /api/tasks/{id}/kept-commits/{commit}`,
  `POST/PATCH/DELETE` secrets and connections, `POST
  /api/connections/catalog/{template}`, `PATCH
  /api/projects/{id}/connections/{connection_id}`, its `PUT …/tools` and `POST …/tools/refresh`, every `/api/admin/*` route,
  `POST/DELETE /api/claude/accounts`, `PUT /api/claude/accounts/{id}/folder`, `PATCH /api/settings`, `POST
  /api/settings/reset`, `POST /api/webhooks/test`, every `/api/push/devices`
  route, `GET/PUT /api/me/model-preferences`, `GET
  /api/me/model-preferences/effective`, `PUT/DELETE /api/tasks/{id}/watch`, `PUT /api/tasks/{id}/keep-open`, `GET /api/notifications`, `POST /api/notifications/read`, `POST /api/notifications/held/release`, `POST/PATCH/DELETE` projects,
  `PUT /api/projects/{id}/cost-policy`, `PUT /api/projects/{id}/sandbox`,
  `PUT /api/projects/{id}/sandbox/personal`, `PUT /api/agent-notices/{id}`,
  `PUT /api/spend-policy`, `PUT /api/agent-accounts`,
  `PUT /api/agent-billing`, `PUT/DELETE /api/agent-logins`,
  `POST /api/projects/{id}/import`, `POST /api/projects/clone`,
  `POST /api/projects/sample`, `DELETE /api/projects/{id}/sample`,
  `POST /api/pause`, `POST /api/resume`, `POST /api/stop-all`,
  `POST /api/projects/{id}/checkout`,
  `POST /api/projects/{id}/pull`, `POST /api/skill-sources` and `POST
  /api/skill-sources/{id}/pull`, and every `/api/users`, `/api/me` and `/api/threads` route.
  Every route that needs the admin role is also a human gate, so an operator
  cannot reach it through an agent's token.
- The task-scoped secret routes (`GET /api/tasks/{id}/secrets`, `GET
  …/secrets/{name}`, `POST …/secrets/{name}/request`) and `POST
  /api/tasks/{id}/push-request` accept a run token only for its own task;
  another task's id is `403 task_scope`.
- The run token of a task that only answers a question about the code
  (`task.question`) reads: any method but `GET` and `HEAD`, and every
  task-scoped secret route, is `403 question_reads_only`. The run token of a
  run whose sandbox recipe has `api.now` `read` is held the same way, with
  `403 sandbox_reads_only`.
- A run token reaches its own task's project only, by the check a
  person limited to some projects gets (see
  [Project membership](#project-membership)), whoever started the task. Rows
  and folders named inside a body are checked the same way: another
  project's row, or an unfiled row, is `400 invalid_input`, and `repo_path`
  must stay in the project's folder or its worktrees, or be the parent task's:
  - Another project's row is `404 not_found`. A request that names another
    project (`?project_id=`, `X-Platform-Project`, `/api/projects/{id}/…`, a
    body's `project_id`) is `403 project_forbidden`.
  - A request that names no project is about the task's own: a list returns
    that project's rows and a create lands there.
  - `GET /api/projects`, `/api/repos` and `/api/pause` list that project only
    (and the pause of the whole instance), and `GET /api/waiting` answers for
    it.
  - What reads or acts across every project is `403 project_forbidden`: `GET
    /api/projects/insights`, `GET /api/projects/{id}/importable`, `GET
    /api/spend-policy`, webhook deliveries, `POST /api/limits/reset`, `GET
    /api/health/diagnostics`, `GET /api/support/report` and
    `/api/support/bundle` (a task's timeline included), `GET /api/stop-all`
    without a project and `GET /api/fs`.
  - Open to every agent, because no project's work is in them: agents and
    their models, permission modes, Claude accounts, agent billing and
    sign-in states, settings, setup, plan limits, health checks, connections,
    runners, registry logins, the secrets key's state, webhook destinations,
    push and held-notification states, the schedule preview and the SSE
    stream, whose frames hold ids only. They are the `scopeNone` entries of
    `projectScopes`.
  - The agent of an unfiled task reaches its own task and no project. With
    sign-in off, where a token whose run has ended is not `401`, such a token
    reaches no task and no project.
- A human gate is checked first, so it is `403 human_gate` on any project's
  row.
- Gates that depend on the body or on who created a row are refused by the
  orchestrator, also with `403 human_gate`:
  - `PATCH /api/issues/{id}` or `POST /api/issues/{id}/move` setting status
    `done` or `cancelled`, reopening a closed issue, or moving one out of
    `triage` or `deferred`; `POST /api/issues` with a closed status. Other fields stay open.
  - `POST /api/issues/{id}/start` on a closed, `triage` or `deferred` issue. Whether the
    human asked for a start the server cannot see; the skill covers that.
  - `POST /api/issues/{id}/tasks`, and `POST /api/tasks` or `POST
    /api/bake-offs` with `issue_id`, naming a `triage` or `deferred` issue: work cannot be
    filed under an issue the human has not accepted.
  - `POST /api/tasks/{id}/stop|retry|messages` and `DELETE /api/tasks/{id}` on
    the token's own task.
  - A `permission_mode` above the token's own task's, changes to a
    queued task (other than its title), template, schedule or
    trigger (or rotating a trigger's secret) that runs above it, and
    `POST /api/tasks/{id}/messages` to a live task whose run runs above it;
    see [Permission modes](#permission-modes).
  - `POST`, `PATCH` or `DELETE` on a skill or memory whose text later tasks
    read without naming it, while
    anything the project configures runs above the token's own task's mode;
    see [Permission modes](#permission-modes).
  - `POST /api/tasks/{id}/stop|retry` and `DELETE /api/tasks/{id}` on a task
    whose `created_by_task_id` is not the token's task. A task created with a
    run token (`POST /api/tasks`, a follow-up, an issue start, a bake-off's
    contenders) or a `delta-agent:subtask` block records the creating task
    there; tasks the human,
    a schedule or a trigger created carry none. Messaging another task
    needs no such link, only a mode at most the token's own (above).
- An issue status change made with a run token is recorded with `"by":
  "agent"` on the issue timeline.

`[server] token_sha256` (hex SHA-256 of the token) can replace `[server]
token`, so config.toml holds nothing a run could present as the operator's
credential. The server only compares hashes; the cookie of a browser that
signed in with the token opens a session that carries it. It also keeps the secrets key locked with the token
(see [Secrets key](#secrets-key)), so a run that reads the state directory
cannot open a sealed value. A run can still open `delta-agent.db` directly: the
gates above bind an agent that uses the API, not one that bypasses it.

## Metrics

`GET /api/metrics` is public and returns Prometheus text
(`Content-Type: text/plain; version=0.0.4`). It never requires auth and never
includes prompts, paths or secrets:

```
platform_up 1
platform_uptime_seconds 123.456
platform_tasks{status="queued"} 0
platform_tasks{status="starting"} 0
platform_tasks{status="running"} 1
platform_tasks{status="needs_input"} 0
platform_tasks{status="review"} 2
platform_tasks{status="waiting"} 0
platform_tasks{status="done"} 10
platform_tasks{status="failed"} 0
platform_tasks{status="stopped"} 1
platform_active_runs 1
platform_sse_subscribers 2
platform_dropped_events_total 0
platform_herdr_up 1
platform_paused 0
platform_paused_projects 0
platform_http_requests_total{method="GET",status="200"} 42
```

`platform_paused` is 1 while the whole instance is paused and
`platform_paused_projects` counts the projects paused on their own (see
[Pause and stop everything](#pause-and-stop-everything)).

`platform_herdr_up` is a health ping with a 2 s budget. HTTP labels are capped
to `GET|POST|PATCH|DELETE|OTHER` and the numeric status code. A request whose
client disconnected before a 5xx was written counts, and is logged, as
`status="499"` (client closed request): the 5xx went to nobody, typically a
fetch the UI aborted because a newer one superseded it.

## System health

Settings › Health and the rail footer show the checks `delta-agent doctor`
prints, from the same code (`cmd/delta-agent/doctor_checks.go`): the runtime,
each enabled agent CLI (installed, version, signed in), git and its commit
identity, the programs of Claude's sandbox, the optional forge CLIs, the data
directory, disk space, the schema, access token, secrets key, task scopes, the
agent user, containers, the listen addresses, the embedded UI and the logs.
The server's run adds the outbound features from what they stored: each
webhook destination's last delivery, push devices whose last push failed, and
each enabled issue tracker's last sync (`doctor` leaves these out).

- The server runs them about 15 s after it starts and every 30 minutes, and
  once another terminal host answers than the last report describes (looked
  at every 15 s), so a replaced host's warning does not stay. It sends
  `health.updated` after every run, one a caller asked for included.
  `GET /api/health/checks` answers with that report at once. `fresh=1` runs them again (a few seconds; concurrent callers share
  one run). `deep=1` also runs the probes that start containers (up to about
  a minute); a run token's `deep` is ignored, and its report never runs them.
  A server started without the checks answers `available: false` and no
  checks.

  ```ts
  type HealthStatus = "ok" | "info" | "warn" | "fail";

  interface HealthReport {
    available: boolean;
    generated_at: string;
    duration_ms: number;
    full: boolean;          // the forge CLIs' sign-in and the shell probe ran
    deep: boolean;          // the probes that start containers ran
    summary: {
      ok: number; info: number; warn: number; fail: number;
      status: HealthStatus; // the worst one
      ready: boolean;       // a first task can run: the checks ran and none failed
    };
    facts: {                // version, config, data dir, backend, …
      label: string;        // the panel words the labels itself
      value: string;
      value_msg?: ServerMessage; // a value made of words ("disabled"); a path or version has none
      path?: boolean;
    }[];
    checks: HealthCheck[];
    logs: {
      label: string; label_msg?: ServerMessage;
      path: string; exists: boolean; size?: number;
      note?: string; note_msg?: ServerMessage;
    }[];
  }

  interface HealthCheck {
    id: string;             // stable, e.g. "agent.codex.signed_in"
    group: "runtime" | "agents" | "tools" | "storage" | "security" | "container" | "outbound" | "server";
    status: HealthStatus;
    title: string;
    title_msg?: ServerMessage;   // absent when the title is a name (git, Codex, gh (GitHub))
    summary: string;        // doctor's line
    summary_msg?: ServerMessage;
    explain?: string;       // what it means, in plain words
    explain_msg?: ServerMessage;
    detail?: string;        // the raw error or output behind it; never worded
    fix?: {
      text: string;
      text_msg?: ServerMessage;
      command?: string;     // the exact shell command
      action?: string;      // POST /api/health/fix {action}; "deep" is the page's own: GET ?deep=1
      action_label?: string;
      action_label_msg?: ServerMessage;
      link?: string;        // a place in the UI, e.g. /settings#herdr
      link_label?: string;
      link_label_msg?: ServerMessage;
      url?: string;         // a page outside Delta Agent, e.g. herdr's install page
      url_label?: string;
      url_label_msg?: ServerMessage;
    };
  }
  ```

  The `_msg` fields word their text for the panel ([Server text](#server-text);
  codes `server.health.*`). The English stays what `delta-agent doctor` prints,
  except that doctor pads an agent's kind into a column (`agent codex     …`)
  and the message takes the kind as it is. A value inside a worded text
  may be a message of its own (a sign-in method, an isolation risk, how a
  container reaches the listener, a project's devcontainer note) or a list of
  them; a raw error, a name or a path stays English. A title that is a name
  (git, an agent platform, a forge CLI) has no `title_msg`.

- Container checks report each enabled agent's sign-in inside the container
  when Delta Agent can read its credential file (Claude, Codex, OpenCode);
  Antigravity CLI's is not read, so that check is omitted for it. Host and
  agent-user sign-in checks read the CLI's own status or file; Antigravity
  CLI's host check runs `agy login --status`, while its agent-user and
  container homes report `unknown` (no sign-in check).
- `POST /api/health/fix` performs the fixes the server can make itself:
  `state.secure` makes the data directory and its top-level entries
  owner-only (as `serve` does at start), `container.home.secure` makes the
  container home `0700`, and `runtime.use_host` moves agents from herdr to the
  built-in terminal host: the live switch `PATCH /api/settings` makes, with the
  same `409` while a task is active or starting. It is a human gate. Every other fix is a command or a
  link. Its answer's `message` says what it did, and `message_msg` words it.
- `GET /api/health/diagnostics` is a text file
  (`delta-agent-diagnostics-<time>.txt`) with the version, paths and every check
  as `delta-agent doctor` prints them, and the log paths. It has no token,
  prompt, secret or log line. For a bug report with logs, use
  [Report a problem](#report-a-problem).
- A check is `fail` only when it keeps a first task from running, so
  `summary.ready` is doctor's verdict. Three checks exist only when they fail
  and speak for all agents together: `agents.none` (none enabled),
  `agents.usable` (none installed) and `agents.signed_in` (every one is
  signed out; an agent whose sign-in cannot be told, a custom agent, OpenCode,
  Claude with extra accounts and a Codex, Claude or Antigravity CLI whose own
  settings name another provider or key do not count as signed out;
  Antigravity CLI's container sign-in is not checked, so it never counts as
  signed out there). With no agent
  enabled, the CLIs found on `PATH` still have their checks, at most `info`.
- `server.port`, `server.port.https` and `server.port.http` are the listen
  addresses. The server's own run reports them as its own; `doctor` binds each
  for a moment, and asks one that is taken `GET /api/health` to tell this
  server already running (`db.path` is its database) from another program.
- On macOS, `security.linux_only` explains missing native memory limits and
  agent isolation when containers are off. `security.host_features` explains
  unavailable host memory protection, scratchpad cleanup and OpenCode child
  process inspection even with containers. Both are informational.
- `delta-agent doctor` prints the same checks, with what each failure means and
  its fix, then `Ready` or `Not ready` with every failing check and its fix,
  and exits 1 when any check fails.

## Report a problem

The bug report bundle `delta-agent bug-report [--task ID] [--messages]`
writes from a terminal (even while the server is down), served by the
server for Report a problem in the panel. Nothing is uploaded: the person
downloads the zip, reads it and attaches it to an issue.

`GET /api/support/report` answers what the panel fills an issue's form
with:

```json
{
  "issue_url": "https://github.com/deltaagent-app/delta-agent/issues",
  "issue_public": true,
  "version": "0.4.0",
  "summary": "**Environment**\n\n- Delta Agent: 0.4.0 (build 3f9c2a7d10b4e6c8)\n- System: linux/amd64, …\n- Runtime: herdr 0.9.1 (protocol 22)\n- Isolation: task scopes …\n- Agents: claude 2.1.3, codex (not installed)\n- System checks: 1 warned, nothing failed\n"
}
```

`issue_url` is `[support] issue_url`. When the key is left out it is the
address an official release was built with; a build from source has none. It is
empty without a tracker or when the key is `""`, and the panel then offers the
text to copy. `issue_public` is true when the address is Delta Agent's public
tracker (or the build's own): the panel then says that anyone can read the
issue. The panel opens `<issue_url>/new` with the title
and body as query parameters: `issue[title]` and `issue[description]` for a
GitLab `/-/issues` address, `title` and `body` otherwise. A description too
long for the link is left out of it and offered to copy.

`GET /api/support/bundle` builds the zip
(`delta-agent-bug-report-<time>.zip`, `Cache-Control: no-store`). `task`
adds that task; `messages=1` (with `task` only) adds its title, brief and
conversation; `lines` is how many lines of each log go in (default 1000,
at most 20000). The system checks are run again first unless the last full
run is under 5 minutes old. The zip holds one folder of:

| File | What |
| --- | --- |
| `README.txt` | what is in the bundle, what was taken out, what is missing |
| `report.md` | the environment as an issue's text (the summary above) |
| `environment.json` | Delta Agent's build, Go, OS and architecture, distribution, kernel, WSL or a container, the runtime and its version, isolation, each agent CLI's version and how it compares with the tested range |
| `doctor.txt`, `doctor.json` | every system check, as `delta-agent doctor` prints it and as `HealthReport` |
| `config.toml` | the effective configuration (config.toml with Settings' overrides) |
| `settings.txt` | the names of the keys Settings stored over config.toml |
| `logs/<name>.log` | the end of the server, host and herdr logs (`lines`, at most 4 MiB read) |
| `logs/<name>.task.log` | with `task`: the lines of the last 32 MiB that name the task or its runs |
| `task/task.json` | with `task`: its state, settings, runs and usage; the brief only as a length |
| `task/events.jsonl` | with `task`: its timeline, at most 5000 events |
| `task/messages.jsonl` | with `messages=1`: the conversation, at most 5000 messages |

What is taken out, everywhere: values of keys that name a token, secret,
password, credential, API key or cookie; the secrets stored for the task and
credential-shaped strings (private keys, `ghp_…`, `glpat-…`, `sk-…`,
`AKIA…`, an `Authorization:` header's value, `token=…`); a URL's host,
path and query (`https://[redacted]`), except a loopback address's host and
path; email addresses; the home folder (`~`), each project's folder
(`[project N]`) and the account's user name (`[user]`). In `config.toml`,
addresses, hosts, allowlists, sign-in client ids and email addresses are
`[redacted]`. In a log line, the values of `agent`, `branch`, `title`,
`name`, `prompt`, `text` and `query` are `[withheld]`. In an event's payload,
free text (titles, prompts, answers, commands, branch names, names and any
value with a space or over 160 characters) is `[withheld: N characters]`,
while an error, reason or status is kept, redacted as above. With
`messages=1` those payloads, the brief and the messages are kept, redacted
the same way.

## Admin: backup, export, retention

- `POST /api/admin/backup` writes a consistent copy with `VACUUM INTO` on a
  read-only connection of its own so the server keeps working meanwhile, then
  leaves out the search index (`message_fts`, `task_fts`, `library_fts`),
  VACUUMs the copy, and stores it zstd-compressed into `[storage] backup_dir`
  (default `<data dir>/backups`) as `delta-agent-<yyyymmdd-hhmmss>.db.zst` (UTC),
  readable by its owner only. It returns it as a `Backup` (below); `path` and
  `bytes` keep their earlier meaning (the size of the compressed file). Older
  `.db.gz` (gzip) and raw `.db` copies remain valid. After the new manual copy
  is written, older manual copies beyond `[storage] manual_backups` (default
  5; 0 keeps all) are removed; other kinds are not pruned by this setting. A
  scheduled backup loop writes the same `.db.zst` format daily at `[storage]`
  `backup_time` local, with a weekly copy on the first run of each ISO week,
  keeping `daily_backups` daily and `weekly_backups` weekly copies; a server
  started after the time catches today's run up once. Admin endpoints require
  auth when a token is configured, and a run token is refused with
  `403 human_gate`.
- `GET /api/admin/backups` lists the `.db`, `.db.gz` and `.db.zst` files in
  the backup directory, newest first (by the time in a name Delta Agent wrote,
  else by modification time). A compressed archive's header gives its schema
  version without decompressing the database (the JSON header for `.db.zst`,
  the gzip comment `platform-schema=<n>` for `.db.gz`); a raw `.db` copy is
  opened read-only for its schema version. A file that is not a Delta Agent
  database is listed with `error` and `restorable: false`.

  ```ts
  type BackupKind =
    | "manual"     // delta-agent-<time>.db.zst: delta-agent backup, Back up now
    | "migration"  // delta-agent-<time>-migrate-v<from>-to-v<to>.db.zst, before an upgrade
    | "restore"    // delta-agent-<time>-before-restore.db.zst, the database a restore replaced
    | "daily"      // delta-agent-<time>-daily.db.zst, scheduled daily copy
    | "weekly"     // delta-agent-<time>-weekly.db.zst, scheduled weekly copy
    | "other";     // any other backup (e.g. legacy .db.gz or .db, -before-fix-usage)

  interface Backup {
    name: string;
    path: string;
    bytes: number;            // file size on disk (compressed for .db.zst/.db.gz)
    modified_at: string;
    kind: BackupKind;
    compressed: boolean;      // .db.zst or older .db.gz; false for raw .db copies
    schema_version: number;   // newest migration the copy records; 0 if unreadable
    migrated_to?: number;     // kind "migration": the schema the upgrade went on to
    restorable: boolean;      // a Delta Agent database no newer than this build
    error?: string;
  }

  interface BackupList {
    dir: string;                     // [storage] backup_dir
    db: string;                      // the live database file
    db_bytes: number;                // the live database file's size on disk
    db_free_bytes: number;           // free pages in the live database (freelist_count × page_size)
    schema_version: number;          // newest migration this build embeds
    keep_migration_backups: number;  // [storage] migration_backups; 0 = none taken
    keep_manual_backups: number;     // [storage] manual_backups; 0 = all manual kept
    backup_time: string;             // [storage] backup_time; "" = scheduled backups off
    keep_daily_backups: number;      // [storage] daily_backups; 0 = none taken
    keep_weekly_backups: number;     // [storage] weekly_backups; 0 = none taken
    next_backup_at?: string;         // next scheduled run; absent when off
    secrets_key: string;             // the key sealed values open with
    backups: Backup[];
  }
  ```

- `GET /api/admin/backups/{name}` streams one copy from the backup directory
  with `Content-Disposition: attachment`: a compressed `.db.zst` copy as
  `application/zstd`, an older `.db.gz` copy as `application/gzip`, and a raw
  `.db` copy as `application/vnd.sqlite3`. `name` is a bare file name ending
  in `.db`, `.db.gz` or `.db.zst`; anything else, a hidden name, a link that
  leaves the directory or the live database is `400 invalid_input`, and a
  missing one is `404 not_found`. `delta-agent restore` and `--check` accept all
  three formats, and restoring or opening the restored database rebuilds the
  omitted search index.
- `DELETE /api/admin/backups/{name}` removes one copy from the backup
  directory (any of the three formats) and answers `{deleted: true, name}`.
  It accepts the same names as the download route, refuses the live database
  with `400 invalid_input`, and answers `404 not_found` when the file is
  missing. There is no restore endpoint: the server holds the database open,
  so `delta-agent restore` runs with the server stopped.
- `GET /api/admin/export` returns the full secret-free JSON document as an
  attachment named `delta-agent-export-<timestamp>.json`:

  ```ts
  interface Export {
    version: number;          // currently 2
    exported_at: string;
    projects: Project[];      // includes archived projects and cleanup opt-outs
    tasks: Task[];
    runs: Run[];
    messages: Message[];
    templates: Template[];
    events: {id, task_id?, run_id?, issue_id?, type, payload, created_at}[];
    profiles: AgentProfile[]; // archived named agents, with skill_ids/memory_ids links
    skills: Skill[];
    memories: Memory[];
    schedules: Schedule[];
    triggers: Trigger[];      // without the secret hash; idempotency keys are not exported
    issues: Issue[];          // stored fields only (blocked_by kept; no task aggregates)
    issue_projects: {project_id, prefix, last_number}[]; // identifier numbering
    issue_views: IssueView[];
    artifacts: (Artifact & {image_data?: string})[];        // image bytes as base64
    artifact_revisions: (ArtifactRevision & {image_data?: string})[]; // kept history
    bake_offs: BakeOff[];     // contender ids and the human's decision
    dialog_rules: DialogRule[]; // auto-answer rules, with their use counts
  }
  ```

  Template and profile entries use the same `agent_account` tri-state as their
  API responses: an unset pin is omitted, `"default"` is an explicit Default
  pin, and a named id is a named account pin. Export therefore preserves the
  difference between deferring and forcing Default.

  The SQLite backup carries `artifact_revision` too. Its search tables are
  left empty in the archive and filled again from the base rows on restore or
  at the next start.

- CLI equivalents: `delta-agent backup [--out PATH]` and
  `delta-agent export [--out PATH]`. `--out -` writes the export to stdout. The
  default paths live in the backup directory and are timestamped; a default
  or `.zst` backup output is compressed without the search index, while an
  explicit non-`.zst` `--out` writes a raw SQLite copy. `delta-agent restore FILE`
  accepts either format and `--check` verifies a compressed copy by
  decompressing it to a temporary file.
- Settings overrides (`setting_override`) are not exported: they hold
  destination URLs, which are secrets. Their history is, as `settings.changed`
  events.
- Retention is disabled by default (`retention_days = 0`). When `> 0` (from
  config.toml or a live override), a job runs once at boot, immediately after
  a live change to a positive value, and every 24 h. It deletes tasks in `done`,
  `failed` or `stopped` whose `finished_at` is older than the cutoff, in bounded
  batches, using the same row cleanup and post-delete audit, SSE, issue and
  bake-off follow-up as [`DELETE /api/tasks/{id}`](#editing-and-deleting-tasks).
  Runs, messages, task timeline rows, search rows, rubric checks, learnings,
  check runs, project-setup sessions, webhook deliveries and attached images go
  with the task; artifacts, issues and their activity survive. Queued/active
  tasks are never deleted. A terminal task is kept while a non-terminal task
  depends on it, while it has an unfinished subtask or follow-up, or while any
  run's worktree directory still exists; worktree skips are logged with the
  task, path and branch. Claude run snapshots are kept for scratchpad cleanup:
  the `task.deleted` audit is recorded first, then cleanup runs under a
  cancellation-aware 30 s budget and is skipped once cancellation is observed.
- The tool output trim is disabled by default (`trim_tool_output_days = 0`).
  When `> 0`, a pass runs at boot after retention, immediately after a live
  change to a positive value, and every 24 h. For each task in `done`,
  `failed` or `stopped` whose `finished_at` is older than the cutoff, every
  `tool_result` message over 4 KB keeps its first and last kilobyte around a
  `[… <size> trimmed …]` line, and gets `content_msg`
  `server.message.outputTrimmed` with `{size, days}`. The message keeps its
  id, seq, role and kind; its search row is rewritten with it, so the cut
  text no longer matches `GET /api/search`. The task gets one
  `task.output_trimmed` timeline row (`{results, bytes, days}`) when anything
  was cut, and is marked (`task.output_trimmed_at`, migration 0076) so later
  passes skip it until it finishes again. Exports and backups carry the
  messages as they are when taken.

## Custom agents

`[[agents.custom]]` extends the agent list without a code change. The platform
does not need a native transcript parser for a custom kind, and its dialogs
are parsed with the same generic rules (numbered lists, highlighted rows or
buttons), so they can be answered when they look like the built-ins' dialogs:

- `kind` obeys the herdr agent-name rule and is unique among custom kinds and
  built-ins.
- `binary` is what `CreateTask` checks with `exec.LookPath` and what the run
  wrapper starts; it may differ from `kind`. `agent.start` receives `kind` plus
  the configured `args` for every fresh run; when the command differs from
  `kind`, the built-in terminal host also receives `binary` (the wrapper's name
  on a scoped run) as the command to type and keeps `kind` for identity,
  detection and status.
- `label` defaults to `kind`; `transcripts` is always `terminal`;
  `capabilities` are advertised as written, except `resume`, `approvals`,
  `model` and `effort`, which only an adapter that has them claims.
- Custom kinds are allowed automatically (`agents.allowed` does not list
  them) and appear in `settings.allowed_agents`.
- Herdr must still understand the kind. If it does not, `agent.start` fails
  with the herdr error and the task follows the normal failed-start path.
  Herdr types the kind's canonical executable and ignores `binary`; the run
  wrapper shadows the binary's basename, the kind, and the canonical executable
  for cursor and kiro (`cursor-agent` and `kiro-cli`), so a scoped run still
  starts the configured binary. Without a wrapper on herdr, `binary` must be
  the kind's canonical executable.

## Remote runners

A remote runner is another machine that runs agents for this server:
`delta-agent runner --server URL` with its token in
`DELTA_AGENT_RUNNER_TOKEN` or a file given with `--token-file` (never an
argument). It owns its own built-in terminal host (or herdr session),
worktrees and agent logs under its own data dir (`--data-dir`, default
`<data dir>/../delta-agent-runner`), and connects **out** to the server, so the
server needs no route to it.

```ts
interface Runner {
  id: string;                   // rnr_<hex>
  name: string;                 // unique
  max_concurrent: number;       // its tasks holding a queue slot at once; 0 = [queue] max_concurrent
  labels: string[];             // the words a runner pool asks for ("gpu", "macos"): lowercase, sorted
  own_machine: boolean;         // an admin's own machine: only such a runner gets a stored Claude setup token
  hostname?: string; os?: string; version?: string; backend?: string; // as it last reported
  agents: string[];             // agent CLIs found on its PATH
  connected: boolean;           // its connection is up now
  connected_at?: string; last_seen_at?: string;
  server_url?: string;          // the address its agents reach Delta Agent at (DELTA_AGENT_URL in their env)
  home?: string; data_dir?: string;
  version_mismatch?: boolean;   // connected with another version than the server
  sandbox?: {                   // can it start a project's sandbox; absent while away or not said yet
    engine?: string;            // the container engine that answers there, as it names its version
    problem?: "containers_off" | "old_runner" | "no_engine"; // [container] is off here, or why not there
    detail?: string;            // no_engine: what the runner said
    bubblewrap?: boolean;       // no_engine: bubblewrap works there, which a runner does not use yet
  };
  active: number;               // its tasks holding a queue slot now
  tasks: number;                // its tasks that have not ended
  created_at: string; updated_at: string;
}

interface RunnerToken {          // returned once, by create and by token rotation
  runner: Runner;
  token: string;                // plr_<base64url>; only its SHA-256 is stored
  command: string;              // "DELTA_AGENT_RUNNER_TOKEN=<token> delta-agent runner --server … --name …"
}
```

| Method | Path | Body | Returns |
| --- | --- | --- | --- |
| GET | `/api/runners` | | `{runners: Runner[]}` |
| POST | `/api/runners` | `{name, max_concurrent?, labels?, own_machine?}` | `RunnerToken` 201 |
| GET | `/api/runners/{id}` | | `Runner` |
| PATCH | `/api/runners/{id}` | `{name?, max_concurrent?, labels?, own_machine?}` | `Runner` |
| DELETE | `/api/runners/{id}` | | `{deleted, id}` |
| POST | `/api/runners/{id}/token` | | `RunnerToken` |
| GET | `/api/runners/{id}/agent-versions` | | `{versions: Record<string, string>}` |
| GET | `/api/runners/{id}/limits?refresh=` | | `LimitsSnapshot` (as `GET /api/limits`) |
| GET | `/api/runner/connect` | (upgrade) | `101 Switching Protocols` |

- POST, PATCH and DELETE (and the token rotation) are human gates and need
  the admin role. A second runner with a name is `409 duplicate_name`; a
  name has at most 64 characters and `max_concurrent` is 0 to 1000.
  `labels` replace the runner's labels: lowercase letters, digits, `.`, `_`
  and `-`, starting with a letter or digit, at most 32 characters each and
  16 in all (lowercased, de-duplicated and sorted; anything else is `400
  invalid_input`). A changed label moves no task already placed.
- `GET /api/runners/{id}/agent-versions` asks the connected runner for the
  versions of its built-in CLIs on PATH, keyed by kind (for example
  `{"versions":{"claude":"2.1.346"}}`). A CLI that did not answer is omitted.
  Older runners provide only the versions in their hello, possibly none.
  An unknown runner returns `404`, a disconnected one `409 runner_offline`
  and a failed live request `503 unavailable`. Ordinary runner lists do
  not probe CLIs.
- `GET /api/runners/{id}/limits` is the plan usage of the agents signed in
  on that runner (its Claude accounts, Codex and OpenCode, among the
  agents this server runs; Claude's from the runs there, kept by this server), the reading the queue holds its tasks by;
  `refresh=1` asks the runner to read its providers again, within their
  own spacing. A runner that is not connected is `409 runner_offline`, one
  that cannot report (an older build) `503 unavailable`, an unknown id
  `404`.
  Deleting a runner that still has tasks that have not ended is `409
  illegal_transition`; projects that named it go back to this server.
  Rotating the token disconnects the runner at once; its agents keep
  running and are picked up again when it connects with the new token.
- `GET /api/runner/connect` is the runner's own endpoint: `Authorization:
  Bearer plr_…`, `Connection: Upgrade`, `Upgrade: platform-runner/1` and an
  optional `X-Platform-Runner-Hello` (base64url JSON: name, version, host,
  OS, agents, features). Only a runner token opens it (an operator or run
  token does not, and a runner token opens nothing else); an unknown token is
  `401`, a request without the upgrade `426`. The Host check still applies.
  After `101` the connection carries HTTP/2 with prior knowledge, the runner
  as the server: each herdr connection is one full-duplex stream, and file,
  git and transcript operations are JSON calls. Pings every 30 s end a dead
  connection; the runner reconnects with backoff (1 s to 30 s) and exits on
  `401`/`403`.
- Where a task runs: `runner_id` on `POST /api/tasks` (`""` pins this
  server), or `runner_pool: true` with `runner_labels` (see Runner pools;
  both at once is `400`), else the parent task's machine or pool, else the
  project's `runner_id` or pool.
  A named runner must exist (`400 invalid_input`). On a runner, `repo_path`
  is the folder there: the project's `path` stands for its `runner_path`
  (when the project is on that runner) or the parent's folder; `~` is the
  runner's home; a connected runner must have the folder. The agent must be
  on the runner's `PATH` when it is connected. A start target
  (`start_branch`, `start_worktree`) names a branch or worktree of the
  runner's repository: `repo_path` is that repository on the
  runner, the runner must be connected and announce `start-target-1` (else
  `409 runner_offline` or `409 runner_unsupported`, saying to update it),
  and the first start reuses the worktree that has the branch there or
  checks the branch out into the task's own worktree under the runner's
  data directory. A pool is refused (`400 invalid_input`): give the
  `runner_id` of the runner that has the branch.
- A task's runner is fixed. Its run records `runner_id`, `herdr_session:
  "runner:<id>"`, and ids prefixed `<runner id>/`. The conversation,
  approvals, terminal, diffs, follow-ups, stop and retry work as on this
  server. While its runner is away the task keeps its state, queued tasks
  for it wait (the queue skips them), and a start, terminal read or message
  answers `409 runner_offline`; when it connects again its runs are
  reconciled (attached when the agent is still there, ended `failed` when it
  is not).
- The queue counts each machine on its own: a runner's tasks hold its own
  slots (`max_concurrent`) and per-repo slots there, never this server's.
- Plan usage is read per machine: a runner's tasks are held
  (`queue_hold` `usage_exhausted` with `runner`) by the runner's own
  sign-in, read through its connection (`GET /api/runners/{id}/limits`
  shows it), and a manual start of such a task is `409 usage_exhausted`
  unless forced. Claude's usage there is what its runs reported, which this
  server keeps: the limits request names no Claude and carries no sign-in, to
  older runners either. A runner that is away, or an older build
  that cannot report, never holds a task. Switching a runner task after a usage
  limit uses the runner's agent list and usage state, as on this server.
- Memory pressure is per machine too: with `[queue] hold_above_memory_pressure`
  above 0, a connected runner announcing `pressure-1` answers
  `GET /v1/pressure` with its own `/proc/pressure/memory` `some avg10`, and a
  runner task that would take a slot is held (`queue_hold` `memory_pressure`
  with `runner`) while its runner's reading is above the threshold. A runner
  of an older build, away, unable to answer, or a kernel without pressure
  information never holds a task. A manual start goes ahead. Pools skip
  runners under pressure (see Runner pools).
- A project's folder need not exist on this server when the project runs on
  a runner or a pool: `path` is then the folder on the runners (unless
  `runner_path` names another), checked on the connected ones (`400` when
  none has it; taken as given when none is connected), and `~` is a
  connected runner's home. Such a project reports `runner_only`, its
  `git` comes from a runner, and its files pane reads the checkout on its
  runner as below (for a pool, on a connected runner of the pool that has
  the folder). `GET /api/fs?runner_id=` browses the runner's
  folders for the picker: the same listing as on this server, `path` empty
  or `~` for its home, `409 runner_offline` when it is not connected, `404`
  for an unknown runner.
- Reviewing a runner's task runs on the runner (phase 2):
  `GET /api/tasks/{id}/branch`, `POST /api/tasks/{id}/merge`,
  `POST /api/tasks/{id}/cleanup`, `GET`/`POST /api/tasks/{id}/pr` and the
  lookup of requests opened elsewhere use git, and `gh`, `glab` or `az`, in
  the runner's repository with its sign-ins (the target's `providers` say
  what is installed there), and the project's checks run there (see
  Checks). Their errors are the same codes as for a task here
  (`merge_conflict`, `worktree_dirty`, `gh_missing`, …). A merge is refused
  while a live task on the same runner works in the checkout it would merge
  in; live tasks on another machine never count, whatever their folder.
  `GET /api/projects/{id}/tree`, `/file` and `/git-status` of a project on a
  runner read its checkout there (`runner_path`, else `path`). While the
  runner is not connected these answer `409 runner_offline`; a runner whose
  hello lacks the `review` feature (an older Delta Agent) answers `409
  runner_unsupported`, saying to update it.
- A run's launch is prepared on its runner under this server's settings
  (phase 3): task memory scope, `[agent_user]`, `[container]` (the
  runner's engine, image and gateway; the timeline's `container.image_*`
  and `container.egress_blocked` events carry `runner`), connections' MCP
  files, Claude's tool hook, an OpenCode model or effort choice, and
  auto-answer rules that need the agent's log, which the runner reads. An
  added Claude account is its folder of the same name under the runner's
  home; without it and without a held sign-in the start fails. On a
  runner's engine that runs its containers in a VM (Docker Desktop, a
  Podman machine) the run's gateway takes the relay transport
  there, as on this machine: `run.starting` then also carries
  `container_relay`, the relay container's name on the runner, and on the
  `full` network the start fails while this server takes no token. A
  runner pushes the destinations its gateways refuse as they happen, so
  `container.egress_blocked` and its status line come at once, as for a
  task here (a runner of an older build: at the next container sweep).
  A runner of an older build (without the machine operations) skips task
  memory scopes and connections (recorded as `runner.skipped` with
  `reason: "runner_outdated"`) and refuses containers, `[agent_user]`, a
  Claude account other than the default without a held sign-in, and an
  OpenCode model or effort choice.
- The Branches page (`/api/branches` and its actions), a runner project's
  `GET`/`POST /api/projects/{id}/checkout`, `/pull` and `/fetch`, and the
  status reads of `GET /api/pull-requests/status` and `/statuses` run on the
  runner through operations announced by the hello feature `branches-1`
  (several requests in one call: `request-statuses-1`, else one at a time);
  a runner without it answers `409 runner_unsupported` (a Branches row:
  `error`), saying to update it. Retention asks a runner whether a task's
  worktree still exists there and keeps the task while the runner is away.
  A runner's checks run isolated as checks here do:
  in a one-shot container with `[container]` on, as the runner's agent
  user with `[agent_user]` set, and in a check scope of the runner's
  systemd user manager when a run there would get one. A runner of an
  older build runs plain checks as its own user and ends an isolated one
  `error` with the reason, as a check that cannot start isolated does.

### Runner pools

A pool is "any connected runner that carries every one of these labels":
`runner_pool: true` with `runner_labels` on a project or a task
(`[]` or absent labels = any runner). A pool must have at least one runner
when it is chosen (`400 invalid_input`). A pooled task's `repo_path` is the
folder on every runner of the pool: the project's `runner_path`, or its
`path`; `~` stays as written and is each runner's own home.

- The queue places a pooled task when it admits it: among the connected
  runners of its pool that have its agent, its folder (asked of the runner,
  cached for a minute, 15 s when missing), plan usage left (on the runner's
  own sign-in or on one Delta Agent holds)
  and memory pressure at or under the threshold, it takes the one
  with the most free slots (`max_concurrent` minus its tasks holding a slot;
  then the fewest tasks), respecting the per-repository limit there. The task
  then keeps that runner for good: `runner_id` is set and `repo_path` becomes
  the folder there, and the timeline records `runner.placed` `{runner,
  runner_name, labels, repo}`. A later retry or follow-up runs on the same
  runner.
- While no runner of its pool can take it the task waits; its advisory says
  why when no runner of the pool is connected, or none of the connected
  ones has its agent and folder. When every runner that could take it is
  out of plan usage it is held (`queue_hold` `usage_exhausted` with
  `pool: true`, until the first of them resets) and released once one has
  headroom. A project that may use the plan's extra usage is not held: its
  task goes to a runner out of plan usage when no other has room. When no
  runner that could take it is left and at least one is
  under memory pressure it is held (`queue_hold` `memory_pressure` with
  `pool: true`, and `runner` when the pool had one candidate) and released
  once one is at or under the threshold.
- A manual start (`POST /api/tasks/{id}/start`) places it the same way at
  once: `409 runner_offline` when no connected runner can take it, `409
  queue_full` when every one that can is full, `409 usage_exhausted` when
  every one is out of plan usage (`force` places it anyway). Memory pressure
  never holds a manual start; it places on a runner even if every candidate
  is under pressure.
- Start targets are refused for a pool as for a runner.

### Moving a task

`POST /api/tasks/{id}/move` moves a stopped, failed or done task
to another runner (`runner_id`) or to this server (`runner_id: ""`) and
starts it there. `repo_path` is the task's folder on that machine; empty is
the project's folder there (its `runner_path` when the project is on that
runner), else the task's folder by the same path. The agent's session
cannot follow, so the start is fresh: its brief is the task's, followed by
the conversation so far (`Run.handoff`). A runner announces the `move`
feature; one without it answers `409 runner_unsupported`.

When the task's last run worked in a worktree, its branch is bundled where
the task is (with the checkout's uncommitted changes as a commit beside it,
never on the branch), carried through the server, and checked out in a new
worktree for the task on the new machine, with the same uncommitted changes.
Only commits the receiver lacks travel. Files git ignores stay behind. The
move is then recorded in one transaction: the task's `runner_id` and
`repo_path` change, and an ended run with `exit_reason: "moved"` holds the
new checkout and the handoff, so the task's diff, branch, merge and cleanup
read the new machine at once. The old checkout is removed only if it is
the worktree Delta Agent made for the task and still exactly what was copied
(else it is kept and the event says so); the branch stays on the old
machine. A task that worked in the shared checkout
starts in the new machine's checkout and leaves its changes behind.

The timeline gets `task.moved` with `from`/`to` (machine names),
`from_runner`/`to_runner`, `from_repo`/`to_repo`, and, when a branch moved,
`branch`, `head`, `commits`, `bytes`, `changes`, `worktree` and
`old_checkout` (`removed` or `kept`, with `old_worktree` and either
`old_checkout_error` or `old_checkout_reason: "not_the_tasks"` for a
worktree the task continued in but did not make), or `branch_left` (`runner_offline`, `runner_outdated`,
`asked`) when it did not. The move run and the next run each get a status
line, and `run.starting` of the fresh run has `handoff: true`.

Errors: 409 `illegal_transition` (not stopped, failed or done; active,
starting or already moving), 400 `invalid_input` (unknown runner, the
machine it is on, a folder that is not there), 409 `runner_offline` or
`runner_unsupported` for the target, `paused`, `queue_full`, and 409
`move_source_away` when the runner the task is on is not connected or too
old to hand over its branch (repeat with `without_branch: true` to start
from the new machine's own checkout). Git refusals: 409 `branch_diverged`
(the target has the branch at a commit the moved one does not contain),
`branch_checked_out` (the branch is checked out elsewhere there),
`worktree_exists` (a changed checkout of the task is already there),
`wrong_branch` (the task's checkout is on another branch), `bundle_unusable`. A task that
continues a branch (`start_branch`) and has no checkout of it yet, or is moved
`without_branch`, continues the branch of that name on the new machine,
checked out there when it starts (a runner target must announce
`start-target-1`, else `409 runner_unsupported`); one that continues a detached
worktree (`start_worktree` alone) is refused with 409 `illegal_transition`,
since that folder is its machine's. A move that
happened but whose start failed answers with the start's error; the task is
then on its new machine and Retry starts it there.

## Remote herdr (experimental)

`[herdr] remote` is passed to session bootstrap as `herdr --remote <target>
--session <name> server`. It is never enabled by default and does not change
socket path resolution. See `docs/guides/remote.md` for TLS and reverse
proxy, tunnel or Tailscale setup, firewall notes and the transcript and
installation caveats.

## SSE

`Content-Type: text/event-stream`. Every frame carries a server-wide monotonic
`id:` before `event:` and `data:`:

```
id: 41
event: task.updated
data: {"type":"task.updated","task_id":"tsk_...","seq":42}
```

The stream opens with a ready frame, then bus notifications:

```
id: 1
event: ready
data: {"type":"ready"}
```

Types: `ready`, `thread.updated` (private, `thread_id` only, including deletion), `agent_schedule.run` (private, to the thread's owner:
a scheduled run of `thread_id` ended or was skipped, `seq` is its turn; sent once, and only when the schedule notifies), `agent.waiting` (private, to the thread's owner:
`thread_id` went on by itself and waits for them), `task.created`, `task.updated`, `task.deleted` (`task_id` is
the deleted task; it no longer exists), `queue.updated` (no ids: the queue was
reordered, refetch it), `run.updated`,
`message.appended`, `task.needs_input`, `task.question` (`task_id` and
`run_id`: a blocked task shows a question the desktop has not alerted about,
sent once per question of a run, the rule herdr's popup follows; an open tab
raises its browser alert on it), `task.alert` (`task_id` and `run_id`: a task
came into review or failed and that is news, the moment herdr's popup is
raised; an open tab raises its browser alert on it), `herdr.status`, `learning.proposed`,
`learning.updated`, `artifact.created`, `artifact.updated` (`artifact_id` is
the artifact; also emitted on delete and restore; `task_id` is its task, if
any), `agent_setup.updated` (`task_id` is the setup task), `check.updated`
(`task_id` is the task whose check result was queued, started or finished),
`issue.created`, `issue.updated`, `issue.deleted` (`issue_id` is the issue),
`settings.updated` (no ids; refetch `GET /api/settings`, `GET /api/agent-accounts` where account defaults are shown, and `GET /api/agent-billing` where billing modes are shown; also sent when a
project's `modules` change),
`connection.updated` (no ids; refetch `GET /api/connections`),
`secret.updated` (no ids; refetch `GET /api/secrets`, and `?shared=true` where shared secrets are shown),
`registry_login.updated` (no ids; refetch `GET /api/registry-logins`),
`agent_login.updated` (no ids; refetch `GET /api/agent-logins`),
`users.updated` (no ids; an account was added, changed or removed: refetch
`GET /api/auth/status`, and `GET /api/users` where accounts are listed),
`runner.updated` (no ids; refetch `GET /api/runners`; sent when a runner is
added, changed, removed, connects or goes away),
`pause.updated` (no ids; refetch `GET /api/pause`; sent after a pause, a resume
and a stop-all), `health.updated` (no ids; a run of the system checks finished;
refetch `GET /api/health/checks` and the dashboard), `updates.updated` (no
ids; a release check finished or the running version's notes were marked seen:
refetch `GET /api/updates`, `GET /api/settings` and the dashboard's
`updates`), `bake_off.ready`
(`bake_off_id`, and a contender's `task_id`: every contender has settled; sent
once per bake-off, an open tab raises its browser alert on it), `resync`.
Frames are **thin notifications** — the client refetches the task or appends
conversation by `seq`. There is no replayable event log.

When a client reconnects with a non-empty `Last-Event-ID` header or
`last_event_id` query parameter, the server sends `resync` immediately after
`ready`:

```
id: 42
event: resync
data: {"type":"resync"}
```

The client must treat `resync` as "refetch everything and rebuild the
conversation from `seq=0`" because events between the cursor and the new stream
cannot be replayed. The server also publishes `resync` to every stream when it
notices that another process wrote the database, since that write sent no
notification of its own. Keep sending the last id on every manual reconnect.

Server sends `: keepalive` every 15 s. The `id` counter is per server process
and is not reset per connection, so ids remain comparable across reconnects.

When the server begins a graceful shutdown it ends every open stream at once
(the response simply completes), so an open tab does not hold the shutdown. A
stream requested after shutdown began gets `503 unavailable`. Reconnect as
usual; the next server answers with `ready` and, given the last id, `resync`.

## Mock mode

The UI must run standalone with `npm run dev:mock` (or `VITE_MOCK=1`), serving a realistic fixture set for every endpoint above and a fake SSE feed, so screens can be developed and reviewed before the backend lands.

The same fixtures are the **demo**: `?demo=1` (or `?mock=1`) on any page of
a served build, or "Look around the demo" on the sign-in screen and the setup
wizard's first step, switches the tab to them and opens a guided tour of the
main flows. The choice is kept for the tab in `sessionStorage`
(`platform.mock`), so a demo makes no request to `/api` and never reaches an
agent, a repository or the server; the demo's own project choice and setup
state are kept under `platform.demo.*` keys, apart from the real ones. The
fixtures are a lazily loaded chunk of the bundle, fetched only in the demo,
and hold made-up projects, people and paths only. A build made with
`VITE_MOCK=1` (`npm run build:demo`) is the demo alone and can be hosted as
static files.
