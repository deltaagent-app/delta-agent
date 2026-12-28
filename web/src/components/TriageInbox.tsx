import { useViewer, canOperate } from "../lib/viewer";
import { useMemo, useState, type ReactNode } from "react";
import {
  acceptIssue,
  dismissIssue,
  errorMessage,
  listTriggers,
  updateIssue,
  type Issue,
} from "../lib/api";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useTaskTitles } from "../hooks/useTaskTitles";
import { toast } from "../hooks/useToasts";
import { formatRelative, oneLine } from "../lib/format";
import { issueHref, issueStatusLabel } from "../lib/issues";
import { Link, useNavigate } from "../lib/router";
import { Icon } from "./Icon";
import { IssueLabels, PriorityMark } from "./IssueMarks";
import { Button } from "@astryxdesign/core/Button";

/**
 * The triage inbox (issues an agent or a trigger filed) and the deferred list
 * (issues a person put off). Nothing here is work yet. Accepting moves it into
 * the backlog or todo; deferring a triage issue stores it; dismissing cancels
 * it. The last two have an undo.
 */
export function TriageInbox({
  kind,
  issues,
  selectedId,
  onSelect,
  onChanged,
  empty,
}: {
  kind: "triage" | "deferred";
  issues: Issue[];
  selectedId: string | null;
  onSelect: (id: string) => void;
  onChanged: () => void;
  empty?: ReactNode;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const navigate = useNavigate();
  const [busy, setBusy] = useState<string | null>(null);
  const taskIds = useMemo(
    () => issues.map((issue) => issue.source_task_id).filter((id): id is string => Boolean(id)),
    [issues],
  );
  const taskTitles = useTaskTitles(taskIds);
  const needsTriggers = issues.some((issue) => issue.source === "trigger");
  const triggersApi = useApi((signal) => listTriggers(signal), [needsTriggers], {
    enabled: needsTriggers,
  });
  const triggerName = (id?: string) =>
    triggersApi.data?.triggers.find((trigger) => trigger.id === id)?.name;

  const accept = async (issue: Issue, status: "backlog" | "todo") => {
    if (busy) return;
    setBusy(issue.id);
    try {
      await acceptIssue(issue.id, status);
      toast.success(
        kind === "deferred"
          ? t("issues.toast.moved", { identifier: issue.identifier, status: issueStatusLabel(status) })
          : status === "todo"
            ? t("triageInbox.toast.acceptedTodo", { identifier: issue.identifier })
            : t("triageInbox.toast.acceptedBacklog", { identifier: issue.identifier }),
        {
          to: issueHref(issue),
          label: t("common.open"),
        },
      );
      onChanged();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
    }
  };

  /** Runs a change that a toast can undo by putting the issue back here. */
  const runUndoable = async (issue: Issue, action: () => Promise<unknown>, success: string) => {
    if (busy) return;
    setBusy(issue.id);
    try {
      await action();
      toast.success(
        success,
        {
          label: t("triageInbox.toast.undo"),
          onClick: () => {
            void updateIssue(issue.id, { status: kind })
              .then(onChanged)
              .catch((error: unknown) => toast.error(errorMessage(error)));
          },
        },
        { durationMs: 7000 },
      );
      onChanged();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
    }
  };

  const dismiss = (issue: Issue) =>
    runUndoable(
      issue,
      () => dismissIssue(issue.id),
      t("triageInbox.toast.dismissed", { identifier: issue.identifier }),
    );
  const defer = (issue: Issue) =>
    runUndoable(
      issue,
      () => updateIssue(issue.id, { status: "deferred" }),
      t("triageInbox.toast.deferred", { identifier: issue.identifier }),
    );

  if (!issues.length) return <>{empty ?? null}</>;

  return (
    <ul className="triage-list" aria-label={kind === "deferred" ? t("issues.status.deferred") : t("triageInbox.aria.list")}>
      {issues.map((issue) => {
        const active = issue.id === selectedId;
        const from =
          issue.source === "agent" && issue.source_task_id ? (
            <Link
              to={`/tasks/${encodeURIComponent(issue.source_task_id)}`}
              className="triage-row__source"
              title={t("triageInbox.source.taskTitle")}
            >
              <Icon name="agents" size={12} />
              {taskTitles.get(issue.source_task_id)
                ? t("triageInbox.source.proposedBy", { task: taskTitles.get(issue.source_task_id) })
                : t("triageInbox.source.proposedByAgent")}
            </Link>
          ) : issue.source === "trigger" ? (
            <Link to="/automations" className="triage-row__source" title={t("triageInbox.source.automationsTitle")}>
              <Icon name="bell" size={12} />
              {triggerName(issue.source_trigger_id)
                ? t("triageInbox.source.filedBy", { trigger: triggerName(issue.source_trigger_id) })
                : t("triageInbox.source.filedByTrigger")}
            </Link>
          ) : kind === "triage" ? (
            <span className="triage-row__source">{t("triageInbox.source.sentBack")}</span>
          ) : null;
        return (
          <li
            key={issue.id}
            className="triage-row"
            data-kind={kind}
            data-active={active}
            data-issue-row={issue.id}
            onFocus={() => onSelect(issue.id)}
          >
            <div className="triage-row__head">
              <PriorityMark priority={issue.priority} />
              <span className="issue-id mono">{issue.identifier}</span>
              <h2 className="triage-row__title">
                <Link
                  to={issueHref(issue)}
                  className="triage-row__link"
                  data-row-link
                  data-cursor={`${kind}:${issue.id}`}
                >
                  {issue.title}
                </Link>
              </h2>
              <time
                className="triage-row__time tabular"
                dateTime={issue.created_at}
                title={issue.created_at}
              >
                {formatRelative(issue.created_at, Date.now())}
              </time>
            </div>
            {issue.description.trim() ? (
              <p className="triage-row__preview">{oneLine(issue.description, 280)}</p>
            ) : null}
            <div className="triage-row__foot">
              <span className="triage-row__meta">
                {from}
                <IssueLabels labels={issue.labels} max={4} />
              </span>
              <span className="triage-row__actions">
                {operates && kind === "deferred" ? (
                  <>
                    <Button
                      label={t("triageInbox.moveTodo")}
                      variant="primary"
                      size="sm"
                      icon={<Icon name="check" size={12} />}
                      tooltip={t("triageInbox.moveTodo.tooltip")}
                      isDisabled={busy === issue.id}
                      onClick={() => void accept(issue, "todo")}
                    />
                    <Button
                      label={t("triageInbox.moveBacklog")}
                      variant="ghost"
                      size="sm"
                      tooltip={t("triageInbox.moveBacklog.tooltip")}
                      isDisabled={busy === issue.id}
                      onClick={() => void accept(issue, "backlog")}
                    />
                  </>
                ) : operates ? (
                  <>
                    <Button
                      label={t("triageInbox.accept")}
                      variant="primary"
                      size="sm"
                      icon={<Icon name="check" size={12} />}
                      tooltip={t("triageInbox.accept.tooltip")}
                      isDisabled={busy === issue.id}
                      onClick={() => void accept(issue, "backlog")}
                    />
                    <Button
                      label={t("triageInbox.acceptTodo")}
                      variant="ghost"
                      size="sm"
                      tooltip={t("triageInbox.acceptTodo.tooltip")}
                      isDisabled={busy === issue.id}
                      onClick={() => void accept(issue, "todo")}
                    />
                    <Button
                      label={t("triageInbox.defer")}
                      variant="ghost"
                      size="sm"
                      tooltip={t("triageInbox.defer.tooltip")}
                      isDisabled={busy === issue.id}
                      onClick={() => void defer(issue)}
                    />
                  </>
                ) : null}
                <Button
                  label={t("common.open")}
                  variant="ghost"
                  size="sm"
                  icon={<Icon name="edit" size={12} />}
                  tooltip={t("triageInbox.open.tooltip")}
                  isDisabled={busy === issue.id}
                  onClick={() => navigate(issueHref(issue))}
                />
                {operates ? (
                  <Button
                    label={t("common.dismiss")}
                    variant="ghost"
                    size="sm"
                    tooltip={t("triageInbox.dismiss.tooltip")}
                    isDisabled={busy === issue.id}
                    onClick={() => void dismiss(issue)}
                  />
                ) : null}
              </span>
            </div>
          </li>
        );
      })}
    </ul>
  );
}
