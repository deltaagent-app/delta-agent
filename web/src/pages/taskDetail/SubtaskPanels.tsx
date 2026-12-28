import { useViewer, canOperate } from "../../lib/viewer";
import { memo, type ReactNode } from "react";
import type { SubtaskSummary, Task } from "../../lib/api";
import { agentLabel, formatDateTime, formatNumber, formatRelative } from "../../lib/format";
import { ClockText } from "../../components/Ago";
import { t } from "../../i18n";
import { Link } from "../../lib/router";
import { MAX_HANDBACK_SUBTASKS } from "../../lib/subtasks";
import { Icon } from "../../components/Icon";
import { ProfileAvatar } from "../../components/ProfileAvatar";
import { StatusPill } from "../../components/StatusPill";
import { Button } from "@astryxdesign/core/Button";
import { RelationLink } from "./parts";

/** A subtask whose outcome can be sent: in review or done. */
export const isFinishedSubtask = (sub: Pick<SubtaskSummary, "status">): boolean =>
  sub.status === "review" || sub.status === "done";

/**
 * The subtasks this task's agent delegated, and sending their outcomes back.
 * Renders when the task changes; keep relationTitle and onHandback stable.
 */
export const SubtasksPanel = memo(function SubtasksPanel({
  task,
  subtasks,
  relationTitle,
  onHandback,
}: {
  task: Task;
  subtasks: SubtaskSummary[];
  relationTitle: (relationId: string) => string | undefined;
  onHandback: (parentId: string, subtaskIds: string[]) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  // A sub-issue's outcome goes back by itself: it needs no Send all.
  const unsentSubtasks = subtasks.filter(
    (sub) => isFinishedSubtask(sub) && !sub.handed_back_at && !sub.issue,
  );
  // One message carries a bounded number of outcomes; the button then sends
  // the next ones once these are marked sent.
  const nextBatch = unsentSubtasks.slice(0, MAX_HANDBACK_SUBTASKS);
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">
        {t("taskDetail.subtasks.title")}
        <span className="rail-panel__count tabular">{formatNumber(subtasks.length)}</span>
      </h2>
      <ul className="subtask-list">
        {subtasks.map((sub) => {
          const agent = sub.profile?.name ?? agentLabel(sub.agent_kind);
          const waitsFor = sub.depends_on
            ? subtasks.find((other) => other.id === sub.depends_on)
            : undefined;
          const finished = isFinishedSubtask(sub);
          return (
            <li key={sub.id} className="subtask-item">
              <Link
                to={`/tasks/${encodeURIComponent(sub.id)}`}
                className="subtask-row"
                title={`${sub.title} · ${agent}`}
              >
                <ProfileAvatar
                  emoji={sub.profile?.emoji}
                  accent={sub.profile?.accent}
                  name={agent}
                  size="xs"
                />
                <span className="subtask-row__main">
                  <span className="subtask-row__title">
                    {sub.issue && !sub.title.startsWith(sub.issue.identifier)
                      ? t("taskDetail.subtasks.issueTitle", {
                          identifier: sub.issue.identifier,
                          title: sub.title,
                        })
                      : sub.title}
                  </span>
                  <span className="subtask-row__meta">
                    {sub.depends_on
                      ? t("taskDetail.subtasks.after", {
                          agent,
                          task:
                            waitsFor?.title ??
                            relationTitle(sub.depends_on) ??
                            t("taskDetail.relation.anotherTask"),
                        })
                      : agent}
                  </span>
                </span>
                <StatusPill status={sub.status} className="subtask-row__status" />
              </Link>
              {finished ? (
                <div className="subtask-handback">
                  <span
                    className="subtask-handback__state"
                    data-sent={sub.handed_back_at ? "true" : undefined}
                    title={
                      sub.handed_back_at ? formatDateTime(sub.handed_back_at) : undefined
                    }
                  >
                    {sub.handed_back_at ? (
                      <>
                        <Icon name="check" size={11} />
                        <HandedBack at={sub.handed_back_at} />
                      </>
                    ) : sub.issue ? (
                      t("taskDetail.handback.automatic")
                    ) : (
                      t("taskDetail.handback.notSent")
                    )}
                  </span>
                  {operates ? (
                    <Button
                      label={
                        sub.handed_back_at
                          ? t("taskDetail.subtasks.sendAgainLabel", { title: sub.title })
                          : t("taskDetail.subtasks.sendLabel", { title: sub.title })
                      }
                      variant="ghost"
                      size="sm"
                      icon={<Icon name="send" size={12} />}
                      className="subtask-handback__send"
                      onClick={() => onHandback(task.id, [sub.id])}
                    >
                      {sub.handed_back_at
                        ? t("taskDetail.handback.sendAgain")
                        : t("taskDetail.handback.send")}
                    </Button>
                  ) : null}
                </div>
              ) : null}
            </li>
          );
        })}
      </ul>
      {unsentSubtasks.length && operates ? (
        <Button
          label={
            nextBatch.length < unsentSubtasks.length
              ? t("taskDetail.subtasks.sendBatch", {
                  count: formatNumber(nextBatch.length),
                  total: formatNumber(unsentSubtasks.length),
                })
              : t("taskDetail.subtasks.sendAll", { count: formatNumber(unsentSubtasks.length) })
          }
          size="sm"
          icon={<Icon name="send" size={12} />}
          tooltip={
            nextBatch.length < unsentSubtasks.length
              ? t("taskDetail.subtasks.sendBatchHint", { count: nextBatch.length })
              : t("taskDetail.subtasks.sendAllHint")
          }
          className="subtask-handback__all"
          onClick={() =>
            onHandback(
              task.id,
              nextBatch.map((sub) => sub.id),
            )
          }
        />
      ) : null}
      <p className="rail-panel__empty">
        {subtasks.some((sub) => sub.issue)
          ? t("taskDetail.subtasks.noteSubIssues")
          : t("taskDetail.subtasks.note")}
      </p>
    </section>
  );
});

/** "Sent 3m ago", kept current. */
function HandedBack({ at }: { at: string }): ReactNode {
  return <ClockText text={(now) => t("taskDetail.handback.sent", { when: formatRelative(at, now) })} />;
}

/**
 * The parent or delegator, the task this one waits for, and its follow-ups.
 * Renders when the task changes; keep relationTitle and onHandback stable.
 */
export const RelatedPanel = memo(function RelatedPanel({
  task,
  relationTitle,
  canHandBack,
  onHandback,
}: {
  task: Task;
  relationTitle: (relationId: string) => string | undefined;
  canHandBack: boolean;
  onHandback: (parentId: string, subtaskIds: string[]) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">{t("taskDetail.related.title")}</h2>
      <div className="relation-list">
        {task.parent_id ? (
          <RelationLink
            taskId={task.parent_id}
            label={
              task.subtask_key ? t("taskDetail.relation.delegatedBy") : t("taskDetail.relation.parent")
            }
            title={relationTitle(task.parent_id)}
          />
        ) : null}
        {task.subtask_key && task.parent_id ? (
          <div className="subtask-handback subtask-handback--own">
            <span
              className="subtask-handback__state"
              data-sent={task.handed_back_at ? "true" : undefined}
              title={task.handed_back_at ? formatDateTime(task.handed_back_at) : undefined}
            >
              {task.handed_back_at ? (
                <>
                  <Icon name="check" size={11} />
                  <HandedBack at={task.handed_back_at} />
                </>
              ) : canHandBack ? (
                t("taskDetail.handback.notSent")
              ) : (
                t("taskDetail.handback.notYet")
              )}
            </span>
            {canHandBack && operates ? (
              <Button
                label={
                  task.handed_back_at
                    ? t("taskDetail.handback.sendAgain")
                    : t("taskDetail.menu.handback")
                }
                variant="ghost"
                size="sm"
                icon={<Icon name="send" size={12} />}
                className="subtask-handback__send"
                onClick={() => onHandback(task.parent_id ?? "", [task.id])}
              />
            ) : null}
          </div>
        ) : null}
        {task.depends_on ? (
          <RelationLink
            taskId={task.depends_on}
            label={t("taskDetail.relation.waitsFor")}
            title={relationTitle(task.depends_on)}
          />
        ) : null}
        {task.children?.map((childId) => (
          <RelationLink
            key={childId}
            taskId={childId}
            label={t("taskDetail.relation.followup")}
            title={relationTitle(childId)}
          />
        ))}
      </div>
    </section>
  );
});
