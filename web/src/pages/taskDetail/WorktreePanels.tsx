import { useViewer, canOperate } from "../../lib/viewer";
import type { ReactNode } from "react";
import {
  providerOfRequestURL,
  type GitBranch,
  type RequestProvider,
  type Task,
  type TaskBranch,
} from "../../lib/api";
import { mergedByPatch, mergedDetail, nothingToMerge, nothingToPropose } from "../../lib/branches";
import { Link } from "../../lib/router";
import { formatNumber } from "../../lib/format";
import { t, tRich } from "../../i18n";
import { Icon } from "../../components/Icon";
import { RequestStatusStrip } from "../../components/RequestSignals";
import { Button } from "@astryxdesign/core/Button";
import { MetaRow } from "./parts";

/** Merged into the base, or how far the branch is ahead of and behind it. */
function BranchStateLine({ taskBranch }: { taskBranch: TaskBranch }): ReactNode {
  const { branch, base } = taskBranch;
  return (
    <p className="branch-state">
      {branch.merged ? (
        <span className="branch-state__item" title={mergedDetail(branch, base)}>
          <Icon name="check" size={12} />
          {tRich("taskDetail.branchState.merged", {
            method: mergedByPatch(branch) ? "patch" : "commits",
            base: <span className="mono">{base}</span>,
          })}
        </span>
      ) : (
        <span className="branch-state__item tabular">
          {tRich("taskDetail.branchState.aheadBehind", {
            ahead: formatNumber(branch.ahead),
            behind: formatNumber(branch.behind),
            base: <span className="mono">{base}</span>,
          })}
        </span>
      )}
      {branch.checkout?.dirty ? (
        <span className="branch-state__item branch-state__item--caution">
          <Icon name="warning" size={12} />
          {t("taskDetail.branchState.dirty")}
        </span>
      ) : null}
    </p>
  );
}

/** The worktree a task ran in: its facts, merge, clean up and the request. */
export function WorktreePanel({
  task,
  runWorktree,
  taskBranch,
  prURL,
  prURLProvider,
  runBranch,
  mergeBase,
  canMaintainWorktree,
  canCleanup,
  canOpenPR,
  gitReviewOn,
  railProvider,
  onMerge,
  onCleanup,
  onOpenRequest,
}: {
  task: Task;
  runWorktree: string;
  taskBranch: TaskBranch | null;
  prURL: string | undefined;
  prURLProvider: RequestProvider | undefined;
  runBranch: string | undefined;
  mergeBase: string | undefined;
  canMaintainWorktree: boolean;
  canCleanup: boolean;
  canOpenPR: boolean;
  gitReviewOn: boolean;
  railProvider: RequestProvider;
  onMerge: () => void;
  onCleanup: () => void;
  onOpenRequest: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  return (
    <section className="rail-panel worktree-panel">
      <h2 className="rail-panel__title">{t("taskDetail.worktree.title")}</h2>
      <div className="meta-list">
        <MetaRow label={t("taskDetail.field.branch")} value={task.run?.branch} copy />
        <MetaRow label={t("taskDetail.field.base")} value={task.run?.base_branch} />
        <MetaRow
          label={t("taskDetail.field.baseCommit")}
          value={task.run?.base_commit ? task.run.base_commit.slice(0, 8) : undefined}
          copy
        />
        <MetaRow label={t("taskDetail.field.path")} value={runWorktree} copy />
      </div>
      {taskBranch?.isolated ? <BranchStateLine taskBranch={taskBranch} /> : null}
      {prURL ? (
        <a
          className="worktree-panel__pr"
          href={prURL}
          target="_blank"
          rel="noreferrer noopener"
          title={prURL}
        >
          <Icon name="external" size={13} />
          <span className="worktree-panel__pr-label">
            {t("taskDetail.request.label", { provider: prURLProvider ?? "" })}
          </span>
          <span className="worktree-panel__pr-url mono">
            {prURL.replace(/^https?:\/\//, "")}
          </span>
        </a>
      ) : null}
      {prURL ? <RequestStatusStrip url={prURL} project={task.project_id} merge={task.merge_follow?.merge} /> : null}
      {operates ? (
        <div className="worktree-panel__actions">
          {task.question ? null : (
            <Button
              label={t("taskDetail.branch.merge")}
              size="sm"
              icon={<Icon name="merge" size={13} />}
              tooltip={
                canMaintainWorktree
                  ? t("taskDetail.branch.mergeHint", {
                      branch: task.run?.branch ?? t("taskDetail.fallback.theBranch"),
                      base: mergeBase ?? t("taskDetail.fallback.theBaseBranch"),
                    })
                  : t("taskDetail.worktree.mergeStopFirst")
              }
              isDisabled={!canMaintainWorktree}
              onClick={onMerge}
            />
          )}
          <Button
            label={t("taskDetail.worktree.cleanup")}
            variant="destructive"
            size="sm"
            icon={<Icon name="trash" size={13} />}
            tooltip={
              canCleanup
                ? t("taskDetail.worktree.cleanupHint")
                : task.run?.status !== "ended"
                  ? t("taskDetail.worktree.cleanupLive")
                  : t("taskDetail.worktree.cleanupStopFirst")
            }
            isDisabled={!canCleanup}
            onClick={onCleanup}
          />
          {gitReviewOn && !task.question ? (
            <Button
              label={
                prURL
                  ? t("taskDetail.request.update", { provider: railProvider })
                  : t("taskDetail.request.open", { provider: railProvider })
              }
              size="sm"
              icon={<Icon name="external" size={13} />}
              tooltip={
                canOpenPR
                  ? t("taskDetail.request.pushHint", {
                      branch: runBranch ?? t("taskDetail.fallback.theBranch"),
                    })
                  : t("taskDetail.request.stopFirst")
              }
              isDisabled={!canOpenPR}
              onClick={onOpenRequest}
            />
          ) : null}
        </div>
      ) : null}
      <p className="worktree-panel__note">
        {task.question
          ? t("taskDetail.worktree.noteQuestion")
          : canMaintainWorktree
            ? t("taskDetail.worktree.note", {
                base: mergeBase ?? t("taskDetail.fallback.theBaseBranch"),
              })
            : gitReviewOn
              ? t("taskDetail.worktree.noteLockedRequest", { provider: railProvider })
              : t("taskDetail.worktree.noteLocked")}
      </p>
    </section>
  );
}

/** A branch of its own in the shared checkout: merge and the request, no cleanup. */
export function SharedBranchPanel({
  task,
  sharedBranch,
  taskBranch,
  prURL,
  canMergeShared,
  canOpenPR,
  gitReviewOn,
  railProvider,
  onMerge,
  onOpenRequest,
}: {
  task: Task;
  sharedBranch: GitBranch;
  taskBranch: TaskBranch;
  prURL: string | undefined;
  canMergeShared: boolean;
  canOpenPR: boolean;
  gitReviewOn: boolean;
  railProvider: RequestProvider;
  onMerge: () => void;
  onOpenRequest: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  return (
    <section className="rail-panel worktree-panel">
      <h2 className="rail-panel__title">{t("taskDetail.sharedBranch.title")}</h2>
      <div className="meta-list">
        <MetaRow label={t("taskDetail.field.branch")} value={sharedBranch.name} copy />
        <MetaRow label={t("taskDetail.field.base")} value={taskBranch.base} />
        <MetaRow
          label={t("taskDetail.field.checkout")}
          value={sharedBranch.checkout?.path ?? taskBranch.repo}
          copy
        />
      </div>
      <BranchStateLine taskBranch={taskBranch} />
      {prURL || sharedBranch.pr_url ? (
        <a
          className="worktree-panel__pr"
          href={prURL || sharedBranch.pr_url}
          target="_blank"
          rel="noreferrer noopener"
          title={prURL || sharedBranch.pr_url}
        >
          <Icon name="external" size={13} />
          <span className="worktree-panel__pr-label">
            {t("taskDetail.request.label", {
              provider: providerOfRequestURL(prURL || sharedBranch.pr_url) ?? "",
            })}
          </span>
          <span className="worktree-panel__pr-url mono">
            {(prURL || sharedBranch.pr_url || "").replace(/^https?:\/\//, "")}
          </span>
        </a>
      ) : null}
      {prURL || sharedBranch.pr_url ? (
        <RequestStatusStrip
          url={(prURL || sharedBranch.pr_url) as string}
          project={task.project_id}
          merge={task.merge_follow?.merge}
        />
      ) : null}
      {operates ? (
        <div className="worktree-panel__actions">
          <Button
            label={t("taskDetail.branch.merge")}
            size="sm"
            icon={<Icon name="merge" size={13} />}
            tooltip={
              !canMergeShared
                ? t("taskDetail.sharedBranch.mergeStopFirst")
                : sharedBranch.merged
                  ? nothingToMerge(sharedBranch, taskBranch.base)
                  : t("taskDetail.branch.mergeHint", {
                      branch: sharedBranch.name,
                      base: taskBranch.base,
                    })
            }
            isDisabled={!canMergeShared || sharedBranch.merged}
            onClick={onMerge}
          />
          {gitReviewOn ? (
            <Button
              label={
                prURL
                  ? t("taskDetail.request.update", { provider: railProvider })
                  : t("taskDetail.request.open", { provider: railProvider })
              }
              size="sm"
              icon={<Icon name="external" size={13} />}
              tooltip={
                !canOpenPR
                  ? t("taskDetail.request.stopFirst")
                  : sharedBranch.merged
                    ? nothingToPropose(sharedBranch, taskBranch.base)
                    : t("taskDetail.request.pushHint", { branch: sharedBranch.name })
              }
              isDisabled={!canOpenPR || sharedBranch.merged}
              onClick={onOpenRequest}
            />
          ) : null}
        </div>
      ) : null}
      <p className="worktree-panel__note">
        {canMergeShared
          ? gitReviewOn
            ? tRich("taskDetail.sharedBranch.noteWithBranches", {
                base: <span className="mono">{taskBranch.base}</span>,
                link: (chunks) => <Link to="/branches">{chunks}</Link>,
              })
            : tRich("taskDetail.sharedBranch.note", {
                base: <span className="mono">{taskBranch.base}</span>,
              })
          : gitReviewOn
            ? t("taskDetail.sharedBranch.noteLockedRequest", { provider: railProvider })
            : t("taskDetail.sharedBranch.noteLocked")}
      </p>
    </section>
  );
}
