# Changelog

Every release of Delta Agent, newest first. Each one says what changed and,
under **Upgrade notes**, what upgrading from the release before it does or
asks of you:

- **Database migrations.** The first start of the new version migrates the
  database, after copying it to `<backup dir>/delta-agent-<time>-migrate-v<from>-to-v<to>.db.zst`.
  From then on an older version refuses to start on it; going back means
  restoring that copy ([Upgrades and downgrades](docs/user/guides/operations.md#upgrades-and-downgrades)).
- **Configuration.** New, renamed or removed keys in `config.toml`, and
  changed defaults.
- **HTTP API.** Changes that break a script or client written against
  [docs/contracts/api.md](docs/contracts/api.md).
- **Anything else to do by hand**, such as restarting the terminal host once
  no task runs.

Versions follow [semantic versioning](https://semver.org). Until 1.0.0 a
minor release (0.x.0) may break the API, the configuration or the agent
protocols, and says so here; a patch release (0.x.y) only fixes. A patch
release never adds a migration, so moving between the patch releases of one
line is safe in both directions.

A change that is not released yet has a file of its own in
[changelog.d/](changelog.d/README.md). Do not add it here: the release writes
its section from those files.

The release workflow publishes a version's section as its release notes and
refuses a tag that has none. `scripts/release.sh changes` lists the
migrations, configuration and API changes since the last release, to write
the upgrade notes from (docs/development.md, "Releasing Delta Agent").

## 0.1.1 - 2027-01-01

Makes Delta Agent readable on a phone: the text of a conversation gets the
screen, and the controls around it take less of it. Wider screens keep their
layout.

### Changed

- **Tasks on a phone.** The conversation now gets most of the screen. The task's
  buttons share one row, with **Terminal** in the **More** menu; tool calls,
  their output and thinking fold into one line that opens on a tap; background
  jobs start as one line; and notes about a finish or a merge scroll along with
  the conversation.
- **Agent chats on a phone.** The buttons of the message box stand in one row,
  so the box takes half the height.
- **Lists and notices on a phone.** The Issues filters, the details under a
  task's title and the notice about archived agents take fewer lines. Keyboard
  shortcuts are no longer shown there, and search closes with a cross.

### Fixed

- **Icons in buttons on a phone.** The icons of **Pause**, **New task** and
  search stand in the middle of their buttons, and a count in the tab bar no
  longer covers the icon of **More**.

### Upgrade notes

- **Nothing to do when you come from 0.1.0.** The database, the configuration and
  the HTTP API stay as they are. Run `delta-agent update`, then restart the
  server. Going back to 0.1.0 needs no restore.

## 0.1.0 - 2026-12-31

The first stable release. Delta Agent runs Claude Code, Codex, OpenCode and
Antigravity CLI on your own machine and keeps their work in one place: tasks,
approvals, a queue, worktrees and the review of what changed.

**This is still an early version.** Below 1.0 a minor release may change the
configuration, the API or the database in a way that needs a step of yours, and
its upgrade notes say so. Agents execute commands on your machine: start on a
project you can restore, and keep backups. It comes without any warranty, under
the [EUPL-1.2](LICENSE).

What to expect on each system:

- **Linux:** in daily use, and installed on clean Ubuntu and Fedora machines.
- **macOS:** the automated tests pass, and nobody has worked with it by hand
  yet. The binaries are not notarised by Apple.
- **Windows through WSL 2:** experimental: installed and tried by hand, not in
  daily use.

New here? Start with the
[quickstart](docs/user/getting-started/quickstart.md).

### Added

- **A first start that helps.** `delta-agent` opens setup in your browser, helps
  you install and sign in to a coding agent, and then a tour lights up each part
  of Work and says what it is for.
- **Tasks that last.** Each task runs an agent in a real terminal, with a
  worktree of its own, and keeps its conversation, changes, checks and timeline
  across restarts. A finished turn waits for your review.
- **Approvals and permission modes.** Answer an agent's questions and permission
  requests in the browser, and choose per task what it may do without asking.
- **Review.** Read the diff, leave comments, run checks and rubrics, then merge or
  open a pull request or merge request.
- **Issues and automation.** A backlog with triage, subtasks,
  [bake-offs](docs/user/concepts/bake-offs.md),
  [schedules and triggers](docs/user/guides/schedules-and-triggers.md),
  artifacts, notifications and
  [remote runners](docs/user/guides/remote-runners.md).
- **[Agent mode](docs/user/concepts/agent-mode.md), a preview.** Ask questions,
  analyse files and draft reports, with agents of your own that can plan issues
  and start tasks as far as you let them. Parts of it are still being built.
- **Your own server.** Accounts and roles, containers, a separate account for
  agents, [remote access](docs/guides/remote.md) and scheduled backups.

### Upgrade notes

- **From an alpha or a release candidate.** Run `delta-agent update`: from now on
  it finds this release and later ones by itself. Then restart the server.
- **Database migrations.** From an alpha the first start migrates the database
  to version 138, after copying it. The alpha then refuses to start on it; going
  back means restoring that copy
  ([Going back](docs/user/guides/operations.md#going-back)). From a release
  candidate there is none, and your configuration stays as it is.
- **HTTP API.** Since 0.1.0-rc.2 a module no longer has the field `starter`. What
  each pre-release changed is in its own section below.
- **Container image.** `latest` exists from this release on, and the compose files
  use it. An `.env` that names a pre-release in `DELTA_AGENT_IMAGE` stays on it
  until you change or remove that line.

## 0.1.0-rc.3 - 2026-12-31

The third release candidate for 0.1.0: a tour you can see, and an uninstall
that leaves nothing running.

### Changed

- **The tour of Work shows instead of tells.** The page dims, one part of it
  stays lit and a short card beside it says what it is for. Use Next, Back or
  the arrow keys; Escape ends the tour.

### Fixed

- **The tour of Work with setup open in two tabs.** When setup was also open in
  another browser tab, finishing it did not start the tour. It now starts, also
  when an older tab is still open after a reinstall.
- **`delta-agent uninstall` with a server still running in a terminal.** It
  removed the files and reported success while the server kept running, made
  the data directory again and blocked a new install. Uninstall now lists that
  server and stops it before it removes any data.

### Upgrade notes

- **Nothing to do when you come from 0.1.0-rc.2.** The database, the
  configuration and the HTTP API stay as they are. Coming from an earlier
  version, read the upgrade notes in between too.
- **How to upgrade.** Name the version:
  `delta-agent update --version 0.1.0-rc.3`, then restart the server.

## 0.1.0-rc.2 - 2026-12-31

The second release candidate for 0.1.0, with what the first tests on WSL 2
brought: installing and the first start.

### Added

- **A tour of Work after the first setup.** It takes you past every feature that is
  on, one page at a time, and says what you can do there. Skip it or end it at any
  stop; running setup again does not repeat it.

### Changed

- **The first start opens your browser on setup.** `delta-agent`, and
  `delta-agent service install`, open the one-time sign-in link in your browser
  when you run them from a terminal on your own desktop, WSL 2 included, and a new
  installation opens on the setup wizard instead of Agent mode, until it has a
  project. `--no-open` keeps `delta-agent` from opening it.
- **A new installation has every module on.** It started with only Git review; the
  setup wizard now shows all of them ticked, to untick what you do not want.
- **Setup sees an agent you install or sign in without a reload.** It checks again
  when you come back to the page, and **Check again** stands beside every install
  and sign-in command and says what it found.

### Fixed

- **`delta-agent: command not found` after installing.** When `~/.local/bin` (or
  the `--dir` you chose) is not on your `PATH`, `install.sh` now adds it in your
  shell's startup file and prints the line to run in the terminal you have
  open. `--no-modify-path` leaves the file alone, and `delta-agent update` never
  touches it.
- **No more warning about `az` when you do not use Azure DevOps.** Settings → Health
  and `delta-agent doctor` look at the Azure CLI only when a project's remote is on
  Azure DevOps, and then also warn when it is not installed.
- **`delta-agent doctor` no longer reads as if the server cannot start without an
  agent.** When only a coding agent is missing, it says to run `delta-agent`,
  whose setup helps you install one.
- **OpenCode is found right after you install it.** Setup said "not installed"
  until the server was restarted.

### Upgrade notes

- **Nothing to do when you come from 0.1.0-rc.1.** The database and the
  configuration stay as they are, with the modules you have on. Coming from an
  alpha version, read the upgrade notes of 0.1.0-rc.1 too.
- **HTTP API.** A module no longer has the field `starter`.
- **How to upgrade.** Name the version:
  `delta-agent update --version 0.1.0-rc.2`, then restart the server.

## 0.1.0-rc.1 - 2026-12-31

The first release candidate for 0.1.0. When it holds up, the stable release is
this version with only the fixes that testing it brings. Back up before you
upgrade.

### Changed

- **Agent mode is a preview.** The notice above Agent mode now calls it that:
  parts of it are still being built.
- **WSL 2 is experimental, and Homebrew is not offered.** The documentation
  promised both; neither has been proven yet.
- **`delta-agent update --version` with an older version says how to go back.** It
  said "nothing to do" and ended as if it had worked. It still installs nothing,
  and now fails and names the steps
  ([Going back](docs/user/guides/operations.md#going-back)).

### Fixed

- **Artifacts after a restart.** When Delta Agent restarted while an agent was
  live, it could publish that task's artifacts again: a second copy of one
  without a key, an older version on top of the newest, or the agent's text over
  your own edit. Each artifact block is now applied once. Copies and versions an
  earlier restart made are not removed: delete a copy, or restore the version
  you want from the artifact's history.
- **A reply that was only a block.** After its module was switched off, a restart
  could say that an artifact, learning or issue was not published or filed,
  although it had been.
- **A database from a newer version.** The refusal to start spoke of "platform"
  instead of Delta Agent, and `delta-agent doctor` called the newer version's
  settings faulty and the network offline without saying why.
- **`delta-agent update` on a binary you unpacked yourself.** It took a release
  archive for a `go install` build and printed a `go install` command. It now
  points to `install.sh` and the release.
- **Switching a module back on.** While Issues, Artifacts or Library was off,
  an agent's block for it stayed in the reply and the conversation said it was
  not filed. After the module was switched on, a restart of Delta Agent
  could still file it. Such a block now stays unfiled.
- **A task paused at its spending limit.** It could show as running for a moment
  when its agent's turn ended just as the limit was reached.
- **Messages in Agent mode while tasks run.** A message you send no longer waits
  for a task to end when running tasks fill every place in the queue, so you can
  still say "stop everything in this project". Two such replies can run at once on
  top of `max_concurrent`; automatic replies, reports and schedules still wait.

### Security

- **Folders outside a project.** A person or agent limited to some projects
  could start or move a task in a folder outside them through a link inside the
  project's folder, and could learn from the error whether any folder exists.
  Delta Agent now follows the link before it decides, and refuses the folder
  before it looks for it.
- **Files an agent swaps while Delta Agent reads them.** A published artifact or
  a new file in a review can no longer be swapped for a link to a file outside
  the task's folder between the check and the read.

### Upgrade notes

- **Database migrations.** The first start migrates the database to version 138
  (from 137 in 0.1.0-alpha.2, from 136 in 0.1.0-alpha.1), after copying it. The
  version you came from then refuses to start on it; going back means restoring
  that copy ([Going back](docs/user/guides/operations.md#going-back)).
- **Custom agents whose log has no times.** Finish or stop their tasks before you
  upgrade. If such an agent sent a reply that was only an artifact, the first
  start can publish it once more, also over your own edit. Claude Code, Codex,
  OpenCode and Antigravity CLI are not affected.
- **Configuration.** Nothing changes.
- **HTTP API.** Nothing that breaks a script or client.
- **How to upgrade.** Name the version:
  `delta-agent update --version 0.1.0-rc.1`, then restart the server.

## 0.1.0-alpha.2 - 2026-12-30

The second alpha. **If you use Antigravity CLI in the Ask first mode, upgrade:**
in 0.1.0-alpha.1 it could edit files and run commands without asking you.

This is still an alpha to try, not one to rely on. Back up before you upgrade.

### Added

- **A notice in Agent mode.** Agent mode now says at the top that it is not
  finished yet and that you may run into problems. **Dismiss** hides it in that
  browser.
- `delta-agent agent-user setup` and `delta-agent agent-user remove` set up and
  remove the separate account agents can run as. They replace
  `sudo scripts/agent-user-setup.sh`, which a release did not contain.
- **Enlarge a diagram.** A Mermaid diagram in a reply has an **Enlarge** button
  that opens it in a large window at a readable size, with zoom and scrolling.

### Changed

- **One Subscriptions panel in Settings.** It replaces the separate blocks for
  agent platforms, sign-ins, billing, account defaults and model preferences.
  Your plans come first; the rest is under **Your order and blocks** and
  **Advanced**. Old links to those blocks still work.
- **OpenCode Go's models in Claude Code and Codex are a choice.** Each app shows
  only its own models until you switch the others on under **Settings ›
  Subscriptions › Advanced › Other models**.
- **Accepting an agent's schedule or trigger needs a signed-in session.** This is
  the card of a new, changed or resumed one, and of a run that waits.

### Removed

- A release no longer has the offline documentation archive
  (`delta-agent-docs_<version>_static.tar.gz`). Read the documentation on
  [deltaagent.app](https://deltaagent.app/), or as Markdown under `docs/user/`.

### Fixed

- `delta-agent doctor` and `delta-agent uninstall` print agent-user commands that
  run on an installed release. Uninstall names the program's own removal last,
  because the agent-user step needs it.
- Setting up the agent user works on Fedora, and its last step no longer asks for
  a second `[agent_user]` section, which made `config.toml` invalid.
- **Ask first with Antigravity CLI asks.** It ran commands and edited files without
  waiting. Every edit, new file and command now waits for you.
- Read only and Sandboxed no longer switch off the deny rules in Antigravity CLI's
  own `settings.json`. If that file cannot be read, a start in these modes or in
  Ask first fails and says why.
- **OpenCode 2.7.** Delta Agent works with OpenCode 2.7.0. Models of a provider key held in Delta Agent show
  their names and effort levels again, and a task in a container without a chosen
  model starts on OpenCode's configured default.
- **Report a problem with a long description.** A pasted log could make the
  issue form's link longer than GitHub accepts. The form now opens with the
  title and the environment, and the dialog offers the description to copy.
  `delta-agent bug-report` prints the text when a long `--title` does the same.
- **Subtasks after a project's folder changed.** An agent in a task from before
  the change can start subtasks and follow-ups again; they run in the folder that
  task has. The project's settings say that existing tasks keep the old folder.

### Upgrade notes

- **Installing it.** `delta-agent update` finds stable releases only. Run
  `delta-agent update --version 0.1.0-alpha.2`.
- **Database migrations.** The first start migrates the database from version
  136 to 137, after copying it. 0.1.0-alpha.1 then refuses to start on it; going
  back means restoring that copy.
- **Configuration.** New key `[agents] other_models`, a list of `claude` and
  `codex`, empty by default: the apps that also offer OpenCode Go's models. The
  migration switches both on where Delta Agent holds an OpenCode Go key, so
  nothing disappears from your menus.
- **HTTP API.** A script that accepts an agent's schedule or trigger card with an
  API token now gets 403 `session_required`. Creating, changing, resuming and running schedules and
  triggers through their own routes works with a token as before.

## 0.1.0-alpha.1 - 2026-12-29

**This is an alpha: a first public build to try, not one to rely on.** Expect
bugs, missing pieces and changes that break your setup between versions. Delta
Agent runs coding agents that execute commands on your machine, so use it on a
project you can restore and keep backups. It comes without any warranty, under
the [EUPL-1.2](LICENSE).

What has been tried:

- **Linux:** in daily use, and installed on clean Ubuntu and Fedora machines.
- **macOS:** the automated tests pass, and nobody has worked with it by hand
  yet. The binaries are not notarised by Apple.
- **Windows through WSL 2:** not tried yet.

Start with the
[quickstart](docs/user/getting-started/quickstart.md), and
[tell us what breaks](https://github.com/deltaagent-app/delta-agent/issues).
Report a security problem
[privately](https://github.com/deltaagent-app/delta-agent/security/advisories/new).

### Added

- Run Claude Code, Codex, OpenCode and Antigravity CLI on your own machine, each
  task in a real terminal with its own worktree.
- Durable tasks with a board, a queue, approvals, and a review of what changed
  before you merge.
- Agent chat for questions, files and reports, with agents of your own that can
  plan issues and start tasks.
- Issues, bake-offs, schedules, artifacts, notifications and remote runners.

### Upgrade notes

- `delta-agent update` finds stable releases only, and there is none yet. Move
  to a later alpha with `delta-agent update --version <version>`.
- Back up before every upgrade: a newer version can change the database, and
  going back means restoring the copy.
