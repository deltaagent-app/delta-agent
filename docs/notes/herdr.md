# Herdr integration notes

Verified against `herdr 0.9.0`, protocol **22**, on 2026-11-13. This file is the
reference for `internal/herdr`; re-verify after every herdr upgrade.

## Versions and protocols

`internal/herdr/version.go` holds the range. Delta Agent accepts protocol 22 and
later (`MinProtocol`); `VerifiedVersion` is the newest release it was run
against. Checked 17 Dec 2026:

| herdr | protocol |
| --- | --- |
| 0.8.0 | 19 |
| 0.8.2 | 20 |
| 0.9.0 to 0.9.5 (latest) | 22 |

The number belongs to herdr's binary terminal protocol (`src/protocol/wire.rs`),
which Delta Agent does not speak. herdr's documentation asks clients of the JSON
socket API, which Delta Agent does speak, to ignore unknown fields and to treat a
method that is missing as a normal error. Between 0.8.2 and 0.9.5 the API
schema (`src/api/schema/`) changed the structures Delta Agent uses only by adding
to them; what was removed is the pane graphics API, which Delta Agent never
called. So a newer protocol is used, with a warning in doctor, where an exact
match would have stopped every task after one `herdr update`. An older one is
refused: Delta Agent was never run against it. The built-in terminal host still
has to match exactly, since it is Delta Agent's own binary.

After checking a new release, raise `VerifiedVersion` and `VerifiedProtocol`.

## Hooks herdr can install

Started headless by Delta Agent, herdr changes no agent's files (0.9.5 in an empty
home: `~/.claude/settings.json` untouched, `~/.codex` empty, `herdr integration
status` says not installed). It writes its own `~/.config/herdr` and
`~/.local/state/herdr`, where it keeps the agent detection rules it downloads.
The hooks come from `herdr integration install <agent>` or herdr's settings:

| Agent | Files |
| --- | --- |
| claude | `~/.claude/hooks/herdr-agent-state.sh`, entries in `~/.claude/settings.json` (or under `CLAUDE_CONFIG_DIR`) |
| codex | `~/.codex/herdr-agent-state.sh`, `hooks.json`, `[features] hooks = true` in `config.toml` (or under `CODEX_HOME`) |
| opencode | `~/.config/opencode/plugins/herdr-agent-state.js`, `herdr-tui-session.js`, `herdr-opencode/tui.js`, registered in `tui.jsonc` or `cli.json` |
| antigravity-cli | `~/.gemini/config/hooks/herdr-agent-state.sh`, entries in `~/.gemini/config/hooks.json` (under `ANTIGRAVITY_CLI_CONFIG_DIR`, else `~/.gemini/config`) |

They fill `agent_session`. Delta Agent picks Claude's session id and creates
OpenCode's session itself, resumes an Antigravity CLI run with
`--conversation <id>` when a hook reports one, and finds a Codex rollout by
the brief (`FindCodexSessionByPrompt`) when no hook reports an id. It reads
Antigravity CLI's transcript from the conversation's
`.system_generated/logs/transcript_full.jsonl` (or `transcript.jsonl`) under
`~/.gemini/antigravity-cli/brain/<id>`, and finds a fresh run's id by the
brief (`FindAgySessionByPrompt`) when no hook reports one.

`herdr integration status` (0.9.5) names each integration's hook path, and
the downloaded detection manifest for Antigravity CLI is
`~/.local/state/herdr/agent-detection/remote/agy.toml` (`id = "agy"`, aliases
`antigravity` and `antigravity-cli`).

## Transport

- Unix stream socket. One JSON object per line, in both directions.
- Default session: `~/.config/herdr/herdr.sock` (honours `XDG_CONFIG_HOME`).
- Named session `foo`: `~/.config/herdr/sessions/foo/herdr.sock`.
- On macOS these paths follow the same rules as on Linux. Herdr 0.9.0
  [chooses the config directory](https://github.com/herdrdev/herdr/blob/v0.9.0/src/config/io.rs#L30-L68)
  using `XDG_CONFIG_HOME` or `$HOME/.config` on Unix, then
  [appends the session and socket](https://github.com/herdrdev/herdr/blob/v0.9.0/src/session.rs).
  Go's macOS `os.UserConfigDir()` points to `~/Library/Application Support`.
- Headless server: `herdr --session foo server` (foreground; detach yourself).
- `herdr session list` prints `name status directory socket` for live sessions.

### Frame types

Request:

```json
{"id":"1","method":"agent.prompt","params":{"target":"task-a1b2","text":"hi","wait":{"until":["idle","done","blocked"],"timeout_ms":600000}}}
```

Success: `{"id":"1","result":{...}}`
Error:   `{"id":"1","error":{"code":"agent_blocked","message":"..."}}`
Event:   `{"event":"pane.agent_status_changed","data":{...}}` — **no `id`**

Demultiplex on the presence of `id`. Never assume request/response ordering.

## Response shapes

```jsonc
// ping
{"type":"pong","version":"0.9.0","protocol":22,"capabilities":{...}}

// session.snapshot → result.snapshot
{"agents":[{...}],"panes":[{...}],"tabs":[{...}],"workspaces":[{...}],
 "focused_pane_id":"wJ:p1","focused_tab_id":"wJ:t1","focused_workspace_id":"wJ",
 "protocol":22,"version":"0.9.0"}

// workspace.create → result
{"type":"workspace_created",
 "workspace":{"workspace_id":"w1","number":1,"label":"probe","focused":true,"pane_count":1,"tab_count":1,"active_tab_id":"w1:t1","agent_status":"unknown"},
 "tab":{"tab_id":"w1:t1","workspace_id":"w1","number":1,"label":"1","focused":true,"pane_count":1,"agent_status":"unknown"},
 "root_pane":{"pane_id":"w1:p1","terminal_id":"term_...","workspace_id":"w1","tab_id":"w1:t1","focused":true,"cwd":"/tmp","foreground_cwd":"/tmp","agent_status":"unknown","revision":0}}

// workspace.close → {"type":"ok"}
// workspace.list → {"type":"workspace_list","workspaces":[...]}

// agent.list → {"type":"agent_list","agents":[...]}
// agent.get  → {"type":"agent_info","agent":{...}}
{
  "terminal_id":"term_...","agent":"claude","agent_status":"idle",
  "agent_session":{"source":"herdr:claude","agent":"claude","kind":"id","value":"<uuid>"},
  "workspace_id":"wJ","tab_id":"wJ:t1","pane_id":"wJ:p1",
  "focused":false,"state_change_seq":871,"revision":28,
  "cwd":"/repo","foreground_cwd":"/repo","terminal_title":"✳ Title"
}

// agent_session for claude comes from herdr's SessionStart hook
// (~/.claude/hooks/herdr-agent-state.sh), which is installed in ~/.claude
// only. Under another CLAUDE_CONFIG_DIR it stays empty, so Delta Agent
// launches fresh Claude runs with --session-id <uuid> it chose itself.

// agent_session for codex comes from ~/.codex/herdr-agent-state.sh (a
// SessionStart hook in ~/.codex/hooks.json). Codex 0.170 fires it on the
// first prompt, not at launch, and by default runs the session (and its
// hooks) in a shared app-server daemon started outside herdr. That process
// has no HERDR_ENV/HERDR_PANE_ID/HERDR_SOCKET_PATH, so the hook exits silently
// and agent_session stays null. `codex --no-daemon` (also accepted after
// `codex resume <id>`) keeps the session in the pane; verified 18 Nov 2026
// with codex 0.170.0 and herdr 0.9.5.

// agent_session for antigravity-cli comes from herdr's hook
// (~/.gemini/config/hooks/herdr-agent-state.sh, entries in
// ~/.gemini/config/hooks.json under ANTIGRAVITY_CLI_CONFIG_DIR or
// ~/.gemini/config): source "herdr:antigravity_cli", agent "agy", value the
// CLI's conversationId. The hook payload can also carry agent_session_path;
// Delta Agent reads the conversation's transcript from
// ~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs/transcript_full.jsonl
// (falling back to transcript.jsonl). The built-in host installs no hooks, so
// a fresh agy run there has no session id; Delta Agent matches it to its
// conversation by the typed brief (FindAgySessionByPrompt), while a resumed
// run's id comes from --conversation/--resume/-r in its arguments.

// agent.read / pane.read → {"type":"pane_read","read":{"pane_id":...,"source":"recent_unwrapped","format":"text","text":"...","revision":N}}
// events.subscribe      → {"type":"subscription_started"}
```

## Lifecycle

`agent_status` ∈ `idle | working | blocked | done | unknown`.

- `idle` and `done` both mean ready for input; the server distinguishes "seen".
- `blocked` means a recognised approval/question UI is on screen.
- `unknown` means an agent is present but unclassifiable — **not** completion.
- Agent names: `[a-z][a-z0-9_-]{0,31}`, unique among live agents.
- Target for agent commands: unique live agent name **or** the hosting pane ID.

## Subscriptions

`events.subscribe` is **per pane**:

```json
{"subscriptions":[{"type":"pane.agent_status_changed","pane_id":"wK:p1"}]}
```

There is no global agent-status subscription. Subscribe after creating the pane;
boot reconcile re-subscribes every run it attaches after a platform restart.
Events arrive on the same socket:

```json
{"event":"pane.agent_status_changed",
 "data":{"pane_id":"wK:p1","workspace_id":"wK","agent":"claude","agent_status":"blocked"}}
```

The client keeps **one shared subscription connection** for every desired
subscription. Herdr accepts one `events.subscribe` per connection, so adding a
subscription tears down the shared connection and re-sends the full deduplicated
set; this briefly pauses delivery for existing panes. `Unsubscribe` removes
entries from the desired set, closes the shared connection, and re-subscribes
the remainder (removing the last subscription closes it with no replacement).

Subscription loss is **non-fatal**. A supervisor notices the closed connection,
redials, and re-sends every desired subscription with capped exponential
backoff. `Events()` and `Done()` stay open until an explicit `Close`. The
orchestrator also re-subscribes live panes idempotently during its 20 s sweep, so
a missed add is repaired even if the subscription connection was down when the
run attached.

Subscription variants: `workspace.*`, `worktree.*`, `tab.*`, `pane.created|closed|updated|focused|moved|exited|agent_detected|output_matched|agent_status_changed|scroll_changed`, `layout.updated`.

## Startup: launch_pending and first-run dialogs

`agent.start` over the socket returns as soon as the process is spawned:

```json
{"type":"agent_started","agent":{"name":"task-a1b2","agent_status":"unknown","launch_pending":true,...},"argv":["claude"]}
```

`agent.prompt` during this window fails with `agent_not_ready: agent … is not an active named agent`.
Poll `agent.get` until `agent_status` is `idle`, `done` or `blocked` (took ~5 s for Claude).

A fresh directory makes Claude show a folder-trust dialog. Herdr classifies it as
`blocked`. The default selection is **"No, exit"**, so a blind `enter` quits the
agent; trusting requires `down` then `enter`. The platform detects
"trust this folder" / "quick safety check" in the pending pane text and uses the
correct sequence.

A freshly created workspace can also race its own shell init (prompt framework,
`fastfetch`, …). `agent.start` then returns `agent_pane_busy`; retry for a few
seconds.

`agent.start` (protocol 22: `name`, `kind`, `pane_id`, `timeout_ms`, `args`)
types the kind's canonical executable and the args into the pane's shell as
plain text, e.g. `claude --session-id …`. There is no parameter for the command
or a prefix, so a shell alias or function named `claude` runs instead of the
binary (verified on 0.9.5 with a `claude()` function: it received the args).
Delta Agent therefore types a line of its own first (see `pane.send_input`).
Herdr 0.9.5 accepts only its supported kinds (`unsupported_agent_kind`
otherwise, before typing anything) and maps `cursor` to `cursor-agent` and
`kiro` to `kiro-cli`; the other supported kinds' canonical executable is the
kind. It ignores an extra `binary` field in `agent.start`, which Delta Agent's
built-in host uses to type a custom agent's configured binary while keeping
the kind for status. Delta Agent's run wrapper therefore shadows the binary's
basename, the kind, and the canonical executable of cursor and kiro, so either
runtime reaches the configured binary inside a scoped run.

`pane.process_info {pane_id}` returns `{type:"pane_process_info",
process_info:{pane_id, shell_pid, foreground_process_group_id,
foreground_processes:[{pid,name,argv,cwd}], tty}}`. The shell owns the terminal
when `foreground_process_group_id == shell_pid`; the shell's name is the
process whose `pid` is `shell_pid` (an idle bash pane can list a second `bash`,
a prompt subshell). `pane.send_input {pane_id, text, keys}` types `text` then
presses `keys` (`["enter"]` runs a line, like `herdr pane run`).

Because an agent can disappear without a status event (denied dialog, crash,
pane killed elsewhere), the orchestrator sweeps `agent.list` every 20 s. A run
whose pane no longer hosts an agent is failed and its workspace closed. The same
sweep compares each live agent's `agent_status` with the task state and feeds
drift through the normal transition path (respecting `canTransition`), which also
repairs status events lost while a subscription was reconnecting. For an
OpenCode run it also asks `pane.process_info` once for the TUI's pid (the
foreground process running `opencode`, not `opencode serve`) and then watches
the TUI's `opencode serve` child through `/proc`: herdr keeps reporting a TUI
whose server died as `working`, with "Connection lost… Reconnecting to the
server automatically." on screen, so the sweep ends that run as
`agent_server_lost`. The sweep also asks `pane.process_info` once for every
live local run's agent pid, whatever its kind (again only when that process is
gone or its pid was reused), and the OpenCode watch starts from that answer:
when the runtime later stops listing the agent, the pid tells an OOM kill of
the agent (`agent_oom_killed`) from any other exit (`agent_exited`).

## Control connections are single-use

A socket connection supports **exactly one in-flight request**, and herdr 0.9.0
**closes the connection after answering it**. Writing a second request before
the first response is read resets the connection (verified with socat; the
server logs the first request as `client_disconnected`). Separate connections
work concurrently: a blocking `pane.wait_for_output` on connection A and a
`ping` on connection B return independently.

Consequence: the client never pipelines. `internal/herdr` dials a **fresh
connection per call**, writes one request, reads its response, and closes the
connection. A capacity semaphore caps simultaneous control connections at eight
slots, so a long `agent.prompt` occupies one slot while status polls use others.
A peer close after the response is the server's normal single-use behavior and
is not recorded as a client error.

Invalid requests also close the connection, and the error frame may carry an
empty `id`. A connection loss is fatal only to in-flight calls on that
connection; the next call dials again.

## Reconnect and backoff

`serve` uses `herdr.NewReconnecting`, which validates configuration and returns
immediately even when the socket is missing. A supervisor calls `EnsureSession`
(when `auto_start` is enabled) and `Ping`, then re-pings every 15 s. Failures are
retried with capped exponential backoff from 1 s to 30 s and never leave the
client in a permanently dead state. `Ready()` is a no-I/O readiness check;
`WaitReady()` blocks until a session is reachable, which Start uses for up to
15 s before returning `503`.

A call made while herdr is down can fail; the next call after recovery dials a
fresh connection. `New` remains the strict constructor used by `doctor`: it
fails when the socket cannot be reached. Neither constructor starts or stops the
server except through `EnsureSession`'s documented headless bootstrap.

## Prompt semantics (important)

- `agent.prompt` with `wait: null` returns after the text and Enter are written.
  That proves submission only, not that a turn started.
- With `wait`, the server requires observed `working`/`blocked` activity within
  ~5 s, otherwise it returns `agent_prompt_stalled`.
- It refuses to send into an approval dialog: `agent_blocked`.
- `timeout` means the caller's wait expired; it does not prove the prompt was
  never delivered. Never blindly resend.
- Without `until`, `agent.wait` waits for a settled state (`idle|done|blocked`).

The platform therefore calls `agent.prompt` with `wait` in a goroutine, and
confirms submission by polling `agent.get` for `working`/`blocked` for up to
twelve seconds. The goroutine applies the settled state when the turn ends.

### Lost Enter after a first-run dialog (verified 16 Nov 2026, Claude Code 2.1)

herdr reports Claude `idle` about 0.3 s after the folder-trust dialog closes,
but Claude then reinitialises and redraws the whole screen around 0.8 s
(`interactive_ready` stays true throughout, so herdr gives no signal). A
prompt sent in that window lands as a split paste
(`❯ [Pasted text #1 +91 lines]<last line>`), its Enter is swallowed, and
`agent.prompt` returns `agent_prompt_stalled` with the text still sitting in
the input box. Sent 1.5 s later the same prompt submits normally.

### Idle before the UI exists (verified 26 Nov 2026, Claude Code 2.1.332, herdr 0.9.5)

herdr reports a fresh Claude `idle` (with `interactive_ready: true`) as soon as
its own SessionStart hook has reported, while the pane still shows the shell
line that launched Claude. Claude draws nothing until its other SessionStart
hooks are done: a hook that loads a memory graph took 20 to 40 s when several
tasks started at once. Everything typed in that window waits in the terminal
and is read as one paste when the UI starts, so the prompt appears in the
input box with its Enter turned into a newline, and `agent.prompt` returns
`agent_prompt_stalled`. An Enter sent while waiting is lost the same way.
Depending on the hook source, the UI either starts only after the hooks
(flag settings) or during them (project settings), and an Enter pressed once
the UI shows the prompt goes through, queued behind the hooks if need be.
While Claude runs a queued submission or its hooks, herdr can report `working`
from the busy terminal title. Of 15 starts on 25 and 26 Nov, 12 stalled and 7
were left in `review` with the brief unsent.

The platform handles both cases:

- A parked initial prompt (`maybeDeliverInitial`: after a dialog answer, an
  idle event or reconcile) is typed only once `agent.read` `visible` has been
  unchanged for 1 s (capped at 6 s).
- A stalled prompt is recovered by `recoverStalled`. Enter is pressed when the
  agent is `idle`/`done` on a screen that has been still for 1 s and differs
  from the screen the previous Enter went to (or after 6 s idle on a screen
  that never stops changing, such as a status line with a clock). The first
  Enter needs nothing more. A stalled follow-up stops there, since its agent's UI was already up.
  A stalled initial prompt is watched for up to 90 s, with another Enter each
  time the screen settles showing the prompt (the end of its last line, or a
  `[Pasted …]` placeholder). Each press is a `prompt.resubmitted` event; a
  turn seen `working`/`blocked` within 5 s of one is awaited as usual.
  Meanwhile `idle`/`done` status events do not settle the task, and the start
  request returns without waiting for the recovery.
- A Codex prompt answered as delivered is checked too (`promptLeftInInput`).
  A startup redraw can swallow its Enter while the status bounces through
  `working` and back to `idle`, so herdr's wait, or a terminal host
  without that check, answers as if a turn had run. When the rows from Codex's last
  `›` marker still hold the end of the prompt (or a `[Pasted …]` placeholder)
  for 2 s, the delivery treats it as `agent_prompt_stalled` and recovers it as
  above. While the delivery is still in flight, an `idle`/`done` event with the
  text still in the box does not settle the task (`codexPromptWaiting`).
- The text is never retyped, with one exception below. Enter on an empty
  input is a no-op in Claude, Codex and OpenCode, so a turn that ran faster
  than herdr's sampling is not sent twice. Slash commands are excluded: they
  start no turn and may leave a picker open that Enter would confirm. A
  prompt that is still not seen to go through is recorded once as
  `prompt.unconfirmed`.

### Codex's brief behind its folder-trust question (seen 12 Dec 2026, codex-cli 0.177.3, built-in terminal host)

The built-in host reads a fresh Codex `idle` from its window title
(`title_idle`) before Codex draws its folder-trust question, so in a folder
Codex has not trusted the brief is typed into a screen that turns into the
question (`blocked`). Codex usually keeps that text: in two of three runs
its session log shows the brief submitted 0.4 to 0.5 s after "Trust and
continue". In the third, on a machine busy with `make race-changed`, Codex
came up idle with an empty input box: no turn started and no rollout was
ever written. Right after the answer the host read Codex `working` while it
set up, so the answer settled the task `running` without the after-answer
watch, and the idle that followed 0.9 s later settled it in `review`.

Delta Agent now starts the watch (`afterDialog`) whatever status the answer
leaves, `working` included, and for an answer given in the terminal on
herdr's `working` as well as its `idle`. On Codex the watch presses Enter
only for a brief still in the input box (the rows from the last `›`), takes a
brief echoed above the box as sent, and types the brief once more when Codex
stays idle for 3 s (`briefLostHold`) with the box drawn and the brief in
neither place, unless a rollout of the checkout begun since the run started
already holds the brief (`FindCodexSessionByPrompt`). It is typed again at
most once per run (`prompt.retyped`), and the conversation keeps one copy.

The host no longer reads that idle: a fresh Codex now reads
`unknown` until its folder-trust question shows (`blocked`, so the brief
waits for the answer) or its configured session does (see "Codex's launch
box is not idle" under "The built-in terminal host"). The recovery stays for
a host started before that change, which keeps its old rules.

### Arrows on Claude's folder-trust dialog (verified 27 Nov 2026, Claude Code 2.1.332, herdr 0.9.5)

The folder-trust dialog lists "No, exit" first and highlighted, then "Yes, I
trust this folder", so answering yes takes one `down` before Enter. The list
wraps: `down` on "Yes" goes back to "No, exit", and `up` on "No, exit" goes to
"Yes". An arrow repeated because the screen had not redrawn yet therefore lands
on "No, exit", and Enter there exits Claude. Delta Agent sends each move once
(`focusOption`). `agent.get` stayed `blocked` in all 60 samples taken while
arrows redrew the dialog, so herdr does not flicker to `idle` on a redraw.

### Questions herdr reports as idle (verified 26 Nov 2026, Claude Code 2.1.332, herdr 0.9.5)

When a CLAUDE.md that Claude loads imports a file from outside the working
directory (for example a nested repository whose parent's CLAUDE.md says
`@AGENTS.md`), Claude starts by asking "Allow external CLAUDE.md file
imports?" with "No, disable external imports" (highlighted) and "Yes, allow
external imports" under it and an `Enter to confirm · Esc to disable` hint.
herdr has no detection rule for it: `agent.get` reports `idle` (`done` until
the pane is seen) the whole time (`agent explain`: `rule: none`,
`default_known_agent_idle_fallback`), so `agent.prompt` is not refused with
`agent_blocked`. Text typed while the question is up is thrown away and its
Enter picks the highlighted default "No"; text typed before the UI started
waits behind the question and shows in the input box once it is answered,
where the Enter of a stalled prompt recovery would otherwise have answered
"No" first. In a folder Claude has not seen it comes right after the
folder-trust dialog, which herdr does report `blocked`; a prompt typed before
the UI started waits behind both. Claude does not ask inside its own
temporary folder, and stores the decision per project in `~/.claude.json`
(`hasClaudeMdExternalIncludesApproved`, `hasClaudeMdExternalIncludesWarningShown`).

A local manifest override closes the gap on one machine (verified 26 Nov
2026, herdr 0.9.5). `~/.config/herdr/agent-detection/claude.toml` replaces the
whole remote Claude manifest rather than adding to it, so the file is a copy of
`~/.local/state/herdr/agent-detection/remote/claude.toml` with this rule
appended:

```toml
[[rules]]
id = "external_imports_prompt"
state = "blocked"
priority = 980
region = "after_last_horizontal_rule"
visible_blocker = true
contains = ["allow external claude.md file imports?"]
any = [
  { contains = ["enter to confirm"] },
  { contains = ["esc to disable"] },
]
```

`herdr server reload-agent-manifests`, run once per herdr session, loads it
without a restart. The question then reads `blocked` (`agent explain`:
`rule: external_imports_prompt`), `agent.prompt` is refused with
`agent_blocked`, and the agent reads `idle` again once the question is
answered. Delta Agent then handles the question through its normal dialog flow.
Text quoting the question in the conversation stays `idle`, because the rule
only reads below the last horizontal rule. While the file exists herdr
ignores remote Claude manifest updates (`herdr server agent-manifests` shows
`local_override_shadowing_remote: true`), so rebuild it when
`cached_remote_version` moves past `active_version`, and delete it once herdr
ships its own rule. `delta-agent doctor` reads `herdr server agent-manifests
--json` and warns in both cases: an override behind the downloaded version,
and downloaded rules (`remote/claude.toml`) that contain the question's text. The screen reading below stays for machines without the
override.

The platform looks for a question herdr does not report: options the parser
reads with an Enter or Esc key hint within three lines under them
(`prompt.Asking`). A list without a hint, such as the input box or a
slash-command picker, is not one. It reads the `visible` screen for one:

- before it types any prompt, the brief or a follow-up, and before a stalled
  prompt gets an Enter. A follow-up that meets a question is refused with
  `409`, not held;
- when an answered dialog is replaced by another while herdr reads idle;
- after a dialog is answered (through Delta Agent, keys or the terminal) with
  the agent idle, until the agent's transcript echoes the initial prompt
  (`afterDialog`, up to 90 s). A brief typed before the UI started shows in
  the input box once the startup dialogs are done; this watch gives it one
  Enter when the screen showing it has settled. A stalled-prompt recovery
  cannot: it stops at the first dialog, which it takes for the prompt's own.
  The task stays `running` while this watch runs (herdr's `idle` is held),
  and settles from the agent's status when the watch ends.

- before an idle agent's turn settles into `review`, whichever path settles
  it: the status event, the end of the wait for the prompt or a restart
  (`parkIfAsking`). A reply can look like a list with a hint, so here a dialog
  counts by itself only when it is a question in the form its agent draws them
  (`prompt.Question`), or any dialog of Antigravity CLI. Otherwise the agent's
  own log decides (`transcript.OpenCalls`): a question call without a result
  parks the task, also when the parser cannot read the screen. When the log
  shows such a call after the task settled, the task is looked at once more.

A question that is found parks the task in `needs_input` with the dialog
(`dialog.unreported` on the timeline), the brief is held, and follow-ups get
`409` until it is answered. An answer through `POST /api/tasks/{id}/answer`
works although herdr never reported `blocked`; then the held brief is typed,
or the waiting prompt gets its Enter. An answer in the terminal sends no
event: a held recovery reads the screen every second, and otherwise the next
idle observation (event or the 20 s sweep) reads it before it would settle
the task. Either records `dialog.closed` once the question is gone.

### Codex's questions in passing (verified 25 Dec 2026, codex-cli 0.180.0)

Codex has two question tools. It waits on `request_user_input` (`Question 1/2
(2 unanswered)`), and the task needs input. `request_user_input_async` returns
`{"accepted":true}` at once and Codex works on; the terminal shows it above the
input box and drops it after 30 seconds or when the turn ends:

```text
• Queued follow-up inputs
  ? 1 question · 11s
    shift+← to answer
```

Codex titles its window `[ ! ] Action Required` meanwhile, so herdr reports
`blocked` for an agent that works. Delta Agent reads the screen for that row
(`prompt.InPassing`) and takes the agent as working; the built-in host does so
itself. herdr sends no event when an approval comes up in that time, because
the status stays `blocked`: the 20 s sweep finds it. The question stays
answerable in the web app after the turn, as an ordinary message.

### The notes of Codex's questions (verified 25 Dec 2026, codex-cli 0.180.0, built-in terminal host)

Codex closes the options of `request_user_input` with its own row "None of the
above". Seen with the real CLI on a scripted local model:

- `tab` opens the notes under the options, on any row, and moves no highlight.
  An empty field shows a dim `Add notes`; the hint row becomes `tab or esc to
  clear notes | enter to submit answer`. `esc` there clears and closes the
  notes, and does not dismiss the question.
- `enter` with a note sends both: `["None of the above", "user_note: …"]`.
- `enter` on "None of the above" without a note opens the empty notes first. A
  second `enter` sends the row alone. Other rows are sent at once.
- More than 1000 characters that arrive at once show as `[Pasted Content 1649
  chars]`, sometimes after the first few characters. Codex sends the full text.
- A long note scrolls: the field shows its end only.

### Claude's questions with checkboxes (verified 25 Dec 2026, Claude Code 2.1.358, herdr 0.9.5)

2.1.358 draws the questions of `AskUserQuestion` in a new form, with a footer
that follows the highlight:

| Highlight on | Footer |
| --- | --- |
| an answer to pick | `↑/↓ to navigate · enter to select · esc to cancel` |
| a checkbox | `↑/↓ to navigate · space to toggle · esc to cancel` |
| own words, one answer | `↑/↓ to navigate · enter to submit · ctrl+g to edit in nano · esc to cancel` |
| own words, checkboxes | `↑/↓ to navigate · enter to confirm · ctrl+g to edit in nano · esc to cancel` |
| `Submit` or `Next` | `↑/↓ to navigate · enter to confirm · esc to cancel` |

herdr's `live_blocked_form` rule wants "enter to select" or "enter to confirm",
so the second and third read `idle`, and a terminal host started before Delta
Agent had the rule does the same. A question with checkboxes opens on the first
one: without more, its task would go to review while Claude waits. The look at
the screen before a turn settles (`parkIfAsking`, above) parks it.

### OpenCode before its composer takes input (verified 1 Dec 2026, OpenCode 2.0.32, and 2 Dec 2026, OpenCode 2.4.3, herdr 0.9.5)

A fresh `opencode --session <id>` draws its prompt box and status bar first and
reads input only once it has synced the session's directory from its server,
which shows as the agent and model row (`Build · <model>`) at the bottom of
the box. herdr reports the agent `idle` as soon as it sees the process, 4 to
25 s before that row in the smoke runs, and a brief typed then is lost
without `agent_prompt_stalled`.

The sync can also fail. With `--standalone` each run starts its own OpenCode
server, whose per-directory plugins took 2.5 to 20 s to activate on this
machine, and the TUI's first request waits 5 s for them before the server
answers 503 ("Location plugins did not finish activating"). OpenCode then
shows "Session location unavailable … Choose another directory to continue
this session" with one action, `Choose directory`, in place of the composer.
herdr reads it `idle`, and so does the built-in host once the screen has been
quiet for 8 s. Text typed there is thrown away and its Enter opens the
"Worktrees" picker, whose first entry is the session's own directory under
"Current" (marked `●`, highlighted). Enter on it moves the session onto the
directory it already has (`session.move`, "↳ Moved to …" in the transcript),
which syncs again and brings the composer back with the same session and
model. Any other entry would move the session out of its worktree.

So before the brief of an OpenCode run (`awaitOpenCodeComposer`, using
`prompt.OpenCodeStartupScreen` on the `visible` screen) the platform:

- waits up to 60 s for the agent row and status bar to show for 1 s;
- answers the location screen with Enter and then Enter on the picker's
  `● ` entry under "Current" (`agent.recovering` on the timeline), up to five
  times; a picker without that entry is closed with Esc after 10 s;
- fails the start with `agent_location_unavailable` when the screen cannot be
  recovered;
- types the brief anyway when neither the composer nor the location screen
  showed in time (`agent.ready_unconfirmed`), leaving it to the stalled
  prompt recovery.

OpenCode 2.4.3 draws the composer, the location screen and the picker's
title and key hints the same way (the hints are reordered). Before the
composer it can show "Connection lost… Reconnecting to the server
automatically." for a few seconds, which counts as still loading. Its picker
marks the session's own directory `▪ ` instead of `● ` and draws the selection
as a `┃` bar in front of an entry, so that entry counts only while the bar is
on it. When the directory is gone, 2.4.3 first lists it under "Current" from
its cache and drops it on refresh about a second later; Enter on that stale
entry shows a "Failed to move session · Directory does not exist" toast over
the location screen, which is the next attempt. The smoke runs of 2 Dec did
not hit the 503, so whether a slow plugin activation still draws the
location screen on 2.4.3 is unverified.

## Reading output

`agent.read` sources: `visible`, `recent`, `recent_unwrapped`, `detection`.

Prefer `recent_unwrapped` for transcripts; it joins soft wraps. Agents that use
the alternate screen do not put scrollback into the host buffer, so a larger
`lines` value cannot recover rows that left the alternate screen. This is why
native transcripts are the primary conversation source and terminal reading is
only a fallback.

Styling is chosen with `format`: `"text"` (the default, escapes stripped) or
`"ansi"` (SGR kept). Protocol 22 ignores `strip_ansi`. The dialog parser needs
`ansi`: OpenCode marks its selected button only by colour, and Claude and Codex
dim descriptions and gray out unselected rows.

While a full-screen agent is `blocked`, herdr refuses `recent` and
`recent_unwrapped` with `agent_not_idle` ("use --source visible"). Dialogs are
therefore read with `source: "visible"`.

## Safety

- Never stop or kill the server from a client. `herdr server stop` terminates
  every pane process in that session.
- Never close workspaces the platform did not create. We own labels starting
  with `task-` in the configured session only (`delta-agent` by default).
- One delta-agent server per session. Reconcile closes `task-*` workspaces its
  database does not own, so `serve` holds an exclusive flock on
  `$XDG_CACHE_HOME/platform/herdr-<session>.lock` (and on `<db>.lock`) and
  refuses to start when another server holds it.
- Treat a missing method or protocol mismatch as a hard error for request
  handling; do not retry that call. The reconnect supervisor keeps the client
  not-ready rather than pretending the session is usable.

## The built-in terminal host (`[runtime] backend = "direct"`)

`internal/termhost` serves the part of this protocol that `internal/herdr`
uses, over its own unix socket (`<data dir>/host.sock` by default), so the
same client drives it unchanged. `delta-agent host` runs it as a detached
process; `delta-agent serve` starts it on demand (`herdr.Config.ServerArgs`,
`LogPath`, `ReplaceStaleSocket`) and runs it in a transient systemd scope
under `deltaagent.slice` when task scopes are on. Settings can switch between
this host and herdr live while no task is active (see `internal/runtimebackend`
and `orchestrator/runtime_switch.go`). Verified 30 Nov 2026 with
Claude Code 2.1.332 and OpenCode 2.0.32, and 6 Dec 2026 with codex-cli 0.174.0.

What it implements:

- Methods: `ping` (protocol 22, `capabilities.host = "platform"`, and
  `capabilities.build`, below),
  `session.snapshot`, `workspace.create|close|list|rename`,
  `pane.process_info|send_input|send_text|read|set_size`,
  `agent.start|list|get|read|send_keys|prompt|wait`, `notification.show`
  (`notify-send` when installed) and `events.subscribe` for
  `pane.agent_status_changed`. Anything else is `unknown_method`.
- One method herdr does not have: `pane.attach`, which `delta-agent attach`
  uses. Params `{"target", "rows", "cols"}`: the target is a live agent name,
  a pane id or a workspace label (of several workspaces with that label, the
  newest with an agent), the size is the client's view. The answer is
  `{"type":"pane_attached","pane_id","workspace_id","label","rows","cols"}`;
  the connection then stays open like a subscription. The host sends
  `{"event":"pane.frame","data":{...}}` when the screen, the agent's status
  or the view size changes (checked every 30 ms, held while a synchronized
  update is open, up to 1 s): the rows that fit, rendered in the `ansi`
  format and clipped to the client's columns, the first row's index (`top`;
  a shorter view shows the bottom of the screen, down to the cursor or the
  last row drawn), the cursor position and visibility, the input modes
  (`app_cursor`, `bracketed_paste`), the pane's size and the agent's kind,
  name and status. The client sends lines of
  `{"input":"<base64>"}`, written to the pane as typed under the same lock as
  prompts, and `{"rows","cols"}` when its terminal is resized. A closing pane
  sends `{"event":"pane.closed","data":{"pane_id","reason"}}` and ends the
  connection.
- **Its build, and retiring an idle host.** A running host keeps the binary
  it started from: a rebuild, or a restarted server, changes nothing inside
  it, and stopping it ends every agent in it. `ping` therefore reports
  `capabilities.build = {"id", "built", "started"}`: the first 16 hex digits
  of the SHA-256 of its executable (read from `/proc/self/exe`, which still
  opens the replaced file), that file's modification time, and when the host
  started (`internal/buildid`). The server compares it with its own build:
  equal ids are the same code, a different id built earlier is `older`, any
  other `other`; a host that reports no build predates it and counts as
  `older`. A second Platform-only method, `host.retire` (no params, answered
  `{"type":"ok"}`), makes the host exit, but only while it has no workspace
  and none is being created; otherwise it answers `busy`, and from the moment
  it agrees it refuses `workspace.create` with `shutting_down`. It stops
  listening once the answer is written, removes its socket and exits.
  `herdr.Client.RetireHost` calls it; herdr answers `unknown_method`.
- One tab and one pane per workspace. Ids follow herdr's shape (`w1`,
  `w1:t1`, `w1:p1`), numbered from 1 for each host process, so a run's pane
  id means something only in the runtime it ran in. Runs record
  `herdr_session = "platform/host"` (a slash cannot occur in a herdr session
  name), and boot reconcile never attaches a run recorded under another
  session.
- Each pane runs the user's shell (`$SHELL`, else bash) interactively on a
  pseudo-terminal of its own;
  `agent.start` types the agent's command line at the prompt, and the agent
  counts as running while its process group owns the terminal (`TIOCGPGRP`).
  When the shell gets the terminal back, the agent has exited and is no longer
  listed. The environment loses the variables of whatever terminal or agent
  session started the host (`CLAUDECODE`, `CLAUDE_CODE_*`, `HERDR_*`,
  `KITTY_*`, `DELTA_AGENT_*`, …) and task-scope wrappers on `PATH`.
- Screens are kept by `internal/vt` and read back in herdr's `text` and
  `ansi` formats; the captures in `internal/prompt/testdata` round-trip
  through `Visible(true)` byte for byte. `visible` and `detection` read the
  screen, `recent` and `recent_unwrapped` the scrollback plus the screen.
- Status comes from per-agent screen rules (`status.go`): a spinner or
  interrupt hint is `working`, a dialog footer is `blocked`, the agent's own
  input box is `idle`. Classification waits while a synchronized update
  (DECSET 2026) is open, for up to 1 s. Leaving `working` or `blocked` for
  `idle` needs 300 ms of the idle screen.
- Error codes the orchestrator relies on: `agent_not_ready`,
  `agent_blocked`, `agent_pane_busy`, `agent_prompt_stalled` (no `working` or
  `blocked` within 5 s of the prompt's Enter, or the prompt still in Codex's
  input box when the status settled), `pane_not_found`,
  `workspace_not_found`, `agent_not_found`, `timeout`.

Where it deliberately differs from herdr 0.9.5:

- **The agent's own process starts the run.** A shell prompt hook (`git
  status`, direnv) can own the terminal between the typed command line and
  the agent. A foreground job whose name is the agent is taken at once;
  another job must hold the terminal for 2 s before it counts, and if such a
  guessed job returns before an agent UI was seen, the host keeps waiting
  instead of ending the run.
- **No early idle.** An agent reads `unknown` until its own input UI was
  recognised once, and `agent.prompt` answers `agent_not_ready` until then. A
  startup dialog answered before that (Claude's folder trust) is followed by
  `working` while the agent sets up behind it, for up to a minute, then
  `unknown`. Claude Code restarts behind its trust dialog and runs its
  SessionStart hooks before it can read a prompt; herdr reports it idle 0.3 s
  after the dialog closes, which is what `awaitScreenSettled` and the stalled
  prompt recovery exist for.
- **No SessionStart hooks.** Herdr learns a fresh Codex session id from the
  hook in `~/.codex/hooks.json`; the host installs no such hook and codex
  picks its own id. Delta Agent therefore matches a session-less codex run to its
  rollout by the brief it typed (`transcript.FindCodexSessionByPrompt`). A
  prompt whose Enter a startup redraw swallowed is reported
  `agent_prompt_stalled` when Codex's input box still shows it after the
  status settled, so the orchestrator presses Enter again instead of treating
  the idle screen as a finished turn. The orchestrator makes the same check
  itself (`promptLeftInInput`), because a running host keeps the code it
  started with: a host started before that check answers the prompt as
  delivered.
- **Antigravity CLI follows herdr's `agy` rules.** Permission, file access,
  question and trust dialogs are `blocked` by their footer rows (including the
  legacy permission wording, and `yes, allow access` / `no, deny access` with
  `navigate` and `esc to can`), working turns by the `─… esc to cancel` footer
  or a braille spinner, and idle by the open slash menu (`navigate · enter
  select · tab complete`) or the `? for shortcuts` footer. The host installs
  no hooks,
  so a fresh agy run has no session id; Delta Agent matches it to its
  conversation by the typed brief (`FindAgySessionByPrompt`), and
  `sessionFromArgs` reads `--conversation`, `--resume` or `-r` from a resumed
  run's arguments.
- **OpenCode is idle only once its box names the agent and model** (`Build ·
  <model>` on the box's last row). The box is drawn about 2 s before OpenCode
  reads from it, and an Enter sent earlier is swallowed. A spinning session
  header (`⠙ New session`) already reads `working`, before the interrupt hint.
- **Claude's title alone is not idle.** Claude sets the `✳ Claude Code` title
  about a second before it draws its UI, so the title and OSC 9;4 progress
  rules apply only once the input box is on screen.
- **Codex's launch box is not idle** (codex-cli 0.177.3). The window
  title says nothing: the shell names it after the command line
  (`codex --no-daemon`) before Codex draws, and Codex keeps it that way when
  its `[tui] terminal_title` is empty. About 80 ms after launch Codex draws
  its `› Ask Codex to do anything` box with only `? for shortcuts` under it,
  then decides whether to ask about folder trust: in a git folder it has not
  trusted, the question replaces that box about a second later. The first
  idle (`composer_idle`) needs the box of a configured session, whose footer
  says more (`← for agents`, the context left or the configured status line);
  the bare box is an early idle that counts only once the UI was seen, or
  after it has been quiet for 10 s (`codexQuiet`), so a footer these rules
  miss delays a start instead of holding it. Captures:
  `codex_startup_splash`, `codex_idle`, `codex_idle_footer`;
  `TERMHOST_LIVE=codex go test -run TestLiveCodexLaunch ./internal/termhost`
  starts the installed Codex in an untrusted folder and checks the order.
- **Antigravity CLI is silent at launch** (agy 1.6.4). On a busy machine it
  drew nothing for some seconds, and a brief typed by then was only echoed by
  the terminal. A screen the rules do not know therefore counts as ready only
  once Antigravity CLI drew something and was quiet for 10 s (`agyQuiet`).
- **Closing a pane is gentle.** Its processes get SIGHUP, then SIGTERM after
  10 s and SIGKILL after 30 s. Claude Code records a fullscreen start that
  ended without its exit handlers in `~/.claude.json`
  (`fullscreenBootPending`, `fullscreenBootStrikes`) and turns fullscreen off
  for the user, in every session, after two; a quick SIGKILL during the
  first ten seconds caused one such strike while this host was developed.
- **Panes can be resized**, which herdr's API cannot do: herdr's
  `pane.resize` moves a split (`direction`, `amount`). The host's
  `pane.set_size` (`{"pane_id", "rows", "cols"}`, answered with
  `{"type": "pane_size", "pane_id", "rows", "cols"}`) sets the
  pseudo-terminal's size, so the foreground job gets SIGWINCH and redraws,
  and the emulator's screen, truncated or padded rather than reflowed.
  `herdr.Client.PaneSetSize` calls it; herdr itself answers
  `unknown_method`. Rows must be 10 to 500 and columns 40 to 1000
  (`termhost.MinRows` … `MaxCols`, the same bounds as `host_rows` and
  `host_cols`), else `invalid_params`. The last call wins, and new panes
  start at the host's size (`host_rows`, `host_cols`, 40 by 120 by
  default), which `ping` reports in `capabilities.rows|cols`. Verified 1 Dec
  2026 with Claude Code 2.1.333: idle at 40 by 120, resized to 30 by 80 and
  to 50 by 200, it redrew to each width and stayed `idle`.
- Attach (`delta-agent attach`, `pane.attach` above) renders the host's own
  copy of the screen instead of passing the agent's output through, so the
  agent's terminal queries are answered once, by the host, and never by the
  attached terminal. It has no scrollback, and mouse input is not passed on.
