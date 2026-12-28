import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { TextArea } from "@astryxdesign/core/TextArea";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { CopyButton } from "../../components/CopyButton";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { Markdown } from "../../components/Markdown";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import type { StreamStatus } from "../../hooks/useEventStream";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { recommendations } from "../../lib/agentChat";
import {
  basisGaps,
  basisSources,
  basisSummary,
  missingEvidence,
  orderedSections,
  reportFileName,
  reportMarkdown,
  sectionMarkdown,
} from "../../lib/agentReports";
import {
  ApiError,
  deleteThreadReport,
  errorCode,
  getThread,
  getThreadReport,
  reviseThreadReport,
  startThreadReportJob,
  stopThreadReportJob,
  type AgentReportView,
  type NotesUsed,
  type ReportRevision,
  type ReportSectionKey,
  type ThreadAgent,
} from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { formatDateTime, formatNumber } from "../../lib/format";
import { threadHref } from "../../lib/modes";
import { Link, useNavigate } from "../../lib/router";
import { linkedProjects } from "../../lib/threadAgents";
import { InboxBack } from "./InboxBack";
import { notesUsedText } from "./AgentNotes";
import { choiceErrorText, RunNote } from "./ChatModel";
import { FailureText } from "./ChatTurn";
import { ThreadFilesProvider, FileSources, useFileInputs } from "./FileInputs";
import { FileRecommendationAction, ProposalProvider, ReportProposals } from "./ProposalDrafts";
import { agentOffText } from "./SharedAgent";
import { CitedMarkdown, UsedSources } from "./WorkSources";

/*
 * A private report of an Agent thread: a summary, the evidence,
 * tables, uncertainties and recommended actions, written by one isolated
 * turn from the conversation and its files and Work sources. Each section is
 * corrected by hand or refined by asking; every change is a new revision and
 * restoring one makes another. Copy and export are made here in the browser.
 * The report lives in its thread: no project, artifact list or Work issue
 * shows it, and one recommended action at a time goes to triage through the
 * thread's own File in Work drafts, carrying only its own brief.
 */

/** Polling while a job writes and the event stream is down. */
const JOB_FALLBACK_POLL_MS = 1500;

export function sectionTitle(key: ReportSectionKey): string {
  switch (key) {
    case "summary":
      return t("agentReport.section.summary");
    case "evidence":
      return t("agentReport.section.evidence");
    case "tables":
      return t("agentReport.section.tables");
    case "uncertainties":
      return t("agentReport.section.uncertainties");
    default:
      return t("agentReport.section.actions");
  }
}

function revisionKind(revision: ReportRevision): string {
  switch (revision.kind) {
    case "generated":
      return t("agentReport.kind.generated");
    case "refined":
      return t("agentReport.kind.refined", { section: sectionTitle(revision.section ?? "summary") });
    case "edited":
      return t("agentReport.kind.edited", { section: sectionTitle(revision.section ?? "summary") });
    default:
      return t("agentReport.kind.restored", { number: revision.restored_from ?? 0 });
  }
}

/** Why a job ended without a revision, in words that say what to do next. */
function JobFailure({ job, admin }: { job: NonNullable<AgentReportView["job"]>; admin: boolean }): ReactNode {
  const code = job.failure;
  switch (code) {
    case "unreadable":
      return t("agentReport.failure.unreadable");
    case "too_long":
      return t("agentReport.failure.tooLong");
    case "revisions_full":
      return t("agentReport.failure.revisionsFull");
    default:
      return <FailureText code={code} admin={admin} run={job.run} />;
  }
}

/** The answer to a change that came too late or was refused, as the person reads it. */
function changeError(error: unknown): string {
  switch (errorCode(error)) {
    case "report_stale":
      return t("agentReport.error.stale");
    case "report_busy":
      return t("agentReport.error.busy");
    case "revisions_full":
      return t("agentReport.error.revisionsFull");
    default:
      return choiceErrorText(error);
  }
}

function download(name: string, text: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: "text/markdown;charset=utf-8" }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = name;
  anchor.rel = "noopener";
  document.body.append(anchor);
  anchor.click();
  anchor.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function ReportPane({
  threadId,
  reportId,
  writable,
  admin,
  pollMs,
  streamStatus,
  onBack,
  agents,
  onAgent,
}: {
  threadId: string;
  reportId: string;
  writable: boolean;
  admin: boolean;
  pollMs: number;
  streamStatus: StreamStatus;
  /** To the inbox, on a narrow screen. */
  onBack: () => void;
  agents: readonly ThreadAgent[];
  /** Reports the thread's agent, "" for the built-in one. */
  onAgent: (id: string) => void;
}): ReactNode {
  const navigate = useNavigate();
  const live = streamStatus === "open";
  const refresh = useEventRefresh(
    (event) => event.type === "thread.updated" && (!event.thread_id || event.thread_id === threadId),
    60,
    250,
  );
  /** The revision on screen; null follows the latest. */
  const [viewing, setViewing] = useState<number | null>(null);
  const [pending, setPending] = useState(false);
  const report = useApi(
    (signal) => getThreadReport(threadId, reportId, viewing ?? undefined, signal),
    [threadId, reportId, viewing, refresh],
    { pollMs: pending && !live ? JOB_FALLBACK_POLL_MS : pollMs },
  );
  const thread = useApi((signal) => getThread(threadId, signal), [threadId, refresh]);
  const agentId = thread.data ? thread.data.agent_id ?? "" : undefined;
  const off = thread.data?.agent_off;
  useEffect(() => {
    if (agentId !== undefined && !off) onAgent(agentId);
  }, [agentId, off, onAgent]);
  const linked = useMemo(() => linkedProjects(agentId, agents), [agentId, agents]);
  const files = useFileInputs({ id: threadId, refresh, enabled: false, onStatus: () => undefined, onCreated: () => undefined });
  const missing = report.error instanceof ApiError && report.error.status === 404 && viewing === null;
  const view: AgentReportView | null = report.data && report.data.id === reportId ? report.data : null;
  const job = view?.job;
  useEffect(() => setPending(job?.state === "pending"), [job?.state]);

  // A report that is gone (deleted elsewhere, or with its thread) returns to the thread.
  useEffect(() => {
    if (!missing) return;
    navigate(threadHref(threadId), { replace: true });
    toast.info(t("agentReport.gone"));
  }, [missing, navigate, threadId]);
  // An old revision that does not exist (a stale link): back to the latest.
  useEffect(() => {
    if (viewing !== null && report.error instanceof ApiError && report.error.status === 404) setViewing(null);
  }, [viewing, report.error]);

  const archived = Boolean(thread.data?.archived);
  const canChange = writable && !archived && !off;
  const latest = view ? view.revisions : 0;
  const revision = view?.revision;
  const old = Boolean(revision && revision.number !== latest);
  const sections = useMemo(() => orderedSections(revision?.sections), [revision]);
  const sources = useMemo(() => basisSources(revision?.basis.work), [revision]);
  const attached = useMemo(() => new Set(files.context.files.map((file) => file.name)), [files.context.files]);
  const summary = useMemo(() => basisSummary(revision?.basis, attached), [revision, attached]);
  const title = view?.title || thread.data?.title || t("agentReport.untitled");
  const markdown = useMemo(() => reportMarkdown(title, sections, sectionTitle), [title, sections]);
  const actions = useMemo(
    () => recommendations(sections.find((section) => section.key === "actions")?.body ?? "").items,
    [sections],
  );
  const allText = useMemo(() => sections.map((section) => section.body).join("\n\n"), [sections]);

  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [editing, setEditing] = useState<ReportSectionKey | null>(null);
  const [editText, setEditText] = useState("");
  const [refining, setRefining] = useState<ReportSectionKey | null>(null);
  const [refineText, setRefineText] = useState("");
  const [historyOpen, setHistoryOpen] = useState(false);
  const [restoring, setRestoring] = useState<number | null>(null);
  const [deleting, setDeleting] = useState(false);
  const titleRef = useRef<HTMLHeadingElement>(null);

  // Focus returns to the control that opened a form once it closes.
  const focusLater = (id: string) => window.requestAnimationFrame(() => document.getElementById(id)?.focus());

  const apply = useCallback(
    (next: AgentReportView) => {
      report.setData(next);
      setViewing(null);
    },
    [report],
  );

  const run = async (work: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    try {
      await work();
    } catch (error) {
      setProblem(changeError(error));
      report.refresh();
    } finally {
      setBusy(false);
    }
  };

  const saveEdit = (key: ReportSectionKey) =>
    run(async () => {
      const next = await reviseThreadReport(threadId, reportId, { base: latest, section: key, body: editText });
      apply(next);
      setEditing(null);
      focusLater(`report-edit-${key}`);
    });
  const cancelEdit = (key: ReportSectionKey) => {
    setEditing(null);
    focusLater(`report-edit-${key}`);
  };
  const refine = (key: ReportSectionKey) =>
    run(async () => {
      const next = await startThreadReportJob(threadId, reportId, { kind: "refine", section: key, instruction: refineText.trim(), base: latest });
      apply(next);
      setRefining(null);
      setRefineText("");
      focusLater(`report-refine-${key}`);
    });
  const regenerate = () =>
    run(async () => apply(await startThreadReportJob(threadId, reportId, { kind: "generate", base: latest })));
  const retry = () => {
    if (job?.kind === "refine" && job.section) {
      const section = job.section;
      const instruction = job.instruction ?? "";
      return run(async () => apply(await startThreadReportJob(threadId, reportId, { kind: "refine", section, instruction, base: latest })));
    }
    return regenerate();
  };
  const stop = () => run(async () => apply(await stopThreadReportJob(threadId, reportId)));
  const restore = (number: number) =>
    run(async () => {
      apply(await reviseThreadReport(threadId, reportId, { base: latest, restore: number }));
      setRestoring(null);
      setHistoryOpen(false);
      toast.success(t("agentReport.restored", { number }));
      window.requestAnimationFrame(() => titleRef.current?.focus());
    });
  const remove = () =>
    run(async () => {
      await deleteThreadReport(threadId, reportId);
      setDeleting(false);
      navigate(threadHref(threadId));
      toast.info(t("agentReport.deleted"));
    });

  const editKeys = (key: ReportSectionKey) => (event: KeyboardEvent<HTMLFormElement>) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      cancelEdit(key);
    } else if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
      event.preventDefault();
      void saveEdit(key);
    }
  };
  const refineKeys = (key: ReportSectionKey) => (event: KeyboardEvent<HTMLFormElement>) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      setRefining(null);
      focusLater(`report-refine-${key}`);
    }
  };

  const jobBusy = job?.state === "pending";
  const locked = !canChange || jobBusy || old || busy;

  return (
    <section className="agent-pane agent-report" aria-labelledby="agent-report-title">
      <header className="agent-pane__head">
        <InboxBack thread={threadId} onBack={onBack} />
        <Link to={threadHref(threadId)} className="agent-report__back" aria-label={t("agentReport.back")} title={t("agentReport.back")}>
          <Icon name="arrow-left" size={15} />
        </Link>
        <div className="agent-report__heading">
          <h1 id="agent-report-title" className="agent-pane__title" ref={titleRef} tabIndex={-1}>
            {view ? title : report.loading ? t("common.loading") : t("agentReport.untitled")}
          </h1>
          <p className="agent-report__kicker">
            {t("agentReport.kicker", { thread: thread.data?.title ?? "" })}
          </p>
        </div>
        {view && revision ? (
          <span className="agent-pane__tools">
            <CopyButton value={markdown} label={t("agentReport.copyAll")} />
            <IconButton
              label={t("agentReport.export")}
              tooltip={t("agentReport.export")}
              variant="ghost"
              size="sm"
              icon={<Icon name="arrow-down" size={15} />}
              onClick={() => download(reportFileName(title, old ? revision.number : undefined), markdown)}
            />
            <IconButton
              label={t("agentReport.history")}
              tooltip={t("agentReport.history")}
              variant="ghost"
              size="sm"
              icon={<Icon name="clock" size={15} />}
              onClick={() => setHistoryOpen(true)}
            />
            {writable ? (
              <IconButton
                label={t("agentReport.delete")}
                tooltip={t("agentReport.delete")}
                variant="ghost"
                size="sm"
                icon={<Icon name="trash" size={15} />}
                onClick={() => setDeleting(true)}
              />
            ) : null}
          </span>
        ) : null}
      </header>
      <ThreadFilesProvider value={files.context}>
        <ProposalProvider threadId={threadId} linked={linked} messages={thread.data?.messages ?? []}>
          <div className="agent-report__scroll">
            <div className="agent-report__column">
              {report.error && !missing ? (
                <div className="agent-notice" data-tone="failed" role="alert">
                  <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
                  <p className="agent-notice__text"><ErrorText error={report.error} /></p>
                  <span className="agent-notice__actions">
                    <Button label={t("common.retry")} size="sm" variant="secondary" onClick={report.refresh} />
                  </span>
                </div>
              ) : null}
              {!view && report.loading ? <p className="agent-pane__loading" role="status">{t("common.loading")}</p> : null}
              {view ? (
                <>
                  <p className="agent-report__meta">
                    {revision ? (
                      <>
                        <span>{t("agentReport.revisionOf", { number: revision.number, count: latest })}</span>
                        <span>{revisionKind(revision)}</span>
                        <time dateTime={revision.created_at}>{formatDateTime(revision.created_at)}</time>
                        <RunNote run={revision.run} />
                      </>
                    ) : (
                      <span>{t("agentReport.noRevision")}</span>
                    )}
                    <span className="agent-report__private">
                      <Icon name="key" size={11} />
                      {t("agentReport.private")}
                    </span>
                  </p>
                  {old && revision ? (
                    <div className="agent-notice" role="status">
                      <p className="agent-notice__text">{t("agentReport.viewingOld", { number: revision.number, count: latest })}</p>
                      <span className="agent-notice__actions">
                        {canChange && !jobBusy ? (
                          <Button label={t("agentReport.restore")} size="sm" variant="secondary" onClick={() => setRestoring(revision.number)} />
                        ) : null}
                        <Button label={t("agentReport.showLatest")} size="sm" variant="ghost" onClick={() => setViewing(null)} />
                      </span>
                    </div>
                  ) : null}
                  {thread.data && off ? (
                    <p className="agent-notice" data-tone="stopped" role="status">{agentOffText(thread.data, off)}</p>
                  ) : archived ? <p className="agent-notice agent-notice--quiet">{t("agentReport.archived")}</p> : null}
                  {job ? (
                    <JobNotice
                      job={job}
                      admin={admin}
                      writable={canChange}
                      busy={busy}
                      onStop={stop}
                      onRetry={retry}
                    />
                  ) : null}
                  {problem ? (
                    <div className="agent-notice" data-tone="failed" role="alert">
                      <p className="agent-notice__text">{problem}</p>
                      <span className="agent-notice__actions">
                        <Button label={t("common.dismiss")} size="sm" variant="ghost" onClick={() => setProblem(null)} />
                      </span>
                    </div>
                  ) : null}
                  {!revision && jobBusy && job?.draft ? (
                    <section className="agent-report__draft" aria-label={t("agentReport.draft")}>
                      <Markdown content={job.draft} className="agent-msg__md" />
                    </section>
                  ) : null}
                  {!revision && !jobBusy && canChange ? (
                    <div className="agent-report__empty">
                      <p>{t("agentReport.emptyBody")}</p>
                      <Button label={t("agentReport.generate")} variant="primary" size="sm" isDisabled={busy} onClick={() => void regenerate()} />
                    </div>
                  ) : null}
                  {revision ? (
                    <>
                      <Basis summary={summary} sources={sources} notes={revision.basis.notes} missing={missingEvidence(sections).length} />
                      {sections.map((section) => {
                        const heading = sectionTitle(section.key);
                        const headingId = `report-section-${section.key}`;
                        const isEditing = editing === section.key;
                        const isRefining = refining === section.key;
                        const refiningNow = jobBusy && job?.kind === "refine" && job.section === section.key;
                        return (
                          <section
                            key={section.key}
                            className="agent-report__section"
                            aria-labelledby={headingId}
                            data-refining={refiningNow ? "true" : undefined}
                          >
                            <header className="agent-report__section-head">
                              <h2 id={headingId} className="agent-report__section-title">{heading}</h2>
                              <span className="agent-report__section-tools">
                                {section.body.trim() ? (
                                  <CopyButton value={sectionMarkdown(heading, section.body)} label={t("agentReport.copySection", { section: heading })} />
                                ) : null}
                                {canChange ? (
                                  <>
                                    <IconButton
                                      id={`report-edit-${section.key}`}
                                      label={t("agentReport.edit", { section: heading })}
                                      tooltip={t("agentReport.edit", { section: heading })}
                                      variant="ghost"
                                      size="sm"
                                      icon={<Icon name="edit" size={13} />}
                                      aria-expanded={isEditing}
                                      isDisabled={locked || isRefining}
                                      onClick={() => {
                                        setRefining(null);
                                        setEditText(section.body);
                                        setEditing(section.key);
                                      }}
                                    />
                                    <IconButton
                                      id={`report-refine-${section.key}`}
                                      label={t("agentReport.refine", { section: heading })}
                                      tooltip={t("agentReport.refine", { section: heading })}
                                      variant="ghost"
                                      size="sm"
                                      icon={<Icon name="sparkles" size={13} />}
                                      aria-expanded={isRefining}
                                      isDisabled={locked || isEditing}
                                      onClick={() => {
                                        setEditing(null);
                                        setRefining(section.key);
                                      }}
                                    />
                                  </>
                                ) : null}
                              </span>
                            </header>
                            {isEditing ? (
                              <form
                                className="agent-report__form"
                                onKeyDown={editKeys(section.key)}
                                onSubmit={(event) => {
                                  event.preventDefault();
                                  void saveEdit(section.key);
                                }}
                              >
                                <TextArea
                                  label={t("agentReport.editLabel", { section: heading })}
                                  description={t("agentReport.editHint")}
                                  rows={Math.min(18, Math.max(5, editText.split("\n").length + 1))}
                                  value={editText}
                                  onChange={setEditText}
                                  hasAutoFocus
                                  isDisabled={busy}
                                />
                                <span className="agent-report__form-actions">
                                  <Button type="submit" label={t("agentReport.save")} size="sm" variant="primary" isDisabled={busy} />
                                  <Button label={t("common.cancel")} size="sm" variant="ghost" onClick={() => cancelEdit(section.key)} />
                                </span>
                              </form>
                            ) : section.body.trim() ? (
                              <CitedMarkdown content={section.body} sources={sources} className="agent-msg__md agent-report__md" />
                            ) : (
                              <p className="agent-report__blank">{t("agentReport.blank")}</p>
                            )}
                            {isRefining ? (
                              <form
                                className="agent-report__form"
                                onKeyDown={refineKeys(section.key)}
                                onSubmit={(event) => {
                                  event.preventDefault();
                                  if (refineText.trim()) void refine(section.key);
                                }}
                              >
                                <TextInput
                                  label={t("agentReport.refineLabel", { section: heading })}
                                  description={t("agentReport.refineHint")}
                                  value={refineText}
                                  onChange={setRefineText}
                                  maxLength={4000}
                                  hasAutoFocus
                                  isDisabled={busy}
                                />
                                <span className="agent-report__form-actions">
                                  <Button type="submit" label={t("agentReport.refineSend")} size="sm" variant="primary" isDisabled={busy || !refineText.trim()} />
                                  <Button
                                    label={t("common.cancel")}
                                    size="sm"
                                    variant="ghost"
                                    onClick={() => {
                                      setRefining(null);
                                      focusLater(`report-refine-${section.key}`);
                                    }}
                                  />
                                </span>
                              </form>
                            ) : null}
                            {section.key === "actions" && actions.length && actions[0].title ? (
                              <div className="agent-report__picks">
                                <h3 className="agent-report__picks-title">{t("agentReport.picks")}</h3>
                                <p className="agent-report__picks-hint">{t("agentReport.picksHint")}</p>
                                <ul>
                                  {actions.map((action, index) => (
                                    <li key={`${index}:${action.title}`}>
                                      <span className="agent-report__pick-title">{action.title}</span>
                                      <FileRecommendationAction reportId={reportId} source={action} writable={canChange} />
                                    </li>
                                  ))}
                                </ul>
                                <ReportProposals reportId={reportId} writable={canChange} />
                              </div>
                            ) : null}
                          </section>
                        );
                      })}
                      <FileSources content={allText} />
                    </>
                  ) : null}
                </>
              ) : null}
            </div>
          </div>
        </ProposalProvider>
      </ThreadFilesProvider>
      {files.dialog}
      <HistoryDialog
        open={historyOpen}
        view={view}
        onClose={() => setHistoryOpen(false)}
        onView={(number) => {
          setHistoryOpen(false);
          setViewing(number === latest ? null : number);
          window.requestAnimationFrame(() => titleRef.current?.focus());
        }}
        onRestore={canChange && !jobBusy ? (number) => setRestoring(number) : undefined}
      />
      <ConfirmDialog
        open={restoring !== null}
        title={t("agentReport.restoreTitle", { number: restoring ?? 0 })}
        description={t("agentReport.restoreBody", { number: restoring ?? 0, next: latest + 1 })}
        confirmLabel={t("agentReport.restore")}
        busy={busy}
        error={restoring !== null ? problem : null}
        onConfirm={() => restoring !== null && void restore(restoring)}
        onClose={() => setRestoring(null)}
      />
      <ConfirmDialog
        open={deleting}
        title={t("agentReport.deleteTitle")}
        description={t("agentReport.deleteBody")}
        confirmLabel={t("agentReport.delete")}
        tone="danger"
        busy={busy}
        error={deleting ? problem : null}
        onConfirm={() => void remove()}
        onClose={() => setDeleting(false)}
      />
    </section>
  );
}

function JobNotice({
  job,
  admin,
  writable,
  busy,
  onStop,
  onRetry,
}: {
  job: NonNullable<AgentReportView["job"]>;
  admin: boolean;
  writable: boolean;
  busy: boolean;
  onStop: () => void;
  onRetry: () => void;
}): ReactNode {
  const section = job.section ? sectionTitle(job.section) : "";
  if (job.state === "pending") {
    return (
      <div className="agent-notice" role="status">
        <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
        <p className="agent-notice__text">
          {job.kind === "refine" ? t("agentReport.job.refining", { section }) : t("agentReport.job.writing")}
          <span className="agent-notice__meta"> · {t("agentReport.job.slot")}</span>
        </p>
        {writable ? (
          <span className="agent-notice__actions">
            <Button label={t("agentReport.job.stop")} size="sm" variant="secondary" isDisabled={busy} onClick={onStop} />
          </span>
        ) : null}
      </div>
    );
  }
  return (
    <div className="agent-notice" data-tone="failed" role="alert">
      <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
      <p className="agent-notice__text">
        {job.kind === "refine" ? t("agentReport.job.refineFailed", { section }) : t("agentReport.job.failed")}{" "}
        <JobFailure job={job} admin={admin} />
      </p>
      {writable ? (
        <span className="agent-notice__actions">
          <Button label={t("common.retry")} size="sm" variant="secondary" isDisabled={busy} onClick={onRetry} />
          <Button label={t("common.dismiss")} size="sm" variant="ghost" isDisabled={busy} onClick={onStop} />
        </span>
      ) : null}
    </div>
  );
}

/** What the revision was made from, and every source that is gone, cut or out of reach. */
function Basis({
  summary,
  sources,
  notes,
  missing,
}: {
  summary: ReturnType<typeof basisSummary>;
  sources: ReturnType<typeof basisSources>;
  /** Notes with the agent that it used. */
  notes?: NotesUsed;
  /** "Missing evidence:" lines in the report. */
  missing: number;
}): ReactNode {
  const gaps = basisGaps(summary) || missing > 0;
  const range = summary.from && summary.to
    ? t("agentReport.basis.range", { from: formatDateTime(summary.from), to: formatDateTime(summary.to) })
    : "";
  return (
    <section className="agent-report__basis" aria-labelledby="agent-report-basis" data-gaps={gaps ? "true" : undefined}>
      <h2 id="agent-report-basis" className="agent-report__basis-title">{t("agentReport.basis.title")}</h2>
      <ul className="agent-report__basis-list">
        <li>
          <Icon name="comment" size={12} />
          <span>
            {summary.turns
              ? t("agentReport.basis.turns", { count: summary.turns, number: formatNumber(summary.turns) })
              : t("agentReport.basis.scheduled")}
            {range ? ` · ${range}` : ""}
          </span>
        </li>
        {summary.omitted ? (
          <li data-gap="true">
            <Icon name="warning" size={12} />
            <span>{t("agentReport.basis.omitted", { count: summary.omitted, number: formatNumber(summary.omitted) })}</span>
          </li>
        ) : null}
        {missing ? (
          <li data-gap="true">
            <Icon name="warning" size={12} />
            <span>{t("agentReport.basis.missing", { count: missing, number: formatNumber(missing) })}</span>
          </li>
        ) : null}
        {summary.files.map((file) => (
          <li key={file.name} data-gap={!file.attached || file.truncated ? "true" : undefined}>
            <Icon name="file" size={12} />
            <span>
              {file.name}
              {file.included ? ` · ${file.included}` : ""}
              {file.truncated ? ` · ${t("agentReport.basis.fileCut")}` : ""}
              {!file.attached ? ` · ${t("agentReport.basis.fileGone")}` : ""}
            </span>
          </li>
        ))}
        {notes ? (
          <li>
            <Icon name="pin" size={12} />
            <span>{notesUsedText(notes)}</span>
          </li>
        ) : null}
        {summary.turns && !summary.files.length && !sources && !notes ? (
          <li>
            <Icon name="info" size={12} />
            <span>{t("agentReport.basis.conversationOnly")}</span>
          </li>
        ) : null}
      </ul>
      {sources ? <UsedSources sources={sources} /> : null}
    </section>
  );
}

function HistoryDialog({
  open,
  view,
  onClose,
  onView,
  onRestore,
}: {
  open: boolean;
  view: AgentReportView | null;
  onClose: () => void;
  onView: (number: number) => void;
  onRestore?: (number: number) => void;
}): ReactNode {
  if (!open || !view) return null;
  const latest = view.revisions;
  const shown = view.revision?.number;
  return (
    <Dialog open={open} onClose={onClose} title={t("agentReport.history")} description={t("agentReport.historyHint")} purpose="info" width={560}>
      <ol className="agent-report__history">
        {view.history.map((revision) => (
          <li key={revision.number} aria-current={revision.number === shown ? "true" : undefined}>
            <span className="agent-report__history-what">
              <strong>{t("agentReport.revisionNumber", { number: revision.number })}</strong>
              <span>{revisionKind(revision)}</span>
              <time dateTime={revision.created_at}>{formatDateTime(revision.created_at)}</time>
              <RunNote run={revision.run} />
              {revision.number === latest ? <span className="agent-report__latest">{t("agentReport.latest")}</span> : null}
            </span>
            <span className="agent-report__history-actions">
              <Button
                label={revision.number === shown ? t("agentReport.shown") : t("agentReport.view")}
                size="sm"
                variant="ghost"
                isDisabled={revision.number === shown}
                onClick={() => onView(revision.number)}
              />
              {onRestore && revision.number !== latest ? (
                <Button label={t("agentReport.restore")} size="sm" variant="secondary" onClick={() => onRestore(revision.number)} />
              ) : null}
            </span>
          </li>
        ))}
      </ol>
    </Dialog>
  );
}
