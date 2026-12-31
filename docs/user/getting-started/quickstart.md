# Quickstart

```bash
delta-agent            # http://127.0.0.1:8789
delta-agent doctor     # optional: checks git, the agent CLIs and the runtime, and names any fix
```

The first run creates `~/.config/delta-agent/config.toml` and `~/.local/share/delta-agent/delta-agent.db`, and starts what holds the agents' terminals: the built-in terminal host on Linux and macOS, a headless herdr session named `delta-agent` elsewhere.

No agent CLI installed yet? Start anyway: setup shows how to install one.

The first start also makes an **operator token** and opens a link that signs
your browser in. Over SSH, without a desktop or with `--no-open` it only prints
the link:

```text
Delta Agent asks for a sign-in. Open this link to sign your browser in:

  http://127.0.0.1:8789/#token=pll_…
```

Open it once (it works one time, within 24 hours). The page shows the token to
keep in a password manager; Delta Agent stores only its SHA-256. Every API call
needs a sign-in from then on, so another program on the machine, or an agent
that leaves out its own task token, gets `401` instead of your rights. Lost the
link or the token? `delta-agent token url` prints another link. See
[Signing in](/docs/user/concepts/accounts.md#signing-in) for this and for switching it off.

With no active project an admin starts in the setup wizard, described below. **Agent**
is one click away at the top of the page: ask a question, or pick
**Brainstorm**, **Draft a report** or **Analyse** to start the message for
you. The first message creates a private thread named after it, and the
reply streams in. Enter sends, Shift+Enter starts a new line and Esc stops
a reply. When Agent asks a clarifying question, click a suggested answer to send it, or type
your own. A draft stays in this tab across refreshes and mode switches
until you sign out or close the tab; a message that could not be sent waits
there too and is never sent twice. **File in Work** under a reply turns
what it recommends into issue drafts for a project you operate with Issues
on: one files into triage after a few seconds you can undo, more open a
preview to edit first. The reply then shows each issue's status in Work.
**Reports** in a thread's header turns the conversation into a private
report (summary, evidence, tables, uncertainties, recommended actions) you
correct section by section, with every save kept as a revision you can
restore; copy or download it as Markdown, or file one of its actions in
Work without sharing the rest.
Once an admin sets up
[dictation](/docs/user/guides/voice.md), the microphone beside Send turns
speech into text you edit before sending, and a reply's speaker button
reads it aloud. Replies need Claude enabled under
**Settings → Subscriptions** and a
[supported Linux host](/docs/runtime-model.md#private-agent-turns).

Choose **Work** for projects, tasks and Git. To switch back on a phone,
use **More → Switch to Agent**. The browser remembers your mode per account.
An existing project defaults to Work. Opening a link or going Back or
Forward takes you directly to that page.

The setup wizard takes you to a reviewed first task without editing
config.toml.

1. **Agent CLIs.** Delta Agent finds `claude`, `codex`, `opencode` and `agy`, shows each
   one's version against the range it was verified with and whether it is
   signed in, with the exact command to install or sign in (copyable), and
   enables the ones you tick. Run the command in a second terminal and come
   back: the page checks again by itself, or choose **Check again** beside the
   command. Nothing installed yet? **Look around the demo**
   instead (see [Try it without your own code](/docs/user/getting-started/sample-and-demo.md)).
2. **Where agents run.** It checks the current runtime live, recommends the
   built-in terminal host or herdr, and says what herdr adds and whether yours
   is missing or too old; one click switches.
3. **Access and permissions.** It says whether the API asks for a sign-in,
   with a button that turns it on when not, how other devices reach Delta Agent,
   and sets the permission mode for the project and whether tasks get their
   own worktree.
4. **What to show.** The [modules](/docs/user/concepts/modules.md#modules). All are on; untick
   what you do not want.
5. **Your first project.** A folder on this machine, a repository URL it
   clones for you, or a **sample project** Delta Agent makes for practice.
6. **Your first task.** A harmless suggested brief ("explain this
   repository's structure", told not to change anything), or on the sample
   project one of its practice briefs. A short guide on the task page then
   follows it through running, needs input, review and done, and says what to
   do at each.

When this first setup ends, a **tour of Work** opens over the page. It dims the
page, lights one part of it at a time and says what that part is for, for every
feature that is on. Go on with **Next** or the arrow keys. **Skip, start working** or **End tour** closes it for good, and a task you
started keeps running meanwhile. Running setup again later does not repeat it.

To run Delta Agent on a server instead and use it from a browser or phone, the
container image does it in one command; see [Remote access](/docs/guides/remote.md).

The left rail shows the main sections and folds secondary pages under them
behind a chevron: Bake-offs under Tasks, Pull requests under Branches, and
Agents, Artifacts and Connections under Library. A folded list opens by
itself when you visit one of its pages, and the rail remembers what you
opened.

Every blocker on the way (no CLI installed, a CLI not signed in, a runtime
that does not answer) is explained where it stops you. Close the wizard once a
project exists; **Settings → Run setup** opens it again, as do the dashboard's
notices when no agent CLI is enabled or the runtime is down.

No agent platform is used until it is enabled, in the wizard, under
**Settings → Subscriptions** or in `[agents] allowed`. Being installed is not
enough, and only enabled platforms show usage in the top bar.
