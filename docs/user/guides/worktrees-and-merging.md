# Worktrees and merging

In a git checkout, a new task runs in its own **worktree** by default: a
separate folder on its own branch, under `[git] worktree_root` (default
`<data dir>/worktrees`), so agents working at the same time never edit the
same files. The branch keeps the task's work until you merge it into the base
branch or open a pull request. A task opened without a worktree, in a project
with `[git] worktrees = false`, or in a folder outside git runs in the shared
checkout instead; its changes are compared against a snapshot taken when it
started. See
[Changes, review and pull/merge requests](/docs/user/concepts/changes-and-review.md)
for diffs, review comments and opening pull requests.

## Branches

The **Branches** page (`g b`) lists, per repository of the selected project, every
local branch and every worktree that is not merged into the base branch (the
default branch; pick another in the page), newest commit first: commits ahead
and behind, the last commit, where it is checked out (the main checkout, a
Delta Agent worktree, missing or dirty) and the tasks that worked on it, linked to
their pages. Merged branches are hidden unless you show them. "Merged" means
every commit is reachable from the base, or the base has the commits' changes:
a branch squash- or rebase-merged on GitHub, GitLab or Azure DevOps shows as
**Squash/rebase-merged**. That is decided by comparing patches (`git patch-id`,
git 2.39 or later) and trees with the base's commits since the fork point; a
branch more than 200 commits ahead or 2,000 behind, or one left when a
listing's 10-second comparison budget runs out, is judged by ancestry only.

Actions, all yours (agents are told never to call them):

- **New task**, on a row that still has unmerged commits or uncommitted
  changes: opens the new task dialog on that branch. The task runs in the
  worktree that has the branch checked out, with its commits and uncommitted
  changes, or checks the existing branch out into a worktree of its own; it
  never branches anew. Only offered while every task that worked on the branch
  is done (continue a task in review, stopped or failed from its own page), and
  not for a branch checked out in the main checkout. Needs worktrees on. On a
  runner's row the task runs on that runner, in its worktree there or a new
  one under the runner's data folder; a runner of an older Delta Agent refuses
  it with a message to update it.
- **Merge** into the base, the same way as a task merge. Refused while a task
  that owns the branch is queued or active. The dialog names where the merge
  runs (the main checkout, the worktree that has the base checked out, or
  nowhere, when only the ref moves) and warns when that checkout has
  uncommitted changes.
- **Open PR / Open MR**, the same dialog as on a task page.
- **Clean up**: remove the worktree, delete the branch, or both. The base and
  a branch checked out in the main checkout are never deleted; a branch with
  unmerged commits (a squash- or rebase-merged one counts as merged) or a
  worktree with uncommitted changes needs **force**, and
  anything a live task still uses is refused. The deleted branch's last
  commit is shown so `git branch <name> <sha>` can restore it.
- **Clean up all**, on the **Merged, still around** tab: removes the worktree
  and deletes the branch of every merged row you leave ticked in its dialog,
  without force. A row stays as it is, with the reason shown, when a task that
  worked on it is not done, failed or stopped (one in review still has its
  agent), when any task's run still works on that branch, when it has
  uncommitted changes, when it is checked out in the main checkout or in a
  worktree Delta Agent did not create, or when its worktree is locked. The
  server judges every row again before it touches it.

An agent in Agent mode can pull, switch the branch and clean up merged branches for you,
[on a card](/docs/user/concepts/agent-mode.md#let-an-agent-update-your-local-branch).

## Pull requests

The **Pull requests** page (`g p`), folded under **Branches** in the rail,
lists every pull or merge request the selected project's tasks opened (from a
task page or the Branches page), with the tasks that opened it, and shows for
each what its provider reports. A
request opened outside Delta Agent for a task's branch (an agent running `gh pr
create` itself, or you in the browser) is found by branch after the task's
turn settles or while the page is open, and recorded on the task with a
`pr.found` timeline row:

- **State**: open, draft, merged or closed (**Open** and **Merged or closed**
  tabs).
- **Review**: approved, changes requested, or waiting for review (with the
  reviewers still to answer).
- **Comments**: how many, and how many review threads are still unresolved.
- **CI**: passed, failed or running, linked to the run; and merge conflicts
  with the target branch.

Statuses are read through the same CLIs that open requests (`gh`, `glab`,
`az` with the `azure-devops` extension), signed in as you; nothing else is
configured. A summary line counts what needs attention. Reading is read-only
and runs in the background: the list appears at once, each status fills in as
its CLI answers (Azure DevOps through Windows `az` can take ten seconds or
more), and a status is reused for 2 minutes (30 once closed, a day once merged)
unless you press **Refresh**, which asks again for the tab you are on. GitHub
and GitLab requests are read up to 25 per call, so a long list stays quick and
clear of rate limits. A CLI that is missing or signed out shows the command
that fixes it on that row.

## Mark tasks done after their merge

If you review and merge on GitHub or GitLab, Delta Agent can mark the task done
for you. Switch on **Project settings → Mark tasks done after their merge**. It
is off by default, and only an admin can change it; an agent never can.

When tasks in review are merged already, the setting says how many it would mark
done and asks whether to include them. Leave that off to count only merges from
then on.

A task is marked done when all of this holds:

- Its pull or merge request is **merged**, from the task's own branch in the
  project's repository. A draft, open or closed request does not count.
- The request held the task's **last commit**. Squash and rebase merges count too.
- **Nothing is uncommitted** in the task's worktree.
- The agent's **turn is over**, and no question, permission request, secret
  request or subtask is open.
- You confirmed the **whole definition of done**, if the task has one.

Otherwise the task stays in review and says why, for example "The task has a
commit that was not in the merged request". What Delta Agent cannot read counts
as not met.

**Keep one task open.** Choose **More → Keep open after its merge** on the task,
for example when you still want to try it on a phone.

It takes up to about three minutes after the merge, also when Delta Agent was
restarted in between. The issue and the worktree are treated as when you mark the
task done yourself, and the timeline names the request and the commit. Reopen the
task as usual: the same merge does not close it again.

This works for GitHub and GitLab. Azure DevOps does not tell Delta Agent which
commit was merged, so those tasks stay in review and say so. A task without a
worktree of its own stays in review too.
