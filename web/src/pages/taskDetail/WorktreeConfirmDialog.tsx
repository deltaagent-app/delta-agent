import { useState, type ReactNode } from "react";
import {
  cleanupTask,
  errorCode,
  errorMessage,
  mergeTask,
  type BranchCheckout,
  type Task,
  type TaskBranch,
} from "../../lib/api";
import { toast } from "../../hooks/useToasts";
import { mergedByPatch, mergeSummary } from "../../lib/branches";
import { t, tRich } from "../../i18n";
import { formatNumber, shortPath } from "../../lib/format";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { useRequestStatus } from "../../components/RequestSignals";
import { providerOfRequestURL } from "../../lib/requestProvider";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import type { ConfirmState } from "./actions";

/** The merge / cleanup confirmation's own state. */
export function useWorktreeConfirm() {
  const [confirmState, setConfirmState] = useState<ConfirmState | null>(null);
  const [confirmError, setConfirmError] = useState<string | null>(null);
  const [confirmBusy, setConfirmBusy] = useState(false);
  /** Opens the dialog for a merge or a cleanup. */
  const ask = (next: ConfirmState) => {
    setConfirmError(null);
    setConfirmState(next);
  };
  return {
    confirmState,
    setConfirmState,
    confirmError,
    setConfirmError,
    confirmBusy,
    setConfirmBusy,
    ask,
  };
}

export type WorktreeConfirmState = ReturnType<typeof useWorktreeConfirm>;

/** Merge the task's branch, or remove its worktree (then force it when dirty). */
export function WorktreeConfirmDialog({
  confirm,
  id,
  onDone,
  task,
  taskBranch,
  runBranch,
  mergeBase,
  commitsOnBase,
  mergeCheckout,
  runWorktree,
}: {
  confirm: WorktreeConfirmState;
  id: string;
  /** After a merge or cleanup went through: reload what it changed. */
  onDone: () => void;
  task: Task;
  taskBranch: TaskBranch | null;
  runBranch: string | undefined;
  mergeBase: string | undefined;
  /** Every commit already on the base: a merge changes nothing. */
  commitsOnBase: boolean;
  /**
   * Where a merge into the base runs: the checkout that has it checked out,
   * null for nowhere (only the ref moves), undefined while unknown or when
   * there is nothing to merge.
   */
  mergeCheckout: BranchCheckout | null | undefined;
  runWorktree: string | undefined;
}): ReactNode {
  const {
    confirmState,
    setConfirmState,
    confirmError: error,
    setConfirmError,
    confirmBusy: busy,
    setConfirmBusy,
  } = confirm;

  const onClose = () => {
    if (busy) return;
    setConfirmState(null);
    setConfirmError(null);
  };

  const runConfirm = async () => {
    if (!confirmState || busy) return;
    setConfirmBusy(true);
    setConfirmError(null);
    try {
      if (confirmState.kind === "merge") {
        const result = await mergeTask(id);
        toast.success(mergeSummary(result));
      } else {
        const result = await cleanupTask(id, confirmState.force);
        toast.success(
          result.removed
            ? t("taskDetail.cleanup.removed")
            : t("taskDetail.cleanup.alreadyGone"),
        );
      }
      setConfirmState(null);
      onDone();
    } catch (actionError) {
      const code = errorCode(actionError);
      if (
        confirmState.kind === "cleanup" &&
        !confirmState.force &&
        code === "worktree_dirty"
      ) {
        setConfirmState({ kind: "cleanup", force: true });
        setConfirmError(
          errorMessage(actionError)
            .replace(/;?\s*pass force:\s*true to remove it\.?/i, "")
            .replace(/\.$/, "") + ".",
        );
      } else {
        setConfirmError(errorMessage(actionError));
      }
    } finally {
      setConfirmBusy(false);
    }
  };

  const confirmTitle = confirmState
    ? confirmState.kind === "merge"
      ? t("taskDetail.merge.title")
      : confirmState.force
        ? t("taskDetail.cleanup.forceTitle")
        : t("taskDetail.cleanup.title")
    : "";

  const confirmDescription = confirmState
    ? confirmState.kind === "merge"
      ? t("taskDetail.merge.description", {
          branch: runBranch ?? t("taskDetail.fallback.theTaskBranch"),
          base: mergeBase ?? t("taskDetail.fallback.itsBaseBranch"),
        })
      : confirmState.force
        ? t("taskDetail.cleanup.forceDescription")
        : t("taskDetail.cleanup.description")
    : undefined;

  return (
    <Dialog
      open={confirmState !== null}
      onClose={onClose}
      title={confirmTitle}
      description={confirmDescription}
      width={520}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy
              ? t("taskDetail.confirm.working")
              : confirmState?.kind === "merge"
                ? t("taskDetail.merge.confirm")
                : confirmState?.force
                  ? t("taskDetail.cleanup.forceConfirm")
                  : t("taskDetail.cleanup.title")}
            variant={confirmState?.kind === "cleanup" && confirmState.force ? "destructive" : "primary"}
            isDisabled={busy}
            onClick={() => void runConfirm()}
          />
        </>
      }
    >
      <VStack gap={3}>
        {confirmState?.kind === "merge" ? (
          <dl className="confirm-facts">
            <div>
              <dt>{t("taskDetail.field.branch")}</dt>
              <dd className="mono">{runBranch ?? "—"}</dd>
            </div>
            <div>
              <dt>{t("taskDetail.field.into")}</dt>
              <dd className="mono">{mergeBase ?? t("taskDetail.fallback.theBaseBranch")}</dd>
            </div>
            {taskBranch ? (
              <div>
                <dt>{t("taskDetail.merge.commits")}</dt>
                <dd>
                  {[
                    commitsOnBase
                      ? t("taskDetail.merge.commitsNone")
                      : t("taskDetail.merge.commitsToMerge", { count: taskBranch.branch.ahead }),
                    ...(mergedByPatch(taskBranch.branch)
                      ? [
                          t("taskDetail.merge.baseHasChanges", {
                            base: mergeBase ?? t("taskDetail.fallback.theBase"),
                          }),
                        ]
                      : []),
                    ...(taskBranch.branch.behind
                      ? [
                          t("taskDetail.merge.baseAhead", {
                            base: mergeBase ?? t("taskDetail.fallback.theBase"),
                            count: formatNumber(taskBranch.branch.behind),
                          }),
                        ]
                      : []),
                  ].join(" · ")}
                </dd>
              </div>
            ) : null}
            <div>
              <dt>{t("taskDetail.merge.repository")}</dt>
              <dd className="mono">{shortPath(taskBranch?.repo ?? task.repo_path)}</dd>
            </div>
            {mergeCheckout !== undefined ? (
              <div>
                <dt>{t("taskDetail.merge.where")}</dt>
                <dd className={mergeCheckout ? "mono" : undefined}>
                  {mergeCheckout ? shortPath(mergeCheckout.path) : t("taskDetail.merge.whereNowhere")}
                </dd>
              </div>
            ) : null}
          </dl>
        ) : null}
        {confirmState?.kind === "cleanup" ? (
          <dl className="confirm-facts">
            <div>
              <dt>{t("taskDetail.worktree.title")}</dt>
              <dd className="mono">{runWorktree ?? "—"}</dd>
            </div>
            <div>
              <dt>{t("taskDetail.field.branch")}</dt>
              <dd className="mono">{task.run?.branch ?? "—"}</dd>
            </div>
          </dl>
        ) : null}

        {confirmState?.kind === "merge" && !commitsOnBase ? (
          <p className="confirm-note">
            {mergeCheckout
              ? mergeCheckout.main
                ? tRich("taskDetail.merge.noteMain", {
                    base: <span className="mono">{mergeBase}</span>,
                  })
                : tRich("taskDetail.merge.noteWorktree", {
                    base: <span className="mono">{mergeBase}</span>,
                    path: <span className="mono">{shortPath(mergeCheckout.path)}</span>,
                  })
              : mergeCheckout === null
                ? tRich("taskDetail.merge.noteNowhere", {
                    base: <span className="mono">{mergeBase}</span>,
                  })
                : tRich("taskDetail.merge.noteUnknown", {
                    base: (
                      <span className="mono">{mergeBase ?? t("taskDetail.fallback.theBaseBranch")}</span>
                    ),
                  })}
          </p>
        ) : null}
        {confirmState?.kind === "merge" && !commitsOnBase ? <OpenRequestWarning task={task} base={mergeBase} /> : null}
        {confirmState?.kind === "merge" && mergeCheckout?.dirty ? (
          <div className="callout callout--warning" role="status">
            <Icon name="warning" size={15} />
            <div className="callout__body">
              <p className="callout__title">{t("taskDetail.merge.dirtyTitle")}</p>
              <p className="callout__text">
                {tRich("taskDetail.merge.dirtyText", {
                  path: <span className="mono">{shortPath(mergeCheckout.path)}</span>,
                })}
              </p>
            </div>
          </div>
        ) : null}
        {confirmState?.kind === "cleanup" && !confirmState.force ? (
          <p className="confirm-note">{t("taskDetail.cleanup.note")}</p>
        ) : null}
        {confirmState?.kind === "cleanup" && confirmState.force ? (
          <div className="callout callout--warning" role="alert">
            <Icon name="warning" size={15} />
            <div className="callout__body">
              <p className="callout__title">{t("taskDetail.cleanup.forceWarningTitle")}</p>
              <p className="callout__text">{error ?? t("taskDetail.cleanup.forceWarning")}</p>
            </div>
          </div>
        ) : null}
        {error && !(confirmState?.kind === "cleanup" && confirmState.force) ? (
          <div className="form-error-banner" role="alert">
            <ErrorText message={error} />
          </div>
        ) : null}
      </VStack>
    </Dialog>
  );
}

/**
 * A merge here beside a request on the Git host leaves that request open and
 * makes two histories of one branch. Said until the host reports that the
 * request is closed: one that cannot be read may be open.
 */
function OpenRequestWarning({ task, base }: { task: Task; base: string | undefined }): ReactNode {
  const url = task.run?.pr_url;
  const merge = task.merge_follow?.merge;
  const status = useRequestStatus({ url, project: task.project_id, merge });
  if (!url || status?.state === "closed") return null;
  const provider = providerOfRequestURL(url) ?? "";
  const into = <span className="mono">{base ?? t("taskDetail.fallback.theBaseBranch")}</span>;
  const merged = merge?.url === url || status?.state === "merged";
  return (
    <div className="callout callout--warning" role="status">
      <Icon name="warning" size={15} />
      <div className="callout__body">
        <p className="callout__title">
          {merged ? t("taskDetail.merge.requestMergedTitle", { provider }) : t("taskDetail.merge.requestTitle", { provider })}
        </p>
        <p className="callout__text">
          {merged ? tRich("taskDetail.merge.requestMergedText", { base: into }) : tRich("taskDetail.merge.requestText", { base: into })}
        </p>
      </div>
    </div>
  );
}
