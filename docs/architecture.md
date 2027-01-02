# Architecture

Delta Agent is a single-operator control plane for coding agents. Herdr, or
Delta Agent's own built-in terminal host, runs real terminal sessions and the
agent TUIs inside them; Delta Agent owns durable task
state, orchestration, history, review and the browser UI. It is a view and a
control surface, not a sandbox.

## Runtime topology

```
Browser (React SPA)
   │  REST + SSE over HTTP
   ▼
Go server (cmd/delta-agent)
   ├── internal/api ──────────► internal/orchestrator
   │                                  │
   │                                  ├── internal/store ──► SQLite
   │                                  ├── internal/herdr ──► unix socket
   │                                  ├── internal/transcript (native logs)
   │                                  └── internal/worktree (git CLI)
   ▼
herdr server (one process, session "delta-agent")
  or `delta-agent host` ([runtime] backend = "direct")
   └── workspace per run ──► pane ──► claude | codex | opencode | agy TUI
```

- One Go process serves the API, the embedded SPA and the background work
  (reconcile, queue/scheduler, transcript tailing, retention, scheduled
  backups, limits caching).
- Herdr is a separate long-lived process the platform connects to. The platform
  never starts or stops it on shutdown; with `auto_start` it may create a
  headless session if it is missing.
- With `[runtime] backend = "direct"` the same client talks to the built-in
  terminal host instead (`internal/termhost`, run as `delta-agent host`), which
  serves the subset of herdr's protocol Delta Agent uses on
  `<data dir>/host.sock`. The server starts it on demand
  (`internal/runtimebackend`), in a systemd scope of its
  own under `deltaagent.slice` when task scopes are on, and never stops it: like
  herdr it outlives server restarts, so agents keep running and reconcile
  reattaches them. `delta-agent attach <task>` opens an agent of the host in a
  real terminal (`pane.attach`). Runs record the session they ran in (`herdr_session`, or
  `platform/host` for the host); see `docs/notes/herdr.md` for what the host
  implements and where it differs from herdr.
- The first start writes the backend into the new config.toml: the host on
  Linux and macOS, herdr elsewhere (`config.FreshBackend`). A file without the key means
  herdr, so an existing install never changes runtime. herdr's protocol is a
  minimum: a newer one is used and reported as a warning. `Orchestrator.Health`
  classifies a herdr that is missing or too old (`runtime_problem.go`), and
  the dashboard, Settings, the wizard and doctor turn that into what to
  install and a one-click switch to the host.
- SQLite is the only durable store. Native agent transcripts on disk are read
  incrementally; the normalized messages are persisted in SQLite.
- **Remote runners**: another machine runs `delta-agent runner`
  (`internal/runner`) with its own terminal host, worktrees and native logs,
  and dials **out** to the server: `GET /api/runner/connect` with its token,
  upgraded to `platform-runner/1`, then HTTP/2 over that connection with the
  runner serving (`internal/tunnel`). Each herdr connection the server makes
  to the runner's host is one full-duplex stream; worktrees, diffs, working
  files and transcript reads are JSON calls (`internal/runnerapi`), and so
  is reviewing a runner's task: branch status, merge, pull and
  merge requests and their lookup go through `taskGit` (`task_git.go`), which
  runs each `internal/worktree` step here or on the task's runner, checks
  run there through `runRunnerCheck`, and the files pane of a runner's
  project reads its checkout there. A stopped, failed or done task moves
  between machines (`task_move.go`): its branch and uncommitted
  changes travel as a git bundle through the server (`runnerapi` move
  operations, `worktree.BundleTask`/`ImportTask`), one transaction re-homes
  the task and records an ended `moved` run holding the new checkout and
  the conversation so far (`run.handoff`), and the next start is fresh,
  its brief carrying that conversation. The
  orchestrator's `client()` is a router (`runtime_router.go`): a workspace,
  pane or agent id `<runner id>/<id>` goes to that runner, anything else to
  this machine's runtime. A runner's runs are reconciled when it connects
  and keep their state while it is away; each machine has its own queue
  slots. Runners carry labels, and a project or task may ask for a pool
  instead of one runner (`runner_pool.go`): the queue places a
  pooled task, as it admits it, on the connected runner of its pool with
  the most free slots that has its agent, its folder and plan usage left,
  and the task keeps it. Plan usage is read per machine: each runner runs
  its own `limits.Collector` (`runnerapi.PathLimits`) for all but Claude,
  whose readings the server keeps per machine, so a runner whose
  sign-in is at its limit holds its own tasks. Memory pressure is read per
  machine too (`runnerapi.PathPressure`): a runner holds its own tasks while
  its `/proc/pressure/memory` is over the threshold, and a pool passes it
  over. A project may live only on
  its runners (`runner_only`), its folder checked and browsed there. A
  run's launch is prepared on the machine it runs on: the
  orchestrator's `host` (`host.go`) runs each step here or on the runner
  through its machine operations (`internal/runnersys`: argv-only
  commands, files, users, executables), so the task scope wrapper, the
  agent user's grants, MCP files, Claude's tool hook and the OpenCode
  session are the runner's own, under this server's settings. A container
  run uses the runner's container operations (engine, image, gateway on
  either transport, probes; `internal/runner/container.go`), and
  log-confirmed auto-answers read the log on the runner
  (`transcript/pending`, `opencode/mcp`). The background jobs that watch and
  clean up after runs read and clean on the runner too
  (`runnerapi/upkeep.go`): the OpenCode server-lost watch, Claude scratchpad
  cleanup, and the recovery of ended runs' logs with their Claude recount,
  which runs when the runner connects. What the server should hear of at
  once comes on the runner's event stream, one long GET per connection
  (`runner_events.go`: the destinations its container gateways
  refuse).

```
Go server ◄──── runner dials out: upgrade + HTTP/2 ──── delta-agent runner (machine B)
  orchestrator.client() = router                          ├── built-in host (or herdr)
    ├── "w1:p1"            → this machine's runtime        ├── worktrees under its data dir
    └── "rnr_…/w1:p1"      → runner rnr_… over the tunnel └── native agent logs
```

## Package responsibilities

| Package | Responsibility |
| --- | --- |
| `cmd/delta-agent` | CLI dispatch (`serve`, `host`, `attach`, `doctor`, `backup`, `export`, `restore`), logger, process lifecycle, runtime backend selection through `internal/runtimebackend` |
| `internal/config` | TOML load, defaults, validation, XDG paths, `~` expansion; the live-settings override layer (`Overrides.Apply`) |
| `internal/model` | Shared domain types and state predicates; no I/O imports |
| `internal/store` | SQLite access, migrations (pre-migration copy, newer-schema guard), repositories, FTS, backup/restore/export/retention |
| `internal/herdr` | Wire client: request correlation, single-use control connections, subscription connection, reconnect supervisor, session bootstrap (herdr, or the built-in host's binary and socket) |
| `internal/runtimebackend` | `[runtime]` → client configuration for herdr or the built-in host (binary, args, socket, log, systemd scope); shared by serve, doctor and the live Settings switch |
| `internal/instancelock` | Exclusive database and runtime flocks; a live backend switch takes the new runtime's lock before releasing the old one |
| `internal/termhost` | Built-in terminal host: a PTY per pane, agent lifecycle from the terminal's foreground process group, screen-rule agent status, and herdr's protocol-22 subset over a unix socket |
| `internal/vt` | Terminal emulator behind the host: screen, scrollback, alternate screen, synchronized output, title and progress reports, and reads in herdr's text and ANSI formats |
| `internal/orchestrator` | The application core: task lifecycle, runs, queue, context composition, dialogs, transcripts, projects, library, kept settings, schedules, triggers, issues, artifacts |
| `internal/transcript` | Normalizes Claude JSONL, Codex rollouts, OpenCode SQLite and Antigravity CLI JSONL transcripts into messages and usage |
| `internal/prompt` | Parses the dialog an agent TUI draws (permissions, questions, plan approval) |
| `internal/events` | In-process pub/sub for SSE notifications |
| `internal/health` | System check types (`Check` with its explanation and fix), doctor's printer and its verdict (`Summary.Ready`, `Verdict`), and `Explain`: a raw Go error in plain words for the API error `hint` (stdlib only). The checks themselves live in `cmd/delta-agent/doctor_checks.go`; `serve` hands them to the API, which runs them at start, every 30 minutes, when another terminal host answers and on demand for Settings › Health |
| `internal/worktree` | git worktree create/diff/merge/remove (refuses dirty checkouts); cloning a remote repository for a new project; shared-checkout snapshots and snapshot diffs; push + `gh pr create` / `glab mr create` / `az repos pr create` |
| `internal/limits` | Plan usage for Claude, Codex, OpenCode and Antigravity CLI, plus manual Codex reset redemption |
| `internal/pricing` | models.dev list prices (embedded snapshot, daily refresh into `<data dir>/pricing.json`) that put a cost on Codex and subscription OpenCode usage, and on Claude usage until Claude Code's exit record brings its own |
| `internal/artifacts` | `delta-agent:artifact` parser and `.delta-agent-artifacts/` working folder |
| `internal/textdiff` | Bounded Myers line diff (stdlib only) for artifact version diffs |
| `internal/learnings` | `delta-agent:learnings` parser (memories/skills proposals) |
| `internal/agentsetup` | `delta-agent:agents` parser: a retired block, stripped and answered with a status line |
| `internal/agentproposal` | Forgiving parser of the agents a model proposes for a project in Agent mode; turns Autopilot into Manage |
| `internal/subtasks` | `delta-agent:subtask` delegation block parser |
| `internal/issues` | `delta-agent:issue` proposal block parser (backlog) |
| `internal/agentskills` | Read-only scan of the built-in agent CLIs' skill and command folders behind the slash menu (Claude, Codex, OpenCode, Antigravity CLI; its `.agents/skills` and `~/.gemini` folders). For an agent in a container or under the agent user it reads below the checkout and that agent's home only (`Roots.Checkout`, `folder.go`) |
| `internal/skillrepo` | Parses GitHub addresses, shallow-clones a repository and scans it for `SKILL.md` folders (Library → Load skills from GitHub) |
| `internal/projectfs` | Read-only listing and reading of a project's files for the file pane, confined to the project root with `os.Root` |
| `internal/scratchpad` | Conservative Claude session-scratchpad cleanup: `/proc` liveness, bounded project-reference scan, symlink-safe removal and byte accounting; the agent-user side (`CleanAsAgent`, `RunAsAgent`) shared by the server and a runner |
| `internal/modules` | The catalogue of optional feature modules and the per-project effective set (stdlib only) |
| `internal/i18n` | Text the server words for a person, as messages the panel's catalogue holds: `Define` (key, English ICU, translator's note), the English and a `{code, params}` for each (stdlib only; `model` and any package may import it) |
| `internal/agentcheck` | What first-run setup asks each agent CLI: version against the verified range, sign-in state and the command to sign in or install (stdlib and `internal/i18n` only) |
| `internal/userauth` | User accounts' primitives: roles and their rank, PBKDF2-HMAC-SHA512 password hashes, session (`pls_`) and personal API (`plu_`) tokens stored as SHA-256, username and display-name rules (stdlib only) |
| `internal/webauthn` | Passkeys: the relying party from an origin, WebAuthn L3 JSON options, registration and assertion checks, COSE keys, a bounded CBOR decoder (stdlib only) |
| `internal/oidc` | Single sign-on: OpenID Connect discovery, authorization URL with PKCE, code exchange, JWKS and ID-token checks (stdlib only) |
| `internal/secretbox` | AES-256-GCM sealing of connection and secret values with the instance key (`secrets.key`) |
| `internal/api` | HTTP routing, auth/origin/host guards, SSE, metrics, embedded SPA |
| `web` | React SPA (pages, components, hooks, API client, fixtures) |

Dependency direction is one-way:
`cmd → api → orchestrator → {store, herdr, transcript, scratchpad, worktree, config, events, pricing, modules}`; `config → modules`.
The API never queries SQLite or performs herdr operations itself; those stay
behind the orchestrator (it only references their types and sentinel errors).
`model` depends only on `internal/i18n`.

## HTTP request path

`api.NewWithOptions(...).Handler()` returns
`logging(guard(mux))`.

1. **Canonical path.** `..`, encoded separators and trailing slashes are
   rejected with `400 invalid_path` before routing.
2. **Host guard** (API paths only). The `Host` must be loopback, the concrete
   listen address, `[server] public_url`'s host, or listed in
   `[server] allowed_hosts`; otherwise `403 host_forbidden`. This closes DNS
   rebinding. The SPA itself still loads.
3. **Origin guard** (mutating API requests with `Origin`). It must match the
   request host, `[server] public_url` or `[server] allowed_origins`;
   otherwise `403 origin_forbidden`.
4. **Auth** when an operator token is set (a new install makes one) or a user
   account exists.
   `/api/health`, `/api/metrics` and `/api/auth/*` are public. `identify`
   (`internal/api/caller.go`) reads, in order: a run's own `plt_run_` token
   (always the agent's), the `platform_session` cookie, a personal API token
   (`plu_`), then an operator session (`plo_`, the `platform_token` cookie) or
   the operator token (`Authorization: Bearer` or `X-Platform-Token`). Failure
   is `401 unauthorized`, or `429 too_many_attempts` once the client presented
   ten different wrong operator tokens (`internal/api/token_guesses.go`). A run token is an agent's: the human gates answer it
   `403 human_gate`, and another task's secrets `403 task_scope`.
5. **Role** for a person (`internal/api/roles.go`): every read needs viewer,
   every mutating route operator, and the listed admin routes admin;
   otherwise `403 role_forbidden`. The operator token, and every caller with
   sign-in off, is an admin. A person an admin limited to some projects
   then passes project membership (`internal/api/membership.go`):
   another project's row is `404 not_found`, another project or none named
   is `403 project_forbidden`, a role too low there `403 role_forbidden`,
   and a route no table lists is refused. A run token passes the same check
   after its human gates, with its task's project as the only one it
   reaches; a request of an agent that names no project is about
   that one. Rows and folders named inside a request body are checked by the
   orchestrator (`internal/orchestrator/project_scope.go`): every row
   must belong to the request's project for every caller (unfiled rows are not
   shared), and a limited person or agent may name as `repo_path` only the
   project's folder, below it or one of its worktrees, or for a follow-up or
   subtask exactly its parent's folder. The guard then puts the
   caller on the request context and, for a person, a `model.Actor`
   (`model.WithActor`), which the store stamps on every timeline event and on
   user/system messages written under that context.
6. **Route handler** decodes JSON, validates shape, calls one orchestrator
   method and writes JSON. Orchestrator sentinel errors map centrally in
   `writeError` (`invalid_input`, `not_found`, `queue_full`,
   `usage_exhausted`, `worktree_dirty`,
   `merge_conflict`, `illegal_transition`, `dialog_changed`,
   `rubric_incomplete`, `herdr_unavailable`, `internal_error`, …).
7. **Logging/metrics** wrap the whole pass.

Task-returning mutations return a full `TaskView`. The authoritative route list
and payloads are in [contracts/api.md](contracts/api.md).

## Task creation

`Orchestrator.CreateTask` resolves the request in this order:

- **Prompt/title**: explicit request → template → derived from the prompt.
- **Repository**: explicit `repo_path` → template → kept settings → the selected
  project's path.
- **Agent kind**: explicit → template → kept settings → `[agents] default`, or the
  first configured platform when the default is not configured. A kind that
  is not in the effective `[agents] allowed` list (config.toml plus the
  `agents.allowed` live override) or `[[agents.custom]]` is refused.
- **Model/effort**: explicit → template → kept settings → the agent account's default
  (only on that account's default platform, and the effort only with its
  model), then validated per kind.
- **Claude account**: explicit `agent_account` → template → kept settings → a
  same-kind parent → the default account. Task-level absence inherits, while
  `""` or `"default"` explicitly selects Default. The template and kept layers are
  tri-state: absent or `""` defers, `"default"` explicitly pins Default, and a
  named id pins that account. Only same-kind layers count, and the first layer
  with a pin wins, so a Default template overrides a named kept account and a
  Default kept account overrides a named parent. The resolved account is stored
  once as `agent_account` plus `agent_config_dir`; a pin that names a removed
  account refuses creation with `invalid_input` rather than falling back to
  other credentials. Several Claude accounts may share one config directory
  (including `~/.claude`) when each uses its own stored sign-in. An added
  account may have an empty `config_dir`: its runs start without
  `CLAUDE_CONFIG_DIR` (like Default) and need a sign-in Delta Agent holds;
  without one the start fails before a workspace is created and its stored
  sign-in is removed with the account. Existing empty layer values keep
  deferring; no migration is needed.
- **Worktree**: explicit → template → kept settings → on. The result only holds
  while `[git] worktrees` is on and the folder is a git checkout with a commit
  (`canWorktree`); otherwise the task runs in the folder. New
  templates default to on, so one that is off declines worktrees for its tasks.

A subtask sets kind, account, model and effort explicitly, so none of these
layers applies to it; see [Subtasks](#subtasks).

A queued edit that changes `agent_kind` re-resolves model, effort and Claude
account with creation precedence: explicit → the original template → kept settings →
same-kind parent. The task records `template_id` at creation for this later
lookup; a deleted template is ignored, leaving the kept/parent fallback. An
edit that leaves the kind unchanged preserves the task's resolved account.
Changing the kind or account also clears its usage hold and usage-limit marker.
Removing an account never changes existing tasks, and a stale template or kept
pin refuses new work until it is cleared or replaced.

Schedules and triggers call this same path and carry no account field of their
own, so their tasks inherit it from the template they name or the settings they keep,
at each run.

**Kept settings** (`model.KeptSettings`) are the copy of a named agent a
schedule, a trigger or a task carries since Work's named agents were archived;
most work has none. `keptProfile` puts them where the agent stood in the order
above. See [Archived named agents](runtime-model.md#archived-named-agents).
- **Context**: kept instructions, a delegation note for subtasks, rubric
  criteria, the subtask protocol when delegation is allowed, skills and scoped memories are rendered once into
  `task.context` (16 KiB; Delta Agent's sections are left out before the agent's
  own, and a marker says what was trimmed). Built-in guides are pointers to
  their files in `.delta-agent-artifacts/skills/`. The user brief stays in
  `task.prompt`.

The task is inserted in `queued`. With `auto_start` it is handed to the queue
loop, which admits it when a slot is free and herdr is reachable; otherwise
`POST /api/tasks/{id}/start` starts it. Dependencies (`depends_on`) gate
admission until the dependency is `done`.

**Pause.** A pause (`pause` table, global row with an empty `project_id` or
one per project) holds new agent work back: `admitQueued` skips the paused
projects' tasks (a global pause skips the whole pass), `startTask` refuses a
manual start or retry with `PausedError` (`409 paused`), checking again when
the attempt registers under `o.mu`, `runSchedule` records the due occurrence as
`schedule.skipped` (`reason: paused`) and moves on, `fireTrigger` skips a task
trigger, and `captureSubtasks` refuses the blocks. Running agents finish their
turn. `o.pauses` is an immutable snapshot behind an atomic pointer, replaced
under `pauseMu` after the store write, so every check reads it without a lock.
It is loaded in `New` before any loop starts; a failed read fails closed to a
global pause. Stop-all pauses, then stops the tasks that are starting,
running, waiting for input or on background work, one at a time.

**Editing, deleting and reordering queued work.** Until the scheduler admits
it, a queued task can be edited (`PATCH /api/tasks/{id}`); its context
snapshot is rendered again from the recorded `context_inputs`, because nothing
has been delivered yet. Afterwards only the title can change. The write runs
under `holdMu` then `o.mu` (the locks admission and starts take), is refused
while the task is in `o.admitted`, `o.starting` or `o.active`, and is
conditional on `status = 'queued'` in SQL. Every edit, queued delete and
reorder bumps `queueEpoch` under `o.mu`; a drain pass records the epoch before
it reads the queue and admits nothing if it moved, then runs again. So no
pass admits from a stale autostart flag, dependency or order, and a start
that registers after the edit re-reads the edited row. `DELETE` takes only
queued or terminal tasks and shares `deleteTaskRows` with retention. Both,
and a deleted sample project, then remove the task's run wrapper folder
(`<data dir>/task-scope/<task>`, `removeTaskScopeDir`), and the retention
loop sweeps any folder no task owns at boot and daily, whatever
`retention_days` is (`sweepTaskScopeDirs`). A run on a runner has
its folder in the runner's data directory: the deletion removes it on every
connected runner the task or its runs went on (`removeRunnerTaskScopeDirs`;
a runner that fails is not asked again in that retention pass), the daily
sweep lists every connected runner too, and `ConnectRunner` sweeps a runner
once it connects, which clears what deletions left while it was away.

**Limit-aware admission.** `cmd/delta-agent` builds one `limits.Collector` and
gives it to both the API (`GET /api/limits`) and the orchestrator
(`SetUsageSource`). The orchestrator never imports `api`. Each queue pass
evaluates only admissible candidates and reads usage through a 60 s
single-flight cache, never holding `o.mu` or the DB during the read. A
candidate whose account (kind, plus account for claude) has an exhausted
window with a reset still ahead is held: `task.queue_hold` is persisted, one
`queue.held` row is written, and `task.updated` is published. Later tasks are
still admitted. The hold is released with one `queue.released` row when the
reset passes, a reading shows headroom, or usage becomes unknown. A plan in
the project's `extra_usage` (its cost policy) never holds its tasks. A task on a
remote runner is read against that runner's own collector, through a cache
per runner (`usageSnapshotFor`); a pooled task is assessed per candidate
runner as it is placed (`placePooled`), between the usage holds and the slot
count, since both ask the runners over their connections. Unknown,
unavailable or stale (over 15 min) usage fails open, except that an old Claude
reading still counts for the windows that were used up and have not reset
(`limits.StillFull`). Antigravity CLI's usage
comes from `agy usage --json` (two model groups, each with a weekly and a
5-hour window): its Gemini models are assessed only against the Gemini windows
and its Claude/GPT models only against the third-party windows, an empty task
model uses the configured default model (`Provider.DefaultModel` from
`settings.json`), and an unrecognised model checks every window. A Claude
plan's weekly limit for one line of models holds only that line
(`Provider.WindowsForModel`, one rule for all that judges a plan). It falls back
to unknown when unavailable. A task can switch
to an enabled, installed target with usage `unknown`. A task that hits a usage
limit is also marked `usage_limited` (migration 0082): from a queue hold, a
trusted snapshot, the agent screen or transcript, or a refused manual start;
`task.usage_limited` timeline rows record changes and `GetTask`/`ListTasks`
mark lazily from the cached snapshot. The marker is cleared only by a fresh
start, a switch, done, a hold release or a queued edit that changes kind or
account. There is no automatic account failover; the legacy
`account_failover` columns on task, template and profile are ignored. The
store clears `queue_hold` on every status change away from `queued`.

**Switching after a usage limit.** A person can move a task that is marked
`usage_limited` (or queued with a `usage_exhausted` hold) to any configured
built-in subscription installed on its machine and any model and effort that
subscription offers. `TaskSwitchOptions` lists the choices with their plan and
usage state; `SwitchTaskAs` validates input, project policy, pause state and
installed agent, stops an active run (closing its workspace, ending it with
reason `switched`) or a non-startable status, updates the task and clears its
hold and marker in one guarded store transaction under `usage.holdMu`, writes
the marker/hold/timeline rows and `task.switched`, resets task spend, and starts
a fresh run with `Force` and a switch handoff. The handoff carries the
conversation so far with the switch wording, the new run gets a
`server.status.switchedStart` status line, and `run.starting` carries
`switched`, `from` and `to`. Between Claude Code accounts the person can keep the
session: its log is copied to the other account's folder and the new run resumes
a copy of it (`task_switch_session.go`). Switching is a human gate and is refused while
starting, admitted, moving, cleaning up or already switching. A new-run start
failure returns `SwitchStartError` after the task has switched; old-run
markers are suppressed while the switch is in flight.

**Cost limits.** Before usage, admission checks cost (`costAdmission` →
`costHold`): the project policy (agent/account allowlists, monthly budget),
then the platform spend policy (`spend_policy`, one revisioned row; migration
0055): monthly and daily budgets over all tasks, then the automation daily
budget, which counts and holds only tasks whose origin is a schedule or
trigger (`automationOriginOf`, through `created_by_task_id`). Sums come from
`store.SpendBetween`, recorded run cost attributed to the run's start with
resumed-run deltas, plus what Agent chat cost (`chat_spend`, migration 0114: one
row per turn, report job or scheduled run, without owner or thread, kept 60
days), and are read only for limits that are set. A held task
gets `platform_budget_reached` or `automation_budget_reached`; manual starts,
retries and follow-up prompts get `409` with the same code. Budgets bound new
work only; running work is bounded by the **task limit**: after every
`recordUsage` the task's spend since `task.spend_base_usd` (the meter a
person's reply, handback or retry resets to the task's total) is compared with
the lower of the platform and project task limits. At the limit the task
moves to `needs_input`, the agent gets its interrupt key while herdr reports it
working (again every 20 s, stop after three), `settledStatusLocked` keeps a
settling turn in `needs_input`, and agent-sent prompts are refused until a
person acts. Alerts (`spend.alert`, desktop, `spend_alert` webhook) are claimed
once per limit, period, limit value and level in `spend_alert`. Agent chat
checks the same budgets before each turn or job (`chat_spend.go`).

**Billing modes.** Every limit counts only work billed by API key (migration
0056). `agent_billing` holds the mode a person chose per agent
account (`subscription` or `api_key`; account `default` or a
`claude_account` id for Claude, `''` for the others); an account without a row
counts like an API key. `startCreateRun` copies the account's mode onto
`run.billing`, so a later change leaves recorded spend where it was counted;
a run with `NULL` (no mode yet, or from before the migration) follows its
account's current mode. `store.runBillingSQL` resolves that per run, and
`SpendBetween` and the task meter (`taskSpendSQL`) split on it after the
resumed-run deltas are taken, so `ProjectCostStatus`/`SpendStatus` also report
the subscription share apart. `costHold` takes the work's billing (the
account's for a start, the run's for a follow-up): no budget holds
subscription work, though the project's allowlists still do. A mode change
bumps the queue epoch and kicks the queue, so holds are re-decided at once.

## Starting a run

Every attempt creates a new `run` row. The sequence in
`orchestrator/run.go` is:

1. Validate the transition and cancel any in-flight start intent.
2. Optionally create a git worktree/branch (when enabled). Git runs under a
   bounded context independent of caller cancellation, and the completed path is
   recorded under a separate bounded write. Cancellation before that write
   removes the unrecorded checkout but keeps its branch; a later start can adopt
   a clean, registered checkout left by a process crash. Without a worktree,
   snapshot the shared checkout as a git tree and store it as
   `run.base_tree` (see [Changes, review and pull requests](#changes-review-and-pull-requests)).
   A failed snapshot is logged and never fails the start.
3. Ensure `.delta-agent-artifacts/` exists, write type guides and export any
   referenced artifacts and attached images (images on every run, resumed
   ones included).
4. Resolve launch arguments (resume, model, effort, extra account env) and
   the run's permission mode (`orchestrator/permissions.go`: the CLI flags,
   `OPENCODE_CONFIG_CONTENT` for OpenCode, `--settings` JSON for Antigravity
   CLI; the mode is stored on the run and passed again on every resume),
   then the project's
   connections: an MCP config the agent CLI loads at launch and
   API credentials for the shell (see
   [Connections and secrets](#connections-and-secrets)).
5. `workspace.create` in herdr with the working directory, a stable
   `task-<short id>` label and the run environment.
6. `agent.start` in the created pane, recording workspace/pane/agent name,
   then wait for it to read ready. An OpenCode agent also has to show its
   composer, and its "Session location unavailable" screen is recovered or
   fails the start with `agent_location_unavailable`
   (`orchestrator/opencode_startup.go`, see
   [docs/notes/herdr.md](notes/herdr.md)).
7. Deliver the composed context and brief through `agent.prompt`; the delivery
   marker (`run.prompt_delivery_id`) makes this durable across a restart and
   prevents duplicate prompts on resume.
8. Attach a transcript source and tail it into normalized `message` rows
   (Claude Code, Codex, OpenCode and Antigravity CLI).
9. Publish timeline events and SSE notifications on every transition.

A failed resume (`resume_failed`: the agent refused the resume arguments or
exited before it was ready) falls back exactly once to a fresh run. Retry
resumes only a session that got a turn (`sessionHasConversation`); an agent
that exits while it starts is seen within a second (`waitAgentReady`), its
terminal's last lines kept on the timeline (`agent.start_exited`).

Shutdown cancels in-flight starts and drains them for up to `ShutdownGrace`
(two minutes for worktree creation plus bounded cleanup/persistence), so Git
can finish registering or cleaning a checkout before SQLite closes and the
process exits. `http.Server.Shutdown` never cancels a request, and a start
from the UI runs inside its request, so serve calls
`Orchestrator.BeginShutdown` before HTTP shutdown waits: it cancels the starts
in flight like a user stop (each settles to `stopped`) and refuses new ones,
manual or queued, while live runs keep their transitions until `Close`. The
API also registers `CloseStreams` as a shutdown hook: open SSE streams end
when shutdown begins, and only real in-flight requests use the grace. HTTP
shutdown and the deferred `Orchestrator.Close` then wait on the same cancelled
work against one `ShutdownGrace` deadline (Close keeps a 5 s floor for the
reads it cancels itself), so `scripts/server.sh stop` waits `ShutdownGrace`
plus a margin (180 s) before it falls back to SIGKILL.

### Login service

`delta-agent service install` (`cmd/delta-agent/service*.go`) makes the server a
login service: a systemd user unit (`delta-agent.service`) on Linux, a launchd
agent (`local.delta-agent`) on macOS. It runs `delta-agent serve --config <file>`
with the installing shell's `PATH` (task-scope wrapper directories dropped),
locale and XDG folders, and appends its output to `<data dir>/server.log`.
The guarantee is that stopping or restarting the service never ends an agent.
The unit stops only its main process (`KillMode=process`), and an OOM kill of
a child does not stop it (`OOMPolicy=continue`). It sits in `deltaagent.slice`
beside the terminal host's own scope and the task scopes. The plist sets
`AbandonProcessGroup`, so launchd leaves the processes the server started.
herdr runs in a session of its own either way. Both managers wait
`ShutdownGrace` + 30 s (`serviceStopTimeout`) before SIGKILL, and restart the
server after a crash (systemd gives up after 5 failed starts in 2 minutes).

A server started outside the service holds `<db>.lock`, so the service would
only fail beside it. The CLI checks the lock first and starts the service
only after `--replace` has stopped that server: SIGTERM to the pid its health
answer (or the lock file) names, then a wait for the lock. `delta-agent doctor`
and Settings › Health report the service in `server.login_service`, and
compare its main pid with the checking server's own. The check also warns when
the service runs another binary than doctor's own, and when the running
version lacks commits of the checkout its binary was built in
(`checkoutAhead`).

## Subtasks

An agent delegates by ending a reply with a `delta-agent:subtask` block
(`internal/subtasks`). The tailer strips complete blocks from the visible
reply, like artifacts and learnings, and `captureSubtasks`
(`orchestrator/subtasks.go`) checks each block's `agent` (the parent's own
kind; an archived agent's id, name or handle is refused with what to write
instead) and calls `CreateTask` with `parent_id`, the block's `subtask_key` and
`depends_on` for an `after:` sibling. The child is an ordinary autostarted task: queue limits,
worktrees and context composition apply unchanged.

- **Runs like its parent.** `subtaskInput` passes every agent setting
  explicitly, so no configured default replaces it: the
  parent's agent kind, and for claude
  the parent's account and config directory. Model and
  effort are the block's `model:`/`effort:` lines for a claude or codex
  parent, each falling back to the parent's own value; an opencode or agy
  parent's subtasks always take its model and effort and ignore those lines. A block
  naming another agent kind is refused. The protocol in the parent's context
  (`subtaskRunner`) says so and, for claude and codex, lists the models and
  efforts to choose from. It also says not to start a subtask on a model more
  expensive than the parent's unless the work needs it, and to ask the human
  first when it does.

- **Idempotent.** `task(parent_id, subtask_key)` is unique; a transcript
  re-read or a recovered conversation finds the existing row instead of
  creating another.
- **Bounded in depth, not in number.** A task may start any number of
  subtasks, in one reply or over many; the queue's concurrency limit paces
  them, and so do the spend limits for agents billed by the token. Depth stops
  at 2: a root task and its subtasks may delegate, a subtask's subtask is told
  it cannot.
- **Visible.** The parent conversation gets a status line for what started and
  for each rejected block. When a subtask reaches `review`, `failed`, `done` or
  `stopped`, `reportSubtaskStatus` adds one status line to the parent's latest
  run and a `subtask.<status>` timeline event. Nothing is typed into the
  parent agent automatically, sub-issue subtasks aside (below); the human
  reviews every subtask.
- **Handed back by the human.** `orchestrator/handback.go` composes a finished
  (`review` or `done`) subtask's outcome: a `## Subtask outcome: <key>`
  section with title, agent and status, the last assistant text of its latest
  run (capped at 8 KiB), its artifacts, a changed-files summary when
  `TaskDiff` succeeds within 10 s (silently omitted otherwise) and the rubric
  verdicts. `GET /api/tasks/{id}/handback` previews it; `POST` (`SendHandback`)
  delivers it, or the human's edit, through `sendMessage` (the
  `POST /messages` path without slash-skill expansion) with the artifacts as
  references. Several subtasks give one message with a section each, at most 8
  per message (`maxHandbackSubtasks`). Each message costs a parent turn that
  sends its whole context again, so the preview's `add_ready` adds the
  parent's other ready subtasks (finished, not sent) to the named ones, and
  the preview reports `ready`, `open_subtasks` and `parent_agent`: the live
  run's newest main-conversation call as the transcript tailer last read it
  (`transcript.Usage.Last`, kept on `activeRun.lastCall` by `noteLastCall`):
  its prompt tokens, its time (else the run's last activity) and the cache
  lifetime the session's writes show. The parent
  must have a live agent that is idle: mid-turn, at a dialog or still starting
  is `409 parent_busy`; stopped, done or failed is `409 parent_not_live`, and
  the UI offers a prefilled follow-up of the parent instead. `task.handed_back_at`
  (migration 0018) records the send; sending again needs `resend`. Each send
  writes `subtask.handed_back` on the parent and every subtask, and can mark the
  subtasks done after the rubric gate is checked up front.
- **Waited on.** A parent whose turn settles while a subtask is open is
  `waiting`, and moves to `review` when the last one settles (see
  Lifecycle). An automation parent closes only after every subtask has ended.
- **Sub-issues** (`orchestrator/sub_issues.go`). A task on an issue with open
  sub-issues gets a `## Sub-issues` context section and starts one subtask per
  sub-issue with an `issue:` line. `checkSubIssue` enforces the blockers, one
  live task and three attempts per sub-issue. The subtask is filed under the
  sub-issue, so the issue loop moves its status. Like every subtask's, its
  worktree branches from the parent's branch and merges back into it
  (`subtaskBase`, `worktree.AdoptOrCreateFrom`). `deliverSubIssues` runs in
  the subtask wait loop: once the subtask's and the parent's turns have been
  quiet for 8 s it sends the outcomes, failures included, with the refused
  blocks and the state of every open sub-issue; a pause or a busy agent
  delays it. An unsent outcome counts as an open subtask, so the parent stays
  `waiting`. A refused block is recorded per message (`subtask.refused` with
  `source`), so a transcript re-read neither starts it late nor repeats it.
- **Drawn as a family.** `linkDashboardSubtasks` (`orchestrator/subtasks.go`)
  links the dashboard in three batched reads (`ListSubtasksOf`,
  `HandedBackAt`, `TaskTitles`): a subtask's `DashboardRun` carries
  `parent_id`, `subtask_key` and `parent_title`, a parent's carries
  `subtasks` (without profiles), and a queued subtask's `TaskView` carries
  `parent_title`. The dashboard nests running subtasks under their parent
  with a neutral tree, lists a parent's subtasks on its call card and names
  the parent on a subtask's card, queue row and finished row; the track
  diagram draws subtasks as smaller cars coupled to their family and lights
  the whole family on hover. `ListTasks` names every subtask's parent the
  same way (`nameSubtaskParents`: the listed tasks, then one `TaskTitles`
  read for parents a filter left out), and the Tasks list nests a subtask
  under its parent within a status group, on the same tree (`treeRows` in
  `web/src/lib/subtasks.ts`, `components/TreeLines.tsx`). It also lists
  each parent's whole family (`linkListSubtasks`: `ListSubtasksOf`,
  `HandedBackAt`), read for the listed parents, so the Tasks list can say
  what a waiting parent waits on and draw its lamps even when a search,
  filter or the row limit leaves the subtasks off the list.
- `ChildTaskIDs` (follow-ups) excludes subtasks; `ListSubtasks` feeds
  `TaskView.subtasks`.
- `[agents] subtasks = false` skips the protocol and capture.
Agent dialogs move the task to `needs_input`; an exit without a human decision
leaves it `review` or `failed`, never `done`. A subtask of an automation task
is unattended like its parent and closes itself when its turn settles (see
Lifecycle).

## Issues

An issue (`internal/orchestrator/issues.go`, `store/issue.go`) is a project
work item with an identifier (`ABC-42`); tasks are attempts at it.

- **Linking.** `CreateTask` takes `issue_id` (id or identifier) and a
  follow-up or subtask inherits its parent's. `StartIssue` is `CreateTask` with
  defaults from the issue (prompt from the description). `composeTaskContext` adds a `## Work tracking` section naming the
  issue and the work-tracking guide unless that built-in skill is archived.
- **Following.** `publish` calls `noteTaskChanged` for every `task.created`
  and `task.updated`, which marks the task's issue dirty and kicks the issue
  loop without blocking (`publish` runs under `o.mu`). The loop's
  `SyncIssues` recomputes each dirty issue under `issueMu`: an active task
  makes it `in_progress`, otherwise a task in `review` makes it `in_review`,
  otherwise it stays. Closed issues are never moved, nothing automatic sets
  `done`, and each move writes `issue.status` with `by: "task"`. Triage and
  deferred issues (`IssueStatus.Parked`) are not moved by the loop either. Calls of `SyncIssues` are
  serialised (`issueSyncRun`), so a call that finds the dirty set already
  taken waits for the loop's sync to finish; tests rely on that to drain
  synchronously. The human's create or link of a
  task under one (`syncIssueStatusAs` with the human caller) is an accept and
  applies `followStatus` once, as the human's start does, while an agent's
  create, link or bake-off under a parked issue is refused
  (`authorizeIssueLink`, `ErrHumanGate`). For a task
  that is `done`, `recordIssueFix` (`issue_fix.go`) appends a `## Fix:`
  section (final reply + changed files) to the issue description once per
  run, keyed by an `issue.fix` event; it never changes the issue's status.
- **Queue.** `queueOrder` joins the issue and admits by priority rank
  (urgent, high, normal, low), then the manual `task.queue_rank`
  (`POST /api/queue/order`; NULL ranks by `created_at`), then age. Usage holds
  skip a task without changing that order. A reorder never moves a task
  across bands.
- **Proposals.** The tailer strips `delta-agent:issue` blocks
  (`internal/issues`) like the other protocols, and `captureIssues` files each
  as a `triage` issue with `source: "agent"`. With the Issues module off the
  block stays in the reply unfiled (see Feature modules). A fingerprint of title and
  description, unique per source task, keeps a re-read transcript from filing
  twice. A trigger with `action: "issue"` files the rendered brief the same
  way.
- **Ranking.** `sort_order` is a float; a move takes the midpoint of its
  neighbours and renumbers the project when the gap gets too small.

## Changes, review and pull requests

`GET /api/tasks/{id}/diff` (`orchestrator/worktree.go` `TaskDiff`) has two modes:

- **worktree**: the task's worktree against its base commit, as before.
- **snapshot**: a task in a shared checkout. At its first run start,
  `snapshotCheckout` (`orchestrator/run.go`) calls `worktree.Snapshot`, which
  copies the real index to a temporary file, points `GIT_INDEX_FILE` at it,
  runs `git add -A` and `git write-tree` over the whole repository, and stores
  the tree id on the run. The real index, `HEAD` and the working tree are never
  touched, and ignored files are left out. Later runs (retry, resume, the
  resume fallback) carry the first tree forward like `base_commit`, so the
  diff spans the whole task. The diff is that tree against a fresh snapshot,
  in the same `DiffResult` shape (`mode`, `base_tree`, `base_at`).

The snapshot runs between the worktree step and the artifact export, holds no
lock or database connection while git runs, re-checks the start intent before
and after, and is bounded by a 60 s timeout. A folder outside git gets no
snapshot and its diff is `409 not_a_repository`; a run that predates the
feature (or whose snapshot failed) gets `404`. Snapshot trees are not
referenced by any ref, so `git gc` may prune one after about two weeks; the
diff then reports `404` saying so.

A shared-checkout diff contains every change since the snapshot, including
other tasks' and the human's edits. When cheap, files are attributed:
`markTouched` (`orchestrator/changes.go`) reads the task's stored `tool_use`
inputs (Claude Edit/Write/MultiEdit/NotebookEdit, OpenCode edit/write/patch,
Codex apply_patch headers) with one query and marks matching files
`touched`. Shell commands are not attributed.

Review comments are a browser feature: the Changes view keeps them in
`localStorage` per task, and **Send review** composes one message (file, line,
quoted line, comment) through the ordinary `POST /api/tasks/{id}/messages`
path when the agent is live and settled, or prefills the follow-up dialog when
it is not. The server stores nothing new for a review.

### Branches and merging

A task's branch (`orchestrator/branches.go` `taskBranch`) is its latest run's
worktree branch, else the newest `run.checkout_branch`: the branch a
shared-checkout run's checkout had checked out. `recordCheckoutBranch` reads it
with `git symbolic-ref` at start (after the snapshot) and `transition` reads it
again in the background (`refreshCheckoutBranch`) whenever a task leaves an
active state, so a branch the agent switched to is the one merged. A detached
`HEAD` keeps the recorded value.

Merging (`worktree.MergeInto`) never switches a checkout. When the base branch
is checked out in some worktree, a guard refuses if another live task works
inside that checkout (`liveRunsIn`, by the run's worktree path or the task's
folder), then `git merge --no-ff` runs there and aborts on conflict. When the
base is checked out nowhere, a merge commit is built with
`git merge-tree --write-tree` and `git commit-tree` and the base ref moves with
`git update-ref <ref> <new> <old>`, so a concurrent change to the base makes it
fail instead of losing a commit. This is what lets a shared-checkout task on a
feature branch merge into `main` without leaving that branch. The merge and
the branch listing (`base_checkout` on `GET /api/branches` and
`GET /api/tasks/{id}/branch`) pick the checkout with one helper
(`mergeCheckout`), so both merge dialogs name the outcome that will happen.

`GET /api/branches` (`ProjectBranches`) lists each project repository's local
branches with `git for-each-ref` (ahead/behind via `%(ahead-behind:)`, falling
back to `git rev-list --count`), the worktrees from
`git worktree list --porcelain`, and dirty state with
`git --no-optional-locks status`, then attaches tasks from `store.ListBranchRuns`.
`MergeBranch`, `OpenBranchPullRequest` and `CleanupBranch` are the page's human
gates; cleanup checks every refusal before it removes or deletes anything.
Task cleanup (`CleanupTask`) uses the same per-machine live-run check, so
removing a task's worktree refuses while another task runs in it, and a task
queued or starting to continue that worktree or its branch holds it too, with
or without `force`.
`CleanupMergedBranches` (`orchestrator/branch_cleanup_merged.go`) is the
"Clean up all" gate: it lists the project again, judges each confirmed row
with `mergedCleanupBlock` (merged, clean, no unfinished task, no live run on
the branch in any project, checked out nowhere or in an unlocked Delta Agent
worktree) and runs the single cleanup's code (`cleanupBranch`) on the rest,
unforced, one row at a time on a context the client cannot cancel.

The page works per machine. `projectRepos` builds a `branchScope`:
the project folder where it lives (this server, its runner with `~`
expanded, or each connected runner of its pool) and every repository a run
used, on the run's machine, keyed by `repoKey(runner, path)` so a runner's
checkout spelled like a local one never merges with it. Each row's git goes
through that machine's `taskGit` (`machineGit`), which calls
`internal/worktree` here or the runner's branch operations
(`internal/runner/branches.go`, feature `branches-1`). A row's New task
creates the task on the row's machine: `resolveStartTarget` reads
the branch there, and the first start's `prepareStartTarget` reuses the
worktree that has it or checks it out with that machine's git
(`startTargetGit`; on a runner `worktree/on-branch` and `git/merge-base`,
feature `start-target-1`). Owners, live runs and
the done-task test compare only runs on the row's machine. The project
checkout (`checkout.go`) does the same for the files pane's switch, fetch and
pull: `projectCheckoutPlace` resolves the place the pane reads, and
`checkoutUsers` counts only tasks on that machine.

`POST /api/tasks/{id}/pr` (`orchestrator/pullrequest.go`, `worktree/pr.go`) is
a human gate for tasks with a branch (a worktree, or a shared checkout on a
branch other than the default). It opens a GitHub pull request with `gh`, a
GitLab merge request with `glab` or an Azure DevOps pull request with `az`
(its `azure-devops` extension); the body's `provider` picks one, and without
it the provider is detected from the remote's address (`github.com` or a host
containing `github`; `gitlab.com` or a host containing `gitlab`;
`dev.azure.com`, `ssh.dev.azure.com` or `*.visualstudio.com`, or on any other
host a path ending in `{project}/_git/{repo}`, which is Azure DevOps Server).
In order it refuses: an unknown provider value (`invalid_input`), no task
branch (`no_branch`), an active task (`illegal_transition`), a missing branch,
uncommitted worktree changes (`worktree_dirty`), no usable remote
(`no_remote`), no provider given or detected, or Azure DevOps chosen for an
address it cannot read an organization, project and repository from
(`provider_unknown`), the CLI not installed (`gh_missing`/`glab_missing`/
`az_missing`, which also covers a missing `azure-devops` extension) and the
CLI signed out (`gh_unauthenticated`/`glab_unauthenticated`; a failed
`auth status` is retried once with `--hostname <remote host>`; for az,
`az repos show` on the repository failing is `az_unauthenticated`, since az
has no sign-in status covering both `az login` and a personal access token);
none of these pushes anything. The
remote is the branch's configured remote, else the base branch's, else
`origin`, else the only remote. It then runs
`git push <remote> refs/heads/<b>:refs/heads/<b>` (no force, no upstream
config, `GIT_TERMINAL_PROMPT=0`) and either
`gh pr create --head=<b> --title=… --body=… [--base=…]` or
`glab mr create --source-branch=<b> --title=… --description=… --yes
[--target-branch=…]` (glab does not push by itself without `--fill`/`--push`)
or `az repos pr create --organization=… --project=… --repository=…
--detect=false --source-branch=refs/heads/<b> --title=…
[--target-branch=refs/heads/…] [--description=…] --output=json`, with the
organization, project and repository read from the pushed remote's address
rather than az's own detection. Every value is one `--flag=value` exec argument, so nothing
reaches a shell and a value starting with `-` is never read as a flag; az
also reads any value starting with `@` as a file to load, so a title or
description starting with `@` gets a leading space, branches are passed as
full `refs/heads/` refs, and a project or repository starting with `@` is
refused (`provider_unknown`) before the push. Azure DevOps caps a description at
4000 characters; a longer one is cut with a note. Prompts, update checks,
pagers, colour and az's on-demand extension install are switched off through
the CLIs' environment variables. A request that is already open is reported
as `existing`: gh names it in its refusal, for GitLab (whose 409 names only
the API endpoint) it is looked up with `glab mr view <b> --output=json`, and
for Azure DevOps (TF401179) with `az repos pr list
--source-branch=refs/heads/<b> --status=active [--target-branch=…]`. The Azure DevOps link is the
repository's web address plus `/pullrequest/<id>`. The URL is stored on the run
(`run.pr_url`, carried to later runs), a `pr.opened` timeline event (with
`provider`) is written and `task.updated` is published.
`GET /api/tasks/{id}/pr` is the dialog's read-only preflight: the remote, its
address without credentials, the detected provider and whether `gh`, `glab`
and `az` are on `PATH`, from local git and `PATH` lookups only.

### Pull request status

The Pull requests page lists every `run.pr_url` of the project
(`store.ListPullRequestRuns`, grouped per URL by
`orchestrator/pullrequests.go` `pullRequestEntries`) and reads each request's
live state from its provider (`worktree/prbatch.go` `RequestStatuses`; for a
request a runner's task recorded, on that runner through
`/v1/request/status` or, several at once, `/v1/request/statuses`, falling back to this server's CLI when the runner's
is missing or signed out or the runner is away: `requestStatusReads`), which
`ParseRequestURL` names from the stored URL: GitHub's
`{owner}/{repo}/pull/{n}`, GitLab's `{path}/-/merge_requests/{n}` and Azure
DevOps's `…/_git/{repo}/pullrequest/{n}`. Requests are read in batches of up to
25 (`RequestGroup`), so a long list costs a few calls, not a few per row. GitHub
is one `gh api graphql` call per host with an alias per request (review
decision, latest reviews and review requests, comment and review-thread counts,
status-check rollup, mergeable), read again five at a time when GitHub times it
out. GitLab is one `glab api graphql` call per project (a query over several
would pass its complexity limit, which counts what a query asks for and not what
it finds, so it asks for exactly as many as it names and is split when still
refused), asked without `approvalsLeft` on a Community
Edition; when the server's schema refuses it, `glab api` REST calls for each
merge request with its head pipeline, `/approvals`, `/reviewers` (each
reviewer's own state, since `detailed_merge_status` is often `unchecked`) and
`/discussions` paged 100 at a time up to ten pages, until the host answers that
it was asked too often (a free gitlab.com account has about 100 calls a minute); Azure
DevOps is three `az` calls run in parallel (`repos pr show`, `repos pr policy
list`, and `devops invoke` for the threads), since az under WSL takes seconds
per call. Every call names the request's host or organization explicitly and
passes values as single `--flag=value` arguments, as `POST /api/tasks/{id}/pr`
does. Each provider's answer is normalised into one `PullRequestStatus`
(`review`, `comments`, `unresolved`, `ci`, `conflicts`).

A request opened outside Delta Agent (an agent's own `gh pr create`, or one opened
in the browser) is found by branch (`worktree/prfind.go` `FindRequest`: `gh pr
list --head`, `glab mr list --source-branch`, `az repos pr list
--source-branch`) by `orchestrator/prlookup.go`: after a settled turn and in
the background when the Pull requests page lists, rate-limited per task and
capped at 2 lookups at once. A request found is written with
`store.SetRunPRURLIfEmpty`, so it never replaces one a human opened, plus a
`pr.found` timeline event and `task.updated`.

`orchestrator/request_merges.go` looks every 30 seconds, through the same cache,
at the requests of tasks that Agent threads started and, in a project with
`close_merged_tasks` on, of its tasks in review, and records a merge
(`pr.merged`). `thread_follow_ups.go` tells the thread; with the setting on,
`merged_done.go` marks the task done or says what keeps it open.

`prStatusCache` on the orchestrator keeps the last status per URL in memory
(nothing is stored in SQLite): an open request's status is reused for 2
minutes, a closed one for 30, a merged one for 24 hours, a failed read for 30
seconds (the merge loop waits up to 5 minutes when reads keep failing). One read per URL runs at a time and later callers join it, at most 3
reads (each a batch) run at once, and a
read runs in its own goroutine under `context.WithoutCancel` with a 3-minute
bound, so a browser that navigates away does not waste it. A CLI failure is
returned inside the status (`error`, `error_code`), never as an HTTP error, so
one signed-out CLI never fails the page. `GET /api/pull-requests` reads only
the database and the cache; the page then asks
`GET /api/pull-requests/statuses` for the missing or stale ones, 25 of one
host per call (3 on Azure DevOps, whose rows then fill in as they are read),
three calls at a time, and re-lists on task events and every 2 minutes while visible. Only a
URL one of the project's runs recorded is ever read.

## Bake-offs

A bake-off (`orchestrator/bake_off.go`, `store/bake_off.go`, migration 0028)
sends one brief to two or three contenders and leaves the choice to a human.

- **Data.** `bake_off` holds what the contenders share (title, brief,
  repository, issue), `task_ids` (JSON, creation order) and the decision
  (`kept_task_id`, `kept_at`, `decision` JSON). A keep sets the kept task and
  time; a close leaves both unset and carries `decision.closed: true`. Both
  outcomes carry `decision.decided_at`. Each
  contender is an ordinary `task` row with `task.bake_off_id`; there is no
  foreign key, like `schedule_id`. Shared brief images are copied once per
  contender, each with its own id and `image.task_id`, so task deletion removes
  only that contender's copies. Deleting a contender (`DELETE` or retention,
  both `store.deleteTaskRows`) keeps its id in `task_ids` so the comparison keeps
  the column, and the `bake_off` row goes with its last contender.
- **Create.** `CreateBakeOff` runs every contender through `prepareTask` (the
  same validation and context rendering as `CreateTask`), refuses identical
  configurations, checks `worktree.HeadCommit` on the repository with no lock
  held, resolves shared images once and assigns private copy ids, then inserts
  the bake-off, all contenders and all image copies in one transaction and
  announces each through `announceTask` (`task.created` with `bake_off`, SSE,
  queue kick).
- **Forced worktree.** `taskWantsWorktree` returns true for a contender
  whenever a worktree root exists, whatever `[git] worktrees` says, so
  `newStartRun`/`prepareWorktree`, `TaskDiff`, merge, cleanup and the PR
  endpoints all treat it as a worktree task. A contender started without a
  root fails its start rather than run in the shared checkout.
- **Queue.** No special case: contenders are admitted independently by the
  scheduler, against `max_concurrent` and the shared repository's
  `max_per_repo`, and the limit-aware queue can hold one. `GetBakeOff` reads
  each contender's status, `queue_hold`, runs, usage (resume-aware, as in
  insights), durations (from the first run start; waiting on the human comes
  from `store.TaskWaitSpans`), diff stats (`TaskDiff` without the patch, 10 s
  bound each) and the last assistant text.
- **Progress.** `bakeOffProgress` (`orchestrator/bake_off_ready.go`) reads
  where a bake-off stands from its decision and `store.BakeOffTasks` (one query
  for any number of bake-offs, without briefs): running, ready, kept or closed,
  with a status per contender. `GET /api/bake-offs`, `Dashboard.bake_offs` (the
  rail reads it on every page) and `WaitingOnMe.bake_offs` carry it; nothing of
  it is stored, so it is right again as soon as a contender moves.
- **Ready once.** `publish` kicks one goroutine on every task change; a pass
  (`SyncBakeOffs`) takes the undecided bake-offs without `ready_at` whose
  contenders have all settled and not changed for 5 s, claims `ready_at`
  (`store.ClaimBakeOffReady`, migration 0072) and only then announces: timeline
  rows, the `bake_off.ready` SSE event, herdr's popup and the `bake_off_ready`
  channels. A pass skips a bake-off whose keep or close is in progress, because
  that stops the rivals before it stores the decision; the decision kicks the
  loop when it ends. `bakeOffAudience` routes it to the contenders' owner and
  watchers.
- **Keep or close.** `KeepBakeOff` validates, then takes a per-bake-off flag
  under `o.mu` (released before any git or herdr call) and re-reads the row so a
  request cannot act on a stale decision. With a contender and `merge` it calls
  `mergeTask(ctx, id, rivals)`, which excludes the rivals from the live-run check
  (`store.CountActiveRunsForRepo` takes excludes); a refusal returns before
  anything changed. Then `discardContender` stops each non-terminal contender
  not kept (`StopTask`) and force-removes its worktree folder (`CleanupTask` with
  force; the branch is kept), recording failures instead of undoing. An explicit
  `close: true` closes without a winner and applies that cleanup to every
  remaining contender; missing/blank `task_id` without that flag, or a close
  combined with `task_id`/`merge`, is invalid before anything changes.
  `store.SetBakeOffDecision` writes once (`decision IS NULL`), then
  `bake_off.kept` / `bake_off.discarded`, or `bake_off.closed` on every remaining
  contender, and `task.updated` follow. Nothing marks a task done.
- **Edits.** The brief is immutable on a contender (409) and its worktree
  cannot be switched off (400). Linking or unlinking an issue on one contender
  does the same on the others and on the bake-off (`withBakeOffRivals`).
  Deleting a contender writes `bake_off.contender_deleted` on the rest.

## Project checks

A check (`project_check`) is a project command such as `make verify`. The
runner lives in `orchestrator/checks.go` (definitions, queueing, batches,
timeline) and `orchestrator/checkexec.go` (process, output tail):

- **Triggers.** `transition()` is the hook: under `o.mu`, a move into
  `review` bumps the task's check generation and starts
  `startReviewChecks` after the lock is released; any other status change
  cancels the task's batch with a cause (`checksLeftCause`). The paths that
  write status outside `transition` call the same helpers: reconcile's
  settle-on-attach, `startTask` (a new attempt), `StopTask` (also kills a
  manual batch on an already-stopped task) and `finishTaskLocked`.
  `POST /api/tasks/{id}/checks/run` queues all enabled checks or one by id for
  a task in `review`, `waiting`, `stopped` or `failed`.
- **Races.** `checkRunner` keeps a per-task generation. A batch registers with
  the generation it was started under and is refused when it is stale, so a
  reply that lands between settle and registration still wins; a manual run
  re-validates the task after registering.
- **Execution.** Each batch is one goroutine; checks of a task run in order,
  and a two-slot semaphore per machine bounds how many tasks run checks at
  once (`checkRunner.slotsFor`: this machine's, and one per remote runner).
  A runner task's check runs there (`runner_checks.go`): one
  `/v1/checks/run` call that lasts as long as the check, which the runner
  runs with `internal/checkrun` (`RunProcess`: the same tail, process group
  or session, scope `cgroup.kill` and kill steps as here); cancelling the
  call, or losing the tunnel, stops it there as a timeout does. It is
  isolated as a check here is: the server prepares it with the
  same code through the runner's machine and container operations, and the
  runner runs and stops it. With `[container]` on the runner runs it in a
  one-shot container like the task's (`runnerContainerCheck`, the image of
  the task's project made available first, then `CheckRunRequest.Container`:
  the runner's `checkContainer` builds the options, runs the engine's
  client and removes the container once it ends); with `[agent_user]` set
  as the runner's agent account (`runnerAgentCheck`: `prepareAgentCheck`
  grants the checkout there, a probe call proves sudo starts the account's
  shell, then the sudo line runs as `CheckRunRequest.Argv` in a session
  with only the runner's terminal and locale variables and PATH, stopped by
  `checkrun.AgentStop`); a plain or agent-user check in a
  `delta-agent-check-<task>-<check run>.scope` of the runner's own user
  manager whenever a run there would get one (`runnerScopeCheck`,
  `checkScopeOn` with the runner as the machine). A runner without the
  hello feature `checks-isolated-1` still runs a plain check with `sh -c`
  and fails an isolated one with the reason, as does one that cannot
  start it isolated (`409 check_start` from the runner). The container
  sweep removes a check container on a runner that no call of this server
  runs. Otherwise a check
  runs `sh -c <command>` in the latest run's worktree (else `repo_path`), in
  its own process group (`Setpgid`), with the server's environment minus
  `DELTA_AGENT_TOKEN`. With `[container]` on, `runCheck` runs it in a one-shot
  container like the task's instead (`checkcontainer.go`, see Container
  isolation): the process is then the engine's client, and a check whose
  container cannot be prepared is `error`, never run on the host. With
  `[agent_user]` set it runs as the agent account (`checkagent.go`, see
  Agent user under Security model): the process is sudo, and a check that
  cannot start as the account is `error`, never run as the server's user.
  A host or agent-user check runs in a transient systemd scope of its own
  whenever a run of the task would get one (`checkscope.go`:
  `[task_scope]` on, a user manager, systemd-run): `scopeCheck` prefixes
  the argv with `systemd-run --user --scope --quiet --collect --slice
  <slice> --unit delta-agent-check-<task>-<check run>.scope -p
  MemoryHigh/MemoryMax/MemorySwapMax/OOMPolicy=continue`
  (`taskScopeProperties`, shared with the run wrapper; `OOMPolicy` only where
  a probe scope, `systemdRunOOMPolicy`, shows systemd-run accepts it) and
  `--expand-environment=no` when a probe (`systemdRunNoExpand`:
  `--expand-environment=no --version`) shows systemd-run knows it: from
  systemd 254 a scope's command line has `${VAR}`, `$$` and a lone `$VAR`
  expanded, which would rewrite a check's command, while older versions
  neither expand nor know the switch. The run wrapper (`taskWrapperScript`)
  takes the same probes (`systemdRunSupportOn`) and switch when
  `prepareTaskScope` writes it, so an
  agent argument such as a custom agent's `args` or a path under a data dir
  whose name holds a `$` reaches the agent as written.
  systemd-run execs a `/bin/sh` prelude in place (same pid, group and
  session), which writes `oom_score_adjust` to its own `oom_score_adj` (the
  whole check inherits it; there is no agent to rank below its children),
  reports `/proc/self/cgroup` on fd 3 (`cmd.ExtraFiles`), closes it, unsets
  `XDG_RUNTIME_DIR` when it was added for systemd-run only (an agent-user
  check's sudo environment stays `agentCheckEnv`) and execs the check's
  argv. `scopeWatch` keeps the reported cgroup's `cgroup.kill` only when the
  path ends in the check's unit, so no stop can reach the server's own
  cgroup. The prelude holds no form systemd-run would expand. Without a
  systemd user manager the check is bounded as a run there is
  (`taskBoundOn`): with a delegated tasks folder, `/bin/sh -c
  checkCgroupPrelude` makes `delta-agent-check-<task>-<check run>.scope` there
  with the `[task_scope]` limits in bytes, joins it, ranks itself and reports
  its cgroup on fd 3 like the systemd prelude, and `checkrun` removes the
  cgroup once the kill has emptied it (`Process.ScopeRemove`, sent to a
  runner as `scope_remove`); a cgroup it cannot make or join is removed and
  the check runs ranked, its report then naming the server's cgroup, so the
  stop falls back to the group kill. Where runs are only ranked the prelude
  just writes `oom_score_adjust`. With task scopes off the check runs as
  before; a systemd-run that fails fails the check with its output, and it
  is never rerun unscoped.
  Combined stdout/stderr goes to a 64 KiB tail buffer (ANSI stripped, valid
  UTF-8). Timeout, cancel and shutdown send SIGTERM to the group, then
  SIGKILL after 3 s (for an agent-user check `checkProcess.signal` does the
  signalling, as the agent); after a normal exit the group is killed too, so
  a stray background child cannot outlive its check, and a check container
  is then removed by name. In a scope the SIGKILL and the kill after an exit
  write `1` to the scope's `cgroup.kill` first (cgroup v2, Linux 5.14+): it
  reaches every process in the cgroup whatever its uid, group or session,
  so a `setsid` child that left the tree and the group before the stop dies
  too. A cgroup that is gone was empty. The old SIGKILL is the fallback when
  the cgroup is not known yet, has no `cgroup.kill` or refuses the write;
  a host check's group is killed as well, because the server's own
  processes can move themselves to another cgroup of the user manager (a
  check that runs systemd-run), while an agent-user check skips its sudo
  KILL pass once the cgroup kill is taken. A check still running 10 s after its SIGKILL is
  given up on, with a reason that says it may still run, so a stop that
  fails cannot hold the batch. No lock or database connection is held while
  the command runs; store calls use short timeouts.
- **Results.** `check_run` snapshots name, command and directory and moves
  `queued → running → passed|failed|timeout|error|cancelled`; the store only
  finishes rows that are still queued or running. Each change publishes
  `check.updated`; finishing writes `check.passed`, `check.failed` or (for a
  started execution) `check.cancelled` on the timeline. The five executions
  per task and check queued last are kept. "Last" is insertion order
  (`rowid`), not `created_at`: the wall clock can step backwards between two
  queues. `GetTask` returns the latest result
  per check (`checks`) and the number of enabled checks (`checks_defined`).
- **Invariants.** A check never changes the task's status, never writes
  `rubric_check` and never marks done. `MarkDone` copies each check's latest
  `{name, status}` into the `task.done` payload; there is no server-side
  gate for a person. An agent that finishes a task needs a pass of every check
  on the commit it merges, which `check_run.commit_id` and `tree` (migration
  0120) record: `tree` is `clean` only with nothing uncommitted and one head
  before and after. The UI asks before done (or a rubric tick on a bound criterion) while a
  check fails or runs.
- **Restart.** `New` marks rows left `queued`/`running` as `error` with
  `reason: "interrupted"`; `Close` cancels batches with the same reason and
  waits up to 10 s for them.
- **Rubric binding.** `rubric.check_ids` is a JSON array aligned with
  `criteria`; task creation snapshots it into `task.rubric_check_ids` through a
  narrow setter. Deleting a check unbinds it from library rubrics; task
  snapshots keep the id.

## Connections and secrets

Connections (`orchestrator/connections.go`) are instance-wide links to
third-party services; secrets (`orchestrator/secrets.go`) are credentials an
agent reads on demand, either of one project or shared from the global
settings. A connection or shared secret is shared with every project
(`scope` `all`, the default) or only the projects on its allow-list
(`projects`, in `connection_project` / `secret_project`); `share.go` validates
the pair and `model.ShareScope.Reaches` decides, and an unfiled task is
reached only by `all`. Both store their values sealed with
`internal/secretbox` (AES-256-GCM) under the instance key
`<state dir>/secrets.key`, created owner-only on first use; the state
directory is `[storage] data_dir`, or the database's folder. No endpoint ever
returns a value, the export skips both tables, and timeline payloads name keys
only.

Registry logins (`orchestrator/registry_logins.go`, table `registry_login`,
allow-list `registry_login_project`) are the same kind of instance-wide,
shared credential, but for the server itself: a username and a sealed
password per registry host, which a project's image build uses
(`registryLoginsFor`, passed as `container.BuildOptions.Logins`;
`RegistryLoginsOffline` for `delta-agent container build`): the server's own
features download answers a registry's challenge with it, and a base image
pull hands it to the engine for that pull only
(`container/image_pull.go`): Docker through its API on the daemon's unix
socket, in one request's `X-Registry-Auth` header, Podman in a one-pull,
owner-only `--authfile` removed afterwards; never in the engine's argv, the
build context, the image or a log. They are not in any task context, never
reach an agent, are not masked in agent text (no agent sees them) and do not
hold queued tasks while the key is locked: a features download looks one up
only when a registry challenges it, a pull only for the registry of the
image it pulls, and a failed lookup leaves the registry asked anonymously or
the pull to the engine's own login, its reason given if the registry
refuses. `registry_login.changed` names the registry and the share, never
the username or password.

- **The key file** (`secretbox/keyfile.go`) is 32 raw bytes (plain) or a
  JSON document (`platform-secrets-key/v2`) holding the key sealed under a
  key derived from the operator token: PBKDF2-HMAC-SHA512, 210,000
  iterations, random salt, AES-256-GCM with the format string as AAD.
  SHA-512 rather than SHA-256 because HMAC-SHA256 replaces a password longer
  than its block by its SHA-256, so `token_sha256` would open a long token's
  key. Writes go through a temp file, fsync and rename; creation is
  `O_EXCL`. A rewrite first checks the file still holds what it read
  (`replaceKeyFileIf`) and starts again otherwise, because the server adds
  and drops slots while `delta-agent secrets relock` or `delta-agent token new`
  may rewrap the key from another process. A locked file also records
  `key_id` (an HMAC of the key) and its **key slots** (`secretbox/slots.go`):
  the same key wrapped again under one admin's password, with a
  fixed label before the salt so a slot's key never equals a password hash
  made with the same KDF, and the slot's account id in the AAD. A slot is
  only added for the key the file holds and opened into it (`key_id`); a
  file from before slots gets its `key_id` when the token opens it. The
  slots stay in the key file, never the database, so a database backup
  opens nothing on its own. A file may also be locked with slots alone
  (`LockWithSlot`): no token fields, so `Load` with a token is
  `ErrPasswordsOnly` and a build from before refuses it as locked without
  rewriting it. `DropToken` removes the token's wrapping only when the token
  opens it and a slot remains, `WrapToken` adds one back for the key the
  file holds, and `DropSlots` never removes the last slot of such a file
  (`ErrLastSlot`): something always opens the key. `Describe` reads state,
  token wrapping and slots without opening anything. A slot is told apart by
  account and kind, and a passkey's by the passkey id too
  (`Slot.Tag`, in its AAD), since one account holds several.
- **The vault** (`orchestrator/secrets_key.go`) holds the opened sealer. With
  `token_sha256` (`authHash`) nothing on disk opens the key:
  `UnlockSecrets(token)` opens it with the token the API guard just matched
  against the hash (any operator request, and the login exchange), never a
  run token, and locks a plain key in place on that first open. Until then
  `sealer()` returns `ErrSecretsLocked` (`503 secrets_locked`). A refused
  token is remembered by hash and file stamp so a wrong token costs one
  derivation, not one per request. With a plaintext `token` the sealer opens
  or creates the key locked with it (no boundary: config.toml holds it); with
  no auth the key stays plain. With user accounts and no `token_sha256`
  (`authPasswords`; `authMode` asks the store whether accounts
  exist, so it is never called under the vault's lock) the sealer opens a
  plain key as it is until an admin's password locks it, opens a file still
  under the plaintext token with that token, and otherwise waits for an
  admin's slot (password or passkey); `UnlockSecrets` does nothing then, since config.toml holds
  any token it would get. `SecretsKey()` (`GET /api/secrets-key`)
  reports `none`/`plain`/`locked`/`open`, whether it is protected, how
  many slots it holds (`slots`, `passkey_slots`) and whether only slots open
  it (`passwords_only`); `SecretsKeyFor` adds whether the caller's own
  password opens it, at which hosts a passkey of theirs does
  (`own_passkey_hosts`) and whether their password would lock it
  (`lockable`).
- **Key slots** (`orchestrator/key_slots.go`): every enabled admin with a
  password holds one while the file is locked. `SignIn` calls
  `keySlotSignIn`: with the key locked it opens it with the admin's slot
  (`secrets.unlocked` on the timeline, then the queue is kicked); with it
  open it adds the slot when it is missing or stale. A slot records
  `slotTag`, a hash of the password hash it was made with, so a stale one is
  known without a derivation. `UpdateUser` and `CreateUser` call
  `syncKeySlot` (rewrap under a new password while open, drop otherwise, and
  drop for a non-admin or disabled account); `ChangeOwnPassword` opens a
  locked key with the current password first; `DeleteUser` drops it.
  `PruneKeySlots` (serve start, and every time the key opens) drops slots of
  accounts that may no longer hold one; `delta-agent user` drops the slot
  itself. `UnlockSecretsAs` (`POST /api/me/secrets-key/unlock`) serves a
  browser whose session outlived a restart. A slot whose tag is stale still
  opens with its own password (an account set back to it after a restore)
  and is rewrapped under the current tag before the prune runs.
- **Passkey slots** (`orchestrator/key_passkeys.go`): a signature
  is no secret to wrap a key under, so `internal/webauthn` asks for the PRF
  extension (`AskPRF`, `AskPRFOf`) with one fixed input and the 32-byte
  output is the slot's secret. `FinishPasskeySignIn` hands it to
  `keySlotPasskey` once every check passed: it opens a locked key, or, with
  the key open, makes the slot when none opens with this output (no tag can
  tell that one is stale). The output counts only with the UV flag, because
  `hmac-secret` answers with another secret without user verification. PRF
  makes the authenticator verify its user, so a second factor asks only the
  passkeys that hold a slot: a security key without a PIN keeps working as
  one. Most authenticators give no output at creation, so
  `FinishPasskeyRegistration` answers `confirm_key` and the panel runs
  `BeginKeyPasskey`/`FinishKeyPasskey` (a flow kind of its own,
  `flowSecretsKey`, which signs nobody in); the same two open the key for a
  browser whose session outlived a restart. The output is not signed: a
  browser that lies about it only fails to open the key, or, with the key
  open, makes a slot only its own account can use. A passkey neither locks a
  plain key nor retires the config token's wrapping: it is lost with its
  device, so it never becomes the only way in silently. `currentSlots`
  decides for the prune and for `LastKeySlot` which slots still belong, and
  `DeleteOwnPasskey` drops the passkey's slot and refuses the last way in.
- **Passwords only** (`authPasswords`): `lockWithPassword` runs first in
  `keySlotSignIn`, `syncKeySlot` and `UnlockSecretsAs`, and locks a plain or
  missing key file with the admin's slot alone under the vault's lock
  (`secrets.locked`). `retireConfigToken` drops the wrapping under a
  plaintext `[server] token` once a password slot exists, after opening the key with
  that token so this run keeps it open (after a slot is added, and from
  `PruneKeySlots` at start). `keepWayIn` (from `UpdateUser`, `DeleteUser`)
  refuses a change that takes away the last current slot of a tokenless
  file, which `LastKeySlot` decides from the file, the accounts and their
  passkeys;
  `delta-agent user` asks the same unless `--force`. A key opened by a slot
  under `token_sha256` from a tokenless file sets `vault.tokenless`, and the
  next `UnlockSecrets` with the token whose hash is configured wraps the key
  under it (`wrapOperatorToken`): `token_sha256` is the way back in.
- **Without the server** (`orchestrator/key_offline.go`):
  `delta-agent secrets scrub|relock` and `delta-agent restore` take `--user NAME`
  with the password on stdin. `OpenKeyAsAdmin` and `RelockKeyAsAdmin`
  (`secretbox.RelockWithSlot`) require the account to be a slot holder and
  the password to open its slot: the slot decides, not the password hash,
  since the commands act on the key file, not the account, so a slot made
  with an earlier password still opens with it. A key that is not locked is
  refused rather than the password left unchecked. The offline scrub puts
  the opened box straight into its vault; none of them writes the timeline,
  prunes slots or rewraps one.
- **While locked**: `applySecretsHolds` holds queued tasks whose project
  holds sealed values (its own or shared secrets that reach it, or enabled
  connections shared with it that it did not opt out of) and `UnlockSecrets` kicks the queue; connections show `locked` and are
  skipped; `UpdateConnection` refuses rather than dropping values it cannot
  re-seal. Masking needs the opened values, so the tailer leaves its offset
  where it is, transcript recovery fails, the terminal read refuses, and the
  task view and dashboard omit the pending dialog and its text for such a
  project (`maskBlocked`, `shownPending`): nothing is stored or shown
  unmasked, and the tailer catches up once the key opens.
- **Process memory**: `delta-agent serve` sets `PR_SET_DUMPABLE` to 0, so a
  same-user agent cannot ptrace the server or read `/proc/<pid>/mem` for the
  open key. Root can. It also closes `/proc/<pid>/fd`, so `ss -p` and `lsof`
  cannot name the server's port owner; `/api/health` reports `pid` to
  same-host callers instead, which is how `scripts/server.sh` finds a server
  without a pidfile.

- **Catalogue.** `internal/connectors` lists broadly useful standard
  services (GitHub, GitLab, Cloudflare, Postgres, …), each with one or more
  setup methods: a connection template plus the fields the human fills in.
  A JSON file named by `[connections] catalog_file` adds a user's own
  templates and categories through `connectors.ParseCustomCatalog`; a
  missing or invalid file fails `serve` at start. The UI's wizard sends the
  chosen method and values to `POST /api/connections/catalog/{template}`;
  `CreateConnectionFromTemplate` renders them (secret fields only ever into
  env or header values) and creates the connection through the same
  validation as a hand-written one, recording `template` as provenance.
  Nothing at launch reads it.
- **Connections.** A connection is an MCP server (`stdio` command, or `http` /
  `sse` URL) or an HTTP API (base URL plus env credentials). It is enabled
  instance-wide and applies to every project it is shared with
  (`connectionReaches`) except those in `connection_opt_out`; a project it is
  not shared with cannot opt in (`409 conflict`), only the scope widens it. `prepareConnections` runs inside the start loop, so a
  resume fallback re-runs it, and never fails a start: it writes
  `<state dir>/connections/<project>/claude-mcp.json` (passed as
  `--mcp-config=`) or `opencode.json` (named by `OPENCODE_CONFIG`) owner-only
  and atomically, or turns each Codex server into `-c mcp_servers.<name>.…`
  overrides whose values travel in the workspace environment. API
  credentials join the workspace environment without overriding Delta Agent's
  own variables. A connection with `auto_approve_tools` also pre-approves its
  tools (Claude `--allowedTools=mcp__<name>`, Codex
  `default_tools_approval_mode="approve"`, OpenCode a `"<name>_*": "allow"`
  permission). Every run records `connections.loaded` with what it loaded,
  what it skipped (and why) and which connections were `auto_approved`. A custom agent
  over ACP gets its MCP servers, and records them, when its session opens
  (`acpBridged.connect`); any other custom kind loads API connections only.
  A sandboxed run gets none of these values: its CLI talks MCP to its own
  gateway and the server makes the call, held to the project's setting per tool
  (`connection_tool`; `docs/runtime-model.md`, Connections through the gateway).
- **Secrets.** A shared secret is a `secret` row with an empty `project_id`.
  A personal secret (migration 0067) is one with an
  `owner_user_id`; names are unique per (owner, project). The store's
  project and shared lookups never return a personal one. `taskOwner` is
  the account a task acts for: `created_by_user_id`, else the owner of the
  task whose agent created it, up the chain. `effectiveSecrets` gives a
  task its owner's personal secrets that reach the project, then its
  project's secrets, then the shared ones that reach the project, each only
  where an earlier one does not use the name (ignoring case). Masking and
  the key-lock hold use `reachingSecrets`, overridden ones and every
  account's personal secrets that reach the project included. Only the
  owner manages a personal secret (`/api/me/secrets`;
  `getSecretRecord(id, owner)` answers not found otherwise), and
  `ReadTaskSecret` refuses its value to any person but the owner
  (`403 personal_secret`). This is enforced by the server, which holds the
  key, not by a key the owner alone holds. Narrowing a
  shared secret revokes the pending and approved requests of tasks in the
  projects it left (`closeUnsharedRequests`). Each task's context lists
  secret names, descriptions and "ask first" flags plus the curl commands to
  read or request one. It says that the others are read without asking and
  where a new credential belongs, also when the project has no secret yet. The
  value comes from `GET /api/tasks/{id}/secrets/{name}` as `text/plain`, for a
  task whose agent is at work. An `always_ask` secret needs this task's latest
  `secret_request` to be `approved`; the agent files a request with a reason,
  the human approves, denies or later revokes it in the task view, and
  `DecideSecretRequest` tells an idle live agent in its conversation.
  `secretMu` serialises request and decision writes; the store's conditional
  update makes two decisions race safely. The first read per run and secret
  writes `secret.used`.
- **Audit.** Connection and secret edits write task-less `connection.changed`
  and `secret.changed` rows; consent writes `secret.requested`,
  `secret.approved`, `secret.denied` and `secret.revoked` on the task.
- **Sign-ins Delta Agent holds** (`agent_logins.go`, table `agent_login`,
  migration 0062). An Anthropic API key for a Claude account, or a provider's
  key for OpenCode, sealed with the same key and write-only
  (`agent_login.changed` carries the method, never the value; `heldLoginValues`
  adds every one to the masker). `runAgentLogin` opens the run's account's
  sign-in after the run scope is prepared: a key becomes
  `DELTA_AGENT_CLAUDE_API_KEY` plus an `apiKeyHelper` merged into the run's last
  `--settings` object (`withClaudeSettings`), or `ANTHROPIC_API_KEY` for
  OpenCode's Claude Agent (`runClaudeAgentLogin`). The values join the run
  environment before `DELTA_AGENT_AGENT_ENV` and the agent user's keep list are
  built, so the three runtimes get them the same way connection values do: by
  value in `workspace.create`, by name through `--env` and sudo. The run's
  `.claude.json` (account config dir, container home or `~`) is marked
  onboarded first (`seedClaudeOnboarding`). A locked key or an unopenable
  value fails the start; there is no fallback to the runtime's own files.
  The built-in host drops an inherited `CLAUDE_CODE_OAUTH_TOKEN` from panes,
  like `CLAUDE_CONFIG_DIR`. An account with a held API key has no plan usage.
  Multiple
  `claude_account` rows may share a `config_dir` (migration 0090 drops the
  unique constraint); an added account may have an empty `config_dir` and
  run only through a held key, without `CLAUDE_CONFIG_DIR`, until
  `SetClaudeAccountFolder` gives it one. Wrong-account log/owner warnings
  are skipped for a task with a held sign-in, since that decides who pays.
- **Claude Code's own sign-in in a container or as the agent user**
  (`claude_home_accounts.go`). Those have one home. `ClaudeHomeLoginScript`,
  run by `delta-agent container login claude --account` and `delta-agent
  agent-user login --account`, makes `<home>/.claude-accounts/<id>`, whose
  `projects` links to `~/.claude/projects`, and a run of the account gets it as
  `CLAUDE_CONFIG_DIR`. Without that folder the account uses the home's sign-in.
- **The end of stored setup tokens** (`claude_token_retirement.go`, table
  `claude_token_retirement`, migration 0141). No new one is stored. At boot and
  daily `claudeTokenPass` gives each token an older version stored an end 30
  days on and deletes those that reached it, with an `agent_login.changed`
  (`expired`). Until then it goes to the run as `CLAUDE_CODE_OAUTH_TOKEN`, and
  to a runner only with `runner.own_machine`. Once a token was
  removed, an added account does not use the shared home's sign-in, which may be
  another account's: its run fails and names the sign-in command.
- **Claude plan usage** (`claude_run_usage.go`, `claude_usage_ask.go`). Delta
  Agent sends Anthropic no usage, profile or reset request
  ([why](notes/claude-sign-in-policy.md)); Claude Code reports instead:

  ```mermaid
  flowchart LR
    T[Run in a terminal] -- status line input --> F[run folder]
    F -- 20 s sweep --> S[(claude_run_usage)]
    C[Agent chat, run over structured messages] -- rate_limit_event --> S
    N[Run that reported nothing] -- "claude -p /usage, at rest" --> S
    S --> L[ClaudeUsageRows] --> Q[usage bar, queue, choice]
  ```

  A Claude run's `--settings` name a status line command that saves Claude
  Code's input, whose `rate_limits` hold the 5-hour and weekly percentages
  Anthropic sent with the last answer, in the run folder, then runs the status
  line the user or project configured. The store keeps the newest reading per
  machine, account and sign-in, dated by the answer it came with. The sign-in
  is `token` for a held one (the same account on every machine, so its reading
  has no machine) or a hash of the account that the config directory's
  `.claude.json` names, so a reading never shows for another account. A reading
  from a run that started before the held token was stored is not used either.
  `/usage` runs where the account's runs do (machine, container or agent user),
  in the account's own folder there if it has one,
  with `--safe-mode`; a held setup token has no right to it.

## Lifecycle

```
                 ┌── stop ──────────────► stopped
                 │
queued ──► starting ──► running ⇄ needs_input
                            │
                            ├── turn settles ──► review ──reply──► running
                            │                       └── mark done ──► done
                            ├── turn settles ──► waiting ──work ends──► review
                            │   with background     └── mark done ──► done
                            │   work or open
                            │   subtasks
                            └── exit/crash ─────► failed
```

- A settled turn is `review`. Completion is a human decision, except for an
  unattended automation task (below), a question about the code that an agent
  asked (`orchestrator/question_done.go`: answered in `read_only`, with what it
  read unchanged, [runtime-model.md](runtime-model.md#questions-about-the-code))
  and a task that an agent on Autopilot
  started and finishes itself (`orchestrator/thread_finish_action.go`): it
  merges exactly the commit on which every check passed, into a base that commit
  contains, and marks the task done bound to the turn it judged. Its issue is
  closed too when that is a step of a plan the person approved
  (`orchestrator/thread_plan_close.go`), and no other. Every condition
  fails closed ([runtime-model.md](runtime-model.md#finishing-a-task)). An agent
  whose owner allows it also marks a task it started done on its own judgement,
  without merging, once the server found the work merged, or none, and nothing
  open (`orchestrator/thread_close_action.go`,
  [runtime-model.md](runtime-model.md#closing-a-task-on-judgement)). The issue
  stays open; with another permission the agent can close that too
  (`orchestrator/thread_close_issue.go`,
  [runtime-model.md](runtime-model.md#closing-an-issue-on-judgement)).
- An agent has the server push the branch of a task and open its request with
  `push_task` (`orchestrator/thread_push_action.go`), on a card or where its owner
  allows it by itself. `orchestrator/publish.go` holds what every push by the server
  keeps to: one commit, never forced, never a protected or target branch, one request
  per branch, no merge ([runtime-model.md](runtime-model.md#pushing-a-branch)).
- An agent pulls the main checkout of a project, switches its branch and cleans up merged
  branches without a task (`orchestrator/thread_checkout_actions.go`), on a card; its
  owner can allow the pull without one. `orchestrator/checkout_update.go` holds what every
  move of a checkout by the server keeps to: fast-forward only, nothing uncommitted, no
  task at work there ([runtime-model.md](runtime-model.md#moving-the-main-checkout)).
- An agent creates, edits, runs, pauses and resumes schedules and triggers
  (`orchestrator/thread_automation_actions.go`). All but running and pausing is a card on
  every level, and the secret of a trigger never reaches the thread
  ([runtime-model.md](runtime-model.md#actions-in-work)).
- An agent runs the defined checks of a settled task, proposes checks and saves rubrics
  (`orchestrator/thread_check_actions.go`). A check is a command, so a new or changed one
  is a card that an admin accepts, on every level
  ([runtime-model.md](runtime-model.md#checks-and-rubrics)).
- A task a schedule or trigger started, or that an agent of such a task
  created, is closed by `orchestrator/automation_done.go`. Every 15 s it looks
  at live runs in `review`; one closes when it has been settled 30 s with no
  transcript activity, no brief pending, no dialog being answered, no review
  check batch running and the secrets key open, and its latest run is a fresh
  attempt holding only the brief (a reply, a sent outcome or a resume hands it
  back to the human). A rubric holds it in review. Before `MarkDone` (guarded
  on `review` under `o.mu`, so a racing reply wins) it files one triage issue
  for failing review checks of that run and for unmerged commits or
  uncommitted changes in the task's own worktree (not for commits the host has
  on the base or in another branch's open request: `worktree.FindHandover`), keyed on the run so a retry
  never files twice; if filing fails the task is held. With the Issues
  module off it files nothing: a task that left something (failed checks,
  unmerged or uncommitted worktree work, or an issue block of the run the
  tailer kept in the reply as `issue.refused`) is held with reason
  `issues_off`, a status line naming what it left and the review alert its
  settle skipped; that hold is final for the run. A parent closes only
  once every subtask it delegated has ended (`done`, `failed` or `stopped`),
  without a hold note, since its subtasks close themselves the same way.
  Holds write one
  `task.auto_done_held` row and a status line per run. The task's context
  carries `## Unattended run` (rendered at creation and on edit; with Issues
  off it says issue blocks keep the task in review instead of being filed),
  and its settle into review raises no desktop notification until a hold
  other than a rubric's raises it.
- A settled turn whose run still has background work (a background shell, a
  `Monitor`, an async subagent) is `waiting` instead (see Background jobs).
  `waiting` is not `Active()` and holds no queue slot, but schedules, triggers
  and project/profile stats count it as active. `MarkDone` from `waiting`
  closes the workspace, which ends the work, and records it on `task.done` as
  `background_stopped`.
- A settled turn whose task delegated a subtask that is still open
  (`queued`, `starting`, `running`, `needs_input` or `waiting`:
  `model.OpenSubtaskStatuses`) is `waiting` too. `transitionIf` counts the
  open subtasks (`store.CountOpenSubtasks`) before it takes `o.mu`, and
  `settledStatusLocked` rewrites the settle; reconcile applies the same rule
  on boot. `orchestrator/subtask_wait.go` follows the parents afterwards:
  `publish` marks the parent of every created or updated subtask dirty (a
  deleted one marks it directly), and one loop moves a settled live parent
  `review → waiting` when a subtask opens again (a retry) and
  `waiting → review` once the last one settles and no background work runs
  (jobs, or the 5 s background grace). Each move is guarded on the run and
  status it read and writes an `agent.status` row with
  `reason: "subtasks"` and `open_subtasks`. A follow-up (a child without
  `subtask_key`) never holds its parent, and a parent whose agent has ended
  is left alone.
- `blocked` from herdr always lands in **Needs you** (`needs_input`).
- A rubric snapshots criteria at creation; `Mark done` returns
  `409 rubric_incomplete` until every criterion is confirmed. The explicit
  force path is recorded on the timeline. A new attempt clears the sign-offs.
- Project checks run on every move into `review` (including `waiting →
  review` when background work ends) and are cancelled by any move out of it;
  they never change the status (see Project checks).
- After `done` commits, `orchestrator/scratchpad_cleanup.go` removes each distinct
  Claude run's session scratchpad when the project has not opted out and the task
  is still `done` with no starting/active run. The `internal/scratchpad` cleaner
  checks visible argv for every user and the deeper same-user `/proc` surfaces
  twice, refuses links in the generated path, and fails closed on unreadable
  processes or an incomplete scan. The cleaner skips its own process, and a
  permission-refused same-user process is ignored only when its readable argv
  has no match and its `/proc` start—or an unbroken non-reaper ancestor
  chain—predates that session's first run. The project scan streams literal references with
  an 8 KiB binary sniff, at most 20,000 text files and 64 MiB of text;
  files detected as binary do not consume those budgets. Removal is synchronous
  under a 30 s task budget; a concurrent Start/Delete is refused while
  finalization runs. With `[agent_user]` set, a session the server's own tree
  does not hold is cleaned in `/tmp/claude-<agent uid>`
  (`orchestrator/scratchpad_agent.go`): the server runs the reference scan,
  then `sudo -n -u <agent> delta-agent scratchpad-clean` gets the request and the
  verdict as JSON on stdin and does the path, process and removal steps as the
  agent, the only user that can see its tree and its processes' `/proc`
  surfaces. Success and refusal both write `scratchpad.cleanup` timeline
  rows (`bytes_freed` on success). Retention captures run snapshots before
  deletion, records `task.deleted` first, then takes the same cleanup path with a
  cancellation-aware 30 s budget and task-independent audit rows; cleanup is
  skipped once cancellation is observed. Codex/OpenCode directories and unfiled
  tasks are not touched. A run on a remote runner is cleaned on the runner
  (`orchestrator/scratchpad_runner.go`, `scratchpad/clean`): the
  runner's own tree with the same checks, the reference scan reading the
  checkout there, then with `[agent_user]` the account's tree through the
  runner's sudo rule, running the runner's own binary
  (`Facts.Executable`) after the server grants the account traverse on its
  folder. A runner that is away keeps the scratchpad (an `error` row with
  `runner`); one of an older build is a silent no-op.
- Task transitions are checked by `model.CanTransition` and friends; the store
  and API rely on those predicates rather than ad-hoc status comparisons.

## Conversation pipeline

`RunRef{kind, transcript path, pane, session, config dir}` selects the agent's
own log: Claude (`<config dir>/projects/**/<session>.jsonl`), Codex
(`~/.codex/sessions/**/rollout-*.jsonl`), OpenCode
(`~/.local/share/opencode/opencode.db`, opened read-only; OpenCode 2.3's
`session_v2`/`session_message` tables, whose assistant items OpenCode 2.4
moved to `session_part`, or the legacy `session`/`message`/`part` tables for
older sessions), or Antigravity CLI
(`~/.gemini/antigravity-cli/brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl`,
falling back to `transcript.jsonl`; the full transcript keeps long content
and structured tool arguments). Antigravity CLI's `USER_INPUT` records unwrap
the `<USER_REQUEST>` envelope and drop trailing
`<ADDITIONAL_METADATA>`/`<USER_SETTINGS_CHANGE>` blocks; `PLANNER_RESPONSE`
records emit thinking, content and tool calls, and `GENERIC` records pair as
their tool results. Its usage comes from each `PLANNER_RESPONSE` call's
`input_tokens` (excluding cache) plus `cache_read` and output tokens, with no
cost pricing, and its context use comes from the same calls. Image blocks in any adapter's content (Claude
`image`/`source`, Codex `input_image`, OpenCode `file`/uploads, MCP image
blocks) are replaced at ingest with a short text placeholder naming the media
type and decoded size (`[image: PNG, 345 KB]`): base64 pixels were unreadable
in the conversation, bloated `message_fts` and every backup. Rows stored
before that are rewritten once, in batches, by the boot-time
`message_images.go` pass, with the matching `message_fts` rows and the old
bytes removed; a backup taken before the pass still holds them. Delta Agent
chooses a fresh Claude run's session id
itself (`--session-id`), so the log is found under any `CLAUDE_CONFIG_DIR`, and
creates a fresh OpenCode run's session with `opencode api session.create`
before launching `--session <id>`. Antigravity CLI conversations are stored
under a conversation id that the built-in terminal host never sees through a
hook, so a fresh run's id is matched by the typed brief, its time window and
checkout folder (`FindAgySessionByPrompt`, reading the conversation's first
user message and workspace metadata).

**Wrong Claude account.** An added account is chosen with `CLAUDE_CONFIG_DIR` in
the workspace env (the default account leaves it unset, because Claude Code
reads `$CLAUDE_CONFIG_DIR/.claude.json` instead of `~/.claude.json` when it is
set; a server whose own `CLAUDE_CONFIG_DIR` names `~/.claude` passes that through), but herdr types `claude …` into an interactive shell, where a
`claude` function or alias can drop or replace it. `agent.start` has no field
for the typed command, so before a Claude start Delta Agent reads the pane's shell
with `pane.process_info` (waiting up to 5 s for the shell to own the terminal)
and types one line with `pane.send_input`: `unalias claude; unset -f claude`
for bash, zsh and other POSIX shells, and for fish an erased abbreviation plus
a `function claude; command claude $argv; end` pass-through (an erased fish
function would be autoloaded again). The line only affects that pane's shell.
An unknown shell or a failed call skips it and never fails the start; the
account check below stays the fallback. When a Claude log is still
missing from the selected directory after the transcript grace period, the
tailer probes every other known account's directory for `<session>.jsonl`; a
hit posts a `claude.account_mismatch` event and a warning in the conversation
(and on the timeline rail), then tails that log. A log found in the selected
directory has its `session-owner` record compared with that directory's
`.claude.json` `oauthAccount.accountUuid` for up to two minutes, with the same
warning on a mismatch. With a held sign-in for the task's Claude account the
mismatch warnings are skipped (the log is still tailed from where it is): the
stored token decides the spending account, not the config directory. `delta-agent doctor` reports a `claude` shell function or
alias. Codex ids come from herdr's SessionStart
hook, which reports only when the session runs in the pane: codex 0.170+ hands
sessions to a shared app-server daemon whose hooks never see `HERDR_*`, so
Delta Agent launches codex with `--no-daemon` when `codex --help` lists it (probe
cached per binary path, size and mtime). The built-in terminal host has no
SessionStart hook, so a codex run that reports no id is matched to its rollout
by the brief Delta Agent typed, within the run's time window
(`FindCodexSessionByPrompt`). An OpenCode
assistant row is read only once it has completed, so a streaming turn is never
imported half-written.

**Recovery.** A run whose id is unknown (older runs, a fresh Antigravity CLI
run, or an OpenCode session that could not be created) is matched to its log
by the brief it starts with, within the run's time window
(`FindClaudeSessionByPrompt`, `FindCodexSessionByPrompt`,
`FindOpenCodeSessionByPrompt`, `FindAgySessionByPrompt`). At boot,
`recoverEndedTranscripts` does the same for ended Claude, Codex, OpenCode and
Antigravity CLI runs that hold terminal capture or have no agent reply: it
imports the log up
to the run's own `ended_at`, replacing any terminal capture
(`store.ReplaceTerminalCapture`), and records the session id and path on the
run. A Codex rollout's gathered AGENTS.md instructions are not imported: the
live tailer drops every user echo, and the typed brief is dropped as well. A
resumed attempt appends to the same log, so the
cutoff keeps its messages out of the earlier run; a message without a time is
kept. Artifact and learning blocks are stripped but not acted on again. A
recovered Claude run's usage is recounted up to the same `ended_at`, as
`doctor --fix-usage` counts it; a recount below what is stored is not
written. Before that cutoff, recovery stored the whole log's usage, so an
earlier attempt could hold a later one's; only `doctor --fix-usage` lowers
such a row, and only when its tokens and cost equal the shared log as of a
later attempt's start, or the whole log, and that count holds a later
attempt's usage.

The same tallies record a run's context use (`transcript/context_usage.go`,
the `context_*` run columns): each main-conversation call's prompt, the
log's compactions (Claude's `compact_boundary` records, Codex's `compacted`
records and OpenCode's completed compaction summaries) and cache rewrites.
A resumed run counts only its own calls, from
its `started_at` (`RunRef.Since`, also sent to a runner); a fresh run counts
the whole log, so a skewed clock cannot drop its first call. The live tail,
recovery and the recount store it with the usage; a failure to store it is
logged and never fails the usage write.

A run on a remote runner has its log there, which the server cannot reach
at boot. Its ended runs are recovered once the runner connects, after its
live runs are reconciled, once per runner for each server start
(`runner_recover.go`): the runner finds the log as for a live run,
by session id or by the brief up to the run's end
(`TranscriptOpenRequest.Until`), and serves it through an open-log handle,
and the import is this side's. A Claude run's recount, for a recovered run
and for one a reconcile ends as lost, runs on the runner
(`transcript/claude-recount`, with the runner's prices). `doctor
--fix-usage` opens only the database and lists a runner's runs as skipped.

There is no terminal fallback. Terminal output (status line, spinners, echoed
input) never enters the conversation; the pane stays in herdr and the terminal
drawer. When the log is still missing after 25 s the tailer posts one status
message saying how to attach in herdr, and keeps looking every 5 s.

Adapters normalize into `model.Message` (`role`, `kind`, `content`,
`tool_name`, `seq`, `source_key`). `source_key` de-duplicates incrementally,
so a restart or an overlapping window cannot duplicate messages. The control
blocks in a reply are read again with it, and each kind has its own guard: a
subtask its key, learnings and issues a fingerprint, artifact blocks the
`reply_capture` marks (see [Persistence](#persistence)). Usage and cost
come from the native transcript where available. Claude Code writes its own
cost, but only in the record it appends as it exits; Codex and Antigravity CLI
write tokens only and OpenCode writes zero on a subscription. Their adapters
price each call (Claude message, Codex `token_count`, Antigravity CLI
`PLANNER_RESPONSE`) or zero-cost message (OpenCode) at the model it used, from
the `pricing.Catalog` the registry was given. A Claude
session's cost is the newest exit record's plus the list price of the calls
after it, so a live run's cost rises with its calls, settles on Claude Code's
figure at exit, and stays an estimate when the agent is killed. `serve` starts a `pricing.Refresher` that installs the cached catalog
and fetches models.dev at most daily (`[pricing]`); a failed fetch keeps the
prices in use, and the embedded snapshot always backs them. The conversation endpoint
pages by `seq`; the UI can fetch the full history.

### Background jobs

The same native log tells which work an agent left running after its turn.
Each adapter keeps a `backgroundTracker` as it reads and implements
`transcript.BackgroundReader` (`Background() []model.BackgroundJob`); a job has
an id, a kind (`shell`, `monitor`, `agent`), the command when the log names
it, a description and its start time.

| CLI | A job starts with | It ends with |
| --- | --- | --- |
| Claude | `Bash` `run_in_background` (result's `backgroundTaskId`); `Monitor` (`taskId`, plus its `timeout_ms`); `Agent`/`Task` `run_in_background` (async `agentId`) | a `<task-notification>` whose `<status>` is final, `TaskStop`/`KillShell` on its id, or a Monitor's timeout |
| Codex | `exec_command` whose output reports a unified-exec `session_id`, including commands run from code mode's `exec` scripts (steps zipped to results) | the session's `item_completed` `CommandExecution` |
| OpenCode | a `shell` tool part with `metadata.shellID` (legacy `part` table, 2.3 `session_message`, 2.4 `session_part`) | the synthetic part with `source: "shell"` for that id |
| Antigravity CLI | a backgrounded `run_command`, `schedule` (timer or cron) or `run_workflow` whose `GENERIC` result starts with `Tool is running as a background task with task id:` (`status: "RUNNING"`), or an `invoke_subagent` result (`conversationId`) | a `SYSTEM_MESSAGE` terminal notice (ignoring `Background command is still running`), a timer firing or matching its `TimerCondition` (or reaching its duration), a cron reaching `maxIterations`, a subagent reply, or `manage_task` (`kill`) / `manage_subagents` (`kill`/`kill_all`). A subagent whose own log ends at a request the person denied is left out as long as it does: the CLI stops it there and tells the parent only on its next turn (`agy_denied.go`) |

Sidechain (subagent) records and notifications quoted inside other text are
ignored. The tailer calls `syncBackground` after every read:

- Nothing changes while the source is behind its log
  (`transcript.BacklogReader`: Claude and Codex cap a read at 8 MiB). After a
  restart the tailer reads the log again from its start, one chunk a second,
  and a chunk can hold a job's launch without its end; acting on it flipped a
  task long in review to `waiting` and back on every restart.
- Jobs that started before the run did (a resumed session's earlier process)
  are dropped (`jobsSince`), since closing the old pane ended them.
- `review` with jobs becomes `waiting`; `transition()` also rewrites a settle
  to `waiting` (`settledStatusLocked`) when jobs are known.
- `waiting` with no jobs returns to `review` after `backgroundSettleGrace`
  (5 s) unless a subtask is still open (see Lifecycle), so an agent woken by a job's completion notice goes straight back to
  `running` instead of flashing through review.
- Both moves write an `agent.status` timeline row with `reason: "background"`
  and the job list, and publish `task.updated`. The jobs are live state on the
  active run and are not persisted; `TaskView.background` and
  `DashboardRun.background` expose them.

## Dialogs

When herdr reports `blocked`, the orchestrator reads the pane, strips ANSI
(`prompt.Plain`) and parses the options the agent itself draws. The task view
carries the parsed dialog. `POST /api/tasks/{id}/answer` re-reads the screen,
verifies the same dialog is still up (`409 dialog_changed` otherwise), moves the
highlight, verifies it landed, presses Enter, and reports success only once the
dialog closed or the next one appeared. Arrows are sent once: an agent that is
slow to redraw may still take them, and Claude's lists wrap, so a repeated
arrow on the two-option folder-trust dialog lands on "No, exit". The highlight
must still be on the option one read after it arrived before Enter is pressed.
Raw `POST .../keys` remains a fallback.

None of this applies to a run with a `transport` (an agent over
structured messages): its dialog is built from the request the agent sent
(`codex_dialog.go`, `claude_dialog.go`, `acp_session.go`), the answer is a reply to that request, and `keys` takes
only Esc, as an interrupt.

Some questions are not reported: herdr reads Claude's startup question "Allow
external CLAUDE.md file imports?" as `idle`, and a brief typed into it answers
"No". In a new folder it follows the folder-trust dialog. So the orchestrator
reads the visible screen with `prompt.Asking` (parsed options plus an
Enter/Esc key hint under them) before any prompt is typed (the brief or a
follow-up), before a stalled prompt gets an Enter, and after a dialog answer
leaves the agent idle while its transcript has not yet echoed the initial
prompt (`afterDialog`). A question found there parks the task in
`needs_input` as an unreported dialog (`dialog.unreported` on the timeline):
the brief waits, follow-ups get `409` (including the one that found it),
the answer endpoint works without herdr's `blocked`, and idle observations
re-read the screen instead of settling the task. Once it is answered, through
Delta Agent or in the terminal (`dialog.closed`), the brief is typed, or a brief
typed before the UI started gets one Enter when it shows in the input box.
Codex can also drop a brief typed into its folder-trust question, which the
built-in host lets through by reading Codex idle before the question is
drawn: when Codex then sits idle for 3 s with its input box drawn, the brief
neither in it nor echoed above it, and no session log of the run holding it,
the watch types the brief once more (`prompt.retyped`, once per run).
Antigravity CLI loses a brief typed before it drew anything; the terminal
echoes that one above its banner, and the same watch types it again.
Until the agent has taken the brief, an answered dialog leaves the task
`running`, not `review`, whether the answer leaves the agent idle or still
working while it sets up: `afterDialog` holds idle observations while it
watches, and replays the agent's status when it ends, so a task is never
reported ready for review (notification, webhook, parent report, queue slot)
before its turn has run.

### Agent CLI versions and unread dialogs

The dialog parsers, status rules and transcript readers depend on each CLI's
private screens and files, so every release can break them. The
versions Delta Agent was tested with are explicit: `agentcheck.Ranges` holds
each CLI's oldest supported release and newest tested major.minor, backed by
the recorded screens in `internal/prompt/testdata` and their manifest
`fixtures.json`; `TestCompatibilityMatrix` keeps the three consistent and
renders `docs/compatibility.md`.

- After `agent.started` the orchestrator reads the run's CLI version in the
  background (`agentversion.go`). It caches local results by PATH binary
  or the image ID of the actual task container. It stores `run.agent_version` and
  `run.agent_compat`, writes `agent.version` and warns in the conversation
  once per task and untested version. A failed probe records nothing.
- With containers, `WarmAgentVersions` checks the existing default image
  at boot. Reads of `GET /api/agents` schedule a fresh inspection at most
  every 15 seconds. The version probes run one at a time in the background,
  pinned to the inspected image ID with no network or home mount. The cache
  shares an in-flight probe with a run of that CLI in the same image.
  Run starts leave the default image inspection schedule alone. Both
  machines explicitly remove a canceled probe by its unique name.
- Runners advertising `agent-versions-1` answer `POST /v1/agent/versions`
  over their tunnel. Settings › Remote runners asks for all built-in CLIs
  on PATH when the page opens, when a runner connects and once a minute
  while visible. A host run asks for its own kind. Older runners supply
  host versions from the hello snapshot.
- For a containerized run, `agent-container-version-1` lets the server send
  the run's container name and runtime. The runner inspects the launched
  image ID and probes that image. If the feature or image is unavailable,
  the run's version stays unknown.
- `GET /api/agents` platforms, `delta-agent doctor` and Settings › Health show
  the installed version against the range; doctor warns outside it.
- A screen the parser cannot read while the agent is blocked writes
  `dialog.unrecognised` (with the run's version) once per episode. The UI
  names that state, shows the screen text with the raw keys beside it, and
  offers **Capture screen**: `GET /api/tasks/{id}/screen-capture` returns
  the styled screen, masked, with the agent's version, the runtime and what
  the parser read, as a file for a bug report.
- A daily workflow (`agent-compat.yml`, `scripts/agent-compat.sh`)
  installs the latest of each CLI, runs the fixture and parser tests, asks
  each CLI for its version and sign-in, optionally runs the smoke test, and
  fails when something breaks; its report names a release newer than tested.

### A subagent's request (Antigravity CLI)

A subagent of Antigravity CLI asks on a card above the main agent's input box,
which can only be approved there; the subagent's own view has both options.
`prompt.Parse` reads the two as one dialog with one id. `answerSubagent`
(`dialog_subagent.go`) opens the view, checks that it shows the request the
person saw (the card moves on to the next one when a request expires), chooses,
waits until the request is gone and goes back with Esc, which it sends only to a
screen it just read as that view: on the main screen Esc interrupts the agent. A
request that does not fit on the screen is not read; the task then waits in
`needs_input` with the terminal's text. While subagents run, `watchSubagents`
reads the screen every 2 seconds, since herdr has no rule for the card and the
next request in the queue comes without a status event. herdr keeps reporting
the main agent as working or idle under the card, so a task parked on it stays
in `needs_input` through a working status while the request is on screen
(`subagentHolds`).

### Auto-answer rules

A permission dialog drawn in a shape `internal/prompt/request.go` knows
exactly (Claude's Bash command, Edit, Create and Overwrite file, Fetch and
MCP Tool use; Codex's run command, make edits and MCP tool; OpenCode's
`$ command`, `→ Edit path`, `% WebFetch` and `⚙ Call tool`) carries a
`request`: the command, paths, URL, MCP server and tool (or OpenCode's
joined `name`, or the `title` Claude shows for the tool), and the allow-once
option. Antigravity CLI's dialogs are parsed by the generic parser, and a
subagent's request by `agy_subagent.go`; a person can answer them, but no
`request` is read for them yet, so no auto-answer rule matches them.
Anything out of place (an extra line, a second `$ ` line, a fetch whose
header and URL disagree) leaves it unset, and the request is part of the
dialog's fingerprint, so an answer can never land on a different request.

A command drawn on several lines (Claude's `│` gutter, Codex's continuation
lines, OpenCode's wrapping) carries only its drawn `lines`: the screen
cannot tell a wrap from a newline. `dialog_confirm.go` names it from the
agent's own log: `transcript.PendingCommands` reads the shell calls of the
run's current turn that have not finished (Claude's `tool_use` without a
`tool_result`, a subagent call as unknown; Codex's `exec_command` call or a
code-mode script whose JavaScript plainly calls `tools.exec_command({cmd})`
once, kept open through its yields until a `wait` reports it done; OpenCode's
`shell` tool item while pending or running), and `confirmWrapped` accepts
exactly one command the lines show (`prompt.ShowsCommand`) when every open
call is plain text and the call was not answered by a rule before
(`ruleCalls`, per run). A log without the call yet holds the dialog's
notices and is read again by `confirmLater` (0.25 s to 2 s apart, about 4 s
in all) before the dialog is left to a person. `answerAsRule` reads the log
once more right before the keys go out (`recheckRequest`).

OpenCode's MCP approval names the tool `<server>_<tool>` (its permission
action: the server's name with `.` turned to `_`, then the tool), and
either may hold `_`, so the request carries only `name`. The
same path splits it (`needsLog`, `confirmRequest`, `confirmTool`):
`transcript.PendingTools` reads the open tool items of the run's current
turn in OpenCode's database, and of its working subagent sessions
(`session_v2.parent_id`, at most 16 sessions and 8 deep, else unknown). An
MCP server in Code Mode (OpenCode's default) is reached from an `execute`
item whose script `opencodeScriptCalls` reads strictly: every `tools`
reference must be a static call `tools.<server>.<tool>(` (dots or string
brackets), and a computed name, an alias, a Unicode escape, `globalThis`,
`eval` or `Function` makes the whole script unknown. A direct tool item
(`"codemode": false`) is logged under the joined name only; `splitDirectTools`
splits it by the MCP servers OpenCode has configured for the item's session
directory (`transcript.SplitOpenCodeTool`): exactly one configured
name, sanitised as OpenCode does (`[^A-Za-z0-9_-]` to `_`), followed by `_`
must start it. The list is the run's own (`opencode_mcp.go`): Delta Agent starts
OpenCode `--standalone`, so `opencode api` would ask the background service,
whose environment and runtime changes may differ. The TUI's own
`opencode serve --stdio --port 0` child is found as the lost-server sweep
finds it, its single loopback listener and its `OPENCODE_PASSWORD` are read
from `/proc` (same network namespace, same process before and after; the
password is never kept, logged or put in argv), and `GET /api/mcp` for the
directory must answer for that directory. A container, the agent user, a TUI
without a private server, or anything else uncertain leaves the call whole.
`confirmTool` accepts the split only when every open call of the dialog's
name agrees on it and no open script is unknown. A script's tool calls are
not added to `ruleCalls`, as one script asks once for each call it makes; a
direct call is, as it asks once.

Claude's MCP approval names the server and only a title made from the
tool's name, which the request carries as `title`, and Claude
logs an MCP `tool_use` only after its approval is answered (2.1.346). Where
its "don't ask again" option would not fit on one row (a pane about 120
columns wide under a long working directory), Claude says "this tool"
there and adds `│ This tool: <server> — <title>` right above the question,
which the dialog's question then includes; the parser reads that layout too
and refuses the row unless it names the header's tool. A rule
for the whole server matches it as shown. For a `server/glob` rule the tool
comes from records Delta Agent makes itself (`claude_tool_hook.go`): a Claude
run in a mode that may ask (`cli`, `ask`, `edit`; not on Windows) starts with
`--settings=<run folder>/settings.json`, a PreToolUse hook for `mcp__.*` that
runs `/bin/sh hook.sh`. Claude waits for a PreToolUse hook before it checks
the call's permission, so the hook's record exists before the approval is
drawn (a PermissionRequest hook runs alongside the dialog and is told no
`tool_use_id`). The script copies its stdin to `calls/call.XXXXXXXX` and
renames it to `….json` once complete; when it cannot, it exits 2, which
makes Claude skip the call and tell the model why. Nothing reaches its
argv. The run folder is `<state dir>/tool-calls/<instance>/<run>`, under the
agent user's or container's home when the agent has one, so the agent can
write it and the server read it; `<instance>` hashes the server's own state
directory (as the containers' label does), so two instances sharing that
home never sweep each other's runs. `transcript.ClaudePendingTools` reads the records
as the open calls until each call's `tool_result` is in the end of the
session's log or of its subagent's (`<session>/subagents/agent-<id>.jsonl`),
splits `mcp__<server>__<tool>` with the record's `mcp_server.name`, and makes
a record it cannot read, or a subagent id that cannot name a log, unknown;
records of ended calls and of another session are removed. `claimRule`
reads them only when no rule matches as shown and a `server/glob` rule
names the dialog's server; `confirmClaudeTool` names the tool when every
open call of that server (by Claude's name for its tools, so `a` and
`a__b`, or `demo.dot` and `demo_dot`, are told apart or refused) not in
`ruleCalls` is the same tool and no record is unknown. A run with no record
at all is not waited for. The recheck adds the call to `ruleCalls`: a Claude
MCP call asks once. The sweep removes the folders of ended runs and prunes a
live run's records of ended calls once they are a minute old.

`setPending` (`dialog.go`) caches each dialog; when it has a request and the
task is `needs_input` in a project, `claimRule` (`dialog_rules.go`) reads
the project's enabled rules first, names a wrapped command, and matches them
(`matchDialogRules`: exact or operator-free prefix for commands, never one
that spans several lines (`commandAllowed`); globs
relative to the run's working directory for edits, refusing `.git`, outside
paths and symlinks that lead out; a host or `*.domain` for fetches; a server
or `server/tool-glob` for MCP tools). A match claims both needs-input
notices of that dialog before the dialog is cached, so the transition's
notifier, which waits for the cached dialog, finds them taken (nobody is
told), marks the run `ruleAnswering`, and a goroutine (`ruleAnswerWG`,
drained by `Close`) answers through `answerClaimed`, the verified path
`AnswerDialog` uses, waiting up to 8 s for another answer in flight. The answer is recorded as `dialog.answer`
with `by: "rule"` and the message `Answered by rule: …`, and the rule's use
count rises. A failed answer releases the notices, records
`dialog.rule_failed`, notifies people as usual, and marks the dialog so the
rule does not retry it until it leaves the screen (`clearPending` resets
that). A start that finds the agent already blocked claims the rule before
it moves the task to `needs_input` and answers after. Rules are never applied
while the run is paused at its spend limit. Writing rules is a human gate.

A rule created enabled, or updated and left enabled, is offered at once to
the dialog every live task of its project waits on (`answerWaitingByRules`:
the same `ruleCandidateLocked` filter, then `claimRule` in `claimOffer`
mode per task), so it does not wait for the 20 s sweep to re-read the
screen. A wrapped command or OpenCode tool is named from the agent's log
again there, never from what the cached dialog shows; one the log does not hold yet is
left to the sweep, with nothing held, as the person was told already. That is what makes
the approval bar's **Always allow in this project…** (`AllowRuleDialog`)
answer the dialog it was made from. The form is prefilled from the
masked `request` and previews coverage with `web/src/lib/dialogRules.ts`, a
port of the server's matching without the symlink check; the server decides.

## Live updates (SSE)

`GET /api/events/stream` subscribes to `internal/events.Bus`:

- Event types: `task.created`, `task.updated`, `run.updated`,
  `message.appended`, `task.needs_input`, `task.question` (a blocked task's
  new question, once per question of a run: the in-tab alert's cue),
  `task.alert` (a review or failure that is news: that alert's other cue),
  `herdr.status`, `learning.proposed`, `learning.updated`, `artifact.created`,
  `artifact.updated` (with `artifact_id`; also on delete and restore),
  `agent_setup.updated`, `check.updated`, `issue.*`,
  `settings.updated`, `connection.updated` and `secret.updated` (no ids; the
  page refetches).
- Frames carry a type and ids/seq; there is no replay log or payload.
- The SPA routes frames by type and id: `message.appended` only bumps the
  matching open task's conversation (reading after its cursor), `task.*` and
  `run.*` refetch the task, dashboard counts and lists, and `issue.*` the issue
  lists. A burst of matching events is debounced into one refetch per read
  (`useEventRefresh`), and `useApi` drops identical responses. The shell's
  pages, the conversation, its messages and their Markdown are memoised, so a
  refetch renders only what changed.
- The stream starts with `ready`; a reconnect (Last-Event-ID) also gets a
  synthetic `resync`, and the SPA refetches everything and reloads the
  conversation from zero.
- Keepalive comments every 15 s.
- Slow subscribers are dropped rather than blocking state transitions.

The SPA also polls while the stream is not open, so a lost SSE connection
degrades instead of freezing the UI.

## Live settings

config.toml is the base and is never rewritten (the TOML writer would drop its
comments). A small set of settings is editable at runtime: queue limits,
`[git] worktrees`, `[ui] notifications`, `[storage] retention_days`,
`[storage] trim_tool_output_days`, the
runtime backend, `[agents] allowed`, `[modules] enabled`, the webhook
destinations, quiet hours, the link base URL and the desktop alerts'
routing (`[notifications.desktop]`).

```
PATCH /api/settings ─► orchestrator.changeSettings (under live.mu)
   edit a copy of config.Overrides ─► Overrides.Apply(file) ─► finalize rules
   a runtime.backend change: refuse unless idle, take the new runtime's
     instance lock, build its client
   store.ApplySettingsChange: setting_override upsert/delete + settings.changed
     events, one transaction
   o.cfg.Store(&effective)          (atomic pointer; readers call conf())
   install the runtime client, close the old one, kick the event loop
   settingsApplied: kickQueue / retention kick / webhook loop wake
   bus: settings.updated
```

- Readers take one `conf()` snapshot per operation and never mutate it, so an
  apply is race-free without a lock on the hot path.
- Overrides are keyed by config path (`queue.max_concurrent`, …,
  `notifications.webhooks.<name>`); a destination override replaces, adds or
  hides (tombstone) one destination. A value equal to the file drops the
  override; reset deletes the row.
- `runtime.backend` is the one startup-style value that also moves live. The
  server refuses it while a task is active, starting or holds a queue
  reservation; it bumps a runtime generation so a reconcile of the old client
  cannot attach into the new runtime, moves the instance lock from the old
  runtime to the new one, swaps `o.h`, and ends any DB-active run the old
  runtime left as `runtime_switched`. The event loop reattaches on a
  `runtimeKick` channel.
- `delta-agent attach` layers the stored `runtime.backend` override over
  config.toml through `store.OpenReadOnly`, and `delta-agent doctor` every stored
  override (`orchestrator.StoredConfig`), so both follow the running server
  instead of the file alone.
- On boot `loadSettings` applies the stored overrides one by one and skips any
  that no longer validate, with a warning, so a bad row cannot stop the server.
- `[git] worktrees` (default true) gates new worktrees through
  `worktreesEnabled()`; the worktree manager exists whenever a root does, so
  worktrees created before a switch-off stay reviewable, mergeable and
  removable.
- The address, token, allowed hosts/origins, herdr session, terminal host
  socket and data dir are read once at start-up and are not in the override
  vocabulary (`restart_required` in `GET /api/settings`).

## Feature modules

Optional features are grouped into modules (`internal/modules`: Issues,
Subtasks (key `fleet`), Library, Artifacts, Bake-offs, Automations,
Connections & secrets, Git review, Insights) so a project can run with a
short rail and less context. Tasks, approvals, review, the queue and Settings
are not modules. A key never changes once stored: Subtasks kept `fleet`
when the Fleet page and then named agents left Work, so stored choices still
decide it.

```
config.toml [modules] enabled  (nil = all; a fresh file lists them all)
   + setting_override "modules.enabled"          ─► global Set
   + project.modules (JSON {key: bool}, 0057)     ─► effective Set per project
       orchestrator.projectModules(ctx, projectID)
```

- **Not taught.** `composeTaskContext` leaves out what an off module
  contributes (artifacts skill, subtask protocol, connections and
  secrets sections, work tracking, the Library's automatic skills, memories,
  rubric and learning capture). The context is a snapshot, so a switch
  affects tasks created afterwards. `writeArtifactGuides` drops the
  work-tracking and artifact guides at each run start, and
  `artifactspkg.WriteGuides` removes guides already in the folder.
  The task and workspace protocol guides are written regardless of module
  settings; attached skills point to them in the context. Like the other
  guides, their files reflect the current unarchived library rows at run start,
  while the context itself remains a snapshot.
- **Starts no work.** `captureSubtasks` refuses blocks while Subtasks is off;
  `runSchedule` and `fireTrigger` skip with reason `module_off` while
  Automations is off; `prepareConnections` loads nothing while Connections is
  off.
- **Files nothing.** The tailer strips an artifact, learnings or issue block
  only while Artifacts, Library or Issues is on. With the module off the
  block stays in the stored reply, no capture runs, and `heldBlocks` adds a
  status line and an `<kind>.refused` timeline row. It speaks only
  when `store.InsertMessage` stored the reply for the first time, so a
  restart that re-reads the log repeats nothing. Held is final: a re-read
  after the module was switched on finds the block in the stored reply
  (`blockHeldBefore`) and files nothing. The other way round, a block handled
  while its module was on has a mark (`reply_capture`): a re-read with the
  module off strips it again without a word.
- **Hidden, not deleted.** The API is unchanged and every row is kept. The SPA
  filters the rail, tab bar, palette, shortcuts and New task dialog with
  `Project.enabled_modules`, and a switched-off page renders `ModuleOff`.
- A project change publishes `settings.updated` alongside the project
  response, so other tabs refetch.

## Restart and reconciliation

On boot the orchestrator waits for herdr (or the built-in host), snapshots
workspaces/panes/agents and reconciles against active runs:

- Only the latest non-ended run per task is authoritative; older leftovers are
  ended as `superseded`.
- A live run whose agent is idle settles as it would at runtime: `waiting`
  while background work or an open subtask holds it, `review` otherwise.
- A run recorded under another runtime session (the other backend, or a herdr
  session renamed since) is never attached, because herdr and the host number
  panes alike: it is ended as `pane_lost`, its task fails with a note naming
  that runtime, and none of its ids are closed in this runtime. Retry resumes
  the agent's session in the current one.
- A run whose pane is gone is marked `failed/pane_lost`. No tailer read the
  exit record of a Claude agent that quit while Delta Agent was down, so its log
  is recounted up to the new `ended_at` (`storeClaudeRecount`, as
  `doctor --fix-usage` counts it); a recount below what is stored is not
  written.
- Platform-owned workspaces are recognised by the `task-` label and never
  closed if another run claims them.
- The event subscription and the sweep loop are started exactly once; a lost
  subscription reconnects and re-subscribes.
- The sweep loop detects agents that vanish without a lifecycle event and
  settles the task accordingly.
- The same sweep watches each OpenCode run's own server (`agent_server.go`).
  The TUI (`opencode --standalone`) runs `opencode serve --stdio` as
  its child; when that server dies the TUI shows "Connection lost…
  Reconnecting to the server automatically." for good, never exits, and herdr
  keeps reporting it working, so nothing else ends the run. The sweep finds
  the TUI's pid once through `pane.process_info` (the foreground process
  running the agent binary, or sudo's child for an agent user; its `/proc`
  start time guards a reused pid) and the server among the TUI's children
  (`/proc/<pid>/task/*/children`) on every pass. A server seen earlier and
  missing for 30 s ends the run; with no server to go by (no process
  information, OpenCode without `--standalone`, or a server already gone when
  this server process started watching) the TUI's own notice must stay up for
  3 min (`prompt.OpenCodeServerLost`, which wants the spinner in front of the
  words and the second line under them). A live server always wins over the
  screen. The run ends through the normal path, guarded by its run id:
  `agent.server_lost` on the timeline (evidence, pids, since, and the scope's
  `memory.events` `oom_kill` count), `failed` with
  `agent_server_lost: <detail>` and its notification and webhook, then the
  workspace is closed, which ends the TUI and its scope. Retry resumes the
  session in a fresh TUI and server. A child the OOM killer takes (a build,
  Whisper, opencode-pty) is not the server and leaves the run alone. The
  check reads `/proc` and the screen only; it never signals a process. A
  run on a remote runner is watched the same way: the runner reads
  its own `/proc` with the same code (`agentproc.LookServer`, one
  `agent/server` call a pass, the pane's processes sent only when the TUI it
  kept is gone), and the timers and the run's end stay here. A runner of an
  older build is judged by the screen alone.
- The same sweep tells a local agent the kernel's OOM killer took from any
  other exit (`agent_oom.go`). The task scope ranks the agent below its
  children, but an agent that keeps allocating after they are gone, or one a
  system-wide OOM picks, is still killed, and the runtime then stops listing
  it. `trackAgents` records each live local run's agent pid
  (`agentproc.FindAgent`: one `pane.process_info`, then only when
  `agentproc.Start` no longer matches; a record is kept when the agent is not
  found, because that is the pid a kill names; OpenCode's server watch reuses
  the answer). `failMissingPane` then reads this machine's kernel log since
  the run started (`journalctl -k -o json --grep 'oom-kill:|Killed process'`,
  5 s, unfiltered when the journal has no pattern matching) and pairs each
  `oom-kill:` summary (constraint, `oom_memcg`, `task_memcg`, pid) with its
  `Killed process` line (comm, `anon-rss`, `oom_score_adj`). A kill of the
  recorded pid in the run's scope (`taskScopeUnit`), or outside every task
  scope for a run without one, ends the run `failed` with
  `agent_oom_killed: <detail>` (process, rank, MiB, "at its task scope's
  memory limit" / "in a system-wide out-of-memory", time, the scope's earlier
  kills) and an `agent.oom_killed` timeline event, through the same transition
  and notification as `agent_exited`. With no pid recorded, only a kill in the
  run's scope within 2 min, of the agent's binary at rank 0, counts, and the
  detail says so. A live agent is never checked, so a killed child changes
  nothing; remote runners are skipped so this machine's `/proc` and journal
  are never matched against a runner's pids, and an unreadable journal or
  missing `/proc` leaves `agent_exited`. Read-only.
- The same sweep reads the memory cgroup of every live run (`memory_held.go`).
  At `memory.high` the kernel reclaims and then makes each process
  that asks for memory sleep, up to 2 s at a time, but never runs its OOM
  killer; with the swap limit used up, a runaway build under the default
  limits crept from 4G to 5.3G in six hours with the agent asleep beside it
  and nothing on the task. A run counts as held when every reading for a
  minute is over `memory.high`, `memory.events`' `high` count rose between
  each two, and some process waited for memory for at least 10% of that time
  (`memory.pressure`'s `some` total; not asked of a kernel without it). A run
  that only churns its page cache is never over the limit at every reading
  and waits under 1%. Delta Agent then writes `max` to the scope's
  `memory.high`, so `memory.max` alone bounds the rest of the run: the work
  goes on, or the OOM killer takes a child before the agent by the ranks the
  keeper maintains. That needs no signal, so it works for an agent user's
  processes too. `memory.held` (`current`, `high`, `max` in bytes, `seconds`,
  `lifted`, and `error` when the write failed, reported once) and, for what is
  killed after a lift, `memory.killed` (`oom_kills`, `max`) go on the
  timeline, each with a status line in the conversation. The scope is found by
  its unit name through a process of the run's pane, then read by path; three
  looks that find the pane's processes outside it mark the run as one without
  a scope. A cgroup of Delta Agent's own (`taskcgroup.go`) has the scope's name
  and files and is watched alike; a run in a container of its own
  (`[container]`) has no `memory.high`, and one that is only ranked no limit,
  so neither can be held. On a remote
  runner the runner reads and lifts (`scope/memory`, `scope/memory-lift`,
  feature `scope-memory-1`); the decision and its timer stay here. A check's
  scope is not watched: its timeout ends it.
- With a container or the agent user, the sweep also looks at the repository of
  every live run for what a person's own Git would trust there (`git_look.go`;
  on a runner `git/look`, feature `git-look-1`). See "The host's git in a task's
  folder" in [runtime-model.md](runtime-model.md).
- After each sweep a pass on its own goroutine ends what ended runs left in
  their scopes (`scope_leftovers.go`). Closing a workspace signals
  the process groups of its pane; a process in a group or session of its own
  stayed in the run's scope, unseen, with its memory (5.3G in one case). A
  dev server left on purpose is ended too: the documented meaning of closing
  a workspace is that background work ends. The pass lists
  `delta-agent-task-*.scope` in the tasks' slice (its `ControlGroup` from
  `systemctl --user show`) or in Delta Agent's own `tasks` folder, on this
  machine and on each runner with `scope-end-1`, so it covers every way a run
  can end, a server crash included, without following any of them. A scope is
  ended when its run's row says it ended at least 45 s ago (the built-in host
  sends SIGKILL at 30 s) or is gone with its deleted task. That includes an
  agent still alive in a run that a boot ended as lost, such as one of a
  runtime this server no longer uses:
  `agentproc.EndScope` sends SIGTERM through a pidfd, waits 5 s, then writes
  `1` to `cgroup.kill`, which reaches an agent user's processes and cgroups
  made below the scope. `run.leftovers` on the timeline (`processes` as pid
  and program name, never arguments, since those may hold a secret; `memory`
  in bytes; `ended`; `kept`, or `left` and `error`) and a status line say what
  was found; processes that stay are reported once and tried again hourly.
  Two guards keep it from ending work that is not its own. A scope counts as
  this server's only with its mark, `<data dir>/task-scope/<task>/<unit>`,
  written at the start and holding its own path (for a run started by an older
  build, the task's wrapper naming the unit and the keeper beside it): the
  slice is shared by every Delta Agent of the account, and a server on a copy of
  the database would otherwise end the original's live runs. And a scope that
  holds this server, the runner or the terminal runtime is kept, because
  Delta Agent was started from that run's shell and the agents it started since
  may be in the same scope. The runtime's pid is the socket's peer
  (`herdr.PeerPID`, `SO_PEERCRED`); until it is known nothing is ended. A
  deleted task's wrapper folder stays while the task has a scope, since it
  holds the mark. Runs bounded by OOM ranks alone have no scope to look in.

## Background work

| Loop | Trigger | Behaviour |
| --- | --- | --- |
| Queue admission | start/stop/settled turn/completion/resume | admits nothing in a paused project (none at all under a global pause); hard `max_concurrent` and `max_per_repo` limits on active tasks (`starting`/`running`/`needs_input`; `review` and `waiting` hold no slot); manual start over the limit returns `409 queue_full`; a candidate whose account is out of plan usage is held (fail open on unknown usage), and manual start of one returns `409 usage_exhausted` unless forced; with `[queue] hold_above_memory_pressure`, a task on a machine (this server or a runner, each by its own `/proc/pressure/memory` some avg10) that would take a slot is held as `memory_pressure` while that machine's reading is above it, and a pool passes over runners under pressure (a manual start goes ahead) |
| Schedules | 30 s tick | creates tasks through the normal queue path; never overlaps an active occurrence (consecutive skips behind one live task are counted on the row and raise one `schedule_blocked` alert); interval or calendar (times on weekdays in an IANA zone, DST-safe); `next_run_at` advances without drift; missed occurrences coalesce and are skipped (`schedule.missed`) or run once (`schedule.caught_up`); under a pause a due occurrence is skipped (`schedule.skipped`, `reason: paused`) |
| Agent schedules | the same 30 s tick | `runDueAgentSchedules` (`thread_schedules.go`) asks each due question of a private thread as an isolated turn with its owner's access then; creates no task; a run that cannot start is written into the thread as a failed turn with its reason (`paused`, `missed`, `busy` after 15 min, `account_off`, `reports_full`, or a code for an account or model it cannot use); five failures in a row switch the schedule off; `announceScheduledTurns` then sends `agent_schedule.run` and the `agent_schedule` notification once per ended run |
| News of started tasks | a change of a task (`publish` marks it, `noteAgentTask`), 10 s after boot, every 5 min, and when what held it ends | `SyncFollowUps` (`thread_follow_ups.go`) looks at the resting tasks that Agent threads started and at the merges noticed for them, records each piece of news once (`agentTaskSettled`, `agent_follow_up`), and starts one automatic turn per thread for what still holds, admitted as a scheduled run and held by `mayFollowUp` (the row, the person's limit and their pause of the agent; a change of those is a trigger too); refused, it stays pending; then sends `agent.waiting` and the `agent_waiting` notification once per turn that left a change to approve |
| Retention | boot + 24 h, and at once when a live change turns it on or alters it | deletes terminal tasks older than `[storage] retention_days` in bounded batches; keeps tasks with non-terminal dependants, unfinished children or a worktree directory still on disk (logging worktree skips); snapshots runs before commit, publishes the same per-task audit, SSE, linked-issue and bake-off-rival follow-up as `DELETE /api/tasks/{id}`, then removes each task's wrapper folder and attempts cancellation-aware Claude scratchpad cleanup; never active/queued tasks. A runner task's worktree is checked on its runner (`retentionWorktreeExists`): kept while the runner is away or answers an error, deleted once the worktree is gone there or the runner was removed. After each boot and daily pass, even with retention off, it removes the `task-scope` folders no task owns |
| Scheduled backups | boot + 30 s tick | at `[storage] backup_time` local takes a compressed copy without the search index (`BackupCompressedAside`, keeping the store connection free), a daily one and on the first run of each ISO week a weekly one (copied from the daily archive), catches today's run up after a late start, and prunes `daily_backups` and `weekly_backups`; skips while the time is later today or the schedule is off; `Close` cancels and waits bounded |
| Tool output trim | after each retention pass (boot + 24 h), and at once when a live change turns it on or alters it | cuts each `tool_result` over 4 KB of a `done`/`failed`/`stopped` task that finished more than `[storage] trim_tool_output_days` ago to its first and last kilobyte, marking it with `content_msg` `server.message.outputTrimmed`; rewrites the rows and their `message_fts` rows in transactions of at most 32 results or 1 MiB, pausing after each piece for at least as long as it held the store's connection, records `task.output_trimmed` on the task and marks it (`task.output_trimmed_at`) so later passes skip it until it finishes again; then merges the message search index in steps of 500 pages, which drops the terms FTS5's ordinary delete left behind. Never calls herdr or git. Nothing reads a finished task's tool output back (hand-backs and moves read agent text, a revived run its agent's own session), so no dependant guard is needed |
| Limits | on demand | reads and caches plan usage per provider (local agents for a minute; Claude from what its runs reported), redeems a selected Codex reset on request |
| Notifications (webhooks, push) | task → needs_input/review/done/failed, a new dialog replacing the one a blocked task shows (`setPending`, `parkUnreported`), schedule_blocked, pause, spend_alert, bake_off_ready, agent_schedule, agent_waiting; delivery loop at boot, on a new retry or hold, and when the next attempt or digest is due (≤ 1 min idle wait) | fans out to every channel (webhook destination or push device, `notify_channels.go`) that wants the event and the project; a personal push device takes a task's needs_input/review/done/failed only when the task concerns its owner (`audienceFor`: they briefed it, through `taskOwner`, watch it, or their `tasks` choice covers it; `notify_people.go`) and applies its owner's quiet hours; holds it (`notification_hold`) during quiet hours or for a digest channel, else records one delivery and attempts it at once; the loop releases due holds as one `digest` delivery per channel; transports: HTTP POST (slack/generic/discord/teams), ntfy JSON publish (topic added at send), SMTP (`notify_email.go`), Web Push (VAPID + RFC 8291, `push.go`); network error/5xx/429/SMTP 4xx retried after ~10 s, 1 min, 5 min (`Retry-After` honoured up to 15 min), other errors fail at once; a push 404/410 removes the device; pending rows resume after restart; log pruned hourly to 30 days / 1000 settled rows; deduped per task+status+run (review for 30 s, others for 1 h) except needs_input, which is sent once per question of a run (`dialogNoticeKey`: the dialog fingerprint, a form's step labels, or none for a spend hold or unrecognised screen) until it is answered or leaves the screen; never stores a URL or subscription and never changes task state. The desktop (herdr's popup and the in-tab alert) follows the same per-question rule on its own record (`alertQuestion`, `noticeDesktop`), publishing `task.question` for the tab |
| Spend alerts | 30 s tick, from construction, and a kick on a policy save | compares the daily, monthly and automation budgets and each project's monthly limit with spend; sends one `warning` at `alert_percent` and one `reached` per limit, period and limit value (claimed in `spend_alert`); prunes claims and Agent chat costs older than 60 days hourly; never holds or pauses anything itself |
| Ended runs' scopes | after each 20 s sweep, one pass at a time | ends what a run that ended 45 s ago or more left in its scope, here and on each runner (`scope_leftovers.go`), and what the MCP programs of an earlier server left in theirs (`tool_limit.go`); `Close` cancels it and waits |
| Automation close | 15 s tick, from construction | closes live automation tasks settled in `review` (see Lifecycle); files their follow-up issue first, or with Issues off holds a task that left something; never touches a task a person replied to, nor a parent with a subtask that has not ended |
| Bake-off ready | a task created or updated (`publish`), the end of a keep or close, else every minute; from construction | announces each undecided bake-off once when its contenders have all settled for 5 s (`SyncBakeOffs`, claimed in `bake_off.ready_at`); one goroutine and a kick channel |
| Subtask wait | a subtask created, updated or deleted (`publish`) | moves its settled live parent between `review` and `waiting` as subtasks open and settle; one goroutine, a dirty set and a kick channel like the issue loop |
| Project checks | task → review; `POST /api/tasks/{id}/checks/run` | one goroutine per task batch, checks in order, at most 2 tasks at once per machine (a runner task's on its runner); per-check timeout kills the process group (and the check's systemd scope through `cgroup.kill`); any status change away from review, a new attempt, stop or shutdown cancels; boot marks leftovers `interrupted`; never changes task state |
| Stored image cleanup | boot, once (until `data_backfill` records `message-images-v1`; resumes from its saved cursor after an interruption) | pages all messages in batches, replaces JSON base64 image blocks with `[image: TYPE, SIZE]` text placeholders, rewrites changed message and `message_fts` rows through the scrub's guarded rewrite with FTS5's ordinary delete in bounded chunks, pausing after each read, rewrite and merge step for at least as long as it held the store's connection and logging start, progress and done; merges the message search index in bounded steps when rows were rewritten to drop the replaced terms, saves the cursor after each page, checkpoints the WAL and marks the pass done; a backup from before keeps the images |

## Persistence

SQLite (`[server] db`, default `<data dir>/delta-agent.db`) is opened with
`SetMaxOpenConns(1)`: one writer serialises multi-statement operations and
removes `SQLITE_BUSY` retries. WAL stays enabled for external read-only
inspection.

Tables (additive migrations `0001`…`0035`; numbers may skip):

| Area | Tables |
| --- | --- |
| Core | `task`, `run`, `message`, `reply_capture` (which control blocks of a reply were handled, migration 0138), `event`, `repo` |
| Workflow | `template`, `schedule`, `task_trigger`, `task_trigger_fire`; a schedule's and a trigger's `kept_settings` holds the settings kept from a named agent and `paused_reason` why the upgrade switched it off (migration 0118) |
| Work tracking | `issue`, `issue_project`, `issue_blocker`, `issue_view` |
| Projects / fleet | `project` (`modules`: its own feature module switches, migration 0057; `protected_branches`: where no agent merges, 0120; `close_merged_tasks` and `close_merged_since`: marking tasks done after their merge, 0123; `sandbox`: new runs start from a sandbox recipe, 0154, which each stores in `run.sandbox`; `sandbox_exception`: a note on a project on the host, 0153, copied to `run.sandbox_exception`; `sandbox_settings`: its hosts, limits and network there, 0143, like `task.sandbox_settings` for one task; `sandbox_personal`: with the person's own instructions and skills, 0142), `sandbox_move` (each change of a project between sandbox and host, with every value it changed, 0153), `agent_notice` (an agent's one-time warning an admin accepted for the server, by whom and when, 0142), `agent_profile` and `profile_skill` (named agents, all archived by migration 0118; read-only), `skill`, `skill_source` (GitHub repositories skills were loaded from; `skill.source_id`), `skill_file` (their supporting files, written to `.delta-agent-artifacts/skill-files/<skill>/` at run start), `memory` |
| Review | `rubric`, `rubric_check`, `learning`, `project_check`, `check_run`, `bake_off` |
| Deliverables | `artifact`, `artifact_revision`, `image` |
| Notifications | `webhook_delivery`, `notification_hold` (held for quiet hours or a digest), `push_device` (Web Push subscriptions, with their owner), `push_key` (the VAPID key), `notify_pref` and `task_watch` (each person's choices and watched tasks), `notification_read` (what each person read in the notification tray) |
| Configuration | `setting_override` (live settings; instance-wide, no `project_id`), `pause` (the global pause and per-project pauses), `data_backfill` (one-time data backfills completed, by name; migration 0075), `data_backfill_progress` (saved scan cursor and pending search merge of an unfinished backfill; migration 0078) |
| Credentials | `connection` (instance-wide), `connection_project`, `connection_opt_out`, `connection_tool` (a project's setting per tool), `secret` (per project, or shared with an empty `project_id`), `secret_project`, `secret_request`, `sandbox_question` (what a sandboxed run asks a person: a host or a push, its answer, and whether the agent heard it; 0144), `registry_login` (instance-wide, sealed password), `registry_login_project` |
| Agent setup | `agent_setup`, `claude_account`, `claude_run_usage` (the newest plan usage Claude Code reported per machine, account and sign-in; migrations 0095 and 0140), `agent_account_default` (each account's default agent platform, migration 0084, and the model and effort on it, 0096), `agent_billing` (how each agent account is billed; spend limits count API-key work only) |

Key invariants:

- A `task` has many `run`s (attempts); messages and events hang off a run.
- Private Agent rows (`privateTables`: `agent_thread`, `agent_message`,
  `agent_thread_event`, `agent_proposal`, `agent_thread_source`,
  `agent_turn_source`, `agent_file`, `agent_report`,
  `agent_report_revision`, `agent_schedule`, `agent_turn_schedule`, `thread_agent`,
  `thread_agent_project`, `thread_agent_notice`, `agent_builtin`, `agent_action`,
  `agent_untrusted_turn`, `thread_agent_group`, `thread_agent_group_member`,
  `thread_agent_choice`, `agent_note`, `agent_note_off`, `agent_turn_note`,
  `agent_task_output_turn`, `agent_work_text_turn`, `agent_follow_up`, `agent_turn_follow_up`,
  `thread_agent_setup`, `agent_limit`, `agent_plan`, `agent_thread_handled`,
  `agent_request_advice`)
  are written with `secure_delete` on
  (`withSecureDelete`, which holds the connection so the setting never
  outlives its transaction), and deleting a thread or an account, or
  removing a thread's file, erases them (`erase`): freed cells and pages zeroed, the unused space of those tables'
  b-tree pages cleared through `sqlite_dbpage`, then a `TRUNCATE`
  checkpoint. A backup's read-only connection (`openAside`) defers that
  checkpoint to its end.
- `thread_agent` (migration 0101) is a person's own agent in Agent mode;
  `agent_thread.agent_id` cascades from it and is NULL for the built-in one.
  `thread_agent_project` (migration 0102) holds its linked projects; no row
  means no project. Its `project_id` is no foreign key, so a deleted project's
  link stays and matches nothing. `thread_agent.project_id` is retired: 0102
  copied it, and nothing reads or writes it. `thread_agent_notice` lists the
  agents of before 0102 whose owner has yet to see that they have no links.
- `thread_agent.shared` (migration 0109) shares it with the members of its
  projects; `thread_agent_choice` holds another person's level and the
  `instructions_version` they had read. Before a shared agent is deleted, with
  its owner's account too, the store moves `agent_id` of other people's threads
  to `former_agent_id`: they outlive it with `agent_name` alone, and a thread
  with either id never counts as one of the General agent.
- `agent_action` (migration 0103) is one change an Agent turn made or
  proposes, unique per thread by a fingerprint of what is asked while it
  waits, runs or is done. `target_id` is no foreign key: what it made may be
  deleted in Work, and outlives the thread. `agent_untrusted_turn` marks the
  turns that rest on web pages or files, `agent_task_output_turn` (0112) those
  that rest on what a task's agent wrote, `agent_work_text_turn` (0136) those that
  rest on text of Work, such as an issue; `thread_agent.autonomy` and
  `agent_builtin` (per person, for the General agent) hold the level, and
  `close_tasks` of both (migration 0124) whether the agent may mark tasks it
  started done on its judgement, `close_issues` (0125) whether it may close issues,
  `push_branches` (0127) whether it may push the branches of those tasks,
  `pull_branches` (0131) whether it may pull the main checkout of a project.
  `decided_at`, `decided_by` and `decided_name` (0132) say when a person accepted or
  rejected an action, and who.
  `agent_action.task_id` (migration 0113) is the task it started or steers, no
  foreign key either: the only link between a thread and its tasks, and on
  the private side.
- `agent_request_advice` (migration 0133) is what a thread's agent recommends for one
  permission request, unique per thread and `request_id`. That id is of the time the
  dialog was open and is stored nowhere else.
- `agent_plan` (migration 0119) is a plan a thread's agent drafted: `body_json` the
  parent and its items, with the ids of their issues once `state` is `created`,
  `revision` for edits, `starts` whether its work starts by itself and `hold_json`
  what keeps it. It cascades from the thread and is erased with its project
  (`project_id` is no foreign key). `agent_plan_open` allows one per thread that is
  not created. A start is an `agent_action` whose id, and the task's, follow from the
  plan and the item. What became of an issue is read from `issue`, never copied.
- `agent_limit` (migration 0117) is how much an agent may do by itself for one
  person, and `paused_at`; `agent_id` is NULL for the built-in one, and a NULL
  limit is the default of the level. `turns_unlimited` (migration 0126) lifts
  `turns_per_day`. It cascades from the agent and the person.
  It replaced the `tasks_before_asking` columns of 0113, which nothing reads now.
  `agent_action.at_limit` is the limit a change met, `event_id` the event on the
  issue's timeline with what it replaced (no foreign key, no copy) and
  `undone_at` when its person put that back.
- `agent_thread.active_at` (migration 0122) is the last activity in a thread: a
  new message, or news of a task its agent started. `agent_thread_handled` keeps
  what its person marked as handled, by the handle of that one occurrence, and
  cascades from the thread. The state of a thread is never stored
  ([State of a thread](runtime-model.md#state-of-a-thread)).
- `task.merge_follow` (migration 0123, JSON) is what follows from a merged
  request: the merge that was noticed, a person's choice to keep the task open,
  and the condition that keeps it in review
  ([Tasks after their merge](runtime-model.md#tasks-after-their-merge)).
- `agent_follow_up` (migration 0116) is one piece of news about a task that a
  thread's agent started, keyed by task, run and event and cascading from the
  thread: `pending` until an automatic turn tells it (`sent`, with the turn), or
  `dropped`. `agent_turn_follow_up` marks those turns; the caps count its rows,
  that of a day against `agent_limit.turns_per_day`, unless `turns_unlimited`.
  `agent_merge_news` (migration 0128, one row) is the moment since which a merge is
  such news.
- `check_run.action_id` (migration 0130) is the action of an Agent thread that ran the
  check, NULL for every other run; once all runs of an action ended, that is such news too.
- `chat_kind`, `chat_account`, `chat_model` and `chat_effort` (migration 0111)
  on `agent_thread`, `thread_agent` and `agent_builtin` hold what a thread runs
  on and what an agent's threads start from; an empty kind is no choice. The
  account is no foreign key: a removed one stays named, so the next turn says so.
  `agent_message.run_json` (the opener), `agent_report.job_run_json` and
  `agent_report_revision.run_json` record what ran, NULL on earlier rows.
- `agent_note` (migration 0112) is what an agent of Agent mode remembers for one
  person; `agent_id` is NULL for the built-in one. It cascades from the agent
  and the person and outlives its thread (`thread_id` becomes NULL). `project_id` is
  no foreign key: a deleted project's note is kept and not used. `agent_note_off`
  holds the lists that are switched off, `agent_turn_note` how many notes a turn
  used and left out. `agent_thread.share_memory` (0087) is retired.
- `thread_agent_group` and `thread_agent_group_member` (migration 0105) are a
  person's own groups of agents, in order (`position`); the store checks that
  both have the same owner. The groups per project in the list are derived
  from `thread_agent_project` in the browser, never stored.
- `thread_agent_setup` (migration 0115) is one person's setup of agents for a
  project: answers, the current proposal, what changed it, and its job.
  `made_json` holds the ids of the agents created from it; a proposed agent
  has the id its `thread_agent` row gets, and that row and the entry in
  `made_json` are written in one transaction, so approving twice creates one.
  `project_id` is no foreign key: deleting the project erases the row with it.
- `model_preference` (migration 0106) holds a person's preferred and blocked
  subscriptions and models, one row per scope: everywhere, a project or an
  agent (cascading from the person and the agent). Its lists and its
  `project_id` are names, not keys, so what is gone matches nothing.
- `task.choice` (migration 0110) is the JSON of a choice Delta Agent made for
  the task (`model.TaskChoice`): difficulty, reason, what was chosen and the
  plan limit it rested on. Written once, with the task; read as absent when
  the task's agent, account, model or effort is another since.
- `agent_thread.research` is the owner's web research switch and
  `agent_message.research_json` a turn's record of it (migration 0100):
  queries, page addresses and outcomes, never page text or titles.
- `message` is unique on `(run_id, source_key)`; image blocks are stored as
  `[image: TYPE, SIZE]` placeholders, never base64 pixels.
- `reply_capture` (migration 0138) marks which control blocks of a reply were
  handled, by `(run_id, source_key, module)`: `blocks` counts them in order,
  `done` says none is left. `captureArtifacts` writes an artifact and its mark
  in one transaction (`CreateArtifactFrom`, `UpdateArtifactFrom`), so a re-read
  log, or a second reader of it, never applies a block twice, and a crash
  halfway a reply leaves the rest to the next reader. The key is the reply, not
  its text: v1, v2 and v1 again in three replies are three versions. A block
  that failed is marked as well, because trying it later could put an old
  version over newer work; one whose file is on a runner that is away waits for
  it. A resumed run also honours the marks of earlier runs of its session. A
  reply without a source key cannot be marked; no built-in adapter makes one.
  Learnings and issues use only `done`, for the module-off case.
- `run.captured_until` is set by migration 0138 alone, on the runs that were
  live then and have no marks: how far into its log the older build had read,
  from the run's newest stored row of the log, or from a later artifact status
  line plus 1 s (60 s on a runner, whose clock is its own). A reply up to that
  time counts as handled, a later one is new.
- `task.context`, `task.rubric`, `task.artifact_refs` and `task.image_refs`
  are creation-time snapshots, not live references.
- `run.base_tree` (the shared-checkout snapshot), `run.pr_url` and
  `run.checkout_branch` are written by narrow setters only, so a full-row run
  update cannot roll them back. The first two are carried to later runs of the
  task; `checkout_branch` is read fresh for each run.
- An `image` row has no `task_id` until a brief or message sends it; unsent
  uploads are pruned after 24 h, and retention deletes a task's images with
  it.
- `project_id` is nullable only for rows created before projects existed; the
  first project adopts them (`unfiled`).
- `agent_file` (migration 0092) holds a private Agent thread file's UTF-8
  text and its server-computed profile. It cascades from `agent_thread`,
  which cascades from `app_user`, so removing the file, its thread or the
  owner's account erases it (`privateTables`). It is outside task retention,
  never exported (the JSON export carries no threads), never indexed for
  search, and read only by the owner's thread routes and that thread's
  turns. Every backup or pre-migration copy taken while a file existed keeps
  it until it rotates out.
- `agent_schedule` (migration 0099) is a recurring question of one private
  thread and cascades from it; it has no project. `agent_turn_schedule` marks
  the turns its runs opened (`due_at`, the report revision they saved,
  `announced`) and outlives a deleted schedule, so the thread still says
  where a turn came from.
- An image `artifact` keeps its bytes in `artifact.data` with `artifact.mime`
  (migration 0019) and an empty `html`; the JSON export carries them as
  `image_data`.
- An `artifact` row is its current version; `artifact.version_*` say who made
  it (user or agent, task, run, time) and `restored_from` marks a restore
  (migration 0027). `store.UpdateArtifact` writes the replaced version to
  `artifact_revision` (key `(artifact_id, version)`, `ON DELETE CASCADE`)
  inside the same transaction whenever the body changes, and bumps `version`
  itself if a caller did not, so no update path can overwrite a body without
  history. It then prunes past 50 revisions or 32 MiB of bodies per artifact,
  newest kept. Metadata-only edits change the current version in place.
  Restore is an ordinary update with `restored_from` set, so history is
  append-only and the search index follows the restored text.
- `artifact` deliberately survives task retention and `DELETE /api/tasks/{id}`
  (both run `store.deleteTaskRows`), and so do issues and their timeline rows
  (`event.issue_id` with no `task_id`). Learnings are deleted with their task;
  memories and skills accepted from them are separate rows and stay.
- `task.bake_off_id` forces the contender's worktree on; `bake_off.task_ids`
  keeps deleted contenders' ids, and the row is deleted with its last
  contender. `kept_task_id` is written once, by a human keep.
- `issue` numbers come from `issue_project.last_number` inside the create
  transaction and are never reused; `task.issue_id` links a task to at most
  one issue, and deleting an issue clears it rather than deleting tasks.
- A `webhook_delivery` names its destination, never its URL; the URL is read
  from configuration at send time. Settled rows are capped (30 days / 1000
  rows), pending rows are never pruned, retention deletes a removed task's
  deliveries, and the log is not exported.
- `push_device` holds a browser's push subscription (endpoint and keys): it
  is a credential to message that device, so the API returns only the push
  service's host, and neither it nor `push_key` (the VAPID private key) nor
  `notification_hold` is exported. Removing a device deletes its holds; a
  device whose push service answers 404/410 is removed. Its `user_id` names
  the account that registered it; `""` is a shared device.
- `notify_pref` (one row per account) and `task_watch` (task, account) are
  each person's notification choices: which tasks reach them, push and tab
  switches, tab events and their own quiet hours, and the tasks they watch.
  Deleting a task drops its watches, deleting a user drops their rows and
  devices, and neither table is exported.
- `notification_read` (account, `""` without accounts; `task:<id>` or
  `bake_off:<id>`; the time of the news that was read) is the notification
  tray's only stored state. The tray itself is computed from what waits now
  (`NotificationsFor`), so an entry cannot outlive its cause. Rows go with their
  task, bake-off or user, and are not exported.
- A `setting_override` row holds one live setting as JSON. Destination URLs
  in it are secrets: never returned by the API, never on the timeline (events
  carry redacted views and `url_changed`), and not exported. The rows are
  instance configuration, so they carry no `project_id`.
- `connection.env`/`headers` and `secret.value` hold sealed blobs, never
  plaintext. A secret's name is unique per project ignoring case, and among
  the shared secrets; a project secret may reuse a shared one's name.
  Deleting a secret closes its open `secret_request` rows as `revoked` and
  keeps them as history; deleting a task deletes its requests; deleting a
  project deletes its secrets, requests and opt-outs and takes it off every
  `connection_project`, `secret_project` and `registry_login_project` list.
  None of these tables is exported.
- Backups use `VACUUM INTO` into a temporary file, drop and recreate the FTS
  tables (`message_fts`, `task_fts`, `library_fts`), VACUUM the copy, then
  store it zstd-compressed (`.db.zst`) with a small JSON header holding the
  schema version and creation time. Older gzip `.db.gz` copies (schema in the
  gzip header) and raw `.db` copies stay readable, restorable, downloadable
  and deletable. Restoring or opening a database whose search tables are
  empty while their base rows exist rebuilds the index from `task`,
  `message`, `skill`, `memory` and `artifact`. `message_fts` reads its text
  from `message` (an external-content index, migration 0077, kept in step by
  triggers on `message`), so the database holds one copy of each message;
  until 0077 it held two, about a third of the file.
  Export is JSON. A backup carries sealed values that open only with the same
  `secrets.key` (and, when it is locked, the operator token).
- Scheduled backups run daily at `[storage] backup_time` local (default
  `03:00`) on a separate read-only connection so the store's single
  connection stays free: a daily copy and, on the first run of each ISO week,
  a weekly copy, pruned to `daily_backups` (7) and `weekly_backups` (4); a
  server started after the time catches today's run up once. `backup_time = ""`
  or both counts 0 turns the schedule off. Manual backups are pruned to the
  newest `[storage] manual_backups` (5; 0 keeps all) after each new one;
  before-restore copies are kept until deleted. Settings → Data shows the
  schedule, next run and kinds.
- Upgrades: `store.OpenContext` copies an existing database into the backup
  directory before it applies a pending migration (compressed, the newest
  `[storage] migration_backups` (1) copies are kept), and refuses a database
  that records a migration the build does not embed, naming the copy taken
  before that upgrade. `delta-agent restore` swaps a backup in with the server
  stopped: it holds the database lock, copies the replaced database aside
  (compressed unless it is unreadable), refuses while runs are live that the
  backup lacks (reconcile would close their workspaces), removes the old
  write-ahead log and renames the checked copy into place, decompressing a
  compressed copy and rebuilding an omitted search index. Offline compaction
  runs beside it with the server stopped: `delta-agent db compact` holds the
  database lock, `VACUUM INTO`s a copy, checks SQLite and FTS5 integrity,
  keeps the replaced file as `<db>.pre-compact` until the next start opens the
  compacted database, and swaps the copy in. There is no HTTP restore or
  compaction; Settings → Data lists, downloads, deletes and takes backups, and
  shows the live database's free pages and the compact command.

## Frontend

Single-page React app, no SSR, served from `internal/api/dist`:

- `web/src/App.tsx` holds the shell, global shortcuts and the client-side route
  table. Routes: `/`, `/agent`, `/agent/:id`, `/work`, `/tasks`,
  `/tasks/:id`, `/automations`, `/library`, `/artifacts`, `/artifacts/:id`,
  `/settings`, `/settings/archived-agents`.
  Retired addresses forward (`movedPath` in `lib/namedAgents.ts`: `/agents`,
  `/settings/named-agents` and an agent's own page open Agent mode with the
  notice that says where the agents went).
- `lib/project.tsx` owns the selected project; task and
  artifact lists are project-scoped.
- `components/FilesPane.tsx` is the right-hand file tree (closed by default,
  toggled from the top bar or `F`). It docks as a third shell column from
  1360px and floats as a sheet below that; folders load lazily per level.
- `hooks/useEventStream.ts` opens SSE and pushes every frame to the event hub
  in `lib/serverEvents.tsx` without touching React state per frame (only the
  connection status is state). `hooks/useEventRefresh.ts` filters frames by
  event type and task id (`lib/eventRouting.ts`), debounces a burst (250 ms
  quiet, at most 1 s while events keep coming) and gives pages a nonce to pass
  to `useApi`, which also polls when the stream is down. `message.appended`
  only reaches the open task's conversation; `task.*`/`run.*` reach the task,
  dashboard counts and lists; `issue.*` the issue lists; `resync` reaches
  every read. Code that must see every event (task notifications, the
  conversation) subscribes through `useServerEvents`.
- `useApi` keeps the previous object when a response is deeply equal
  (`lib/sameResponse.ts`, ignoring the top-level `generated_at` stamp), so
  unchanged refetches do not re-render.
- The shell reads `/api/dashboard` once for the rail's badges, the Dashboard
  page and a task's plain-text prompt; `useApi`'s `scope` (the project id)
  drops the previous project's dashboard on a switch.
- `lib/api.ts` mirrors `docs/contracts/api.md`; it also implements
  `?mock=1` / `npm run dev:mock` against `lib/mock.ts` fixtures.
- Controls come from Astryx (`@astryxdesign/core`), themed by the `signal-box`
  theme that mirrors `styles/tokens.css`; layouts are plain CSS per page.
  `lib/astryx.tsx` is the root provider. No runtime CDN.
- `DESIGN.md` defines the "signal box" visual language: colour only means
  state, the board is glanceable, keyboard operation is required.
- Text comes from `i18n/messages/en.json` (or a translation) through `t()`.
  Text the server words for a person arrives as its English plus a
  `<field>_msg` code; `serverText()` words the code from the same catalogue
  and falls back to the English, so an older or newer server still reads.
  Help's glossary is `docs/glossary.md` with the locale's
  `i18n/glossary/<tag>.md` laid over it ([guides/translations.md](guides/translations.md)).

## Security model

- Localhost by default, with sign-in on by default: a single shared operator
  token, user accounts with roles (viewer, operator, admin), or both.
  `[server] auth = "off"` is the opt-out, for loopback only.
- The operator token's sign-ins are in
  `internal/orchestrator/operator_token.go`. A start that should ask for a
  sign-in and has no token (`ServerConfig.NeedsToken`) makes one before the
  orchestrator exists (`FirstSignIn`): `token_sha256` in config.toml, and a
  `first_link` row in `operator_session`. The printed link holds a one-time
  code, because server.log keeps it and agents can read that. A start from a
  terminal on a desktop also opens the link (`open_browser.go`): the code is then
  in the opener's arguments until the browser uses it, so never over SSH, where
  other people may share the machine. Redeeming it
  gives the browser a session and the person the token; while the row is
  unused nobody has the token, so the next start makes another. Session and
  link rows are keyed by hash and carry the token sealed under themselves,
  which is how a browser's next request opens the secrets key after a restart
  while the database alone opens nothing. `delta-agent token url` and `delta-agent
  pause` sign in without the token: they leave a file named by the code's hash
  in `<data dir>/sign-in/` and the server moves it into the store when the code
  arrives (`operator_token_mint.go`), so they neither trip the outside-write
  watch nor migrate a running server's database. `RotateOperatorToken` replaces
  the token live: config.toml first, then the open key (`WrapToken`/`Relock`),
  put back if that fails, then the running configuration and the API's hash.
  It is refused while the key is locked. An install that ran without a token
  before the `auth` key existed stays open, with a warning.
- Accounts live
  in `app_user`, with sessions (`user_session`, 30 days) and personal API
  tokens (`user_token`) stored only as SHA-256; passwords as
  PBKDF2-HMAC-SHA512 at 210,000 iterations. Sign-in failures are limited per
  username (five in 15 minutes) and at most four password checks run at once;
  starting a passkey or single sign-on ceremony is limited per client address
  (ten a minute of each).
  The orchestrator caches a resolved credential for 10 s and the account
  count for 3 s (`userCache`), and drops both on any change made through the
  server; a change made with `delta-agent user` while the server runs takes
  effect within those windows. The accounts as notifications and Waiting on
  me see them age by the same 10 s (`freshNotifyPeople`). The last enabled
  admin cannot be removed. The role is a separation of duties, not
  isolation: an operator's agents run as the server's OS user, so the
  boundary that holds is viewer against operator. Every admin route is also
  a human gate, so an operator cannot reach it through an agent's run token.
  Project membership (`project_member`) narrows an operator or
  viewer to some projects, each with a role no higher than their own: lists,
  search, Waiting on me and notifications hold only those, and anything else
  is refused in the guard. For a viewer it holds; for an operator it
  separates duties like the roles do. The file pane keeps secret-looking
  files (`projectfs.SecretLooking`) from anyone below operator in the
  project. A run token is narrowed the same way to its own task's project,
  or an operator limited to one project could read the others
  through an agent started there. Body references to rows and checkout
  folders stay in that project too: another project's row, or an
  unfiled legacy row, is `400 invalid_input` for every caller, and a limited
  caller may name only the project's folder or its worktrees as `repo_path`
  (a follow-up or subtask also its parent's folder).
  What an agent still reads outside it is
  the `scopeNone` routes: agents and models, settings, plan limits, health,
  the names of connections and runners, the SSE stream's ids.
- Passkeys and single sign-on end in the same session cookie.
  A passkey's relying party is the host name of the page's origin
  (`internal/webauthn`, stdlib only): no IP address, https except for
  localhost; challenges live 5 minutes in memory and are taken once. A
  passwordless sign-in needs user verification. Once an account has a
  passkey its password must be followed by one for the same RP ID; when
  none is (`passkey_elsewhere`) the password is refused, because every
  loopback name passes the host check and a remote caller could otherwise
  pick a `Host` without passkeys. Single sign-on is OIDC's code flow with
  PKCE, state and nonce (`internal/oidc`), bound to the starting browser by
  an HttpOnly `SameSite=Lax` cookie holding a value whose SHA-256 the flow
  keeps; the redirect target is a local path only (`CleanNext`). An identity
  links by issuer and subject, or by an email the provider marks verified;
  allowed domains and groups are checked at every sign-in. The client
  secret is sealed with the secrets key, so it is unusable while the key is
  locked; an admin's passkey that holds a key slot opens it. `[auth] require = "strong"` refuses a password alone; a password
  an admin or `delta-agent user` set is a 24 h recovery window past it and past
  the account's passkeys, which is why a person changing their own password
  closes the window. Accounts keep at least one way in (`ErrLastSignIn`).
- Agents reach the API with a token of their own: every run gets
  `DELTA_AGENT_URL`, `DELTA_AGENT_PROJECT_ID`, `DELTA_AGENT_TASK_ID` and
  `DELTA_AGENT_TOKEN`, a random task-scoped token whose hash sits on the run row
  and which dies with the run. The API refuses it the human gates (done,
  rubric sign-offs, dialog answers, terminal resizes, merge, pull requests,
  subtask handback, check definitions, learnings, secret decisions, secret
  and connection writes, opt-outs, settings, admin) with `403 human_gate`,
  limits the task-scoped secret routes to its own task, and everything else
  to its task's project (`limitProjects`). The guard puts
  the caller on the request context and handlers pass it to the
  orchestrator's `…As` methods
  (`orchestrator.Caller`), which refuse the body- and ownership-dependent
  gates with `ErrHumanGate`: closing, reopening or un-triaging an issue,
  starting a closed, triage or deferred issue, creating or linking a task (or a
  bake-off) under a triage or deferred issue, stopping/retrying/deleting/messaging its
  own task, stopping/retrying/deleting a task whose `created_by_task_id`
  is not its task, and writing skill or memory text that later tasks read
  unasked, or a change or delete of a template, while
  anything the project configures runs above the agent's own permission
  mode (`orchestrator/library_gate.go`). Tasks an agent creates, bake-off contenders included,
  carry its task as `created_by_task_id`. The agent is still the same OS
  user: with a plaintext `[server] token` it could read the operator token
  from config.toml, so use `token_sha256` instead. It can still open the
  database directly, so for non-secret data this stops a confused or
  prompt-injected agent, not a hostile one.
- Connection and secret values are write-only and sealed at rest. With
  `token_sha256` the key file is locked with the operator token, which is
  nowhere on disk, and the open key lives only in the non-dumpable server
  process, so an agent that reads the whole data directory still cannot open
  a value; it can only ask the API, which applies consent. Without
  `token_sha256` the key (or the token that opens it) is readable next to the
  database, so sealing protects backups and copies of the database only. An
  agent that can become root (docker group, sudo, WSL interop) defeats both;
  `[agent_user]` runs agents as a separate account that holds none of those
  (next bullet). Values reach an agent
  only through its launch configuration (owner-only files, the workspace
  environment) or the task-scoped secret read, never argv. An agent that
  prints one has it masked before it is stored or sent (`redact.go`): exact
  matches of the project's opened secret and connection values (also
  HTML- and JSON-escaped) become `[secret NAME]` / `[connection NAME]`, and
  text shaped like a well-known credential (`redact_shapes.go`: vendor
  prefixes such as `sk-`, `ghp_`, `xoxb-`, `AKIA`, private-key blocks,
  `Authorization` headers, URL passwords and query keys, `*_TOKEN=` style
  assignments with a mixed value) becomes `[token KIND]`, `[token]`,
  `[password]` or `[private key]`. The masked paths are the tailer and
  transcript recovery, the human's stored copy of a chat message, artifact
  HTML/title/description (agent blocks, files and API writes), issue
  title/description and comments (every writer), the issue fix note,
  memories, check output, dialog answers on the timeline, webhook payloads
  and the tracker client in both directions (`issue_tracker_mask.go`), plus
  the terminal view on read. While the key is locked such writes wait or
  answer `secrets_locked` (`maskerForWrite`). `delta-agent secrets scrub`
  (`redact_backfill.go`, `store/scrub.go`) rewrites older rows in place,
  only those still as it read them. It deletes their search rows with FTS5's
  `secure-delete` on for that transaction only, so the replaced terms leave
  the index pages that hold them without merging the index, and a page of
  searched rows is rewritten in bounded pieces (`scrubChunk`). Retention and
  task deletion keep FTS5's delete markers: a secure delete costs ten to
  twenty times as much. Saving a secret or connection value, or widening
  where one reaches, queues the same pass for the projects it now reaches
  (`scrub_auto.go`): `serve` runs it in the background, filtering pages by
  project over a bounded rowid window and pausing after each page read and
  rewrite for at least as long as it held the store's one connection so it
  stays shared. The queue is in memory; a restart drops an unfinished pass.
  Encoded or partial values, and credentials of an unknown shape, are not
  caught.
  Approving,
  denying and revoking secret requests and writing secrets or connections
  are human gates the server enforces against a run token.
- **Task memory without systemd** (`orchestrator/taskcgroup.go`).
  Where no systemd user manager runs, `taskBoundOn` probes the machine: when
  the cgroup above the server's own holds a `tasks` folder with the memory
  controller on and both are the server's to write (Delta Agent's image, whose
  entrypoint, started as root or with a cgroup the engine hands to uid 1000,
  moves everything into `platform/server` and gives `platform/tasks` to the
  `delta-agent` user before it drops to that user with `setpriv`), the run
  wrapper makes `delta-agent-task-<task>-<run>.scope` there with the
  `[task_scope]` limits in bytes, starts the keeper outside it, moves itself
  in and execs the agent; the keeper starts in a session of its own
  (`setsid`), so the pane's hangup and its SIGTERM and SIGKILL never reach
  it, ranks the cgroup's processes as under systemd and removes the cgroup
  once it is empty (retrying a few seconds while an ended process is not
  yet reaped). A keeper that finds itself in the cgroup it watches, or finds
  only itself and its children there, exits instead of holding the scope
  open; wrappers detect a nested call without external commands so a
  stripped PATH still runs the agent in the existing cgroup. A check gets
  `delta-agent-check-…` beside it, removed by `checkrun` after the check. A cgroup that cannot be made or joined is
  removed and the run is only ranked. Elsewhere on Linux the keeper ranks
  the wrapper's descendants by parent pid (`tree`). `sweepTaskCgroupsOn`
  removes empty `delta-agent-task-`/`delta-agent-check-` cgroups older than a
  minute at boot and daily. Like the systemd scope this bounds runaway
  builds, not a hostile agent: the agent runs as the server's user, which
  owns the tasks folder, and could change its own cgroup's limits, as under
  systemd it could start a scope of its own.
- **Agent user** (`orchestrator/agentuser.go`, `taskscope.go`). With
  `[agent_user] name` set, the run wrapper is written for every run (with or
  without a systemd scope) and ends in `sudo -n -u <agent> -H
  --preserve-env=<names> -- /bin/sh -lc 'exec "$0" "$@"' <binary>`; the names
  come from `DELTA_AGENT_AGENT_ENV` (the run env's keys) and the pane's
  `HERDR_*`. The scope, when on, still wraps sudo, so the agent's processes
  stay in the task's cgroup. The scope's OOM rank keeper (`.oomwatch`)
  runs as the agent too, because the server's user cannot write the
  `oom_score_adj` of the agent's processes: the wrapper starts it before
  systemd-run, outside the scope, as `sudo -n -u <agent> -- /bin/sh -s
  <wrapper pid> <unit> <adj>` with the script on stdin (the agent cannot read
  the data dir), and without the run's environment. The wrapper's pid becomes
  sudo, which stays in the scope as the agent's root-owned parent; the keeper
  treats the first process below it that runs as its own user (sudo's child)
  as the agent, keeps it at 0 and raises the rest to `oom_score_adjust`,
  except the agent's direct children that run its own executable
  (`opencode serve`), which keep 0. Being the agent's own account, the agent can kill it, which only
  costs the agent its lower rank. Before the agent starts `prepareAgentAccess`
  gives the account `rwX` plus default ACLs (for it and the server's uid) on
  the workspace and the git common dir, recursively once, and `--x` on every
  ancestor the server owns. The ACL mask still takes the group bits of the
  mode a tool asks for, so a folder the agent makes with 0755 leaves the
  server `r-x`; before a worktree cleanup (`CleanupTask`, `CleanupBranch`)
  `reclaimAgentWorktree` therefore runs `find <tree> -user <agent> -type d
  -exec setfacl -m u:<server uid>:rwx` as the agent on the checkout and the
  worktree's private git dir (skipping a tree whose root has no entry for the
  agent), and a failure there is reported with a removal that fails. The
  server reads the agent's transcripts, Claude config and OpenCode database
  through `home_view`, a bindfs mount of the agent's home presented as the
  server's user; MCP config files are written
  there and handed over as agent-side paths, and `opencode api` runs through
  the same sudo rule. Every failure (account missing, no ACL tools, view not
  mounted, pane shell unknown) fails the start, and so does a workspace or git
  dir that contains the data dir, the database or the secrets key
  (`refuseStateExposure`): the recursive grant would hand the agent all three.
  Project checks run as the account too (`checkagent.go`): a check's
  command is a Makefile or package script the agent may have written, started
  unattended on every settle into review, so as the server's user it would
  undo the isolation. `agentCheckProcess` gives the check's directory the
  run's grant (`grantAgentWorkspace`, without the home view), then starts
  `sudo -n -u <agent> -H --preserve-env=<agentKeepEnv> -- /bin/sh -lc 'cd
  "$1" && exec /bin/sh -c "$2"' platform-check <dir> <command>` from `/`,
  with sudo's own environment cut to `agentKeepEnv` and `PATH`
  (`agentCheckEnv`: no `DELTA_AGENT_TOKEN`, connection values or server
  variables), in a session of its own (`Setsid`, `checkProcess.session`): no
  controlling terminal, so the check cannot open the server's terminal
  through `/dev/tty` for TIOCSTI, and a sudoers `use_pty` finds no terminal
  and runs it without a pty. The same line with the command `:` runs first as a probe, so a
  refusing rule, a missing account or a directory the account cannot enter
  fails the check as `error` with sudo's or the shell's message, never as the
  command's exit status and never run as the server's user. The server
  cannot signal the account's processes, and sudo, which without a pty keeps
  the command in its own process group (the session's),
  relays SIGTERM to the command's pid only and SIGKILL not at all. So
  `agentCheckStop` reads `/proc` and runs `kill -s TERM|KILL` as the agent
  (`sudo -n -u <agent> -- /bin/sh -c …`) on sudo's group and the group of
  every process below sudo (a `setsid` child's included), plus those of the
  processes an earlier pass found that still run with the same start time;
  after a normal exit only what is left of sudo's group. Every group found
  is the check's: a process joins a group only in its own session. A process that
  leaves both the tree and the group before a stop is not found, as on the
  host; it holds only the agent's rights. With task scopes on, sudo runs
  inside the check's systemd scope (`checkscope.go`, see Project checks),
  and its `cgroup.kill`, written by the server's user that owns the
  cgroup, does the SIGKILL and the cleanup after an exit instead of the
  KILL pass: it reaches such a process too, and the agent's processes
  cannot leave the scope, since moving out needs write access to a
  cgroup the agent does not own. The TERM pass still runs through sudo.
  The stop is `checkrun.AgentStop` and the scope's kill `checkrun`'s
  `scope.go`, so a runner stops its own agent-user checks the same way
  (`runnerAgentCheck`: the grant and the probe go through the
  runner's machine operations and its checks call).
  `config.SecureStateDir`
  removes group/other access from the data dir and its top-level entries at
  serve start (a directory keeps group `x`: the ACL mask of the traverse
  grant). `delta-agent doctor` probes the agent account with `test -r/-w` as
  that account (`doctor_isolation.go`) and warns when sudo would put it on a
  pty of its own (`doctor_sudopty.go`): herdr detects an agent, and its exit,
  from the pane's foreground process group, which then holds only `sudo`.
  The sudoers rule therefore carries `Defaults>agent !use_pty`. Setup is
  `delta-agent agent-user setup`: the binary reads the configuration as the
  operator and hands the embedded `scripts/agent-user-setup.sh` to root
  through sudo, so root never runs the binary.
- **Container isolation** (`internal/container`, `orchestrator/container.go`).
  With `[container] enabled = true` (exclusive with `[agent_user]`),
  `prepareRunScope` writes a container wrapper instead of the task-scope one:
  no systemd scope, the wrapper `exec`s `<engine> run --rm --init -it` through
  `task-scope/<task>/bin/.container/<agent>`, a link to the engine named after
  the agent, because herdr and the host recognise an agent by the pane's
  foreground process name (`docker` otherwise; verified with herdr 0.9.5,
  where a plain `docker run` was never detected). `container.Find` takes
  podman, else docker, and treats Podman's `docker` shim as podman (the shim
  would exec a process named podman). Mounts are the workspace and the git
  common dir read/write at their own paths, that dir's `hooks` (created first)
  and `config` read-only (a first line only: `internal/gitguard` trusts neither,
  as the mount of `config` drops off when the host's git replaces the file), and the
  container home (`[container] home`) at its own path as `$HOME`;
  `refuseStateExposure` refuses a tree holding the data dir, database or key.
  Every path inside the container is the host path, so `config.AgentReadHome`
  (the transcript registry, `claudeReadConfigDir`, connections, slash skills,
  recovery) reads the container home as it reads the agent user's view. A
  sandboxed task never has that home: it has one of its own, or its agent's
  (`docs/runtime-model.md`, Sandbox recipe). The
  wrapper turns `DELTA_AGENT_AGENT_ENV` into `--env NAME` options at run time;
  values never reach argv. A rootful Docker runs `--user uid:gid` with a
  generated `passwd`/`group` mounted (Node's `os.userInfo()` throws without an
  entry), Podman `--userns keep-id --security-opt label=disable`, a rootless
  Docker as its root. A container of a layered project image runs as the
  bare uid instead (`Spec.AgentGroups` from `ImagePlan.AgentGroups`: Docker
  `--user uid`, Podman `--userns keep-id --user uid`), because both engines
  read supplementary groups from the image's files only when `--user` names
  no group; on a rootful Docker it mounts no generated
  `passwd`/`group`, whose numbers would hide the image's group names, since
  the layer's own entry names the uid with the container home as its home.
  Every container gets `--cap-drop ALL`,
  `no-new-privileges`, `[task_scope]`'s memory limits and
  `CLAUDE_CODE_TMPDIR=/var/tmp` (a mount below `/tmp/claude-<uid>` makes the
  engine create that folder root-owned, and Claude refuses it). The image is
  the task's project's (`containerPlan` → `container.ResolveImage`):
  `project.container_image_source` `auto` takes the repository's
  `.devcontainer/devcontainer.json` (its `image`, its Dockerfile built from
  a private copy of the context, or its Docker Compose service's image or
  build, `compose.go`, read with a YAML parser and no host interpolation,
  nothing of the other services or the service's run options), with its
  `features` installed in a stage between that base and the agent layer,
  `image` the project's `container_image`, both with the agent
  layer added (Node and the CLIs copied from the built-in image into
  `/opt/delta-agent`, launchers first on `PATH`, git/bubblewrap/socat
  added when missing, and for a non-root operator the agent's user,
  `agent_users.go`), tagged `delta-agent-project:<hash of the layer's
  Dockerfile>`. The agent's user: features install for
  `_REMOTE_USER` and share their folders through a group of their own (the
  Go feature's `/go` is `root:golang` 2775) or only through that user's uid
  (its home, or a feature folder at 755), so a stage of the built-in image
  rewrites copies of the project image's `/etc/passwd` and `/etc/group` with
  awk (`usersProgramLines`) and the last stage copies them back: the
  operator's uid first in `passwd` with the operator's gid and the container
  home as its home (`ImageRequest.Home`, so in the tag), renumbering the
  image's user to those ids when it has another uid (its name and shell
  stay, its old primary group becomes supplementary), and a member of every
  group the image's user (`DELTA_AGENT_REMOTE_USER`, a build argument
  `EnsureImage` takes from `imageUsers`, as the features stage does) is in,
  that user's primary group and the uid's former one included, root added
  to the same groups for a rootless Docker. The old uid is written beside
  the files (`out/renumber`); before the final copy a `RUN` runs the
  built-in image's Node (`agentChownJS`, staying on the root filesystem,
  never following symlinks) to chown the files it owned to the agent's uid
  in the container (`ImageRequest.AgentRoot` for a rootless Docker, whose
  agent is its root, so 0; else the operator's uid). The agent's name is
  removed from every member list and put back only into groups whose id is
  a plain number in 1..2^32-2, so no line an engine reads as gid 0 lists it,
  and no tool of the project image runs after the copy. The definition
  decides which groups its user is in, nothing about the run's options or
  the agent's primary group; `default`, no definition, or one Delta Agent cannot build (a
  compose service that `extends` another) gives the default image. A
  definition that cannot be used fails the start. Before the workspace
  exists `ensureContainerImage` makes it (`container.EnsureImage`): the
  built-in image (`delta-agent:<Dockerfile hash>`,
  `internal/container/agent.Dockerfile`) is built, a configured one pulled,
  a project image built on the built-in one, its base pulled or built, its
  features stage built, once for concurrent starts; a project image whose
  `dev.platform.agents` label is not the built-in image's current id is
  `outdated` and its layer rebuilt. The build context copy
  (`buildcontext.go`) holds the files git lists, read and written through an
  `os.Root` on each side so neither a definition nor a planted symlink can
  bring a file from outside the project into an image, and refuses a context
  holding the data dir or database (`statePaths`). The base tag hashes that
  context too (`contexthash.go`: `git ls-files -s` plus the modified and
  untracked files hashed as git blobs; path, size and mtime outside git), so
  a changed file rebuilds at the next start. Features (`features.go`,
  `feature_fetch.go`, `feature_stage.go`) are downloaded by the server, never
  run on it: OCI references through the registry's anonymous token or, when
  a registry login reaches the project (`registry_logins.go`,
  `registryLoginsFor`), with that login answering the registry's own
  challenge only (Basic to the https token service it names, or to the
  registry; never to another host or a redirected blob, a failed lookup
  falls back to anonymous), https
  tarballs, `./` folders through an `os.Root`; https only, loopback,
  link-local and unspecified addresses refused at dial time (a configured
  proxy excepted); manifest and layer checked against their sha256 digests
  and the `devcontainer-lock.json` pins; `dependsOn` fetched too. The engine
  then builds `delta-agent-project-features:<hash of base, features,
  options, pins, users>` from a private folder laid out as the Dev Containers
  CLI does (`devcontainer-features-install.sh`, the options env file,
  `_REMOTE_USER`/`_CONTAINER_USER`), installing in `dependsOn`/`installsAfter`
  order with each feature's `containerEnv` set before its install, and labels
  it `dev.platform.features` with each feature's version and digest and what
  it asked for (privileged, mounts, entrypoint, lifecycle commands) that task
  containers do not give.
  Base images are pulled before anything is built on them (`image_pull.go`):
  a named, devcontainer or Compose image when missing (or with
  `--pull`), never by the layer's own `FROM`, and a Dockerfile's `FROM` and
  `COPY --from` images (`dockerfile_images.go`: global `ARG`s and build
  arguments put in, stages, heredocs and the escape directive read, a
  reference still holding a variable left to the build) when their registry
  has a stored login. Such a pull goes through the engine with the login
  (Docker: `POST /images/create` on the socket `docker context inspect`
  names, `X-Registry-Auth`; Podman: `pull --authfile`); with `--pull` the
  build's other bases are pulled first too and the build runs without
  `--pull`. Every pull and the Dockerfile build scan the engine's output for
  a registry's refusal and add which registry wants a login, the Settings
  page, and `docker login <registry>`/`podman login <registry>` as the
  server's user (or that the stored login was refused, or why it could not
  be used).
  Checks use the task's project image too. `opencode api` and the codex
  `--no-daemon` probe run in one-shot containers of the default image
  (`runInContainer`); a project image carries the same CLIs.
  An agent that runs its commands in its own bubblewrap sandbox
  (`cliSandboxed`: Claude in Sandboxed, Codex in every mode but Full auto)
  gets a container that lets bubblewrap create namespaces: the seccomp
  profile `internal/container/sandbox-seccomp.json` (everything allowed but
  the syscalls the engines' defaults refuse an unprivileged container without
  needing a capability: key ring, BPF, perf, userfaultfd, io_uring, file
  handles…) and an unmasked `/proc` (Docker `systempaths=unconfined`, Podman
  `unmask=ALL`), still with no capabilities. Before the agent is typed,
  `ensureContainerSandbox` runs a probe container with the same options
  (`bwrap` with Claude's namespaces and `/proc`, or `codex sandbox -- true`)
  and fails the start with bubblewrap's reason otherwise; a pass is cached
  for five minutes per engine, image and agent.
  Without containers a sandboxed run is a bubblewrap box instead
  (`sandbox_bwrap.go`, `docs/runtime-model.md`, Sandbox recipe): the wrapper of
  a task scope around `delta-agent sandbox-exec`, `bwrap` and the agent, with
  the gateway's socket mounted and a relay inside.
  Containers are named `delta-agent-<run id>` and labelled
  `dev.platform.instance=<data dir hash>`; a pane hangup ends an agent that
  exits on SIGHUP, and `sweepContainers` (on its own goroutine each sweep
  tick) removes this instance's containers whose run has ended or is gone.
  Project checks run in containers too (`checkcontainer.go`; those of a run
  with a sandbox recipe differ, `sandbox_check.go` and `docs/runtime-model.md`,
  Checks of a run with a recipe): a
  check's command is a Makefile or package script the agent may have written,
  started unattended on every settle into review, so on the host it would undo
  the isolation. `containerCheckProcess` builds the task's one-shot spec
  (`oneShotSpec`, shared with `runContainerOnce`: the check's directory and
  git dir as `containerMounts` gives them, the container home as `$HOME`, the
  network and user mapping) plus `[task_scope]` limits, `cpus` and
  `containerEnv()` by name, with no terminal, and runs `<engine> run --rm
  --init --name delta-agent-check-<check run id> <image> /bin/sh -c <command>`
  as the check's process (the client's environment is `checkEnv()`, without
  `DELTA_AGENT_TOKEN`). The client proxies SIGTERM into the container; killing
  it does not stop the container, so the check removes its container by name
  once the client has ended, and the sweep removes any
  `delta-agent-check-*` container that is not in this process's live set
  (`containerState.checks`). Any failure to prepare the container (engine,
  mounts, state exposure, image) fails the check as `error`. A runner's
  task's check gets the same container on its runner (`runnerContainerCheck`):
  the runner builds the options from its own engine
  and checkout (`checkContainer`, sharing `oneShotSpec` with `container/run`)
  and removes the container once the client has ended; the server tracks
  the name as live during the call, and the runner sweep removes any other
  `delta-agent-check-*` container there.
  Any failure fails the start, including an unknown pane shell.
  **Networks and the run gateway** (`container_gateway.go`). The
  engine network follows `[container] network`: `full` is the engine's
  default, `host` shares the host's, `allowlist` is `--network none`. On
  `full` and `allowlist` every run gets a gateway: an
  `egress.Gateway` HTTP server on `<gateway root>/<run id>/gw.sock`, where the
  root is `<data dir>/container/gw` or, when a socket path there would pass
  103 bytes, `$XDG_RUNTIME_DIR/platform-gw/<instance>`. The folder (never
  the socket alone, whose inode a restarted server replaces) is mounted
  read-only at `/run/platform`, and the container's command becomes
  `/bin/sh -c '<relay>; exec "$0" "$@"' <agent> …`: socat listens on the
  container's `127.0.0.1:28789` and forwards each connection to the socket.
  `DELTA_AGENT_URL` is that address. That is the socket transport; an engine
  that runs containers in a VM (Docker Desktop, a Podman machine; off Linux
  always, on Linux when `docker info`'s kernel is not this machine's,
  `Runtime.VM`), which a mounted Unix socket does not cross, takes the relay
  transport (`container.Transport`): the gateway listens on
  `127.0.0.1:<port>` (`egress.ListenTCP`; the port is kept in the folder's
  `port` file, whose presence marks the transport, and listened on again
  after a restart), and `ensureGatewayRelay` starts a relay container
  `platform-gw-<run id>` (`container.RelayArgs`: detached, the instance
  image's socat as the container's root without capabilities, `UNIX-LISTEN` on
  `gw.sock` mode 666 in a volume of the same name, `TCP:` to
  `host.docker.internal` or `host.containers.internal`, or `127.0.0.1` on
  the host network when forced on Linux with `DELTA_AGENT_CONTAINER_GATEWAY`).
  The task's container mounts that volume read-only at `/run/platform`
  instead of the folder and is otherwise unchanged, so on `allowlist` it
  keeps `--network none`. `sweepContainers` removes the relay containers and
  volumes of ended runs (and the shared one once `allowlist` is off) and
  starts a live run's relay again when it is gone or forwards to an older
  port (`sweepGatewayRelays`, `sweepGatewayVolumes`). Since such an engine
  forwards to this machine's loopback, a `full` container there reaches
  Delta Agent's main listener, as it does under any engine when `[server]
  addr` is not a loopback address: `refuseOpenListener` refuses the
  container (agent, check or one-shot) while that listener takes no token.
  An origin-form request is the API, served
  by `api.Server.ContainerHandler(taskID)` (set through `SetContainerAPI`
  at serve start): it drops the operator's token and cookie, takes only a
  live run token of that task (`/api/health` alone without one) and then
  runs the normal guard, so the caller is the agent with its gates. On
  `allowlist` the gateway is also the container's only way out: `HTTP(S)_
  PROXY`, `ALL_PROXY` and `NO_PROXY` (both cases), `NODE_USE_ENV_PROXY=1`
  and `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` are set, and a CONNECT or
  absolute-form `http://` request reaches a host only when the policy allows
  it (the run's agent's model API hosts, `egress.AgentHosts`, plus
  `[container] allow`; port 80/443 unless an entry names one). The gateway
  resolves the name itself and dials a vetted address, never a loopback,
  unspecified, link-local, multicast or this machine's own interface
  address, so neither DNS rebinding nor an allowed name can reach Delta Agent's
  main listener or cloud metadata. A refusal answers 403 with
  `X-Platform-Egress: blocked`, and each distinct host:port (at most 20 per
  run) is recorded as `container.egress_blocked` and a status line in the
  conversation. One-shot containers (checks, probes, `opencode api`) on
  `allowlist` share one proxy-only gateway (`shared`, policy: every
  configured agent's hosts plus `allow`). Before the agent is typed,
  `ensureContainerGateway` starts the run's relay container when it has one
  and runs `container.GatewayProbe` in a container like the run's (socat
  present, an HTTP request on the socket answered; cached five minutes per
  engine, image and mode on the socket transport, every start on the relay
  transport): a failure fails an allowlist start and on `full` only notes
  `container.api_unavailable`. The gateway's mode is written to
  its folder; `sweepContainerGateways` (at `SetContainerAPI` and every sweep
  tick) reopens the gateway of every live run that has a folder but no
  listener (agents outlive server restarts) and removes the folder of an
  ended or unknown run; `Close` stops the listeners and keeps the folders.
  On `allowlist` the context gets a `## Network` section naming what the
  agent reaches. A runner's container run gets the same gateway
  from the runner (`internal/runner/container.go`), which forwards `/api/`
  to the server with the run's token only, on the same two transports:
  on a VM engine the runner's gateway listens on its loopback
  and the runner starts the run's relay container during the gateway
  probe (every run probed), keeps it running in the gateway call the
  server's sweep makes for each live run, and removes it and its volume
  after the run's container when the sweep removes the gateway (its folder
  stays until the volume is gone, so the next sweep asks again). The
  server's sweep never takes a `platform-gw-` name for a run container,
  and counts a relay present by its name, since a runner sharing the
  engine has a shared relay of its own (`platform-gw-shared-<runner
  instance>`). The policy carries `OpenListener`, with which the runner
  refuses a `full` container on a VM engine as `refuseOpenListener` does
  here. A runner gateway's refusals go on the runner's event stream
  (`/v1/events`, feature `events-1`, `internal/runner/events.go`), which
  `runnerEventStream` (`runner_events.go`) reads for each connection and
  records through `noteRunnerEgressBlocked` for that runner's own runs; the
  sweep's gateway call collects whatever no stream carried, from the same
  queue, so none is recorded twice.
  `delta-agent doctor` checks the engine, image, sign-ins, the agent-name trick
  (`/proc/<pid>/comm`, Linux), runs the isolation probe inside a container,
  the bubblewrap probe in a sandbox container (`doctor_container.go`) and
  the gateway probe (`doctor_gateway.go`: a gateway in the doctor process
  with a stand-in API, behind a relay container and volume on the relay
  transport, probed from a container on the configured network
  for the API with and without a run token and, on `allowlist`, an allowed
  host, a host off the list, this machine's loopback, a direct connection
  and DNS); `delta-agent container build|login|shell` prepares the image and
  the home.
- **Outside database writes** (`orchestrator/dbwatch.go`). Without
  `[agent_user]` an agent runs as the server's user and can open
  `delta-agent.db` itself, changing rows (a task marked done, a triage issue
  accepted, a setting) without the API's run-token gates. The server cannot
  refuse a write from a process with its own rights; it detects one. Every
  10 s it reads `PRAGMA data_version` on the store's single connection, which
  moves only for commits by other connections. A change is logged as a
  warning, counted in `/api/health` (`db.external_writes`) and the dashboard
  (`external_db_writes`, shown as a banner), and published as `resync` so
  clients refetch. Delta Agent's own CLI writes (`doctor --fix-usage`,
  `secrets scrub`) count as well. `[agent_user]` closes the hole: the
  database is owner-only and the agent account cannot open it.
- Host/origin/path guards close rebinding, CSRF and path-confusion classes.
- Live settings (`PATCH /api/settings`, `POST /api/settings/reset`) sit behind
  the normal token; trigger secrets only open `POST /api/triggers/{id}/fire`.
  They are an operator surface: a run token gets `403 human_gate`.
- Agent names and workspace labels are generated and validated; user text
  goes through `agent.prompt`, never a shell.
- Artifact HTML is untrusted: sandboxed iframe and a sandbox CSP on
  `/api/artifacts/{id}/raw` and on each version's `…/revisions/{version}/raw`.
  An image artifact is served there as its sniffed type with `nosniff` and
  `default-src 'none'; sandbox`. A version diff is JSON lines the UI renders
  as escaped text, never as HTML.
- The file pane reads project files only through `os.Root` opened on the
  project path: `..`, absolute paths and links whose target leaves the root
  are refused, `.git` is not listed, pipes and devices are skipped, and only
  UTF-8 text (first 1 MiB) is returned. It never writes a file. Its two
  writes are the branch switcher's `git switch` of an existing local branch
  (`POST /api/projects/{id}/checkout`) and its pull, a fetch of the branch's
  upstream remote and a fast-forward-only merge
  (`POST /api/projects/{id}/pull`); both are refused while an active task
  works in that work tree, and arguments are passed as argv entries, never
  through a shell. Its fetch (`POST /api/projects/{id}/fetch`, also behind
  the opt-in auto-fetch) writes remote-tracking refs only and is allowed
  beside running tasks.
- Uploaded images are typed by sniffing the bytes (PNG/JPEG/GIF/WebP only, so
  no SVG or HTML) and served with `nosniff` and
  `Content-Security-Policy: default-src 'none'; sandbox`.
- **Defining a check makes the server run a command, by default as the
  operator.** A project check's command runs with `sh -c`, as the OS user
  running Delta Agent,
  in a task's working directory, with the server's environment except
  `DELTA_AGENT_TOKEN`. Anyone who can call `POST /api/checks` can therefore run
  commands on the host; with auth off that is anyone who can reach the port.
  With `[container]` on the command runs in a container like the task's
  instead, and with `[agent_user]` set it runs as the agent account, so
  neither a check definition nor a Makefile the agent wrote runs with the
  operator's rights; a check that cannot start that way fails instead.
  Defining, changing and deleting checks is a human gate in the built-in
  automation skill (not enforced by the server, like the other gates).
- Worktree merge/remove refuses dirty checkouts; the platform never rewrites
  user work silently. Snapshots write only a temporary index and loose git
  objects; they never change the real index, `HEAD` or files.
- Opening a pull request pushes without force and passes the title and body to
  `gh` as arguments, never through a shell. It is a human gate: the built-in
  automation skill lists `/pr` with the other gates agents must not call.
- Remote exposure is an explicit setting, documented in
  [guides/remote.md](guides/remote.md). `delta-agent serve` checks
  `config.ServerConfig.CheckExposure` before it opens anything: a listener
  beyond loopback, or a `[server] public_url`, without the operator's token
  is refused. `[server] public_url` allows its host and origin. HTTPS is a
  proxy's, or Delta Agent's own (`internal/servetls`): `[server] tls = "acme"`
  (golang.org/x/crypto's autocert: TLS-ALPN-01 on `https_addr`, HTTP-01 on
  `http_addr`, cache in `<data dir>/acme`) or `"files"` (PEM files re-read
  when they change), on a listener of its own beside the plain `addr` that
  agents' `DELTA_AGENT_URL` and local scripts keep using. The container image
  (`Dockerfile`, `deploy/`; built for amd64 and arm64 and pushed to
  ghcr.io by `.github/workflows/release.yml` for each version tag) runs the
  server with the built-in terminal host;
  its entrypoint writes the listener settings from the environment
  (`delta-agent config set`); the server's first start makes the token.

## Design ideas

Product principles from `PRODUCT.md` drive architecture choices:

1. **Attention first** — `needs_input`/`review` outrank running work in the
   dashboard, tab title and favicon.
2. **The human closes the loop** — settled turns are `review`; rubrics and
   learnings require explicit sign-off.
3. **Glanceable from the side** — thin SSE frames and small payloads, not a
   chat client.
4. **The real thing is one step away** — every view links to the terminal,
   transcript or diff.
5. **One project at a time** — the project is the tenant, not a filter.

## Non-goals and limits

- No single sign-on, per-project or per-task authorization, per-person
  secrets or general rate limiting (only sign-in attempts are limited). User
  accounts suit a small team that trusts each other, not strangers sharing a
  server.
- Agents are not sandboxed; they run in real terminals with your credentials.
- Remote herdr (`[herdr] remote`) is experimental.
- SSE has no replay.
- Artifact history is capped (50 earlier versions, 32 MiB per artifact) and
  diffs are bounded (40,000 lines, 2,000 changed lines); past either, the
  oldest versions are pruned or the diff reports `too_large`.
- Herdr allows 8 simultaneous control connections; the queue bounds live runs
  separately.

See [Known limits](user/troubleshooting.md#known-limits) for the full, current list.
