# Runtime

## Agent CLI versions

Delta Agent reads what Claude Code, Codex, OpenCode and Antigravity CLI draw on
screen and what all four write to their session logs; none of that is
a public interface, so it says which versions it was tested with.
[docs/compatibility.md](/docs/compatibility.md)
lists each CLI's range and every screen it was tested against.

- **Settings → Subscriptions** shows each installed CLI's version and
  "tested with 2.1.0–2.1.x"; a version outside that range is marked with
  what to expect. `delta-agent doctor` and Settings → Health warn on a version
  outside the range, with the update command for one older than supported.
- With container isolation, **Settings → Subscriptions → Advanced** shows versions from the
  default image as soon as it is available. You can run
  `delta-agent container build` before the first task. Settings also picks up
  a rebuild under the same tag.
- **Settings → Remote runners** checks the CLIs on each connected machine’s
  PATH once a minute while the page is visible. Delta Agent asks again when a
  run starts, so upgrades appear without reconnecting. Containerized runs
  use the version in the image they launched. Older runners may only report
  host versions at connection and leave container versions unknown.
- Each run records the version it started with (the task's **Run** panel),
  and a run on a version outside the range says so once in the conversation.
- When the agent waits at a dialog Delta Agent cannot read, the bar says
  **Not recognised**, shows the screen with the keys to answer it (Esc,
  Enter, arrows, digits, or any key by name), names the version when it is
  untested, and offers **Capture screen**: a JSON file with the screen, the
  agent's version and what Delta Agent read, secrets masked, to attach to a bug
  report.
- Codex runs honour `CODEX_HOME`: its session logs are read from
  `$CODEX_HOME/sessions` when the variable is set for the server's own
  account (a container or agent-user run keeps its own home).
- Antigravity CLI's transcript is read from
  `~/.gemini/antigravity-cli/brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl`
  (falling back to `transcript.jsonl`), recording messages, token usage and
  context use with no cost. Background jobs are not tracked yet. A fresh run
  without a session hook is matched to its conversation by its brief.

## Where agents run

Every agent runs in a real terminal that outlives the Delta Agent server. Two
runtimes can hold those terminals, and tasks, dialogs, answers, the terminal
drawer, retries and resumes work the same in both:

| | Built-in terminal host | herdr |
| --- | --- | --- |
| `[runtime] backend` | `direct` | `herdr` |
| Runs on | Linux, macOS | Linux, macOS |
| Needs | nothing | [herdr](https://herdr.dev) 0.9.0 or later |
| Watch an agent from a terminal | `delta-agent attach <task>`, one at a time, keyboard only | herdr's own interface: all agents at once, with their state, splits, tabs, mouse and scrollback |

The first start writes the choice into the new `config.toml`: the built-in
host on Linux and macOS, herdr elsewhere. A `config.toml` that names no backend keeps
herdr, as before, so an existing install does not change.

```toml
[runtime]
backend = "direct"    # or "herdr"
```

Switch without editing the file under **Settings → Runtime**, in the setup
wizard, or with the button on the notice that says herdr cannot be used. The
switch applies live once no task is active or starting, and is stored as an
override so it survives a restart. `delta-agent doctor` and `delta-agent attach`
read that stored choice too, so they follow the running server after a switch
(doctor reads every stored setting, the agent platforms included).

### herdr

[herdr](https://herdr.dev) is an open-source terminal multiplexer for coding
agents, a project of its own ([source](https://github.com/herdrdev/herdr),
Apache-2.0). Choose it when you want its terminal interface beside Delta Agent:
a sidebar with every agent and its state, split panes, tabs and workspaces,
and a session you can open from any terminal, over SSH too
(`herdr session attach delta-agent`). Delta Agent only connects to it as a client:
it starts a headless session when none runs (`[herdr] auto_start`) and never
stops one.

- **Installing.** Follow [herdr's install
  page](https://herdr.dev/tui/docs/install/); the server has to find `herdr`
  on its `PATH`, or at `[herdr] binary`.
- **Versions.** herdr 0.9.0 or later (protocol 22). An older one is refused:
  the dashboard, Settings → Runtime and `delta-agent doctor` name its version,
  what to install, and offer the built-in terminal host. Delta Agent was checked
  with releases up to 0.9.5; one with a newer protocol is used, and `delta-agent
  doctor` and Settings → Health warn about it. After `herdr update`, herdr's
  running server keeps its old version until it restarts, which ends the
  agents in it (`herdr update --handoff` tries to hand them over).
- **Hooks.** Delta Agent needs none, and herdr adds none when Delta Agent starts it.
  Only `herdr integration install claude|codex|opencode|antigravity-cli`, or
  the same choice in herdr's settings, changes an agent's own files: for
  Claude Code `~/.claude/hooks/herdr-agent-state.sh` and entries in
  `~/.claude/settings.json`; for Codex `~/.codex/herdr-agent-state.sh`,
  `~/.codex/hooks.json` and `hooks = true` in `~/.codex/config.toml`; for
  OpenCode plugins under `~/.config/opencode`; for Antigravity CLI
  `~/.gemini/config/hooks/herdr-agent-state.sh` and entries in
  `~/.gemini/config/hooks.json`. They tell herdr which session an agent runs,
  and apply to every Claude, Codex, OpenCode or Antigravity CLI you start,
  also outside Delta Agent. `herdr integration status` lists them and `herdr
  integration uninstall <agent>` removes them. With them Delta Agent records a
  Codex or Antigravity CLI session id from herdr. Without them a Codex run's
  rollout or Antigravity CLI conversation is found by the task's brief; the
  built-in host installs no hooks, so a fresh run there records its session id
  only once Delta Agent finds its log.

### The built-in terminal host

`delta-agent serve` starts the built-in terminal host on demand: the same
`delta-agent` binary as `delta-agent host`, a detached process that gives each task
a shell on a pseudo-terminal of its own, keeps its screen in a terminal
emulator and reads the agent's status off that screen with per-agent rules
(a spinner or interrupt hint is working, a dialog is blocked, the agent's own
input box is idle). It speaks the part of herdr's socket protocol Delta Agent
uses, so tasks, dialogs, answers, the terminal drawer, raw keys, retries,
resumes and reconcile work exactly as under herdr. Like herdr, the host
outlives the server: restarting `delta-agent serve` leaves every agent running
and the new server reattaches to them.

```bash
delta-agent host status    # is it running, its pid and how many agents
delta-agent host stop      # hang up every pane and exit (ends every agent)
```

A running host keeps the code it started with: a newer `delta-agent` binary, or
a restarted server, does not change it, and stopping it ends every agent in
it. When the host runs another build than the server, the rail footer reads
"older than the server" (or "not the server's build"), Settings → Runtime
explains it, and `delta-agent doctor` and `delta-agent host status` warn. Run
`delta-agent host stop` once no task needs its agents; the next task starts a
host from the server's binary. The server also does this on its own: while
the host runs older code and has no workspace at all (no task in it, not even
one in review), it asks the host to exit, holding starts for those few
moments, and starts a fresh one. The host itself refuses while it has a
workspace, so this never ends an agent. A host started by a Delta Agent version
without this check reports no build and does not know that request: it shows
as older and waits for `delta-agent host stop`.

The host listens on `<data dir>/host.sock` (`[runtime] host_socket`) and logs
to `<data dir>/host.log`. With task scopes enabled and a systemd user manager
running, it starts in a scope of its own under `deltaagent.slice`, so stopping
whatever started the server does not end the agents. Its terminals start at
120 by 40 (`host_rows`, `host_cols`, read when the host starts); a client
that shows a pane can resize it to its own size with the host's
`pane.set_size` method (10 to 500 rows, 40 to 1000 columns), and the agent
redraws to fit.

Attach to an agent from a terminal, as `herdr session attach` does under
herdr:

```bash
delta-agent attach                        # list the host's workspaces, agents and status
delta-agent attach tsk_abcdefghijklmnop   # a task id, or its workspace label, agent name or pane id
delta-agent attach --resize tsk_abcdefghijklmnop   # also make the pane this terminal's size
```

Your terminal then shows the agent's screen, and everything you type goes to
the agent as typed, Ctrl-C included. Press **Ctrl-]** to detach; the agent
keeps running and the task carries on. A status line under the screen names
the workspace, the agent and its status. The screen is drawn from the host's
own copy of it, so the agent's terminal queries never reach your terminal.
By default attach does not resize the pane: a terminal smaller than the pane
plus its status line (41 by 120 by default) shows the bottom of the screen,
where the agent's input is, cut to its width, and a larger one shows the pane
in its top-left corner. With `--resize` the pane takes your terminal's size
less the status line, clamped to 10 to 500 rows and 40 to 1000 columns, when
the attach starts and whenever you resize the terminal, and the agent redraws
to fit. The size is the pane's, so every viewer (other attaches, the drawer)
sees it and the last one to set it wins; it stays as it is after you detach.
A host that predates `pane.set_size` fails a `--resize` attach with
`unknown_method`. Input is keyboard only (no mouse) and
there is no scrollback: the terminal drawer and the conversation view have
the history. The drawer and any number of attaches can watch one agent at
once. A host started by a Delta Agent version without attach answers
`unknown_method`; run `delta-agent host stop` once no task runs, and the next
server start brings up the current one.

Switching backends, under **Settings → Runtime**, applies live once no
task is active or starting. Each run records the runtime it ran in, and at
boot the server never attaches a run of the other runtime (herdr and the host
number panes alike, so its pane id could name an unrelated agent): it ends the
run as lost, fails the task with a note naming that runtime, and leaves the
other runtime's workspaces alone. **Retry** resumes the agent's session in
the new runtime. The old agents keep running where they were: close them in
herdr, or run `delta-agent host stop`.

## Custom agents

`[[agents.custom]]` lets herdr (or the built-in terminal host) launch a kind
the platform has no built-in descriptor for. The configured `binary` is the
executable the installed check looks for and the run wrapper starts; it can
differ from `kind` (for example `kind = "sleeper"`, `binary = "sleep"`). The
built-in host types the configured binary, or the wrapper's name on a scoped
run, while keeping the kind for status and identity. Herdr types the kind's
canonical executable instead and ignores `binary`. The run wrapper shadows
the configured binary's basename, the kind, and the canonical executable of
the kinds whose name differs (cursor's `cursor-agent`, kiro's `kiro-cli`), so
a scoped run still reaches the configured binary whatever herdr types; herdr
must still understand the kind, and without a wrapper `binary` must be the
kind's canonical executable. Fresh starts receive `args`, as written: with a task
scope Delta Agent passes `--expand-environment=no` to a systemd-run that knows it
(systemd 254+), which would otherwise expand `${VAR}` and `$$` in them.
Custom kinds with only `kind`/`binary`/`args` remain terminal-only (watch
them in herdr or the terminal drawer) and do not advertise `resume` or
`approvals`, because their TUI behaviour is unknown. To give a non-built-in
CLI a native conversation view, usage accounting, resume, status rules, model
flags or approvals without changing Delta Agent, add one of:

- `preset = "gemini" | "goose" | "copilot" | "amp" | "aider"` to use a
  built-in community adapter descriptor (and optionally override individual
  fields).
- `adapter_file = "/path/to/adapter.json"` (or `.toml`) pointing to a
  declarative adapter spec with `launch`, `transcript` (`format = "jsonl"`),
  `status` regexes and `dialog` allow labels.
- `protocol = "acp"` for a CLI that speaks the Agent Client Protocol. It runs
  without a terminal app, so herdr does not have to understand its kind
  ([Custom agent kinds](/docs/user/concepts/agents.md#custom-agent-kinds)).

When herdr does not understand the kind, the start
fails with the herdr error and the task records a normal failed start.
