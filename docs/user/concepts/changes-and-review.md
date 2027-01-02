# Changes, review and pull/merge requests

Every task in a git checkout has a **Changes** tab; a worktree is no longer
required. A settled turn lands in **review** so a person can read the reply,
inspect the changes and checks, leave comments or send the task back to work.
Review is never automatic: only you mark a task done, with five narrow
exceptions: [automation tasks](/docs/user/concepts/automations.md#automation-tasks-close-themselves),
[an agent you set to Autopilot](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks),
for a task it started,
[questions about the code](/docs/user/concepts/agent-mode.md#ask-about-the-code),
which change nothing,
[tasks you merged on GitHub or GitLab](/docs/user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge),
in a project where you switched that on, and
[tasks an agent started and judges done](/docs/user/concepts/agent-mode.md#let-an-agent-close-tasks-it-judges-done),
where you let it close them. The task's [issue](/docs/user/concepts/issues.md) stays in
review after that, until you close it or an agent does that
[you let](/docs/user/concepts/agent-mode.md#let-an-agent-close-issues-it-judges-done).
[Branches and pull requests](/docs/user/guides/worktrees-and-merging.md) move
that work out of the task and into your base branch or tracker.

A new task in a git checkout (a repository with at least one commit) runs in
its own worktree by default, so agents working at the same time never write to
the same files. **Own worktree** starts ticked in New task and Start issue, and
an API call that omits `worktree` gets one too. Untick it, or give a
template **Default to an isolated worktree** off, to run in the project folder
instead. A folder outside git, or a server with `[git] worktrees = false`,
always runs tasks in the folder itself.

- **Worktree task**: the worktree against its base commit, as before.
- **Shared checkout**: when the task first starts, Delta Agent snapshots the
  whole checkout as a git tree through a temporary index (the real index,
  `HEAD` and files are untouched). The tab compares that snapshot with the
  checkout now, so it also shows other tasks' and your own edits since then.
  Files the task's own file tools edited are tagged *this task*; shell commands
  are not tracked. Retry and resume keep the first snapshot. A folder outside
  git shows why there is nothing to compare, and the task runs as usual.
- **Review comments**: click a line number (or Tab to it, arrows to move,
  Enter) to comment on a line, or *Comment on file*. Comments stay in this
  browser per task until sent. **Send review** posts them as one message
  (file, line, quoted line, comment) when the agent is live and its turn has
  settled; otherwise it opens a follow-up prefilled with the review.
- **From a thread**: an agent in Agent mode can
  [push the branch and open the request](/docs/user/concepts/agent-mode.md#let-an-agent-push-a-branch)
  for you, also as a draft.
- **Open PR / Open MR** (worktree tasks, in the rail): pushes the branch to its
  remote and opens a **GitHub** pull request (`gh pr create`), a **GitLab**
  merge request (`glab mr create`), an **Azure DevOps** pull request
  (`az repos pr create`, from the Azure CLI's `azure-devops` extension), or a
  **Gitea / Forgejo** or **Bitbucket Cloud** pull request through its API, with a
  title and description you confirm (defaults: the task title and its brief).
  The dialog lets you choose the provider: it preselects the
  provider of a request already open, else your last choice for that
  repository, else the one the remote's address names
  (`github.com`/`*github*`, `gitlab.com`/`*gitlab*`,
  `dev.azure.com`/`*.visualstudio.com`, or a `…/{project}/_git/{repo}` path
  for Azure DevOps Server), else GitHub. A self-hosted GitHub or GitLab on its
  own domain is not detected, so pick it once. It refuses an active task,
  uncommitted worktree changes, a missing remote, and a missing or signed-out
  `gh`/`glab`/`az`, each with its own error, before anything is pushed. For
  Azure DevOps that means the `azure-devops` extension is installed and the
  signed-in identity (`az login`, or a personal access token from
  `az devops login` or `AZURE_DEVOPS_EXT_PAT`) can read the repository; the
  organization, project and repository come from the remote's address, and a
  description longer than Azure DevOps' 4000-character limit is shortened.
  For Gitea / Forgejo, enable a project API connection whose HTTPS URL is the
  forge host or its `/api/v1` endpoint and whose environment includes
  `GITEA_TOKEN` or `FORGEJO_TOKEN`. For Bitbucket Cloud, use an API connection
  to `https://api.bitbucket.org` (or its `/2.0` endpoint) with
  `BITBUCKET_EMAIL` and `BITBUCKET_API_TOKEN`. The base branch upstream selects
  the target repository; the push remote selects the source. GitHub and GitLab
  receive an explicit target repository for fork requests.
  Nothing is force-pushed. The link is shown in the rail and recorded on the
  timeline. `delta-agent doctor` reports `gh` and `glab` as optional
  checks, and `az` when a project's remote is on Azure DevOps.
- **Merge without a worktree**: a task in the shared checkout records the
  branch that checkout has checked out, at start and whenever a turn settles.
  When that branch is not the repository's default branch (`origin/HEAD`, else
  `main`, else `master`), the task page offers **Merge** and **Open PR / Open
  MR** for it too. If the default branch is not checked out anywhere, the merge
  only moves its ref (a `--no-ff` merge commit built with `git merge-tree`), so
  your checkout stays on the feature branch with its files untouched. If it is
  checked out, the merge runs there and refuses a checkout another live task
  works in. Uncommitted changes there are kept when the merge leaves their
  files alone; a merge that would change one of those files (or staged
  changes) is refused. A conflict changes nothing.

## Project checks

A **check** is a project command, such as `make verify`, that Delta Agent runs in
the task's working directory each time a turn settles into review. Define
checks in **Library → Rubrics → Checks** (`/api/checks`): a name, the command,
a timeout (default 600 s), *enabled*, and *run when a turn settles into
review* (off: only on request).

- **When**: on every move into review, the project's enabled run-on-review
  checks run one after another in the run's worktree (else the task's
  checkout). **Run all again** and per-check **Run again** run them on request
  for a task in review, stopped or failed, and so can
  [an agent in Agent mode](/docs/user/concepts/agent-mode.md#let-an-agent-run-checks).
  At most two tasks run checks at once.
- **How**: where the task's agent runs. By default `sh -c` in its own process
  group, as the user running Delta Agent, with Delta Agent's environment minus
  `DELTA_AGENT_TOKEN`. With [container isolation](/docs/user/guides/container-isolation.md#container-isolation) on, the
  command runs in a one-shot container like the task's instead, never on the
  host. With an [agent user](/docs/user/guides/agent-user.md#agent-user) set, it runs as that account through
  the same sudo rule as the agent, with only the terminal and locale
  variables, never as you. A check that cannot start there fails with the
  reason. A timeout, a stop, a reply that sends the task back to work, or a
  new attempt kills the whole group (and removes the check's container, or
  kills the agent account's processes as that account); the next settle runs
  the checks again. A server restart marks unfinished checks *interrupted*.
- **On a [remote runner](/docs/user/guides/remote-runners.md)**: a runner's task runs its checks
  in its checkout on the runner, two tasks at a time per runner, isolated as
  here: in a one-shot container like the task's with `[container]` on, as
  the runner's agent user with `[agent_user]` set, else with `sh -c` as the
  runner's user and the runner's environment minus Delta Agent's tokens, in a
  check scope of the runner's systemd user manager when its agents get one.
  Stopping, cancelling or timing them out stops them there and removes their
  container; a check whose runner disconnects fails with that reason, and is
  stopped there too. A runner of an older version runs only plain checks:
  with `[container]` or `[agent_user]` its checks fail with the reason
  until you update it. While the runner is away a
  manual run is refused and a review's checks are skipped with a note on the
  timeline.
- **Memory limits**: a check on the host or as the agent user runs in a
  systemd scope of its own when an agent would (task scopes on and a systemd
  user manager running), with the same `[task_scope]` limits as the agent:
  `memory_high`, `memory_max`, `memory_swap_max`, `OOMPolicy=continue`
  (where systemd knows it), and
  every process of the check at `oom_score_adjust`. An `npm test`, a
  Playwright run or a large `go test ./...` that runs away is throttled and
  killed inside its own scope instead of pushing your desktop into an
  out-of-memory kill. The unit is `delta-agent-check-<task>-<check run>.scope`
  under the task slice (`systemctl --user status 'delta-agent-check-*'` while
  it runs). A timeout or cancel sends SIGTERM as above, then kills the
  scope: Delta Agent writes `1` to its `cgroup.kill` (cgroup v2, Linux 5.14+),
  which ends every process in it, the agent account's included, and one
  that left the check's process group with `setsid` too; the same happens
  to what a check leaves running after it exits. The command reaches the
  shell as written: Delta Agent passes `--expand-environment=no` to a
  systemd-run that knows it (systemd 254+), which would otherwise expand
  `${VAR}` and `$$` in it. Without a systemd user manager a check is
  bounded as an agent is there: in a cgroup of Delta Agent's own,
  `delta-agent-check-<task>-<check run>.scope` beside the tasks', with the same
  limits and stop, removed after the check, where the server's cgroup has a
  delegated `tasks` folder beside it (Delta Agent's container image with the
  [Task memory](/docs/guides/remote.md#task-memory) opt-in), otherwise with
  every process at `oom_score_adjust`. With `[task_scope] enabled = false` a
  check runs as before, without a scope; a systemd-run that fails fails the
  check with its message. A check in a container gets the same limits from
  the engine.
- **What you see**: the **Checks** panel beside the definition of done (in the
  Details tab on narrow windows) shows a lamp per check, its duration, the
  last 64 KiB of output, **Run again**, and **Send failure to agent**, which
  sends the check's name, command and output tail as a message (or opens a
  follow-up when no agent is live). Results are also on the timeline
  (`check.passed`, `check.failed`, `check.cancelled`).
- **What it never does**: change the task's status, tick a rubric criterion
  or mark the task done. An agent on **Autopilot** needs a pass of every check
  before it [finishes a task](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks),
  on exactly the commit it merges. **Mark done** with a failing or unfinished check asks
  first, and the done record notes each check's state. A rubric criterion can
  name a check; the criterion then shows the check's latest result, and ticking
  it while the check fails asks first.
