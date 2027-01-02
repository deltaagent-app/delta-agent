# Remote runners

One Delta Agent can run tasks on more than one machine: a laptop plus a
workstation or GPU box, or several dev servers, all on one board. A
**runner** is another machine running `delta-agent runner`, the same binary in
a lightweight mode. It keeps its own built-in terminal host, worktrees and
agent logs, and connects out to the server, so the server needs no route to
it.

1. In **Settings → Remote runners**, add a runner. Delta Agent shows its token
   once, with the command to start it.
2. On that machine, with Delta Agent and the agent CLIs installed and signed in:

   ```bash
   DELTA_AGENT_RUNNER_TOKEN=plr_… delta-agent runner --server http://server:8789 --name gpu-box
   # or keep the token in a file only you can read:
   delta-agent runner --server http://server:8789 --token-file ~/.config/delta-agent-runner/token
   ```

   The token is never an argument, so it stays out of the process list, and
   the runner removes it from its environment before starting its host, so
   no agent inherits it. `--data-dir` (default `~/.local/share/delta-agent-runner`)
   holds its terminal host, worktrees and log; `--backend herdr` drives a
   herdr session there instead of the built-in host.
3. Choose where tasks run: a project's **Runs on** (with the checkout's folder
   on the runner, when it differs) sends its new tasks there, and the task
   form's **Runs on** picks a machine for one task. A follow-up or subtask
   stays on its parent's machine.

**Labels and pools.** Give runners labels in Settings → Remote runners
(`gpu`, `macos`, `big-disk`: lowercase words, up to 16 each). Then **Runs
on** can name a pool instead of one machine: **Any runner**, or **Any
runner labelled** gpu (a runner must carry every label asked for). The
queue puts a pooled task, when it admits it, on the runner of the pool
with the most free slots that is connected, has the task's agent and its
folder, and has plan usage left; the task's timeline says which, and the
task stays there for its retries and follow-ups. A pooled project's folder
is the same on each runner of the pool, so write it with `~` (each
runner's own home) when the home folders differ. A manual start places
the task the same way at once.

**Plan usage on a runner.** Each runner reads the plan usage of the agents
signed in on it; Claude's is what Claude Code reported in the runs there
([Claude usage](../concepts/usage-limits.md#claude-usage)). No sign-in is sent
to a runner for this. Its tasks are held by that usage, not by the server's:
a runner whose account is at its limit holds its own tasks until the
window resets (the queue chip names the runner), and a pool passes over
it. The runner's row in Settings shows its reading. A runner that is away
holds nothing.

**Projects that live only on runners.** A project that runs on a runner or
a pool does not need its folder on the server: the folder picker browses
the runner (when it is connected), and the folder is checked there.
Its files pane reads the checkout on its runner (for a pool, on a
connected runner of the pool that has it); the Branches page and switching
its branch still work on this machine only.

The runner's tasks show on the same board with the full conversation,
approvals (answered here, sent to the agent there), the terminal drawer,
diffs, follow-ups, stop and retry. Agents on the runner reach Delta Agent at
the address the runner connected to, with their own run token. Each machine
has its own queue slots: a runner's **Tasks at once** (0 follows `[queue]
max_concurrent`), and per-repository slots counted per machine. The runner
reconnects on its own (1 s to 30 s apart) and its agents keep running while
it is away; their tasks keep their state, queued tasks for it wait, and when
it comes back its runs are picked up again, or ended as failed when their
agent is gone. Replacing a runner's token disconnects it at once.

Reviewing a runner's task works as for a task here, with the work done on
the runner: its branch status, merge and worktree cleanup run git in the
runner's checkout; opening a pull or merge request pushes from there and
runs `gh`, `glab` or `az` there, installed and signed in on the runner; and
the project's checks run in the task's checkout there, isolated as this
machine's are (container, agent user, check scope), two tasks at a time per
runner. The files pane of a project on a runner
reads its checkout there (the project's folder on the runner), and switches,
fetches and pulls its branch there. The Branches page lists a runner's
repositories as rows of their own, named by the runner, and merges, opens
requests, cleans up and starts a new task on a branch there; the Pull requests page reads a runner task's
request with the runner's `gh`, `glab` or `az` (this machine's when the
runner's is missing or signed out, or the runner is away). Retention asks the
runner whether a task's worktree is still there, and keeps the task while
the runner is away.

A runner's task is launched the way this machine's are, under this server's
settings: the runner writes its own run wrapper (the task memory scope under
its own systemd user manager, `[agent_user]` through its own sudo rule, ACLs
and bindfs view, or `[container]` with its own Docker or Podman), the run's
MCP configuration files for its connections and Claude's MCP tool hook, and
makes an OpenCode session through its own `opencode api` for a model or
effort choice. A path under the server's data directory or home in the
configuration is the same path under the runner's (the container home, the
agent user's home view). An added Claude account is its folder of the same
name under the runner's home (`~/.claude-work` on both): sign it in there,
or store an API key for it in Delta Agent; the start fails otherwise. Use a Claude
subscription only on a runner that is your own machine, and an API key on one
that others use or manage
([Which Claude sign-in to use](../concepts/sign-ins.md#which-claude-sign-in-to-use)). An account
added with only an API key has no folder on either machine and runs
only on that key, in every runtime. A `claude setup-token` token that an older
version stored goes to a runner only when it is marked **This is my own machine**, until
Delta Agent deletes it
([A stored token from an older version](../concepts/sign-ins.md#a-stored-token-from-an-older-version)). In a project with
[the sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) on,
agents have a sign-in of their own on the runner, apart from the container home:
run `delta-agent container login codex --sandbox --data-dir DIR` there (or another
agent), where DIR is the runner's data directory. An added Claude account also
takes `--account` with its id. Claude Code and OpenCode need no sign-in there
with an API key that Delta Agent holds. Auto-answer
rules that need the agent's log to name the tool read it on the runner. In a
container on a runner, the agent reaches Delta Agent through the run's gateway
on the runner, which forwards `/api/` to the server with the run's token
only, and on the allowlist network is its only way out. A runner on Docker
Desktop or a Podman machine (a macOS runner, or Linux with either) serves
the gateway as this machine does on one: on a TCP port of the runner's
loopback, through a relay container `platform-gw-<run>` and its volume,
which the runner starts before the agent and removes with the run (see
Engines in a VM above); on the full network such a runner refuses the
container while this server takes no token. A destination the allowlist
refuses on a runner is on the task's timeline and in its conversation as it
happens, as here: the runner pushes it to the server at once.

**The sandbox on a runner.** A project with the sandbox on needs Docker or Podman
on its runner and `[container]` on in this server's configuration; bubblewrap
alone is not enough there. The runner says what it can start: its card in
Settings › Runners names the engine, or the reason the sandbox cannot start
there, and Settings › Health lists it too. Delta Agent asks again at every start
and refuses a task the runner cannot isolate before anything is made there. A
pool passes over such a runner. The task never runs without the sandbox, and
never on the server instead. A runner from before the
sandbox is refused: update it. One that has the sandbox but cannot report yet
fails the start while it makes the container. `delta-agent doctor` on the command line
reports on this machine only.

A runner started from an older Delta Agent refuses what it cannot do with a
message to update it: reviewing its tasks, starting a task from one of its
branches or worktrees, and container isolation,
`[agent_user]`, a Claude account other than the default without a held
sign-in, and an OpenCode model or effort choice; it also runs its tasks
without task memory scopes or connections (skipped with a note on the
timeline). An OpenCode task on such a runner whose server died ends only by
its "Connection lost" notice, after three minutes, its finished tasks'
scratchpads and lost conversations are left on it, a task stuck at
`memory_high` there stays stuck, and a detached process outlives its run.

The server's background jobs reach a runner's runs as they reach this
machine's: the runner reads its own processes for the OpenCode server watch,
so a task there whose `opencode serve` was killed ends
`failed/agent_server_lost` as here; it cleans a finished task's Claude
scratchpads with the same checks; and a run whose conversation was left as
terminal capture, or that never showed a reply, is recovered from the log on
the runner once the runner connects after a server restart, its Claude
usage recounted there.

A task stays on its machine, but a stopped, failed or done task can move:
**More → Move to another machine** on the task page picks another runner or
this server, and the folder there when it is not the project's: typed, or
chosen with **Browse…** from that machine's folders while it is connected
(listing folders is an admin's). Its
branch's commits and its checkout's uncommitted changes are copied through
the server into a new worktree there; files git ignores (build output,
installed dependencies) are not. The agent's session stays on the old
machine, so the task starts a new one whose brief carries the conversation
so far. Once the copy is in place the task's own old checkout is removed,
unless it changed meanwhile (a worktree it only continued in stays), and
the branch stays there as a backup. A pooled task stays on the machine it
moved to. The timeline records where the task moved, what was copied and
what happened to the old checkout. A runner that is gone for good cannot hand over its branch: the
dialog then offers to move the task without it, starting from the new
machine's own checkout.

Not on runners yet: switching a
runner's task to another Claude account when its account is at its limit,
and `delta-agent doctor --fix-usage` for a runner's runs. A runner of an older
Delta Agent build refuses what it cannot do yet (`409 runner_unsupported`,
saying to update it).
