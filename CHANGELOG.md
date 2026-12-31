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

The [changelog](CHANGELOG.md) lists every part under 0.1.0, the first stable
release this alpha leads to.

### Upgrade notes

- `delta-agent update` finds stable releases only, and there is none yet. Move
  to a later alpha with `delta-agent update --version <version>`.
- Back up before every upgrade: a newer version can change the database, and
  going back means restoring the copy.

## 0.1.0 - not released yet

The first public release. Delta Agent runs Claude Code, Codex, OpenCode and
Antigravity CLI on your own machine and keeps their work in one place: tasks,
approvals, a queue, worktrees and the review of what changed.

This is an early version. Below 1.0, a minor release may change the
configuration, the API or the database in a way that needs a step of yours;
the upgrade notes say so. Back up before you upgrade.

On a machine that never ran Delta Agent, start with the
[quickstart](docs/user/getting-started/quickstart.md): the lists below compare
with earlier builds of the source, and the upgrade notes concern only those.

Delta Agent is licensed under the [EUPL-1.2](LICENSE).

### Added

- Agents in Agent mode can run a [bake-off](docs/user/concepts/bake-offs.md#from-a-chat):
  the card shows how many tasks start and on which subscriptions, the chat hears
  when all have finished, and which result to keep is always your choice.
- Agents in Agent mode can look up projects, issues, tasks and usage, and
  organise issues: create them with ordered sub-issues, edit, reorder and
  comment on them, and accept, dismiss or merge what waits in triage.
  **Changes in Work** sets per agent whether it asks first (Ask first, Manage
  or Autopilot). On Manage, a change that reaches GitHub, GitLab, Linear or
  Jira waits; after web pages or attached files every change does, with a card
  to accept or reject. The issue's activity names the agent and the person,
  and keeps what a change replaced.
- An agent in Agent mode can start tasks from a thread, for an issue or
  without one, and steer them: read their status and result, reply, retry,
  stop and order the queue. The task is an ordinary one, in the project's
  permission mode, with the model chosen by Delta Agent, and shows **Started
  by** and the agent to the person whose thread it was. Asked to change a file,
  an agent starts a task. After an agent has read a task's result every change in that thread
  waits, and so it does in threads that go on from before this version. It can
  also move an issue between backlog and todo. Migration 0113 adds the columns.
- Name a model in a chat the way you say it: "Opus" and "Claude Opus" mean the
  newest version you can use, "Opus 5.6" that one. The card and the task show
  the exact version. An unclear, unknown or blocked name is refused with the
  possible names or the reason before there is a card, and a new proposal
  replaces a start that was refused when you accepted it.
- When the subscription of a task reaches its usage limit, the Agent thread that
  started it says so: which limit, when it resets, and which subscription is
  recommended to go on with. Switch one task or all of them, choose another
  subscription, or wait for the reset. Nothing switches by itself.
- Work comes back into the thread that started it. Each task an agent of Agent
  mode started has a live card there, where you answer its question or
  permission prompt, read the review, and **Approve**, **Ask for changes**,
  **Merge**, **Retry** or mark its issue done without opening Work. The task is
  told to commit its work on its own branch. When such a task is ready for
  review, fails or needs you, the agent goes on by itself with one reply: at
  most 5 in a row without a message from you, held back by a pause, a full plan
  or a spend limit. An agent may pick from the answers a task's question offers;
  its own words wait for you and permission prompts stay yours. The new
  notification event `agent_waiting` says that a thread waits for you; push
  devices and tabs that take `review` get it, and a webhook with an event list
  needs it added. Migration 0116 adds two tables. The conversation route takes
  `last_reply=true`.
- Each agent in Agent mode has limits of your own, for a shared one too: tasks
  open, tasks started a day, what its tasks spend a day, automatic turns a day
  and the part of each subscription it leaves to you. At a limit a start waits
  on a card that names it, on every level. **Pause agent** stops its changes and
  what it does by itself at once, also in the middle of a reply; tasks that run
  go on. **Activity** lists what it did for you and why, by project, and
  **Undo** puts an issue edit or a triage decision back until somebody changes
  the same field. Migration 0117 adds the table and columns. An agent already
  there gets the defaults, so on Autopilot it now asks with ten tasks open, and
  every level leaves 10% of a subscription.
- An agent in Agent mode can mark a task it started done when it judges that the
  task is done. Switch on **May close tasks it judges done** in the agent's
  settings; it is off by default, apart from the agent's level, and only the owner
  can switch it on. Delta Agent first checks that the work is merged, or that there
  is none, and that nothing is running, asked, uncommitted or unconfirmed. The
  agent merges nothing, and the issue stays open. With the switch off the agent can
  propose it on a card. The task shows its reason, and **Reopen** takes it back.
  Migration 0124 adds two columns. **HTTP API:** agents have `close_tasks`, and
  `agent_finish.state` can be `closed`.
- An agent in Agent mode can close an issue as done when it judges that the issue
  is done. Switch on **May close issues it judges done** in the agent's settings.
  It is off by default, also for an agent that may close tasks, and only the owner
  can switch it on. Delta Agent first checks that a linked task is done, that no
  task or sub-issue is open, that the work is merged and that nobody reopened the
  issue. With the switch off, or for an issue without a done task, the agent
  proposes it on a card. The issue's activity shows its reason, and **Reopen** in
  the thread takes it back. Marking a task done still leaves its issue in review.
  Migration 0125 adds two columns. **HTTP API:** agents have `close_issues`.
- An agent in Agent mode can push the branch of a task and open a pull or merge request
  for it, also as a draft. Ask for it in the thread. Delta Agent pushes with the project's
  Git connection, not the coding agent in the task. A card shows the branch, where it goes
  and the commits, and you approve it there. An open request gets the new commits; there
  is never a second one. It never forces, never merges and never pushes to a protected
  branch. Switch on **May push branches of its tasks** in the agent's settings to do
  without the card; it is off by default and only the owner can switch it on. The agent
  then pushes finished work of its tasks without asking, also after it read what a task
  answered; at **Ask first**, and after web pages or files, a card still comes. The thread
  shows what was pushed. The link is on the task and on its card. Migration 0127 adds two columns. A runner has to be updated
  for it. **HTTP API:** agents have `push_branches`, an agent's action can have `request`,
  `pushing` and `push_failed` are new reasons to wait, and `remote_unread` is a new error.
- An agent in Agent mode can bring your local branch up to date after a merge, without a
  task. Ask for it in the thread. A card shows the branch, the old and the new commit and
  what comes in. Switch on **May pull the main checkout** in the agent's settings to do
  without the card; it is off by default and only the owner can switch it on. It can also
  switch the branch of the project's folder and clean up merged branches and worktrees of
  finished tasks; those always ask you, with a list of what is removed. Delta Agent only
  moves a branch forward, and refuses when something is uncommitted, the branch has diverged,
  a task works there or work is not merged. An agent that lists branches now also names
  merged branches without a worktree as ones to clean up. Migration 0131 adds two columns. A
  runner has to be updated for it. **HTTP API:** agents have `pull_branches`, an agent's
  actions can be `pull_branch`, `switch_branch` and `clean_up_branches`, and `pulling`,
  `switching` and `cleaning` are new reasons to wait.
- Ask an agent in Agent mode what waits for you, how much of each subscription is left and
  when it resets, or what your work cost. It also searches tasks and issues, and lists the
  members, connections, runners and archived projects you can see. It changes nothing with
  these, and names no secrets, addresses or folders.
- An agent in Agent mode can assign an issue to a member or clear that, and save a filtered
  view of a project's issues. It can propose to cancel accepted work or to reopen a closed
  issue: that always waits for you, on every level, and the card names the open tasks and
  sub-issues that stay as they are. **HTTP API:** an agent's actions can be `cancel_issue`,
  `reopen_issue` and `save_view`; `cancelling` and `reopening` are new reasons to wait.
- Say "run this every Monday" to an agent in Agent mode. It lists the schedules and triggers
  of a project with their last and next run, and creates, edits, runs, pauses and resumes
  them. Creating, editing and resuming always wait for you, on every level: the card shows
  when it runs in which time zone, its next runs, what it starts and with which options.
  Pausing and running now follow the agent's level. It never sees or shows the secret of a
  trigger, and cannot change the rules that answer dialogs. **HTTP API:** an agent's actions
  can be `save_schedule`, `save_trigger`, `run_automation`, `pause_automation` and
  `resume_automation`, `automation` is a new reason to wait, and a waiting one can have
  `next_runs`.
- An agent in Agent mode can read the skills, memories, templates, learnings and artifacts
  of a project, and propose to create or change a skill, memory or template or to decide on
  a learning. That always waits for you, on every level, with the old and the new text on
  the card. **HTTP API:** an agent's actions can be `save_skill`, `save_memory`,
  `save_template` and `decide_learning`, and `library` is a new reason to wait.
- An agent in Agent mode can edit a queued task and start it now, link a task to an issue or
  unlink it, make a follow-up task, and send the outcomes of subtasks to their parent task.
  A follow-up counts as a task the agent started, also for its limits and permissions. When
  the agent may close an issue by itself, changing which tasks that issue is judged by waits
  for you. **HTTP API:** an agent's actions can be `edit_task`, `start_queued_task`,
  `link_task`, `unlink_task`, `follow_up_task` and `hand_back_subtasks`, and `issue_work` is
  a new reason to wait.
- An agent in Agent mode can pause a project, stop everything in it and watch a task for
  you. Stopping everything waits on a card with the tasks it stops, except on **Autopilot**.
  Resuming a project always waits for you. It cannot pause or resume all projects together.
  **HTTP API:** an agent's actions can be `pause_project`, `resume_project`,
  `stop_all_tasks` and `watch_task`, and `stop_all` and `resuming` are new reasons to wait.
- An agent in Agent mode can read a project's settings and spend limits, and propose a new
  name, description, module, container image or spend limit, or archiving. A card shows the
  old and the new values. It always waits, on every level, and only an admin can ask for and
  accept it. Permission modes and accounts stay with you; the
  agent links to the place. **HTTP API:** an agent's actions can be
  `change_project_settings` and `change_spend_limits`, and `setting` is a new reason to wait.
- An agent in Agent mode can propose to add or remove a
  [protected branch](docs/user/concepts/agent-mode.md#change-protected-branches) of a
  project. The card shows the list as it is and as it becomes, what follows from it and the
  agent's reason. No level, permission or setting lets an agent do this by itself: an admin
  accepts it, signed in, and an API token cannot. If the list was changed in the meantime,
  nothing happens and the card says so. **Recent changes** in Settings shows admins what was
  proposed, accepted and rejected, and by whom. Migration 0132 adds three columns.
  **HTTP API:** an agent's actions can be `change_protected_branches`, with the new fields
  `sensitive`, `confirm`, `decided_at` and `decided_by`; `sensitive` is a new reason to wait;
  the route that accepts takes `confirm`, and answers 403 `session_required` and 400
  `confirmation_required` for these actions only.
- An agent in Agent mode can recommend an answer to a permission request of a task it
  started. The recommendation and its reason stand
  [under the request](docs/user/concepts/agent-mode.md#what-the-agent-recommends), marked as
  the agent's words. Nothing is chosen or sent: you answer as before. It belongs to that one
  request and never shows beside a later one. Migration 0133 adds a table. **HTTP API:** a
  task's `dialog` has a `request_id`, and a thread's messages can have `advice`.
- An agent in Agent mode can propose four [decisions about a task](docs/user/concepts/agent-mode.md#decisions-about-a-task)
  it started: another permission mode while it is queued (never more than the project gives),
  another subscription when a usage limit holds it, going on past its spend limit, and
  confirming a criterion with the evidence for it. Each is a card at every level that only a
  signed-in person accepts, and nothing happens when the task changed meanwhile. **HTTP API:**
  an agent's actions can be `change_task_permission`, `switch_subscription`,
  `lift_spend_pause` and `confirm_criterion`.
- An agent in Agent mode can propose a
  [secret or connection](docs/user/concepts/agent-mode.md#add-a-secret-or-connection), or a
  change of one. You type the value on the card; it goes straight to the encrypted store,
  and the agent never sees it. The card of a connection shows the exact command or address,
  which projects get it, and warns when stored values would go somewhere else. Only an admin
  who is signed in can accept it, at every level. **HTTP API:** an agent's actions can be
  `save_secret` and `save_connection`, with the new field `typed`; the route that accepts
  takes `typed`, and its `invalid_json` answer no longer repeats what the parser said.
- An agent in Agent mode can propose
  [deleting tasks, issues or a project](docs/user/concepts/agent-mode.md#delete-from-a-thread).
  The card lists each by name with what goes, what stays on disk and which commits are not
  merged, and you can untick what you want to keep. Only a signed-in person accepts it, on
  every level: an operator for tasks and issues, an admin for a project. A project, and
  anything with work that is not merged or cannot be checked, asks you to type a name. If
  something changed in the meantime nothing is deleted. **HTTP API:** an agent's actions can be
  `delete_tasks`, `delete_issues` and `delete_project`, and the route that accepts takes
  `leave_out`.
- An agent in Agent mode can propose
  [what agents may do without asking](docs/user/concepts/agent-mode.md#change-what-agents-may-do-without-asking):
  the level, limits, permissions and pause of one of your agents, the permission modes of a
  project and whether merged tasks are marked done, and the rules that answer permission
  requests. The card shows the old and new values and, in plain words, what an agent does
  without asking before and after. It always waits: for the owner of the agent, or for an
  admin, signed in. These cards also say when the conversation holds text from Work, such as
  an issue. Migration 0136 adds a table. **HTTP API:** an agent's actions can be
  `change_agent_rules`, `change_project_permissions` and `change_dialog_rule`, and
  `work_text` is a new reason to wait.
- When you give an agent in Agent mode more freedom, that now counts from its next reply on. A
  reply that is being written keeps to what it started with. Less freedom counts at once, as before.
- An agent in Agent mode can run the checks of a task that is at rest, and tells you in the
  thread how they ended. It runs only checks that the project defines. It can also propose a
  new or changed check: that always comes as a card with the exact command, on every level,
  and only an admin can accept it. It creates and changes rubrics by its level; confirming a
  criterion stays with you. Migration 0130 adds a column. **HTTP API:** an agent's actions
  can be `run_checks`, `propose_check` and `save_rubric`, `check_command` is a new reason to
  wait, and news of a task can be `checks`.
- **No limit** on the automatic turns of an agent in Agent mode, beside the number
  in its settings, so an agent that follows many tasks keeps reporting all day. Only
  you can choose it, for yourself; the numbers stay the default. It lifts the
  turns a day and the 5 in a row. Five turns that tell nothing new still stop as a
  loop, and so do a pause, a full plan and a spend limit. It can use up the plan
  the agent's chat runs on. The notice at a reached limit has a button that opens
  the setting, and news that waited goes out as soon as you raise or lift the limit.
  Migration 0126 adds a column. **HTTP API:** an agent's `limits` have
  `turns_unlimited`, and a thread's `follow_up.held` can be `loop`.
- An agent in Agent mode hears by itself that you merged the pull or merge request
  of a task it started, within a few minutes and also after a restart, whether or
  not the project marks tasks done after their merge. You no longer have to tell it.
  The task's card in the thread shows the request with its state, review and
  pipeline, and on GitLab whether a rule of the project blocks it. Merges from before
  the upgrade are not told. Migration 0128 adds a table. **HTTP API:** a pull request
  status has `blocked`, and news of a task can be `merged`.
- An agent in Agent mode on **Autopilot** can finish a task it started: it merges
  the work into the base branch on this machine and marks the task done, without
  you. Only when every enabled check of the project passed on exactly the commit
  it merges, with nothing uncommitted, a person confirmed the definition of done,
  the base has nothing the checks did not see, and nothing is running, asked or
  paused. Otherwise the task stays in review and says which condition is missing.
  It never pushes, and closes an issue only as a step of a plan you approved.
  The agent's settings explain it
  where you choose the level. **Project settings → Protected branches** lists the
  branches no agent merges into. Migration 0120 adds the commit of a check run
  and that list. An agent that is on Autopilot already can do this after the
  upgrade, and the list starts empty: fill it in, or set the agent to **Manage**,
  if you do not want that. Check runs from before the upgrade do not count, and a
  runner needs this version too.
- An agent in Agent mode can turn a conversation into a plan: a parent issue with
  ordered sub-issues, each with "Done when", a priority, how hard it is and what it
  waits for. The plan stands as an outline in the thread, where you change, add,
  remove and reorder items. It waits for you on every level, Autopilot too, and one
  approval creates all issues at once, in Todo, together with a new project if the plan
  has one. Items that wait for each other are refused. **Also start the work**, off by
  default, starts a task for each issue once everything it waits for is done and
  merged, within the agent's limits, until you choose **Stop further starts**. An agent
  on Autopilot closes the issue of a step when it finishes the task, so the plan goes
  on without you; the parent issue stays yours to close. The
  outline then shows how the issues stand. Migration 0119 adds the table.
- Merge a task's request on GitHub or GitLab, and Delta Agent marks the task done.
  Switch it on per project under **Project settings → Mark tasks done after
  their merge**; it is off by default and no agent can change it. The request
  must hold the task's last commit, with squash and rebase merges included, and
  nothing may be uncommitted, waiting for an answer or unconfirmed. Otherwise the
  task stays in review and says why. The setting tells how many merged tasks it
  would mark done and asks whether to include them, and **More → Keep open after
  its merge** leaves one task to you. Migration 0123 adds three columns. A runner
  needs this version too. **HTTP API:** `GET /api/projects/{id}/merged-tasks`,
  `PUT /api/tasks/{id}/keep-open`, `close_merged_tasks` on a project and
  `merge_follow` on a task.
- Ask an agent in Agent mode how something works in the code of a project. A
  short task looks in the last commit and may only read, whatever the project or
  the agent's level allows, and its answer comes back in the thread with files
  and lines. Delta Agent marks it done when it answered and nothing changed;
  otherwise it stays open and says why. In Work it is marked **Code question**,
  with a filter of its own, and never counts as work to review. Only Claude Code,
  Codex, OpenCode and Antigravity CLI can be held to reading, so a custom agent
  answers no questions. Migration 0121 adds one column. **HTTP API:** `/api/tasks`
  and `/api/tasks/counts` take `question=true`, and without it `status=review`
  and `counts.review` leave these tasks out.
- An agent in Agent mode can create a project from a thread: in a new folder
  with a Git repository, from an existing folder, or by cloning a repository.
  It asks first unless its level is Autopilot, follows the rules of **New
  project**, and is linked to the project it made.
- **Delete thread** in Agent mode, under **More actions** of a thread, next to
  **Rename**, and in the notice of an archived one. It asks first, says what
  goes and what stays in Work, and leaves you in a new chat.
- **New project › A new folder** makes the folder and its Git repository
  (`new_folder` in `POST /api/projects`).
- An agent of Agent mode can be shared with the members of its projects. They
  use it with their own access, in threads only they see, and choose their own
  level; only its owner changes it. When it is no longer available to someone,
  their threads with it stay readable.
- A chat in Agent mode can change its Claude account, model and effort between
  messages with the conversation kept, and each agent can have a default. The
  model that wrote a reply or a report is shown by it. A family follows its
  newest version; what a person blocked is not offered. A chat whose account is
  removed, signed out or out of plan usage keeps the message, says why and
  offers the other accounts instead of switching. Migration 0111 adds the
  columns; chats and agents already there run as before.
- **Set up agents** in Agent mode proposes agents for a project, new or
  existing: answer a few questions, or none, edit the proposal or ask for a
  change, and create the ones you want. They are private and work only in that
  project. It can look at a few files of the repository when you let it.
  Migration 0115 adds the table.
- Agent chats count towards the spend limits: what replies, reports and
  scheduled questions cost on an account that is not on a subscription adds to
  the daily and monthly limits, and scheduled ones to the automation limit. A
  reached limit refuses the next one with the reason and keeps the message.
  The spend limits show the part chats made. Migration 0114 adds the table;
  counting starts at the upgrade.
- Agents in Agent mode remember decisions and preferences between threads. A
  saved note shows under the reply with **Undo**; **Your notes** lists all of
  them, to change, delete, copy to a project's memories or switch off. Only you
  see yours, also with a shared agent. After web pages, files or a task's result a
  note waits for you. Deleting a thread deletes the notes made in it too,
  unless you keep them. Migration 0112 adds the tables; `share_memory` of
  `/api/threads`, which did nothing, is gone.
- Starting an issue with open sub-issues runs them all: the task's agent
  starts a subtask per sub-issue in blocker order, the sub-issues' statuses
  follow, and the results return to it without **Send outcome**.
- A model can be a family, such as "Opus, newest": each new agent session
  starts on the newest version the account and machine offer. The task shows
  the choice and the exact version that ran. Models already set stay as they
  are.
- Delta Agent can choose a new task's subscription, model and effort: an agent
  says how hard the work is and why (`choose` on `POST /api/tasks`), and your
  order and blocks, the plan usage and the tasks already running decide. The
  task shows why under **Why this model**. When every suitable subscription is
  used up, no task is created and the answer says when the first one resets.
  Migration 0110 adds the column.
- A full weekly limit for one line of Claude models, such as **Weekly · Opus**,
  holds only tasks on that line: Sonnet and Haiku tasks start. The queue, the
  start check, **Switch subscription…**, the automatic choice and Agent chat
  share this rule. A held task names the limit that is full (`window` in `queue_hold`).
- Release binaries for Linux and macOS on amd64 and arm64: one static
  binary with the web UI embedded, so running Delta Agent no longer needs Go or
  Node. Each release carries `SHA256SUMS` and a Sigstore signature of it, and
  GitHub keeps the build's provenance (`gh attestation verify`).
- A container image for amd64 and arm64: `ghcr.io/deltaagent-app/delta-agent`.
- `install.sh`, a one-line installer that picks the build for the machine,
  checks it, and installs or upgrades `delta-agent` in `~/.local/bin`.
- A Homebrew formula, published to the project's tap.
- On macOS, the built-in terminal host runs tasks and supports
  `delta-agent attach`. Claude usage and sign-in indicators read the login
  Keychain. Doctor and Settings list the protections that need Linux.
- `delta-agent service install` starts Delta Agent at login (and with `--boot` at
  boot) as a systemd user service on Linux or a launchd agent on macOS, with
  `status`, `start`, `stop`, `restart`, `logs` and `uninstall` beside it.
  Stopping or restarting the service never ends an agent. `delta-agent doctor`
  and Settings › Health say whether it is installed and runs, and
  `scripts/server.sh` goes through it when it serves the same config.
  `scripts/restart.sh --build` refuses when the service runs another binary; doctor
  and `scripts/server.sh status` flag a service on another binary or behind
  its checkout.
- `delta-agent version` prints a semantic version: the release's (`1.4.2`), or
  between releases the next patch's pre-release with the commit
  (`1.4.3-dev.3+g1a2b3c4`, from `scripts/version.sh`).
- `delta-agent bug-report [--task ID]` and **Report a problem** (Help,
  Settings › Health, a task's menu) write a zip for a bug report: versions,
  the system checks, the effective configuration, the end of the logs and,
  with a task, its timeline. Secrets, addresses, folders and the account
  name are taken out, and a task's prompts and conversation stay out unless
  asked for. Nothing is uploaded; `[support] issue_url` names a tracker
  whose new-issue form opens prefilled.
- `[storage] trim_tool_output_days` (also live in Settings › Server, off by
  default) cuts each tool result over 4 KB to its first and last kilobyte
  that many days after its task finished, so old command output and files
  agents read stop filling the database while the tasks, their conversation,
  costs and timeline stay. Migration 0076 adds the column that marks a task
  as trimmed.
- Scheduled backups: `[storage] backup_time` (default `03:00` local),
  `daily_backups` (7) and `weekly_backups` (4) keep a daily copy and a weekly
  copy of task and conversation data, compressed with zstd as `.db.zst`
  without the search index (rebuilt on restore or start). Upgrade copies
  default to `migration_backups = 1`; `manual_backups` (5) caps manual copies;
  Settings › Data shows the schedule and next run and can delete a backup.
  Older `.db.gz` and `.db` copies remain readable.
- The message search index no longer keeps its own copy of every message:
  it reads the text from the messages it indexes (migration 0077). On a
  database with 350,000 messages the copy and its index took 950 MB, the new
  index 205 MB.
- The Delta Agent core: `[agents] platform_core` (off by default), or
  `platform_core` on a task or bake-off contender, moves Delta Agent's
  reply-block protocols and API pointer out of a task's context into its own
  text. A Claude run gets it with `--append-system-prompt-file` and
  `--exclude-dynamic-system-prompt-sections`, so it survives compaction and
  caches across tasks; Codex gets `-c developer_instructions=<text>` and
  OpenCode an `instructions` entry in `OPENCODE_CONFIG_CONTENT`, so their
  cores survive compaction too.
  Every Claude, Codex and OpenCode run now gets a compaction window, so no
  task's context reaches 300k tokens: `[agents] autocompact_tokens`
  (default 280000, at most 300000), or `autocompact_tokens` on a task or
  contender. Claude gets `--autocompact` and `CLAUDE_CODE_AUTO_COMPACT_WINDOW`
  (it compacts about 32k below the window), Codex
  `model_auto_compact_token_limit` at 90% of it, and OpenCode a lower
  `limit.input` for its model in `OPENCODE_CONFIG_CONTENT` (it compacts at
  85%). Before this, an account's `autoCompactWindow = 300000` let Claude
  sessions grow to 347k and OpenCode ones on DeepSeek to 846k. Migration 0079
  adds both task columns. `platform_core` and `autocompact_tokens` can be set
  under New task's More options and on each bake-off contender row.
- An opt-in release check: **Settings › Updates** turns on at most one GET a
  day of the public release manifest (`latest.json`, standard HTTP headers, no
  identifier), and the rail footer shows a quiet badge when a newer release
  exists. It is off by default (`[updates] check = false`), configured by
  `[updates] check` and `url`, and blocked by offline mode; **Check now** is an
  admin action with the human gate. After an upgrade the **What's new** panel
  shows the running version's release notes once, from the `CHANGELOG.md`
  embedded in the binary. Migration 0086 adds the release state.
- `delta-agent update`: upgrades an install made by `scripts/install.sh` in one
  step (reads the manifest, runs the release's installer, then says to restart
  the server and when the terminal host can be replaced). `--check` only
  reports, `--version` pins a version (a pre-release is only ever installed
  this way), `--from`/`--dir` pass through to the
  installer, and offline mode refuses HTTP requests. Homebrew, `go install`
  and unknown installs print the command to run instead.
- Each Claude, Codex and OpenCode run records its context use from its log:
  its first prompt and how much of it came from the prompt cache, its peak, each
  compaction with the size before and after, and its cache rewrites (calls
  whose cached context went more than half uncached again). The run panel and
  a bake-off's comparison show them; Insights gets a **Context use** section
  with the share of cost spent in runs that peaked above 200k tokens and the
  runs that stand out, and the API returns them on a run (`context`), a
  contender's usage and the project insights. Migration 0081 adds the run
  columns; `delta-agent doctor --fix-usage` counts ended runs from their logs.
- A default model and effort per agent account, next to its default platform
  (Settings › Agent platforms › Account defaults). New tasks start with them
  unless the task or its template picks another. Migration
  0096 adds the two columns.

### Fixed

- The notification that an Agent thread waits for you is headed **An Agent
  thread waits for you**, no longer with "Agent waits for you" in front of it.
  The event's tooltip in Settings no longer says that the thread went on by
  itself, which `agent_waiting_every_reason` makes untrue.
- Questions of Claude Code 2.1.358 are recognised again. It draws them in a new
  form, and one with checkboxes sent its task to review while Claude waited for
  the answer, on herdr as well. A terminal host that already runs keeps its old
  rules until it is restarted; the server covers for it.
- A Git sign-in that never answers, such as `glab` behind a locked keyring, no
  longer freezes Agent threads. A git, `gh`, `glab` or `az` call that is cut off
  now ends with everything it started, so the reply settles, **Stop** works and
  the server can shut down. The reason shown says to check the Git sign-in.
  A push or merge that has already begun is not cut off: **Stop** no longer waits
  for it, and its card says how it ended.
- A Git sign-in that does not answer now says so. **Settings → Health** warns for
  each HTTPS Git host of the projects on the server, and a push, a pull or merge
  request and its status name the host and what to try, such as unlocking the
  keyring, instead of a general error. A missing or refused sign-in keeps its own
  message.
- The container image builds again: its Dockerfile left out the changelog that
  **What's new** shows. A build that cannot download an agent CLI now fails
  instead of making an image without it.
- `deploy/compose.proxy.yaml` answers on the port it publishes. The server
  listened on the container's own loopback, which a published port cannot reach.
- A new database is readable only by the server's user from its first start on,
  not from the second.
- Setup and `delta-agent doctor` offer each agent CLI's own installer, which
  needs no Node.js, instead of an `npm` command that fails on a clean machine.
- `delta-agent uninstall` says that the program itself stays and how to remove
  it, and names herdr only where herdr runs the agents.
- Before the first start, `delta-agent doctor` no longer warns that the secrets
  key is stored unlocked: that start turns sign-in on and locks it.
- **Report a problem** and `delta-agent bug-report` of an official release open a
  filled-in issue on Delta Agent's public GitHub tracker, and say first that the
  issue will be public. `[support] issue_url` names another tracker, and `""`
  switches the form off. A build from source still offers the text to copy.
- The search of the documentation site finds pages again. It read its index
  before that had loaded, in the offline copy too.
- Diagrams are drawn by Mermaid 12, which closes a known vulnerability in KaTeX.
  Mindmaps are now drawn as a tree.

### Upgrade notes

- **Report a problem may stay switched off.** Default configuration files of
  earlier builds contain `issue_url = ""`, which now means off. To use the public
  tracker, run `delta-agent config unset support.issue_url` and restart the
  server.
- **Named agents in Work are archived.** Agents now belong to Agent mode, and
  no screen in Work offers one any more. The upgrade archives every named agent
  by itself and copies none to Agent mode. Nothing is deleted: old tasks and
  Insights still name theirs, and **Settings › Archived agents** shows each
  one's instructions, skills and memories, to use the text again.
  - **To make new agents**, open Agent mode and choose **Set up agents**
    (`/agent?setup=<project id>`): it proposes agents for the project.
  - **Schedules and triggers go on** with the settings of the agent they used:
    platform, account, model, effort, worktree, instructions, skills,
    memories, rubric and permission mode. Their dialog shows them under
    **Settings kept from** the agent, with **Remove**. No permission gets wider.
  - **Check paused ones.** A schedule or trigger whose agent was already
    archived, gone or of another project failed before; it is now switched off
    with the reason, until a person switches it on.
  - **Queued tasks** keep their context, model and mode, and can be edited,
    retried and followed up as before.
  - **Issues** assigned to a named agent are unassigned, with a note that names
    it on the issue.
  - **Subtasks** no longer go to a named agent. A subtask runs on its parent's
    agent platform with the role in its brief, and a block that still names an
    agent is refused with what to write. Every project's tasks can now start
    subtasks, also in a project that never had named agents. The module is
    called **Subtasks** and keeps its key `fleet`, so a stored choice holds;
    switch it off in Settings › Modules if you do not want this.
  - **An agent's own memories** stay in the Library, where a person can move one
    to the project. A learning an agent proposed asks where it goes.
  - **API, CLI and MCP.** A `profile_id` or `--profile` on new work, and
    creating, changing or deleting a profile, answer `400` with what to use
    instead; reading them and filtering by them still works.
    `GET /api/profiles` needs `include_archived=true` to list any.
    `GET /api/dashboard` no longer has `profiles`, a project's `stats` neither,
    and `GET /api/profiles/{id}/export` is gone. Schedules and triggers have
    `kept_settings` and `paused_reason` instead of `profile_id`. New is
    `GET /api/archived-agents`. A pack with agents imports the rest and says
    what it left out.
  - Migration 0118 adds the columns and does all of this in one transaction.
- **The Fleet page and rail roster are retired.** `/agents`, `/agents/{id}` and
  `/settings/named-agents` open Agent mode with a notice that says where the
  agents went; the `g a` shortcut, the command palette's Agents entry and
  setup's roster link are gone.
- **Release check and What's new (migration 0086).** The first start on an
  existing database records the running version but leaves the previous
  version's acknowledged mark behind, so **What's new** opens once for the new
  version after an upgrade; a fresh install marks its own version seen. The
  daily check is off by default: an admin turns on **Settings › Updates** or
  sets `[updates] check = true`. New API routes `GET /api/updates`,
  `POST /api/updates/check`, `GET /api/updates/whats-new` and
  `POST /api/updates/whats-new/seen` add `UpdateStatus` and `WhatsNew`;
  `GET /api/settings` and `GET /api/dashboard` gain `updates`, and the SSE
  stream gains `updates.updated`.
- **Migration 0077 rebuilds the message search index.** The first start
  after upgrading indexes every message again before the server listens:
  about half a minute for 350,000 messages, logged as it goes. The pages
  the old copy held stay free inside the database file; Settings › Data
  shows them, and `delta-agent db compact` with the server stopped gives them
  back to the disk.
- OpenCode runs are always launched `--standalone` (before, only with the
  task scope or a permission mode), since only its private server reads the
  workspace's compaction window.

- New macOS installations select the built-in terminal host. Existing
  configurations keep their runtime. To switch from herdr, choose the
  built-in host in Settings › Runtime when all tasks are idle.

- **From a build of the source.** A database a build of this commit or an
  earlier one used starts as it is, or is migrated up to this release's
  schema after the copy is made. A source build of a later commit may have
  migrated it further, and then this release refuses to start on it, naming
  the copy to restore.
- **Sign-in.** A new install signs in with an operator token: the first start
  prints a one-time link ([Signing in](docs/user/concepts/accounts.md#signing-in)). An install that already ran
  without a token stays open until you set one.
- **`delta-agent serve` refuses an unknown command.** `delta-agent <word>` with a
  word that is no command used to start a server; it now exits with status 2
  and names the word.
- **The version string changed form.** `delta-agent version`, `/api/health`'s
  `version`, the terminal host's version and a runner's version are now
  semver without the leading `v` (`1.4.2`, not `v1.4.2` or a commit name).
  A script that matched the old `git describe` form needs a change. A server
  and its runners compare these strings, so upgrade both together.
- **The terminal host keeps its old code** while it holds any task's
  terminal; the server replaces it once it holds none, and Settings and
  `delta-agent doctor` say meanwhile that it is older than the server.
