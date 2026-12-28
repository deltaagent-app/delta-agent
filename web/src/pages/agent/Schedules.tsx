import { useId, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { CalendarFields, MissedRunField, SchedulePreviewList, useSchedulePreview } from "../../components/ScheduleCalendar";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { reportHref } from "../../lib/agentReports";
import {
  AGENT_SCHEDULES_SECTION,
  draftInput,
  draftProblem,
  MAX_AGENT_SCHEDULE_TIMES,
  runSkipped,
  scheduleDraft,
  scheduleState,
  sourcesNote,
  type ScheduleDraft,
} from "../../lib/agentSchedules";
import {
  createAgentSchedule,
  deleteAgentSchedule,
  errorCode,
  errorMessage,
  listAgentSchedules,
  runAgentSchedule,
  updateAgentSchedule,
  type AgentSchedule,
  type ThreadSourcesView,
} from "../../lib/api";
import { formatRunTime, scheduleCadenceLabel, scheduleZoneNote } from "../../lib/format";
import { threadHref } from "../../lib/modes";
import { Link } from "../../lib/router";
import { canOperate, isAdmin, useViewer } from "../../lib/viewer";
import { FailureText } from "./ChatTurn";
import { usePersonZone } from "./WorkSources";

/*
 * Schedules of an Agent thread: a question its owner has asked
 * again on a calendar. The conversation's header opens the thread's own
 * (SchedulesDialog); Settings › Agent schedules lists those of every thread
 * (AgentScheduleSettings). A schedule creates no task.
 */

/** The answer to a refused change or run, as the person reads it. */
function scheduleError(error: unknown): string {
  switch (errorCode(error)) {
    case "reports_full":
      return t("agentReport.error.reportsFull");
    case "report_busy":
      return t("agentReport.error.busy");
    default:
      return errorMessage(error);
  }
}

/** A run is refused while the thread answers something else; the server's conflict names no cause. */
function runError(error: unknown): string {
  return errorCode(error) === "illegal_transition" ? t("agentSchedule.error.threadBusy") : scheduleError(error);
}

function StateLine({ schedule }: { schedule: AgentSchedule }): ReactNode {
  const state = scheduleState(schedule);
  switch (state) {
    case "running":
      return (
        <>
          <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
          {t("agentSchedule.state.running")}
        </>
      );
    case "stopped":
      return (
        <>
          <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
          {t("agentSchedule.state.stopped", { count: schedule.failures })}
        </>
      );
    case "paused":
      return (
        <>
          <span className="lamp" data-status="stopped" aria-hidden="true" />
          {t("agentSchedule.state.paused")}
        </>
      );
    case "archived":
      return (
        <>
          <span className="lamp" data-status="stopped" aria-hidden="true" />
          {t("agentSchedule.state.archived")}
        </>
      );
    default:
      return (
        <>
          <span className="lamp" data-status="queued" data-hollow="true" aria-hidden="true" />
          {t("agentSchedule.state.next", { time: formatRunTime(schedule.next_run_at) })}
        </>
      );
  }
}

/** What the newest run left: an answer, or why there is none. */
function LastRun({ schedule, admin, onOpen }: { schedule: AgentSchedule; admin: boolean; onOpen?: () => void }): ReactNode {
  const run = schedule.last_run;
  if (!run || run.state === "pending") return null;
  const time = formatRunTime(run.at);
  if (run.state === "failed") {
    return (
      <p className="agent-schedule__last" data-tone="failed">
        {runSkipped(run.failure) ? t("agentSchedule.last.skipped", { time }) : t("agentSchedule.last.failed", { time })}{" "}
        <FailureText code={run.failure} admin={admin} run={run.run} />
      </p>
    );
  }
  if (run.state === "cancelled") return <p className="agent-schedule__last">{t("agentSchedule.last.stopped", { time })}</p>;
  return (
    <p className="agent-schedule__last">
      {t("agentSchedule.last.answered", { time })}{" "}
      {run.report_id ? (
        <Link to={reportHref(schedule.thread_id, run.report_id)} onClick={onOpen}>{t("agentSchedule.openReport")}</Link>
      ) : null}
    </p>
  );
}

function ScheduleItem({
  schedule,
  showThread,
  editable,
  admin,
  readOnly,
  onEdit,
  onDelete,
  onChanged,
  onOpen,
}: {
  schedule: AgentSchedule;
  /** Name the thread, in a list across threads. */
  showThread: boolean;
  editable: boolean;
  admin: boolean;
  /** The thread's agent is not available: it can only be paused or deleted. */
  readOnly: boolean;
  onEdit: () => void;
  onDelete: () => void;
  onChanged: () => void;
  /** A link out of the list was followed. */
  onOpen?: () => void;
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const title = useId();
  const cadence = { kind: "calendar", interval_minutes: 0, times: schedule.times, weekdays: schedule.weekdays };
  const zone = scheduleZoneNote({ kind: "calendar", timezone: schedule.timezone });
  const state = scheduleState(schedule);

  const act = async (work: () => Promise<unknown>, wording: (error: unknown) => string, done?: string) => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    try {
      await work();
      if (done) toast.success(done);
      onChanged();
    } catch (error) {
      setProblem(wording(error));
    } finally {
      setBusy(false);
    }
  };
  const toggle = () =>
    void act(
      () => updateAgentSchedule(schedule.thread_id, schedule.id, { enabled: !schedule.enabled }),
      scheduleError,
      schedule.enabled ? t("agentSchedule.toast.paused") : t("agentSchedule.toast.resumed"),
    );
  const run = () =>
    void act(() => runAgentSchedule(schedule.thread_id, schedule.id), runError, t("agentSchedule.toast.running"));

  return (
    <li className="agent-schedule" data-off={schedule.enabled ? undefined : "true"} aria-labelledby={title}>
      <p className="agent-schedule__question" id={title}>{schedule.question}</p>
      <p className="agent-schedule__cadence">
        <span>{scheduleCadenceLabel(cadence)}{zone ? ` (${zone})` : ""}</span>
        <span>{schedule.output === "report" ? t("agentSchedule.output.report") : t("agentSchedule.output.reply")}</span>
        {schedule.notify ? (
          <span>{schedule.notify_text ? t("agentSchedule.notify.withAnswer") : t("agentSchedule.notify.on")}</span>
        ) : (
          <span>{t("agentSchedule.notify.off")}</span>
        )}
        {showThread ? (
          <Link to={threadHref(schedule.thread_id)} onClick={onOpen}>{schedule.thread_title}</Link>
        ) : null}
      </p>
      <p className="agent-schedule__state"><StateLine schedule={schedule} /></p>
      <LastRun schedule={schedule} admin={admin} onOpen={onOpen} />
      {problem ? <p className="agent-notice" data-tone="failed" role="alert">{problem}</p> : null}
      {editable ? (
        <div className="agent-schedule__actions">
          <Button
            label={schedule.enabled ? t("agentSchedule.pause") : t("agentSchedule.resume")}
            size="sm"
            variant="secondary"
            icon={<Icon name={schedule.enabled ? "pause" : "play"} size={13} />}
            isDisabled={busy || (readOnly && !schedule.enabled)}
            onClick={toggle}
          />
          <Button
            label={t("agentSchedule.runNow")}
            size="sm"
            variant="ghost"
            isDisabled={busy || readOnly || state === "running" || schedule.thread_archived === true}
            onClick={run}
          />
          <IconButton
            label={t("agentSchedule.edit")}
            tooltip={t("agentSchedule.edit")}
            size="sm"
            variant="ghost"
            icon={<Icon name="edit" size={14} />}
            isDisabled={readOnly}
            aria-haspopup="dialog"
            onClick={onEdit}
          />
          <IconButton
            label={t("agentSchedule.delete")}
            tooltip={t("agentSchedule.delete")}
            size="sm"
            variant="ghost"
            icon={<Icon name="trash" size={14} />}
            aria-haspopup="dialog"
            onClick={onDelete}
          />
        </div>
      ) : null}
    </li>
  );
}

/** The schedules with their controls, and the dialogs those open. */
function ScheduleList({
  schedules,
  showThread,
  editable,
  readOnly = false,
  sources,
  research = false,
  onChanged,
  onOpen,
}: {
  schedules: AgentSchedule[];
  showThread: boolean;
  editable: boolean;
  /** The thread's agent is not available; unknown in a list across threads. */
  readOnly?: boolean;
  /** The thread's Work sources; undefined in a list across threads. */
  sources?: ThreadSourcesView | null;
  /** The thread's web research switch. */
  research?: boolean;
  onChanged: () => void;
  onOpen?: () => void;
}): ReactNode {
  const admin = isAdmin(useViewer().accountRole);
  const [editing, setEditing] = useState<AgentSchedule | null>(null);
  const [deleting, setDeleting] = useState<AgentSchedule | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  const remove = async () => {
    if (!deleting || busy) return;
    setBusy(true);
    setProblem(null);
    try {
      await deleteAgentSchedule(deleting.thread_id, deleting.id);
      toast.success(t("agentSchedule.toast.deleted"));
      setDeleting(null);
      onChanged();
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <ul className="agent-schedule-list">
        {schedules.map((schedule) => (
          <ScheduleItem
            key={schedule.id}
            schedule={schedule}
            showThread={showThread}
            editable={editable}
            admin={admin}
            readOnly={readOnly}
            onEdit={() => setEditing(schedule)}
            onDelete={() => {
              setProblem(null);
              setDeleting(schedule);
            }}
            onChanged={onChanged}
            onOpen={onOpen}
          />
        ))}
      </ul>
      {editing ? (
        <ScheduleForm
          threadId={editing.thread_id}
          schedule={editing}
          sources={sources}
          research={research}
          onClose={() => setEditing(null)}
          onSaved={onChanged}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        title={t("agentSchedule.deleteTitle")}
        description={t("agentSchedule.deleteText")}
        confirmLabel={t("agentSchedule.delete")}
        tone="danger"
        busy={busy}
        error={problem}
        onConfirm={() => void remove()}
        onClose={() => setDeleting(null)}
      />
    </>
  );
}

/** What the runs will read, so a schedule without sources or with fixed days is no surprise. */
function runInputText(sources: ThreadSourcesView | null | undefined, research: boolean): string {
  if (sources === undefined) return t("agentSchedule.sources.general");
  return research ? `${sourcesText(sources)} ${t("agentSchedule.research")}` : sourcesText(sources);
}

function sourcesText(sources: ThreadSourcesView | null): string {
  switch (sourcesNote(sources ?? undefined)) {
    case "none":
      return t("agentSchedule.sources.none");
    case "fixed":
      return t("agentSchedule.sources.fixed");
    default:
      return t("agentSchedule.sources.moving", { count: sources?.projects.length ?? 0 });
  }
}

function draftProblemText(problem: ReturnType<typeof draftProblem>): string {
  switch (problem) {
    case "question":
      return t("agentSchedule.error.question");
    case "long":
      return t("agentSchedule.error.questionLong");
    default:
      return t("scheduleDialog.error.times");
  }
}

function ScheduleForm({
  threadId,
  schedule,
  sources,
  research,
  onClose,
  onSaved,
}: {
  threadId: string;
  /** null for a new one. */
  schedule: AgentSchedule | null;
  sources?: ThreadSourcesView | null;
  research: boolean;
  onClose: () => void;
  onSaved: () => void;
}): ReactNode {
  const formId = useId();
  const outputLabel = useId();
  const { zone } = usePersonZone();
  const [draft, setDraft] = useState<ScheduleDraft>(() => scheduleDraft(schedule, zone));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const change = (patch: Partial<ScheduleDraft>) => {
    setDraft((current) => ({ ...current, ...patch }));
    setError(null);
  };

  const input = draftInput(draft);
  const { preview, error: previewError } = useSchedulePreview(
    draftProblem({ ...draft, question: "?" })
      ? null
      : { kind: "calendar", times: input.times, weekdays: input.weekdays, timezone: input.timezone, missed_run: input.missed_run, count: 3 },
  );

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    const problem = draftProblem(draft);
    if (problem) {
      setError(draftProblemText(problem));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      if (schedule) await updateAgentSchedule(threadId, schedule.id, input);
      else await createAgentSchedule(threadId, input);
      toast.success(schedule ? t("agentSchedule.toast.saved") : t("agentSchedule.toast.created"));
      onSaved();
      onClose();
    } catch (failure) {
      setError(scheduleError(failure));
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={schedule ? t("agentSchedule.form.editTitle") : t("agentSchedule.form.newTitle")}
      description={runInputText(sources, research)}
      width={640}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : schedule ? t("common.save") : t("agentSchedule.form.create")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy}
          />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={5}>
          <TextArea
            label={t("agentSchedule.form.question")}
            isRequired
            hasAutoFocus
            rows={3}
            value={draft.question}
            onChange={(question) => change({ question })}
            placeholder={t("agentSchedule.form.questionPlaceholder")}
          />
          <div className="form-field">
            <span className="form-label" id={outputLabel}>{t("agentSchedule.form.output")}</span>
            <SegmentedControl
              label={t("agentSchedule.form.output")}
              aria-labelledby={outputLabel}
              size="sm"
              className="schedule-kind"
              value={draft.output}
              onChange={(value) => change({ output: value === "reply" ? "reply" : "report" })}
            >
              <SegmentedControlItem value="report" label={t("agentSchedule.output.report")} />
              <SegmentedControlItem value="reply" label={t("agentSchedule.output.reply")} />
            </SegmentedControl>
            <span className="form-hint">
              {draft.output === "report" ? t("agentSchedule.form.reportHint") : t("agentSchedule.form.replyHint")}
            </span>
          </div>
          <CalendarFields
            value={draft}
            onChange={({ times, weekdays, timezone }) => change({ times, weekdays, timezone })}
            maxTimes={MAX_AGENT_SCHEDULE_TIMES}
            serverZone={preview?.timezone}
          />
          <MissedRunField
            value={draft.missed_run}
            onChange={(missed_run) => change({ missed_run })}
            hint={draft.missed_run === "skip" ? t("agentSchedule.form.missedSkip") : t("agentSchedule.form.missedRunOnce")}
          />
          <SchedulePreviewList
            preview={preview}
            error={previewError}
            zone={preview?.timezone ?? draft.timezone.trim()}
            empty={t("scheduleDialog.preview.fillTimes")}
          />
          <CheckboxInput
            size="sm"
            label={t("agentSchedule.form.notify")}
            description={t("agentSchedule.form.notifyHint")}
            value={draft.notify}
            onChange={(notify) => change({ notify })}
            className="checkbox-row"
          />
          <CheckboxInput
            size="sm"
            label={t("agentSchedule.form.notifyText")}
            description={t("agentSchedule.form.notifyTextHint")}
            value={draft.notify && draft.notify_text}
            isDisabled={!draft.notify}
            onChange={(notify_text) => change({ notify_text })}
            className="checkbox-row"
          />
          {error ? <div className="form-error-banner" role="alert"><ErrorText message={error} /></div> : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/** One thread's schedules, from the conversation's header. */
export function SchedulesDialog({
  threadId,
  sources,
  research,
  open,
  onClose,
  editable,
  archived,
  readOnly,
}: {
  threadId: string;
  /** The thread's Work sources, null without any. */
  sources: ThreadSourcesView | null;
  research: boolean;
  open: boolean;
  onClose: () => void;
  editable: boolean;
  archived: boolean;
  /** The thread's agent is not available to the person. */
  readOnly: boolean;
}): ReactNode {
  const refresh = useEventRefresh((event) => event.type === "thread.updated" && event.thread_id === threadId, 120, 500);
  const list = useApi((signal) => listAgentSchedules(threadId, signal), [threadId, refresh, open], { enabled: open });
  const [creating, setCreating] = useState(false);
  const schedules = list.data?.schedules ?? [];
  return (
    <>
      <Dialog
        open={open}
        onClose={onClose}
        title={t("agentSchedule.title")}
        description={t("agentSchedule.lede")}
        purpose="info"
        width={600}
        footerNote={<Link to={`/settings#${AGENT_SCHEDULES_SECTION}`} onClick={onClose}>{t("agentSchedule.all")}</Link>}
        footer={
          editable ? (
            <Button
              label={t("agentSchedule.new")}
              variant="primary"
              isDisabled={archived || readOnly}
              aria-haspopup="dialog"
              onClick={() => setCreating(true)}
            />
          ) : undefined
        }
      >
        {list.error ? (
          <p className="agent-notice" data-tone="failed" role="alert"><ErrorText error={list.error} /></p>
        ) : null}
        {list.loading && !list.data ? <p className="agent-pane__loading" role="status">{t("common.loading")}</p> : null}
        {list.data && !schedules.length ? <p className="agent-report__none">{t("agentSchedule.empty")}</p> : null}
        {schedules.length ? (
          <ScheduleList
            schedules={schedules}
            showThread={false}
            editable={editable}
            readOnly={readOnly}
            sources={sources}
            research={research}
            onChanged={list.refresh}
            onOpen={onClose}
          />
        ) : null}
      </Dialog>
      {open && creating ? (
        <ScheduleForm
          threadId={threadId}
          schedule={null}
          sources={sources}
          research={research}
          onClose={() => setCreating(false)}
          onSaved={list.refresh}
        />
      ) : null}
    </>
  );
}

/** Settings › Agent schedules: every schedule of the signed-in person, across their threads. */
export function AgentScheduleSettings({
  heading,
}: {
  heading: (title: string, tag?: string) => ReactNode;
}): ReactNode {
  const { user, accountRole } = useViewer();
  const refresh = useEventRefresh((event) => event.type === "thread.updated");
  const list = useApi((signal) => listAgentSchedules(null, signal), [refresh, user?.id]);
  const schedules = list.data?.schedules ?? [];
  return (
    <section className="settings-panel" id={AGENT_SCHEDULES_SECTION} aria-labelledby={`settings-${AGENT_SCHEDULES_SECTION}`}>
      {heading(t("agentSchedule.settings.title"), user ? t("agentSchedule.settings.tag") : undefined)}
      <p className="settings-note">{t("agentSchedule.settings.lede")}</p>
      {list.error ? (
        <p className="agent-notice" data-tone="failed" role="alert"><ErrorText error={list.error} /></p>
      ) : null}
      {list.data && !schedules.length ? <p className="settings-note">{t("agentSchedule.settings.empty")}</p> : null}
      {schedules.length ? (
        <ScheduleList schedules={schedules} showThread editable={canOperate(accountRole)} onChanged={list.refresh} />
      ) : null}
    </section>
  );
}
