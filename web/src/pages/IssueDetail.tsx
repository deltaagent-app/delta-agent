import { PersonAvatar } from "../components/PersonAvatar";
import { useViewer, canOperate, useRoleRestriction } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { Fragment, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  acceptIssue,
  addIssueComment,
  ApiError,
  createIssue,
  deleteIssue,
  dismissIssue,
  errorMessage,
  getIssue,
  linkIssueTask,
  listIssues,
  listTasks,
  listTriggers,
  serverMessage,
  unlinkIssueTask,
  updateIssue,
  type IssueComment,
  type IssueDetail as IssueDetailData,
  type IssueRef,
  type IssueStatus,
  type TimelineEvent,
  type UpdateIssueInput,
} from "../lib/api";
import { serverText, t, tRich } from "../i18n";
import { ErrorText } from "../components/ErrorText";
import { PageHelp } from "../components/PageHelp";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { formatDateTime, formatList, formatNumber, formatRelative, statusLabel } from "../lib/format";
import {
  isClosedStatus,
  isOpenTask,
  isParkedStatus,
  issueFieldLabel,
  issueHref,
  issueStatusLabel,
  priorityLabel,
} from "../lib/issues";
import { trackerName } from "../lib/issueTracker";
import { Link, useNavigate } from "../lib/router";
import { useServerEvents } from "../lib/serverEvents";
import { useKeyboard } from "../lib/shortcuts";
import { AgentBadge } from "../components/AgentBadge";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { CopyButton } from "../components/CopyButton";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { IssueDescription } from "../components/IssueDescription";
import { IssueWas } from "../components/IssueWas";
import { IssuePickers, type PickerKind } from "../components/IssuePickers";
import { IssueTrackerPanel } from "../components/IssueTrackerPanel";
import {
  AssigneeMark,
  IssueLabels,
  IssueLamp,
  IssueStatusPill,
  PriorityMark,
  SubIssueProgress,
} from "../components/IssueMarks";
import { KeyHint } from "../components/KeyHint";
import { Markdown } from "../components/Markdown";
import { ProfileAvatar } from "../components/ProfileAvatar";
import { Skeleton, SkeletonRows } from "../components/Skeleton";
import { StartIssueDialog } from "../components/StartIssueDialog";
import { StatusPill } from "../components/StatusPill";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { TextInput } from "../lib/astryx";

type Proceed = "accept" | "close" | "start" | null;

/** The one next step this issue offers, by state. */
function proceedFor(issue: IssueDetailData): Proceed {
  if (isParkedStatus(issue.status)) return "accept";
  const open = issue.task_list.some((task) => isOpenTask(task));
  if (open || isClosedStatus(issue.status)) return null;
  if (issue.status === "in_review") return "close";
  return "start";
}

export function IssueDetail({ id }: { id: string }): ReactNode {
  const restriction = useRoleRestriction("operator");
  const operates = !restriction;
  const navigate = useNavigate();
  const [refreshKey, setRefreshKey] = useState(0);
  const refreshTimer = useRef(0);
  const scheduleRefresh = useCallback((delay = 80) => {
    window.clearTimeout(refreshTimer.current);
    refreshTimer.current = window.setTimeout(() => setRefreshKey((value) => value + 1), delay);
  }, []);
  useEffect(() => () => window.clearTimeout(refreshTimer.current), []);

  const api = useApi((signal) => getIssue(id, signal), [id, refreshKey]);
  const issue = api.data;

  useServerEvents((event) => {
    if (event.type === "resync") scheduleRefresh(0);
    else if (
      event.type.startsWith("issue.") &&
      (!event.issue_id || event.issue_id === id || event.issue_id === issue?.id)
    ) {
      scheduleRefresh(80);
    } else if (
      (event.type === "task.updated" || event.type === "task.created") &&
      event.task_id &&
      issue?.task_list.some((task) => task.id === event.task_id)
    ) {
      scheduleRefresh(200);
    }
  });

  // Keep the address on the identifier, which survives a prefix rename only
  // through a refetch: follow it rather than show a stale id.
  useEffect(() => {
    if (issue && id !== issue.id && id.toUpperCase() !== issue.identifier.toUpperCase()) {
      navigate(issueHref(issue), { replace: true });
    }
  }, [issue, id, navigate]);

  const [picker, setPicker] = useState<{ kind: PickerKind; issue: IssueDetailData } | null>(null);
  const [startOpen, setStartOpen] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [editingDescription, setEditingDescription] = useState(false);

  const openPicker = (kind: PickerKind) => {
    if (operates && issue) setPicker({ kind, issue });
  };

  useKeyboard(operates ? [
    { keys: "s", handler: () => openPicker("status") },
    { keys: "p", handler: () => openPicker("priority") },
    { keys: "a", handler: () => openPicker("assignee") },
    { keys: "l", handler: () => openPicker("labels") },
    { keys: "#", handler: () => openPicker("labels") },
    { keys: "e", handler: () => setEditingDescription(true) },
  ] : []);

  const save = async (
    input: UpdateIssueInput,
    success?: (identifier: string) => string,
  ): Promise<boolean> => {
    if (!operates || !issue) return false;
    try {
      const updated = await updateIssue(issue.id, input);
      api.setData(updated);
      if (success) toast.success(success(updated.identifier));
      return true;
    } catch (error) {
      toast.error(errorMessage(error));
      return false;
    }
  };

  if (api.loading && !issue) {
    return (
      <section className="page page--issue" aria-busy="true">
        <div className="issue-head">
          <Skeleton width={90} height={14} />
          <Skeleton width={360} height={26} />
        </div>
        <div className="issue-detail-grid">
          <div className="panel issue-panel">
            <SkeletonRows rows={5} />
          </div>
          <div className="panel issue-panel">
            <SkeletonRows rows={6} />
          </div>
        </div>
      </section>
    );
  }

  if (!issue) {
    const missing = api.error instanceof ApiError && api.error.status === 404;
    return (
      <section className="page page--issue">
        <EmptyState
          title={missing ? t("issueDetail.missing.title") : t("issueDetail.error.title")}
          body={
            missing
              ? t("issueDetail.missing.body", { id })
              : errorMessage(api.error)
          }
          action={
            missing ? (
              <Button href="/issues" label={t("issueDetail.back")} size="sm" />
            ) : (
              <Button label={t("common.retry")} size="sm" onClick={api.refresh} />
            )
          }
        />
      </section>
    );
  }

  const proceed = proceedFor(issue);
  const openTask = issue.task_list.find((task) => isOpenTask(task));
  const closed = isClosedStatus(issue.status);

  const runAction = async (key: string, action: () => Promise<IssueDetailData>, success: string) => {
    if (busy) return;
    setBusy(key);
    try {
      const updated = await action();
      api.setData(updated);
      toast.success(success);
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
    }
  };

  const confirmDelete = async () => {
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteIssue(issue.id);
      setDeleteOpen(false);
      toast.success(t("issueDetail.toast.deleted", { identifier: issue.identifier }));
      navigate("/issues");
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  const deferred = issue.status === "deferred";
  const primary =
    proceed === "accept" ? (
      <Button
        label={
          deferred
            ? t("triageInbox.moveTodo")
            : busy === "accept"
              ? t("issueDetail.accepting")
              : t("issueDetail.accept")
        }
        variant="primary"
        size="sm"
        icon={<Icon name="check" size={13} />}
        isDisabled={busy !== null}
        onClick={() =>
          void runAction(
            "accept",
            () => acceptIssue(issue.id, deferred ? "todo" : "backlog"),
            deferred
              ? t("issues.toast.moved", { identifier: issue.identifier, status: issueStatusLabel("todo") })
              : t("issueDetail.toast.accepted", { identifier: issue.identifier }),
          )
        }
      />
    ) : proceed === "close" ? (
      <Button
        label={busy === "close" ? t("issueDetail.closing") : t("issueDetail.close")}
        variant="primary"
        size="sm"
        icon={<Icon name="check" size={13} />}
        tooltip={t("issueDetail.close.tooltip")}
        isDisabled={busy !== null}
        onClick={() =>
          void runAction(
            "close",
            () => updateIssue(issue.id, { status: "done" }),
            t("issueDetail.toast.closed", { identifier: issue.identifier }),
          )
        }
      />
    ) : proceed === "start" ? (
      <Button
        label={t("issueDetail.start")}
        variant="primary"
        size="sm"
        icon={<Icon name="play" size={12} />}
        tooltip={t("issueDetail.start.tooltip")}
        isDisabled={busy !== null}
        onClick={() => setStartOpen(true)}
      />
    ) : null;

  return (
    <section className="page page--issue" data-status={issue.status}>
      <header className="issue-head">
        <div className="issue-head__top">
          <Link to="/issues" className="detail-back" aria-label={t("issueDetail.back")} title={t("issueDetail.back")}>
            <Icon name="arrow-left" size={15} />
          </Link>
          <span className="issue-head__crumb">
            {issue.parent ? (
              <>
                <Link to={issueHref(issue.parent)} className="issue-head__parent">
                  <span className="mono">{issue.parent.identifier}</span>
                  <span className="issue-head__parent-title">{issue.parent.title}</span>
                </Link>
                <Icon name="chevron-right" size={11} />
              </>
            ) : null}
            <span className="issue-head__id mono">{issue.identifier}</span>
            <CopyButton value={issue.identifier} label={t("issueDetail.copy", { identifier: issue.identifier })} />
            <PageHelp topic="issue" />
          </span>
          <div className="issue-head__actions">
            {issue.status === "triage" && operates ? (
              <Button
                label={t("triageInbox.defer")}
                variant="ghost"
                size="sm"
                tooltip={t("triageInbox.defer.tooltip")}
                isDisabled={busy !== null}
                onClick={() =>
                  void runAction(
                    "defer",
                    () => updateIssue(issue.id, { status: "deferred" }),
                    t("triageInbox.toast.deferred", { identifier: issue.identifier }),
                  )
                }
              />
            ) : null}
            {proceed === "accept" && operates ? (
              <Button
                label={t("common.dismiss")}
                variant="ghost"
                size="sm"
                tooltip={t("triageInbox.dismiss.tooltip")}
                isDisabled={busy !== null}
                onClick={() =>
                  void runAction(
                    "dismiss",
                    () => dismissIssue(issue.id),
                    t("triageInbox.toast.dismissed", { identifier: issue.identifier }),
                  )
                }
              />
            ) : null}
            {proceed === "close" && operates ? (
              <Button
                label={t("issueDetail.startAgain")}
                variant="ghost"
                size="sm"
                icon={<Icon name="play" size={12} />}
                tooltip={t("issueDetail.startAgain.tooltip")}
                isDisabled={busy !== null}
                onClick={() => setStartOpen(true)}
              />
            ) : null}
            {openTask ? (
              <Button
                href={`/tasks/${encodeURIComponent(openTask.id)}`}
                label={openTask.status === "review" ? t("issueDetail.reviewTask") : t("issueDetail.openTask")}
                variant="ghost"
                size="sm"
                icon={<Icon name="arrow-right" size={13} />}
              />
            ) : null}
            {closed && operates ? (
              <Button
                label={t("issueDetail.reopen")}
                variant="ghost"
                size="sm"
                isDisabled={busy !== null}
                onClick={() =>
                  void runAction(
                    "reopen",
                    () => updateIssue(issue.id, { status: "backlog" }),
                    t("issueDetail.toast.reopened", { identifier: issue.identifier }),
                  )
                }
              />
            ) : null}
            {operates ? (
              <Button
                label={t("common.delete")}
                variant="destructive"
                size="sm"
                icon={<Icon name="trash" size={13} />}
                onClick={() => {
                  setDeleteError(null);
                  setDeleteOpen(true);
                }}
                tooltip={t("issueDetail.delete.tooltip")}
              >
                <span className="issue-head__action-label">{t("common.delete")}</span>
              </Button>
            ) : null}
            {operates ? primary : null}
          </div>
        </div>

        <IssueTitle issue={issue} onSave={(title) => save({ title })} />

        <div className="detail-meta issue-head__meta">
          <span className="detail-meta__group">
            <PlainButton
              className="issue-prop-button"
              onClick={() => openPicker("status")} isDisabled={Boolean(restriction)} tooltip={restriction}
              aria-label={t("issueDetail.status.change", { status: issueStatusLabel(issue.status) })}
            >
              <IssueStatusPill status={issue.status} />
            </PlainButton>
            <PlainButton
              className="issue-prop-button"
              onClick={() => openPicker("priority")} isDisabled={Boolean(restriction)} tooltip={restriction}
              aria-label={t("issueDetail.priority.change", { priority: priorityLabel(issue.priority) })}
            >
              <PriorityMark priority={issue.priority} withLabel />
            </PlainButton>
          </span>
          <span className="detail-meta__group">
            <PlainButton
              className="issue-prop-button"
              onClick={() => openPicker("assignee")} isDisabled={Boolean(restriction)} tooltip={restriction}
              aria-label={t("issueDetail.assignee.change")}
            >
              <AssigneeMark
                assignee={issue.assignee}
                person={issue.assignee_user}
                withName
              />
            </PlainButton>
          </span>
          {issue.labels.length ? (
            <span className="detail-meta__group">
              <IssueLabels labels={issue.labels} />
            </span>
          ) : null}
        </div>

        {proceed === "close" ? (
          <p className="issue-head__note">
            {t("issueDetail.note.ended")}
          </p>
        ) : deferred ? (
          <p className="issue-head__note">{t("issueDetail.note.deferred")}</p>
        ) : issue.status === "triage" ? (
          <p className="issue-head__note">
            {issue.source === "trigger"
              ? t("issueDetail.note.triageTrigger")
              : issue.source === "agent_thread"
                ? t("issueDetail.note.triageAgentThread")
                : t("issueDetail.note.triageAgent")}
          </p>
        ) : null}
        {api.error ? (
          <div className="inline-banner inline-banner--error" role="status">
            <Icon name="warning" size={14} />
            <span className="error-sentence">{tRich("issueDetail.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
            <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
          </div>
        ) : null}
      </header>

      <div className="issue-detail-grid">
        <div className="issue-detail-main">
          <DescriptionPanel
            issue={issue}
            editing={editingDescription}
            setEditing={setEditingDescription}
            onSave={(description) => save({ description })}
          />
          <SubIssuesPanel issue={issue} onChanged={() => scheduleRefresh(0)} />
          <TasksPanel issue={issue} onChanged={(updated) => api.setData(updated)} />
          <ActivityPanel issue={issue} onUpdated={(updated) => api.setData(updated)} />
        </div>

        <aside className="issue-detail-side" aria-label={t("issueDetail.props.aria")}>
          <PropertiesPanel
            issue={issue}
            onPick={openPicker}
            onSave={(input, success) => save(input, success)}
          />
          <IssueTrackerPanel issue={issue} onUpdated={(updated) => api.setData(updated)} />
          {operates ? (
            <p className="issue-detail-keys">
              {[
                tRich("issueDetail.keys.status", { key: <KeyHint>s</KeyHint> }),
                tRich("issueDetail.keys.priority", { key: <KeyHint>p</KeyHint> }),
                tRich("issueDetail.keys.assignee", { key: <KeyHint>a</KeyHint> }),
                tRich("issueDetail.keys.labels", { key: <KeyHint>l</KeyHint> }),
                tRich("issueDetail.keys.description", { key: <KeyHint>e</KeyHint> }),
              ].map((item, index) => (
                <Fragment key={index}>
                  {index > 0 ? " · " : null}
                  {item}
                </Fragment>
              ))}
            </p>
          ) : null}
        </aside>
      </div>

      <IssuePickers
        picker={operates ? picker : null}
        onClose={() => setPicker(null)}
        onUpdated={(updated) => api.setData(updated)}
      />

      {operates && startOpen ? (
        <StartIssueDialog
          open
          issue={issue}
          onClose={() => setStartOpen(false)}
          onStarted={(task) => {
            setStartOpen(false);
            toast.success(t("issueDetail.toast.started", { identifier: issue.identifier }));
            navigate(`/tasks/${encodeURIComponent(task.id)}`);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={operates && deleteOpen}
        title={t("issueDetail.delete.title", { identifier: issue.identifier })}
        description={t("issueDetail.delete.description", {
          title: issue.title,
          tasks: issue.task_list.length,
          hasChildren: issue.children.length ? "yes" : "no",
        })}
        confirmLabel={t("issueDetail.delete.confirm")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) setDeleteOpen(false);
        }}
      />
    </section>
  );
}

/* ── Title ──────────────────────────────────────────────────────────────── */

function IssueTitle({
  issue,
  onSave,
}: {
  issue: IssueDetailData;
  onSave: (title: string) => Promise<boolean>;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(issue.title);
  const [busy, setBusy] = useState(false);
  const buttonRef = useRef<HTMLButtonElement | null>(null);

  const commit = async () => {
    const title = draft.trim();
    if (!title || title === issue.title) {
      setEditing(false);
      setDraft(issue.title);
      return;
    }
    setBusy(true);
    const ok = await onSave(title);
    setBusy(false);
    if (ok) {
      setEditing(false);
      window.requestAnimationFrame(() => buttonRef.current?.focus());
    }
  };

  if (!operates) return <h1 className="issue-title">{issue.title}</h1>;

  if (editing) {
    return (
      <form
        className="issue-title-form"
        onSubmit={(event) => {
          event.preventDefault();
          void commit();
        }}
      >
        <TextInput
          id="issue-title-input"
          label={t("common.field.title")}
          isLabelHidden
          controlClassName="issue-title-input"
          value={draft}
          maxLength={200}
          hasAutoFocus
          isDisabled={busy}
          onChange={(value) => setDraft(value)}
          onBlur={() => void commit()}
          onKeyDown={(event) => {
            if (event.key === "Escape") {
              event.preventDefault();
              event.stopPropagation();
              setDraft(issue.title);
              setEditing(false);
              window.requestAnimationFrame(() => buttonRef.current?.focus());
            }
          }}
        />
      </form>
    );
  }

  return (
    <h1 className="issue-title">
      <PlainButton
        ref={buttonRef}
        className="issue-title__button"
        onClick={() => {
          setDraft(issue.title);
          setEditing(true);
        }}
        tooltip={t("issueDetail.title.edit")}
      >
        {issue.title}
        <Icon name="edit" size={14} className="issue-title__pen" />
      </PlainButton>
    </h1>
  );
}

/* ── Description ────────────────────────────────────────────────────────── */

function DescriptionPanel({
  issue,
  editing,
  setEditing,
  onSave,
}: {
  issue: IssueDetailData;
  editing: boolean;
  setEditing: (value: boolean) => void;
  onSave: (description: string) => Promise<boolean>;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [draft, setDraft] = useState(issue.description);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (editing) setDraft(issue.description);
    // Load the stored text each time editing starts.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [editing]);

  const commit = async () => {
    if (draft === issue.description) {
      setEditing(false);
      return;
    }
    setBusy(true);
    const ok = await onSave(draft);
    setBusy(false);
    if (ok) setEditing(false);
  };

  return (
    <section className="panel issue-panel" aria-labelledby="issue-description">
      <div className="section__head issue-panel__head">
        <h2 className="section__title" id="issue-description">
          {t("common.field.description")}
        </h2>
        {editing ? null : (
          (operates ? (
            <Button
              label={t("common.edit")}
              variant="ghost"
              size="sm"
              icon={<Icon name="edit" size={12} />}
              onClick={() => setEditing(true)}
            />
          ) : null)
        )}
      </div>
      {operates && editing ? (
        <form
          className="issue-description-form"
          onSubmit={(event) => {
            event.preventDefault();
            void commit();
          }}
        >
          <TextArea
            id="issue-description-input"
            label={t("issueDetail.description.label")}
            isLabelHidden
            controlClassName="issue-description-input"
            value={draft}
            rows={12}
            hasAutoFocus
            isDisabled={busy}
            placeholder={t("issueDetail.description.placeholder")}
            onChange={(value) => setDraft(value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                event.preventDefault();
                void commit();
              } else if (event.key === "Escape") {
                event.preventDefault();
                event.stopPropagation();
                setEditing(false);
              }
            }}
          />
          <div className="issue-description-form__actions">
            <span className="form-hint">{t("issueDetail.description.hint")}</span>
            <Button
              label={t("common.cancel")}
              variant="ghost"
              size="sm"
              isDisabled={busy}
              onClick={() => setEditing(false)}
            />
            <Button label={busy ? t("common.saving") : t("common.save")} size="sm" type="submit" isDisabled={busy} />
          </div>
        </form>
      ) : issue.description.trim() ? (
        <IssueDescription source={issue.source} description={issue.description} />
      ) : (
        <p className="issue-panel__empty">
          {tRich("issueDetail.description.empty", { key: <KeyHint>e</KeyHint> })}
        </p>
      )}
    </section>
  );
}

/* ── Sub-issues ─────────────────────────────────────────────────────────── */

function SubIssuesPanel({
  issue,
  onChanged,
}: {
  issue: IssueDetailData;
  onChanged: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [draft, setDraft] = useState("");
  const [busy, setBusy] = useState(false);

  const add = async () => {
    const title = draft.trim();
    if (!title || busy) return;
    setBusy(true);
    try {
      const created = await createIssue({
        title,
        parent_id: issue.id,
        status: isParkedStatus(issue.status) || isClosedStatus(issue.status) ? "backlog" : "todo",
      });
      setDraft("");
      toast.success(t("issueDetail.toast.created", { identifier: created.identifier }), {
        to: issueHref(created),
        label: t("common.open"),
      });
      onChanged();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="panel issue-panel" aria-labelledby="issue-children">
      <div className="section__head issue-panel__head">
        <h2 className="section__title" id="issue-children">
          {t("issueDetail.subIssues.title")}{" "}
          <span className="section__count">{formatNumber(issue.children.length)}</span>
        </h2>
        <SubIssueProgress total={issue.sub_issues.total} closed={issue.sub_issues.closed} />
      </div>
      {issue.children.length ? (
        <ul className="issue-ref-list">
          {issue.children.map((child) => (
            <li key={child.id}>
              <IssueRefRow item={child} />
            </li>
          ))}
        </ul>
      ) : null}
      {operates ? (
        <form
          className="issue-inline-add"
          onSubmit={(event) => {
            event.preventDefault();
            void add();
          }}
        >
          <TextInput
            id="issue-add-child"
            label={t("issueDetail.subIssues.label")}
            isLabelHidden
            startIcon={<Icon name="plus" size={13} />}
            containerClassName="issue-inline-add__field"
            value={draft}
            maxLength={200}
            placeholder={t("issueDetail.subIssues.placeholder")}
            isDisabled={busy}
            onChange={(value) => setDraft(value)}
            onKeyDown={(event) => {
              if (event.key === "Escape" && draft) {
                event.preventDefault();
                event.stopPropagation();
                setDraft("");
              }
            }}
          />
          {draft.trim() ? (
            <Button label={busy ? t("issueDetail.adding") : t("common.add")} type="submit" isDisabled={busy} />
          ) : null}
        </form>
      ) : null}
    </section>
  );
}

function IssueRefRow({ item, onRemove }: { item: IssueRef; onRemove?: () => void }): ReactNode {
  return (
    <span className="issue-ref" data-status={item.status}>
      <Link to={issueHref(item)} className="issue-ref__link" title={issueStatusLabel(item.status)}>
        <IssueLamp status={item.status} />
        <span className="sr-only">{issueStatusLabel(item.status)}</span>
        <span className="issue-ref__id mono">{item.identifier}</span>
        <span className="issue-ref__title">{item.title}</span>
        <PriorityMark priority={item.priority} />
      </Link>
      {onRemove ? (
        <IconButton
          label={t("issueDetail.ref.remove", { identifier: item.identifier })}
          icon={<Icon name="close" size={12} />}
          variant="ghost"
          size="sm"
          tooltip={t("common.remove")}
          onClick={onRemove}
          className="issue-ref__remove"
        />
      ) : null}
    </span>
  );
}

/* ── Linked tasks ───────────────────────────────────────────────────────── */

function TasksPanel({
  issue,
  onChanged,
}: {
  issue: IssueDetailData;
  onChanged: (issue: IssueDetailData) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [linking, setLinking] = useState(false);
  const [choice, setChoice] = useState("");
  const [busy, setBusy] = useState(false);
  const linkRef = useRef<HTMLButtonElement | null>(null);
  // The task picker takes focus when the link form opens.
  useEffect(() => {
    if (linking) linkRef.current?.focus();
  }, [linking]);
  const tasksApi = useApi((signal) => listTasks({ limit: 200 }, signal), [linking], {
    enabled: linking,
  });
  const linked = new Set(issue.task_list.map((task) => task.id));
  const candidates = (tasksApi.data?.tasks ?? []).filter((task) => !linked.has(task.id));

  const link = async () => {
    if (!choice || busy) return;
    setBusy(true);
    try {
      const updated = await linkIssueTask(issue.id, choice);
      onChanged(updated);
      const moved = candidates.find((task) => task.id === choice)?.issue;
      toast.success(
        moved && moved.id !== issue.id
          ? t("issueDetail.toast.taskMoved", { identifier: moved.identifier })
          : t("issueDetail.toast.taskFiled", { identifier: issue.identifier }),
      );
      setChoice("");
      setLinking(false);
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const unlink = async (taskId: string, title: string) => {
    try {
      const updated = await unlinkIssueTask(issue.id, taskId);
      onChanged(updated);
      toast.success(t("issueDetail.toast.taskUnfiled", { title, identifier: issue.identifier }), {
        label: t("triageInbox.toast.undo"),
        onClick: () => {
          void linkIssueTask(issue.id, taskId)
            .then(onChanged)
            .catch((error: unknown) => toast.error(errorMessage(error)));
        },
      });
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  return (
    <section className="panel issue-panel" aria-labelledby="issue-tasks">
      <div className="section__head issue-panel__head">
        <h2 className="section__title" id="issue-tasks">
          {t("nav.tasks")} <span className="section__count">{formatNumber(issue.task_list.length)}</span>
        </h2>
        {linking ? null : (
          (operates ? (
            <Button
              label={t("issueDetail.tasks.link")}
              variant="ghost"
              size="sm"
              icon={<Icon name="link" size={12} />}
              onClick={() => setLinking(true)}
            />
          ) : null)
        )}
      </div>
      {issue.task_list.length ? (
        <ul className="issue-task-list">
          {issue.task_list.map((task) => (
            <li key={task.id} className="issue-task" data-status={task.status}>
              <StatusPill status={task.status} />
              <Link to={`/tasks/${encodeURIComponent(task.id)}`} className="issue-task__title">
                {task.title}
              </Link>
              <span className="issue-task__agent">
                {task.profile ? (
                  <span className="issue-task__profile" title={task.profile.name}>
                    <ProfileAvatar
                      emoji={task.profile.emoji}
                      accent={task.profile.accent}
                      name={task.profile.name}
                      size="xs"
                    />
                    <span className="issue-task__profile-name">{task.profile.name}</span>
                  </span>
                ) : (
                  <AgentBadge kind={task.agent_kind} />
                )}
              </span>
              <time className="issue-task__time tabular" dateTime={task.updated_at} title={formatDateTime(task.updated_at)}>
                {formatRelative(task.updated_at, Date.now())}
              </time>
              {operates ? (
                <IconButton
                  label={t("issueDetail.tasks.unlink.label", { title: task.title })}
                  icon={<Icon name="unlink" size={13} />}
                  variant="ghost"
                  size="sm"
                  tooltip={t("issueDetail.tasks.unlink.tooltip")}
                  onClick={() => void unlink(task.id, task.title)}
                  className="issue-task__unlink"
                />
              ) : null}
            </li>
          ))}
        </ul>
      ) : (
        <p className="issue-panel__empty">
          {t("issueDetail.tasks.empty")}
        </p>
      )}
      {operates && linking ? (
        <form
          className="issue-link-form"
          onSubmit={(event) => {
            event.preventDefault();
            void link();
          }}
        >
          <Selector
            ref={linkRef}
            label={t("issueDetail.tasks.picker")}
            isLabelHidden
            hasSearch
            containerClassName="issue-link-form__select"
            value={choice || undefined}
            placeholder={tasksApi.loading && !tasksApi.data ? t("issueDetail.tasks.loading") : t("issueDetail.tasks.choose")}
            onChange={(value) => setChoice(value)}
            onKeyDown={(event) => {
              // Runs only when the menu left Escape alone, so it closes the form, not the menu.
              if (event.key === "Escape") {
                event.preventDefault();
                event.stopPropagation();
                setLinking(false);
              }
            }}
            options={candidates.map((task) => ({
              value: task.id,
              label: t("issueDetail.tasks.option", {
                title: task.title,
                status: statusLabel(task.status),
                hasIssue: task.issue ? "yes" : "no",
                identifier: task.issue?.identifier ?? "",
              }),
            }))}
          />
          <Button
            label={busy ? t("issueDetail.linking") : t("issueDetail.link")}
            type="submit"
            isDisabled={!choice || busy}
          />
          <Button label={t("common.cancel")} variant="ghost" onClick={() => setLinking(false)} />
          <p className="form-hint issue-link-form__hint">
            {t("issueDetail.tasks.hint")}
          </p>
        </form>
      ) : null}
    </section>
  );
}

/* ── Activity ───────────────────────────────────────────────────────────── */

function fieldList(value: unknown): string {
  const fields = Array.isArray(value) ? value.map((item) => issueFieldLabel(String(item))) : [];
  if (!fields.length) return t("issueDetail.field.issue");
  return formatList(fields);
}

function statusName(value: unknown): string {
  return typeof value === "string" ? issueStatusLabel(value as IssueStatus) : t("issueDetail.status.other");
}

/** The agent that made the change from a thread, for the person the event names; "" for a person's own. */
function agentOf(event: TimelineEvent): string {
  return typeof event.payload?.agent === "string" ? event.payload.agent : "";
}

/** One row of the activity list: an event, or a comment in its place in time. */
type ActivityItem =
  | { kind: "event"; at: string; event: TimelineEvent }
  | { kind: "comment"; at: string; comment: IssueComment };

/**
 * The comment rows stand for their own events: a new comment, a fix recorded as
 * a comment and a comment sent to the tracker show once, as the comment.
 */
function commentEvent(event: TimelineEvent): boolean {
  const payload = event.payload ?? {};
  if (event.type === "issue.comment") return true;
  if (event.type === "issue.fix") return typeof payload.comment === "string";
  return event.type === "issue.external_pushed" && typeof payload.comment === "string";
}

function ActivityPanel({
  issue,
  onUpdated,
}: {
  issue: IssueDetailData;
  onUpdated: (updated: IssueDetailData) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const taskTitles = useMemo(() => {
    const map = new Map<string, string>();
    for (const task of issue.task_list) map.set(task.id, task.title);
    if (issue.source_task) map.set(issue.source_task.id, issue.source_task.title);
    return map;
  }, [issue.task_list, issue.source_task]);

  // With accounts every human action names its person; a comment
  // is named through the event that recorded it.
  const viewer = useViewer();
  const commentBy = useMemo(() => {
    const map = new Map<string, { id: string; name: string; agent: string }>();
    for (const event of issue.events) {
      const id = event.payload?.comment;
      const agent = agentOf(event);
      if (event.type === "issue.comment" && typeof id === "string" && (event.actor_id || agent)) {
        map.set(id, { id: event.actor_id ?? "", name: event.actor_name ?? "", agent });
      }
    }
    return map;
  }, [issue.events]);
  const someoneElse = (actorId?: string, actorName?: string): string =>
    actorId && actorName && actorId !== viewer.user?.id ? actorName : "";

  const actorText = (event: TimelineEvent): string => {
    const agent = agentOf(event);
    const name = someoneElse(event.actor_id, event.actor_name);
    if (agent) return t("issueDetail.activity.byAgent", { agent, other: name ? "yes" : "no", name });
    return name || t("issueDetail.activity.byYou");
  };

  const taskLink = (event: TimelineEvent): ReactNode => {
    const id =
      event.task_id ?? (typeof event.payload?.task === "string" ? (event.payload.task as string) : undefined);
    if (!id) return t("issueDetail.activity.aTask");
    return (
      <Link to={`/tasks/${encodeURIComponent(id)}`} className="issue-activity__link">
        {taskTitles.get(id) ?? t("issueDetail.activity.aTask")}
      </Link>
    );
  };

  const describe = (event: TimelineEvent): ReactNode => {
    const payload = event.payload ?? {};
    const tracker = (provider: unknown) => trackerName(provider as string);
    const key = String(payload.key ?? "");
    switch (event.type) {
      case "issue.created":
        if (issue.source === "agent_thread") return t("issueDetail.activity.createdAgentThread");
        return issue.source === "trigger"
          ? t("issueDetail.activity.createdTrigger")
          : issue.source === "tracker"
            ? t("issueDetail.activity.imported", { tracker: trackerName(issue.external?.provider) })
            : t("issueDetail.activity.createdYou");
      case "issue.proposed":
        return tRich("issueDetail.activity.proposed", { task: taskLink(event) });
      case "issue.updated":
        return payload.by === "tracker"
          ? t("issueDetail.activity.updatedTracker", {
              tracker: trackerName(issue.external?.provider),
              fields: fieldList(payload.fields),
            })
          : t(payload.undo ? "issueDetail.activity.undone" : "issueDetail.activity.updated", { fields: fieldList(payload.fields) });
      case "issue.external_linked":
        return tRich(
          payload.created ? "issueDetail.activity.externalSent" : "issueDetail.activity.externalLinked",
          { tracker: tracker(payload.provider), key: <strong>{key}</strong> },
        );
      case "issue.external_pushed":
        return t("issueDetail.activity.externalPushed", {
          fields: fieldList(payload.fields),
          tracker: tracker(payload.provider),
        });
      case "issue.external_unlinked":
        return t("issueDetail.activity.externalUnlinked", {
          tracker: tracker(payload.provider),
          key,
          hasReason: typeof payload.reason === "string" ? "yes" : "no",
          // The server words the reason; reason_msg is it in the catalogue.
          reason:
            typeof payload.reason === "string"
              ? serverText(serverMessage(payload.reason_msg), payload.reason)
              : "",
        });
      case "issue.status":
        return payload.by === "tracker"
          ? tRich("issueDetail.activity.statusTracker", {
              tracker: trackerName(issue.external?.provider),
              status: <strong>{statusName(payload.to)}</strong>,
            })
          : payload.by === "task"
            ? tRich("issueDetail.activity.statusTask", {
                status: <strong>{statusName(payload.to)}</strong>,
                task: taskLink(event),
              })
            : payload.by === "agent"
              ? payload.reason
                // An agent opens a closed issue only through a card.
                ? tRich(payload.from === "done" || payload.from === "cancelled" ? "issueDetail.activity.reopenedAgent" : "issueDetail.activity.closedAgent", {
                    accepted: payload.accepted ? "yes" : "no",
                    from: statusName(payload.from),
                    to: <strong>{statusName(payload.to)}</strong>,
                    reason: String(payload.reason),
                  })
                : tRich("issueDetail.activity.statusAgent", {
                    from: statusName(payload.from),
                    to: <strong>{statusName(payload.to)}</strong>,
                  })
              : tRich("issueDetail.activity.statusYou", {
                  from: statusName(payload.from),
                  to: <strong>{statusName(payload.to)}</strong>,
                });
      case "issue.started":
        return tRich("issueDetail.activity.started", { task: taskLink(event) });
      case "issue.task_linked":
        return tRich("issueDetail.activity.taskLinked", { task: taskLink(event) });
      case "issue.task_unlinked":
        return tRich("issueDetail.activity.taskUnlinked", { task: taskLink(event) });
      case "issue.agent_unassigned":
        return tRich("issueDetail.activity.agentUnassigned", {
          named: payload.agent_name ? "yes" : "no",
          name: <strong>{String(payload.agent_name ?? "")}</strong>,
        });
      case "issue.accepted":
        return tRich(agentOf(event) ? "issueDetail.activity.acceptedAgent" : "issueDetail.activity.accepted", {
          status: <strong>{statusName(payload.to ?? "backlog")}</strong>,
        });
      case "issue.dismissed":
        if (typeof payload.into === "string") {
          return tRich("issueDetail.activity.merged", {
            issue: (
              <Link to={issueHref({ id: String(payload.into_id ?? ""), identifier: payload.into })} className="issue-activity__link">
                {payload.into}
              </Link>
            ),
          });
        }
        return agentOf(event) ? t("issueDetail.activity.dismissedAgent") : t("issueDetail.activity.dismissed");
      case "issue.comments_imported":
        return t("issueDetail.activity.commentsImported", {
          count: Number(payload.count ?? 0),
          tracker: tracker(payload.provider),
          key,
        });
      case "issue.fix":
        return payload.added === false
          ? tRich("issueDetail.activity.fixNotAdded", { task: taskLink(event) })
          : tRich("issueDetail.activity.fixAdded", { task: taskLink(event) });
      default:
        return event.type.replace(/^issue\./, "").replace(/_/g, " ");
    }
  };

  const tracker = issue.external ? trackerName(issue.external.provider) : "";
  const describeComment = (comment: IssueComment): ReactNode => {
    if (comment.source === "tracker") {
      return (
        <>
          {tRich("issueDetail.activity.trackerComment", {
            author: (
              <strong className="person-name">
                <PersonAvatar name={comment.author ?? ""} />
                {comment.author || t("issueDetail.activity.someone")}
              </strong>
            ),
            tracker: trackerName(comment.external?.provider),
          })}
        </>
      );
    }
    if (comment.task_id) {
      const id = comment.task_id;
      return (
        <>
          {tRich("issueDetail.activity.fixFrom", {
            task: (
              <Link to={`/tasks/${encodeURIComponent(id)}`} className="issue-activity__link">
                {taskTitles.get(id) ?? t("issueDetail.activity.aTask")}
              </Link>
            ),
          })}
        </>
      );
    }
    const by = commentBy.get(comment.id);
    const name = someoneElse(by?.id, by?.name);
    return (
      <span className="person-name">
        <PersonAvatar name={by?.name ?? ""} />
        {by?.agent ? t("issueDetail.activity.agentCommented", { agent: by.agent, other: name ? "yes" : "no", name }) : name ? t("issueDetail.activity.personCommented", { name }) : t("issueDetail.activity.youCommented")}
      </span>
    );
  };

  const items = useMemo((): ActivityItem[] => {
    const list: ActivityItem[] = [
      ...issue.events
        .filter((event) => !commentEvent(event))
        .map((event): ActivityItem => ({ kind: "event", at: event.created_at, event })),
      ...(issue.comments ?? []).map((comment): ActivityItem => ({ kind: "comment", at: comment.created_at, comment })),
    ];
    // Stable: equal times keep events before comments, each in server order.
    return list
      .map((item, index) => ({ item, index, ms: Date.parse(item.at) || 0 }))
      .sort((a, b) => a.ms - b.ms || a.index - b.index)
      .map(({ item }) => item);
  }, [issue.events, issue.comments]);

  const [all, setAll] = useState(false);
  const shown = all || items.length <= 12 ? items : items.slice(-12);

  const [draft, setDraft] = useState("");
  const [posting, setPosting] = useState(false);
  const post = async () => {
    const body = draft.trim();
    if (!body || posting) return;
    setPosting(true);
    try {
      onUpdated(await addIssueComment(issue.id, body));
      setDraft("");
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setPosting(false);
    }
  };

  return (
    <section className="panel issue-panel" aria-labelledby="issue-activity">
      <div className="section__head issue-panel__head">
        <h2 className="section__title" id="issue-activity">
          {t("issueDetail.activity.title")}
        </h2>
        {items.length > 12 && !all ? (
          <PlainButton className="link-button" onClick={() => setAll(true)}>
            {t("issueDetail.activity.showAll", { count: items.length })}
          </PlainButton>
        ) : null}
      </div>
      {shown.length ? (
        <ol className="issue-activity">
          {shown.map((item) =>
            item.kind === "event" ? (
              <li key={`e${item.event.id}`} className="issue-activity__item" data-type={item.event.type}>
                <span className="issue-activity__dot" aria-hidden="true" />
                <span className="issue-activity__text">
                  {describe(item.event)}
                  {item.event.actor_name || agentOf(item.event) ? (
                    <span className="actor-chip issue-activity__actor">
                      {" · "}
                      <PersonAvatar name={item.event.actor_name ?? ""} />
                      {actorText(item.event)}
                    </span>
                  ) : null}
                </span>
                <ActivityTime at={item.at} />
                <IssueWas was={item.event.payload?.was} source={issue.source} />
              </li>
            ) : (
              <li
                key={`c${item.comment.id}`}
                className="issue-activity__item issue-activity__item--comment"
                data-type="comment"
                data-source={item.comment.source}
              >
                <span className="issue-activity__dot" aria-hidden="true" />
                <span className="issue-activity__text">
                  {describeComment(item.comment)}
                  <CommentLinkNote comment={item.comment} tracker={tracker} />
                </span>
                <ActivityTime at={item.at} />
                <Markdown content={item.comment.body} className="issue-comment__body" />
              </li>
            ),
          )}
        </ol>
      ) : (
        <p className="issue-panel__empty">{t("issueDetail.activity.empty")}</p>
      )}
      {operates ? (
        <form
          className="issue-comment-form"
          onSubmit={(event) => {
            event.preventDefault();
            void post();
          }}
        >
          <TextArea
            id="issue-comment-input"
            label={t("issueDetail.comment.label")}
            isLabelHidden
            value={draft}
            rows={3}
            isDisabled={posting}
            placeholder={tracker ? t("issueDetail.comment.placeholderTracker", { tracker }) : t("issueDetail.comment.placeholder")}
            onChange={(value) => setDraft(value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                event.preventDefault();
                void post();
              }
            }}
          />
          <div className="issue-comment-form__actions">
            <span className="form-hint">
              {tracker
                ? t("issueDetail.comment.hintTracker", { tracker })
                : t("issueDetail.comment.hint")}
            </span>
            <Button
              label={posting ? t("issueDetail.posting") : t("issueDetail.comment.submit")}
              size="sm"
              type="submit"
              isDisabled={posting || !draft.trim()}
            />
          </div>
        </form>
      ) : null}
    </section>
  );
}

function ActivityTime({ at }: { at: string }): ReactNode {
  return (
    <time className="issue-activity__time tabular" dateTime={at} title={formatDateTime(at)}>
      {formatRelative(at, Date.now())}
    </time>
  );
}

/** Where a comment stands with the tracker: a link to its copy, or still waiting to be sent. */
function CommentLinkNote({ comment, tracker }: { comment: IssueComment; tracker: string }): ReactNode {
  if (comment.external?.url) {
    return (
      <>
        {" · "}
        <a className="issue-activity__link" href={comment.external.url} target="_blank" rel="noreferrer noopener">
          {comment.source === "tracker"
            ? t("issueDetail.comment.open")
            : t("issueDetail.comment.on", { tracker: trackerName(comment.external.provider) })}
        </a>
      </>
    );
  }
  if (comment.source === "platform" && tracker && !comment.external) {
    return <span className="issue-comment__pending">
        {" · "}
        {t("issueDetail.comment.pending", { tracker })}
      </span>;
  }
  return null;
}

/* ── Properties ─────────────────────────────────────────────────────────── */

function PropertiesPanel({
  issue,
  onPick,
  onSave,
}: {
  issue: IssueDetailData;
  onPick: (kind: PickerKind) => void;
  onSave: (input: UpdateIssueInput, success?: (identifier: string) => string) => Promise<boolean>;
}): ReactNode {
  const restriction = useRoleRestriction("operator");
  const operates = !restriction;
  const [relating, setRelating] = useState(false);
  const othersApi = useApi((signal) => listIssues({}, signal), [relating, issue.updated_at], {
    enabled: relating,
  });
  const needsTrigger = issue.source === "trigger" && Boolean(issue.source_trigger_id);
  const triggersApi = useApi((signal) => listTriggers(signal), [needsTrigger], {
    enabled: needsTrigger,
  });
  const triggerName = triggersApi.data?.triggers.find(
    (trigger) => trigger.id === issue.source_trigger_id,
  )?.name;

  const childIds = new Set(issue.children.map((child) => child.id));
  const others = (othersApi.data?.issues ?? []).filter(
    (other) => other.id !== issue.id && other.status !== "triage",
  );
  const parentChoices = others.filter(
    (other) => !childIds.has(other.id) && other.parent_id !== issue.id,
  );
  const blockerChoices = others.filter(
    (other) => !issue.blocked_by.includes(other.id) && !isClosedStatus(other.status),
  );

  const source =
    issue.source === "agent" ? (
      issue.source_task ? (
        <>
          {tRich("issueDetail.source.agentTask", {
            task: (
              <Link to={`/tasks/${encodeURIComponent(issue.source_task.id)}`} className="agent-facts__link">
                {issue.source_task.title}
              </Link>
            ),
          })}
        </>
      ) : (
        t("issueDetail.source.agent")
      )
    ) : issue.source === "trigger" ? (
      triggerName ? (
        tRich("issueDetail.source.triggerNamed", {
          trigger: (
            <Link to="/automations" className="agent-facts__link">
              {triggerName}
            </Link>
          ),
        })
      ) : (
        t("issueDetail.source.trigger")
      )
    ) : issue.source === "tracker" ? (
      trackerName(issue.external?.provider)
    ) : issue.source === "agent_thread" ? (
      t("issueDetail.source.agentThread")
    ) : (
      t("issueDetail.source.you")
    );

  return (
    <section className="panel issue-panel" aria-labelledby="issue-properties">
      <div className="section__head issue-panel__head">
        <h2 className="section__title" id="issue-properties">
          {t("issueDetail.props.title")}
        </h2>
      </div>
      <dl className="issue-props">
        <div className="issue-props__row">
          <dt>{t("issueDetail.props.status")}</dt>
          <dd>
            <PlainButton className="issue-prop-button" onClick={() => onPick("status")} isDisabled={Boolean(restriction)} tooltip={restriction}>
              <IssueStatusPill status={issue.status} />
              {operates ? <KeyHint>s</KeyHint> : null}
            </PlainButton>
          </dd>
        </div>
        <div className="issue-props__row">
          <dt>{t("issueDetail.props.priority")}</dt>
          <dd>
            <PlainButton className="issue-prop-button" onClick={() => onPick("priority")} isDisabled={Boolean(restriction)} tooltip={restriction}>
              <PriorityMark priority={issue.priority} withLabel />
              {operates ? <KeyHint>p</KeyHint> : null}
            </PlainButton>
          </dd>
        </div>
        <div className="issue-props__row">
          <dt>{t("issueDetail.props.assignee")}</dt>
          <dd>
            <PlainButton className="issue-prop-button" onClick={() => onPick("assignee")} isDisabled={Boolean(restriction)} tooltip={restriction}>
              <AssigneeMark
                assignee={issue.assignee}
                person={issue.assignee_user}
                withName
              />
              {operates ? <KeyHint>a</KeyHint> : null}
            </PlainButton>
          </dd>
        </div>
        <div className="issue-props__row issue-props__row--wrap">
          <dt>{t("issueDetail.props.labels")}</dt>
          <dd>
            <PlainButton className="issue-prop-button" onClick={() => onPick("labels")} isDisabled={Boolean(restriction)} tooltip={restriction}>
              {issue.labels.length ? (
                <IssueLabels labels={issue.labels} />
              ) : (
                <span className="issue-props__muted">{t("issuePickers.labels.add.label")}</span>
              )}
              {operates ? <KeyHint>l</KeyHint> : null}
            </PlainButton>
          </dd>
        </div>
        <div className="issue-props__row issue-props__row--wrap">
          <dt>{t("issueDetail.props.parent")}</dt>
          <dd>
            {operates && relating ? (
              <Selector
                label={t("issueDetail.props.parent.label")}
                isLabelHidden
                hasSearch
                containerClassName="issue-props__select"
                value={issue.parent_id ?? ""}
                onChange={(value) =>
                  void onSave({ parent_id: value }, (identifier) =>
                    value
                      ? t("issueDetail.toast.parentSet", { identifier })
                      : t("issueDetail.toast.parentRemoved", { identifier }),
                  )
                }
                options={[
                  { value: "", label: t("issueDetail.props.noParent") },
                  ...(issue.parent && !parentChoices.some((item) => item.id === issue.parent?.id)
                    ? [
                        {
                          value: issue.parent.id,
                          label: `${issue.parent.identifier} · ${issue.parent.title}`,
                        },
                      ]
                    : []),
                  ...parentChoices.map((other) => ({
                    value: other.id,
                    label: `${other.identifier} · ${other.title}`,
                  })),
                ]}
              />
            ) : issue.parent ? (
              <IssueRefRow item={issue.parent} />
            ) : (
              <span className="issue-props__muted">{t("issueDetail.props.none")}</span>
            )}
          </dd>
        </div>
        <div className="issue-props__row issue-props__row--wrap">
          <dt>{t("issueDetail.props.blockedBy")}</dt>
          <dd>
            {issue.blocked_by_issues.length ? (
              <ul className="issue-ref-list issue-ref-list--compact">
                {issue.blocked_by_issues.map((blocker) => (
                  <li key={blocker.id}>
                    <IssueRefRow
                      item={blocker}
                      onRemove={
                        operates && relating
                          ? () =>
                              void onSave(
                                {
                                  blocked_by: issue.blocked_by.filter((value) => value !== blocker.id),
                                },
                                (identifier) =>
                                  t("issueDetail.toast.unblocked", { identifier, blocker: blocker.identifier }),
                              )
                          : undefined
                      }
                    />
                  </li>
                ))}
              </ul>
            ) : relating ? null : (
              <span className="issue-props__muted">{t("issueDetail.props.nothing")}</span>
            )}
            {operates && relating ? (
              // An action picker: no value of its own, so it shows its prompt again after each pick.
              <Selector
                label={t("issueDetail.props.blocker.label")}
                isLabelHidden
                hasSearch
                containerClassName="issue-props__select"
                value={undefined}
                placeholder={othersApi.loading && !othersApi.data ? t("issueDetail.props.blocker.loading") : t("issueDetail.props.blocker.placeholder")}
                onChange={(value) => {
                  if (!value) return;
                  void onSave(
                    { blocked_by: [...issue.blocked_by, value] },
                    (identifier) =>
                      t("issueDetail.toast.blocked", {
                        identifier,
                        blocker:
                          others.find((item) => item.id === value)?.identifier ??
                          t("issueDetail.toast.anIssue"),
                      }),
                  );
                }}
                options={blockerChoices.map((other) => ({
                  value: other.id,
                  label: `${other.identifier} · ${other.title}`,
                }))}
              />
            ) : null}
          </dd>
        </div>
        {issue.blocking.length ? (
          <div className="issue-props__row issue-props__row--wrap">
            <dt>{t("issueDetail.props.blocking")}</dt>
            <dd>
              <ul className="issue-ref-list issue-ref-list--compact">
                {issue.blocking.map((blocked) => (
                  <li key={blocked.id}>
                    <IssueRefRow item={blocked} />
                  </li>
                ))}
              </ul>
            </dd>
          </div>
        ) : null}
        <div className="issue-props__row issue-props__row--wrap">
          <dt>{t("issueDetail.props.source")}</dt>
          <dd>{source}</dd>
        </div>
        <div className="issue-props__row">
          <dt>{t("issueDetail.props.created")}</dt>
          <dd title={issue.created_at}>{formatDateTime(issue.created_at)}</dd>
        </div>
        <div className="issue-props__row">
          <dt>{t("issueDetail.props.updated")}</dt>
          <dd title={issue.updated_at}>{formatRelative(issue.updated_at, Date.now())}</dd>
        </div>
        {issue.started_at ? (
          <div className="issue-props__row">
            <dt>{t("issueDetail.props.started")}</dt>
            <dd title={issue.started_at}>{formatDateTime(issue.started_at)}</dd>
          </div>
        ) : null}
        {issue.completed_at ? (
          <div className="issue-props__row">
            <dt>{issue.status === "cancelled" ? issueStatusLabel("cancelled") : t("issueDetail.props.closed")}</dt>
            <dd title={issue.completed_at}>{formatDateTime(issue.completed_at)}</dd>
          </div>
        ) : null}
      </dl>
      {operates ? (
        <Button
          label={relating ? t("issueDetail.props.relate.done") : t("issueDetail.props.relate.edit")}
          variant="ghost"
          size="sm"
          icon={<Icon name={relating ? "check" : "link"} size={12} />}
          className="issue-props__relate"
          onClick={() => setRelating((value) => !value)}
          aria-pressed={relating}
        />
      ) : null}
    </section>
  );
}
