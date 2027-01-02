import { useViewer, canOperate } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  deleteTrigger,
  errorMessage,
  listTriggers,
  rotateTriggerSecret,
  runTriggerNow,
  updateTrigger,
  type Trigger,
  type TriggerRunInput,
  type TriggerWithSecret,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { toast } from "../hooks/useToasts";
import { isAutomationEvent } from "../lib/eventRouting";
import {
  formatDateTime,
  formatDurationSeconds,
  formatRelative,
  repoName,
  shortId,
  shortPath,
  truncate,
} from "../lib/format";
import { Link } from "../lib/router";
import { AgentBadge } from "./AgentBadge";
import { PermissionModeChip, useProjectSandboxed } from "./PermissionModeField";
import { ConfirmDialog } from "./ConfirmDialog";
import { ErrorText } from "./ErrorText";
import { PausedReasonNotice } from "./KeptSettings";
import { Icon } from "./Icon";
import { SkeletonRows } from "./Skeleton";
import { TriggerDialog } from "./TriggerDialog";
import { TriggerSecretDialog } from "./TriggerSecretDialog";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import { IconButton } from "@astryxdesign/core/IconButton";

/** One line naming the guards a call has to pass. */
function guardSummary(trigger: Trigger): string {
  const parts: string[] = [];
  const files = trigger.action === "issue";
  if (trigger.skip_while_active) {
    parts.push(
      files
        ? t("triggerSection.guard.skipIssue")
        : t("triggerSection.guard.skipTask"),
    );
  }
  if (trigger.min_interval_seconds > 0) {
    parts.push(
      t("triggerSection.guard.interval", {
        duration: formatDurationSeconds(trigger.min_interval_seconds),
      }),
    );
  }
  if (parts.length) return parts.join(" · ");
  return files ? t("triggerSection.guard.everyIssue") : t("triggerSection.guard.everyTask");
}

/** Valid JSON goes as JSON; anything else as text; blank sends nothing. */
function runInput(raw: string): TriggerRunInput {
  const trimmed = raw.trim();
  if (!trimmed) return {};
  try {
    return { payload: JSON.parse(trimmed) as unknown };
  } catch {
    return { text: raw };
  }
}

function TriggerCard({
  trigger,
  now,
  highlight,
  busy,
  onFire,
  onToggle,
  onRotate,
  onEdit,
  onDelete,
}: {
  trigger: Trigger;
  now: number;
  highlight: boolean;
  busy: string | null;
  onFire: () => void;
  onToggle: () => void;
  onRotate: () => void;
  onEdit: () => void;
  onDelete: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const sandboxed = useProjectSandboxed();
  const working = busy === trigger.id;
  return (
    <article
      className="schedule-card trigger-card"
      id={`trigger-${encodeURIComponent(trigger.id)}`}
      data-enabled={trigger.enabled}
      data-highlight={highlight}
    >
      <header className="schedule-card__head">
        <span
          className="lamp schedule-card__lamp"
          data-status={trigger.enabled ? "running" : "stopped"}
          data-lit={trigger.enabled}
          aria-hidden="true"
        />
        <div className="schedule-card__id">
          <h3 className="schedule-card__name">{trigger.name}</h3>
          <p className="schedule-card__cadence">
            {trigger.enabled ? t("triggerSection.card.onCall") : t("triggerSection.card.disabled")} ·{" "}
            {guardSummary(trigger)}
          </p>
        </div>
        {trigger.kept_settings ? (
          <span className="schedule-card__kept">
            {t("keptSettings.title", { name: trigger.kept_settings.name })}
          </span>
        ) : null}
      </header>

      <p className="schedule-card__prompt" title={trigger.prompt}>
        {/* Verbatim, not oneLine: markdown stripping would eat the _ in a placeholder. */}
        {truncate(trigger.prompt.replace(/\s+/g, " ").trim(), 240)}
      </p>

      {trigger.paused_reason ? <PausedReasonNotice reason={trigger.paused_reason} subject="trigger" /> : null}

      <dl className="schedule-facts">
        <div className="schedule-fact">
          <dt>{t("triggerSection.card.lastFired")}</dt>
          <dd
            data-muted={!trigger.last_fired_at}
            title={trigger.last_fired_at ? formatDateTime(trigger.last_fired_at) : undefined}
          >
            {trigger.last_fired_at ? formatRelative(trigger.last_fired_at, now) : t("triggerSection.card.never")}
            {trigger.action === "issue" && trigger.last_issue_id ? (
              <Link
                className="inline-link schedule-fact__task"
                to={`/issues/${encodeURIComponent(trigger.last_issue_id)}`}
                title={t("triggerSection.card.lastIssueLink")}
              >
                <span className="mono">
                  {trigger.last_issue_identifier ?? shortId(trigger.last_issue_id, 6)}
                </span>
                <Icon name="chevron-right" size={10} />
              </Link>
            ) : trigger.action !== "issue" && trigger.last_task_id ? (
              <Link
                className="inline-link schedule-fact__task"
                to={`/tasks/${encodeURIComponent(trigger.last_task_id)}`}
                title={t("triggerSection.card.lastTaskLink")}
              >
                <span className="mono">{shortId(trigger.last_task_id, 6)}</span>
                <Icon name="chevron-right" size={10} />
              </Link>
            ) : null}
          </dd>
        </div>
        <div className="schedule-fact">
          <dt>
            {trigger.action === "issue"
              ? t("triggerSection.card.issuesFiled")
              : t("triggerSection.card.tasksCreated")}
          </dt>
          <dd
            className="trigger-card__count"
            title={
              trigger.action === "issue"
                ? t("triggerSection.card.issuesFiled.tooltip")
                : t("triggerSection.card.tasksCreated.tooltip")
            }
          >
            {trigger.fire_count}
          </dd>
        </div>
        {trigger.action === "issue" ? (
          // An issue trigger starts no agent: the execution fields are kept
          // for a switch back to "task" but say nothing about what it does.
          <div className="schedule-fact schedule-fact--execution">
            <dt>{t("triggerSection.card.filesInto")}</dt>
            <dd>{t("triggerSection.card.filesInto.value")}</dd>
          </div>
        ) : (
          <div className="schedule-fact schedule-fact--execution">
            <dt>{t("triggerSection.card.runsOn")}</dt>
            <dd>
              <AgentBadge
                kind={trigger.agent_kind || "configured default"}
                label={trigger.agent_kind ? undefined : t("triggerSection.card.configuredDefault")}
              />
              <span className="mono" title={trigger.repo_path}>
                {trigger.repo_path ? repoName(trigger.repo_path) : t("triggerSection.card.noRepository")}
              </span>
              {trigger.worktree ? <span className="schedule-fact__muted">{t("triggerSection.card.ownWorktree")}</span> : null}
              <PermissionModeChip mode={trigger.permission_mode} sandboxed={sandboxed} />
            </dd>
          </div>
        )}
      </dl>

      {operates ? (
        <footer className="schedule-card__foot">
          <Button
            label={t("triggerSection.fire")}
            size="sm"
            icon={<Icon name="send" size={12} />}
            tooltip={t("triggerSection.fire.tooltip")}
            isDisabled={working}
            onClick={onFire}
          />
          <Button
            label={trigger.enabled ? t("triggerSection.card.disable") : t("triggerSection.card.enable")}
            variant="ghost"
            size="sm"
            icon={<Icon name={trigger.enabled ? "pause" : "play"} size={12} />}
            isDisabled={working}
            onClick={onToggle}
            aria-busy={working}
          />
          <span className="schedule-card__spacer" />
          <IconButton
            label={t("triggerSection.card.rotate", { name: trigger.name })}
            icon={<Icon name="retry" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("triggerSection.card.rotate.tooltip")}
            onClick={onRotate}
            isDisabled={working}
          />
          <IconButton
            label={t("triggerSection.card.edit", { name: trigger.name })}
            icon={<Icon name="edit" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("triggerSection.card.edit.tooltip")}
            onClick={onEdit}
            isDisabled={working}
          />
          <IconButton
            label={t("triggerSection.card.delete", { name: trigger.name })}
            icon={<Icon name="trash" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("triggerSection.card.delete.tooltip")}
            onClick={onDelete}
            isDisabled={working}
            className="icon-button--danger"
          />
        </footer>
      ) : null}
    </article>
  );
}

/** The Triggers section of the Automations page. */
export function TriggerSection({
  pollMs,
  now,
  highlightId,
}: {
  pollMs: number;
  now: number;
  highlightId: string;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const refresh = useEventRefresh(isAutomationEvent);
  const api = useApi((signal) => listTriggers(signal), [refresh], { pollMs });
  const [dialog, setDialog] = useState<{ trigger: Trigger | null } | null>(null);
  const [secret, setSecret] = useState<{ trigger: TriggerWithSecret; rotated: boolean } | null>(
    null,
  );
  const [fireTarget, setFireTarget] = useState<Trigger | null>(null);
  const [firePayload, setFirePayload] = useState("");
  const [fireBusy, setFireBusy] = useState(false);
  const [fireError, setFireError] = useState<string | null>(null);
  const [rotateTarget, setRotateTarget] = useState<Trigger | null>(null);
  const [rotateBusy, setRotateBusy] = useState(false);
  const [rotateError, setRotateError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Trigger | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [toggleBusy, setToggleBusy] = useState<string | null>(null);
  const scrolledTo = useRef("");

  const triggers = useMemo(
    () =>
      [...(api.data?.triggers ?? [])].sort(
        (a, b) =>
          Number(b.enabled) - Number(a.enabled) ||
          a.name.localeCompare(b.name) ||
          a.id.localeCompare(b.id),
      ),
    [api.data?.triggers],
  );

  // A link from a task (?trigger=) brings its card into view once.
  useEffect(() => {
    if (!highlightId || scrolledTo.current === highlightId) return;
    if (!triggers.some((trigger) => trigger.id === highlightId)) return;
    scrolledTo.current = highlightId;
    document
      .getElementById(`trigger-${encodeURIComponent(highlightId)}`)
      ?.scrollIntoView({ block: "center" });
  }, [highlightId, triggers]);

  const confirmFire = async () => {
    if (!fireTarget || fireBusy) return;
    setFireBusy(true);
    setFireError(null);
    try {
      const result = await runTriggerNow(fireTarget.id, runInput(firePayload));
      const taskLink = result.task_id
        ? { to: `/tasks/${encodeURIComponent(result.task_id)}`, label: t("triggerSection.openTask") }
        : result.issue_id
          ? {
              to: `/issues/${encodeURIComponent(result.issue_id)}`,
              label: t("triggerSection.openIssue"),
            }
          : undefined;
      if (result.status === "created" && result.issue_id && !result.task_id) {
        toast.success(
          t("triggerSection.toast.filed", {
            hasIdentifier: result.issue_identifier ? "yes" : "no",
            identifier: result.issue_identifier,
            name: fireTarget.name,
          }),
          taskLink,
        );
      } else if (result.status === "created") {
        toast.success(
          t("triggerSection.toast.started", { title: result.task?.title ?? fireTarget.name }),
          taskLink,
        );
      } else if (result.status === "duplicate") {
        toast.info(
          result.issue_id && !result.task_id
            ? t("triggerSection.toast.duplicateIssue")
            : t("triggerSection.toast.duplicateTask"),
          taskLink,
        );
      } else if (result.reason === "paused") {
        toast.info(
          t("triggerSection.toast.paused", { name: fireTarget.name }),
        );
      } else {
        toast.info(
          t("triggerSection.toast.skipped", {
            reason: result.message ?? result.reason ?? t("triggerSection.toast.skipped.fallback"),
          }),
          result.active_task_id
            ? {
                to: `/tasks/${encodeURIComponent(result.active_task_id)}`,
                label: t("triggerSection.openTask"),
              }
            : result.active_issue_id
              ? {
                  to: `/issues/${encodeURIComponent(result.active_issue_id)}`,
                  label: t("triggerSection.openIssue"),
                }
              : undefined,
        );
      }
      setFireTarget(null);
      setFirePayload("");
      api.refresh();
    } catch (error) {
      setFireError(errorMessage(error));
    } finally {
      setFireBusy(false);
    }
  };

  const confirmRotate = async () => {
    if (!rotateTarget || rotateBusy) return;
    setRotateBusy(true);
    setRotateError(null);
    try {
      const rotated = await rotateTriggerSecret(rotateTarget.id);
      setRotateTarget(null);
      setSecret({ trigger: rotated, rotated: true });
      api.refresh();
    } catch (error) {
      setRotateError(errorMessage(error));
    } finally {
      setRotateBusy(false);
    }
  };

  const toggle = async (trigger: Trigger) => {
    if (toggleBusy) return;
    setToggleBusy(trigger.id);
    try {
      const updated = await updateTrigger(trigger.id, { enabled: !trigger.enabled });
      toast.success(
        updated.enabled
          ? t("triggerSection.toast.enabled", { name: updated.name })
          : t("triggerSection.toast.disabled", { name: updated.name }),
      );
      api.refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setToggleBusy(null);
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteTrigger(deleteTarget.id);
      toast.success(t("triggerSection.toast.deleted", { name: deleteTarget.name }));
      setDeleteTarget(null);
      api.refresh();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  const enabledCount = triggers.filter((trigger) => trigger.enabled).length;

  return (
    <section className="section automation-section" aria-labelledby="automation-triggers">
      <div className="section__head">
        <h2 className="section__title" id="automation-triggers">
          {t("triggerSection.title")}
          {api.data ? <span className="section__count">{triggers.length}</span> : null}
        </h2>
        <span className="section__meta">
          {api.data && triggers.length ? t("triggerSection.enabledCount", { count: enabledCount }) : null}
          {operates ? (
            <Button
              label={t("triggerSection.new")}
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => setDialog({ trigger: null })}
            />
          ) : null}
        </span>
      </div>

      {api.error && api.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">
            {tRich("triggerSection.error.refresh", { error: <ErrorText error={api.error} /> })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {!api.data && api.loading ? (
        <div className="panel">
          <SkeletonRows rows={2} height={52} />
        </div>
      ) : null}

      {!api.data && api.error ? (
        <p className="section__empty" role="status">
          {t("triggerSection.error.unavailable", { error: errorMessage(api.error) })}{" "}
          <PlainButton label={t("common.tryAgain")} className="link-button" onClick={api.refresh} />
        </p>
      ) : null}

      {api.data ? (
        triggers.length ? (
          <div className="schedule-grid">
            {triggers.map((trigger) => (
              <TriggerCard
                key={trigger.id}
                trigger={trigger}
                now={now}
                highlight={highlightId === trigger.id}
                busy={toggleBusy}
                onFire={() => {
                  setFireError(null);
                  setFirePayload("");
                  setFireTarget(trigger);
                }}
                onToggle={() => void toggle(trigger)}
                onRotate={() => {
                  setRotateError(null);
                  setRotateTarget(trigger);
                }}
                onEdit={() => setDialog({ trigger })}
                onDelete={() => {
                  setDeleteError(null);
                  setDeleteTarget(trigger);
                }}
              />
            ))}
          </div>
        ) : (
          <p className="section__empty">
            {t("triggerSection.empty")}
          </p>
        )
      ) : null}

      {dialog ? (
        <TriggerDialog
          trigger={dialog.trigger}
          onClose={() => setDialog(null)}
          onSaved={(_saved, created) => {
            setDialog(null);
            if (created) setSecret({ trigger: created, rotated: false });
            api.refresh();
          }}
        />
      ) : null}

      {secret ? (
        <TriggerSecretDialog
          trigger={secret.trigger}
          rotated={secret.rotated}
          onClose={() => setSecret(null)}
        />
      ) : null}

      <ConfirmDialog
        open={fireTarget !== null}
        title={
          fireTarget
            ? t("triggerSection.fire.title", { name: fireTarget.name })
            : t("triggerSection.fire.titleFallback")
        }
        description={t("triggerSection.fire.description")}
        confirmLabel={t("triggerSection.fire")}
        busyLabel={t("triggerSection.fire.busy")}
        busy={fireBusy}
        error={fireError}
        onConfirm={() => void confirmFire()}
        onClose={() => {
          if (!fireBusy) {
            setFireTarget(null);
            setFireError(null);
          }
        }}
      >
        {fireTarget ? (
          <>
            <dl className="confirm-facts">
              <div>
                <dt>{t("triggerSection.fire.state")}</dt>
                <dd>
                  {fireTarget.enabled
                    ? t("triggerSection.fire.enabled")
                    : t("triggerSection.fire.disabled")}
                </dd>
              </div>
              <div>
                <dt>{t("triggerSection.fire.guards")}</dt>
                <dd>{guardSummary(fireTarget)}</dd>
              </div>
              <div>
                <dt>{t("triggerSection.fire.repo")}</dt>
                <dd className="mono">
                  {fireTarget.repo_path ? shortPath(fireTarget.repo_path) : "—"}
                </dd>
              </div>
            </dl>
            <TextArea
              label={t("triggerSection.fire.payload")}
              description={t("triggerSection.fire.payload.description")}
              controlClassName="input--mono trigger-fire__payload"
              value={firePayload}
              onChange={(value) => {
                setFirePayload(value);
                setFireError(null);
              }}
              placeholder={'{"ref": "main"}'}
              rows={4}
              hasSpellCheck={false}
            />
          </>
        ) : null}
      </ConfirmDialog>

      <ConfirmDialog
        open={rotateTarget !== null}
        title={
          rotateTarget
            ? t("triggerSection.rotate.title", { name: rotateTarget.name })
            : t("triggerSection.rotate.titleFallback")
        }
        description={t("triggerSection.rotate.description")}
        confirmLabel={t("triggerSection.rotate.confirm")}
        busyLabel={t("triggerSection.rotate.busy")}
        busy={rotateBusy}
        error={rotateError}
        onConfirm={() => void confirmRotate()}
        onClose={() => {
          if (!rotateBusy) {
            setRotateTarget(null);
            setRotateError(null);
          }
        }}
      />

      <ConfirmDialog
        open={deleteTarget !== null}
        title={
          deleteTarget
            ? t("triggerSection.delete.title", { name: deleteTarget.name })
            : t("triggerSection.delete.titleFallback")
        }
        description={t("triggerSection.delete.description")}
        confirmLabel={t("triggerSection.delete.confirm")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) {
            setDeleteTarget(null);
            setDeleteError(null);
          }
        }}
      />
    </section>
  );
}
