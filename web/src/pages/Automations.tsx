import { useViewer, canOperate } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { t, tRich } from "../i18n";
import { useMemo, useState, type ReactNode } from "react";
import {
  deleteSchedule,
  errorMessage,
  listSchedules,
  pauseSchedule,
  resumeSchedule,
  runScheduleNow,
  type Schedule,
  type TaskStatus,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useNow } from "../hooks/useNow";
import { useTaskTitles } from "../hooks/useTaskTitles";
import { isAutomationEvent } from "../lib/eventRouting";
import { toast } from "../hooks/useToasts";
import {
  formatCountdown,
  formatDateTime,
  formatList,
  formatRelative,
  formatRunTime,
  oneLine,
  scheduleCadenceLabel,
  scheduleZoneNote,
  repoName,
  shortPath,
  statusLabel,
} from "../lib/format";
import { notifySchedulesChanged } from "../lib/scheduleEvents";
import { Link, useLocation } from "../lib/router";
import { AgentBadge } from "../components/AgentBadge";
import { PermissionModeChip, useProjectSandboxed } from "../components/PermissionModeField";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { PausedReasonNotice } from "../components/KeptSettings";
import { Readout } from "../components/Readout";
import { ScheduleDialog } from "../components/ScheduleDialog";
import { SkeletonRows } from "../components/Skeleton";
import { TriggerSection } from "../components/TriggerSection";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";

/** Statuses that keep a schedule's next run from starting. */
const LIVE_STATUSES: TaskStatus[] = ["queued", "starting", "running", "needs_input", "waiting"];

function blockerLive(schedule: Schedule): boolean {
  return !!schedule.blocked_by_status && LIVE_STATUSES.includes(schedule.blocked_by_status);
}

/** Whether an active schedule's runs are being skipped behind a task that is still live. */
function scheduleHeld(schedule: Schedule): boolean {
  return schedule.enabled && schedule.skipped_count > 0 && blockerLive(schedule);
}

/**
 * The skip streak on a schedule card. While the blocking task is live it is a
 * caution (plain plate, yellow icon): nothing will run until that task ends or
 * someone presses Run now. Once the task has settled it is a plain note until
 * the next run clears it.
 */
function ScheduleSkipNotice({
  schedule,
  taskTitle,
  now,
}: {
  schedule: Schedule;
  taskTitle?: string;
  now: number;
}): ReactNode {
  const taskId = schedule.blocked_by_task_id;
  const since = schedule.skipped_since;
  const task = taskId ? (
    <Link
      to={`/tasks/${encodeURIComponent(taskId)}`}
      title={t("automations.skip.taskLink", { id: taskId })}
    >
      {taskTitle ?? t("automations.skip.itsLastTask")}
    </Link>
  ) : (
    t("automations.skip.itsLastTask")
  );
  const sinceText = since ? (
    <time dateTime={since} title={formatRelative(since, now)}>
      {formatRunTime(since)}
    </time>
  ) : null;

  const status = schedule.blocked_by_status ?? "";
  const statusText = status ? statusLabel(status) : "";
  if (scheduleHeld(schedule)) {
    return (
      <div className="callout callout--warning schedule-card__held" role="status">
        <Icon name="warning" size={14} />
        <div className="callout__body">
          <p className="callout__title">
            {t("automations.skip.held.title", { count: schedule.skipped_count })}
          </p>
          <p className="callout__text">
            {tRich("automations.skip.held.text", {
              hasSince: sinceText ? "yes" : "no",
              since: sinceText,
              task,
              status,
              statusText,
            })}
            {schedule.skip_alerted_at ? (
              <>
                {" "}
                {tRich("automations.skip.held.alert", {
                  when: (
                    <time
                      dateTime={schedule.skip_alerted_at}
                      title={formatDateTime(schedule.skip_alerted_at)}
                    >
                      {formatRelative(schedule.skip_alerted_at, now)}
                    </time>
                  ),
                })}
              </>
            ) : null}
          </p>
        </div>
      </div>
    );
  }

  // The task has settled (or is gone), or the schedule is paused: a plain note.
  const live = blockerLive(schedule);
  const onSchedule = schedule.enabled && !live ? "yes" : "no";
  return (
    <div className="callout schedule-card__held" role="status">
      <Icon name="info" size={14} />
      <div className="callout__body">
        <p className="callout__text">
          {live
            ? tRich("automations.skip.note.live", { count: schedule.skipped_count, task, status, statusText })
            : status
              ? tRich("automations.skip.note.settled", {
                  count: schedule.skipped_count,
                  task,
                  status,
                  statusText,
                  onSchedule,
                })
              : tRich("automations.skip.note.gone", {
                  count: schedule.skipped_count,
                  task,
                  onSchedule,
                })}
        </p>
      </div>
    </div>
  );
}

function ScheduleCard({
  schedule,
  lastTaskTitle,
  blockedTaskTitle,
  now,
  highlight,
  busy,
  onRun,
  onToggle,
  onEdit,
  onDelete,
}: {
  schedule: Schedule;
  /** Title of the task the last run created, once resolved. */
  lastTaskTitle?: string;
  /** Title of the task a skip streak is held behind, once resolved. */
  blockedTaskTitle?: string;
  now: number;
  highlight: boolean;
  busy: string | null;
  onRun: () => void;
  onToggle: () => void;
  onEdit: () => void;
  onDelete: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const sandboxed = useProjectSandboxed();
  const next = schedule.enabled
    ? schedule.next_run_at
      ? formatCountdown(schedule.next_run_at, now)
      : t("format.countdown.due")
    : t("automations.card.paused");
  const working = busy === schedule.id;

  return (
    <article
      className="schedule-card"
      id={`schedule-${encodeURIComponent(schedule.id)}`}
      data-enabled={schedule.enabled}
      data-highlight={highlight}
    >
      <header className="schedule-card__head">
        <span
          className="lamp schedule-card__lamp"
          data-status={schedule.enabled ? "running" : "stopped"}
          data-lit={schedule.enabled}
          aria-hidden="true"
        />
        <div className="schedule-card__id">
          <h2 className="schedule-card__name">{schedule.name}</h2>
          <p className="schedule-card__cadence">
            {scheduleCadenceLabel(schedule)}
            {scheduleZoneNote(schedule) ? ` · ${scheduleZoneNote(schedule)}` : ""}
            {schedule.enabled ? "" : ` · ${t("automations.card.paused")}`}
          </p>
        </div>
        {schedule.kept_settings ? (
          <span className="schedule-card__kept">
            {t("keptSettings.title", { name: schedule.kept_settings.name })}
          </span>
        ) : null}
      </header>

      <p className="schedule-card__prompt" title={schedule.prompt}>
        {oneLine(schedule.prompt, 240)}
      </p>

      {schedule.paused_reason ? <PausedReasonNotice reason={schedule.paused_reason} subject="schedule" /> : null}

      {schedule.skipped_count > 0 ? (
        <ScheduleSkipNotice schedule={schedule} taskTitle={blockedTaskTitle} now={now} />
      ) : null}

      <dl className="schedule-facts">
        <div className="schedule-fact schedule-fact--next">
          <dt>{t("automations.card.nextRun")}</dt>
          <dd
            data-muted={!schedule.enabled}
            title={schedule.next_run_at ? formatDateTime(schedule.next_run_at) : undefined}
          >
            <span>{next}</span>
            {schedule.enabled && schedule.next_run_at ? (
              <time className="schedule-fact__at" dateTime={schedule.next_run_at}>
                {formatRunTime(schedule.next_run_at)}
              </time>
            ) : null}
          </dd>
        </div>
        <div className="schedule-fact schedule-fact--last">
          <dt>{t("automations.card.lastRun")}</dt>
          <dd
            data-muted={!schedule.last_run_at}
            title={schedule.last_run_at ? formatDateTime(schedule.last_run_at) : undefined}
          >
            <span className="schedule-fact__when">
              {schedule.last_run_at ? formatRelative(schedule.last_run_at, now) : t("automations.card.never")}
            </span>
            {schedule.last_task_id ? (
              <span className="schedule-fact__sep" aria-hidden="true">
                ·
              </span>
            ) : null}
            {schedule.last_task_id ? (
              <Link
                className="inline-link schedule-fact__task"
                to={`/tasks/${encodeURIComponent(schedule.last_task_id)}`}
                title={t("automations.card.lastTaskLink", { id: schedule.last_task_id })}
              >
                <span className="schedule-fact__task-title">{lastTaskTitle ?? t("automations.card.openTask")}</span>
              </Link>
            ) : null}
          </dd>
        </div>
        <div className="schedule-fact schedule-fact--execution">
          <dt>{t("automations.card.runsOn")}</dt>
          <dd>
            <AgentBadge
              kind={schedule.agent_kind || "configured default"}
              label={schedule.agent_kind ? undefined : t("automations.card.configuredDefault")}
            />
            <span className="mono" title={schedule.repo_path}>
              {schedule.repo_path ? repoName(schedule.repo_path) : t("automations.card.noRepository")}
            </span>
            {schedule.worktree ? <span className="schedule-fact__muted">{t("automations.card.ownWorktree")}</span> : null}
            <PermissionModeChip mode={schedule.permission_mode} sandboxed={sandboxed} />
          </dd>
        </div>
      </dl>

      {operates ? (
        <footer className="schedule-card__foot">
          <Button
            label={t("automations.card.runNow")}
            size="sm"
            icon={<Icon name="send" size={12} />}
            tooltip={t("automations.card.runNow.tooltip")}
            isDisabled={working}
            onClick={onRun}
          />
          <Button
            label={schedule.enabled ? t("automations.card.pause") : t("automations.card.resume")}
            variant="ghost"
            size="sm"
            icon={<Icon name={schedule.enabled ? "pause" : "play"} size={12} />}
            isDisabled={working}
            onClick={onToggle}
            aria-busy={working}
          />
          <span className="schedule-card__spacer" />
          <IconButton
            label={t("automations.card.edit", { name: schedule.name })}
            icon={<Icon name="edit" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("automations.card.edit.tooltip")}
            onClick={onEdit}
            isDisabled={working}
          />
          <IconButton
            label={t("automations.card.delete", { name: schedule.name })}
            icon={<Icon name="trash" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("automations.card.delete.tooltip")}
            onClick={onDelete}
            isDisabled={working}
            className="icon-button--danger"
          />
        </footer>
      ) : null}
    </article>
  );
}

export function Automations({
  pollMs,
}: {
  pollMs: number;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const now = useNow(30_000);
  const location = useLocation();
  const refresh = useEventRefresh(isAutomationEvent);
  const api = useApi((signal) => listSchedules(signal), [refresh], { pollMs });
  const [dialog, setDialog] = useState<{ schedule: Schedule | null } | null>(null);
  const [runTarget, setRunTarget] = useState<Schedule | null>(null);
  const [runBusy, setRunBusy] = useState(false);
  const [runError, setRunError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Schedule | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [toggleBusy, setToggleBusy] = useState<string | null>(null);

  const highlightId = useMemo(
    () => new URLSearchParams(location.search).get("schedule") ?? "",
    [location.search],
  );
  const triggerHighlightId = useMemo(
    () => new URLSearchParams(location.search).get("trigger") ?? "",
    [location.search],
  );

  const schedules = useMemo(
    () =>
      [...(api.data?.schedules ?? [])].sort(
        (a, b) =>
          Number(b.enabled) - Number(a.enabled) ||
          a.name.localeCompare(b.name) ||
          a.id.localeCompare(b.id),
      ),
    [api.data?.schedules],
  );

  const lastTaskIds = useMemo(
    () =>
      schedules.flatMap((schedule) => [schedule.last_task_id, schedule.blocked_by_task_id]),
    [schedules],
  );
  const lastTaskTitles = useTaskTitles(lastTaskIds);

  const enabled = schedules.filter((schedule) => schedule.enabled);
  const held = enabled.filter(scheduleHeld);
  const nextUp = enabled
    .map((schedule) => schedule.next_run_at)
    .filter((value): value is string => Boolean(value))
    .sort((a, b) => Date.parse(a) - Date.parse(b))[0];
  const nextSchedule = nextUp
    ? enabled.find((schedule) => schedule.next_run_at === nextUp)
    : undefined;
  const lastRun = schedules
    .map((schedule) => schedule.last_run_at)
    .filter((value): value is string => Boolean(value))
    .sort((a, b) => Date.parse(b) - Date.parse(a))[0];

  const confirmRun = async () => {
    if (!runTarget || runBusy) return;
    setRunBusy(true);
    setRunError(null);
    try {
      const result = await runScheduleNow(runTarget.id);
      toast.success(t("automations.toast.started", { title: result.task.title }), {
        to: `/tasks/${encodeURIComponent(result.task.id)}`,
        label: t("automations.card.openTask"),
      });
      setRunTarget(null);
      api.refresh();
      notifySchedulesChanged();
    } catch (error) {
      setRunError(errorMessage(error));
    } finally {
      setRunBusy(false);
    }
  };

  const toggle = async (schedule: Schedule) => {
    if (toggleBusy) return;
    setToggleBusy(schedule.id);
    try {
      const updated = schedule.enabled
        ? await pauseSchedule(schedule.id)
        : await resumeSchedule(schedule.id);
      toast.success(
        updated.enabled
          ? t("automations.toast.resumed", {
              name: updated.name,
              next: formatCountdown(updated.next_run_at),
            })
          : t("automations.toast.paused", { name: updated.name }),
      );
      api.refresh();
      notifySchedulesChanged();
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
      await deleteSchedule(deleteTarget.id);
      toast.success(t("automations.toast.deleted", { name: deleteTarget.name }));
      setDeleteTarget(null);
      api.refresh();
      notifySchedulesChanged();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <section className="page page--automations">
      <header className="page__header">
        <div>
          <PageTitle topic="automations">{t("nav.automations")}</PageTitle>
          {api.data && schedules.length ? (
            <Readout
              className="page__readout"
              label={t("automations.summary.label")}
              items={[
                {
                  key: "active",
                  value: enabled.length,
                  label: t("automations.summary.active"),
                  status: "running",
                  lit: enabled.length > 0,
                },
                {
                  key: "paused",
                  value: schedules.length - enabled.length,
                  label: t("automations.summary.paused"),
                  status: "off",
                },
                ...(held.length
                  ? [
                      {
                        key: "held",
                        value: held.length,
                        label: t("automations.summary.held"),
                        title: t("automations.summary.held.title", {
                          names: formatList(held.map((s) => s.name)),
                        }),
                      },
                    ]
                  : []),
                {
                  key: "next",
                  lead: t("automations.card.nextRun"),
                  value: nextUp ? formatCountdown(nextUp, now) : t("automations.summary.noneScheduled"),
                  label: nextSchedule ? `· ${nextSchedule.name}` : undefined,
                  title: nextUp ? formatDateTime(nextUp) : undefined,
                },
                {
                  key: "last",
                  lead: t("automations.card.lastRun"),
                  value: lastRun ? formatRelative(lastRun, now) : t("automations.card.never"),
                  title: lastRun ? formatDateTime(lastRun) : undefined,
                },
              ]}
            />
          ) : (
            <p className="page__subtitle">
              {api.data
                ? t("automations.subtitle")
                : t("automations.loading")}
            </p>
          )}
        </div>
        <div className="page__actions">
          {operates ? (
            <Button
              label={t("automations.new")}
              variant="primary"
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => setDialog({ schedule: null })}
            />
          ) : null}
        </div>
      </header>

      <section className="section automation-section" aria-labelledby="automation-schedules" data-tour="schedules">
        <div className="section__head">
          <h2 className="section__title" id="automation-schedules">
            {t("automations.schedules.title")}
            {api.data ? <span className="section__count">{schedules.length}</span> : null}
          </h2>
        </div>

        {api.error && api.data ? (
          <div className="inline-banner inline-banner--error" role="status">
            <Icon name="warning" size={14} />
            <span className="error-sentence">
              {tRich("automations.error.refresh", { error: <ErrorText error={api.error} /> })}
            </span>
            <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
          </div>
        ) : null}

        {!api.data && api.loading ? (
          <div className="panel">
            <SkeletonRows rows={4} height={52} />
          </div>
        ) : null}

        {!api.data && api.error ? (
          <EmptyState
            title={t("automations.error.unavailable")}
            body={errorMessage(api.error)}
            action={
              <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
            }
          />
        ) : null}

        {api.data ? (
          schedules.length ? (
            <>
              <div className="schedule-grid">
                {schedules.map((schedule) => (
                  <ScheduleCard
                    key={schedule.id}
                    schedule={schedule}
                    lastTaskTitle={
                      schedule.last_task_id ? lastTaskTitles.get(schedule.last_task_id) : undefined
                    }
                    blockedTaskTitle={
                      schedule.blocked_by_task_id
                        ? lastTaskTitles.get(schedule.blocked_by_task_id)
                        : undefined
                    }
                    now={now}
                    highlight={highlightId === schedule.id}
                    busy={toggleBusy}
                    onRun={() => {
                      setRunError(null);
                      setRunTarget(schedule);
                    }}
                    onToggle={() => void toggle(schedule)}
                    onEdit={() => setDialog({ schedule })}
                    onDelete={() => {
                      setDeleteError(null);
                      setDeleteTarget(schedule);
                    }}
                  />
                ))}
              </div>
            </>
          ) : (
            <EmptyState
              title={t("automations.empty.title")}
              body={t("automations.empty.body")}
              action={
                (operates ? (
                  <Button
                    label={t("automations.new")}
                    size="sm"
                    onClick={() => setDialog({ schedule: null })}
                  />
                ) : null)
              }
            />
          )
        ) : null}
      </section>

      <TriggerSection
        pollMs={pollMs}
        now={now}
        highlightId={triggerHighlightId}
      />

      {dialog ? (
        <ScheduleDialog
          schedule={dialog.schedule}
          onClose={() => setDialog(null)}
          onSaved={() => {
            setDialog(null);
            api.refresh();
            notifySchedulesChanged();
          }}
        />
      ) : null}

      <ConfirmDialog
        open={runTarget !== null}
        title={
          runTarget
            ? t("automations.run.title", { name: runTarget.name })
            : t("automations.run.titleFallback")
        }
        description={t("automations.run.description")}
        confirmLabel={t("automations.card.runNow")}
        busyLabel={t("common.starting")}
        busy={runBusy}
        error={runError}
        onConfirm={() => void confirmRun()}
        onClose={() => {
          if (!runBusy) {
            setRunTarget(null);
            setRunError(null);
          }
        }}
      >
        {runTarget ? (
          <dl className="confirm-facts">
            <div>
              <dt>{t("automations.run.cadence")}</dt>
              <dd>
                {scheduleCadenceLabel(runTarget)}
                {scheduleZoneNote(runTarget) ? ` · ${scheduleZoneNote(runTarget)}` : ""}
              </dd>
            </div>
            <div>
              <dt>{t("automations.card.nextRun")}</dt>
              <dd>
                {runTarget.enabled
                  ? runTarget.next_run_at
                    ? `${formatCountdown(runTarget.next_run_at, now)} · ${formatRunTime(runTarget.next_run_at)}`
                    : t("format.countdown.due")
                  : t("automations.card.paused")}
              </dd>
            </div>
            <div>
              <dt>{t("automations.run.repo")}</dt>
              <dd className="mono">
                {runTarget.repo_path ? shortPath(runTarget.repo_path) : "—"}
              </dd>
            </div>
          </dl>
        ) : null}
      </ConfirmDialog>

      <ConfirmDialog
        open={deleteTarget !== null}
        title={
          deleteTarget
            ? t("automations.delete.title", { name: deleteTarget.name })
            : t("automations.delete.titleFallback")
        }
        description={t("automations.delete.description")}
        confirmLabel={t("automations.delete.confirm")}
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
