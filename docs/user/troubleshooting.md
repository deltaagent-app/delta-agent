# Troubleshooting and FAQ

Start with `delta-agent doctor` (or **Settings → Health**). It runs the same
checks the server does and names the exact fix for missing requirements,
runtime problems, signed-out agents and locked keys. Most blockers also
explain themselves where they stop you.

## herdr is missing or too old

Delta Agent requires herdr 0.9.0 or later (protocol 22) when the runtime
backend is `herdr`. An older herdr is refused: the dashboard, **Settings →
Runtime** and `delta-agent doctor` name its version, give the install
command and offer the built-in terminal host.

- **Install or update herdr** from
  [herdr's install page](https://herdr.dev/tui/docs/install/). The server
  must find `herdr` on its `PATH`, or at `[herdr] binary`.
- **After `herdr update`**, a running herdr server keeps its old version
  until it restarts, which ends the agents in it. `herdr update --handoff`
  tries to hand them over.
- **A newer herdr protocol** is used, and `delta-agent doctor` and
  **Settings → Health** warn about it because it was not tested.
- **Do not want herdr?** Switch to the built-in terminal host under
  **Settings → Runtime** (or `delta-agent config set runtime.backend=direct`
  and restart). The switch applies live once no task is active or starting.

Built-in host alternative: `delta-agent host status` inspects it and
`delta-agent host stop` stops it.

## No agent CLI is installed or enabled

The server starts without one: run `delta-agent` and follow the setup in your
browser. `delta-agent doctor` reports it as a failure because no task can run yet.

Only agent platforms that are installed, signed in and enabled are used.
Installed is not enough: enable each one in **Settings → Subscriptions**,
in the setup wizard, or with `[agents] allowed` in `config.toml`.

- Claude Code: `claude`
- Codex: `codex`
- OpenCode: `opencode`
- Antigravity CLI: `agy`

`delta-agent doctor` and **Settings → Subscriptions** show each CLI's
version against the range it was tested with and whether it reports signed
in. A version older than supported gets the update command. A version newer
than tested usually works but is marked; [Compatibility](/docs/compatibility.md)
lists the tested ranges.

## An agent CLI is not signed in

Sign in with the CLI itself in the environment where it runs:

```bash
claude auth login
codex login
opencode auth login
agy login
```

Where you sign in depends on where the agent runs:

- **On this machine as you** (the default): your own `~/.claude`,
  `~/.codex`, OpenCode config or `~/.gemini`. Additional Claude accounts use
  their own config directories, can share one when each has an API key stored
  in Delta Agent, or can have no directory and run only on a stored API key.
- **Agent user** (`[agent_user]`): sign in as that account, for example
  `sudo -u delta-agent-runner -i`, then run the CLI. The account has its own
  logins and does not inherit yours. For Claude, `delta-agent agent-user login`
  does this, with `--account <name>` for an added account.
- **Containers** (`[container]`): use
  `delta-agent container login <claude|codex|opencode|agy>`. The container
  has its own home. An added Claude account signs in there with
  `delta-agent container login claude --account <name>`. One with an API key in
  Delta Agent needs no container login; see
  [Signing Claude Code in](/docs/user/concepts/sign-ins.md#signing-claude-code-in).
- **A project with the sandbox on**: an error that says an agent has no sign-in
  for the sandbox names the command that fixes it,
  `delta-agent container login <agent> --sandbox`. The container home's sign-in
  does not count there.

Delta Agent can also hold API keys for Claude, Mistral, Gemini and OpenCode
Go so the same account works across runtimes. Open **Settings →
Subscriptions → Advanced → Sign-ins** and store the key there; values are sealed and
write-only.

## A dialog is not recognised

When the agent is waiting at a dialog Delta Agent cannot parse, the bar says
**Not recognised**. It shows the screen with raw keys to answer it yourself:
`Esc`, `Enter`, arrows, digits, or a key sent by name. This is most often
because the agent CLI version is outside the tested range, or because the
screen is a new kind of prompt.

- Press **Capture screen** to download a JSON file with the screen, the CLI
  version and what Delta Agent read (secrets masked). Attach it to a
  [bug report](/docs/user/getting-started/help.md#report-a-problem).
- Antigravity CLI uses the generic parser for its dialogs, and approval
  rules cannot match its requests yet; answer those dialogs manually.
- If an answer returns `409 dialog_changed`, the agent moved on before the
  answer landed. Delta Agent refreshes the task; read the new state and
  answer again.
- Raw keys are fire-and-forget: the task follows the next status event or
  sweep. If a TUI ignored the keys, the task stays `needs_input` until it
  moves or you send the right key.

## The built-in terminal host is stale

The built-in terminal host is a detached process and keeps the code it
started with. After replacing the Delta Agent binary or restarting the
server, the rail footer may say "older than the server", and
`delta-agent doctor` and `delta-agent host status` warn.

The server replaces the host by itself only when the host reports its build
and has no workspace at all (no task in it, not even one in review). A host
from an older build that reports no build waits for you:

```bash
delta-agent host stop    # only when no task needs the agents in it
```

Stopping the host ends every agent in it. The next task (or server start)
launches a host from the current binary. Check `delta-agent host status`
again after the next run. `delta-agent attach` from an older host may answer
`unknown_method`; stopping the host once no task runs fixes that too.

## A task or the queue is stuck

### The queue is paused

Check the top bar or run `delta-agent pause status`. With a pause active the
queue starts nothing, schedules skip due runs, triggers that start tasks
skip their fires, and subtask blocks are refused. Resume with **Resume** or:

```bash
delta-agent resume [--project ID|NAME|PATH]
```

A project pause and a global pause are independent: resuming a project leaves
a global pause on. See
[Pause and stop everything](/docs/user/concepts/tasks.md#pause-and-stop-everything).

### The task waits for a plan limit or memory pressure

A task with a dashed **Waiting for reset** chip is held on its account's plan
usage. It starts on its own when the reset time passes or a fresh reading
shows headroom. **Start anyway** can start it once, after confirmation
(`409 usage_exhausted` unless forced). Check the usage bar and **Switch
subscription…** for another account or platform. To let a project go past the
limit on paid credits, tick the plan under **Use extra usage** in **Project
cost controls**. A task saying **Waiting for
memory pressure to ease** is held until the machine (or a connected runner)
has headroom. See
[Limit-aware queue](/docs/user/concepts/usage-limits.md#limit-aware-queue).

### The task is `waiting`

`waiting` means the agent's turn settled but background work it started (a
background shell, `Monitor`, async subagent) or delegated subtasks are still
running. The task page lists each job or subtask. It moves to `review` when
they end. **Mark done** on a waiting task asks first because closing the
workspace ends its background work.

### A dialog is open or the agent is stuck

A task in `needs_input` is waiting for your answer; see
[A dialog is not recognised](#a-dialog-is-not-recognised). If no task is
active, inspect the runtime with `delta-agent doctor` and
`delta-agent host status` (or check herdr). `Retry` resumes the session where
the platform can, or starts fresh once. **Stop** ends the run.

### The secrets key is locked

When the secrets key is locked, tasks that need a secret or a connection wait
in the queue. Sign in with a passkey/password that opens the key, or let the
first operator-token request unlock it after start. See
[The secrets key is locked](#the-secrets-key-is-locked).

## You cannot sign in

Every API call needs a sign-in. On first start Delta Agent prints a one-time
link; if you missed it:

```bash
delta-agent token url     # one-time link, valid 15 minutes, run as the data dir's owner
```

Open the link once. It exchanges a code for the session cookie and shows the
operator token once; keep it in a password manager.

- **Lost or leaked token:** open **Settings → Access → New operator token**,
  or run `delta-agent token new` (`rotate`) and restart the server. The old
  token stops working, other browsers are signed out, and the secrets key is
  re-locked under the new token.
- **Sign-in link says it was already used:** the link works once. Print a
  fresh one with `delta-agent token url`.
- **Sign-in is off:** `auth = "off"` allows anyone on this machine to act as
  you; the server refuses to start exposed that way. Turn it on with
  **Settings → Access → Turn sign-in on**, or `delta-agent token new`, then
  restart. With stored secrets, first run `delta-agent secrets relock` with
  an empty second line to unlock the key.
- **Too many attempts:** ten wrong tokens from one address in 15 minutes
  return `429 too_many_attempts`; wait for the window to pass. Password and
  passkey attempts have their own limits.
- **Locked out of user accounts:** an admin resets with
  `delta-agent user passwd NAME` (works with the server stopped), or
  `delta-agent user role NAME admin` when the last admin is gone. A password
  set this way signs in once for 24 hours past passkey requirements, the way
  back in when a passkey or identity provider is unavailable. See
  [Passkeys and single sign-on](/docs/user/concepts/accounts.md#passkeys-and-single-sign-on).

## The secrets key is locked

`delta-agent secrets status` tells you whether the key file is locked.
Connection and secret values are sealed with it, so tasks that need one wait
until the key opens.

- **With `[server] token_sha256` (default):** signing in with the operator
  token opens it on the first authenticated request after a server start. If
  the server starts and you never sign in, the key stays locked. A task's
  run token cannot open it.
- **With user accounts and no `token_sha256`:** an admin signs in with their
  password or a passkey that opens it. If every admin loses their password,
  the stored values are lost; a password reset cannot recover them. Set
  `token_sha256` first when possible.
- **With a plaintext `token` or no token and no accounts:** the key is not
  protected from agents on disk; the Connections page says so.
- **Moving or restoring a backup:** the backup's sealed values open only with
  the same `<data dir>/secrets.key`, plus the operator token it is locked
  with. Keep a copy of the key file in a safe place if you move installations.
- **Re-locking:** `delta-agent secrets relock` reads the current token and a
  new token from stdin (an empty new token stores the key plain); with
  `--user NAME` an admin's password replaces the current token. Replacing the
  token also re-seals the key. Full details are in
  [Secrets key](/docs/user/guides/secrets-key.md).

## Tasks failed or the agent lost its session

`delta-agent doctor` checks git, each CLI, the runtime and the data
directory. Common causes:

- A task failed with `agent_exited` or `pane_lost` after a crash or OOM kill.
  Retry starts a new run; the task's conversation is preserved.
- An OpenCode run shows "Connection lost… Reconnecting to the server
  automatically." for good: its `opencode serve` died. Delta Agent notices
  within about three minutes and marks the run `failed/agent_server_lost`.
  Retry resumes the session.
- A task stuck at its memory limit is detected within about a minute and a
  half; Delta Agent lifts `memory_high` for that run and records what the
  kernel ended. Check the task's conversation and timeline.
- A Codex or Antigravity CLI run that cannot find its conversation log shows
  only a status line. Open the terminal drawer or attach to the session.
  Installing herdr hooks (`herdr integration install ...`) records the
  session id reliably.

## A folder's Git repository was changed

*The Git repository of this folder was changed* means that a task's folder no
longer leads to the repository it had when its task started, or that its Git
configuration got a setting that would run a program. Delta Agent then runs no
Git in the folder and starts no run in it. The message names the folder, the
reason and a file under `git-guard` in the data directory.

- You did not make the change: put the folder back as it was, or clean up the
  task's worktree and retry the task. Look at what the agent did first.
- You made it yourself, for example with `git init`, `git worktree move` or a new
  filter in `.git/config`: delete the file the message names. Delta Agent then
  takes the folder as it is.
- The message says that something *is a link that leads out of the Git folder*
  (macOS and older Linux kernels): Git would write through it. Remove the link,
  or put the files themselves there.
- The message says that a setting runs something *which an agent can change*:
  the program is a file in the repository or in a task's folder. Put a copy of it
  outside those folders and name that one in the setting.

With [container isolation](/docs/user/guides/container-isolation.md) or a
[separate agent user](/docs/user/guides/agent-user.md), no hook runs when Delta
Agent commits, merges or pushes, except Git LFS's. The server's log names each
one it left out. They still run for you and for the agent.

Git that Delta Agent runs there can write only in the repository, the task's
folder and a temporary folder, and so can a Git filter that it starts. One that
fails with *Permission denied* because it keeps a cache or a log in your
home folder needs another place for it: `$TMPDIR` works. Your credential helper,
ssh and GnuPG are not limited. This needs Linux 5.19 or later with Landlock.
Elsewhere Delta Agent looks for links that lead out of the Git folder before each
command, which does not stop an agent that adds one while Git runs.

## A task's commits are not on its branch

This is about a task in [the sandbox of a project](/docs/user/concepts/permissions.md#commits-of-a-task-in-the-sandbox).

- **The conversation names a commit that is kept apart.** The agent rewrote its
  branch or committed on another one. Choose **Compare and choose** above the
  message box, and use the commit or drop it. Until then the task is not merged
  or pushed.
- **The commits that were kept apart cannot be read.** The task ran on a runner
  that is not connected, or that has an older version. Connect or update it.
- **The conversation says that the commits could not be taken.** The message has
  the reason. They are still in the task's Git folder, and Delta Agent tries
  again every few minutes and when you open the changes. On a runner, it waits
  for the runner to connect.
- **The start says that a repository is not supported.** The message says what
  to change, such as a merge that is not finished, or has the command that makes
  a partial clone a full one.
- **Git says "Read-only file system" in a submodule.** A task in the sandbox
  cannot change one. See
  [Submodules in the sandbox](/docs/user/concepts/permissions.md#submodules-in-the-sandbox).

## A task does not start in the sandbox

This is about a project with [the sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project)
on, on a server without containers. Run `delta-agent doctor` first: the line about
the project's sandbox says what is wrong, with a command where there is one.

- **"AppArmor does not let bubblewrap make user namespaces"** (Ubuntu). Run the
  command doctor shows, then `delta-agent doctor` again. Delta Agent needs no
  restart. Advice elsewhere to set `kernel.apparmor_restrict_unprivileged_userns`
  to 0 works too, but takes the protection away from every program.
- **"is a snap, which cannot run in the sandbox"**. Install the agent's CLI, or
  the Node.js it runs on, without snap, and remove the snap or put the new one
  earlier on the server's `PATH`. Then restart Delta Agent.

## Known limits

- **Submodules.** Delta Agent's Git does not look inside them: a submodule on
  another commit is a change, uncommitted files in it are not shown.
- **Artifacts** are stored as HTML in SQLite (1.5 MiB each) and keep their
  newest 50 earlier versions as history. There are no binary attachments
  beyond images: image artifacts are limited to 10 MiB and must be PNG,
  JPEG, GIF or WebP. Global search covers tasks, messages, artifacts (their
  visible text), skills and memories. Task retention keeps artifacts even
  when their task row is deleted.
- **Built-in skills** are seeded only when their `builtin_key` is missing.
  Edits and archives are preserved, but a future content revision is not
  pushed into an existing row automatically; delete or archive and restore
  to pick up a new seed.
- **Shared-checkout Changes** cannot tell the task's edits from anyone else's
  beyond the *this task* tag. Snapshot trees are unreferenced, so `git gc`
  can prune one after about two weeks (the tab then says so). Runs started
  before this feature have no snapshot. Review comments live only in the
  browser that wrote them.
- **Remembered PR provider** choice lives only in the browser that made it.
- **Custom agent kinds and missing native logs** show no conversation, only
  a status message; watch them in the terminal drawer or attach to the herdr
  session. Antigravity CLI dialogs use the generic parser, and approval rules
  cannot match its requests yet.
- **Secret masking** keeps secrets out of context, timeline and API, and
  masks a value an agent prints wherever Delta Agent stores or sends it —
  but only an exact value (or an escaped one) or a known credential shape is
  recognised. An encoded, sliced or unfamiliar credential is stored as
  printed. The agent's own files are not touched: its native transcript under
  its home directory, and an artifact's source file in the checkout, keep
  what it wrote. Task briefs are not masked, because the agent needs them as
  written, and a value added as a secret after it was printed stays until
  `delta-agent secrets scrub` runs. Custom agent kinds without `protocol = "acp"`
  load API connections only, not MCP servers. Remote MCP servers that need an OAuth sign-in use
  the agent CLI's own flow; Delta Agent stores only static headers.
- **Review never auto-completes.** A settled turn stays `review` (or
  `waiting`) until a human acts. Exiting the agent does not auto-complete
  the task, and **Mark done** is the only completion path, except for
  [automation tasks](/docs/user/concepts/automations.md#automation-tasks-close-themselves),
  [an agent on Autopilot](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks),
  an agent you let [close tasks](/docs/user/concepts/agent-mode.md#let-an-agent-close-tasks-it-judges-done)
  and [questions about the code](/docs/user/concepts/agent-mode.md#ask-about-the-code). A rubric adds a
  second human gate: open criteria return `409 rubric_incomplete` until
  confirmed or explicitly forced. The checklist is the human's verdict, not
  the agent's self-report.
- **An issue stays in review after its task is done.** That is meant: a done
  task never closes its issue. Close it yourself, or let an agent
  [close issues it judges done](/docs/user/concepts/agent-mode.md#let-an-agent-close-issues-it-judges-done).
- **An agent says that it cannot push.** The reason stands in the thread. Often the
  task has changes that are not committed: ask the agent to have the task commit them. If
  the Git host refuses the sign-in or cannot be reached, sign in to `gh`, `glab` or `az`
  on the server, or fix the project's connection, and press **Try again** on the card. A
  self-hosted GitHub or GitLab on its own domain is not recognised: open the request
  from the task page, where you pick the provider. See
  [Let an agent push a branch](/docs/user/concepts/agent-mode.md#let-an-agent-push-a-branch).
- **Sign-in to a Git host did not answer in time.** The program that keeps the
  sign-in hangs, most often on a locked keyring, so pushes, requests and news about
  merges stop. On the machine that runs the task, unlock the keyring or sign in again
  (`glab auth login`, `gh auth login`, `az login`), then try again; on a shared server
  ask whoever manages it. **Settings → Health** warns about it for each HTTPS Git host
  of the projects on the server, and the warning goes at the next check once the
  sign-in answers. It does not look at remote runners, or at SSH keys. Checking asks the
  keyring, so a desktop may show its unlock dialog.
- **Learning proposals** depend on the agent emitting the exact fenced block,
  and a proposal is never accepted automatically. Dismiss is permanent per
  task; another task can propose the same fact again.
- **Rubric snapshots.** Criteria are snapshotted at creation. Editing or
  deleting the library row does not rewrite an existing task's review, and
  checks reset when a new attempt starts.
- **herdr control connections** are capped at eight simultaneous
  prompt/API operations. The `[queue]` limits bound active tasks (starting,
  running, needs_input) separately; a task in review or waiting keeps its
  pane but holds no slot; `concurrency_warning` is only an advisory about
  multiple tasks sharing one checkout.
- **Answer delivery** can still return 409 if the TUI ignores the keys or
  its highlight cannot be read. Raw keys are fire-and-forget; the task
  follows the next status event or sweep.
- **SSE is a notification stream with no replay log.** A reconnect always
  triggers a full resync rather than an incremental replay.
- **Rate limits:** sign-in is limited (five failed passwords per username in
  15 minutes, ten passkey and single sign-on starts a minute per client
  address); other API routes have no general rate limiting. The server binds
  to localhost by default; remote access needs a token and HTTPS, and is a
  setting, not a default.
- **Retention deletes history permanently.** It only touches terminal tasks,
  but a backup is still the only undo (`delta-agent restore`).
- **Downgrades** need the pre-migration backup: an older build refuses a
  database a newer one migrated, and restoring the copy loses what changed
  since. Pre-migration copies are compressed `.db.zst` archives; restore
  them with this build's `delta-agent restore`.
- **The built-in terminal host** runs on Linux and macOS. It reads status
  off the screen with rules written for the current Claude Code, Codex,
  OpenCode and Antigravity CLI UIs: an unrecognised screen reads `unknown`
  (the task warns), an OpenCode one counts as idle after 8 s of quiet, and a
  custom kind after 1 s. Its terminals keep the size the host started with
  unless a client resizes them, so `delta-agent attach` from a smaller
  terminal shows part of the screen unless given `--resize`; attach has no
  scrollback or mouse input. Codex was last run against it live with 0.179.0.
- **Remote herdr** (`[herdr] remote`) is experimental: transcript discovery
  and binary checks happen on the Delta Agent host, while the agent may run
  elsewhere.
- **Fast turns** can outrun herdr's activity sampling
  (`agent_prompt_stalled`). The prompt is delivered and treated as
  unconfirmed, never blindly resent. When the agent is still idle afterwards
  (an Enter swallowed while it redrew), one Enter is pressed; the text is
  never retyped. A fresh Claude reads idle before its UI exists while its
  SessionStart hooks run, so an unsent initial prompt is watched for up to
  90 s and sent once the screen shows it. A Codex prompt answered as
  delivered while its text still sits in its input box is recovered the same
  way. The one exception to "never retyped": a Codex brief typed into its
  folder-trust question (the built-in host reads a fresh Codex idle before
  the question is drawn) that is gone once the question is answered, with
  Codex idle at an empty input box for 3 s and no session log holding it, is
  typed once more (`prompt.retyped`). See `docs/notes/herdr.md`.
- **Remote runners** have their own limits; see
  [Remote runners](/docs/user/guides/remote-runners.md).
- **Windows** works only inside WSL 2 (experimental) or the container image; native
  Windows is not supported.
