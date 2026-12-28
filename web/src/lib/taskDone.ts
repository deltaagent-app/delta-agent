import type { GitBranch, IssueRef, Task, TaskBranch } from "./api";

/* What Mark done and Merge go by, for the task's page and its card in an
   Agent chat. No React, so node --test can import it (scripts/taskDone.test.mjs). */

/** What Mark done asks before it goes ahead, in this order. */
export type DoneStep = "background" | "subtasks" | "rubric" | "checks";

/** How much of each there is to ask about. */
export type DoneQuestions = Record<DoneStep, number>;

/**
 * The next thing to ask once `after` was confirmed; null marks the task done.
 * Closing a task ends the work it left running and the agent its subtasks
 * report to. The question about open criteria names the checks too, so
 * confirming it is the last one.
 */
export function nextDoneStep(open: DoneQuestions, after?: DoneStep): DoneStep | null {
  if (!after && open.background) return "background";
  if ((!after || after === "background") && open.subtasks) return "subtasks";
  if (after === "rubric" || after === "checks") return null;
  return open.rubric ? "rubric" : open.checks ? "checks" : null;
}

export type MergeState = Pick<GitBranch, "merged" | "merged_by" | "ahead">;

/**
 * The base has a merged branch's changes but not its commits: a squash or
 * rebase merge, as GitHub and GitLab do them.
 */
export function mergedByPatch(branch: MergeState): boolean {
  return branch.merged && (branch.merged_by === "patch" || branch.ahead > 0);
}

/** Statuses in which something may still write to the task's checkout. */
const WRITING: readonly string[] = ["queued", "starting", "running", "needs_input", "waiting"];

/** The branch a task leaves, and what a merge of it would do. */
export function taskMerge(task: Pick<Task, "status" | "run">, taskBranch: TaskBranch | null) {
  // Waiting counts as active: background work may still be writing to the
  // checkout, so worktree upkeep and pull requests wait for it.
  const active = WRITING.includes(task.status);
  const runWorktree = task.run?.worktree_path;
  // A task that worked in the shared checkout on a branch other than the
  // base: it can merge and open a request too, but has no worktree to clean.
  const sharedBranch = !runWorktree && taskBranch && !taskBranch.isolated ? taskBranch.branch : undefined;
  // Every commit already on the base: a merge changes nothing. A squash- or
  // rebase-merged branch still merges its commits, so it does not count.
  const commitsOnBase = taskBranch ? taskBranch.branch.merged && !mergedByPatch(taskBranch.branch) : false;
  return {
    active,
    runWorktree,
    sharedBranch,
    runBranch: task.run?.branch || sharedBranch?.name,
    mergeBase: taskBranch?.base || task.run?.base_branch,
    commitsOnBase,
    // Where a merge into the base runs: the checkout that has it checked out,
    // null for nowhere (only the ref moves), undefined while unknown or when
    // there is nothing to merge.
    mergeCheckout: taskBranch && !commitsOnBase ? (taskBranch.base_checkout ?? null) : undefined,
    canMerge: !active && Boolean(runWorktree || sharedBranch),
    // Its own worktree has changes that no commit holds: a merge leaves them out.
    uncommitted: !active && Boolean(taskBranch?.isolated && taskBranch.branch.checkout?.dirty),
  };
}

/**
 * The issue that a done task leaves for a person to close: Delta Agent moves it
 * to in review once no other task on it is open, and never further.
 */
export function issueToClose({ status, question, issue }: Pick<Task, "status" | "question" | "issue">): IssueRef | null {
  return status === "done" && !question && issue?.status === "in_review" ? issue : null;
}
