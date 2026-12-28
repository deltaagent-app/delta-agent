/**
 * Shared wording for branch merges, cleanups and checkouts, used by the
 * Branches page and the task page's branch panel.
 */

import type { BranchCheckout, BranchTask, GitBranch, MergeResult, TaskStatus } from "./api";
import { shortPath } from "./format";
import { mergedByPatch, type MergeState } from "./taskDone";

export { mergedByPatch };
import { t } from "../i18n";

/**
 * Task states that are still working on a branch. The server refuses a
 * merge, request or cleanup while an owner is in one of them.
 */
const WORKING_STATUSES: readonly TaskStatus[] = ["queued", "starting", "running", "needs_input"];

export function isWorkingStatus(status: TaskStatus): boolean {
  return WORKING_STATUSES.includes(status);
}

/** The first owning task still working on the branch, if any. */
export function workingOwner(tasks: BranchTask[]): BranchTask | undefined {
  return tasks.find((task) => isWorkingStatus(task.status));
}

/** Task states "Clean up all" counts as finished with a branch. */
const FINISHED_STATUSES: readonly TaskStatus[] = ["done", "failed", "stopped"];

/**
 * Why "Clean up all" leaves a merged row alone, "" when it may remove the
 * row's worktree and delete its branch. The server applies the same rule
 * again (orchestrator mergedCleanupBlock) and also holds a branch any live
 * run still works on.
 */
export function bulkCleanupBlock(branch: GitBranch): string {
  const checkout = branch.checkout;
  if (!branch.merged) return t("branches.bulkBlock.notMerged");
  if (checkout?.main) return t("branches.bulkBlock.mainCheckout");
  if (checkout?.dirty) return t("branches.bulkBlock.dirty");
  if (checkout && !checkout.missing && !checkout.platform) {
    return t("branches.bulkBlock.foreignWorktree");
  }
  if (checkout && !checkout.missing && checkout.locked) return t("branches.bulkBlock.locked");
  const unfinished = branch.tasks.find((task) => !FINISHED_STATUSES.includes(task.status));
  if (unfinished) return unfinishedMessage(unfinished.title, unfinished.status);
  return "";
}

/** "“title” is <state>" for a task whose state is not finished. */
function unfinishedMessage(title: string, status: TaskStatus): string {
  switch (status) {
    case "review":
      return t("branches.bulkBlock.unfinished.review", { title });
    case "waiting":
      return t("branches.bulkBlock.unfinished.waiting", { title });
    case "needs_input":
      return t("branches.bulkBlock.unfinished.needsInput", { title });
    default:
      return t("branches.bulkBlock.unfinished.other", { title, status });
  }
}

export function shortSha(sha: string | undefined): string {
  return sha ? sha.slice(0, 8) : "";
}

/** "Merged into", or "Squash/rebase-merged into" when only the changes are on the base. */
export function mergedInto(branch: MergeState): string {
  return mergedByPatch(branch)
    ? t("branches.mergedInto.patch")
    : t("branches.mergedInto.commits");
}

/** "Merged into main", or "Squash/rebase-merged into main", as one sentence. */
export function mergedIntoBase(branch: MergeState, base: string): string {
  return mergedByPatch(branch)
    ? t("branches.mergedIntoBase.patch", { base })
    : t("branches.mergedIntoBase.commits", { base });
}

/** Hover text for a merged branch's flag. */
export function mergedDetail(branch: MergeState, base: string): string {
  return mergedByPatch(branch)
    ? t("branches.mergedDetail.patch", { count: branch.ahead, base })
    : t("branches.mergedDetail.commits", { base });
}

/** Why a merged branch has nothing left to merge or propose. */
export function nothingToMerge(branch: MergeState, base: string): string {
  return mergedByPatch(branch)
    ? t("branches.nothingToMerge.patch", { base })
    : t("branches.nothingToMerge.commits", { base });
}

/** "Nothing to merge" plus that there is nothing to propose either. */
export function nothingToPropose(branch: MergeState, base: string): string {
  return mergedByPatch(branch)
    ? t("branches.nothingToPropose.patch", { base })
    : t("branches.nothingToPropose.commits", { base });
}

/** "Main checkout", "Platform worktree", … for where a branch is checked out. */
export function checkoutKind(checkout: BranchCheckout | undefined): string {
  if (!checkout) return t("branches.checkout.none");
  if (checkout.missing) return t("branches.checkout.missing");
  if (checkout.main) return t("branches.checkout.main");
  if (checkout.platform) return t("branches.checkout.platform");
  return t("branches.checkout.other");
}

/** The toast after a merge: already merged, merged in a checkout, or written as a ref. */
export function mergeSummary(result: MergeResult): string {
  const branch = result.branch || t("branches.mergeSummary.theBranch");
  const base = result.base_branch || t("branches.mergeSummary.theBase");
  const commit = result.commit ? shortSha(result.commit) : "";
  const at = commit ? "yes" : "no";
  if (result.method === "none" || result.already_merged) {
    return t("branches.mergeSummary.already", { branch, base });
  }
  if (result.method === "ref") {
    return t("branches.mergeSummary.ref", { branch, base, commit, at });
  }
  if (result.method === "checkout" && result.checkout) {
    return t("branches.mergeSummary.checkout", { branch, base, commit, path: shortPath(result.checkout), at });
  }
  return t("branches.mergeSummary.plain", { branch, base, commit, at });
}

