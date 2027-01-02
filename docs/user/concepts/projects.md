# Projects

A project is a *working directory*. Tasks, agents, automations, skills and
memories all belong to one, and the selected project is what the dashboard and
every list read through.

- **First run** opens the setup wizard (see [Quickstart](/docs/user/getting-started/quickstart.md)), which
  asks for a folder using a directory browser over `GET /api/fs`, or clones a
  repository URL into a new folder, as New project does. Nothing can be
  briefed until a project exists.
- **Sandbox or host.** Every way to create a project asks where its tasks run: in
  Delta Agent's sandbox or on the host. Nothing is chosen beforehand, and without an
  answer no project is made. Where the sandbox cannot start, the form says why and
  how to solve it. An admin can change it later:
  [Sandbox or host](/docs/user/concepts/permissions.md#sandbox-or-host).
- **New project › A new folder** makes the folder for you, with a Git
  repository and an empty first commit so that tasks can work in worktrees. It
  goes in `[git] projects_root` unless you choose another place, and never
  over a folder that exists. It is made on this machine; for a project on a
  runner, make the folder there and choose it.
- **From a thread.** An agent in Agent mode can create a project for you, in
  any of these ways: [Create a project from a thread](/docs/user/concepts/agent-mode.md#create-a-project-from-a-thread).
- **New project › Clone a repository** (the project switcher, or Manage
  projects) starts from a GitHub, GitLab or any git URL instead of a folder:
  the URL, an optional branch, how git signs in, and where the clone goes,
  by default `[git] projects_root` (your home folder when unset; the
  container image sets its projects volume). The server clones as you with
  git's progress shown beside a Stop button (`POST /api/projects/clone` and
  its job), then creates the project from the clone and opens its empty
  dashboard, ready for a first task. Git never prompts: a public repository
  needs nothing, ssh uses this machine's keys, and a private https
  repository signs in with a stored [connection](/docs/user/concepts/connections.md) that holds a
  GitHub or GitLab token for its host (`GH_TOKEN`, `GITHUB_TOKEN`, GitHub's
  MCP server token, `GITLAB_TOKEN` at `GITLAB_HOST`, …). The token reaches
  git through a credential helper bound to that host, never argv or the
  clone's `.git/config`, so later pushes use the agent's own sign-in. A
  clone runs on this machine only; a project on a runner is cloned there and
  chosen as a folder.
- **Project files.** The folder button in the top bar (or `F`) opens a file
  tree of the project's working directory on the right; it is closed by
  default and stays open across pages. Folders load as you expand them, and
  arrow keys walk the tree. Clicking a text file opens it in an overlay with
  line numbers; markdown files switch between the rendered document and plain
  text, and relative links in rendered markdown open the linked file. Files
  that are not UTF-8 text (audio, images, archives…) are not opened: the pane
  says what type they are instead. Reads are confined to the project folder:
  `..`, absolute paths and links that point outside are refused, and `.git` is
  not shown. Text is capped at the first 1 MiB per file. When the project is
  a git checkout, names take VS Code's git colours with a status letter at
  the right (`M` modified, `A` added, `U` untracked, `R` renamed, `!` merge
  conflict); a folder holding changes gets a dot in the colour of its
  strongest change, and ignored files are dimmed. Outside git the tree stays
  plain. The status reloads with the tree (reopening the pane or the reload
  button).
- **Active branch.** In a git checkout, a bar under the file pane's header
  shows the branch the project's work tree has checked out (or the commit of
  a detached HEAD). Clicking it opens a filterable list of the repository's
  local branches, newest commit first; pick one (arrow keys and Enter work
  too) to check it out with `git switch`. Switching is offered only while no
  active task works in that work tree: a task that is starting, running,
  waiting for input or waiting on its own background work keeps it from
  switching, and the panel names those tasks and updates as they settle. A
  task in review, or one isolated in its own worktree, does not block. A
  branch checked out in another worktree is listed but cannot be picked.
  Uncommitted changes come along to the new branch; git refuses the switch,
  and nothing moves, when it would have to overwrite them.
- **Archiving a project.** **Manage…** in the project menu lists every
  project; the archive button takes one out of the menu and keeps its tasks,
  folder and library, and the same button restores it. Deleting a project
  keeps its tasks, so it is refused while it has any; an archived sample
  project is the exception, and **Delete the sample** removes it with its
  tasks, their worktrees and its folder in the data directory. An agent can
  [propose deleting a project](/docs/user/concepts/agent-mode.md#delete-from-a-thread);
  only a signed-in admin accepts it.
- **The project decides where work happens.** New tasks default to the project's
  path (explicit request > template > project), and a project's tasks
  never appear on another project's board.
- **The project decides its container image.** With container isolation on,
  a project's tasks and checks run in the image its repository's
  `.devcontainer/devcontainer.json` describes (an image, a Dockerfile or a
  Compose service, with its features; the agents added), the default image,
  or one it names: **Project settings → Container image**, which also
  shows the image in use and whether it is built
  ([Project images](/docs/user/guides/container-isolation.md#project-images-devcontainers)).
- **Protected branches.** **Project settings → Protected branches** names the
  branches that no agent merges into by itself, such as `main` or `release/*`
  (`*` stands for any text). It concerns
  [agents on Autopilot](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks);
  people merge as before. It starts empty, which means any branch. An agent can
  [propose a change](/docs/user/concepts/agent-mode.md#change-protected-branches);
  only a signed-in admin accepts it. The same goes for the
  [permission modes](/docs/user/concepts/agent-mode.md#change-what-agents-may-do-without-asking)
  of a project.
- **Mark tasks done after their merge.** Off by default. With it on, merging a
  task's request on GitHub or GitLab marks the task done, when nothing in it is
  left open ([how it works](/docs/user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge)).
- **Claude scratchpads are cleaned on done.** For each ended Claude session,
  Delta Agent removes `/tmp/claude-<uid>/<project-slug>/<session-id>/` when the task
  is marked done or pruned by retention. It first checks visible process
  arguments for every user, then same-user process environments, working
  directories, open files and mappings through `/proc`, and scans the project's
  source files for the literal path. The cleaner skips its own process, and a
  permission-refused same-user process is ignored only when its readable
  arguments do not mention the scratchpad and its start time—or an unbroken
  non-reaper parent chain—predates the session's first run. The reference scan streams
  text up to 20,000 files / 64 MiB; files detected as binary by the NUL sniff do
  not count toward those limits. Any other live use, unreadable same-user
  process state or incomplete reference scan keeps the folder and writes a
  `scratchpad.cleanup`
  timeline row; a successful removal records `bytes_freed`. Retention records
  the deletion first and skips scratchpad cleanup after cancellation.
  **Project settings → Clean Claude scratchpads** opts a project out. Use that
  for an external script that treats a session scratchpad as a persistent
  render/output folder. Codex and OpenCode scratch directories are not touched.
  With `[agent_user]` set, a session missing from the server's own
  `/tmp/claude-<uid>` tree is looked for in the agent's tree: the server scans
  the project for references, then runs `delta-agent scratchpad-clean` as the
  agent through the sudo rule, which makes the same process and link checks as
  that user and removes the folder. The agent user gets traverse on the
  binary's folder for that; a failure to run it is a stated `error` row.
  A task's runs on a remote runner are cleaned on that runner, with the same
  checks there (its processes, its checkout) and, with `[agent_user]`, as
  the runner's agent account through its own sudo rule. A runner that is not
  connected at that moment keeps the folder, and the `error` row says so.
- **Skills are project-local.** `Import` on the Library page copies them from
  another project, and importing one again reuses the existing copy.
- **Every project starts with the Delta Agent guide.** Thirteen built-in skills
  are seeded into the library at project creation and at boot if missing: six
  control-plane guides (`Delta Agent task protocol`, `Delta Agent workspace protocol`,
  `Delta Agent knowledge protocol`, `Delta Agent learning capture`, `Delta Agent API
  and automation`, `Delta Agent work tracking`), `Delta Agent artifacts`, and six
  artifact guides
  (`Artifact: HTML page`, `Artifact: document`, `Artifact: slide deck`,
  `Artifact: design board`, `Artifact: whiteboard`, `Artifact: image`). They are ordinary skills:
  select one per task. `Delta Agent artifacts` is
  also loaded into every task, so any agent can publish a deliverable; archive
  it to opt a project out. Agents can also drive Delta Agent itself: every run
  gets `DELTA_AGENT_URL`, `DELTA_AGENT_PROJECT_ID`, `DELTA_AGENT_TASK_ID` and its own
  task-scoped `DELTA_AGENT_TOKEN`, and every task points at the `Delta Agent API and
  automation` guide, so "set up a nightly check" can create the schedule. The
  guide keeps done, rubric checks, approvals, merges and admin with the human,
  and the server refuses those to a run's token with `403 human_gate`. The
  token reaches its own task's project only: another project's rows are `404`
  to it and its lists `403 project_forbidden`;
  archive it to opt a project out. Edits and archive decisions survive a restart, and an
  unedited built-in is refreshed when Delta Agent ships a newer version. The
  Library marks them `delta-agent` and hides hard delete.
- **Skills are listed by group.** A skill may name one group (the built-ins
  sit under `Delta Agent` and `Artifacts`; a skill without one is `Ungrouped`).
  Library → Skills and the skill pickers in the agent and task dialogs show
  each group as a heading you can collapse; a search opens every group with a
  match. Which groups you collapsed is remembered per project in the browser,
  once for the Library and once for the pickers.
- **Skills from GitHub.** Library → Skills → **Load skills from GitHub** takes
  a repository URL (or a `/tree/<branch>/<folder>` link), clones it shallowly
  with your local git credentials and lists every folder holding a `SKILL.md`.
  Pick the ones you want; they are imported under a group named `owner/repo`
  and marked `github`. That group's heading shows the commit they came from,
  **Add** (scan again for more) and **Update**, which pulls the latest commit
  and replaces each skill's name, description, when to use and instructions
  while keeping its tags, group, archive state and agents. Scripts and
  reference files beside `SKILL.md` come along (up to 200 files, 1 MiB each
  and 4 MiB per skill; larger ones are left out and counted): a run that uses
  the skill gets them in `.delta-agent-artifacts/skill-files/<skill id>/`, and
  the skill's text in the task context points there. **Update** refreshes
  them too, and the next run writes the new set. Editing such a skill lists
  them (path, size, executable) and opens a text file in the read-only file
  viewer, so you can check what it will put into a task before attaching it.
  Agents cannot import or update GitHub skills (`403 human_gate`).
- **A project with tasks cannot be deleted**; the work history is kept. Empty
  projects delete with their agents, skills, automations and artifacts.

Projects live in SQLite (`project`), not `config.toml`, so they can be created
from the UI. Rows written before projects existed are adopted by the first
project created.

## Insights

**Insights** (`g n`) shows a project's recorded history over the last 8, 13 or
26 calendar weeks, cut in your time zone (Settings → Your account → Time
zone, else your browser's):
- **Spend by agent**: output tokens or cost per agent per week, plus
  totals by agent kind and model. Cost shows work billed by API key apart
  from work on a subscription account (see billing per account under
  [All projects](/docs/user/concepts/projects.md#all-projects)): subscription work is hatched,
  at its list-price value, above the solid API-key bars, and tables give it
  on a line of its own. The split follows the spend limits' rule, so the
  API-key figure for a span is what the project's budget counts.
- **Context use**: how many runs peaked above 200k tokens of context and
  their share of the cost, then the runs that stand out (long, compacted, or
  with a cache rewrite), costliest first, with a filter for each. A run shows
  its first prompt and how much of it came from the prompt cache, its peak,
  its compactions and its cache rewrites: calls whose context had been cached,
  yet more than half of it went uncached again, as when the cache expired
  while a turn waited (the first call, and the first after a compaction,
  start a new context and never count). Claude, Codex, OpenCode and
  Antigravity CLI record these figures as they run. Delta Agent reads Claude's
  per-call usage and `compact_boundary` records, Codex's token counts and
  `compacted` records, OpenCode's assistant messages and compaction summaries,
  and Antigravity CLI's `PLANNER_RESPONSE` calls (which have no compaction
  records). The same
  figures appear on the task's run panel and in a bake-off's comparison, and
  `delta-agent doctor --fix-usage` counts them for ended runs.
- **Waiting on you**: time held at a prompt or sitting in review, with the
  median and p90 wait.
- **Outcomes and retries**: done, failed, stopped and open tasks, and runs per
  task per agent.
- **Schedules**: what each schedule created, what it skipped and its last
  occurrence.

Every chart has a table view. Some of it is approximate, and the page says so:
- Claude reports its cost when its agent exits; until then, and for an agent
  that was killed, Delta Agent prices its calls at models.dev list prices, which
  run a few percent below Claude Code's own figure. Codex reports tokens only,
  and OpenCode reports zero for a model it reaches through a subscription
  (OpenCode Go, a ChatGPT or Claude login), so Delta Agent prices their tokens at
  list price too (see [Usage cost](/docs/user/concepts/usage-limits.md#usage-cost)). A model without a list price
  counts in tokens only.
- A run counts in the week it started.
- Waits use recorded `task.status` transitions where available; older history
  is rebuilt from the timeline and user messages.

The endpoint is `GET /api/projects/{id}/insights?weeks=N`; see
[docs/contracts/api.md](/docs/contracts/api.md#insights).

## All projects

Select the **Delta Agent** logo in the sidebar or **More → All projects** on mobile. The dashboard
at `/platform` compares spend and token usage across projects. Its charts and
tables use the same time windows as project Insights, and show API-key spend
and subscription work (hatched, at list price) apart in the same way. Tasks
the API started without a project show as **Unfiled tasks** and count in the
totals, as they do in the platform spend limits. Agent chats are not in them.

Under **Spend limits**, bound what agents billed by the token (API keys rather
than a subscription) can spend across all projects:

- **Daily** and **monthly limits** cover every task, unfiled ones included, and
  every Agent chat, per UTC day and month.
- The **automation daily limit** covers tasks that schedules and triggers
  start and the subtasks their agents create, so an automation looping on a
  failing job cannot run up a bill. [Scheduled questions](agent-mode.md#schedules)
  in Agent chats count too. Work a person started is never held by it.
- The **task limit** pauses any task once it has spent that much since a
  person last replied: Delta Agent interrupts the agent (Esc) and moves the task
  to `needs_input` with the reason in the conversation. Your reply, a
  handback or a retry lets it go on for one more limit; an agent's message
  cannot. An agent that keeps spending through three interrupts is stopped.
- **Early warning** (80% by default) sends one alert per limit and period
  before the limit is hit, then one at the limit: a desktop notification, a
  timeline row and a `spend_alert` webhook.

A reached budget holds queued work (`platform_budget_reached`,
`automation_budget_reached`) and refuses starts, retries and follow-up prompts
until the period resets or the limit is raised. Work already running carries on
until its task limit pauses it, so with a task limit set the worst case of a
budget is about the limit plus one task limit per running task.

**Agent chats** have no project, so only the limits for all projects count them,
and Insights does not show them: under the budgets you see which part of the
spend chats made. A reached budget refuses the next message or report with the
reason, and keeps the message in the chat; a scheduled question is skipped. An
alert says what was spent, never whose chat it was or what it was about.
Deleting a chat does not lower the spend. Chats count from the version that
added this; earlier ones do not.

**Billing per account.** Delta Agent prices every run at list rates, including
work on a subscription, which costs nothing per token. Under **Settings →
Subscriptions → Advanced → Billing**, mark each plan that pays for work as **Subscription** or
**API key**: each Claude account, ChatGPT (Codex and OpenCode's `openai/<model>`
sign-in), OpenCode Go (also Claude Code and Codex tasks on `opencode-go/<model>`
models), OpenCode's Mistral and Google Gemini plans (`mistral/<model>` and
`google/<model>`), and Antigravity CLI while `agy` is configured. The hint
next to a plan shows the subscription its usage reading reports (such as
Max). Budgets and the task limit count only API-key
work, so subscription work never holds, refuses or pauses a task, and its
list-price value is shown apart (“not counted”). A plan you have not set counts
like an API key, as all work did before. A run records its paying plan's
billing when it starts, so a change applies to work from then on and to the
plan's runs from before it had a billing mode.

Under **Project cost controls**, select a project and set a monthly USD limit,
a task limit for its tasks (the lower of it and the platform task limit
applies), allowed agent types, or allowed Claude accounts, and which plans'
[extra usage](usage-limits.md#limit-aware-queue) its tasks may spend. Like the platform
limits it counts only API-key work (see billing per account). The limit resets at
midnight UTC on the first of each month. A blank limit allows unlimited spend.
A zero limit pauses new agent work. Delta Agent holds queued work and refuses
starts, retries, and follow-up prompts that the policy disallows. The limits
use recorded transcript costs, with each run charged to the day and month in
which it started, so work in progress or usage still to be reported can take
spend past a budget until a task limit pauses it.
