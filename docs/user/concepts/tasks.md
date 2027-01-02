# Tasks

## Task lifecycle

```
queued → starting → running → needs_input → running
                        │
                        ├── turn settled → review ──reply──► running
                        │         ▲           └──mark done──► done
                        │         │ background work ended
                        ├── turn settled → waiting ──mark done──► done
                        │   (background      (stops the work)
                        │    work or open
                        │    subtasks)
                        └── exit/crash ──────► failed
any ──stop──► stopped
```

- A settled agent turn becomes `review`, never `done`. Completion is a human
  decision, with one exception: tasks an automation started close themselves
  (see [Automation tasks close themselves](/docs/user/concepts/automations.md#automation-tasks-close-themselves)).
- A settled turn that left background work running becomes `waiting` instead:
  a shell started in the background, a `Monitor`, or an async subagent. The
  task page lists each job with its command above the composer, the task list
  and dashboard show `waiting on <command>`, and the task moves to `review`
  about five seconds after the last job ends. It is read from the native
  transcript of each CLI:
  - **Claude**: `Bash` with `run_in_background` (its `backgroundTaskId`),
    `Monitor` (ends at its timeout), and `Agent`/`Task` with
    `run_in_background`; a `<task-notification>` with a final status, or
    `TaskStop`/`KillShell`, ends a job.
  - **Codex**: an `exec_command` that returns a `session_id` (unified exec),
    including commands started from code mode's `exec` scripts; the session
    ends with its `item_completed` command execution.
  - **OpenCode**: a `shell` tool part with `metadata.shellID`; the synthetic
    `source: "shell"` completion part ends it.
  A task that delegated subtasks waits on them the same way: while any of
  them is queued, starting, running, needs input or is itself waiting, the
  parent settles into `waiting` (the dashboard and the task list show
  `waiting on 2 subtasks`, with a small lamp per subtask and a tally per
  state), and it moves to `review` once the last one is in review, done,
  failed or stopped and no background work is left. A subtask that starts
  again (a retry) moves a parent in review back to `waiting`.
  `waiting` holds no queue slot, is not a webhook event, and counts as active
  for schedules, triggers and project stats. **Mark done** on a waiting task
  asks first, because closing the workspace ends the background work (see
  "Nothing a run started outlives it" below); the
  timeline records it as `background_stopped`. It also asks first while a
  subtask is open: the subtasks keep running, but their outcomes can no longer
  be sent to the closed parent, so **Send outcome** offers a follow-up of it.
- `blocked` from herdr always wins and lands in **Needs you**.
- Tasks and messages are durable; killing the platform does not lose history.
- On boot Delta Agent reconciles against the live herdr snapshot, keeps only
  the latest active run per task (older leftovers are ended as `superseded`),
  and marks the surviving run's lost pane `failed/pane_lost`. A Claude run
  ended that way has its session log counted again, so it gets the totals and
  cost Claude Code wrote as it exited while the platform was down.
- An OpenCode TUI whose own `opencode serve` died (an OOM kill) shows
  "Connection lost… Reconnecting to the server automatically." for good and
  never exits. The 20 s sweep notices: the run ends `failed/agent_server_lost`
  about half a minute after the server it saw goes missing, or after three
  minutes of that notice when it never saw one (after a platform restart), with
  the usual failure notification. Retry resumes the session. A build or other
  child killed inside the task does not end the run. A task on a remote runner
  is watched the same way: the runner reads its own processes.
- On Linux, a local agent the kernel's out-of-memory killer took itself (it kept
  allocating after its task scope's children were gone, or a system-wide OOM
  picked it) ends `failed/agent_oom_killed`, not `agent_exited`: the reason
  names the process, its `oom_score_adj` and memory, whether the task scope's
  limit or the whole machine ran out, and how many of the task's other
  processes were killed before it, and the failure notification carries it.
  Delta Agent reads this from the kernel journal, so the server's user needs to
  be allowed the system journal (the `systemd-journal`, `adm` or `wheel`
  group); without it (or on remote runners and other operating systems) such
  a run still ends `agent_exited`.
- A task stuck at its `memory_high` limit does not hang. The kernel only slows
  a task down there and never ends anything, so a runaway build whose swap is
  full could sit just under `memory_max` for hours. The same sweep notices
  within about a minute and a half and lifts `memory_high` for the rest of that
  run: a build that needed a little more goes on, and one that runs away
  reaches `memory_max`, where the kernel ends it and the agent sees its command
  fail. The conversation and the timeline say that the task was stuck, for how
  long, and what the kernel ended. The next run starts with the limit again.
  Set `memory_high` to the same size as `memory_max` to skip the slowdown. A
  task on a remote runner is watched the same way once its runner is up to date.
- All tasks together can have a limit too. Each task's scope is bounded on
  its own, but nothing bounds them together, so several builds at once, or
  many agents waiting in review, push your desktop and browser into swap
  first. Set `[task_scope] slice_memory_high` (off by default) to a size
  (`"16G"`) or a share of the machine's memory (`"50%"`) and Delta Agent gives the
  tasks' slice (`deltaagent-tasks.slice`) that `memory_high`: the kernel then
  reclaims and slows down the tasks together before the rest of the machine.
  It is set when a task starts in a scope and once after Delta Agent starts
  (`systemctl --user show deltaagent-tasks.slice -p MemoryHigh` shows it), on
  each runner too once it is up to date. A slice stuck at that limit for a
  minute is lifted until the next task starts there, as for one task; each
  running task says so, and each task is still bounded by its own
  `memory_max`. Emptying the option leaves the last limit in place until you
  log out or restart, or run
  `systemctl --user set-property --runtime deltaagent-tasks.slice MemoryHigh=infinity`.
- Nothing a run started outlives it. Closing the workspace (a stop, **Mark
  done**, a failed run) ends what runs in its terminal. A process that had
  detached from it, such as a server started with `setsid`, a browser or a
  daemon, is still in the run's own scope: Delta Agent ends it there, 45 seconds
  to about a minute after the run, once the agent has had time to save its
  session. It gets SIGTERM and five seconds later SIGKILL. The task's
  conversation and timeline say what was left and how much memory it used.
  This includes a dev server started on purpose, and a shared daemon (a `tmux`
  server, a browser with a profile of its own) that a task's command happened
  to start first. Start what must stay outside the task, from your own
  terminal or with `systemd-run --user`. Delta Agent leaves alone any scope that
  it or its terminal runtime runs in, which happens when an agent restarted
  Delta Agent, and the scopes of another Delta Agent under the same account. A run
  whose memory is not bounded by a scope or a cgroup (`[task_scope]` off, or a
  container that may not write its own cgroup) has no such list of its
  processes, so there only the terminal's are ended; a run in a container of
  its own ends with that container. On a remote runner it works the same way
  once the runner is up to date.

## Account and platform

A task runs on an **agent account** — the subscription or login that pays for
it — and on an **agent platform** whose CLI does the work. New task, Edit task,
Start issue and each bake-off contender pick the account first, then the
platform; **Settings → Subscriptions → Advanced → Account defaults** chooses the
default platform each account starts on, and a task can override it with
another platform the account supports. Task dialogs offer only accounts with
an installed compatible platform. The choices are:

- **Claude account** (the default `~/.claude` or an added account, with a
  config directory or with only a stored sign-in): Claude Code, or OpenCode
  on a `claude-agent/<model>` model. An account added with only a stored
  sign-in has no config directory and starts only while that sign-in is
  stored.
- **ChatGPT**: Codex, or OpenCode on an `openai/<model>` model.
- **OpenCode Go**: OpenCode on an `opencode-go/<model>` model, and Claude Code
  or Codex when [Other models](/docs/user/concepts/sign-ins.md#opencode-go-in-claude-code-and-codex)
  is on for it.
- **Mistral** and **Google Gemini**: OpenCode on a `mistral/<model>` or
  `google/<model>` model.
- **Antigravity CLI** or a **custom agent**: its own platform.

**Account defaults** also holds each account's default model and effort. A new
task on the account's default platform starts with them unless its template
or you pick others; the effort goes with that model, so a task
on another model does not take it. Choosing "Default" in a task still means
the agent CLI's own default. Changing an account's default platform clears its
model and effort. A schedule or trigger takes the defaults when you create it
or change its agent, and keeps them after that. Without a default, new tasks
use the CLI's own, as before.

The model menu follows the account and platform: some accounts require a
provider prefix and refuse a model that belongs to another plan. A task
without a hand-picked account starts on the account of the configured default
agent platform (`[agents] default`), or the first available account; a
template can still set the platform, model and, for a Claude
account, an account pin, and a pick made in the task wins over them. A Claude
account's config directory, sign-in and billing apply to any task that runs on
it, whether through Claude Code or OpenCode's Claude Agent. A config-less
account runs without `CLAUDE_CONFIG_DIR` and uses only its stored sign-in,
never `~/.claude`'s files.

An agent that creates a task can leave account, platform, model and effort to
Delta Agent and say how hard the work is instead. The task then shows
[**Why this model**](/docs/user/concepts/usage-limits.md#when-delta-agent-chooses).

### Newest version or one version

The model menu starts with the families, each with the version it means now,
such as "Opus, newest (5.6)". Below them is every version by itself.

- **A family** uses the newest version your account and platform offer on the
  machine the task runs on, chosen when the agent starts. A task that waited in
  the queue, or a schedule, so moves to a new version
  by itself. A task that resumes its session keeps the version it ran with;
  one that starts a new session, such as a retry that cannot resume, takes the
  newest version again.
- **One version** stays as it is until you change it. So does a model you set
  before families existed, including an alias such as `opus`, which the agent's
  CLI reads itself.

The task's details show your choice ("Opus (newest)"), and **Run** shows the
exact version. Costs and Insights use the exact version. If your account offers
no version of the family there, the task fails with a message that says so; it
never moves to another family.

Claude, OpenAI's GPT models and most of OpenCode Go's have families. A model
without one, such as Antigravity CLI's Gemini models or a preview, is chosen by
its exact version. Delta Agent learns a new Claude version with an update;
until then the family stays on the newest version it knows.

A menu marks what you [blocked for your
work](/docs/user/concepts/usage-limits.md#subscriptions-and-models-you-prefer-or-block).
You can still pick it.

## Editing and deleting tasks

- **Edit task** (task page → More, or `E`) changes a queued task before the
  queue starts it: brief, title, account, agent platform, model
  and effort, skills, memories, rubric, the task it waits for, autostart and
  worktree, and in a project with the
  [sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) its
  hosts and limits. Its context is rendered again when the skills, memories,
  rubric or sandbox change, because the agent has not received it yet. A task
  that used a named
  agent shows the [settings kept from
  it](/docs/user/concepts/agents.md#settings-kept-from-an-agent), which you can
  remove here. Choosing
  another account switches to that account's default platform (or first
  compatible one); choosing another account or platform keeps the current
  model when the new account accepts it, and otherwise takes the model and
  effort from the original template's, then the kept settings', for that
  platform, then the account's default, or clears them. Changing the platform or account lifts a usage
  hold and clears any usage-limit notice so the new account is checked
  afresh. If a queued task's account has since been removed, **Edit task**
  keeps it marked as missing: a stored Claude config directory and its
  account still apply when you save unrelated changes, while a config-less
  account cannot start without its removed stored sign-in; choose another
  account to replace it. Once the task has started it can only be
  **renamed**.
- An edit never lands on a task the queue has just picked: once admitted or
  starting, editing and deleting answer 409 and you stop the task instead.
- **Delete task** (More, or `D`) is for queued and finished (`done`, `failed`,
  `stopped`) tasks. It removes the runs, conversation, timeline, search
  entries, rubric checks, check results, proposed learnings and attached
  images, the same cleanup retention does. Artifacts it published, memories
  and skills already accepted from it, its git branch and its issue (with the
  issue's activity, which records the deletion) stay.
- A delete is refused while a queued task waits for this one, while a subtask
  or follow-up of it is still unfinished, and while its worktree is still on
  disk. For the worktree: merge if you want the work, use **Clean up** on the
  task page (the branch is kept), then delete again.

## Queue order

The queue starts tasks in one global order: the issue priority band first
(urgent, high, normal, low; a task without an issue, or with no or medium
priority, is normal), then the order you set, then age. On the Dashboard queue,
focus a row (`j`/`k`) and press `Shift J`/`Shift K`, or use the arrows beside
it, to move it within its band. A move past a different priority band is
refused with the reason: change the issue's priority instead. Tasks queued
after a reorder join at the back. `#n` positions are global, so a project's
queue can read #2, #5, #6 while another project's work sits in between.

## Pause and stop everything

One control halts all new agent activity. **Pause** (top bar, or `delta-agent
pause`) holds new work, for everything or for the open project:

- the queue starts nothing, and Start or Retry on a task answers `paused`;
- schedules skip their due runs (recorded as skipped with reason `paused`; the
  next run after the resume is the next one on the cadence, never a burst) and
  Run now is refused;
- a trigger that starts tasks skips its fires (`status: "skipped", reason:
  "paused"`, still a 2xx for CI). A trigger that files issues still files them;
- subtask blocks are refused with a note in the parent's conversation.

Agents already running finish their turn, and you can still reply to them,
answer their questions and stop them. New tasks, issue starts and follow-ups
are created queued and wait for the resume. While a pause is on, a bar across
the top of every page says so, since when, from where and why, with
**Resume** beside it. The pause is stored, so it survives a restart. Resuming a
project leaves a global pause on.

**Stop everything…** pauses first, then stops every task that is starting,
running, waiting for you or waiting on background work, after a confirmation
that lists them. Queued tasks stay queued behind the pause; tasks in review are
idle and keep their pane. Pauses, resumes and stops are on the timeline, in
Settings → Recent changes, and sent to webhooks subscribed to `pause`.

```bash
delta-agent pause [--project ID|NAME|PATH] [--reason TEXT]   # hold new work
delta-agent pause status                                     # what is paused
delta-agent resume [--project …]                             # lift a pause
delta-agent stop-all [--project …] [--reason …] [--yes]      # pause, then stop active tasks
```

The commands talk to the running server (`DELTA_AGENT_URL`, else `[server]
addr`) with `DELTA_AGENT_TOKEN` or `[server] token`. With neither, they sign
themselves in to the server of this configuration for a few minutes, through
its data directory. An agent's run token cannot pause, resume or stop
everything. An [agent in Agent mode](/docs/user/concepts/agent-mode.md#pause-a-project-or-stop-everything)
can pause a project or stop everything in it for you, and resume it with your
approval. The API is `GET/POST /api/pause`, `POST
/api/resume` and `GET/POST /api/stop-all` (see `docs/contracts/api.md`).
