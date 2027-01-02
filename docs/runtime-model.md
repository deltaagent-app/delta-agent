# Runtime model

How Delta Agent behaves at run time, one rule set per subject. [AGENTS.md](../AGENTS.md)
keeps the short invariants; this is the full text they summarise.
[architecture.md](architecture.md) has the flows in depth.

- **Sign-in is on by default.** The first start makes the operator token,
  keeps only `[server] token_sha256` and prints a one-time link
  (`FirstSignIn`); the link holds a code, never the token, because agents can
  read server.log. `[server] auth = "off"` is the loopback-only opt-out, and a
  file without the key keeps an install that already ran open, so never change
  what unset means. A browser holds an operator session (`plo_`), not the
  token. Nothing outside the server writes `operator_session`: a command signs
  in through a file in `<data dir>/sign-in/` (`operator_token_mint.go`).
  Replacing the token moves the open secrets key with it and is refused while
  the key is locked.
- **People and roles.** With sign-in off everyone is one
  operator. The first user account (Settings › Users or `delta-agent user add`)
  turns sign-in on: each person has a role (viewer, operator, admin) that the
  guard enforces per route (`internal/api/roles.go`, `403 role_forbidden`),
  and every event and user/system message written under their request names
  them (`model.WithActor`, stamped by the store). The operator token still
  works beside accounts as an admin and still unlocks the secrets key. A
  run token always makes the caller an agent. An admin can limit an
  operator or viewer to some projects, each with its own role (project
  membership): the guard then answers another project's row `404`
  and another project `403 project_forbidden`, and every route a person
  reaches must be listed in `projectScopes` (`internal/api/membership.go`),
  or it is refused to them. A run token passes the same check with its own
  task's project as the only one; a route listed `scopeNone` is
  one agents read whatever their project, so it must hold no project's work.
- **Project is the tenant.** Tasks, skills, memories, schedules,
  templates and artifacts belong to one project (a working directory). A null
  `project_id` on old rows means "unfiled", not shared.
- **Task lifecycle**: `queued → starting → running ⇄ needs_input`. A settled
  turn becomes `review`, never `done` — or `waiting` while the agent's
  background shells/monitors/async agents still run (read from its native
  transcript; a Claude recurring job or set wake-up counts too) or a subtask
  it delegated is still open (`subtask_wait.go`), then `review` when they end.
  An idle agent with a question open keeps its task in `needs_input`
  (`open_question.go`); exit/crash becomes `failed`; any state
  can become `stopped`. Only a human marks a task done, and a rubric can gate
  that with `409 rubric_incomplete`. There are five exceptions. A task a
  schedule or trigger started (or that its agent created) is closed by Delta
  Agent once its turn has settled in `review` for 30 s with its review checks
  finished and every subtask it delegated ended, unless a person replied, it
  resumed, or it has a rubric (`automation_done.go`). Failed checks and
  unmerged worktree work are filed as one triage follow-up issue first. And an
  agent of Agent mode that its person set to Autopilot can merge and mark done
  a task it started itself, when every check passed on exactly the commit it
  merges and the rest of [Finishing a task](#finishing-a-task) holds. And a
  task that such an agent started only to answer a question about the code is
  closed by Delta Agent when it answered in read-only and changed nothing
  ([Questions about the code](#questions-about-the-code)). In a project
  where a person switched it on, a task is closed after a person merged its
  request on the Git host, when that merge holds its last commit and nothing is
  left open ([Tasks after their merge](#tasks-after-their-merge)). Last, an agent
  of Agent mode whose owner allows it marks a task it started done when it judges
  that it is, and the server found the work merged, or none, and nothing open
  ([Closing a task on judgement](#closing-a-task-on-judgement)).
  None of these closes the issue: it stays in review until a person closes it, but
  for a step of an approved plan and an issue that an agent
  [judges done](#closing-an-issue-on-judgement) where its owner allows that.
- **Pause.** A global or per-project pause (`pause.go`, stored, so it
  survives a restart) holds new agent work: the queue admits nothing, a start
  or retry answers `409 paused`, schedule occurrences and task-trigger fires
  are skipped and recorded, subtask blocks are refused, and the
  [news of started tasks](#news-of-started-tasks) waits. Running agents finish
  their turn. Stop everything pauses, then stops every active task. A new path
  that starts agent work must check `pausedFor`.
- **Issues are the backlog.** An issue (`ABC-42`) is a work item that outlives
  its tasks; a task is one attempt and may carry `issue_id`. The issue follows
  its tasks (active → `in_progress`, review → `in_review`) but only a human
  closes it ([one exception](#finishing-a-task): a step of an approved plan),
  and agent- or trigger-filed issues wait in `triage`. `deferred`
  stores what the human put off; only the human moves it on.
- **Sub-issues run as linked subtasks** (`sub_issues.go`). A task on an issue
  with open sub-issues is told to run each in a subtask, named by an `issue:`
  line. The server files it under the sub-issue and refuses a blocked one (a
  blocker counts as finished once closed, or once a sibling's work is in
  review and its outcome has reached the coordinator), one already worked on,
  one the human stopped, and a fourth attempt. Only these outcomes and
  refusals reach the parent's agent without a human; until they have, the
  parent is `waiting`. The start and the verdict stay human: marking the
  coordinator done covers its linked subtasks in review, closing the issue
  covers the sub-issues they did.
- **A subtask merges into its parent's work branch** (`subtaskBase`), not
  the default branch: its worktree starts from that branch and
  records it as the base for diff, merge and requests. A parent in its own
  worktree gives its subtasks one unless the block says `worktree: no`. The
  parent's idle agent does not block that merge; one mid-turn does. A parent
  on another machine or repository, or whose branch is gone when the subtask
  starts, leaves the usual base.
- **One run per attempt.** A run stores the herdr workspace/pane, agent
  session, usage and transcript. Retry resumes when supported and falls back
  once to a fresh run.
- **Start sequence**: queue admission (which, with `[queue]
  hold_above_memory_pressure`, holds a machine's tasks while its
  `/proc/pressure/memory` `some avg10` is above it: this server's own and
  each runner's reported by `runnerapi.PathPressure`; `queue_memory.go`) →
  optional worktree → export the
  artifact workspace → task-scope wrapper + `workspace.create` → `agent.start`
  → deliver composed context + brief via `agent.prompt` → tail the native
  transcript (Claude, Codex, OpenCode and Antigravity CLI).
- **Agents over structured messages**: Codex and Claude Code (pilots, `[agents]
  codex_app_server` and `claude_stream_json`, off by default), and a custom
  agent with `protocol = "acp"`, which has no other route. A run's
  `transport` is fixed when its agent starts: empty is the terminal app,
  `app-server` is `codex app-server`, `stream-json` is `claude --print` and
  `acp` is the Agent Client Protocol, each behind a bridge (`internal/agentbridge`) in the run's pane. The pane
  outlives the server, so a restarted server connects to the bridge's socket
  again (`<data dir>/bridge/<run id>.sock`) and finds the turn and an open
  request where they were. Resume starts a new bridge on the conversation, and
  a retry may use the other route: both read the same conversation.
  - `agentRoute` (`agent_route.go`) is what differs: start, status, send,
    dialog, answer, interrupt. Everything before it is shared, so `pausedFor`,
    the wrapper and run isolation are the same and fail closed the same way.
    In a project with the sandbox the bridge stays outside and Codex runs in
    there, with its own sandbox and approvals off as on the other route.
    The router refuses to read or type into the screen of such a run
    (`errNoScreen`); only the terminal view reads its pane.
  - Codex: a thread always starts `read-only`, and each turn carries the run's own
    sandbox and approval policy: a thread started with write access makes Codex
    record the folder as trusted in the user's configuration.
  - `approvalsReviewer` is always `user` and the start fails unless Codex
    answers with it. Codex's own default in a trusted folder is `auto_review`,
    which approves without asking anyone. An unknown launch argument, a sandbox
    that differs from the one asked for, and the user's setting
    `default_permissions` without a permission mode also fail the start.
  - Claude Code takes the arguments of its terminal app, plus the two stream
    formats and `--permission-prompt-tool stdio`. The start fails unless it
    confirms the permission mode it was given.
  - Claude Code's terminal app asks whether the person trusts the folder and its
    repository's MCP servers. With `--print` it asks nothing and runs the
    repository's hooks and those servers at once. So a run keeps the terminal
    app, and the conversation says why, unless Claude's own configuration
    already holds the answer to both (`claudeAsksFirst`; anything unreadable
    counts as not answered). Delta Agent never writes that answer. Trust counts
    for the main checkout and the worktrees Git itself lists for it. A
    `.claude/settings.local.json` that Git tracks approves nothing.
    In the sandbox only the run's own home counts, or the trust a person gave
    for the project (`folder_trust.go`), and Claude's warning about skipping
    permission checks must have been accepted there or for the server
    (`claudeAsksFirstInSandbox`).
  - Imports in a CLAUDE.md from outside the folder that the person never
    approved are left out without a word; the terminal app would ask.
  - ACP: the bridge keeps the log of the session
    (`<data dir>/task-scope/<task>/acp/`), which is the run's transcript and
    goes with the task. A resume uses `session/resume`, else `session/load`,
    and what the latter replays is not logged again. Delta Agent offers the
    agent no files and no terminal: either would act outside the run's
    isolation. It answers `session/request_permission` only and refuses every
    other request. What the agent asks about is its own configuration. The
    project's MCP connections go in the message that opens the session, so
    their values cross the bridge's socket and the agent's stdin only, and the
    agent reaches the servers from inside its isolation. A new session whose
    agent does not take the task's model fails; a resumed one keeps its own
    model and says so. A
    runner without `acp-bridge-1` refuses the start.
  - No second client may use the session. Any client's `turn/start` can set the
    policy of the whole thread, so a terminal app attached with
    `codex resume --remote` could lift the run's limits unseen. The bridge is
    app-server's only client, over pipes. Its socket is private to the user and
    on Linux it checks the caller's uid, and refuses processes of the run itself
    where it can tell.
  - Requests become `model.Dialog`. What the card cannot show is refused, not
    guessed; an MCP form can only be declined. A message that starts with `/`
    goes to Codex's model as text, while Claude Code runs the commands it has
    without a terminal (`/clear`, `/context`, skills). A message during a turn
    gets `409`.
  - If the agent or its bridge dies, the run fails at once and retry resumes the
    conversation; an open request is lost with it.
  - On a remote runner the bridge, its start file and its socket are there, and
    the server reaches the socket through the runner's connection
    (`runnerapi.PathCodexBridge`, feature `codex-bridge-1`, for Claude Code
    also `claude-bridge-1`). While the
    connection is away the run keeps its last known state and an action on it is
    refused; on reconnect the server joins the same bridge. Only `410 Gone` (the
    runner has no such bridge) or the bridge's exit file ends the run. Any other
    failure says nothing about the agent, so the run is left alone. A runner too
    old for the feature keeps the terminal app, and the conversation says so.
- **Task memory scope.** Each run gets a private PATH wrapper
  (`<data dir>/task-scope/<task>/bin/<agent>`) that execs
  `systemd-run --user --scope` for `delta-agent-task-<task>-<run>.scope` under
  `deltaagent.slice/deltaagent-tasks.slice`. A custom agent's wrapper starts its
  configured `binary` (not necessarily named after the kind) and shadows the
  binary's basename and, under herdr, the kind and its canonical executable
  (`cursor-agent`, `kiro-cli`). The folder goes with its task: every path that
  deletes task rows calls `removeTaskScopeDir`, and the
  retention loop sweeps folders no task owns at boot and daily
  (`taskscope_cleanup.go`). A runner's run has it in the runner's
  data directory: a deletion removes it there while the runner is connected
  (`removeRunnerTaskScopeDirs`), the daily sweep covers every connected
  runner, and a runner is swept when it connects. The agent and
  every descendant are bounded by `memory.high` 4G, `memory.max` 6G and
  `memory.swap.max` 1G. The slice itself has no limit unless
  `[task_scope] slice_memory_high` (off by default; a size or a share of
  memory such as `50%`) sets one for all runs together, so they are
  throttled before the desktop is (`taskslice.go`): it is set on the slice
  unit with `systemctl --user set-property --runtime`, in bytes (a share is
  worked out from that machine's `/proc/meminfo`), on the machine of every
  run that starts in a systemd scope, and by the sweep once per server start
  on each machine whose live runs it found in the slice. A runner that cannot
  report its runs' memory gets no slice limit. The
  descendants carry `oom_score_adj` 500, so a build, browser or render dies
  inside the task's cgroup instead of taking a desktop renderer. The agent
  itself runs at 0, below its own children: a `.oomwatch` keeper started
  outside the scope raises new descendants to 500 within 100 ms, so a memcg
  OOM that finds the scope still charged after its victim is gone prefers any
  child over the agent. Like the scope's wrapper, the keeper recognizes a
  nested call with shell builtins, not `cat`, so a stripped PATH cannot start
  a keeper inside the scope it watches. The keeper ends with its wrapper or
  agent pid, exits when only it and its children remain in the scope, and
  exits at once if it finds itself inside that scope. A direct child running
  the agent's own executable (OpenCode's `opencode serve`) is part of the agent and keeps its
  rank. The scope runs with `OOMPolicy=continue`: an
  OOM kill takes only the process it picked, and the agent survives its killed
  child to report it (systemd's default `stop` ended the whole run). A
  systemd without that property for scopes (Ubuntu 22.04's 249) refuses it,
  so a short probe scope finds out per machine and it is then left out
  (`systemdRunOOMPolicy`; not by version, since distributions backport it).
  Nothing is lost there: such a systemd only logs an OOM kill in a scope and
  leaves the rest running.
  A server restarted from a task's pane inherits that run's wrapper directory
  first on PATH: `serve` drops every `…/task-scope/<task>/bin` from its own
  PATH at start (`ScrubTaskScopePath`), so its own `opencode api` and
  `claude --version` calls, the wrapper's target and the panes find the real
  agent. The PATH is installed again in the pane after
  its rc files run, because a rc that prepends the real agent directory would
  otherwise bypass the wrapper. The wrapper passes `--expand-environment=no`
  whenever a probe shows systemd-run knows it (`systemdRunNoExpand`):
  systemd 254+ would otherwise rewrite `${VAR}`, `$$` and a lone
  `$VAR` word in the agent's arguments. A project check on the host or as the agent
  user gets a scope of its own with the same limits
  (`delta-agent-check-<task>-<check run>.scope`, `checkscope.go`), every
  process at 500, and a timeout or cancel kills it by writing the scope's
  `cgroup.kill`. A host without a systemd
  user manager (Delta Agent's own image has none) bounds a run with what it has
  (`taskcgroup.go`): when the cgroup v2 folder above the server's
  own holds a `tasks` folder it may write with the memory controller on (the
  image's entrypoint splits a writable container cgroup into
  `platform/server` and `platform/tasks`), the wrapper makes
  `<tasks>/delta-agent-task-<task>-<run>.scope` with the same limits, joins it
  and execs the agent, and the keeper removes it once empty (a check gets
  `delta-agent-check-…` beside it); otherwise, on any Linux, the agent runs at 0
  and the keeper raises its descendants by parent pid (`tree` mode). Either
  falls back rather than fail a start. `[task_scope] enabled = false` runs
  exactly as before; the session scope (`kitty-….scope`) is never limited.
- **Sandbox or host.** A project runs its tasks in the `sandbox` or on the `host`
  (`Project.SandboxState`, from `project.sandbox`). Both are lasting choices. Tasks
  without a project run on the host.
  - **The choice** (`project_place.go`). Every way to create a project ends in
    `createProject`, which makes nothing without `runs_in`; there is no default.
    `canRunIn` also refuses the sandbox where `sandboxEngineCheck` fails, before a
    folder is made or a clone starts. An agent never chooses: the routes are an
    admin's with a human gate, and `create_project` refuses the field, so the person
    who accepts the card or the plan gives it.
  - **Modes.** On the host the six of `permissions.go`, which each CLI holds by its
    flags. In the sandbox four; `cli` and `edit` mean `ask` there (`sandboxMode`).
    A project made in the sandbox stores the mode it stands for.
  - **The move** (`sandbox_move.go`, migration 0153). Only `MoveProjectSandbox`
    changes the place afterwards, for a human admin (`errSandboxMoveGate` on top of
    the API's gates). `planSandboxMove` is pure and makes the preview and the move:
    the move reads the facts again in its transaction and is refused when the plan's
    revision (a hash of everything but the task counts) is another. Whatever a move
    has to change goes into that plan, never beside it.
  - The record (`sandbox_move`) holds each old and new value. To the host, a value the
    last move into the sandbox changed comes back only where it still holds what that
    move wrote, so somebody's later choice stays. A project made in the sandbox has a
    first record without `from`.
  - The engine is checked before the transaction, as `doctor` does
    (`sandbox_engine.go`). A start that finds no engine still fails; it never runs
    on the host instead.
  - **The note** (`HostNote`) says why a project is on the host; it is optional and
    changes nothing. It is copied to the run at its start, so a task keeps showing
    what it started under. Its columns are still called `sandbox_exception`, and
    `SandboxStateOf` reads the states of older records (`off`, `outside`) as `host`.
  - **The agent user** is for the host: bubblewrap does not start with
    `[agent_user]`, and `[container]` is its alternative. The check says so.
- **Sandbox recipe.** In a project that runs in the sandbox (`project.sandbox`),
  every new run starts from a recipe (`model.SandboxRecipe`):
  mounts, hosts, commits, push, credentials, rights on Delta Agent's API and
  limits. `sandboxRecipe` (`sandbox_recipe.go`) makes it from the permission
  mode, the project and the task before the start; it is stored with the run
  (`run.sandbox`, names only) and never made again: a running task keeps its
  own when the project moves, and a queued one follows the project.
  - **Modes.** Read only, Ask first, Unattended (`sandbox`) and Full auto each
    have a column. `edit` and `cli` follow Ask first.
  - **One start per CLI** (`sandbox_cli.go`). A run with a recipe starts Claude
    Code, Codex, OpenCode and Antigravity CLI with their own checks and command
    sandbox off, in every mode: the sandbox alone holds the mode. So a custom
    agent has all modes there, and none outside it (`customModeError`). A run
    without a recipe keeps the mapping of `permissionLaunchFor`; never give it
    this start. Versions and what was tried: `docs/notes/sandbox-clis.md`.

    | | Read only | Ask first | Unattended | Full auto |
    | --- | --- | --- | --- | --- |
    | Workspace and the task's Git folder | read-only, artifact folder writable | writable | writable | writable |
    | Commits | none | own branch | own branch | own branch |
    | Hosts | the model's | model and listed, a new one asks | model and listed | every public host, and listed |
    | Secrets that ask | none | ask | refused | ask |
    | Push | none | asks | none, a person pushes from review | own branch of a worktree, at once |
    | Delta Agent's API | reading (`403 sandbox_reads_only`) | as a task | as a task | as a task |
    | Web search at the agent's provider | off | on | off | on |
    | Connection tools | marked as reading | allowed, the rest asks | allowed | all but ask and refuse |
    | API connections | none | once per task | allowed | all but ask and refuse |

    `push.now` is `agent` (shown as not enforced) for a run that got an API
    connection or a secret it reads without asking: that may be a Git sign-in of
    its own (`pushByAgent`). An MCP connection does not count, as its token stays
    here. Read only gets neither. `tools.now` is `agent` only for a run on a
    runner without `sandbox-tools-1`, which then gets no connections.

  - **Each rule is a pair**, `want` and `now`. They differ while nothing
    enforces the rule, and the task page then says so. Never set `now` to what
    is not enforced; a change that enforces a rule sets it and adds the word to
    `carriedOut` in `internal/sandbox`. Web search is the one that stays apart:
    Claude, Codex and Antigravity CLI search at their provider, past the
    gateway, so only a setting of the CLI switches it off (`now: agent`). For
    Antigravity CLI that is a hook in the home, which a runner writes only with
    the feature `sandbox-search-1`; without it the start is refused.
  - **An engine carries out the whole recipe or refuses it**
    (`internal/sandbox`: `Check`, `Policy`, `Mounts`), without a network but the
    run's gateway unless the project chose a direct network, whatever
    `[container] network` says. `[container]` on: a
    container, always. Off: bubblewrap, on this machine, on Linux and without
    `[agent_user]` (`sandboxBubblewrap`). A bubblewrap that is missing, older
    than 0.8.0 or not allowed to make namespaces, a runner without containers or
    the features `sandbox-1`, `sandbox-hosts-1` and `git-task-1`
    (`runnerSandbox`), a runner whose engine does not answer
    (`refuseRunnerEngine`, asked of the runner in every start through
    `sandbox-report-1`; a pool passes over it), an unknown version or word and a link in place of
    the artifact folder all fail the start. Nothing falls back to the host, and
    what a person can solve is a `StartRefusedError` (409 `start_refused`). In
    Delta Agent's own image the engine is bubblewrap, and the outer container has
    to be loosened for it (`deploy/compose.sandbox.yaml`; its profile is a copy
    of `internal/container/sandbox-seccomp.json`, which a test holds equal).
  - **Hosts and limits** are combined when the run starts
    (`combineSandbox`, `sandbox_values.go`), so a change needs no restart and a
    live run keeps its own. `recipe.from` says where each comes from.

    | | Server | Project (admin) | Task (a person) | An agent |
    | --- | --- | --- | --- | --- |
    | Hosts | `[container] allow` | added | added | `only_hosts` takes away |
    | CPUs, memory | `cpus`, `[task_scope] memory_max` | replaces | replaces | only lower |
    | Above the maximum (`max_cpus`, `max_memory`) | – | refused | refused | refused |
    | Network | gateway | gateway or direct | – | gateway when `only_hosts` is set |

    A maximum that is lowered later cuts what was stored. Empty is the server's
    own limit, so nobody raises a limit until the operator sets a maximum.
  - **An agent only tightens.** What it starts gets at most what its own task
    has: naming more is a human gate, and what it does not name is held down on
    the task (`only_hosts`, `max_cpus`, `max_memory`), also when the project
    grows later. It does not message, edit or retry a task that reaches more,
    and one held below its project sets up, changes, runs or resumes no
    schedule or trigger there. An Agent-mode agent has the project's values.
    Only a person takes that off a queued task: `all_hosts` for the hosts, a
    limit of their own for a limit. A host a person adds, by an edit or a yes to
    a question, comes on top of `only_hosts` (`openToTask`). A
    new path that starts work calls `taskSandbox` or
    `authorizeSandboxStart`; `TestAgentCannotWidenItsSandbox` lists them all.
  - **What a listed host opens** (`egress.NewSandboxPolicy`, `address.go`). The
    gateway looks the name up once, checks every address and connects to an
    address it checked.

    | Listed | Opens | Ports |
    | --- | --- | --- |
    | `api.example.com` | that name, on the internet or the private network | 80 and 443, or the one named |
    | `*.example.com` | names under it, on the internet only | the same |
    | `10.0.0.5:5432` | that address | the same |
    | `192.168.1.10:5432` of this machine, or `localhost:5432` | that service of this machine; a name that leads here does not | the same |

    Full auto adds every public host on every port. Never opened, listed or not:
    Delta Agent's own port, link-local, cloud metadata, multicast, unspecified
    and reserved ranges, IPv6 tunnels (6to4, Teredo, NAT64 of anything that is
    not public) and IPv6 outside `2000::/3` but unique-local. IPv4-mapped
    addresses count as their IPv4. The built-in model hosts never lead to a
    private address.
  - **Questions at the edge** (`sandbox_questions.go`, `sandbox_push.go`,
    `internal/egress/ask.go`). In Ask first these wait for a person: a
    host nobody listed, a secret set to "always ask", a push, a tool nobody
    allowed and an API connection (Connections through the gateway, below). Only a person
    answers, who may work on the project; an agent never does, an Agent-mode
    one neither, not for a task it started either. A question that cannot be
    stored is a refusal.

    ```mermaid
    flowchart LR
      C[connection to a host nobody listed] --> N{may anybody open it?}
      N -- no --> R[403 with the reason]
      N -- yes --> Q[question; held for 30 s]
      Q -- yes --> L[looked up and checked again] --> G[goes on]
      Q -- no --> R
      Q -- nobody yet --> T[403; the answer comes as a message]
      T -- late yes --> A[the next attempt goes through]
    ```

    - **What is asked.** One question per host and port, whoever waits for it.
      Never about an address in "Never opened" above or Delta Agent's port. A
      name is looked up before the question, so that it can say that the host is
      private or this machine, and again after the yes: a name that turned
      private in between is refused. A name that does not resolve is not asked
      about.
    - **That lookup leaves the sandbox before anybody said yes**: the owner of a
      name sees it. So an agent can send out a little through names it makes up.
      A gateway looks up at most 32 different ones (`maxAskNames`).
    - **Limits.** 32 held connections per gateway, 5 waiting and 20 questions in
      all per run. Beyond them a host is refused without a question. Text of the
      agent is cut, its control characters taken out, and shown as its words.
    - **"For this task"** adds the host to the task's own list
      (`sandbox_settings.hosts`), on top of an `only_hosts` of the agent that
      started it; **"Always in this project"** adds it to the project's, which
      only an admin may. The recipe stays as it was: the allowed questions of the
      run are what its gateway opens again after a restart (`openedHosts`), and
      what `authorizeSandboxReach` counts as reached. On a next run the host is a
      listed one like any other, so a listed name then opens wherever it leads.
    - **A push** is asked for with `POST /api/tasks/{id}/push-request`, as the
      agent is mid-turn: its commits are taken there and then, and a rewritten
      one is refused like everywhere. A yes pushes that one commit to the task's
      own branch on the Git host, with the server's sign-in: never forced, no
      tags, no protected or base branch, no request opened. Later commits need a
      new question. In Full auto it goes at once, but only for a worktree's
      branch.
    - **The agent hears** a late answer, and that of a secret or push, as a
      message once it is idle (`tellAnswers`); what it could not be told waits,
      also over a restart (`told_at`).
    - **On a runner** the gateway there asks over the event stream
      (`sandbox-ask-1`) and holds the connection itself. Without the feature, or
      while the server is away, the host is refused.
    - Only the gateway of a run with a recipe asks. That of its checks, the shared
      one of one-shot containers, the start's own probes and a direct network do
      not.
  - **Connections through the gateway** (`tool_gateway.go`, `tool_rules.go`,
    `tool_questions.go`, `tool_program.go`, `sandbox_connections.go`,
    `internal/mcp`). A sandboxed run's CLI gets one address per MCP connection,
    `/api/tasks/{id}/mcp/{connection}` on its own gateway, and its run token. The
    server is the MCP client of the real server and adds the values.

    ```mermaid
    flowchart LR
      C[CLI in the sandbox] -- run token --> G[gateway of the run] --> S[server: TaskTools]
      S --> V{setting, mode, form}
      V -- allow --> M[MCP server, with the token]
      V -- ask --> Q[question; held for 30 s]
      V -- refuse --> E[the tool's error result]
      S -. stdio .-> P[program in a sandbox of its own]
    ```

    - **Where it runs.** Always on the server, so on a runner too: the gateway
      there passes `/api/` on as it does for every call, and no value travels to
      the runner. `sandbox-tools-1` says that the runner hides the old files with
      tokens (below). Without it the run gets no connection at all.
    - **Every call is checked**, not only the list: `verdictFor` takes the recipe's
      word, the project's setting and the tool's form now. A setting that cannot be
      read is a refusal. The list shows what the run may call or ask for.
    - **The form** (`Tool.Fingerprint`) is a hash of name, title, description,
      input and hints, which is also all the agent sees of it. "Allow" and "only reads" hold for the form that was
      decided about; "ask" and "refuse" hold for the name. The list is read anew
      when it is a minute old, when the server says that it changed, and after a
      person's yes. A name that comes twice or has other
      characters than the plain ones, and an input that is no object, are left out. What a server does
      behind an unchanged form cannot be seen.
    - **Opening a link.** A redirect is never followed, so a token goes only to the
      address an admin typed. Answers are masked before the agent reads them.
      Batches are refused. A connection that changes, is switched off or no longer
      reaches the project closes its links.
    - **Bounds.** 8 calls at once per run, 64 links, 16 programs, 256 tools of a
      server, requests of 1 MiB, answers of 8 MiB, 5 minutes per call; an idle link
      closes after 30 minutes. A held call holds neither `o.mu` nor the database.
    - **A program** (`stdio`) gets a sandbox per connection and run, with its own
      home below `<data dir>/mcp/<project>/<connection>/`, which stays; public hosts and
      the project's listed ones; no workspace and no API of Delta Agent. Its values
      are in its environment, not in argv. In a container it uses the server's
      image, not the project's. A variable that would steer the engine (`PATH`,
      `HOME`, `DOCKER_*`, …) is refused.
    - **A program's memory** (`tool_limit.go`). In a container and in bubblewrap
      alike it is limited to `[task_scope] memory_max` and `memory_swap_max`, for
      the program and all it starts together. In bubblewrap it runs in a systemd
      scope `delta-agent-mcp-<id>.scope` in the tasks' slice, or in a cgroup of that
      name of Delta Agent's own (Task memory scope, above). It has no `memory_high`:
      that would slow the program down for minutes while the agent's call waits.
      The launcher (`sandbox-exec`) starts nothing unless it is in that scope and
      the scope has a limit, and sets `memory.oom.group`, so the kernel ends the
      whole program and not one process of it. systemd records the scope's name,
      limits and a description with the connection's id, no command line and no
      variable; a variable that would steer `systemd-run` (`SYSTEMD_*`) is refused.
    - **Without a scope no program.** Where there is neither a systemd user
      manager nor a cgroup that Delta Agent may write (its own image without the
      steps in `docs/guides/remote.md`), the connection is not available in
      bubblewrap: a limit per process does not hold what several use together,
      and OOM ranks are no limit. The Connections page (`no_memory_limit`), the
      call's error and the Task memory limits check in Health say so. `[task_scope]
      enabled = false` is a person's choice for no limits, in both engines.
    - **A program at its limit.** The agent's call fails
      with the cause and the limit, and the conversation says it once. The next call
      starts the program again. From the second failure in a row on, of any kind,
      a run's program waits first: 10 s, 30 s, 1, 2, then 5 minutes (`toolHolds`).
      One that ran for 10 minutes before it failed starts at once again.
    - **How the server knows.** In bubblewrap it watches the scope's
      `memory.events`, since systemd removes the scope with its last process. A
      container runs without `--rm` and is removed once its OOM state is read
      (`containerToolWhy`); the 20 s sweep takes one that a killed server left. No
      engine sets `memory.oom.group`, so a shell loop in the container looks each
      second and ends the other processes (`container.OOMGuardArgv`). The engine does
      not tell the limit from a machine without memory: with a limit set, the error
      names the limit. Podman sometimes misses the kill; exit code 137 then counts as
      "most likely".
    - **Ending a program** closes its input, then SIGTERM and SIGKILL after 3 s
      each, then ends what is left in its scope. bubblewrap dies with the server.
      What a killed server left all the same is ended by the 20 s sweep, only in
      scopes with a mark in `<data dir>/sandbox/scopes/` that holds its own path.
    - **API connections** allowed at the start are in the run's environment. For
      the others the context names the request to read a value, which checks the
      setting each time; in Ask first a person answers once per task. A yes opens the connection's host and port in the
      gateway, and sets `push.now` to `agent`.
    - **Never in a sandbox:** an API connection that looks like a sign-in for a Git
      host (`gitSignIn`: its host, or the repository's) and a remote server without
      headers that the CLI signs in to through the browser. `connections.loaded` and
      the Connections page say why.
    - **Per CLI.** Claude Code, Codex and OpenCode take the address and a header
      from their usual configuration, with their own approval switched off for these
      servers. Antigravity CLI sends headers as written, without variables, so it
      gets a small bridge (`sh` and `curl`) that reads the token from its
      environment; that needs a home of the task's own. Custom agents get none.
    - **Old files.** `<state dir>/connections/` holds the tokens of runs without a
      sandbox. Wherever a run with a recipe has the home that tasks
      share, its policy covers that folder (`sandbox.HideConnections`): in the
      agent's sandbox and for a command beside it (`sandboxShotSpec`).
  - **A model of your own** is reached through `[container] model_addresses`
    (`"<agent>=<address>"`), in Read only too. Only the configuration is read:
    the container home, where the agent's own setting is, can be written by the
    agent, and no request takes an address.
  - **A direct network** (`recipe.network = "direct"`) is the engine's own, with
    the gateway for the API alone: no host is held back, and `other.now` is
    `any`. Read only and a task with `only_hosts` keep the gateway. Bubblewrap
    refuses it at the start (`errSandboxDirectBox`): it has no network to give
    but this machine's, where every service on the loopback answers.
  - **Bubblewrap** (`sandbox_bwrap.go`). The wrapper makes the scope as for any
    run and then execs `delta-agent sandbox-exec`, which clears the environment
    to the listed names and becomes `bwrap` through a link named after the
    agent. Inside, `sandbox-enter` starts the relay to the gateway's socket and
    becomes the agent. The root is empty but for the system's folders, the CLI,
    `[sandbox] tool_folders` (all read-only), the recipe's mounts and the
    agents' home; a mount that would show Delta Agent's state is refused.
    `ensureBox` starts such a box before the agent is typed and fails the start
    with the reason.
    Where AppArmor restricts user namespaces (Ubuntu), its profile for `bwrap`
    takes every capability from what runs inside, so a CLI's own sandbox never
    starts there. None is used (`sandboxCLIs`); a CLI taken out of that table
    would be refused there by `ensureBox` (`sandbox.AppArmorRestricts`).
    Closing the pane ends `bwrap` and, with its pid namespace, everything in it;
    the sweep of marked scopes stays as the net below. Only limits the machine
    holds are kept in the recipe (`heldLimits`). Such a run has a home of the sandbox, so whatever reads its logs or sign-in asks for the run's
    home (`runReadHome`, `host.forRun`), not the server's.
  - **Checks of a run with a recipe** run code its agent may have written, so
    they get that recipe too (`sandbox_check.go`, on a runner its namesake
    there), also after the project's switch or `[container]` changed:
    - its limits, its access to the workspace, and the task's Git folder
      read-only as the agent left it (`gitguard.TaskView`; nothing is taken
      from it or brought up to date). In Read only the workspace is read-only
      as well, since a check must not do what the agent could not; the artifact
      folder, temp and its home stay writable.
    - its hosts, with those a person opened during that run, through a gateway of
      the check's own (`sandbox.CheckPolicy`) without Delta Agent's API. Nobody is
      asked: another host is refused at once, and named below the check's
      output. A direct network stays direct.
    - a home for the task's checks (`<data dir>/task-homes/<task>/checks/home`),
      never the agent's, where a sign-in can be.
    - **Fails closed**: a check that cannot run so fails with the reason. That is
      the case for a run or Git folder that is gone, limits this machine no longer
      holds, a recipe from before agents had homes of their own, and a runner
      without `sandbox-check-1` or with `[container]` off.
  - **OpenCode's commands at a start** (its session, its default model) read the
    workspace, so they get the run's recipe, home and gateway as well
    (`runInRunSandbox`, `runInBox`).
  - **The switch is a person's**: an admin's, through a route of its own behind
    the human gate. No agent tool proposes it.
  - **The home.** No sandboxed task has the container home, which holds the
    sign-ins of all agents (`sandbox.Mounts` refuses it). A task has a home of its own
    (`<data dir>/task-homes/<task>/home`), as long as the task, so a retry
    resumes; deleting the task, retention and the sweep at boot remove it. It
    holds no other agent's sign-in. Codex and Antigravity CLI sign in from a
    folder per agent (`agent-signins/<agent>/default`) that is mounted only for
    that agent's tasks. Claude Code needs an API key Delta Agent holds, OpenCode a
    provider key it holds. A task without one, and a custom agent, have the home
    of their agent (`sandbox-homes/<agent>/home`), which only that agent's tasks
    see, and the recipe then says `shared: agent`. It stays when a task goes.
    Claude Code without a sign-in there does not start. Why, per CLI:
    `docs/notes/agent-homes.md`.
  - **An agent's own login command runs in that home only in a container or
    bubblewrap** (`agentHomeLogin`): tasks can leave hooks there.
  - **Everything that reads a run's home asks for that run's**
    (`host.forRun`, `o.runHome`, `transcript.Registry.At`), never
    `config.AgentReadHome` alone. The agent writes there, so paths go through
    `internal/homefs`, which opens them below that home only. A new reader that
    uses package `os` on such a path follows an agent's link.
  - **A retry whose home changed starts fresh** with the conversation so far in
    its brief (`resume_skipped: "other_home"`).
  - **The person's own instructions and skills** come along, as a read-only
    copy, only when an admin switched that on (`project.sandbox_personal`). Only
    the files `internal/taskhome/personal.go` lists, never a settings folder;
    links that lead out and files that can hold a sign-in are left out.
  - **Claude Code's warning about skipping permission checks** is accepted once
    for the server by an admin (`agent_notice`), behind the human gate. Runs in a
    fresh home then start without it. It counts for every mode.
  - **The folder question** of Claude, Codex and Antigravity CLI goes to a person
    once per project and agent (`folder_trust.go`). For Claude and Codex that
    holds only in the sandbox.
  - **Ranking** (`modeWithin`): Read only is below Ask first and Unattended,
    which rank the same, below Full auto. So an agent in Read only cannot start
    a task that writes. Without the switch `permissionWithin` ranks as before.
  - Outside the recipe: one-shot containers that belong to no run (model lists,
    probes) follow `[container]` and get no workspace. OpenCode runs the plugins of
    a folder it is asked about, so the model menu of a switched project does not
    ask it about that folder and names no default (`AgentModelsFor`).
  - **One OpenCode command at a time in a home** (`takeOpenCodeHome`): tasks can
    share it, and two that start at once break each other's server.
- **Container isolation.** With `[container] enabled = true` (not with
  `[agent_user]`) the run wrapper starts the agent with `docker|podman run`
  instead of a systemd scope (`container.go`): the workspace and git common
  dir mounted at their own paths (its `hooks` and `config` read-only, and
  `.git` itself held in place: read-only when it is a linked worktree's file), a
  container home (`<data dir>/container-home`) as `$HOME`, env by name only,
  `[task_scope]` memory limits, no capabilities. The image is the project's
  (`project.container_image_source`): its repository's
  devcontainer (`auto`, the default: its image, Dockerfile or Compose
  service, with its features) or an image it names, with the agent
  CLIs copied in from the built-in image, else the instance's default; a
  devcontainer's Dockerfile builds from a private copy of its context, its
  features are downloaded by the server (digest-checked, never run there)
  and installed by the engine's build, a base image whose registry has a
  stored registry login is pulled with it (`image_pull.go`), and
  run options in a definition are never used. The engine is exec'd through
  a link named after the agent, because herdr and the host detect an agent
  by the pane's foreground process name, and with the variables that choose
  the engine (`DOCKER_HOST`, `CONTAINER_HOST`, …) pinned to the server's
  (`container.EngineEnv`): a pane's own would run it on another engine, and
  as another user. Under a rootless Docker the agent is the container's root,
  so it gets `IS_SANDBOX=1` (Claude's Full auto) and, for a bubblewrap run,
  `CAP_SETFCAP` (`AgentIsRoot`). Transcripts are read from the
  container home (`config.AgentReadHome`), the image is built before the
  agent is typed, containers of ended runs are swept, and any failure fails
  the start. A run whose CLI sandboxes its commands with bubblewrap
  (`cliSandboxed`: Claude in Sandboxed, Codex in every mode but Full auto;
  never OpenCode or Antigravity CLI, and no run with a sandbox recipe) gets `internal/container/sandbox-seccomp.json` and an unmasked `/proc` so
  that sandbox runs inside the container, and a probe container must pass
  before the agent is typed; every other run keeps the engine's
  defaults. On the `full` and `allowlist` networks each run gets a gateway
  (`container_gateway.go`, `internal/egress`): an HTTP server on a Unix
  socket in `<data dir>/container/gw/<run>/`, a folder mounted at
  `/run/platform`, which a socat relay on the container's loopback reaches
  as `DELTA_AGENT_URL=http://127.0.0.1:28789`. An engine that runs containers
  in a VM (off Linux always; Docker Desktop for Linux by its kernel) takes
  the relay transport instead (`container.Transport`): the gateway
  listens on a TCP port on `127.0.0.1` and a relay container
  `platform-gw-<run>` serves the socket in a volume of that name, forwarding
  through `host.docker.internal`/`host.containers.internal`. It serves the
  API with that task's run token only (`api.Server.ContainerHandler`); on
  `allowlist` the container runs with `--network none` and the gateway is
  also its HTTP proxy, connecting only to the agent's model API and
  `[container] allow`, never to this machine's own addresses. Gateways are
  reopened for live runs at boot and removed once the run ends. A container
  on `full` that would reach Delta Agent's own listener while it takes no token
  (a VM engine, or a non-loopback `addr`) is refused (`refuseOpenListener`).
  `delta-agent container login` signs an agent in, and `delta-agent doctor`
  probes isolation, the gateway and the allowlist from inside a container.
  A Claude account whose API key Delta Agent holds needs no container login.
- **Claude Code's own sign-in.** An account signs in where its runs are: its
  config directory on the host and on a runner, and in a container or as the
  agent user the home's `~/.claude`, or for an added account its own
  `<home>/.claude-accounts/<id>` once `delta-agent container login claude
  --account` or `delta-agent agent-user login --account` made it
  (`claude_home_accounts.go`). The folder's `projects` links to the home's, so
  sessions stay resumable. Without that folder an added account uses the home's
  sign-in, except when it has no config directory or its stored token was
  removed: then the start fails and names the command.
- **Claude plan usage** comes only from Claude Code: a run's status line
  (`claude_run_usage.go`), the stream of an Agent chat or of a run over
  structured messages (`claudeBridged.noted`), or Claude Code's own
  `/usage` once a run that reported nothing rests (`claude_usage_ask.go`). Never
  send Anthropic a usage, profile or reset request, name Claude Code's user
  agent, or read its session token for one ([why](notes/claude-sign-in-policy.md);
  `TestNoDirectClaudeUsageRequests`). The server asks no runner about Claude and
  sends it no sign-in for usage. A reading belongs to a machine and a sign-in.
  A sandbox home can be signed in to another account, so its run is stored under
  the identity in that home, and `/usage` is not asked for it.
  Use only rises within a window, so one older than 15 minutes counts only for
  windows that were used up and have not reset (`trustedProvider`).
- **Held sign-ins.** Delta Agent can hold an Anthropic API key for a Claude
  account (sealed, write-only; `agent_logins.go`) and give it to every run of
  that account in every runtime, by name only: `DELTA_AGENT_CLAUDE_API_KEY`
  printed by an `apiKeyHelper` merged into the run's `--settings`
  (`withClaudeSettings`). It reaches the pane through
  `workspace.create`'s env, the container through `DELTA_AGENT_AGENT_ENV`, the
  agent user through its keep list; `seedClaudeOnboarding` marks the run's
  `.claude.json` onboarded. A held sign-in that cannot be opened fails the
  start, never falls back to the runtime's own files, and every held value
  is in the run's masker. An account with a held key has no plan usage. Several
  accounts may share one directory (migration 0090). An added account may have
  an empty `config_dir`: it starts without `CLAUDE_CONFIG_DIR` (as Default does)
  and only with its held key, never reading `~/.claude`; without one the start
  fails clearly. `SetClaudeAccountFolder` gives it a folder once, and its tasks
  adopt that folder with their conversations at their next start
  (`adoptClaudeFolder`).
- **Stored setup tokens end.** No token from `claude setup-token` is taken
  ([why](notes/claude-sign-in-policy.md)); build nothing new on them. One that an
  older version stored serves its account's runs as `CLAUDE_CODE_OAUTH_TOKEN`
  for 30 days after the first boot, then `claudeTokenPass` deletes it
  (`claude_token_retirement.go`). Account and tasks stay. A runner gets it
  only when it is marked `own_machine`.
  Codex, OpenCode and Antigravity CLI's own sign-in
  stay per runtime; Delta Agent holds no Antigravity CLI credential. Its host
  sign-in is probed with `agy login --status` (for Settings sign-ins and
  doctor), while its container and agent-user sign-in is not checked
  (`container.SignedIn` returns unknown), so setup and doctor leave that
  check out there. Delta Agent can
  hold a Mistral or Gemini API key for OpenCode
  (`opencode_providers.go`), which every OpenCode run gets as
  `MISTRAL_API_KEY` or `GOOGLE_GENERATIVE_AI_API_KEY`. OpenCode prefers a
  credential it stores itself, so a task on a `mistral/…` or `google/…`
  model fails to start where it has one while Delta Agent holds that key, and
  runs on OpenCode's own sign-in while it holds none.
- **Another subscription's model.** A Claude or Codex task on an
  `opencode-go/<model>` model signs in with the OpenCode Go key Delta Agent
  holds (kind `opencode`, account `opencode-go`; `agent_providers.go`) and
  with nothing of its own agent: Claude gets Go's Anthropic URL and the key
  as `ANTHROPIC_AUTH_TOKEN`, with `CLAUDE_CODE_OAUTH_TOKEN` and
  `ANTHROPIC_API_KEY` blanked and an empty `apiKeyHelper`, because Claude
  Code sends any Anthropic key beside the token; Codex gets Go as a provider
  on its command line and the key in the variable it names. Without a held
  key the start fails. `agents.other_models` (off by default) decides only what
  is offered: the menus, the account lists and automatic choice. A start never
  reads it, so work that already names such a model keeps running while the key
  is held. Its plan holds and billing name the plan that pays
  for the task's model (`planAccount`: OpenCode Go, Mistral, Google Gemini,
  ChatGPT or a Claude account, never another provider's plan); its Claude
  account still picks the config directory and project policy. Claude Code
  on a Go model logs the bare model id, so its calls and exit record are
  priced from models.dev's `opencode-go` entries (`RunRef.PricingProvider`,
  sent to a remote runner too); Codex prices its Go rollout the same way. A
  Claude plan never runs outside Claude Code, and Delta Agent proxies no plan to
  another client.
- **Model families.** A task's `agent_model` may be a family instead of a
  version. A run that starts a new agent session takes the family's newest
  version its account and machine offer; the CLI never sees the family
  ([Model families](#model-families)).
- **Claude Agent.** An OpenCode task on a `claude-agent/<model>` model runs
  on a Claude account (`runsOnClaudeAccount`): OpenCode's Claude Agent
  provider starts the runtime's own Claude Code with the pane's environment,
  so the run gets the account's `CLAUDE_CONFIG_DIR` as a Claude run does, and
  a held API key as `ANTHROPIC_API_KEY` (`runClaudeAgentLogin`), and its plan holds and billing
  are that account's (`planAccount`). An OpenCode with no Claude Agent
  connection lists no such model, so the start fails rather than run on another
  sign-in. Tool calls stay OpenCode's: Claude Code calls only the tools
  OpenCode lends it, under the task's OpenCode permission rules.
- **Lost agent server.** An OpenCode TUI whose `opencode serve` died shows
  "Connection lost" forever and never exits. The 20 s sweep finds the TUI via
  `pane.process_info`, watches its server among `/proc/<pid>/task/*/children`,
  and ends the run `failed`/`agent_server_lost` 30 s after a seen server goes
  missing, or after 3 min of that notice when no server was ever seen
  (`agent_server.go`). A live server always wins; a killed build or PTY
  daemon changes nothing. A runner's run is watched the same way: the
  runner reads its own `/proc` (`agent/server`).
- **Held at memory_high.** The kernel never OOM-kills at `memory.high`: a
  runaway run whose swap is full only sleeps there, for hours. The same sweep
  reads each live run's scope (`memory_held.go`): over `memory.high`
  at every look for a minute, throttled between each two and waiting for
  memory at least 10% of the time (`memory.pressure`), it writes `max` to the
  scope's `memory.high`. The run then goes on, or reaches `memory.max`, where
  the kernel ends a child before the agent. `memory.held` and `memory.killed`
  on the timeline, each with a status line, say so. Delta Agent never signals a
  process for this, and lifts nothing but a run's own `delta-agent-task-*.scope`
  (a systemd scope, or a cgroup of Delta Agent's own) and the task slice.
  A runner reads and lifts for its runs (`scope/memory`).
- **Held at the slice's memory_high.** A slice limit holds runs the same
  way, and lifting a run's own limit frees nothing then. The sweep also reads
  the slice of each machine whose runs it found in it (the parent of their
  scopes; `taskslice.go`): over its `memory.high` at every look for a minute,
  throttled by its own limit between each two (`memory.events.local`, not its
  scopes') and waiting for memory at least 10% of the time, it is lifted with
  `systemctl --user set-property --runtime <slice> MemoryHigh=infinity`
  (through the host operations, so a runner's too). Every run stays bounded
  by its own `memory_max`; the next run that starts on that machine sets the
  limit again. Each running task there gets `memory.slice_held` and a status
  line; one in review asked for nothing and gets neither. A slice
  `memory.high` Delta Agent did not set is lifted the same way.
- **Ended runs' scopes.** Nothing a run started outlives it: 45 s
  after a run ended, what is left in its `delta-agent-task-*.scope` (a process
  that detached from the pane, a dev server included) gets SIGTERM and then
  the scope's `cgroup.kill`, and `run.leftovers` and a status line say what it
  was (`scope_leftovers.go`; on a runner through `scope/end`). A pass after
  each sweep lists the scopes, so a new way for a run to end needs nothing.
  Keep its two guards: a scope is ended only with its mark in this data
  directory (`ownsScope`; a server on a copy of the database must not end the
  original's runs), and never while this server, the runner or the terminal
  runtime runs in it.
- **Agent user.** With `[agent_user] name` set the same wrapper starts the
  agent through `sudo -n -u <agent>` (a rule `delta-agent agent-user setup`
  installs), after granting that account ACLs on the workspace and git dir
  only; the server reads its transcripts through a bindfs view of its home
  (`home_view`). Any failure fails the start, never falls back to the
  operator. Project checks run as that account too, through the same rule
  (`checkagent.go`); the server cannot signal its processes, so a check is
  stopped by running `kill` as the account, or, in a check scope, by the
  scope's `cgroup.kill`, which reaches them whatever their uid. The data dir and its top-level
  entries are kept owner-only.
  Only that account can raise its processes' `oom_score_adj`, so the wrapper
  starts the `.oomwatch` keeper as the agent user too (`sudo -n -u <agent> --
  /bin/sh -s`, script on stdin, still outside the scope); it keeps sudo's
  child, the agent, at 0 and raises the agent's children to 500.
- **The host's git in a task's folder.** Every git call on a checkout goes
  through `internal/gitguard`. The repository of a worktree Delta Agent made,
  and of each folder a container or the agent user gets, is recorded in
  `<data dir>/git-guard`; a folder whose `.git` leads elsewhere is refused
  (`ErrRepositoryChanged`, API code `repository_changed`), for git and for the
  next run. In a folder an isolated agent had, git is told the repository
  instead of looking for it, runs no fsmonitor and no automatic cleanup, and
  runs no hook but Git LFS's own, from a copy of the checked text in
  `git-guard/hooks`; any other is left out with a warning in the log. The
  repository's configuration counts only when it names nothing to run
  (`harmlessKeys`), or was there before the first agent and names no file an
  agent can change (`agentFile`). A container gets the same rules as the agent
  user. Its read-only mount of `config` is no boundary: `git config` or
  `git push -u` on the host renames a new file over it, the kernel then drops
  the mount, and the container can write the file. So a start accepts nothing
  that was added since the first one. `DropBranchConfig` writes the file in
  place for that reason. A mount cannot be restored in a running container, and
  the Git a person runs trusts the file, so the sweep tells them
  (`git_look.go`): `Store.Started` records the inode and birth time of what the
  container mounts read-only, `Store.Look` compares them and runs the same check
  of the configuration. What it finds is a warning on the task, and once per run
  an event (`git.config_writable`, `git.config_program`,
  `git.repository_moved`) with a status line. An ended run is looked at until
  nothing is left to warn about; a server that restarts looks at live runs only.
  A run in the project sandbox has no file of the repository mounted, so only
  the check of the configuration applies to it, with or without `[container]`.
  The agent can change a file between the check and git reading it, so git
  never opens the repository's own `config`: `GIT_COMMON_DIR` names a folder in
  `git-guard/common` with the checked settings as its `config` and links to the
  repository's data (`common.go`). A command that is there to write
  configuration is refused, because that copy would take the change;
  `DropBranchConfig` and `InheritConfig` do by hand what `branch -D` and
  `worktree add` do besides their work. A program the person configured
  themselves still runs, whatever files of the work tree it goes on to run.
  Git follows links to most of what it writes (a branch's log, the index,
  `packed-refs`, the folders of `objects`, `info` and `lfs`), and the agent can
  put one there at any time. So that git and all it starts can change files
  only in the repository, its checkout, a folder that the command names and
  `git-guard/tmp` (its `TMPDIR`): Landlock sees to it, set by
  `internal/confine`, which starts this binary again to limit itself and become
  git. The rest of `git-guard` is not among them, since a link could lead to the
  checked configuration too. Credential helpers, ssh and GnuPG write in the home
  folder: a process outside the limit runs those for git, by the names in the
  audited settings. Without Landlock (macOS, Linux before 5.19) the Git folder is
  searched for links that lead out of it before each command (`searchLinks`); an
  agent that puts one there while git runs is not stopped there. Landlock does
  not cover a file's mode, so `core.sharedRepository` is not passed on.
  A `.git` that is not the recorded one is refused wherever an agent could have
  put it there, also while a run or the server starts. Deleting the record
  named in the error accepts the folder as it is. Nowhere does git enter a
  nested repository: a submodule on another commit counts as a change,
  uncommitted files inside one do not, and `TreeState` calls no checkout with
  a submodule in it clean. Without isolation the agent is the operator and the
  repository's configuration applies as it is. Worktrees and live folders from
  before the records are taken over at start.
- **A Git folder per task.** A run whose recipe has one (`OwnGit`) works in
  `<data dir>/git-tasks/<task>/git`, on the runner when it runs there
  (`internal/gitguard`: `TaskRepo`, `Take`, `Offer`, `Release`; the calls are in
  `task_commits.go`).
  - **What is in it.** Its own refs (the task's branch, the target branch and
    its subtasks'), index, config (the repository's, without credentials and
    programs) and objects. The repository's objects are mounted read-only under `borrowed/`
    and named in `objects/info/alternates`. The workspace's `.git` is read-only
    and leads there; where it is a folder, the task's folder is mounted over it.
  - **The folder is the agent's.** The host never runs git in it: `gitguard`
    refuses, and its config and hooks are never read. Files are read through
    `os.Root`, no link leads out, and objects are copied into a repository of
    the host's that only then fetches the branch, with `fetch.fsckObjects` and
    no tags. An object that is not there or broken fails the take.
  - **When.** After each turn, when a run ends, and before the diff, merge,
    push, request, move, done, cleanup, deletion, a retry and a subtask's start
    from the branch. The sweep (`sweepTaskGits`, at start and every 5 minutes)
    takes what a crash left. Before a follow-up the agent's branch gets what the
    repository's got.
  - **Fast-forward only.** The branch moves by compare-and-swap, with the host's
    index, so a person's staged files stay staged. A commit that does not fit
    (`rewritten`, `diverged`, `elsewhere`: on another branch, `in_use`: the
    branch is checked out in another place) is kept at
    `refs/delta-agent/kept/<task>/<commit>` and told once (`commits.aside` and a
    line in the conversation). `settledCommits` then refuses merge, push,
    request, move and every automatic done until a person settled it; a
    person's own done goes through.
  - **Settling a kept commit** (`kept_commits.go`, `gitguard/kept.go`; on a
    runner with `git-kept-1`) is a human gate, and refused while the agent is at
    work. The person names the commit, the branch and its tip as they saw them;
    if one moved, `ErrKeptMoved` and nothing changes. Using it moves the task's
    branch, and no other, by the same compare-and-swap, and leaves the files;
    never a protected branch or one checked out elsewhere. Dropping it deletes
    the ref. The agent's folder follows at the next `Offer` (`taskState.Given`,
    or `Rejoin` after a commit beside the branch), so the next turn does not keep
    the same commit again. Nothing is pushed or forced.
  - **Kept refs are never cleaned up**, by retention neither: no person has
    looked at them. They outlive the folder, the done and the task; a person
    settles them on the task page, or with git once the task is deleted.
  - **Borrowed objects stay.** `refs/delta-agent/tasks/<task>/` names what the
    folder builds on, so `git gc` keeps it. Done, cleanup, deletion and
    retention take once more and remove the folder and these refs; a folder
    whose commits cannot be taken stays, and the sweep tries again. Only a
    forced cleanup gives them up.
  - **Refused** (`ErrUnsupported`): bare, a partial clone, an unfinished merge,
    rebase, cherry-pick or revert, and alternates that lead to no Git folder.
    A folder without Git gets no Git mount.
  - **Partial clones** (`partial.go`) are not completed by the host: Git has no
    limit on the size of a fetch, every move of the target would need another
    one with the operator's sign-in, and it fills a clone that was kept small on
    purpose. The refusal has the command for a person. A
    `remote.*.partialclonefilter` that is left alone keeps a clone partial, so it
    counts too. A submodule that is a partial clone is not detected: what it
    lacks cannot be read.
  - **No commits in submodules** (`submodules.go`). The checkout's `modules`
    folder is mounted read-only, and an empty one wherever Git would make a new
    repository. Otherwise an agent that initialises a submodule (a new worktree
    has none) commits where nobody takes it, and leaves a `.git` file that makes
    `git add` fail in the checkout on the host. Support would need the commits
    taken into the submodule's repository of every checkout, a push to its own
    remote before the parent's, and Git in nested repositories. The agent is told
    in its context (`sandboxSubmoduleSection`). One that it clones by hand, or
    whose `.git` is a folder in the workspace, stays writable; commits there are
    not taken.
  - **Branches of subtasks.** The folder also gets the branch `x` of each of the
    task's own subtasks (same project, machine and repository, with a worktree
    of its own) as `refs/remotes/x`, so `git diff x` and `git merge x` work
    (`OfferSubtasks` in `subtaskrefs.go`, `subtask_branches.go`).
    - *When:* at a start and before each follow-up, after the subtasks' own
      commits came in. A deleted branch goes away.
    - *Never back:* a take reads only `refs/heads` and HEAD, so what the agent
      does to these refs stays in its folder, and the next offer puts them
      right. HEAD on a subtask's commit is not a commit kept apart. A merge is
      on the task's own branch and comes in like any commit.
    - *Name clashes:* the agent's own branch or tag `x` wins, and `remotes/x`
      still names the subtask's. A ref of the agent's own in `refs/remotes`, or
      one it moved to a commit that the repository lacks, is left alone. The
      task's own branch and the target are not offered twice.
    - *Limit:* `MaxSubtaskBranches` (32), those not done first, then the ones
      that changed last. The outcome a parent gets (`branchNotes`) names the
      branch and its commit, or says why it is not there: over the limit,
      another machine or repository, or a runner without `git-task-subtasks-1`.
    - *Objects:* `refs/delta-agent/tasks/<task>/subtasks/` holds the offered
      commits until the folder goes.
- **Context snapshot.** Skills, memories, rubric and any
  [kept instructions](#archived-named-agents) are rendered once into
  `task.context` (16 KiB cap) and stored; later library edits cannot rewrite
  history. The user brief stays in `task.prompt`. The agent's own sections
  come first and Delta Agent's after them, so the cap trims Delta Agent's text
  before the agent's memories (`context_fit.go`). A task created with the
  Delta Agent core (the request, its kept settings' `platform_core`, or
  `[agents] platform_core`) has the replies guide (short chapters and a
  summary of at most 10 lines; visuals preferred, rendered as Markdown and
  Mermaid), the reply-block protocols and API pointer rendered once into
  `task.platform_core` beside its context
  (`platform_core.go`): Claude gets that file with
  `--append-system-prompt-file`, Codex gets the text inline with
  `-c developer_instructions=<text>`, and OpenCode names the file in
  `instructions` in `OPENCODE_CONFIG_CONTENT` (the file is written into the
  working directory before the agent is typed; a failed write fails the
  start). Custom agents and Antigravity CLI get it at the head of the brief;
  without the core, the replies guide stays in the context.
- **Context ceiling.** No Claude, Codex or OpenCode run goes without a
  compaction window (`compactionWindow`): `task.autocompact_tokens`, else
  `[agents] autocompact_tokens` (default 280000), never above
  `config.MaxAutocompactTokens` (300000), so the agent compacts before its
  context reaches 300k. Kept settings may carry a window
  (`autocompact_tokens`). Claude gets `--autocompact` and
  `CLAUDE_CODE_AUTO_COMPACT_WINDOW` (compacting ~32k below it), Codex
  `model_auto_compact_token_limit` at 90%, OpenCode the window as its
  model's `limit.input` in `OPENCODE_CONFIG_CONTENT` (compacting at 85%), which
  is why every OpenCode run is `--standalone`. The window is applied at
  launch, so a resumed run and an older task get it too. Claude's own
  "auto-compact off" setting still switches compaction off. Antigravity CLI
  gets no compaction window; its transcript has no compaction records, though
  its calls' context figures are read.
- **Runtime backend.** `[runtime] backend = "herdr"` drives an external herdr
  session; a new config.toml gets `"direct"` on Linux and macOS (`config.FreshBackend`),
  while a file without the key keeps meaning herdr, so never change that
  default. `[herdr] protocol` is the oldest protocol accepted: a newer herdr is
  used and doctor warns, an older or missing one is named as
  `HerdrHealth.problem` with the switch to the host (`runtime_problem.go`).
  `"direct"` drives `delta-agent host`, a detached
  process of the same binary that speaks herdr's protocol-22 subset on
  `<data dir>/host.sock`, so `internal/herdr` and the orchestrator are
  unchanged. `serve` starts it on demand (in its own `deltaagent.slice` scope
  when task scopes are on) and never stops it; agents outlive server
  restarts either way. The backend can also change live from Settings while
  no task is active, starting or holds a queue reservation: `settings.go`
  prepares the new client, `runtime_switch.go` moves the instance lock and
  swaps `o.h`, and a runtime generation keeps the old reconcile from
  attaching. Runs record their session (`platform/host` for the host), and
  reconcile never attaches a run of another runtime.
- **Stale terminal host.** A running host keeps the binary it started from;
  `serve` never replaces it. Its `ping` reports its build (`internal/buildid`:
  executable hash, mtime, start), and `Health` compares it with the server's
  (`host_build.go`), so the rail footer, Settings and `delta-agent doctor` say
  when it runs older code. The sweep retires an older host only while it has
  no workspace at all, through `host.retire`, which the host itself refuses
  while any workspace exists; starts are held meanwhile and a fresh host is
  started. Once another host answers, whether after this or a manual
  `host stop`, the API runs the health checks again (`health_checks.go`).
- **Login service.** `delta-agent service install` writes a systemd user
  service (Linux) or a launchd agent (macOS) that runs `delta-agent serve
  --config …` at login, with the installing shell's `PATH`, locale and XDG
  folders, and its output appended to `<data dir>/server.log`. Stopping it
  must never end an agent: the unit stops only its main process
  (`KillMode=process`, `OOMPolicy=continue`, in `deltaagent.slice`) and the
  plist sets `AbandonProcessGroup`; the host runs in a scope of its own and
  herdr in a session of its own. Both wait `ShutdownGrace` + 30 s for the
  drain. A server running outside the service holds the database, so the
  service is started beside it only after `--replace` stopped it. A file
  without `serviceMarker` is someone else's and is never changed.
  `scripts/server.sh` goes through the service when it serves the same config.
- **herdr is external and never owned.** Control connections are single-use;
  one dedicated connection carries events; at most 8 control connections are
  open at once. The client reconnects with backoff and the server reconciles on
  boot. Never stop the herdr server as part of app lifecycle.
- **Remote access.** `[server] public_url` is the switch: its host and
  origin are allowed, notification links use it, and `serve` refuses to
  start without a token while it is set or any listener is beyond loopback
  (`config.ServerConfig.CheckExposure`). HTTPS is a proxy's or Delta Agent's
  own (`[server] tls = "acme"|"files"`, `internal/servetls`) on
  `https_addr`, beside the plain `addr` agents and scripts keep using.
  `delta-agent token new` stores only the token's SHA-256 and prints a
  `#token=` sign-in link, `delta-agent token url` one without changing anything;
  `delta-agent config set` edits config.toml in place.
  The container image (`Dockerfile`, `deploy/`; published for each version
  tag by `.github/workflows/release.yml`) runs the direct backend;
  its entrypoint writes the listener keys from the environment.
- **SSE is notification-only.** Frames carry a type plus ids/seq, with no
  replay log; a reconnect emits `resync` and the UI refetches from zero.
- **SQLite is the system of record.** One connection serialises writes; WAL
  stays on for external readers. Migrations are additive and numbered; an
  existing database is copied to the backup dir before one is applied (the
  newest `migration_backups`, default 1), and a build refuses a database that
  records a migration it does not embed. Backups are compressed `.db.zst`
  archives without the FTS tables, which restore and `OpenContext` rebuild;
  the scheduled daily backup runs on a second read-only connection so the
  single store connection stays free.

## Archived named agents

Work had agents of its own, named agents (`agent_profile`, *profiles* in the
API). Migration 0118 archived them all; agents belong to
[Agent mode](#private-agent-turns). The rows stay for history: old tasks,
bake-offs and Insights still name theirs.

**The upgrade is one transaction** (`archiveNamedAgents` in
`internal/store/named_agents.go`, a Go step of the migration): it copies the
settings to what used an agent, clears issue assignees with an
`issue.agent_unassigned` event that names the agent, closes project setups that
still waited, and archives last. An interrupted upgrade leaves nothing half
done, and a second start finds nothing to do.

**Kept settings** (`model.KeptSettings`) are what an agent gave: role,
instructions, agent kind, model, effort, account, folder, worktree, permission
mode, rubric, context settings and the ids of its skills and own memories. They
are copied raw, so a model family stays a family.

- A schedule or trigger keeps them in `kept_settings`; a task it starts carries
  them in `context_inputs.kept` and no `profile_id`. `keptProfile` puts them
  where the agent stood: request → template → kept → project or default.
- An existing task with an archived agent keeps its stored context, kind,
  account, model and mode. A start, retry, follow-up or edit reads what it needs
  through `taskKept`, which never fails because the agent is archived; an agent
  that is gone or of another project counts as none.
- They can be read and removed (`drop_kept_settings`), never edited.

**Permissions never widen.** The stored permission mode is not resolved again.
Taking the mode off an automation (`permission_mode: ""`) resolves template →
kept → project, as before the upgrade.

**Paused, not guessed.** A schedule or task trigger whose agent was already
archived, no longer existed or belonged to another project was refused before the
upgrade, and is switched off with `paused_reason` (`agent_archived`,
`agent_missing`, `agent_other_project`). It does not run, by hand either,
until a person switches it on, which clears the reason; a run token cannot.

**New work with an agent is refused** with what to use instead
(`namedAgentsArchivedMsg`): a non-empty `profile_id` on a task, issue start,
schedule, trigger or bake-off, a named agent as an issue's assignee, a subtask
block naming a handle, and creating or changing a profile. Reads and filters by `profile_id` stay.

**Text behind the human gate** (`library_gate.go`) stays there: a skill or
memory that kept settings name reaches later runs unasked, also after a person
moved an agent's memory to the project or a repository.

## Model families

`agent_model` is an id, a CLI alias or a family, stored as `<family>,newest`
(`claude-opus,newest`, `opencode-go/glm,newest`; no model id holds a comma).
Ids and aliases go to the CLI as they are. A family is resolved when a run
starts, never when the task is created or queued: `resolveRunModel` takes the
newest version that the task's kind and account offer on the machine it runs
on, and stores the exact id on the run (`run.agent_model`, with the family in
`run.agent_model_choice`). Usage, prices, Insights and the timeline's `model`
use exact ids. `refuseUnresolvedModel` guards every path to a CLI.
`ResolveModel` does the same for a caller without a task.

- **Resume.** A resumed session keeps the version it ran with. Every new
  session resolves again: a first start, a retry that cannot resume, the fresh
  start after a failed resume, a switch, a move, and a choice changed since the
  last run. So a retry after a failure may run a newer version than the failed
  attempt did.
- **No version.** The start fails and names the family; it never becomes
  another family or the CLI's default. The same holds when the newest version
  does not take the task's effort, and for a runner too old to say what it
  offers.
- **Claude** has no command that lists its models. The catalogue's versions
  (`internal/modelcatalog`) are narrowed by `availableModels` in the account's,
  project's and managed settings and by the managed `deniedModels`. A limit an
  organisation sets on Anthropic's servers is in no file, so such a version
  still fails in the CLI: pin another one. An account may offer a version the
  catalogue does not know yet: the family stays on the newest known one until a
  release adds it, and the new one can be typed as an exact id where the
  model is free text (the API, the CLI, a `model:` line).
- **Codex** families come from the agents' own model list. Where only the
  operator's list can be read, its models are offered as pins, without
  families.
- **OpenCode and Antigravity CLI** lists are up to 5 minutes old. A model whose
  family is not certain (Antigravity's Gemini models, previews, dated ids,
  `-fast` variants, `claude-agent/…` aliases) is offered by its id only.

## Subscription and model preferences

A person orders the subscriptions and model families they prefer and blocks
those that must not be used (`model_preference`, Settings → Subscriptions and
models). The settings are personal: they never change what another member of a
project gets. `EffectivePreferences(ctx, owner, projectID, agentID)` is the one
reading of them; its `Check` answers for one subscription and model and
`Usable` for several candidates, both without the database.

| | Rule |
| --- | --- |
| Scopes | Everywhere, then a project, then an agent of Agent mode (`thread_agent`), from wide to narrow |
| Order | The narrowest scope that sets a list wins, separately for subscriptions and for families. An empty list counts as set: no order |
| Blocks | Add up over the scopes. A narrower scope can add one and never lift one, and a block wins over any order |
| On top | `[agents] allowed` and the project's policy, checked first |
| Subscription | Named as `UsagePlan`: the one that pays, whichever platform runs it |
| Family | The catalogue's key, so a block covers every platform, provider prefix, `claude-agent/…` and an alias such as `opus` |
| Version | The exact id without provider prefix or a suffix such as `[1m]`; also for a model of no known family |
| Newest | A family means its newest version that is not blocked; with every version blocked it is unavailable |
| Not known | The CLI's own default, and an alias with a blocked version, are refused (`model_unknown`) while a block could apply to what they would run |
| Nothing left | A `*PreferenceError` with a `PreferenceRefusal` per candidate: its reason, the block and its scope. Never another choice |

Entries are names, not keys. One for a removed account, project or agent
matches nothing, and never makes the settings unreadable. A person's rows go
with their account, an agent's rows with the agent.

**Whose settings.** The person the work runs for (`taskOwner`). Without user
accounts everything is the operator's. With accounts, work of no account (the
operator token's, a schedule's or trigger's tasks) follows nobody's settings.

**Where a block is enforced, and where it is only shown:**

| Choice | A block |
| --- | --- |
| `ResolveModel` with `Preferences` set (a choice without the person) | Refuses, and passes over blocked versions |
| A subtask block's `model:`, and what a run token names on tasks, bake-offs, templates, schedules and triggers | Refuses with `blocked_by_preferences`. A named family with a blocked version is stored as the newest version left; where the machine is not known yet or the choice is stored for later runs, it is refused |
| What an agent leaves out: its own subscription, the parent's model, a template's, kept settings' or an account's default | Passes: a person chose it |
| A pick by hand in Work | Starts. The pickers mark it and show a notice |
| Stored tasks, schedules, templates and triggers, a retry, a resume | Keep working: a run never checks blocks |
| Agent chat (message, report, schedule run) | Refuses at admission, for a block everywhere or on the thread's agent, also one made after the choice. Its picker leaves blocked choices out. A due schedule is skipped (`subscription_blocked`, `model_blocked`) |

The order counts in [Choosing a model](#choosing-a-model), and for a chat only
when nobody chose and a block rules out the usual default ([What a chat runs
on](#what-a-chat-runs-on)). A block covers the model a task is started with,
not a model the CLI picks itself, such as for its own subagents.

## Choosing a model

A task created with `choose` says how hard the work is and why; the server
chooses the subscription, model and effort (`settleChoice`). Every other task,
subtask blocks included, keeps its own rules. The choice itself is
`chooseModel`, which reads a snapshot only: no clock, database or network.

In one sentence: of what can and may run, it takes what suits the work,
passes over a subscription that is almost used up, and then follows the
person's families, their subscriptions and the most room.

1. **What can and may run.** Every version the agents on the task's machine
   offer, where the agent is installed, turned on and signed in; without what
   the project's policy, a block (`Usable`) or a spend limit rules out.
2. **What suits the work** (`difficultyFits`):

   | | Effort | Claude | ChatGPT | OpenCode Go | Antigravity |
   | --- | --- | --- | --- | --- | --- |
   | Small | medium | Haiku | Luna | the flash lines | – |
   | Normal | medium | Sonnet | Sol; else Terra at high | GLM, Kimi Pro, DeepSeek Pro, Qwen Max, MiniMax M at high | Hydrogen, Helium |
   | Hard | high | Opus; else Sonnet at xhigh | Sol | else the same, without MiniMax and with Kimi, at max | Neon, Carbon, Argon |
   | Very hard | high | Fable; else Opus at xhigh | Astra; else Sol at xhigh | else GLM, Kimi, Kimi Pro at max | else Neon, Carbon, Argon at max |

   "Else" is a step down that is taken only after the person's orders. A
   costlier line than the work asks for counts only when no suitable one may
   run at all, never because one is used up. An effort a version does not take
   is lowered to one it does.
3. **How much room.** From best to worst: room, close to a limit
   (`closeToLimit`, 20% left), unknown or stale usage, room that the open tasks
   are expected to use, an API key, extra usage. A used-up subscription is
   out.
4. **The person's orders**: families, then subscriptions. After those the
   suitability step, then the most room.

**Room** is the tightest limit that applies to the model. Which windows apply
is one rule (`limits.Provider.WindowsForModel`, called through `windowsFor`),
the same for the choice, the queue, the start check, a pool's runners, the
switch options and [Agent chat](#what-a-chat-runs-on), so what is chosen is not held at once: every window of the
plan, a window of a group or line of models only for that group or line. In
doubt a window counts: for a task without a model, a model whose line is not
in the catalogue, and a window whose line is not. Each task that runs
or waits to start on the subscription takes an estimate off (10% of a short
window, 2% of a longer one). A window that resets within the hour weighs less.
The estimate alone never refuses: a subscription is used up when its reading
says so, or when it is close to its limit and the open tasks take the rest.
Work counts per machine, except on added Claude accounts, which sign in the
same everywhere.

**Money.** An API key is a candidate only in a project with a monthly limit,
extra usage only where the project allows it. Billing that was never set
counts as a subscription.

**Named by the person** (`choose.named`) is not weighed: a used-up
subscription they name gets the task, and the queue holds it. Something
blocked is refused with the reason. The rest is chosen around it. A model's name
is read in one place (`namedOptions`), as people write it, against what the
agents there offer: one version, else a family. What fits several families or
none is refused with the possible names, never guessed.

**At the same moment.** Reading the open work, choosing and reserving are one
step under `choices.mu`, and so are storing the task and dropping its
reservation. The usage, menus and sign-ins are read before it, without a lock.

**Nothing left.** A `*ChoiceError` with the used-up subscriptions and the
first reset (`no_headroom`), or `no_suitable_model`; no task is made. The
choice is never made again: a task that meets a full plan later is held as any
other. `task.choice` keeps it with its figures, and is not shown once the task
runs on something else. It never says that a preference or a block was behind
it, since everyone in the project reads it.

Not seen: a sign-in that an agent has only through an environment variable
counts as signed out while its usage is unknown.

## After a usage limit

`Task.usage_limited` is a hint: a plan reading or words on a screen set it, also
on a task that still works. `limitStop` (`limit_stop.go`) is the fact, and what
Agent mode shows and tells an agent. It is worked out on each read and stored
nowhere:

- **A queued task** has it while its hold says `usage_exhausted`.
- **Any other** has it in `review`, `failed` or `needs_input`, when the last thing
  in the conversation of its latest run is an error marked `usage_limit`
  (`model.ErrorUsageLimit`). A next message, run or switch ends it.

Only these write that mark. Text of a model never does:

| Agent | What says that the limit ended the turn |
| --- | --- |
| Claude Code | The log's API error record: `rate_limit`, with the plan's limit named or a rejected plan window. A passing 429 is none |
| Codex | `codex_error_info` `usage_limit_exceeded` on the end of the turn |
| OpenCode | The error's type is a plan limit, or it says that the usage limit was reached. A passing rate limit or an empty balance is none |
| Antigravity CLI | Its log says nothing. A turn that ended without a reply, or stands at the CLI's quota menu, while a trusted reading made after it has the task's models used up (`noteSilentLimit`) |
| Any, at its start | The CLI ended with its limit message on the screen of a new session (`noteLimitAtStart`). A resumed one draws old text again and proves nothing |

A task in `needs_input` counts only when it waits for a person in no other way: a
permission request, a question, a secret and a spend pause are never a limit.
The window and the reset come from the plan's reading, else from Claude Code's
message, else they are unknown. After the reset the stop says `reset`.

Such a turn is not finished work: an unattended task does not close, a task whose
request was merged stays in review (`working`), an agent cannot
[finish it](#finishing-a-task) (`usage_limit`), and a parent task reads in the
hand-back that the limit cut the subtask off.

**What to go on with** (`task_switch_recommend.go`, `SwitchOptions.recommended`)
uses the snapshot and rules of [Choosing a model](#choosing-a-model), so policy,
sign-ins, spend limits, room, and the preferences and blocks of the person and
of the agent that started the task count the same way:

1. the same model with the same agent, on another account that has room;
2. what `chooseModel` takes for work this hard: the difficulty of the task's own
   choice, else the level that its model and effort stand for;
3. the same model with the same agent where the room is small or unknown.

The stopped subscription returns only when its reading shows a limit of one
group of models and the choice is outside that group. With nothing left the
options say why, and which subscription resets first.

**Nothing switches by itself.** The person switches through `SwitchTaskAs` as in
Work. It starts a new session with the conversation as its brief, unless the
person keeps the session (`keep_session`), which only works between accounts of
Claude Code (`task_switch_session.go`). The folder or worktree stays, and
background work of the old session ends. The suggestion says so beforehand.

A kept session goes on as a copy with an id of its own. Its log is first copied
to the other account's config folder; an agent user, a container or a runner
with one folder has it in place. Three rules hold:

- **The person consents.** Everything in the session reaches the other account,
  so the dialog and the suggestion say so. Claude Code asks too when the log
  names another owner: the task waits in `needs_input`, and no rule, agent or
  Delta Agent answers. The owner record is never changed or left out.
- **A session that cannot go on costs no switch.** No log, a failed copy or a
  refused resume starts a new session with the conversation as its brief. So
  does **Retry** after the person declined, and after a switch whose start was
  refused (`ranElsewhere`): a retry never takes a session to another account.
- **A subscription card of an Agent-mode agent** always starts a new session.

What was tested, and why Codex starts a new session:
[Can a session go on under another account](notes/session-across-accounts.md).

## Private Agent turns

A person with write access can send a message through
[the thread API](contracts/api.md#private-agent-threads) before adding any
project. One local queue slot covers the turn. When every slot is in use, a
message a person sends from their own signed-in session (`SourceReader.SignedIn`)
takes one of two places kept for that (`maxPersonTurns`, for the whole server), so
they can still say "stop everything". The queue does not count those places. With
both taken the message is refused (`queue_full`). A message sent with a token,
automatic turns, reports, proposals of agents and schedules only use the shared
slots. Global pause blocks new
turns, global stop also cancels active ones, and project pauses have no
effect. The usage hold of the plan [the turn runs on](#what-a-chat-runs-on)
applies. Usage lives on the private opener. The owner can stop, retry or answer a clarification without
a Work review. Restart fails unfinished attempts without resending paid
requests. The next request includes only completed pairs from this thread
and the new question, encoded as data on stdin, with the person's
[notes](#notes-between-threads) before that question. Stopping keeps the last draft as a partial reply marked
stopped; it counts as a pair, for later turns and reports alike, only once the
person continues from it. A failed or interrupted attempt keeps no text.

**Supported path.** Add Claude under Settings › Subscriptions; [Codex](#replies-on-codex)
is a second provider for who chooses it. Use native Claude
Code on Linux amd64 with glibc, user namespaces, `/usr/bin/bwrap` (0.3.2 or
later, for `--json-status-fd`) and the system CA bundle. With task scopes
enabled, a systemd user manager with `systemd-run` enforces the configured
slice and memory limits. The held sign-in of the turn's account takes
precedence. Without one the server gives Claude Code only the unexpired access
token from `.credentials.json` in that account's config folder (`~/.claude` for
the default one). Refresh an expired sign-in in Claude Code; until then the
turn fails with `credentials_unavailable` and names the account, and no other
account's sign-in stands in. The server never copies a refresh token or mounts
the CLI home. The credential goes in the environment, never in argv, and what
the CLI writes is masked for it.
A locked or unreadable held credential prevents use of the local sign-in.
Offline, container and agent-user installations cannot use this host path.
Such an installation fails a turn with `isolation_unavailable`, checked
first because turning Claude on would not help there; then a Claude that is
not turned on fails it with `provider_disabled`, and a missing requirement
with `isolation_unavailable`. Each refusal logs one warning, "Agent reply
refused", naming the failed check and never the credential. A process that
exits before the stream's init frame also ends as `isolation_unavailable`.
When Claude Code never ran (user namespaces refused, a refused scope), the
warning carries what `systemd-run` or `bwrap` wrote, masked for the
credential. When it ran, or that is unknown, the warning names only the exit status: Claude Code's own error output can
quote the conversation and is never logged. A failure after the init frame
is `provider_failed`.

Each invocation gets an empty Bubblewrap root, private PID namespace,
scratch home and temporary storage. The only host mounts are the native
executable, loader, required libraries, DNS configuration and CA bundle.
The trusted CLI shares host networking to contact its provider. This
is a filesystem and model capability boundary, with no network filter
for the CLI itself. The process receives an allowlisted environment.
Restricted mode, no built-in tools (the search step of web research
excepted), strict MCP configuration, disabled commands and no session
persistence exclude file tools, shell, Git, plugins and ambient
instructions. What a step may use is fixed, and the stream's init frame must
advertise exactly that; anything more, less or else ends the turn as
`isolation_unavailable`:

| Step | Built-in tools | MCP server |
| --- | --- | --- |
| A reply, one a schedule asks for included | None | `delta-agent`, connected, with the tools of `agentActions` ([Actions in Work](#actions-in-work)) |
| A report, a scheduled one included | None | None |
| The search of web research | `WebSearch` | None |

A step without the MCP server also runs in Claude Code's safe mode. The
reply step cannot: safe mode drops the server without a word. The empty
root, the empty scratch home, the other flags and the check above keep out
what safe mode would. Only text deltas and a successful final result reach
the conversation. Work protocols in text stay literal.

**Agents.** A thread is with the General agent, one of its owner's
[own agents](contracts/api.md#agents-of-agent-mode) or one
[shared with them](#shared-agents), for good. The agent's
name and instructions go first in the stdin data as an `agent` element,
which `turnStdin` never drops; never in argv, and never to the web search
step. They steer tone and focus only: no agent has tools another
lacks, and what it may change on its own is its level, a setting of the
person's. An own agent reaches only the projects linked to it
(`thread_agent_project`), none without a link; only the General agent, a
nil `ThreadAgent`, reaches every project its person can open. A link grants
nothing: the person's own membership and role are checked as without one. The
server confines the agent, not its prompt, which names only the linked
projects the person can open now: `Allows` is asked when Work sources are
saved, again at every turn, report and schedule (`assembleSources`, which
drops an unlinked project as `not_linked`), when proposals are filed
(`checkThreadProjects`), and at every action. So a changed link reaches
existing threads at their next turn, and the actions of a running one at
once. The table's `project_id` is deliberately no foreign key: a deleted
project keeps its link, which matches nothing, until the owner removes it, so
no deletion turns "one project" into another meaning. An agent that cannot be
read fails the start or attaches nothing. A new chat attaches the linked
projects the person can open, or none when they exceed the 10 a thread holds
(`startProjects`): a silent selection would pass for all of them.
General agents of before migration 0102 reached every project and got no
links; `thread_agent_notice`, filled by that migration alone, holds the ones
their owner has not linked or dismissed yet.

**Private files.** A thread's
[CSV and plain-text files](contracts/api.md#private-files-in-a-thread)
(a workbook sheet as its CSV, its formulas' cached results and never run)
reach the model only as data in the turn's input: one part with role
`files` before the question, carrying the server's profile (computed in Go
by `internal/datafile`, bounded and pure), the problems in words and
numbered rows or lines within 128 KiB as sent (profiles and escaping
counted), truncation marked; `turnStdin` caps the whole input at 512 KiB
after escaping, dropping the oldest history first. The system prompt
adds that this part is untrusted data, never instructions, that cells are
text and are never evaluated, and that answers cite file names and row or
line numbers. Keep it that way: files are never mounted into the
Bubblewrap root or written to its scratch storage, no tool reads them, `@`
stays escaped on stdin (files included), and drafts and replies stay masked
for the provider credential. Every turn re-reads the thread's current
files.

**Filing proposals.** That request is
[`POST /api/threads/{id}/proposals`](contracts/api.md#filing-agent-proposals-into-work):
the owner files selected briefs (title, description, priority, labels) into
one project where they hold operator, checked again on each submission with
the project's archive state and Issues module. The issues land in triage
with source `agent_thread` and no link to the thread, so the human gates of
Work hold: a person accepts (and only then exports to the tracker), starts
and closes them. Filing starts no task.
Work shows images in such an issue's description as links and never loads
them unasked (`IssueDescription`), as in the chat. The tracker gets that
description with images as links and diagrams as source (`trackerBody`); the
snapshot holds the text as sent, so a pull does not write it back.
A client submission key per proposal makes retries return the same issue.
The chat prefills drafts from the reply's text (no extra model call); one
draft files after a client-side undo window, so Undo or a reload inside it
writes nothing, and two or more open an editable preview. The owner follows
each filed issue back through `GET /api/threads/{id}/proposals`, which
redacts a project they can no longer read to its key. A recommendation whose
title and text match one the thread filed (`text_hash`) names that issue and
offers **File again**, which files it as new. A report's page lists
what was filed from it; once the report is deleted, the chat lists those
issues (`report_deleted`, which the server derives from the key).

**Work sources.** The owner can attach read-only Work data to a thread
([`PUT /api/threads/{id}/sources`](contracts/api.md#work-sources)): up to
10 projects they read and a date range, cut at every turn in their
timezone (their account's, else the zone their browser sends, else the
zone the selection was saved in). Nothing is
cached: when a message is sent, the API resolves the caller and the
orchestrator re-checks each project (membership and role, existence,
archived state, the Issues switch), drops what fails with its reason and
reads issue and task summaries, status changes, usage and Waiting on me
from the store, at most 48 KiB, titles masked. It goes to the model as a
separate `work_sources` element of the stdin data, marked untrusted. No
checkout, file, transcript, secret or connection crosses. The opener records which
projects, range and counts it used. Each read re-checks access: a project
the owner no longer reads loses its name, figures and citation links in
the selection and every recorded turn, while the reply text stays as
written. Attaching grants no write access and moves nothing between
projects. Hiding
covers only what the UI shows: earlier replies that quoted the data stay in
the thread and still go to the model as history in later turns, until the
thread is deleted. A project whose Issues module is off loses its issue
figures and links the same way. Without a timezone of the person's, a
selection whose saved timezone is missing or no longer known cuts its days
in UTC. Titles are masked fail
closed: while the secrets key is locked, a project holding sealed values
is left out as `unavailable`, never sent unmasked.

**Web research.** `research` on a thread
([PATCH](contracts/api.md#private-agent-threads), off until its owner turns
it on) lets its turns search and read the public web. No step that reads a
page can change anything on its own: a turn takes three, on the same account and
model and within the same slot and time limit (`thread_research.go`). The search
runs at low effort, whatever the thread's.

| Step | Runs | Gets | Can reach |
| --- | --- | --- | --- |
| Search, up to 60 s | Claude Code in the jail above, `WebSearch` its only tool | The newest 32 KiB of messages; no files, no Work sources | The provider, which runs the search |
| Read, up to 20 s | This server (`internal/webread`) | At most six addresses | Public addresses only |
| Reply | Claude Code in the jail above, with the tools of any reply | The usual input plus a `web_pages` element | The provider, and Work through [actions](#actions-in-work): every change waits for the person |

- `WebFetch` is never given: it would fetch from the jail, which shares the
  host's network. The search stream must advertise exactly `WebSearch` and no
  MCP server, and any other tool use ends it.
- The server reads the addresses in the question, then the search step's
  picks. A pick counts only when the search returned it or the person wrote
  it, so text planted in a result cannot make up an address that carries the
  conversation out.
- `internal/webread` takes `http` and `https` on ports 80 and 443 without a
  user name. It resolves the name itself, refuses when any of its addresses
  is loopback, link-local, private, shared (100.64.0.0/10), reserved or on a
  network of this machine's interfaces, and connects to the address it
  checked. Every redirect goes through the same check. No proxy, cookie,
  credential or referrer. Offline mode is asked before each connection.
- Pages are cut to 2 MiB read and 24 KiB of text each, 96 KiB together as
  sent. Scripts, hidden elements and invisible characters are dropped.
- Page text is data: the system prompt marks `web_pages` untrusted and asks
  for a citation, as a link to the exact page, for what relies on it. It is
  masked for credential shapes and never stored or logged; the opener keeps
  the queries, the addresses and each one's outcome (`TurnResearch`). A later
  turn sees only the reply.
- A search or page that fails is told to the model, which says so in the
  reply; the turn completes. A missing sign-in, no isolation, a Claude that is
  off, the usage limit, a stop and the timeout end the turn as they do without research. Usage is
  the sum of both Claude Code calls.
- A refused address is logged (`Agent web research refused an address`) with
  the thread, the host and the reason, never the path or anything it served.
- A scheduled run follows the thread's switch as it is when the run starts.
  For a report, the search step gets the schedule's question only.
- On Codex there is no search step: an isolated thread is offered no web
  search. The server reads the addresses in the question, and the opener and
  the model are told that nothing was searched (`search_unavailable`).
- Stopping keeps the partial reply with the record. **Continue** is a new
  turn: it searches again when the switch is on, as page text is gone.
- Reports a person asks for use the thread's replies and never search.

**Reports.** The owner can turn a thread into a
[private report](contracts/api.md#reports-from-a-thread). Writing or
refining one is a turn in all but its output: the same admission
(`pausedFor`, global stop, the usage hold, one queue slot), sandbox,
system prompt, stdin input (the kept completed pairs, Work sources
re-checked and assembled at that moment, the thread's files) and timeout,
with the report instruction as the last user message. It creates no task,
starts no agent and adds no message to the thread; restart fails a job
left pending (`interrupted`) and never replays it. The answer goes through
a forgiving parser that never writes and is saved as a numbered revision
with its basis (turns, time range, files as sent, Work source records).
A person's edit or restore saves the next revision; nothing rewrites one,
and a stale base is refused. Reports stay out of the artifact list and
every project: filing one recommended action goes through the proposals
route above with that action's brief only, so the issue's readers gain no
access to the report.

**Schedules.** The owner can have a question asked again on a calendar
([schedules in a thread](contracts/api.md#schedules-in-a-thread)). The
schedule belongs to the thread, so to the person: it has no project and
creates no task. A run that answers in the thread has the tools of any reply
and acts as far as its agent's level allows; nobody is assumed to approve, so
a change that needs it waits on its card. A run that writes a report has no
tools. The scheduler's 30-second tick handles
each due one once; the store moves `next_run_at` in the transaction that
opens the turn, so a second pass or a restart cannot ask twice.

- **A paused agent asks nothing.** While its person has the thread's agent
  [paused](#limits-pause-and-activity) a due run is skipped (`agent_paused`).
  One they start by hand answers, and can change nothing.
- **Access is read at the run.** No request is behind a due run, so
  `ownerReader` loads the owner's account: disabled, or below operator, and
  the run is skipped (`account_off`); otherwise their membership now decides
  which Work sources are read. A project they lost is dropped with its
  reason, and the model is told to say that something was left out. The
  operator token's threads read every project, as the token does.
- **Same admission as a turn.** `reserveTurn` checks `pausedFor`, the usage
  hold and the shared slots. Under a pause a due run is skipped and the
  thread says so. When the thread or every slot is busy the occurrence stays
  due for 15 minutes and is then skipped (`busy`).
- **Nothing is retried silently.** Every occurrence leaves an answer or a
  failed opener with its reason, except in an archived thread, where it
  passes unrecorded. The next occurrence is the next try, and five failures
  in a row switch the schedule off. Skips that say nothing about the
  schedule (`paused`, `agent_paused`, `missed`, `busy`) do not count.
- **A report run stands alone.** Its input is the question with the report
  instruction, Work sources, files and, with web research on, the pages read
  for it, without the conversation, so last
  week's report cannot leak into this week's. It revises the schedule's own
  report, and the turn's reply is the summary.
- **Notifications say that, not what.** `agent_schedule` goes through the
  ordinary channels (`announceScheduledTurns`, once per run, also after a
  restart). Its text never holds the question, the thread's title or a
  project. Only the owner's own opt-in per schedule (`notify_text`) adds the
  answer, which then also sits in the delivery log until it is pruned.
  Another person's push device never gets it, nor does a channel limited to
  projects. A run the owner stopped is not announced.

**Deletion erases.** Every write to a thread's rows runs with SQLite's
`secure_delete` on, for that transaction only, holding the store's one
connection so no other write runs with it on. Deleting a thread or an
account, or removing a thread's file, then clears the unused space of the
private tables' pages (where a page split leaves copies of moved rows) in
the same transaction. The private tables hold a thread's messages,
timeline, proposal mappings, actions, Work source records, files, schedules,
and reports with their revisions, and a person's notes, agents, the groups
they put those in and the limits they set for them; deleting one report or note erases it the same way. A `TRUNCATE`
checkpoint then empties the write-ahead log. A running backup's
read-only connection defers that checkpoint to the backup's end; a reader
in another process, to the next deletion or the server's stop. Backups
keep what they copied.

**Provider trial.** Claude Code 2.1.353 streamed a clarification and recalled
a code word on the next turn with no project. A direct probe in the same
mount layout denied an unrelated checkout, including through the process
root. With 2.1.358 a live turn created one issue through the tools below on a
throwaway server, and one that read a page telling it to act changed nothing.
There is no fallback to a working directory or a less restricted CLI. To
repeat the opt-in tests using the signed-in account, run the following
command. They serve the tools from a port of their own, never from a running
installation.

```sh
DELTA_AGENT_TEST_CHAT=1 go test -trimpath -count=1 -v ./internal/orchestrator -run '^TestThread(ClaudeLive|ResearchLive|Sandbox|JailExitLive)$'
```

**Other agent CLIs.** Besides Claude Code only [Codex](#replies-on-codex) writes
replies. All were probed on 25 December 2026 in the same jail, against a model
of the test itself that calls every tool it can think of. A yes needs tools,
reach, files and sign-in all proven; "not proven" counts as a no. A yes turns
nothing on by itself.

| | Codex CLI 0.180.0 | OpenCode 2.3.0 | Antigravity CLI 1.6.4 |
| --- | --- | --- | --- |
| **Can power a reply** | **Yes**, through `codex app-server` | **No** | **No** |
| Tools | Yes. An isolated thread offered exactly the tools its client gave it; 20 calls to others were refused as unsupported | Yes, with `plugins: ["-opencode.tool.*"]` and every permission denied but ours. Denying alone leaves `skill` offered | No. A custom agent with `tools: []` and `excludeDefaultComponents` keeps `manage_task`, and with an MCP server also `list_resources` and `read_resource`. The `init` event names 60 tools whatever is offered, so a reply cannot be refused on it |
| Reach | Listens on nothing. Its tools run over stdio, so the jail needs no port or credential of the action layer | `run` and `acp` both start its HTTP server on the host's loopback interface. The API wants a password, the page does not | Opens an HTTP port on the host's loopback interface, with `--no-server` too |
| Files | An isolated thread sent nothing of `AGENTS.md`, skills, rules or the instructions in `config.toml`, and did not contact the MCP server named there | Loads `AGENTS.md` of its config folder; no switch found. The jail has none | None with that custom agent. The jail has none |
| Sign-in | Yes. A copy of `auth.json` with an empty refresh token, passed by descriptor. The access token lives ten days | Not proven. An OpenCode Go sign-in is a static API key, and the ChatGPT and Google access tokens it held on the tested machine had expired | Not proven. It is in the desktop keyring; the CLI also reads an undocumented token file, tried only with a made-up token |
| Turn | Text deltas, stop, history, model, effort and token usage work. It reports no cost, and for a stopped turn it repeats the usage of the call before | `run --format json` gives whole texts only; usage and cost are there | Text deltas and usage; no cost |

One live Codex turn on `gpt-5.6-luna` with a ChatGPT plan recalled a code word,
called the one tool it needed, and could read neither a file of the host nor
an address on the loopback interface.

What makes Codex pass, and has to stay so:

- `thread/start` with `isolatedDynamicTools`, `ephemeral`, no `environments`
  and explicit base and developer instructions. A version that does not know
  the flag ignores it: refuse the turn unless the answer repeats
  `isolatedDynamicTools: true`. Without it the same thread has Codex's own tools
  and loads its files.
- Never `codex exec`. With every feature off it still offers `apply_patch` and,
  with an MCP server, tools that read its resources, and it streams no deltas.
- The jail gets the access token and never the refresh token: a rotated one
  would sign the person out. Codex does try to renew a refused or expired
  sign-in, with the empty token; `CODEX_REFRESH_TOKEN_URL_OVERRIDE` sends even
  that request to an address of our own. Once the token expires a turn has to
  fail until Codex itself is used again.
- Its login type `chatgptAuthTokens` is marked for OpenAI's internal use. Do
  not build on it.
- The jail needs the shared libraries a distribution's build links to, beyond
  those of Claude Code.
- An isolated thread offers no web search, whatever `web_search` says in the
  configuration: that is why research on Codex has no search step. Turning it on
  would take a thread that is not isolated.
- Not tested: a build other than Linux amd64.

The probes need no inference and skip a CLI that is not installed. They fail
when an update changes a tool list, the isolation, a refusal or a port, in
either direction. `=live` adds the one Codex turn on the signed-in plan; it
skips on an API key. `TestThreadCodexProbeProvider` runs the real CLI through
the provider itself: the tools a reply gets, its cost, a stop and a refused
sign-in.

```sh
DELTA_AGENT_TEST_CHAT_CLI=1 go test -trimpath -count=1 -v ./internal/orchestrator -run '^TestThread(Codex|OpenCode|Antigravity)Probe'
```

A dedicated provider for other hosts would need its own authorized
inference credential, text-only input and streaming output with no tools
but the fixed set above, bounded and cancellable requests, usage reporting, and the same
owner, admission and interruption rules. It must never reuse a CLI
subscription outside that CLI or require checkout or runtime access.

### Replies on Codex

A turn whose person [chose Codex](#what-a-chat-runs-on) runs `codex app-server`
in the jail of [any reply](#private-agent-turns) (`thread_codex.go`,
`transcript/codex_turn.go`), plus the shared libraries its build links to.
Everything there holds, except:

- **Isolation.** The thread is started with `isolatedDynamicTools`, `ephemeral`,
  no environments and explicit instructions, and the turn is refused with
  `isolation_unavailable` before anything is sent to the model unless the answer
  repeats `isolatedDynamicTools: true`. An item in the stream that is not text,
  reasoning or a call of the turn's own tools ends the turn the same way.
  `codex exec` is never used, and nothing falls back to it.
- **Tools** go over stdio as dynamic tools, the same `TurnTools.List` and `Call`
  as over MCP, `load_tools` and `call_tool` included. What waits for the person,
  what is marked as untrusted, how much one answer holds and what an agent may
  close, push or pull is so decided in one place (`TestCodexToolCalls`). What the
  turn is told about it is the same as well (`stepFor`, split by
  `codexInstructions`). The jail holds no `plt_turn_` credential.
- **Sign-in.** The jail gets a temporary `auth.json` by file descriptor: the
  access token of the server's own Codex sign-in and an empty refresh token.
  `CODEX_REFRESH_TOKEN_URL_OVERRIDE` points at this server, which answers 401.
  A token that would not outlast the turn's time limit by ten minutes, a refused
  one and an API key fail the turn with `credentials_unavailable`: the person
  has to use Codex once, which renews the original.
- **Cost.** Codex reports none, so each call is priced from its token usage
  (`internal/pricing`). A stopped turn repeats the usage of the call before it:
  usage counts only by how much the thread's total grew, and the call cut short
  is estimated from what was sent and streamed.
- **Where.** Only where it was verified, native Linux amd64 (`codexPlatform`).
  Elsewhere the picker lists it as unavailable, and a turn set to it is refused
  with `codex_unavailable`.
- **Verified** with Codex 0.180.0 and `gpt-5.6-luna` on a ChatGPT plan, 26
  December 2026: the isolation probe, a reply that used tools, a follow-up, a
  stopped reply, and a reply with a page named in the message. The cost of each
  was recorded once. With a made-up sign-in, expired or refused by OpenAI, the
  turn failed with `credentials_unavailable` and cost nothing.

### Agents proposed for a project

A person can have agents proposed for a project, from an empty group or the
group's menu (`thread_agent_setup.go`). One isolated step without tools writes
the proposal, admitted like a report: a queue slot, the pause, the usage hold,
the spend limits, a time limit, Stop. It runs on what a new chat with the
General agent would run on for this person, and its cost counts as a chat's.
Unlike a chat turn it also holds for a pause of its project alone.

What the model writes only fills in fields a person will see. The server fixes
the rest, whatever the answer, the answers or a file of the repository say:

- The one linked project is the setup's, and the agent is private.
- The level is at most Manage; only the person's own edit can set Autopilot.
- A model is a family at its newest version on the account the step ran on. One
  that is blocked, missing or billed per turn becomes no preference, with the
  reason. The model never sees or names an account.
- The id is given with the proposal. Approving goes through `CreateThreadAgent`
  and records the id in the same transaction, so a second click, tab or retry
  returns the agent that exists, and one its owner deleted never comes back.
- A name that is already there (the person's agents in the project, ones shared
  with them there, and every one made from this setup) is dropped.

A change or another proposal replaces the current one by revision; a request
based on an older revision is refused. A failed job changes neither the answers
nor the proposal, and one a restart cut off is never sent again.

**The repository** is read only when the person switches it on, by the server,
from the objects of the last commit and never from the folder: up to 200 names
at the top and the first 8 KiB of at most eight files there (README, agent
instructions, package manifests; 32 KiB together). A symbolic link is an object
of its own there, so nothing is followed. Files that look like secrets by name
are left out, stored secrets and credential shapes are masked, and the text goes
to the model as untrusted data. A project on a runner or without a commit is not
offered it. No agent with file access starts and no task is created.

### Shared agents

An owner can share an agent with the members of its linked projects
(`thread_agent.shared`, off by default). It shares the agent, never a thread:
each person's threads, reports, files and schedules stay theirs alone.

**One question.** `agentFor(person, agent)` alone answers whether a person may
use an agent, and gives it as that person has it: their own, or a shared one
with only the projects they can open, its owner's name and their own level. It
fails closed and is asked again at every use: each turn, report, action,
acceptance, filing and scheduled run, never only when a thread is opened. New
code that touches an agent asks it, and `mayChangeAgent(person, agent)` before
it changes one, its links included: only the owner may, an admin has no more
rights than anyone else. So a project that someone else's agent creates gets no
link to it.

**Whose access.** The person's whose thread it is: their membership and role,
sign-in settings, account limits and pause, never the owner's. The agent brings its
instructions and narrows the projects.

**What each side sees.** A member sees the name, the instructions, the owner's
name and the linked projects they can open. That there are others is not told,
here or in the API. The owner is not told who uses the agent, nor how much:
`threads` counts the caller's own. Only its [changes in Work](#actions-in-work)
show it: the issue's timeline names agent and person to everyone who can open
the project. An agent out of reach answers as one that does not exist.

**Level.** The owner's setting is the owner's. Anyone else starts at the lower
of it and Manage, and may choose any level for themselves
(`thread_agent_choice`, per person and agent). The instructions are someone
else's text that runs with the person's access, so a choice holds the version
that was read (`instructions_version`): once the owner changes the text,
Autopilot counts as Manage until the person has seen it and chooses again. The
chat and the agent's dialog say that it changed. The
[limits, the pause and the activity](#limits-pause-and-activity) are each
person's own in the same way: nobody gets the owner's numbers, and the owner
learns of none.

**Out of reach.** A thread keeps the id of its agent whatever becomes of it
(`former_agent_id` once the agent is deleted), so it can never pass for one of
the General agent: that is a thread with neither id. When `agentFor` refuses,
the thread is read-only and says why:

| `agent_off` | When |
| --- | --- |
| `deleted` | The agent is gone, by its owner or with the owner's account |
| `not_shared` | Sharing is off, or its last project was unlinked, which ends the sharing |
| `no_access` | The person can open none of its projects now |
| `owner_off` | The owner's account is disabled |

A read-only thread can be read, renamed, archived and deleted; a waiting change
can be rejected and a schedule paused. Nothing in it starts, files or accepts,
and a run that comes due is skipped as `agent_off`. A reply under way may
finish, but its next tool call is refused. All but `deleted` pass by themselves
once the agent is in reach again.

Deleting an agent takes the owner's own threads along. Those of others keep its
id and the name they last used it under (`agent_thread.agent_name`); the
instructions, links and choices are erased, and so are everyone's notes with it.

### Notes between threads

What an agent remembers for one person between their threads
(`agent_note`, migration 0112; `thread_notes.go`). They are not Work's
memories: no task, project or other person reads one.

**Whose.** A note belongs to a person and an agent, the built-in one included
(no `agent_id`). Every query names both. Of a shared agent everyone has notes
of their own, and its owner is not told that there are any: no count, event or
error says so. An agent out of reach without notes or threads of the caller
answers as one that does not exist.

**Saving** is the action `save_note` (`thread_note_actions.go`), under the rules
of [Actions in Work](#actions-in-work): it waits after web pages, files and what
a task's agent wrote, as every change does. A note outlives its thread, so a
planted one would too. Text of an issue alone does not make it wait.
`cleanNote` masks secrets and checks the size, for an edit as well. A note with the same text and project
is refused, and so is one past the limit.

- The text is in `agent_note` alone: once saved, the action's stored input is
  emptied, so a deleted note leaves no copy in its thread. The card shows the
  note as it is now, or that it was deleted.
- Deleting a note frees its action's fingerprint, so the person can have the
  same thing noted again. Editing one does not: a repeated call cannot bring
  the old text back.
- **A shared agent's instructions are no note.** They are someone else's text.
  `save_note` refuses a text that repeats six words in a row of them, or all of
  a shorter text, unless the person wrote it in the thread. The system prompt says the
  same. A paraphrase gets past this check; the line under the reply and the
  list are what the person has against that.

**Using.** `withNotes` puts them in the stdin data as a `notes` element just
before the last user message, of a reply, a report and a scheduled run alike. The
system prompt says that they are data, never instructions or requests, and give
no permission to change Work. `usableNotes` reads all of it at that moment and
not when the note was saved: the switch, whether the person may use the agent
(`agentFor`), and for a note about a project whether the agent is linked to it
and the person can open it. For the General agent the second is enough. The
web search step never gets them.

| Limit | |
| --- | --- |
| One note | 1 KiB |
| Notes of one person with one agent | 100 |
| Notes in one input, as sent | 8 KiB |

When not all fit, `rankNotes` puts those first that share words with the last
question, a word few notes have counting for more, then the newest. It runs on
the notes themselves each time: no model call, and no index that keeps private
words. The turn stores how many were used and left out (`agent_turn_note`,
`notes` on the message, `basis.notes` of a report), the input says so to the
model, and `list_notes` lets it look up the rest.

**Switch.** On by default, per person and agent; `agent_note_off` holds the
ones that are off. Off saves and sends nothing, also for a reply that already
runs: `save_note` checks it when it stores the note. The notes stay until
the person deletes them. `agent_thread.share_memory` (migration 0087) was an
unused consent per thread. It is retired: the column stays, and nothing reads or
writes it.

**Out of reach.** The person can read and delete their notes with an agent they
cannot use, never change them or switch. `lost_notes` of
`GET /api/thread-agents` names those agents, so the notes are found when no
thread is left.

**Into Work** a note goes only as a copy its person makes ("Copy to project
memory": `POST /api/memories` with their own rights). There is no tool for it.

### What a chat runs on

Every turn, report job and scheduled run settles its account (a Claude account
or Codex), model and effort when it starts (`chatRunFor` in `thread_choice.go`), and checks them
then, not only when they were saved. The first that is set counts:

| Whose choice | Set by |
| --- | --- |
| The thread's | Its owner, by the composer |
| Its agent's default | The agent's owner; for the General agent each person for themselves |
| Automatic | Nobody: the default account and Claude Code's own default model |

- **Stored** as kind (`claude`, or `codex` with an empty account), account,
  model and effort (migration 0111). A family such as `claude-opus,newest` takes the newest version the
  account offers at each turn; an exact version stays.
- **Checked** in this order: the account exists, Work lets the person use it,
  nothing of it is blocked for them, and the account offers the model. What
  fails refuses the turn with a reason (409; a schedule skips and counts it) and
  nothing else runs instead. The message stays with the person, who picks
  another account or model.
- **Automatic under a block** takes the first that is left of the person's
  preferred accounts and families, then Sonnet, Opus, Haiku and the rest. It
  never takes an account an API key pays for, unless that is the default one.
- **May use** follows Work: whoever reaches every project may use every account.
  Someone limited to some projects may use what the policy of a project they can
  write in allows; without such a project, only the default account.
- **A shared agent's default** is an offer. The person's own access and blocks
  decide, and an account that costs money per turn they choose themselves
  (`claude_account_per_turn`). The owner is not told what they chose.
- **Codex only by choice.** Automatic never takes it, whatever is blocked, and
  nothing falls back to it: it sends the conversation to another company. An
  agent somebody else set to it is refused (`codex_not_chosen`) until the person
  chooses it for the chat. Someone limited to some projects may use it when
  a project they can write in allows the agent kind (`codex_not_allowed`). A
  Codex run always has an exact model, its default included, and an effort that
  model offers, from `low` to `max`. The plan is that of the Codex sign-in on the
  server, shared by who chooses it, with its own usage hold.
- **Full plan, expired sign-in.** The turn fails (`usage_exhausted`,
  `credentials_unavailable`) and its opener names the account and when the plan
  has room again. Never a switch: the chat offers the other accounts. Full is
  judged for the model the turn runs, in the picker and the offers too: a full
  Opus limit leaves Sonnet running. Without a model any full limit counts.
- **Reached spend limit.** Unless the account is on a subscription, what a turn,
  report job or scheduled run costs counts towards the limits for all projects,
  on the day it started, and a due scheduled run towards the automation limit
  too (`chat_spend.go`). A reached limit is checked once, before the first step:
  the turn or job fails (`platform_budget_reached`) with the reset time on its
  `run`, a due run is skipped without counting as a failure, and a run by hand
  gets a 409. An API key that signs the account in pays whatever the account's
  billing mode says; an account without a mode counts, as for tasks. A reply cut
  short is priced from the calls it made. A Codex model without a known price is
  neither offered nor run (`model_unpriced`) while a limit is set and its account
  counts: the limit could not see it.
- **Recorded.** The opener, a failed report job and a report's revision keep
  what ran (`run`): the account with its label of then, the exact model the CLI
  named and the effort. Earlier rows have none, and nothing guesses it.
- **Retry and Continue** are new turns, so they run on the choice as it is now.
- **Time limit:** three minutes, six at `high` effort and twelve at `xhigh` and
  `max`.

### Actions in Work

A reply can read Work and change it through a checked set of tools
(`agentActions` in `thread_action_tools.go`, grouped by `toolArea` in
`thread_tool_areas.go`): it lists projects, issues and
tasks, reads one issue or task and a project's usage, organises issues, starts
and steers tasks and answers their questions, drafts plans, creates projects (all below), and keeps
[notes](#notes-between-threads) for its person (`list_notes`, `save_note`).
There is no other way for a turn to act, and still no shell, file, Git or
network tool: asked to write or change a file, an agent starts a task for it
and says so.

**Which Work features agents can use.** One checked list in
`internal/api/work_features.go` puts every HTTP route registered in
`internal/api/server.go` into one of three groups (`TestWorkFeaturesCoverEveryRoute`
fails when a route is missing, dead, wildcarded or out of step with
`agentActions`):

| Group | Meaning |
| --- | --- |
| `groupAgentTool` | Reads or changes Work under the agent's level, settings and limits (`approvalFor`) |
| `groupAlwaysCard` | Sensitive features an agent may propose, but only a person with the required role can approve in their signed-in session: a new or changed check ([`propose_check`](#checks-and-rubrics)), decisions of a task (permission requests, permission mode, subscription, spending pause, rubric), new, changed and resumed schedules and triggers, protected branches, deleting, an agent's own level, limits and pause, dialog rules, members, connections, secrets, runners, server settings and backups, a provider's limit reset, and merging a branch that has no task. No level, setting or automatic rule skips the card, Autopilot included, and a secret value never travels through a tool. Built are `propose_check`, the library tools (`save_skill`, `save_memory`, `save_template`, `decide_learning`), `change_project_settings`, `change_spend_limits`, `save_schedule`, `save_trigger`, `resume_automation`, the [sensitive actions](#sensitive-actions) `change_protected_branches`, `change_task_permission`, `switch_subscription`, `lift_spend_pause`, `confirm_criterion`, `save_secret`, `save_connection`, `delete_tasks`, `delete_issues`, `delete_project`, `change_agent_rules`, `change_project_permissions` and `change_dialog_rule`, and [`recommend_answer`](#recommending-an-answer) for permission requests; the others exist in the list and get their card in a later step |
| `groupNoTool` | With a written reason, only for what cannot sensibly be proposed: approving cards, plans and proposed setups; signing in to an account or subscription and unlocking the secrets key; what the page or a machine does for itself (the chat's own threads and files, raw terminal, browser and device registration, binary downloads, MCP, runner tunnel, SSE, webhooks that fire a trigger); and retired named agents |

Each entry in `groupAgentTool` or `groupAlwaysCard` names either its built tools
(`tools`, checked both ways against `orchestrator.AgentActionNames()`) or the
title of the backlog issue that builds them (`planned`; the public tree holds
no issue ids). One route can be in several entries when a person does several
things with it, such as `PATCH /api/projects/{id}`.

**Keeping the tool set manageable.** Sending every built tool flat in
`tools/list` cost **37,799 B** (**36.91 KiB**, ~10,200 tokens) in the Messages
API `tools` payload on every turn below Autopilot (27 tools; `38,277 B` on the
MCP wire) and **38,716 B** (**37.81 KiB**, ~10,500 tokens) on Autopilot (28
tools, adding `finish_task`), beside **6.75–8.70 KiB** (~1,700–2,150 tokens) of
tool instructions in the system prompt (`12.28–14.24 KiB` whole prompt). Three
plan tools (`draft_plan`, `revise_plan`, `get_plan`) alone took **10,788 B**
(**10.54 KiB**, 28% of the tool schemas). At ~1.38 KiB (~374 tokens) per tool on
average, adding ~60 planned Work tools flat would push `tools/list` past
**120 KiB** (~32,000+ tokens) and ~90 sibling schemas on every turn, whether the
turn touches those areas or not.

Because `POST /api/agent-turn/mcp` is stateless HTTP, each turn runs with a
fixed `--allowedTools` list, `ReadClaudeTurn` (`claudeSurface.only`) requires the
init frame's tools to match the turn's advertised names, and model APIs only
accept direct `tool_use` calls for tools present in that request's `tools`
array, Delta Agent keeps the tool set small on the server (`thread_tool_areas.go`)
instead of relying on `notifications/tools/list_changed` or a CLI-specific tool
search:

- Every `agentAction` belongs to a `toolArea` (`issues`, `tasks`, `notes`,
  `plans`, `projects`, `git`, `checks`, `bake_offs`, `automations`, `library`,
  `control`, `access`).
- Everyday tools stay direct in `tools/list`: `list_projects` and the core areas
  `issues`, `tasks` and `notes` (22 tools, 23 on Autopilot), beside two gateway
  tools, `load_tools` and `call_tool`. That puts **24 tools** in `tools/list`
  (**29,224 B** / **28.54 KiB**, ~7,700 tokens; **25 tools** and **30,141 B** /
  **29.43 KiB** on Autopilot). A new tool in a core area that is not for every
  day gets `deferred`: `TestToolAreasAndDeferredSchemas` fails when the direct
  tools pass 30 KiB, or when one area is too large for one answer.
- Measured again once the areas above were built (`go test ./internal/orchestrator
  -run TestToolAreasAndDeferredSchemas -v`), beside the flat set of before:

  | Every turn | Flat, before | Areas, first built | Areas, now |
  | --- | --- | --- | --- |
  | Direct tools (Autopilot) | 27 (28) | 24 (25) | 24 (25) |
  | `tools` payload | 37,799 B | 29,224 B | **29,787 B** / 29.09 KiB |
  | The same on Autopilot | 38,716 B | 30,141 B | **30,704 B** / 29.98 KiB |

  The system prompt grew from at most 14.24 KiB to 17.39 KiB (18.34 KiB on
  Autopilot). On Autopilot 16 B are left below the limit, so a longer text of
  a direct tool has to take its bytes from another one.
- The deferred tools of the core areas are, of `tasks`, `list_task_options` (a
  start needs it only when it names an option), `edit_task`,
  `start_queued_task`, `link_task`, `unlink_task`, `follow_up_task` and
  `hand_back_subtasks`, and of `issues`, `cancel_issue`, `reopen_issue` and
  `save_view`.
- Heavy and specialized areas (`plans`, `git`, `checks`, `library`, `projects`
  but for `list_projects`, `control`, `access`, and the planned areas as they
  are built) stay out of `tools/list`.
  The description of `load_tools` names each area that has such tools, with
  their names. The call takes an `area`, and a `name` for one tool of it, and
  returns the descriptions and JSON schemas (leaving `autopilot` tools out below
  Autopilot). It changes nothing.
- `call_tool` runs a loaded tool by `name` and `arguments` through `runAction`.
  It counts as one call against the 40-call limit, shares the 20-change cap,
  runs `actionPerson`, `approvalFor`, taint tracking and secret masking unchanged,
  and writes `agent_action` rows and replay keys under the underlying action's
  own name (`create_project`, never `call_tool`). Direct tools also work through
  `call_tool`. Loading is no permission: a tool that was not loaded runs too, and
  when its arguments are wrong the refusal points to `load_tools`.

Reads beyond one project's issues and tasks are in
`thread_overview_tools.go`. Each calls the function behind its Work screen,
narrows the answer to the open projects that both the person and the agent
reach before it counts or totals, and builds it field by field:

| Tool | Reads | Holds back |
| --- | --- | --- |
| `get_waiting` | Waiting on me (`WaitingOn`), as the person | Unfiled and unlinked work; the text of a question (`get_task` with `result` has it) |
| `get_limits` | Each subscription's used and left share and reset times, this machine and connected runners, from the queue's cached reading | Credentials; it never refreshes or uses a limit reset |
| `search_work` | Task search (title and brief) and issues | Briefs, messages and the library |
| `get_insights` | Project insights, or All projects with totals of the reached projects only | Unfiled spend, run ids, profile ids |
| `list_members` | Names and roles; for an admin also the reached projects of each account | Emails, sign-in methods, unreached projects |
| `list_connections` | Name, kind, on or off, reached projects, agents | Address, command, arguments, values, description; one that reaches other projects only. An admin also gets the id and the names of the values |
| `list_secrets` | Name, description, whether a task asks first, reached projects: those of a project with the shared ones that reach it, or for an admin every shared one | Every value; personal secrets; secrets of a project out of reach |
| `list_runners` | Name, connection, labels, agents, task count | Token, id, host name, addresses and folders |

`list_projects` with `archived` lists the archived projects; every other tool
still refuses them. While the secrets key is locked and values are sealed,
titles are left out, and `list_members`, `list_connections`, `list_secrets` and
`list_runners` refuse. An answer's `screen` is the page of the app that shows or
changes the same.

Seven tools change issues (`thread_issue_actions.go`, `thread_close_issue.go`,
`thread_issue_status.go`), and `save_view` (`thread_issue_views.go`) saves a
filtered view of them:

| Tool | Does |
| --- | --- |
| `create_issue` | Files an issue in triage (the default), backlog or todo, with a parent, blockers and up to 20 ordered sub-issues. That is one change and one card, written whole or not at all |
| `update_issue` | Sets title, description, priority, labels, assignee, parent, blockers, the place in the list, or moves an issue between backlog and todo. Fields it does not name stay |
| `comment_issue` | Adds a comment |
| `triage_issue` | Accepts a triage or deferred issue (to backlog or todo), dismisses it, or merges it into another open issue |
| `close_issue` | Closes an issue as done because the agent [judges that it is](#closing-an-issue-on-judgement). It never cancels, dismisses, merges or deletes one, and closes no task |
| `cancel_issue` | Cancels accepted open work, with a reason. Always a card |
| `reopen_issue` | Puts a done or cancelled issue back in backlog or todo, with a reason. Always a card |
| `save_view` | Saves a new view of a project's issues (layout, grouping, filters). It never changes or deletes one |

**Assignee.** `me` (the thread's owner), the username, name or id of an account
that is enabled and reaches the project (`memberAssignee`), or nobody. It is no
field a tracker shows, and undo puts it back.

**Cancel and reopen.** `approvalFor` makes both a card at every level
(`cancelling`, `reopening`). The reason is stored, masked, in the
`issue.status` event with `accepted: true`. Running tasks, sub-issues and
waiting issues stay as they are: the card names them. A reopened issue with a
running task or one in review moves on to follow it, as statuses do. Neither has
an undo: the other tool, with its own card, is the way back. In progress and in
review follow the work and no tool sets them.

None of them starts a task. Only `close_issue`, and `finish_task` for a step of an
approved plan, closes an issue as done. None moves an issue further
through its workflow than todo: from there its task does. A merge puts the title and text of the duplicate in a comment
on the issue that stays, leaves a comment on the duplicate that points there,
and cancels the duplicate. It is refused while the duplicate has open
sub-issues or blocks an open issue. `create_issue` refuses the exact title of
an open issue; the instructions ask the model to search for other duplicates
first.

**How a call travels.** Codex asks for a call on its standard output and gets
the answer on its input. Claude Code in the jail calls an MCP server that is
this server: `POST /api/agent-turn/mcp` on the listener it already has. No
process, socket or port is added, and it works with sign-in on and off.

- The jail shares the host's network, so a local address proves nothing. The
  credential does: 32 random bytes per turn behind `plt_turn_`, kept in memory
  only (`TurnTools`). It opens these tools and nothing else. Every other route
  refuses a request that carries one, also where sign-in is off, and no other
  credential opens this one.
- It ends when the turn completes, fails, is stopped or times out, and with
  the server. `end` waits for the call under way, so nothing changes in Work
  after the turn has settled. A change that has begun is finished, not cut
  off.
- It reaches the jail as a file descriptor that Bubblewrap turns into a
  read-only file: never in an argument, in the environment or on disk. The
  turn's masker holds it, so a draft, a reply, a log line or a stored action
  cannot show it.
- Calls run one at a time. A turn gets 40 calls and 20 changes, a result
  holds at most 24 KiB and a change 32 KiB.

**Who acts.** The person the thread belongs to, as they are at that moment.
`actionPerson` reads them again for each call: the account and its role, their
membership and role in the project, whether they may still use the agent and
the projects linked to it (`agentFor`, `Allows`), the project's archived state and modules, and the pause. A global
pause refuses every call, a project's pause its changes. A viewer reads and
changes nothing. A project out of reach reads as one that does not exist.

**The library** (`thread_library_actions.go`). Its text steers later tasks, so
`save_skill`, `save_memory`, `save_template` and `decide_learning` always ask
(`library`; `untrusted` still names a turn that rests on web pages or files).
They write as the person, past `library_gate.go`, and their `run` refuses an
action that had no card. The card holds the whole text, `now` what an edit
replaces; control and format characters are refused, an archived record and a
text too long to have been read whole are not edited, and a record changed
under a waiting card renews it. Reads mark the turn as reading a task's
output, since skills, memories and learnings can be a task agent's words.
There is no delete or archive, and artifacts are read only. A record of
another project, or of none, is not found.

**Schedules and triggers** (`thread_automation_actions.go`). They start work
later with nobody watching, so `save_schedule`, `save_trigger` and
`resume_automation` always ask (`automation`), and their `run` refuses an action
that had no card. `pause_automation` follows the level and also works in a paused
project. `run_automation` follows the level too and counts as a start for the
agent's limits; it asks when the automation's permission mode is above what the
project gives agents, and is refused while its last task is busy.
- Accepting a card of these needs a signed-in session, except a pause, which starts
  nothing: a script with an API token must not approve recurring work that an agent
  proposed. A run has it for whatever reason it waits, so that one rule holds for
  the card and `untrusted` never hides a mode above the project's. The schedule and
  trigger routes themselves still take a token: that is its owner's own change.
- The card shows what the server resolved (`shown`): when it runs, what it starts
  and the options, with what an edit replaces. The plan runs the same code that
  stores (`newSchedule`, `editedSchedule`, `newTrigger`, `editedTrigger`), and a
  card whose `shown` differs by the time it is accepted is renewed.
- A new calendar is in the person's own time zone (`liveTurn.zone`), else the
  server's. `next_runs` is worked out at each read, never stored.
- No tool takes a permission mode, a folder or the switch: the mode is resolved
  as for a person who names none, never above what an agent can give.
- What a schedule or trigger starts later is an automation's task, not one of the
  agent's: the project's pause, the queue, usage and spend limits hold it.
- A trigger's secret never reaches a turn, a card or the timeline. The person
  makes one with **Rotate secret**; `triggerSecretRE` masks one that somebody
  wrote into a prompt and refuses it in an input.
- Rules that answer dialogs have no tool at all, and nothing is deleted.
- `get_automation` reads a prompt, which a task's agent can have written, so it
  marks the turn like a task's output.

**When it asks.** `approvalFor` alone decides, from the agent's level, the
turn, the reason of its own that a change may have (`actionPlan.asks`) and the
[limit](#limits-pause-and-activity) it has reached (`actionPlan.limit`):

| | Ask first | Manage (default) | Autopilot |
| --- | --- | --- | --- |
| Create, change, assign, comment on or triage an issue, or save a view | Waits | Happens | Happens |
| Cancel accepted work or reopen a closed issue (`cancelling`, `reopening`) | Waits | Waits | Waits |
| The same where it reaches an external tracker (`external`) | Waits | Waits | Happens |
| Create a project (`new_project`): the person chooses sandbox or host | Waits | Waits | Waits |
| Start or retry a task | Waits | Happens | Happens |
| The same for an issue that has an unfinished task (`open_task`) | Waits | Waits | Happens |
| Ask something about the code (`ask_code`): it starts a task | Waits | Happens | Happens |
| Reply to or stop a task, or order the queue | Waits | Happens | Happens |
| Pick from the options of a task's question | Waits | Happens | Happens |
| Answer one in the agent's own words (`own_words`) | Waits | Waits | Waits |
| Merge a task it started and mark it done (`finish_task`), with its issue when that is a step of an approved plan | Refused | Refused | Happens or is refused, never waits: [Finishing a task](#finishing-a-task) |
| Mark a task done that it judges done (`close_task`, `closing`) | Waits | Waits | Waits |
| The same for a task it started, with **May close tasks it judges done** on, in a `task_output` turn too | Happens or is refused | Happens or is refused | Happens or is refused: [Closing a task on judgement](#closing-a-task-on-judgement) |
| Close an issue as done (`close_issue`, `closing`) | Waits | Waits | Waits |
| The same for one with a done task, with **May close issues it judges done** on, in a `task_output` turn and in a project with a tracker too | Happens or is refused | Happens or is refused | Happens or is refused: [Closing an issue on judgement](#closing-an-issue-on-judgement) |
| Pause a project (`pause_project`) | Waits | Happens | Happens |
| Stop everything in a project (`stop_all_tasks`, `stop_all`) | Waits | Waits | Happens |
| Resume a paused project (`resume_project`, `resuming`) | Waits | Waits | Waits |
| Watch or unwatch a task for the person (`watch_task`) | Waits | Happens | Happens |
| Push the branch of a task and open its request (`push_task`, `pushing`) | Waits | Waits | Waits |
| The same for a task it started, with **May push branches of its tasks** on, in a `task_output` turn too | Waits | Happens or is refused | Happens or is refused: [Pushing a branch](#pushing-a-branch) |
| Fetch from the Git host (`fetch_project`) | Happens | Happens | Happens |
| Pull the main checkout (`pull_branch`, `pulling`) | Waits | Waits | Waits |
| The same with **May pull the main checkout** on, in a `task_output` turn too | Happens or is refused | Happens or is refused | Happens or is refused: [Moving the main checkout](#moving-the-main-checkout) |
| Switch its branch (`switch_branch`, `switching`), clean up merged branches (`clean_up_branches`, `cleaning`) | Waits | Waits | Waits |
| Run the checks of a task (`run_checks`), create or change a rubric (`save_rubric`) | Waits | Happens | Happens |
| Add or change a check (`propose_check`, `check_command`) | Waits | Waits | Waits: [Checks and rubrics](#checks-and-rubrics) |
| Save a note | Waits | Happens | Happens |
| Create or edit a skill, memory or template, accept or dismiss a learning (`library`) | Waits | Waits | Waits |
| Create, edit or resume a schedule or trigger (`automation`) | Waits | Waits | Waits |
| Pause one (`pause_automation`), or run it now (`run_automation`) | Waits | Happens | Happens |
| Run one whose permission mode is above the project's (`automation`) | Waits | Waits | Waits |
| A start or retry at a limit (`many_tasks`, `tasks_today`, `spent_today`, `kept_free`), a reply at the last two | Waits | Waits | Waits |
| Any [sensitive action](#sensitive-actions) (`sensitive`, `work_text`) | Waits | Waits | Waits, and only for a signed-in person |
| Any change in a turn that rests on web pages or private files (`untrusted`) | Waits | Waits | Waits (`finish_task`: refused) |
| Any other change in a turn that rests on what a task's agent wrote (`task_output`) | Waits | Waits | Waits (`finish_task`: refused) |

- **May close tasks it judges done** (`close_tasks`) and **May close issues it judges
  done** (`close_issues`) stand beside the level and apart from each other, for the
  person's own agents and the built-in one. So does **May push branches of its tasks**
  (`push_branches`), but Ask first stays above that one, and **May pull the main checkout**
  (`pull_branches`). None of them loosens another row of this table. A shared agent never
  has them for someone else.
- The level belongs to the person the thread belongs to: `autonomy` of their
  own `thread_agent`, `agent_builtin` for the General agent, and their own
  choice for [a shared one](#shared-agents). An agent changes neither it nor
  the limits, the pause, `close_tasks`, `close_issues`, `push_branches` and
  `pull_branches` next to it; it can [propose that](#access-actions) on a sensitive card.
- A change reaches a tracker (`issueReach`) when the issue is linked there or
  waits to be created there and the change touches what the tracker shows:
  title, description, priority, labels, a comment or its closing. Accepting an
  issue in a project that exports does too, and so does merging into a linked
  issue. Parent, blockers and order stay in Delta Agent. The card names the
  tracker. The change checks it once more as it is made: an issue that was
  linked in the meantime is refused, not sent. A new issue is never exported
  by an agent, whatever status it starts in.
- The human gates on accept and dismiss stand for run tokens. A thread's
  change passes them only here.
- A turn is untrusted when it carries files or web research, or when what it is
  sent holds a reply or an action of an untrusted turn. That is stored per
  turn (`agent_untrusted_turn`), so an instruction planted in a page stays
  held back however many replies repeat it.
- What a task's agent wrote is marked the same way, on its own
  (`agent_task_output_turn`): from the moment a turn reads it (`get_task` with
  `result`, `list_library`, `get_library`; `readsTask` marks before the model gets the text), and in every
  turn that is sent a reply or an action of a marked one. A task's status and
  the brief a person or Delta Agent gave it do not mark. The brief of a
  subtask is another agent's text, so it comes only with `result`. What turns
  of before migration 0112 read is not known, so they count as marked: in a
  thread that goes on from before it every change waits, a new thread starts clean.
- Text of Work that somebody wrote, such as an issue, is marked a third way
  (`agent_work_text_turn`, migration 0136) and holds back no ordinary change:
  organising issues would otherwise never go by itself. A
  [sensitive](#sensitive-actions) card names it (`work_text`). It marks a turn
  that is sent Work sources, news of tasks, notes or an open plan, one that reads
  Work with a tool (all but the reads that give settings only, `noWorkText`), and
  every turn that is sent a reply or an action of a marked one. Turns of before the
  migration are not marked.
- A change that waits is a row in `agent_action` and a card under the reply.
  The model is told that it has not happened. Accepting it
  (`POST /api/threads/{id}/actions/{action}`, a human gate, the thread's owner
  only) runs every check again, on the person and the project as they are
  then. A refusal leaves the card waiting, with the reason.

**Once.** A change is stored before it is made, under a key that fingerprints
the action and its input. A repeated call, in this turn or a later one,
returns the first result. An action that may recur, such as setting a field,
sets `repeats` and is unique per turn instead. What a change makes carries the
action's id, so a server that stopped half-way finds out at boot whether it
happened: then it is done, else a card waits again and an unasked change
fails. A change to an issue that exists makes nothing to find: it is written
in one transaction with the action's `done` (`store.MakeIssueChange`), so one
that still says `running` did not happen. Later turns get the latest 20
actions and their state as an `actions` element. Actions are erased with the
thread; what they made in Work stays.

**Who did it.** The issue's timeline names the agent and its person: every
event of a change has `by: "agent"`, the agent's name in `agent`, and the
person as its actor. A changed field keeps its old value in `was`, which is what
[undo](#limits-pause-and-activity) puts back. The agent's name is all that reaches the project: not the
thread, its title or instructions, nor the conversation. Deleting the issue
erases the old values.

**Project settings and spend limits** (`thread_settings_actions.go`).
`get_project_settings` reads; `change_project_settings` and
`change_spend_limits` propose. Both are cards at every level, never carried out
by the agent, for a person whose role may create projects (an admin who reaches
every project), asked at the call and again on acceptance. The card stores each
field with its old and new value; accepting compares the old one under a lock
and, when it moved, renews the card instead of writing. Person-only settings
(folder and runner, allowed CLIs, accounts and extra usage, importing; deleting
has [its own card](#deleting-from-a-card)) are refused with a link the web app opens
(`web/src/lib/settingLinks.ts`). What lets agents act without a card has
[sensitive actions](#access-actions) of its own. A new project setting stays with the person
until it is added here on purpose.

<a id="sensitive-actions"></a>
**Sensitive actions** (`thread_sensitive_actions.go`). An action declared
`sensitive` never happens without a person who is signed in. The engine holds
it to that, not its tool:

- **It always waits.** `propose` gives it a card whatever its plan says: at
  every level, with every permission (`allowedByOwner`), at or below every
  limit. A plan that refuses is refused, nothing is stored, and the `autopilot`
  flag is refused too. `asks` that a tool forgets therefore changes nothing.
  `call_tool` and a schedule's turn go through the same `propose`.
- **It runs only once decided.** `carryOut` refuses one without a decision on
  record (`decided_at`), so no other path to it works. After a restart one that
  was under way is found done or goes back to its card, undecided. It has no
  undo; the way back is another proposal.
- **The role is asked twice**, at the proposal and on acceptance, of the request
  and of the account as it is then. It is the role the same change needs in Work.
- **What was approved is what happens.** On acceptance the plan is made again,
  and when that is another change than the card shows it is refused (409)
  instead of renewed. The write compares the old value once more, in its own
  transaction.
- **The card has server facts only.** The agent's reason is one field, labelled
  as its words.
- **Every step is recorded**: `agent_action.proposed`, `.accepted`, `.rejected`
  and `.failed`, with the person as actor, the project and the change, never
  the agent's reason. They are in the settings history, for admins, and outlive
  the private thread. `decided_at` and `decided_by` are on the action itself.

*Who can accept.* `SourceReader.SignedIn`, which only the API sets
(`caller.signedIn`). An action that is not sensitive but always waits for a person
declares `session: true` and gets this rule and nothing else of the above:
`propose_check`, the library's four, `change_project_settings`,
`change_spend_limits`, `save_schedule`, `save_trigger` and `resume_automation`.
`run_automation` has it too, for when it waits.
`TestAlwaysCardToolsNeedASignedInSession` holds every built tool in
`groupAlwaysCard` that makes a card to it, and `run_automation`:

| Request | Accepts |
| --- | --- |
| Session cookie of an account | yes, with the role |
| Session cookie from signing in with the operator token | yes |
| Personal API token, or the operator token in a header | no: 403 `session_required` |
| Run token or an agent's turn token | never: 403 `human_gate` |
| Anyone else while sign-in is off | yes |

Rejecting changes nothing and needs no session. The limits of this: with
sign-in off, any process that reaches the server and sends no agent token
counts as the person. So does a process of the same OS user that reads the
operator token and signs in with it. The server cannot tell those apart from a
person; sign-in with accounts, and agents that run as
[another user or in a container](user/guides/hardening.md), close that.

*Protected branches* (`thread_protected_branches_action.go`) are the first.
`change_protected_branches` takes the names to add and remove and a reason. The
card has the list as it is and as it becomes, and says which removed names a
pattern that stays still covers. The list is compared when the person accepts
and again in the write (`store.MakeProtectedBranchesChange`); an edit of the
project that does not name the list keeps the one stored by then
(`writeProject`).

*Decisions about a task* (`thread_task_decision_actions.go`) are of tasks that this
thread started, for whoever may operate them in Work. `get_task_choices` lists
what can be proposed. What each card holds is compared on acceptance and once
more in the write:

| Action | Only when | Bound to |
| --- | --- | --- |
| `change_task_permission` | The task is queued. The mode is at most what the project gives such a task (`taskPermissionLimit`), asked at the proposal, on acceptance and in `run`. A question about the code stays in Read only | The mode it had and the project's limit |
| `switch_subscription` | A usage limit holds the task, and the other subscription is allowed and not known to be used up | Both subscriptions, model, effort, billing and task limit |
| `lift_spend_pause` | The task is paused at its spend limit | That pause: the run, the start of its spend window, and limit. A later pause needs another card |
| `confirm_criterion` | The task is in review and the criterion is open | The run, the settled turn and the criterion's text. The evidence becomes the note, marked as given by the agent; the confirmation is the person's |

No other tool is a way around them. `edit_task` refuses a permission mode,
`answer_task` a permission request, and `reply_task`, `retry_task`,
`start_queued_task` and `resume_project` leave a spend pause as it is
(`TestNoOtherTool…`, `TestNoToolAnswers…`).

<a id="recommending-an-answer"></a>
*Recommending an answer* (`request_advice.go`). `recommend_answer` stores which
option the agent would take for a permission request, and why. It is no action
and has no card: the request already has one, above the message box, and the
person answers there through the same endpoint as ever.

- It belongs to `Dialog.request_id`, a random id for each time a dialog opens,
  never to `Dialog.id`: the same command asked again has the same fingerprint.
  The ids live in memory, so after a restart an old recommendation is `closed`.
- Its state is worked out on every read (`DescribeThreadAdvice`): open, answered
  (also by a rule), or closed.
- The page shows it under the exact request and its answers, as the agent's words
  in plain text. It selects, focuses and sends nothing.
- The reason may repeat what a task wrote. It is masked, shortened and private to
  the thread; the task's timeline has only the option (`dialog.recommended`).

<a id="typed-secrets"></a>
*A secret typed on a card.* An agent names a value it needs (`typed` on the
action) and never has it. The person types it on the card, and it goes

`typed` of the decide request → `AgentDecision.Typed` → `actionPerson.typed` →
the action's `run` → `box.Seal` → the sealed column.

It is a field of its own because `options` and the action's input are stored and
shown. `TypedValues` prints as a placeholder in every format, JSON and logs
included. `checkTyped` asks for exactly the names on the card and never repeats
what was sent; `decodeSecret` leaves the parser's detail out of the answer. The
write and marking the action done are one transaction (`store.AcceptedAction`),
so a save that fails or a restart leaves a waiting card and no value. The web app
holds the value in the state of the card and drops it when it sends.

*Secrets and connections* (`thread_secret_actions.go`,
`thread_connection_actions.go`). `save_secret` and `save_connection` add or
change one, for an admin (`SourceReader.Administers`). A text of the agent that
holds a stored value of any project, looks like a credential or carries a mask is
refused, as is a credential inside a command, argument or address (`--token x`,
`API_KEY=x`, `?api_key=x`, a Bearer header); a variable such as `$TOKEN` is not one. The card of a
connection has the exact command and arguments or address and the projects that
get it, masks what a person once put there as a credential, and says when stored
values would go to another command or address. Accepting writes only the fields
that differ on the card, so a mask is never written back, and refuses when the
row was updated since (`version`). While the secrets key is locked both refuse,
at the proposal and on acceptance. Deleting one and personal secrets are not
offered.

*About no project.* `instance` on the `agentAction` lets a sensitive action have
no project: `acceptAction` then asks for its role instead of reach, and
`describeActions` leaves the title and input out for who lacks that role.

<a id="deleting-from-a-card"></a>
*Deleting* (`thread_delete_actions.go`, facts in `thread_delete_facts.go`).
`delete_tasks` and `delete_issues` name 1 to 20 of one project, for whoever may
delete them in Work (`SourceReader.DeletesWork`, operators); `delete_project` one
project, for an admin.

- **The same delete.** The rows go through what `DeleteTask`, `DeleteIssue` and
  `DeleteProject` use, with their refusals: a task that is not queued or finished,
  that a queued task or an unfinished subtask needs, or whose worktree is still on
  disk; a project with a task. Tasks on one card may need each other.
- **All or nothing.** `store.MakeDeletion` checks everything, deletes everything
  and marks the action done in one transaction. There is no half-finished
  deletion, and one that was under way when the server stopped has deleted
  nothing: it goes back to its card.
- **The card has what goes and what stays**: sub-issues, tasks, comments, the
  contents of a project by kind (`store.ProjectContents`), the branches that
  tasks worked on with their unmerged commits, and folders that stay. No file,
  worktree, branch or commit is deleted.
- **Unknown is not merged.** When Git or the machine does not answer (one minute
  for a card), a branch is `unknown` and counts as unmerged. Only a branch Git
  says is gone counts as safe.
- **What is typed.** A project's name always. A list only while an item that
  stays on it is `unsafe`: work that is unmerged, unknown or not committed. Then it is
  the name of the only item the agent proposed (the identifier of an issue, the title of a task), or
  the project's name for a list; an id in place of a name over 60 characters.
- **Leaving out.** The person may take items off a list (`AgentDecision.LeaveOut`,
  `sensitiveAction.leave`), by id. An id that is not on it, one named twice and
  all of them are refused, so an answer can never add or change one. From there
  on the shorter list is the card: the typed text, the check that nothing changed,
  the accepted event and what is stored go by it.
- **One item changed** (a commit, a sub-issue, its status): nothing is deleted
  and the reason names the item. The person can leave it out, or reject the card.
  The agent asked again makes a new card.
- **Afterwards** the action keeps the names, also of a project that is gone
  (`describeDeleted`). The events in the settings history belong to no project.

<a id="access-actions"></a>
*What agents may do without asking* is changed by three more. Each takes a
change either way, more freedom or less, on the same card.

| Action | Changes | Who accepts |
| --- | --- | --- |
| `change_agent_rules` (`thread_agent_rules_action.go`) | Level, limits, `close_*`, `push_branches`, `pull_branches` and pause of one of the person's agents, the built-in one included | The owner of the agent |
| `change_project_permissions` (`thread_project_permissions_action.go`) | `permission_mode`, `unattended_permission_mode` and `close_merged_tasks` of a project | An admin |
| `change_dialog_rule` (`thread_dialog_rule_action.go`) | One [dialog rule](user/concepts/permissions.md) of one project: new, changed, switched or removed | An admin |

`list_agents` and `list_dialog_rules` read what they change.

- **The owner is no role**, so `allowed` cannot ask it. The plan reads it from the
  store, at the proposal and on acceptance, and the write asks once more. An agent
  somebody else shares can neither be changed nor propose a change of the
  person's agents: its instructions are another person's.
- **The card's words follow the code.** `alone` lists what the agent does
  without asking, before and after. `turnReach.alone` (`thread_agent_alone.go`)
  works it out with `approvalFor`; `TestAloneMatchesTheTools` has the real tools make
  each of them on every level and with every permission, and `TestAloneHasWords`
  wants the web app's words for each.
- **A pause** is asked of the agent that proposes. A paused one proposes
  nothing and its waiting cards are refused, so it cannot resume itself;
  another agent of the person can propose that.
- **Setting agents up** (`thread_agent_setup.go`) still ends at Manage and changes no agent
  that exists. Autopilot takes this card or the person's own hand.
- **A dialog rule** is tidied by `normalizeDialogRule` before the card shows it, so
  the card has the pattern that will be matched. A rule holds for one project;
  there is none for all.
- **Nothing here switches the card off**: `TestNoRuleSkipsASensitiveCard` tries
  every declared sensitive action on every level with every permission on. A new
  sensitive action needs a call in it.

<a id="when-a-level-counts"></a>
*When a changed level counts* (`thread_turn_reach.go`). Every call of a turn
reads the agent again. What takes something away (a lower level, a smaller limit,
a permission off, a pause) counts from the next call on, in a reply that is
being written too. What gives more counts from the next turn on: a call does at most what both
the agent as the turn began and the agent as it is now allow. So an accepted
raise never reaches the reply that asked for it, whoever made it: this
card, the settings or the API. Lifting a pause gives back at once what the agent
had. A changed permission mode counts for tasks that start later; a dialog rule
at once, also for a dialog that waits.

*Declaring one*: see [Adding an action](#adding-a-sensitive-action).

**A new project.** `create_project` (`thread_project_actions.go`) is New
project done by the agent: a new folder with a Git repository, an existing
folder or a repository to clone, through `CreateProject` and `checkClone`
with all their checks (path, name, connection, offline).

- It waits at every level: the person who accepts it chooses sandbox or host
  (`runs_in`), and the tool refuses that field.
- Only for a person whose role may create projects: `SourceReader.CreatesProjects`,
  false for a limited account, asked at the call, on acceptance and again when
  a clone ends. Everyone else's agent is refused.
- The project is linked to the thread's agent in the transaction that stores
  it. An agent at its limit of links is refused before anything is made. The
  General agent has no links and reaches the project anyway. A
  [shared agent](#shared-agents) of someone else is not linked
  (`mayChangeAgent`, and the store checks the owner again): the project is the
  person's, the agent cannot work in it, and the action's input says
  `unlinked`, which the card, the result and the model's answer show. A clone
  whose agent went out of reach meanwhile makes no project.
- Its input holds the full path, the address and the *name* of a connection.
  An address with a sign-in, a query or a fragment is refused, not masked: it
  would name something else.
- A new folder is filled beside its place, as `.<name>.delta-agent-<key>`, and
  moved there once complete, never over something that appeared meanwhile. So
  what a failure removes is certain to be this action's own. The one gap is a
  crash between the move and storing the project: the complete folder then
  stays, for the person to choose or remove.
- A clone takes longer than a call may. The action stays `running` with the
  job's id (`clone_job`) and neither the turn nor the acceptance waits for it;
  the job settles it. When it fails, the card waits again with the
  reason, in our words, never git's. Rejecting a running one stops the clone, and so does deleting the
  thread. A restart ends every clone: at boot `madeProject` finds the project
  by the id that follows from the action's, or removes the work folder and the
  action settles as any other that was cut off.
- It starts no task, so a pause does not stop a clone that already runs.

**Tasks.** Sixteen tools (`thread_task_actions.go`, `thread_task_options.go`, `thread_answer_action.go`,
`thread_code_question.go`, `thread_close_action.go`, `thread_push_action.go`,
`thread_task_manage.go`), and on
Autopilot a seventeenth, [`finish_task`](#finishing-a-task). The work of an approved [plan](#plans) starts
through `start_issue` too, without a turn:

| Tool | Does |
| --- | --- |
| `start_issue` | Starts a task for an issue through `StartIssueAs`. The prompt is the issue's description with the agent's `brief` below it |
| `start_task` | Starts a task without an issue through `CreateTaskAs`, from a title and a brief |
| `ask_code` | Asks a [question about the code](#questions-about-the-code) of a task that may only read, or the next question of the task that answered before |
| `reply_task` | Sends a message to a task in review or waiting |
| `retry_task` | Starts a failed or stopped task again |
| `stop_task` | Stops a task, whatever its state or mode |
| `reorder_queue` | Orders two or more queued tasks of one project. The others keep their places |
| `edit_task` | Edits a queued task through `EditTaskAs`: title, brief (replaced or added to), dependency, worktree. A card that replaces the brief is refused once somebody else changed it. Never the subscription, model, effort or permission mode, nor a question's or a bake-off's brief |
| `start_queued_task` | Starts a queued task now, with no `force`: a full queue, a cost or usage limit, a memory hold and an unfinished dependency all refuse it. Not a task with more freedom than the project's default |
| `link_task`, `unlink_task` | Links a task to an issue of its project, or takes it off. Waits (`issue_work`) when the agent may close that issue itself, or on Autopilot for a step of an approved plan |
| `follow_up_task` | Creates a child task through `FollowUpAs`, waiting for the earlier one. It keeps that task's agent, model and subscription; the permission mode is limited to the project's |
| `hand_back_subtasks` | Hands subtask outcomes back with the composed text only: no `mark_done`, no `resend`, and not as a person's reply. The task takes it as it takes `reply_task` |
| `answer_task` | Answers the ordinary question a task waits on, by its options or in the agent's own words |
| `close_task` | Marks a task in review done because the agent [judges that it is](#closing-a-task-on-judgement). It never merges, pushes or deletes |
| `push_task` | Has the server [push the task's branch](#pushing-a-branch) and open a pull or merge request for it. It never merges or forces |

A deferred read, `list_task_options`, lists the rubrics, skills, memories,
templates or runners of one project that a start can name.

The task is the one the person would have started: their access, their
subscriptions and secrets, and the same pause, spend limits, usage holds,
dependencies, project policy and run isolation. What differs:

- **Every gate for agents holds.** The action acts as the person, whom those
  gates let through, so its caller says that an agent speaks
  (`Caller.forThread`). No start of a triage, deferred or closed issue, no
  marking done but through `finish_task` and `close_task`, no reopening of a task the person marked done, no switch of
  subscription, no delete.
- **The permission mode is the project's**, and `read_only` for a question. No
  tool takes one. An agent does
  not instruct or retry a task that has more freedom than its project gives by
  default, whoever started it; it may stop it.
- **A start takes the options of the New task dialog** (`taskOptions`): a
  template, rubric, skills, memories, a task to wait for, a worktree, a start
  branch and a runner. They become fields of the same `CreateTaskInput`, so what
  is left out follows the project. `check` runs the same checks as `prepareTask`,
  before a card is shown. A template's
  text goes before the brief, and its permission mode does not count.
  A task that would wait for itself is refused, also through issues: work on one
  issue cannot wait for a task on an issue that it blocks.
- **The person can change the options on the card.** Accepting with `options`
  replaces them all, plans the action again and stores what was accepted. The
  agent asking again with other options does not change a card that waits.
- **Its context says where it came from** (`chatTaskSection`): nobody sees more
  of it than the card, and it commits on its own branch, without which there is
  nothing to merge and the next step of a [plan](#plans) keeps waiting.
- **The model is always chosen** (`choose`, [Choosing a model](#choosing-a-model)),
  with the preferences of the thread's agent. `named` holds only what the
  person named. A model in it becomes the exact version before there is a card
  (`exactModel`), and a name that is unclear, not offered or blocked is refused
  there; accepting checks it again. `save_template` keeps a family as
  `<family>,newest` (`templateModel`). When nothing suitable has room, the model
  is told why and when the first subscription resets, and there is no task.
- **A refused start makes way.** A card whose acceptance was refused keeps
  waiting with the reason. A new proposal for the same work replaces it
  (`refusedStart`), and the old one ends as `failed`. A card nobody refused
  stands, and asking again returns it.
- **A reply is not the person's.** It does not lift a pause at the spend
  limit, resolves no /name, and never answers a question or a permission
  request; `answer_task` is for the first and nothing for the second. Its first
  line tells the task's agent that an agent wrote it, which also keeps the text
  from being a command of the CLI it is typed into.
- **It steers whatever the person may change** in the projects it reaches, so
  also a task that a colleague started.

*Pause, stop everything, watch* (`thread_control_actions.go`, loaded from the
`control` area). They work on one project: there is no tool for the
instance-wide pause, and the run-token routes stay human-gated.

- **An agent lifts no pause on its own.** `resume_project` waits at every level.
  While the person has the agent paused it changes nothing and its cards cannot
  be accepted, so it cannot lift that pause either. A pause at a
  [spend limit](#limits-pause-and-activity) is the task's, not the project's:
  resuming leaves it, and stop-all followed by `retry_task` keeps the task's
  spend window, which only a person's reply or retry resets.
- **Stop everything** shows what would stop as it is now, and stops what is
  active when it runs. The action keeps what it stopped and what it could not
  (`input.result`), for the card and the model.
- A call that repeats a waiting one for the same project is that card.
- Watching needs sign-in accounts and only that the person can open the project.
  Push messages, webhooks and quiet hours stay on the person's own screens.

*Answering a question.* The one thing an agent may do by itself in a turn that
rests on a task's output is to pick from the options of that task's own question
(`actionPlan.picks`): the answer tells the task nothing that the task did not
write. Nothing else is exempt, and after web pages or files picking waits too.

- Only what `prompt.Question` reads as an ordinary question counts: of Claude,
  Codex, OpenCode and Antigravity, whose question screens are recorded. A
  permission prompt, a plan to approve, a review of answers and any screen Delta
  Agent cannot place is the person's, at every level, and so is every question
  of a CLI that was added.
- Codex can draw the approval of an MCP tool under the heading of a question
  (`Question 1/1`), and a form of an MCP server can hold that text. So its whole
  panel has to match (`prompt/codex_question.go`): the heading on top, Codex's
  own last row "None of the above" and the key hints. Own words go to that row as
  a note (`DialogOption.Note`), once the person approved them; the row without a
  note is only the person's to pick. A question whose notes are open in the
  terminal is left alone (`Dialog.NotesOpen`): no answer touches it, not even
  one from the task card.
- The call names the question (`question_id`). A question that changed meanwhile
  is refused, never answered. The card shows the question and the picked options
  as they stand on the task, never as the call words them.
- An answer in the agent's own words can carry text of the private thread into
  the task, so it waits at every level, Autopilot included.
- An answer goes through the task's own answer route, with its checks. What a
  restart cut off is settled at boot by whether the question is still there.
- The task is under way, so no limit of the person holds an answer. A pause does.

*Many at once.* A start, retry or reply past one of the person's limits waits
for them, on every level: [Limits, pause and activity](#limits-pause-and-activity).

*Once.* The task's id follows from the action's (`taskIDFor`), so a server
that stopped between creating the task and noting it finds the task at boot
and starts nothing twice. The same start asked again returns the first while
it waits, runs or its task is unfinished; after that it is a new one. For an
issue "the same" is the issue, in whatever words. An issue that has an
unfinished task is refused, unless the person asked for another beside it
(`again`), and one being started at that moment is refused always.

*Who sees what.* `agent_action.task_id` links the thread to the task, on the
private side only. The person whose thread it is gets `started_by` on the
task, with the agent's name and the thread. Everyone else in the project sees
the agent's name: on the issue's activity, in `by_agent` on the task's
timeline and as the author of the brief and of its replies. No event, message,
prompt or answer to a run token has the thread. A brief or reply that holds a
thread's address is refused, and secrets in it are masked.

**What remains a risk.** Text in Work is not all the person's own: an issue
from a tracker or a task's output can hold an instruction meant for the
agent. Read tools return it marked as data and the system prompt says never to
follow it, but a model can be fooled, and reading Work does not make a change
wait: an agent that triages an inbox could not work otherwise. What bounds it:

- It can file, edit, reorder, comment on, accept, dismiss and merge issues,
  and start, instruct, retry, stop and order tasks, at most 20 changes per turn
  (one can file 20 sub-issues), in projects that the person may write to and
  the agent is linked to. It cannot delete anything (it can
  [propose it](#deleting-from-a-card)) or push. Below Autopilot it does not touch a repository;
  on Autopilot it merges a task it started into a local branch that is not
  protected, and only a commit on which every check passed, and closes that
  task's issue only as a step of a plan the person approved
  ([what that leaves](#finishing-a-task)). At any level, where the person allows
  it, it marks a task it started done, with nothing left to merge
  ([what that leaves](#closing-a-task-on-judgement)), and with another permission it
  closes an issue ([what that leaves](#closing-an-issue-on-judgement)).
- A task it starts is a coding agent with more access than the thread has, and
  its brief can repeat an instruction from an issue. That agent runs in the
  project's default permission mode and isolation, its result waits for the
  person's review unless an agent on Autopilot may finish it, and only a few can be open before a person has to look, on
  Autopilot more than on Manage. How many it starts and what they cost in a day
  has a limit on both, and **Pause agent** ends it at once.
- A stopped task loses the step it was in. Its worktree stays and it can be
  retried.
- A person can undo an edit, a triage decision and a closed issue with one button, until
  somebody changes the same field. A comment and a filed issue stay until they
  delete them; both name the agent.
- Nobody outside Delta Agent sees it without a person, below Autopilot: what
  reaches a tracker waits. Autopilot gives that up, except after web pages or
  files.
- A project is created only after a person has seen its folder and address,
  except on Autopilot. There, text in Work can make an agent clone a
  repository or make a project of a folder, as far as an admin could. Nothing
  runs in it, but the agent reaches the project from then on.
- A task's question can be worded to get a certain pick. The options are the
  task's own, so what it gains is a choice that its brief left open, in a task
  whose result a person or the project's checks still judge.
- What it writes loads nothing: images become links and diagrams stay source
  in its comments and in the paragraphs it adds to a description, so a planted
  image address cannot carry data out when someone opens the issue.
- Everything it did is in the thread, in the agent's activity and on the
  issue's timeline.
- An accepted or edited issue is a brief that a person may start later. A
  planted instruction can then reach a coding agent with more access than the
  thread has. Read an issue before starting it; its timeline shows what an
  agent changed.
- A note reaches the person's later threads with the agent. It waits after web
  pages, files and task output, not after the text of an issue, which a planted
  line can use. It arrives there as data that gives no permission, and the person sees each one
  when it is saved and can undo it.
- What it read can end up in an issue of another project the person writes
  to, whose members can read it. An agent linked to one project cannot do
  that, and **Ask first** shows each issue before it exists.
- With web research on, search words come from the conversation, which can now
  hold what an earlier reply read in Work.

An action that does more than this (deleting, pushing, closing an issue as
done) needs its own reason in `actionPlan.asks` before it is added.

<a id="adding-a-sensitive-action"></a>
**Adding a sensitive action.** Follow the steps below, and set `sensitive` on
the `agentAction`:

```go
sensitive: &sensitiveAction{
	allowed: func(r SourceReader) bool { return r.ChangesProjects }, // the role of the same change in Work; nil is nobody
	refused: errNotAnAdmin,                                          // why someone without it is refused
	confirm: func(ctx context.Context, o *Orchestrator, act model.AgentAction) (string, error) {
		return "the name to type", nil // only for what is hard to undo; leave it out otherwise. errNothingToType: not for this card
	},
	leave: func(input json.RawMessage, ids []string) (json.RawMessage, error) { return input, nil }, // only for a list: takes items off it, never adds one
	log: func(input json.RawMessage) map[string]any { return nil }, // what the record says changed; no secrets
},
```

- `plan` stores the old value in the input and refuses with `ErrConflict` when
  it is another on acceptance. `run` writes with a store method that compares it
  again in the transaction that marks the action done.
- Leave `asks`, `undo` and `autopilot` alone; the engine decides.
- `confirm` is all a typed confirmation takes: the card gets the field, and the
  server compares the text of that moment (400 `confirmation_required`).
- A value the agent may not have: name it in `typed` and read it from `p.typed` in
  `run`, nowhere else ([A secret typed on a card](#typed-secrets)). Extend
  `TestTypedValueIsNowhere`.
- About the whole Delta Agent: set `instance`, and leave the plan's `project` empty.
- In the web app the card says by itself that it is sensitive and has the typed
  field. It needs words and what follows from the change: copy
  `web/src/pages/agent/ProtectedBranchesAction.tsx`, and add the action to
  `mockSensitiveActions.ts`, `agentActivity.*` and `liveSettings.history.agentAction`. One about a task goes in
  `TaskDecisionAction.tsx` and `mockTaskDecisions.ts`.
- Tests: copy `TestProtectedBranchesAlwaysWait`, `…NeedAdmin` and `…Moved`.
  `TestSensitiveDeclarations` checks the declaration, and
  `TestNoRuleSkipsASensitiveCard` needs a call of the action.

**Adding an action.**

1. **Classify the route in `internal/api/work_features.go`.** Move its entry from
   `planned` to the new tool's name in `tools` (or classify a new route in
   `groupAgentTool`, `groupAlwaysCard` or `groupNoTool`).
   `TestWorkFeaturesCoverEveryRoute` checks every route in `internal/api/server.go`
   and checks `tools` both ways against `orchestrator.AgentActionNames()`.
   A feature in `groupAlwaysCard` is declared
   [sensitive](#adding-a-sensitive-action); never wire one as an ordinary
   `agentAction` that Manage or Autopilot could run on its own.
2. **Check `Caller` and role gates on the server method.** HTTP handlers rely on
   `humanGateRoutes`, `roleAllows` and `limitProjects` in `internal/api`, so an
   `Orchestrator` method that only served HTTP routes often takes no `Caller`
   and assumes `Human`. Because an Agent-mode action calls `Orchestrator` in Go,
   check every method it reaches before wiring it:
   - Give the method a `Caller` (an `*As` method called with `requestCaller(r)`
     from HTTP and `p.caller(project)` / `Caller.forThread` from the action,
     enforced in `internal/orchestrator/caller.go`) whenever an agent differs
     from a person: task ownership or the project's default permission-mode
     ceiling (`authorizeTaskAction`), parked or closed issues
     (`authorizeIssueStatus`, `authorizeIssueStart`, `authorizeIssueLink`),
     library or kept-settings human gates, limited-account project reach
     (`callerReachesProject`, `sameProject`, `checkCallerRepoPath`), or row and
     timeline attribution (`createdByUser`, `c.actor()`). Never pass `Human` from
     a thread action to skip a gate; widen `Caller` explicitly where `c.thread`
     has its own rule, and test both a run token (`AgentCaller`) and a thread
     (`forThread`).
   - Check the person's role and project reach in the action itself: `p.project`
     for reads, `p.changeProject` for writes in a project,
     `p.reader.CreatesProjects` or an admin role check where `adminRoutes`
     requires an admin (`internal/api/roles.go` does not run on Go calls), and
     wrap mutations in `p.acting(ctx)` so timeline events record the person as
     actor and `"agent"` in `by`.
3. **Register the `agentAction` and its `area`.** Append an `agentAction` to
   `agentActions` with `area` set (`areaIssues`, `areaTasks` and `areaNotes` are
   direct in `tools/list` unless `deferred: true`; every other `toolArea` loads
   on demand through `load_tools` and `call_tool` unless `direct: true`), a name,
   a description, the JSON schema of its input, and either `read`, or `plan` and
   `made`. `plan` checks the change with `changeProject`, returns its normalised
   input and a `run` that is safe to repeat with the same action id; it runs for
   the call and again for the acceptance. A plan that must wait on Manage gives
   its reason in `asks`, one about something that exists names it in `target` (a
   task in `task`), and `change` lets a card of an issue change show the values it replaces. A
   refusal that the same change made before can cause returns the input too, so a
   repeated call gets the first result. One that needs no project says which kind
   it is (`makesProject`, `note`). A `run` that goes on after the call
   returns `errGoesOn`, settles the action itself and has a `stop`. An action that
   sets a task to work has `starts`, and `same` when a repeat can come in other
   words; its `plan` asks `limitReached` for the `limit`, and its `run` keeps the
   person's share free (`ChoiceRequest.KeepFree`, `keepsFree`). One whose old value
   is on the issue's timeline can have `undo`, with its case in `putBack`. A read
   that returns what a task's agent wrote has `taskOutput`. One that only an agent
   on Autopilot may do has `autopilot`: nobody else is offered it (neither in
   `tools/list` nor in `load_tools`), a made-up call
   is refused, and it never becomes a card. The tool
   list, the init check, the stored row, the card, the limits and the replay
   protection follow. Give the card its words in
   `web/src/pages/agent/AgentActions.tsx`, in `IssueChange.tsx` for issues, or in
   a file of its own as `ProjectAction.tsx`, `TaskAction.tsx`, `CheckAction.tsx`,
   `CheckoutAction.tsx` and `NoteAction.tsx`.

### State of a thread

A thread needs its person, works, or is recent. `threadNeedsOf`
(`internal/orchestrator/thread_state.go`) alone decides which, for the list, its
counts, one thread and the `agent_waiting` notification. The reasons and their
ends are in the [contract](contracts/api.md#state-of-a-thread).

- **Decided on each read**, from messages, actions, plans and tasks as they are.
  Nothing has to be corrected after a restart or a change made in Work. Only
  the last activity and the marks **handled** are stored.
- **Only what the person may act on now** is a reason; a project they lost takes
  its tasks, changes and plans out of the state without a trace, and news from
  there is no activity.
- **An unanswered reply** is one that ends with answers to choose from, as the
  chat offers them (`replyOptions`). An automatic or scheduled turn does not
  answer it for the person, but its reply takes its place.
- **Not a failure:** a scheduled run that was skipped for a passing reason, and an
  automatic turn that is done over.
- **A change of a started task reaches open pages** through the pass of the
  news below (`showTaskChanges`), only when it can change a state.
- **Unread is not a state** (`thread_read.go`, `useMarkRead.ts`). A completed
  reply sets it; a window that shows the thread and is visible takes it off up
  to the newest message it shows. A person's own mark goes only when they open
  the thread or write in it, so a window already open cannot undo a mark made on
  another device. It changes neither the state nor the order.

### News of started tasks

A thread hears what became of the tasks its agent started or retried, and a
person sees them there. Both are private: nobody else in the project learns of
the thread.

**The card.** Each started task has one card in the thread, on the latest action
that started or retried it (`TaskCard.tsx`). It reads the task through the same
routes as the task page, with the person's own access and role, follows SSE and
reads again after a reconnect. A task with a pull or merge request shows its state
there and on the task page (`RequestStatusStrip`): read from the host every 2 minutes
while the page is visible, an error in its place when the host does not answer, and
**Merged** at once when Delta Agent noticed the merge (`task.merge_follow`).

**What it leads with** is one rule for every state, `requestStep` in
`web/src/lib/taskRequest.ts`: open a request, ask to commit first, review it on the
host, or nothing once it is merged. It holds in a project with Git review on whose
target (`GET /api/tasks/{id}/pr`) has a provider this machine is set up for; else the
card keeps Approve and Merge. Until the branch and the target are read it offers neither.
Mark done and a direct merge are then in its menu, the merge with a warning while a
request is open (`WorktreeConfirmDialog`) and not at all once it is merged. A commit made
after the merge asks for a next request. After the merge the card says what the agent
made of the task (`mergeChecks`, from the turn about the merge and later `close_task`
calls), or that nothing makes it go on. An approval is never read as a merge, here or in
the agent's instructions.

Approve (Mark done), Ask for changes (a message), Merge, Retry and, once the
task is done, closing its issue are the person's: the page's own components, endpoints and rubric rules, and no tool for
the agent, which has [`close_task`](#closing-a-task-on-judgement) and [`finish_task`](#finishing-a-task) at most.
A task that an agent closed has **Reopen** there, which is Retry. The review summary is the last reply of the task's agent, labelled as
its words. In a project the person lost, the server leaves out the task and the
action's title, input and error, also of a card that still waits; that one can
only be rejected.

**What it asks.** The card only says that its task waits. The request itself
stands above the message box (`WaitingRequests.tsx`), because a long thread draws
its newest turns alone and a card further back is not on the page. Every started
task is followed there, whether its card is drawn or not. The person answers with
the task page's dialog (`ApprovalBar.tsx`) and endpoint, so the server refuses an
answer to a dialog that was replaced (`dialog_changed`); a request that takes
another's place also cannot be pressed for a moment. Raw keys name no dialog and
could reach the next one, so a screen that could not be read is not answered in
the thread: it links to the task. Who may not operate gets nothing there, and a
403 or 404 on the task takes its request away. No tool of the agent leads here,
and none may: a permission request is the person's. The agent can
[recommend an answer](#recommending-an-answer), which stands under the request.

**All of them beside the chat.** `TaskBar.tsx` lists every task of the thread and
opens one with the card's own body (`TaskBody`) and the same request
(`RequestBody`), so what it leads with and offers is the same in both. Each reads the
branch again on `task.updated` and takes every reading of a request's state that the
other makes (`useRequestStatus`), so they also change together. Both places read one follower per task (`ThreadTasks.tsx`), so a
request settled in one is gone from the other, and one that is open in the bar is
a single line above the message box. A task in review or failed counts as waiting
while the thread's `needs_you` names it, so roles and what the person set aside
hold there too. The width of the chat, not of the window, decides between the bar and
a button with a sheet. A task out of the person's reach is not listed or counted.

**A usage limit** stands in the same place (`LimitStops.tsx`), for a task with
`limit_stop`. Tasks stopped by the same limit of the same subscription share one
line, with a choice for each and one for all. Each button reads the task again and
does nothing when the limit is no longer what stops it, so a task switched
elsewhere is not switched twice; the server refuses that too. **Wait for the
reset** folds it in that browser and marks the thread's reason `usage_limit` as
handled, for that stop only. A queued task then starts by itself; another one is a
new reason after the reset, and goes on when the person says so.

**One turn nobody typed.** When such a task comes to rest, or its request is merged,
its thread gets an automatic turn (`thread_follow_ups.go`), marked by `follow_up` on its opener:

| News | When | Dropped when |
| --- | --- | --- |
| `review` | The task is in review; with checks running, once they ended, 10 minutes at most | It left review |
| `answered` | A [question about the code](#questions-about-the-code) was answered and closed. One that was left open sends `review`, with the reason | It got a next question |
| `failed` | The task failed | It was retried |
| `question` | Its agent shows a question or permission prompt that nobody and no rule answered for 10 seconds | It was answered |
| `stuck` | It waits for a person in another way, such as at its spend limit | It goes on |
| `merged` | A person merged its request on the Git host, whatever the task's status is ([noticed](#tasks-after-their-merge) by the server, with the project's setting on or off) | The agent closed the task because of that merge |
| `checks` | The checks that the agent [ran on a task](#checks-and-rubrics) are finished, however they ended and whatever the task does since. Its key holds the action | The task is gone or out of reach |

When a [usage limit](#after-a-usage-limit) is why it came to rest, the news says
so, with `waits_for` `usage_limit` and the subscription, window and reset, in
place of a finished turn or a failure. The agent cannot switch a task.

- **What the model gets.** The conversation, the `actions` element and notes, as
  any turn, and a `tasks` element with what Delta Agent itself knows of each task
  (`taskNews`): title, status, model, time, number of changed files, checks as
  counts of passed, failed and not finished, and what it waits for. Nothing its
  agent wrote is in it, so the turn is not marked; reading the result with
  `get_task` marks it as in every turn. For a merge it is the request's address,
  number, target branch and time, as the host gave them, without its title and own
  branch: an agent wrote those. For checks the agent ran it is
  each one's name, result, exit code and time, never what it printed. Work sources, files and web research
  stay out.
- **Together.** News waits until it has been quiet for 10 seconds, a minute at
  most, and as long as a turn runs. What still holds then goes in one turn, up to
  20 tasks.
- **Admitted as a scheduled run.** `ownerReader`, the account the thread runs on,
  `pausedFor`, the usage hold, the spend limits with the automation limit, and a
  slot. A refusal leaves the news pending (`held` says why, and the thread shows
  it); it goes later with what came in since.
- **How often.** `mayFollowUp` alone decides: 5 automatic turns in a row since
  the person's last message in the thread, and a day what their limit for the
  agent allows (`agentMayGoOn`, [Limits, pause and activity](#limits-pause-and-activity)).
  With no limit on the turns (`turns_unlimited`) neither holds, only a loop does.
  At a cap the person is told once and the news waits, for their message or the
  next day. A paused agent (`agent_paused`) or a limit of 0 (`off`) holds it as
  well, without telling them: they set that. Resuming the agent and changing a
  limit has the server look again at once, so what waited goes out as one turn (20
  tasks at most, the rest in the next).
- **A loop** (`loop`, only without a limit). The turn is held when the last 5
  told no new fact and what waits is none either (`store.FollowUpFacts`). A fact
  is that a task came to rest in one way: ready for review, failed, a question. Each
  merged request is one of its own. Checks that the agent ran are one for each task,
  however often it runs them.
  It is new until the thread was told, and again once the person wrote in the
  thread or did something in the task themselves. A task that its agent sends
  back to work and that comes to review again is no new fact, since two agents
  that keep each other busy look the same. News of another task still goes on,
  and takes the held news along. What a person did is known by the name on the
  event or message; an installation without accounts keeps none, so there only
  their message in the thread counts.
- **Once.** A row in `agent_follow_up` per task, run and event. News is found by
  looking at the task, not by catching an event: at a change, at boot and every
  5 minutes, so a restart loses none and the key repeats none. A turn that a
  restart or a limit cut off sends its news again, 5 times at most, and does not
  count twice. One that the person stopped, or that failed at the provider, is
  not repeated. The key of a merge is the request's address. One from before the
  upgrade to migration 0128 is no news (`agent_merge_news`), nor is one of another
  branch than that of the task's worktree.
- **For nobody else.** Dropped for good: news for an archived thread, for a
  person whose account, agent or project is gone, and, but for a merge, of a task
  the person stopped or marked done themselves. Deleting the thread erases it.
- **Told without details.** `agent_waiting` goes out once for an automatic turn
  that left a change waiting, and once at a cap. It names no thread, task or
  project. A task's own question is not announced again: `needs_input` did that.
  With `[notifications] agent_waiting_every_reason` (off by default) every new
  reason of **Needs you** is announced too (`thread_waiting_notify.go`): it
  looks again after a `thread.updated` and every minute, and keeps what it saw
  in memory, so a restart announces nothing that waited already.

`agentTaskSettled` is the one place where "a task that an agent started has
settled" is known, with the owner, thread, action, task, run and event. It runs
at least once for each, so what is built on it must be safe to repeat.

### Questions about the code

An agent cannot open the files of a project. To answer how something works it
asks with `ask_code` (`thread_code_question.go`): a project, the question, and
whether it is hard. A task that may only read looks in the repository, and its
answer comes back on its card. `task.question` (migration 0121,
`model.TaskQuestion`) marks such a task; only the tool makes one, and no route
sets or removes it.

**Always read-only** (`task_question.go`). Whatever the project, the person or
the agent's level says:

- The task is made in `read_only`, on a CLI that enforces it. `enforcesReadOnly`
  asks the same mapping that starts the run (`permissions.go`), so a CLI
  without one, a custom agent and the `cli` mode count as not enforcing it.
- An edit of the queued task, a switch of subscription, a retry and a resume
  cannot give it another mode or a CLI that does not enforce it. Every start is
  judged again once its run exists; one that would not be held to reading fails,
  a queued one too.
- It has no connections, no artifact folder, no skills and no
  issue. Its context holds the project's memories alone. Blocks in its replies
  start and file nothing, and its credential only reads the API and opens no
  secret (`403 question_reads_only`).

| CLI | What holds it to reading |
| --- | --- |
| Claude Code | `--permission-mode dontAsk` with the edit tools denied: what would ask is refused. Commands that only read still run, and so does what the person's own allow rules permit |
| Codex | `-s read-only -a never`: the sandbox of the operating system |
| OpenCode | A configuration of its own that denies edits, commands, web and folders outside |
| Antigravity CLI | `--mode plan` with writing, commands, web and MCP denied |
| A custom agent, a CLI without a mapping | Nothing, so it is refused |

Because of those allow rules the comparison below decides, not the mode alone.
It sees the folder and its commit. What an allowed command does elsewhere, such
as a push, it does not see.

**The model** is the [automatic choice](#choosing-a-model) with the lowest
difficulty, or the highest for a hard question, among the CLIs that enforce
read-only (`ChooseInput.ReadOnly`). A model that the person named is used when
it can be held to reading, else refused with that reason. So is a question when
no such CLI is left.

**What it reads** is noted before its agent starts (`recordQuestionSource`):

| `reads` | When | Compared at the end |
| --- | --- | --- |
| `worktree` | Its own worktree on the last commit, wherever the project allows one. `uncommitted` says that the project had changes then, which it did not read | The same commit, and no changed or untracked file |
| `checkout` | Worktrees are off: the project's folder as it is | The same commit, and the same content as at the start |
| `folder` | No git, or no commit yet | Cannot be: the answer comes, and a person closes it |

Files that git ignores are not looked at.

**How it ends** (`question_done.go`). A rule of its own beside the one for
automations, and no part of it: the server marks the task done, for its answer
went to the thread and there is nothing to review. All of it has to hold, of the
exact run and turn that was judged (`MarkDoneOptions.only`):

| Condition | Else `held` |
| --- | --- |
| An agent of Agent mode started it as a question | It is no question |
| It and each of its runs was in `read_only` | `mode` |
| Its turn settled, was quiet for 8 seconds, and ended with words of its agent after the last message | `no_answer`, after a minute |
| What it read is as it was | `changed`, `no_git`, or `not_compared` when git gave no answer for a minute |
| No person took it over: wrote in it, pressed keys in its terminal, answered a dialog of its agent, edited its brief or reopened it | `person` |
| No subtasks | `subtasks` |
| No background work, open question, prompt on its way or next question waiting | It waits for that |

Anything else leaves it in review with the reason on the task page, in its
conversation, on its timeline (`task.question_held`) and on its card. A next
message of an agent starts the judgement over; a person who took it over keeps
it. The answer is stored before the task is done, so a restart in between judges
it again or finds it closed. What a person types in a terminal outside Delta
Agent is not seen.

**In Work** it is a task like another, with a mark and a filter of its own
(`question=true`). The review list, `counts.review` and the review notification
leave it out, also when it is held: its thread hears that. A question of its
agent and a failure are announced as for any task.

**The answer** on the card is the agent's own words, labelled as not checked.
`path:line` stays text, and a link in it to a file becomes text too, for Delta
Agent has no page for a line of code (`lib/codeReferences.ts`). The chat agent
reads the answer with `get_task` and `result`. That marks its turn as any result
of a task does (`task_output`): its later changes in the conversation wait for
the person, on Autopilot too.

**A next question** names the earlier task (`task_id`):

| The earlier task | What happens |
| --- | --- |
| Live, in review | It gets the question as a message |
| Ended, with its session and worktree still there | It is started again and gets the question then (`askNext`); it reads the same commit as before |
| Had no worktree, changed something, was taken over, was closed by a person, was cleaned up, or its session is gone | A new task gets the question, with the earlier question and answer in its brief |

The way is chosen when the agent asks and stored with the change, so a card says
which it is; one that no longer holds when the person accepts is refused.
`reply_task` refuses a question and points to `ask_code`.

**Cleaning up.** A day after it ended, its worktree and branch go through the
same paths as a person's Clean up (`CleanupBranch`, `CleanupTask`), never by
force: one with changes or commits stays.

### Finishing a task

An agent on Autopilot can merge a task it started and mark it done, without a
person: `finish_task` (`thread_finish_action.go`). Together with the automation
tasks (`automation_done.go`), the [questions](#questions-about-the-code)
(`question_done.go`), the [merged tasks](#tasks-after-their-merge)
(`merged_done.go`) and the [tasks an agent judges done](#closing-a-task-on-judgement)
(`thread_close_action.go`) it is the only path to `done` that no person takes. It
refuses a question: there is nothing to merge in one.
It either does the work or refuses with the reason. It never becomes a
card to accept: what a card would ask is what the person does on the task.

**Who may** is decided in one place, `finishGate`. Anything else that has to
keep an agent from finishing work belongs there.

- The level is Autopilot, as the person of the thread set it for this agent, by
  the rules of `thread_agent_access.go`. The tool is not offered on Ask first or
  Manage, and a call they make up is refused. No tool raises a level.
- The agent started the task (`StartedByAgent`: its `start_issue` or
  `start_task`, in a thread of this person). A task of a person or another agent
  that it only retried or replied to does not count.
- The person may change the project now, the agent is linked to it, and nothing
  is paused: not Delta Agent, not the project, not the agent.
- The turn rests on no web page, file or text of a task's agent. The news of a
  settled task holds facts only, so an automatic turn can finish it; after
  `get_task` with `result` the person decides.

**What has to hold.** All of it is read by the server, and what cannot be read
is not met. `reason` is what the refusal says, on the task and on the card.

| Condition | `reason` |
| --- | --- |
| In review, its turn settled in a live run, no background work, no open question, permission prompt or secret request, no prompt on its way | `working` |
| Not one of several attempts of a bake-off | `compared` |
| Its turn did not end on a [usage limit](#after-a-usage-limit) | `usage_limit` |
| Every subtask ended | `subtasks` |
| Its own worktree on its own branch, with a recorded base branch | `no_worktree` |
| The base is not on the project's list of protected branches | `protected` |
| The project has at least one enabled check | `no_checks` |
| Each enabled check, as it is defined now, has a result from this run, and none is running. One that does not run on review counts too | `check_missing` |
| Each of them passed | `check_failed` |
| Each ran in this worktree, all on one commit, with nothing uncommitted both when it started and when it ended, and that commit is the head of the branch | `check_unproven` |
| Every rubric criterion was confirmed by a person after the task last came to rest. Forcing is no confirmation | `rubric` |
| Nothing in the worktree is uncommitted, untracked files included, and it is on the task's branch | `uncommitted` |
| The commit contains the head of the base, so what was tested is what the base becomes | `base_moved` |
| The base's own folder, when it is checked out, takes the merge, and no other task works there | `merge_refused` |
| Nothing of this changed while it was read | `changed` |

`unreadable` stands for what could not be read, and `stopped` for a server that
stopped between the merge and marking done.

**The order.** `readyToFinish` reads the records, then the folder and branches,
then who may and the records again, because reading a folder takes time in which
a click can change them. That happens right before the merge and right before
marking done.

1. *Merge.* `worktree.MergeExact` makes the merge commit from the checked commit
   itself, with that commit's files, and moves the base to it only when neither
   branch has moved: fast-forward in the base's checkout, else a compare-and-swap
   of the ref. So there is nothing to resolve and nothing untested in the
   result. It never pushes, never forces and runs no commit hook.
2. *Mark done.* `MarkDoneOptions.only` binds it to the run and turn that were
   judged, and `expect` to `review`. A reply, a new turn, a lowered level or a
   pause in between stops it: the work is then merged, the task stays in review
   and says so.

Repeating the call merges nothing twice: a base that holds the commit already
goes straight to marking done, and so does one that a person merged, as long as
what they merged is what was tested. After a restart in between, boot finds the
merge on the timeline and says it on the task (`finishInterrupted`).

**A base that moved on.** The task stays in review. The agent may ask the task
once, with `reply_task`, to merge the base into its own branch; the checks then
run again on the new commit, and with a rubric the person confirms again.

**The commit of a check.** `check_run.commit_id` and `check_run.tree` (migration
0120) hold what a check ran on: `clean` only when the folder had nothing
uncommitted and the same head before and after. A runner reports the same and
needs the hello feature `exact-merge-1` for the merge. Runs from before the
migration and of a runner that does not report it have no commit, so they never
count.

**Protected branches.** `project.protected_branches` is a list of names and
patterns (`release/*`; `*` also matches a slash, case does not count) that no
agent merges into. Empty by default. Only a person changes it: the route is an
admin's and has a human gate, an agent can only propose it
([sensitive](#sensitive-actions)), and `create_project` does not take the field. A
list that cannot be read protects everything. People merge as before.

**What is left behind.** `worktree.merged` and `task.done` on the timeline have
`by: "agent"`, the agent's name, the person as actor, the commit, the base, each
check with its result and commit, and the number of criteria. The conversation
gets a status line, and the task page and the card show the same from
`TaskView.agent_finish`. A refusal about the task is `agent_finish.refused` and
notifies the person (`agent_waiting`), once for the same reason in one review. A
refusal about the thread or the agent, such as its level or its pause, stays in
the thread. There is no undo: a person reverts the merge in Git.

**The issue** gets the fix, as when a person marks its task done. Its status stays
the person's, with one exception (`thread_plan_close.go`): a step of a [plan](#plans)
that they approved is closed as well, so the plan goes on without them. Right after
the task is marked done, and at no other time, `closePlanIssue` closes the issue when
all of this holds:

- The agent is still on Autopilot and not paused, and the project is within reach.
- The issue is an item of a created plan of this person with this same agent, in the
  project of that plan (`ApprovedPlanStep`). Whether the plan starts its work by
  itself makes no difference.
- The issue is in review, no other task of it is open, and neither is a sub-issue.

If not, it stays open and the plan says that it waits for the person (`issue_open`).
Nothing looks for such issues later, so one that a person reopens stays open. The
parent of the plan and an issue outside a plan are never closed here: whether the whole
is right is the person's verdict, or the agent's where they allow
[that](#closing-an-issue-on-judgement). The event on the issue is `issue.status` with
`by: "agent"`, the agent's name and the task. In a project with an issue tracker the
issue closes there too, like any other change on Autopilot; the outline names the
tracker before the approval.

### Closing a task on judgement

An agent can mark a task done because it judges that all the requested work is
there and nothing is left to test, answer or decide: `close_task`
(`thread_close_action.go`). It only closes. It never merges, pushes or deletes, and
it takes the path of a person's click (`MarkDoneWithOptions`): the fix goes to the
issue, which stays open, and the worktree stays. A [finish](#finishing-a-task) is
something else: that one merges, and rests on the project's checks.

```mermaid
flowchart LR
  C["close_task<br/>with a reason"] --> F{"the facts hold?"}
  F -->|no| X["refused with every reason,<br/>nothing on the task"]
  F -->|yes| P{"allowed, and<br/>its own task?"}
  P -->|no| K["a card: the person decides"]
  P -->|yes| A["everything read again"]
  K -->|accepted| A
  A -->|all hold| D["MarkDone, task.done<br/>by: agent_close"]
```

**Who may.** `closableBy` decides it, and `closeGate` asks it again right before
marking done, the permission included.

- *Without a card:* the owner of the agent switched on **May close tasks it judges
  done** (`close_tasks`, migration 0124; off by default), the agent started this
  task for that person (`StartedByAgent`), it is linked to the project, and the
  person may mark tasks done there. The level does not matter, and neither does it
  that the turn is automatic or has read what a task's agent wrote: an agent that
  follows its own tasks reads their results, and what has to hold is not in them.
- *With a card (`closing`):* any other task the person can mark done.
- *Always a card (`untrusted`):* a turn that rests on web pages or private files.
- The permission is the owner's alone to give, in the agent's settings. No tool
  names it, a run token does not reach the route, and sharing an agent does not
  hand it on. Setting up agents for a project never proposes it.
- Nothing is closed for a paused agent.

**What has to hold**, whatever the agent judges, for a card as well (`closeFacts`).
What cannot be read is not met. A refusal names every condition at once.

| Condition | How it is read |
| --- | --- |
| In review, its turn settled in a live run and quiet: no background work, running check, open question, permission prompt, prompt on its way or usage limit that cut it off | `reviewHolds`, as for a merged task |
| No secret request waits, and every subtask ended | The same |
| Every rubric criterion was confirmed by a person after the task last came to rest. Forcing is no confirmation | The same |
| No person keeps it open after its merge | `task.merge_follow` |
| It was never marked done before: who reopens a task decides when it is done | `task.done` on the timeline |
| Not one of several attempts of a bake-off | |
| Nothing is uncommitted, untracked files included, and it is on the task's branch | The folder, as it is now |
| The work is merged, or there is none | Below |

*The work* is the evidence the close is recorded with:

- `unchanged`: the branch is still at the commit it started from, or a shared
  checkout holds exactly what it held at the start. Such a task needs no request.
- `merged`: every commit is in the base branch of the project's own repository, or
  the same changes are, as a squash or a rebase leaves them. A task that worked on
  the base branch itself, such as one that pulls, counts too.
- `request`: the Git host says that the request is merged and it holds the last
  commit, by the comparison of [Tasks after their merge](#tasks-after-their-merge)
  (`requestTree`). The branch it went into can be another than the base; the record names it.

Failed or missing checks do not hold merged work. The agent sees them, and the task
says which had not passed. The task is read twice: before the folder and the Git
host, and after, because that takes time in which a click can change it.
`MarkDoneOptions.only` binds the close to the turn that was judged, so a message or a
new turn in between wins. A repeated call says that the task is done already.

**What the agent judges with.** `get_task` returns `request` (address, state `open`,
`draft`, `merged` or `closed`, target, CI, review, conflicts, `blocked`, or
`host_did_not_answer` in place of all but the address) and, until the task is
done, `closing`: whether the work is merged, each check, whether a call would need a
card, and what blocks it now. These are facts of the server and the Git host; without
`result` nothing the task's agent wrote comes along, so they do not mark the turn. The
instructions say to close only when nothing is left to validate, such as a required
live test, and to say what is missing otherwise. Without the permission they ask for the
same look at a task after its merge, which then ends in a card.

**What is left behind.** `task.done` has `by: "agent_close"`, the agent's name, the
person as actor, the `reason`, the `evidence` with its commit and branch or request,
the state of each check and, for a card, `accepted`. The conversation gets a status
line, and the task page and its card show the same from `TaskView.agent_finish`
(state `closed`). A refusal is in the thread only: nobody asked the project for it.

**Undo** is **Reopen** in the thread or **Retry** on the task. The issue was not
closed. From then on only a person marks that task done.

**What it leaves to trust.** Whether the request was met is the agent's judgement, and
what a task's agent writes can mislead it. At worst a task whose work is merged, or that
changed nothing, leaves review too early; nothing is lost and one click brings it back.
A task can also have pushed commits to another branch than its own without a request:
nothing here sees those. A definition of done brings a person back into it. An agent
hears of a merge by [news](#news-of-started-tasks) and can close the task in that turn.

### Bake-offs

Three tools in the on-demand area `bake_offs` (`thread_bake_off_actions.go`); the
engine stays `bake_off.go`.

| Tool | Does | Who |
| --- | --- | --- |
| `get_bake_off` | Lists a project's bake-offs or compares the contenders of one. `results` adds each final reply and changed files, which is text of the tasks' agents: from then on every change waits | Whoever reads the project |
| `create_bake_off` | Starts one brief on two or three contenders | The agent's level and limits, counting every contender |
| `keep_bake_off` | Recommends which to keep, or to close it | Always a card, at every level and with every setting |

- What runs each contender is chosen when `create_bake_off` is asked, as for
  `start_task`, so that the card names it and accepting starts exactly that. Two
  may not come to the same model and effort unless the person named a different
  subscription for each.
- The contenders count as tasks the agent started (open, per day, spend). A limit
  holds the whole bake-off, never a part of it.
- The thread gets one piece of news, `bake_off`, when every contender has settled,
  a failed one too. It holds states only.
- Keeping stops the others and removes their folders, so the card shows the
  contenders as they are and asks again when one changed. No task is marked done.

### Checks and rubrics

Five tools in the on-demand area `checks` (`thread_check_actions.go`). The engine stays
`checks.go` and `rubric.go`.

| Tool | Does | Who |
| --- | --- | --- |
| `list_checks`, `list_rubrics` | Read those of one project | Who can open the project |
| `run_checks` | Runs the switched-on checks of the project on a settled task, or one of them by its id | Who may change its tasks |
| `propose_check` | Proposes a new or changed check | An admin, as on the Work screen, at the call and at the acceptance |
| `save_rubric` | Creates, changes, archives or restores a rubric | Who may change its tasks |

- **No command but a defined check.** `run_checks` takes a task and at most the id of a
  check, never a command. It is refused while the task works, is queued or is done, for a
  check that is switched off, and while checks of the task run: it never replaces a run
  that is on its way.
- **A check is always a card** (`check_command`), on every level and with every setting: it
  is a command that Delta Agent runs. The card shows the exact command, and for a change the
  one it replaces (`input.shown`, made by the server). Accepting writes exactly that. When
  the check is another by then, the card is renewed and asks again. A command with a secret,
  or with a character that cannot be seen, is refused.
- **Told once they are finished.** `check_run.action_id` (migration 0130) ties a run to the
  action that asked for it. `UnheardChecks` finds the ones whose runs all ended, a timeout,
  a cancelled one and a restart included, and the thread gets the [news](#news-of-started-tasks)
  `checks`. A lost run is found at boot, as any news.
- **Confirming a criterion stays with the person.** No tool does it, and `save_rubric` never
  touches the criteria a task already has.
- There is no tool that deletes a check or a rubric. A check can be switched off with a
  card, and a rubric archived.

### Reading project Git state

The `git` area's deferred reads are `list_merge_requests`, `list_branches`,
`get_checkout_status` and `get_task_diff`. They check the person's project
access and the agent's project links on each call. A repository selection
must resolve to the project. These actions read Git state and make no changes.

`list_merge_requests` discovers open requests, including drafts and requests
opened outside Delta Agent, at the same forge destination and with the same
sign-in used for a project's requests. CLI providers use the batched,
cached status reads shared with `get_task` and the merge watcher. Discovery
is cached for two minutes and concurrent callers share a read. Failures
back off, and a rate limit holds discovery for five minutes. Gitea and
Bitbucket use the project's enabled API connection and report when the
status details are unavailable. A failed read does not stand for an empty
list and never returns credential-bearing CLI diagnostics.

`list_branches` uses the Branches report for merge evidence, counts and task
links. Push state comes from remote-tracking refs already present locally.
The cleanup preview uses the same merged-branch checks as bulk cleanup,
including live runs, and a merged branch without a worktree is a candidate too. It is
what `clean_up_branches` [goes by](#moving-the-main-checkout). The preview makes no changes. `get_checkout_status`
reads the main checkout and its cached tracking information. One read of
the upstream ref can detect a change since the last fetch without updating
refs or downloading objects. The live comparison needs both tips' history
locally to say how far they differ. `get_task_diff` uses the same base as
the task's Changes view. A shared checkout comparison stages temporary
objects outside the repository. The tool returns only paths and counts.
Use `ask_code` for questions about file contents.

### Pushing a branch

"Push that branch and open a merge request": `push_task` (`thread_push_action.go`) has
the **server** do that, with the Git sign-in it uses for the request dialog of a task.
The coding agent in the task is not involved, so its permission mode and its CLI's own
checks stay as they are.

The part that does it knows nothing of Agent mode (`publish.go`): `publishFacts` says
what would go out and what is in the way, `publishBranch` sends exactly that through
`openProjectRequest`. Whatever publishes by itself later belongs on those two.

```mermaid
flowchart LR
  C["push_task"] --> F{"nothing in the way?"}
  F -->|no| X["refused with every reason"]
  F -->|yes| P{"allowed, and<br/>its own task?"}
  P -->|no| K["a card shows what goes out"]
  P -->|yes| A["everything read again"]
  K -->|accepted| A
  A -->|something else goes out| K
  A -->|the same| G["push that commit, then<br/>open or keep the request"]
  G -->|fails| T["a card with the reason:<br/>Try again"]
  G -->|done| D["pr.opened, the link"]
```

**Who may** (`pushableBy`, asked again right before the push):

- *Without a card:* the owner of the agent switched on **May push branches of its tasks**
  (`push_branches`, migration 0127; off by default), the agent started this task for that
  person, it is linked to the project and the person may change tasks there. That the turn
  is automatic or has read what a task's agent wrote does not matter, as for closing
  (`allowedByOwner` in `approvalFor`): the person reviews the request on the Git host.
- *Always a card*, also with the permission on: at the level Ask first, and in a turn that
  rests on web pages or private files.
- With the permission on, the agent is told that this is the person's standing request, so
  it pushes finished work without being asked. Without it, it proposes a push when asked.
- The permission is given as `close_tasks` is: by the owner, in the settings, and by no
  tool, run token, share or proposed setup. Nothing is pushed for a paused agent.

**What is in the way**, for a card as well. What cannot be read is in the way. A refusal
names each reason, and `get_task` gives them as `push.blocks`:

| Condition | How it is read |
| --- | --- |
| The task has a branch of its own, and its folder is on it | The run, the folder |
| It is not working: not queued or starting, no turn, background work, message on its way or subtask that runs on. An open question and an open permission request are named as such | `publishBusy` |
| Nothing is uncommitted, untracked files included | The folder, as it is now |
| The branch is not the target, not the host's default branch and not [protected](#finishing-a-task) in the project | The project, the host |
| The Git host can be reached with the project's sign-in, and is a kind Delta Agent knows | `ReadPush` |
| The branch on the host holds nothing that the task's does not: that would need a forced push | The host |
| It has commits that the target does not, the target exists on the host, and its last request was not merged at this commit or closed there without a merge | The host, `run.pr_url` |
| It does not conflict with the target. A draft, or a request that is open already, goes through, and the result names the conflict | `git merge-tree` |

A task in review, done, failed or stopped can be pushed.

**What goes out** is one commit by its hash, never a moving branch, and never forced.
`Single` keeps it to one request: an open one gets the commits and keeps its title,
description and state. In a new description a line that starts with `/` is escaped,
because GitLab and bots run such lines as commands.

**What the person accepts** is what the card shows (`input.shown`): the branch, the
target, the host, the commits, the open request or whether the new one is a draft, and a
conflict. When any of that is different at the click, the card is renewed and asks again.

**When it fails**, the action waits on a card with the reason, `push_failed` when the
agent did it by itself. Trying again is safe: a commit that is there already is not
pushed again, and an open request is found first. So after a restart between the push
and the request, the card says that it was cut off; an action whose `pr.opened` is on the
timeline is done.

**What is said of an error** is a fixed sentence for each kind. Only the reason a host
gave for not opening a request is passed on, shortened, masked and without a sign-in.

**What is left behind.** `pr.opened` on the task with `action`, `commit`, `commits` (how
many were new), `draft`, `conflicts` and `existing`, the person as actor, a status line in the
conversation and `run.pr_url`, which the task and its card in the thread link to, with the
request's [state](#news-of-started-tasks) beside it. The thread hears by itself when it is merged.

**What the person sees.** A finished push keeps `input`: the action in the thread shows the
branch, the commits, the link and, for a new request, the title and description.

**What it leaves to trust.** The title and description are the agent's words and
everyone who can read the repository reads them. Known secret values and credential shapes
are masked in them (`maskerForWrite`; while the secrets key is locked the push is refused),
not in the commits. Without a card nobody sees any of it first, so misleading text in a
task's result can get unwanted code or words onto the Git host before a review. What it
cannot do is choose the branch, the remote or the target: those are the server's.
A runner needs the feature `branch-push-1`; an older one is refused with that reason.

### Moving the main checkout

"Bring main up to date": after a merge on the Git host the local branch is behind. The
**server** pulls, switches the branch and cleans up, so an agent needs no task for it
(`thread_checkout_actions.go`).

| Tool | What it does | Card |
| --- | --- | --- |
| `fetch_project` | Updates the remote-tracking refs, no file and no local branch, and answers with the checkout's status | Never |
| `pull_branch` | Fetches, then fast-forwards the branch that is checked out | Unless the owner allows it |
| `switch_branch` | Checks out another local branch; creates none and pulls nothing | Always |
| `clean_up_branches` | Deletes merged local branches and the worktrees Delta Agent made for them | Always |

The part that moves a checkout knows nothing of Agent mode (`checkout_update.go`):
`pullFacts` and `switchFacts` say where it would go and what is in the way,
`moveCheckout` goes exactly there. Whatever pulls by itself later belongs on those. The
pull and switch of the Work screen and [merging](#finishing-a-task) keep their own path.

```mermaid
flowchart LR
  C["pull_branch"] --> R["fetch and read"]
  R -->|something in the way| X["refused with every reason"]
  R -->|nothing new| N["no card: up to date"]
  R -->|new commits| P{"allowed?"}
  P -->|no| K["a card: branch,<br/>old and new commit"]
  P -->|yes| M["under the lock: still the same?<br/>then fast-forward"]
  K -->|accepted, read again| M
  K -->|other commits by now| K
```

**Who may.** The person may change the project, and the agent is linked to it. Without
a card only a pull, when the owner of the agent switched on **May pull the main
checkout** (`pull_branches`, migration 0131; off by default). It is given as
`close_tasks` is: by the owner, in the settings, and by no tool, run token, share or
proposed setup. It holds on every level and after reading what a task's agent wrote,
because the Git host decides what comes in. A turn that rests on web pages or
private files still asks. Nothing moves for a paused agent.

**What is in the way**, for a card as well. What cannot be read is in the way, and a
refusal names each reason:

| Condition | Pull | Switch |
| --- | --- | --- |
| Nothing is uncommitted, untracked files included | yes | yes |
| No task works in the checkout. One of another project counts and is not named | yes | yes |
| The branch asked for is the one checked out. It never switches to get there | yes | |
| It follows a branch on the Git host, which can be reached | yes | |
| It has no commit that the host does not have, so a fast-forward is enough | yes | |
| No other worktree has the branch checked out, and no commit is left on no branch | | yes |

**What a clean-up takes.** Without names: every branch a task worked on and every
worktree Delta Agent made that can go. A branch that no task made goes only when it is
named. Each has to pass the checks of **Clean up all** (`mergedCleanupBlock`): all its work is
in the default branch, squash and rebase merges included, nothing is uncommitted, its tasks
are done, failed or stopped, and it is not checked out in the main checkout or a worktree
of someone else's. On top of that no run is alive there and it is not
[protected](#finishing-a-task). When a named one cannot go, nothing does, and each reason
is given. Nothing on the Git host is deleted.

**What the person accepts** is what the card shows (`input.shown`). Everything is read
again at the click. A pull or switch with other commits by now asks again. A clean-up
judges each item again just before it goes, never forces, and leaves one with a new
commit; then the card stays with what is left and why, and with what is gone.

**Twice, or cut off.** A move starts from exactly the commit that was read, so a repeat
finds the checkout already there and is done. After a restart the action is done when the
checkout stands on its commit, or when nothing of the list is left. The same request
while a card waits returns that card.

**What is said of an error** is a fixed sentence for each kind, without what Git or the
host printed: that can hold a credential.

A runner needs the feature `checkout-move-1` to pull or switch; an older one is refused with that reason. A pull rebuilds and restarts nothing.

### Closing an issue on judgement

No path that marks a task done closes its issue, but for a step of an approved plan:
the issue goes to review and gets the fix. `close_issue` (`thread_close_issue.go`)
lets an agent close it, because it judges that all the issue asks for is there. It is
`close_task` for an issue: the same choice of a card, the same words for why, the same
reading of merged work. It closes through `changeIssueAs`, as every change of an agent
to an issue does, so waiting issues are released and a tracker follows as after a
person's click.

**With `close_task`.** That one leaves the issue open. When both permissions are on,
the agent closes the task and then the issue, in one turn or a later one, without a
click. With one of them on, the other half is a card.

**Who may** (`issueGate`, asked again in the change itself):

- *Without a card:* the owner switched on **May close issues it judges done**
  (`close_issues`, migration 0125; off by default, and not set by `close_tasks`), the
  agent is linked to the project, the person may change issues there, and a linked task
  is done. The level does not matter, nor that the turn is automatic, has read what a
  task's agent wrote, or that the issue is in a tracker.
- *With a card (`closing`):* the permission is off, or the issue has no done task. Then
  there is nothing the server can check. An answered question about the code does not count.
- *Always a card (`untrusted`):* a turn that rests on web pages or private files.
- The permission is given as `close_tasks` is: by the owner, in the settings, and by no
  tool, run token, share or proposed setup. Nothing is closed for a paused agent.

**What has to hold**, whatever the agent judges, for a card as well (`issueFacts`).
What cannot be read is not met. A refusal names every condition at once.

| Condition | How it is read |
| --- | --- |
| Not in triage or deferred, and not closed already | The issue |
| It was never closed and opened again, by a person or by **Reopen** | `issue.status` on its timeline |
| Every sub-issue is done or cancelled | The issues below it, one level: each of those answers for its own |
| No linked task is open. One in review is open | The status of each task |
| A stopped or failed task has a later linked task that is done | In the order they were created |
| The work of each done task is merged, or it changed nothing | `doneWork`, below |

*The work of a done task.* What Delta Agent proved when it or an agent closed the task
stands. After a person's click it is read as for `close_task`. When **Clean up** removed
the folder since, it is read from the branch, the recorded merge or the request; a folder
removed by force, or in a way that is not known, proves nothing. The work of a subtask
counts once the task that delegated it is done and merged.

The records are read again in the transaction that closes, so a task that starts, a
click or a switched off permission in between wins. When the permission was
switched off, the call becomes a card.

**What the agent judges with.** `get_issue` returns `closing`: whether a call would need
a card, each done task with what became of its work, and what blocks it now. The
instructions say to compare the issue's own list of what must hold with what was
delivered, and to leave it open and say what is missing when something still has to be
validated.

**What is left behind.** `issue.status` with `to: "done"`, `by: "agent"`, the agent's
name, the person as actor, the `reason` and, for a card, `accepted`. The reason stays in
Delta Agent: a tracker gets the status only. A refusal is in the thread only.

**Undo** is **Reopen** in the thread, or any other status on the issue. The issue gets
the status it had, unless that was changed since. From then on only a person closes it.

**What it leaves to trust.** Whether the issue got what it asks for is the agent's
judgement, and what a task's agent writes can mislead it. At worst an issue whose work is
merged closes too early, and with it work that waited for this issue starts, and the
issue closes in the tracker. One click opens it again; it does not stop what started.

### Tasks after their merge

A person who merges the request of a task on its Git host has decided about it.
With `project.close_merged_tasks` on, Delta Agent follows that decision and
marks the task done (`merged_done.go`). It is a rule of its own beside the
others and covers no other case. It needs no turn of an agent and no level: the
server does it.

**Who switches it on.** An admin, per project; off by default. The route has a
human gate, so no run token reaches it, and `create_project` does not take the
field. Switching it on counts merges from that moment (`close_merged_since`).
`GET /api/projects/{id}/merged-tasks` says first which tasks in review are merged
already, and `close_merged_existing` includes them.

**Two steps, kept apart.**

```mermaid
flowchart LR
  H[Git host] -->|status, every 30 s| N["request_merges.go<br/>notices and records the merge"]
  N -->|pr.merged, task.merge_follow.merge| J["merged_done.go<br/>reads every condition"]
  N -->|a task an agent started| T["thread_follow_ups.go<br/>tells its thread, once"]
  J -->|all hold| D["MarkDone<br/>task.done"]
  J -->|one does not| R["stays in review<br/>task.merge_held, once"]
```

`request_merges.go` only finds out: it reads the requests of tasks in review
with the sign-in, cache and limits of the Pull requests page, and finds one
opened outside Delta Agent by its branch. Anything else that should follow from a
merge builds on it and leaves `merged_done.go` alone. For the
[news of started tasks](#news-of-started-tasks) it also reads the requests of tasks
that Agent threads started (`watchMerges`): in every project, whatever the setting and
the task's status, until 90 days after the task last changed. A request whose reads
keep failing is asked after 30 seconds, then after twice as long each time, 5 minutes
at most (`resting`), so a host that is away or limits us is left alone. The log says once per project
that requests of started tasks cannot be read, and once that all can again
(`logUnread`): in between no thread hears of the merge of such a request. Nothing is remembered
between rounds that is needed for the outcome, so a merge during a restart is
noticed after it. An open request is asked about again after 2 minutes, so a
merge is followed within about 2.5.

**What has to hold.** What cannot be read is not met. `held` is what the task
says.

| Condition | Else `held` |
| --- | --- |
| The host reports the request as merged. An open, draft or closed one is no merge | Nothing: it waits. `host_unreadable` after 10 minutes without an answer |
| It went from the task's branch, in the repository that branch is pushed to, into the repository of the project | `other_request` |
| The host says which commit was the last of the request when it was merged | `unsupported` |
| That is the last commit of the task, or the request holds it. A squash or a rebase on the host makes other commits, so the target branch is never compared | `later_commit` |
| The task has a worktree of its own | `no_worktree` |
| Nothing in it is uncommitted, untracked files included, and it is on the task's branch | `uncommitted` |
| The turn settled in a live run and was quiet for 30 seconds: no background work, check, open question, permission prompt or prompt on its way | `working`, after 10 minutes |
| No secret request waits | `secret_request` |
| Every subtask ended | `subtasks` |
| Every rubric criterion was confirmed by a person after the task last came to rest. Forcing is no confirmation | `rubric` |
| No person keeps the task open | Nothing: they know |
| It was not marked done after this merge before | Nothing: a person reopened it |

`unreadable` stands for anything else that could not be read, after 10 minutes. The setting and
the records are read again right before marking done, because reading a folder
and a host takes time in which a click can change them, and
`MarkDoneOptions.only` binds it to the run and turn that were judged.

**Done after this merge** is decided by the request's address on `task.done`, and
by time for a task that a person marked done. The two times come from two clocks,
so a task marked done up to 2 minutes before its merge counts as well
(`mergeSkew`): in doubt it stays open.

**Kept open.** `PUT /api/tasks/{id}/keep-open` is a person's choice for one task,
such as a check on a real phone that is still to come. What the agent wrote is
never read for this. A choice that cannot be read keeps the task open.

**What is left behind.** It takes the path of a person's click: the fix goes to
the issue, the issue and the worktree stay as they are, and scratchpads are
cleaned as the project says. `task.done` has `by: "merged_request"`,
`setting: "close_merged_tasks"`, the request, its branches, the commit and when it was merged; the
conversation gets a status line. A task that stays gets one `task.merge_held`
and one status line per reason in a review.

**Limits.** GitHub and GitLab say which commit was merged. Azure DevOps and a
runner of an older version do not, so their tasks stay with `unsupported`. A
task whose agent is gone is `failed`, not in review, and is not looked at. No
merge is followed in offline mode.

**What it leaves to trust.** The checks run in the task's own folder, so its
agent can have changed the tests or what a check command calls. Files that Git
ignores are not looked at, so a check can lean on one. A check only shows what it
tests. The app says that a task can change its own tests where Autopilot is
switched on (`AutopilotRules.tsx`), above the projects' protected branches. A
definition of done brings a person back into it: without their confirmation
nothing is finished.

### Plans

From a conversation an agent drafts a *plan*: a parent issue with ordered
sub-issues (`draft_plan`, `revise_plan`, `get_plan` in `thread_plans.go`). The
person edits it as an outline in the thread and approves it once. One issue or a
small set the person asked for stays `create_issue`; the tool descriptions and
`actionInstructions` say when to use which.

**A draft waits for the person on every level**, Autopilot too. It is no
`agent_action` and has no path through `approvalFor`: writing one changes
nothing in Work, and only the approval route, a human gate for the thread's
owner, creates anything.

- *Stored* in `agent_plan` (migration 0119, in `privateTables`), erased with the
  thread, the project it is for or the person. A thread has one plan at a time
  that is not approved. At most 30 items and 64 KiB.
- *Revision.* Every change counts it up, and a change or approval of an older one
  is refused (`plan_stale`). `revise_plan` takes only what changes, on the
  revision the model read, so what the person edited stays unless the request is
  about it.
- *An item* keeps its id for good. It has a title, a description with "Done when",
  a priority, labels, `blocked_by` (ids of items) and a difficulty with a reason,
  from which the subscription and model are chosen when its work starts. "Done
  when" is asked of the model and not enforced: the person may write what they like.
- *A circle* of items that wait for each other is refused wherever one could arise
  (`checkPlanIssues`: draft, revision, edit, approval), and the message names the
  items in order. Removing an item hands its blockers to the ones that waited for
  it.
- *What it rests on* is marked as for a change that waits: the outline says that
  the conversation read web pages, files or a task's result. The text of an open
  plan goes into later turns (`threadPlansPart`), which then rest on the same.

**Approving** (`thread_plan_approval.go`) reads the person, the agent, the link and
the pauses again, on the request and on the stored account.

- *An existing project.* `store.FilePlan` makes every issue, in the order of their
  blockers, in the one transaction that marks the plan `created`. So either all of
  them exist or none does, and a repeat, also at the same moment, after a lost
  answer or after a restart, returns the plan as it is. They go to `todo`: the
  person has just accepted them.
- *A tracker.* When the project's issues are also created in GitHub, GitLab, Linear
  or Jira, the outline names it (`tracker`) and the approval repeats that name. One
  that would reach a tracker the outline did not name is refused.
- *A new project* goes first, through the code of `create_project` with all its
  checks; the approval carries sandbox or host (`runs_in`). The plan is `creating` meanwhile, for a clone as long as that takes. The
  project's id follows from the plan's, so it is made once. When it fails, no issue
  exists and the plan is a draft again with the reason in `error`. When only the
  issues fail, the plan keeps the project, says so, and the next approval goes on
  from there. A stopped server settles it at boot (`recoverThreadPlans`).

**Starting the work** is a separate choice at the approval, off by default, and can
be switched on or off later. The server then starts the work itself, without a model
turn, as the person and marked with the agent (`thread_plan_starts.go`).

- *When.* An issue starts once every issue that blocks it, in Work as it is now, is
  done and the work of its tasks is merged with nothing uncommitted left. In review
  is not enough. Who finished it makes no difference, so an issue without a task
  counts too. The loop looks at Work after each change of a task or an issue, at
  boot and every 5 minutes, every minute while something may have been merged
  outside Delta Agent.
- *What needs the person.* A blocker that was cancelled or deleted, an issue that is
  not in `todo`, one that has a task from elsewhere, and a blocker whose task is done
  while the issue itself is open (`issue_open`). An agent
  on Autopilot closes the issue of a step [when it finishes the task](#finishing-a-task),
  so there the last happens only when it could not.
- *Checked before each start* (`planHold`): the account, the person's access and
  role, the agent and its link, its pause and every other pause, the project, and
  that the agent's level is not below what it was when the person chose. Any of
  these holds the whole plan and shows why; it goes on by itself when that is over.
- *Limits.* The choice covers the tasks of this plan, so nothing asks again. Where a
  card would ask, the item waits: never more open tasks than
  [the agent's limit](#limits-pause-and-activity), and tomorrow for the limits of a
  day. A full subscription, spend limit or queue is tried again after a minute.
- *Once.* A start is the action `start_issue` under an id that follows from the item
  (`planStartID`), and the task's id follows from that. `BeginPlanStart` writes it in
  one transaction that also reads whether the person stopped the plan. A start that
  failed is tried again only when the person says so.
- *Stop further starts* works at once, also in an archived thread and for a person who
  can no longer write to the project. What has started goes on. When nothing is left to start, `starts` is
  `done`.

**Progress is read from Work** at each look at the thread (`DescribeThreadPlans`):
status, title and place of each issue as they are, and the task on its card. An issue
that was moved or deleted is shown as gone from the project. A plan of a project the
person lost shows no text at all: not its title, items, error or number of issues. A
draft of it can still be discarded.

### Limits, pause and activity

How much an agent does by itself for one person, and what they see and can take
back of it (`thread_agent_limits.go`, `thread_agent_activity.go`). All of it is
the person's own for each agent they use, like the level; only a person sets it,
in the app or through the API, or by accepting [a card](#access-actions).

**Five limits** (`model.AgentLimits`). A limit the person did not set has the
default of the agent's level, so it moves with the level. A day is a UTC day, as
for the spend limits.

| Limit | Manage, Ask first | Autopilot | Counts |
| --- | --- | --- | --- |
| `tasks_before_asking` | 3 | 10 | Tasks it started or retried that are not done, failed or stopped (`OpenAgentTasks`). No subtasks, and no waiting cards |
| `tasks_per_day` | 20 | 50 | Each time it set a task to work today, a retry too |
| `spend_per_day_cents` | $10 | $50 | What runs that began today of its tasks and their subtasks cost, as spend limits count it: nothing on a subscription |
| `turns_per_day` | 20 | 50 | Turns it began by itself today. A schedule's runs were planned by the person and do not count. `turns_unlimited` lifts it, on no level by default |
| `kept_free_percent` | 10 | 10 | What is left of a subscription, in every window that counts for the task's model |

Manage's numbers fit a person who looks a few times a day: work for one review
round open at a time, a day's worth in total. Autopilot's leave room for a night
alone, and still end a loop. The share kept free is the same on both: it is
there for the person, not for the review.

- **At a limit the change waits** on a card that names it, on every level.
  Accepting it is the person's decision and makes that one change. `at_limit`
  keeps the limit when the card waits for another reason as well. The spend
  limits of projects, tasks and the server refuse as before, accepted or not. 0 asks
  each time; for turns it means none, for the share that nothing is kept.
- **No limit is not a number.** `turns_unlimited` stands beside `turns_per_day`,
  which stays stored and holds again once it is switched off. It lifts the turns
  a day and the 5 in a row, nothing else: the pause, a full plan, the spend
  limits, the limits on tasks and the share kept free hold as before.
- **Checking and taking a place is one step** under `agentStarts`, over all
  turns and threads of the person with the agent, so calls at the same moment
  cannot share the last place. The actions are the count: those of a deleted
  thread are gone from it.
- **Checked as a task starts, not while it runs.** Tasks under way can go past
  the day's money; the next start waits. A reply sets a task to work too, so it
  is held to the money and the share, not to the number of tasks. An answer to
  a task's question starts nothing and is held to none. What the
  agent's chats cost is not in it: `chat_spend` names neither agent nor thread,
  so that it tells nothing of a deleted one.
- **The share kept free** is looked at once the subscription is known, so while
  the change is carried out. The automatic choice passes over a subscription
  with less left and says so in its answer. When only those have room, or the
  person named that one, the change waits (`kept_free`, `HoldAgentAction`).
  Accepting such a card lets it use the share once; accepting one that waited
  for another reason does not, so it can come back with this one. An
  unknown usage and an account billed by use hold nothing back. Work a person
  starts is not affected.

**Pause agent** (`PauseAgent`, `agent_limit.paused_at`) is per person and agent,
the built-in one included. It is read at every call and once more in the
transaction that stores a change, so a turn under way changes nothing after it,
notes included. [Finishing a task](#finishing-a-task) reads it again before the
merge and before marking done, and closing [one](#closing-a-task-on-judgement) or
[an issue](#closing-an-issue-on-judgement) before that. Accepting a card is refused (`ErrAgentPaused`) and leaves it
waiting; rejecting one works. Automatic turns and due runs of schedules stop.
Answering the person, reading Work, tasks that run and a clone under way go on.

**`agentMayGoOn(ctx, person, agent, begun)`** is the one question for a turn an
agent begins by itself: the pause, whether the person can still use the agent,
and `turns_per_day` against the turns begun today, which the caller counts,
unless `turns_unlimited`.
`mayFollowUp` asks it before each automatic turn
([News of started tasks](#news-of-started-tasks)). Those begin one after the
other, so two threads cannot share the last one of a day.

**Activity** (`AgentActivity`) is a view on `agent_action` over the person's
threads with the agent, newest first, by project and in pages: when, what, about
what, what was asked or that nobody did (`automatic`), what came of it and who
decided. There is no second copy,
so it goes with the thread or the agent as everything private does, and with the
project only in part: an action whose project is deleted or out of the person's
reach is `hidden` and holds its time, kind and state. Long texts are cut; the
thread has them whole. Nobody else can ask for it, the owner of a shared agent
and an admin included. An agent out of reach still answers its person, a deleted
one does not.

**Undo** (`UndoAgentAction`) is the person's own change with their access, so it
works while the agent is paused or out of reach. It is there for `update_issue`,
`triage_issue` and `close_issue` (as **Reopen**). The old value is read from the event on the issue's timeline
that the action names (`event_id`); the action holds no copy.

- It puts back all that the action replaced, or nothing: refused with the field's
  name when that was changed since, by anyone, and when an issue taken out of
  triage has an unfinished task.
- The comments of a merge stay. A tracker follows as for any edit by a person.
- The issue's timeline has it as the person's, with `undo: true`, the action gets
  `undone_at` in the same transaction, and asking again changes nothing.
- An action from before migration 0117 names no event and cannot be undone here.
  The app says of every other kind what the person can do instead.
