import { PlainButton } from "../lib/astryx";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import {
  errorCode,
  errorMessage,
  errorStatus,
  getTaskDiff,
  type DiffFile,
  type Task,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { formatDateTime, formatNumber, shortPath } from "../lib/format";
import { t, tRich } from "../i18n";
import {
  composeReviewMessage,
  fileStatusLabel,
  loadReviewComments,
  newCommentId,
  outdatedComments,
  parseReviewPatch,
  reviewStorageKey,
  saveReviewComments,
  sortComments,
  type ReviewComment,
} from "../lib/review";
import { CopyButton } from "./CopyButton";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { ReviewDiff, ReviewNote, jumpToReviewFile, type CommentTarget } from "./ReviewDiff";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { ErrorText } from "./ErrorText";

/**
 * How "Send review" reaches the agent. message: the agent is live and its turn
 * has settled, so the review goes in as one message. followup: no live agent,
 * so the review prefills the follow-up dialog. blocked: wait (reason says why).
 */
export interface ReviewRoute {
  mode: "message" | "followup" | "blocked";
  reason?: string;
  send: (text: string) => Promise<boolean>;
  followup: (text: string) => void;
}

function FileRow({
  file,
  comments,
  onJump,
}: {
  file: DiffFile;
  comments: number;
  onJump?: () => void;
}): ReactNode {
  return (
    <li className="change-file" data-status={file.status}>
      <span className="change-file__status">{fileStatusLabel(file.status)}</span>
      {onJump ? (
        <PlainButton
          className="change-file__path change-file__jump mono"
          tooltip={t("taskChanges.file.goTo", { path: file.path })}
          onClick={onJump}
        >
          {file.path}
        </PlainButton>
      ) : (
        <span className="change-file__path mono" title={file.path}>
          {file.path}
        </span>
      )}
      <span className="change-file__stats tabular">
        {file.touched ? (
          <span className="touched-tag" title={t("taskChanges.file.touchedTitle")}>
            {t("taskChanges.file.touched")}
          </span>
        ) : null}
        {comments > 0 ? (
          <span className="change-file__comments" title={t("taskChanges.file.comments", { count: comments })}>
            <Icon name="edit" size={11} />
            {formatNumber(comments)}
          </span>
        ) : null}
        {file.binary ? (
          <span className="change-file__binary">{t("taskChanges.file.binary")}</span>
        ) : (
          <>
            {file.additions > 0 ? (
              <span className="change-file__add">+{file.additions}</span>
            ) : null}
            {file.deletions > 0 ? (
              <span className="change-file__del">-{file.deletions}</span>
            ) : null}
            {file.additions === 0 && file.deletions === 0 ? (
              <span className="change-file__none">{t("taskChanges.file.noLines")}</span>
            ) : null}
          </>
        )}
      </span>
    </li>
  );
}

interface ChangesNotice {
  title: string;
  text: string;
  /** Only a load error that might pass offers Retry. */
  retry: boolean;
}

function errorCopy(error: unknown): ChangesNotice {
  const message = errorMessage(error);
  if (errorCode(error) === "not_a_repository") {
    return {
      title: t("taskChanges.notRepo.title"),
      text: t("taskChanges.notRepo.text", { message }),
      retry: false,
    };
  }
  const status = errorStatus(error);
  if (status === 404 || status === 409) {
    return { title: t("taskChanges.nothing.title"), text: t("taskChanges.nothing.text", { message }), retry: false };
  }
  return { title: t("taskChanges.unavailable"), text: message, retry: true };
}

/**
 * States where there is nothing to fetch: no run yet, or a shared-checkout run
 * without a snapshot to diff against.
 */
function staticNotice(task: Task): ChangesNotice | null {
  const run = task.run;
  if (!run) {
    return {
      title: t("taskChanges.noRun.title"),
      text: t("taskChanges.noRun.text"),
      retry: false,
    };
  }
  if (!run.worktree_path && !run.base_tree) {
    return {
      title: t("taskChanges.shared.title"),
      text: t("taskChanges.shared.text"),
      retry: false,
    };
  }
  return null;
}

/** Comments for one task, kept in this browser until the review is sent. */
function useReviewComments(taskId: string) {
  const [comments, setComments] = useState<ReviewComment[]>(() => loadReviewComments(taskId));
  const [saveFailed, setSaveFailed] = useState(false);

  useEffect(() => {
    setComments(loadReviewComments(taskId));
    // Another tab of this browser editing the same review.
    const onStorage = (event: StorageEvent) => {
      if (event.key === reviewStorageKey(taskId)) setComments(loadReviewComments(taskId));
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [taskId]);

  const update = (next: (current: ReviewComment[]) => ReviewComment[]) => {
    const value = next(comments);
    setComments(value);
    setSaveFailed(!saveReviewComments(taskId, value));
  };
  return { comments, update, saveFailed };
}

export function TaskChanges({
  task,
  review,
}: {
  task: Task;
  review?: ReviewRoute;
}): ReactNode {
  const notice = staticNotice(task);
  const api = useApi((signal) => getTaskDiff(task.id, signal), [task.id, notice === null], {
    enabled: notice === null,
  });
  const diff = api.data;
  const snapshot = diff?.mode === "snapshot";
  const { comments, update, saveFailed } = useReviewComments(task.id);
  const [sending, setSending] = useState(false);
  const [confirmClear, setConfirmClear] = useState(false);
  const [editingOutdated, setEditingOutdated] = useState<string | null>(null);

  const patchFiles = useMemo(() => parseReviewPatch(diff?.patch ?? ""), [diff?.patch]);
  const fileOrder = useMemo(() => patchFiles.map((file) => file.path), [patchFiles]);
  const outdated = useMemo(
    () => (diff ? outdatedComments(comments, patchFiles) : new Set<string>()),
    [comments, patchFiles, diff],
  );
  const outdatedList = useMemo(
    () => sortComments(comments.filter((comment) => outdated.has(comment.id)), fileOrder),
    [comments, outdated, fileOrder],
  );
  const message = useMemo(
    () => composeReviewMessage(comments, { fileOrder, outdated, snapshot }),
    [comments, fileOrder, outdated, snapshot],
  );

  useEffect(() => {
    if (!confirmClear) return undefined;
    const timer = window.setTimeout(() => setConfirmClear(false), 4000);
    return () => window.clearTimeout(timer);
  }, [confirmClear]);

  const addComment = (target: CommentTarget, body: string) =>
    update((current) => [
      ...current,
      { id: newCommentId(), ...target, body, created_at: new Date().toISOString() },
    ]);
  const editComment = (id: string, body: string) =>
    update((current) => current.map((c) => (c.id === id ? { ...c, body } : c)));
  const deleteComment = (id: string) => update((current) => current.filter((c) => c.id !== id));

  const sendReview = async () => {
    if (!review || !comments.length || sending) return;
    if (review.mode === "followup") {
      review.followup(message);
      return;
    }
    if (review.mode !== "message") return;
    setSending(true);
    try {
      if (await review.send(message)) update(() => []);
    } finally {
      setSending(false);
    }
  };

  const countByFile = new Map<string, number>();
  for (const comment of comments) {
    countByFile.set(comment.file, (countByFile.get(comment.file) ?? 0) + 1);
  }
  const patchIndex = new Map(fileOrder.map((path, index) => [path, index]));
  const failure = notice ?? (!diff && api.error ? errorCopy(api.error) : null);
  const count = comments.length;

  return (
    <section className="task-changes" aria-label={t("taskChanges.title")}>
      <header className="task-changes__head">
        <div className="task-changes__heading">
          <h2 className="task-changes__title">
            <Icon name="branch" size={14} />
            {snapshot ? t("taskChanges.heading.shared") : diff ? t("taskChanges.heading.worktree") : t("taskChanges.title")}
          </h2>
          <p className="task-changes__subtitle">
            {diff
              ? snapshot
                ? t("taskChanges.subtitle.shared", { count: diff.files.length, when: formatDateTime(diff.base_at) })
                : t("taskChanges.subtitle.worktree", {
                    branch: diff.branch,
                    count: diff.files.length,
                    base: diff.base_commit.slice(0, 8),
                  })
              : t("taskChanges.subtitle.empty")}
          </p>
        </div>
        {notice ? null : (
          <Button
            label={api.refreshing ? t("taskChanges.refreshing") : t("common.refresh")}
            variant="ghost"
            size="sm"
            icon={<Icon name="retry" size={13} />}
            isDisabled={api.refreshing}
            onClick={api.refresh}
          />
        )}
      </header>

      {!notice && api.loading && !diff ? (
        <div className="task-changes__loading" aria-hidden="true">
          <Skeleton width="42%" height={11} />
          <Skeleton width="100%" height={30} />
          <Skeleton width="100%" height={30} />
          <Skeleton width="100%" height={120} />
        </div>
      ) : null}

      {diff && api.error ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("taskChanges.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {failure ? (
        <div
          className={`callout task-changes__error${notice ? "" : " callout--warning"}`}
          role="status"
        >
          <Icon name={notice ? "info" : "warning"} size={16} />
          <div className="callout__body">
            <p className="callout__title">{failure.title}</p>
            <p className="callout__text">{failure.text}</p>
          </div>
          {failure.retry ? (
            <Button label={t("common.retry")} variant="ghost" size="sm" onClick={api.refresh} />
          ) : null}
        </div>
      ) : null}

      {diff ? (
        <>
          <div className="task-changes__meta">
            {diff.branch ? (
              <span className="meta-chip" title={diff.worktree_path}>
                <Icon name="branch" size={11} />
                <span className="meta-chip__text">{diff.branch}</span>
              </span>
            ) : null}
            {snapshot ? (
              <span
                className="meta-chip mono"
                title={t("taskChanges.meta.snapshotTitle", { tree: diff.base_tree ?? "", when: formatDateTime(diff.base_at) })}
              >
                {t("taskChanges.meta.snapshot", { tree: (diff.base_tree ?? "").slice(0, 8) })}
              </span>
            ) : (
              <span className="meta-chip mono" title={t("taskChanges.meta.baseTitle", { commit: diff.base_commit })}>
                {t("taskChanges.meta.base", { commit: diff.base_commit.slice(0, 8) })}
              </span>
            )}
            <span className="meta-chip mono" title={diff.worktree_path}>
              <span className="meta-chip__text">{shortPath(diff.worktree_path)}</span>
            </span>
            <CopyButton
              value={diff.worktree_path}
              label={snapshot ? t("taskChanges.copyCheckoutPath") : t("taskChanges.copyWorktreePath")}
            />
            <span className="task-changes__generated">
              {t("taskChanges.updated", { when: formatDateTime(task.updated_at) })}
            </span>
          </div>

          {snapshot ? (
            <p className="task-changes__shared">
              <Icon name="info" size={13} />
              <span>{t("taskChanges.sharedNote", { attributed: diff.attributed ? "yes" : "no" })}</span>
            </p>
          ) : null}

          {diff.files.length ? (
            <div className="change-list-wrap">
              <ul className="change-list" aria-label={t("taskChanges.files")}>
                {diff.files.map((file) => {
                  const index = patchIndex.get(file.path);
                  return (
                    <FileRow
                      file={file}
                      key={`${file.status}-${file.path}`}
                      comments={countByFile.get(file.path) ?? 0}
                      onJump={index === undefined ? undefined : () => jumpToReviewFile(index)}
                    />
                  );
                })}
              </ul>
            </div>
          ) : (
            <EmptyState
              title={t("taskChanges.empty.title")}
              body={snapshot ? t("taskChanges.empty.shared") : t("taskChanges.empty.worktree")}
              action={
                <Button label={t("taskChanges.empty.again")} size="sm" onClick={api.refresh} />
              }
            />
          )}

          {outdatedList.length ? (
            <div className="review-outdated">
              <p className="review-outdated__title">
                {t("taskChanges.outdated.title", { count: outdatedList.length })}
              </p>
              <p className="review-outdated__text">{t("taskChanges.outdated.text")}</p>
              {outdatedList.map((comment) => (
                <ReviewNote
                  key={comment.id}
                  comment={comment}
                  showLocation
                  editing={editingOutdated === comment.id}
                  onStartEdit={() => setEditingOutdated(comment.id)}
                  onSave={(body) => {
                    editComment(comment.id, body);
                    setEditingOutdated(null);
                  }}
                  onCancel={() => setEditingOutdated(null)}
                  onDelete={() => deleteComment(comment.id)}
                />
              ))}
            </div>
          ) : null}

          {diff.patch.trim() ? (
            <div className="task-changes__patch">
              <div className="task-changes__patch-head">
                <span>{t("taskChanges.patch.title")}</span>
                <span className="task-changes__patch-meta">{t("taskChanges.patch.hint")}</span>
                <CopyButton value={diff.patch} label={t("taskChanges.patch.copy")} />
              </div>
              <ReviewDiff
                files={patchFiles}
                diffFiles={diff.files}
                comments={comments}
                outdated={outdated}
                onAdd={addComment}
                onEdit={editComment}
                onDelete={deleteComment}
              />
            </div>
          ) : diff.files.length ? (
            <p className="task-changes__note">
              {diff.files.every((file) => file.binary)
                ? t("taskChanges.patch.binary")
                : t("taskChanges.patch.empty")}
            </p>
          ) : null}
        </>
      ) : null}

      {count > 0 ? (
        <div className="review-bar" role="region" aria-label={t("taskChanges.review.aria")}>
          {saveFailed ? (
            <p className="review-bar__warn">
              <Icon name="warning" size={13} />
              {t("taskChanges.review.unsaved")}
            </p>
          ) : null}
          <details className="review-bar__preview">
            <summary>{t("taskChanges.review.preview")}</summary>
            <pre className="review-bar__message">{message}</pre>
          </details>
          <div className="review-bar__row">
            <span className="review-bar__count">
              {tRich("taskChanges.review.count", {
                count,
                outdated: outdated.size,
                number: <strong className="tabular">{formatNumber(count)}</strong>,
              })}
            </span>
            {review?.mode === "blocked" && review.reason ? (
              <span className="review-bar__reason">{review.reason}</span>
            ) : review?.mode === "followup" ? (
              <span className="review-bar__reason">
                {t("taskChanges.review.followupNote")}
              </span>
            ) : null}
            <span className="review-bar__spacer" />
            <Button
              label={confirmClear ? t("taskChanges.review.discard") : t("taskChanges.review.clear")}
              variant={confirmClear ? "destructive" : "ghost"}
              size="sm"
              onClick={() => {
                if (confirmClear) {
                  update(() => []);
                  setConfirmClear(false);
                } else {
                  setConfirmClear(true);
                }
              }}
            />
            <Button
              label={sending
                ? t("common.sending")
                : review?.mode === "followup"
                  ? t("taskChanges.review.asFollowup")
                  : t("taskChanges.review.send")}
              variant="primary"
              size="sm"
              icon={<Icon name="send" size={13} />}
              tooltip={
                review?.mode === "followup"
                  ? t("taskChanges.review.asFollowup.tooltip")
                  : review?.mode === "blocked"
                    ? review.reason
                    : t("taskChanges.review.send.tooltip")
              }
              isDisabled={!review || review.mode === "blocked" || sending || (api.loading && !diff)}
              onClick={() => void sendReview()}
            />
          </div>
        </div>
      ) : null}
    </section>
  );
}
