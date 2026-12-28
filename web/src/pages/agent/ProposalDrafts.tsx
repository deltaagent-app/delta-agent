import {
  createContext,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
  type Ref,
} from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { Dialog } from "../../components/Dialog";
import { Icon } from "../../components/Icon";
import { IssueLamp } from "../../components/IssueMarks";
import { Markdown } from "../../components/Markdown";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { t } from "../../i18n";
import { recommendations } from "../../lib/agentChat";
import {
  actionKey,
  MAX_BATCH,
  MAX_TITLE_CHARS,
  UNDO_MS,
  canSubmit,
  defaultDestination,
  draftDescription,
  draftProblem,
  draftTitle,
  duplicateQuery,
  editDraft,
  eligibleProjects,
  filedByText,
  filedForReply,
  filedIssueIds,
  filedState,
  filingPath,
  followsEvent,
  moveDestination,
  noDestinationReason,
  openFiling,
  pickDraft,
  reconcile,
  rekey,
  removeDraft,
  selectedDrafts,
  setDestination,
  splitDraft,
  textHash,
  toggleDraft,
  type DraftSource,
  type Filing,
  type FilingAnchor,
  type FilingFailure,
  type ProposalDraft,
} from "../../lib/agentProposals";
import {
  listIssues,
  listThreadProposals,
  type AgentMessage,
  type IssueRef,
  type IssueStatus,
  type Project,
  type ThreadProposalStatus,
} from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { issueHref, issueStatusLabel, parseLabels, PRIORITY_CHOICES, priorityLabel } from "../../lib/issues";
import { moduleOn } from "../../lib/modules";
import { useProject } from "../../lib/project";
import { roleInProject } from "../../lib/projectAccess";
import { Link } from "../../lib/router";
import { agentProjects, type LinkedProjects } from "../../lib/threadAgents";
import { useViewer } from "../../lib/viewer";
import {
  filingOf,
  holdFiling,
  newProposalKey,
  putFiling,
  rememberDestination,
  rememberedDestination,
  sendFiling,
  threadFilings,
  undoFiling,
  useFiledTick,
  useFilings,
} from "./proposalStore";

/*
 * Filing what an Agent reply recommends into Work, and following it back.
 * A reply's "File in Work" opens drafts prefilled from its text (no model
 * call). One selected draft files straight into triage of the chosen
 * project after an undo window; two or more open an editable preview. The
 * thread then shows each filed issue as it is now in Work. Triage itself
 * (accept, dismiss, start) stays in Work.
 */

const OPEN_STATUSES: IssueStatus[] = ["triage", "deferred", "backlog", "todo", "in_progress", "in_review"];
const REFUSALS = new Set(["project_forbidden", "role_forbidden", "module_off", "project_archived"]);

interface ProposalContextValue {
  threadId: string;
  /** The projects the thread's agent may file into. */
  linked: LinkedProjects;
  statuses: ThreadProposalStatus[];
  /** The issue each text was already filed as, by textHash. */
  filedTexts: ReadonlyMap<string, ThreadProposalStatus>;
  /** Every reply seq in the thread, to tell this client's keys from others'. */
  replies: ReadonlySet<number>;
  refresh: () => void;
}

const ProposalContext = createContext<ProposalContextValue | null>(null);

/**
 * Reads what the thread filed, as it is now: on open, when the tab comes
 * back into view, after a reconnect (resync), on events about the issues
 * it filed and after each submission.
 */
export function ProposalProvider({
  threadId,
  messages,
  linked,
  children,
}: {
  threadId: string;
  linked: LinkedProjects;
  messages: readonly AgentMessage[];
  children: ReactNode;
}): ReactNode {
  const userId = useViewer().user?.id;
  useFilings(userId);
  const filedTick = useFiledTick();
  const filedIssues = useRef<ReadonlySet<string>>(new Set());
  const events = useEventRefresh((event) => followsEvent(event, threadId, filedIssues.current));
  const [visible, setVisible] = useState(0);
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") setVisible((value) => value + 1);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);
  const list = useApi((signal) => listThreadProposals(threadId, signal), [threadId, events, filedTick, visible]);
  const statuses = list.data?.proposals;
  const issueIds = useMemo(() => filedIssueIds(statuses ?? []), [statuses]);
  useEffect(() => {
    filedIssues.current = issueIds;
  }, [issueIds]);

  // A draft whose key the list shows was filed (an answer lost on the way):
  // it leaves the drafts rather than being offered again.
  useEffect(() => {
    if (!statuses) return;
    for (const filing of threadFilings(threadId)) {
      const next = reconcile(filing, statuses);
      if (next !== filing) putFiling(threadId, filing.reply, next);
    }
  }, [statuses, threadId]);

  const replies = useMemo(
    () => new Set(messages.filter((message) => message.role === "assistant").map((message) => message.seq)),
    [messages],
  );
  const { refresh } = list;
  const value = useMemo(
    () => ({ threadId, linked, statuses: statuses ?? [], filedTexts: filedByText(statuses ?? []), replies, refresh }),
    [threadId, linked, statuses, replies, refresh],
  );
  return <ProposalContext.Provider value={value}>{children}</ProposalContext.Provider>;
}

/** The issue the thread already filed with exactly this title and text, if any. */
function useAlreadyFiled(source: DraftSource | undefined): ThreadProposalStatus | undefined {
  const filedTexts = useContext(ProposalContext)?.filedTexts;
  return useMemo(() => (source && filedTexts?.size ? filedTexts.get(textHash(source)) : undefined), [filedTexts, source]);
}

const NO_PROJECTS: LinkedProjects = [];

/** The projects this person may file into from this thread, and why there are none. */
function useDestinations(): { eligible: Project[]; reason: ReturnType<typeof noDestinationReason> | "not_linked"; byId: Map<string, Project> } {
  const viewer = useViewer();
  const { projects: all } = useProject();
  const linked = useContext(ProposalContext)?.linked ?? NO_PROJECTS;
  return useMemo(() => {
    const projects = agentProjects(all, linked);
    const roleIn = (id: string) => roleInProject(viewer.user, viewer.accountRole, id);
    const issuesOn = (project: Project) => moduleOn(project, "issues");
    const reason = noDestinationReason(projects, roleIn, issuesOn);
    return {
      eligible: eligibleProjects(projects, roleIn, issuesOn),
      reason: reason === "no_projects" && linked !== "all" ? "not_linked" : reason,
      byId: new Map(all.map((project) => [project.id, project])),
    };
  }, [all, linked, viewer.user, viewer.accountRole]);
}

function panelId(reply: FilingAnchor): string {
  return `agent-file-${reply}`;
}

/** The reply action that opens its drafts. */
export function FileReplyAction({ reply, writable }: { reply: AgentMessage; writable: boolean }): ReactNode {
  const context = useContext(ProposalContext);
  const userId = useViewer().user?.id;
  useFilings(userId);
  const { eligible } = useDestinations();
  const filedTexts = context?.filedTexts;
  const allFiled = useMemo(() => {
    if (!filedTexts?.size) return false;
    const { items } = recommendations(reply.content);
    return items.length > 0 && items.every((item) => filedTexts.has(textHash(item)));
  }, [filedTexts, reply.content]);
  if (!context || !writable || !reply.content.trim() || (reply.state && reply.state !== "completed")) return null;
  const { threadId } = context;
  const open = Boolean(filingOf(threadId, reply.seq));
  const label = allFiled ? t("agentFile.again") : t("agentFile.open");
  return (
    <IconButton
      label={label}
      tooltip={label}
      variant="ghost"
      size="sm"
      icon={<Icon name="issues" size={13} />}
      aria-expanded={open}
      aria-controls={open ? panelId(reply.seq) : undefined}
      onClick={() => {
        if (!filingOf(threadId, reply.seq)) {
          const { items } = recommendations(reply.content);
          putFiling(
            threadId,
            reply.seq,
            openFiling(
              reply.seq,
              items,
              defaultDestination(eligible, rememberedDestination(userId)),
              () => newProposalKey(reply.seq),
            ),
          );
        }
        window.requestAnimationFrame(() => document.getElementById(`${panelId(reply.seq)}-title`)?.focus());
      }}
    />
  );
}

/**
 * A report's "File in Work" on one recommended action: that action becomes
 * the report's only selected draft, so the issue carries its brief alone.
 * One the thread already filed names its issue and offers "File again".
 */
export function FileRecommendationAction({
  reportId,
  source,
  writable,
}: {
  reportId: string;
  source: DraftSource;
  writable: boolean;
}): ReactNode {
  const context = useContext(ProposalContext);
  const userId = useViewer().user?.id;
  useFilings(userId);
  const { eligible } = useDestinations();
  const already = useAlreadyFiled(source);
  if (!context || !source.title) return null;
  const mark = already ? <AlreadyFiled status={already} /> : null;
  if (!writable) return mark;
  const { threadId } = context;
  const filing = filingOf(threadId, reportId);
  const picked = filing?.drafts.some((draft) => draft.selected && draft.title === source.title && draft.context === source.context);
  const button = (
    <Button
      label={already ? t("agentFile.again") : t("agentReport.fileAction")}
      size="sm"
      variant="ghost"
      icon={<Icon name="issues" size={13} />}
      aria-pressed={Boolean(picked)}
      aria-controls={filing ? panelId(reportId) : undefined}
      isDisabled={filing ? filing.phase !== "idle" : false}
      onClick={() => {
        const makeKey = () => newProposalKey(reportId);
        const current = filingOf(threadId, reportId);
        putFiling(
          threadId,
          reportId,
          current
            ? pickDraft(current, source, makeKey)
            : openFiling(reportId, [source], defaultDestination(eligible, rememberedDestination(userId)), makeKey),
        );
        window.requestAnimationFrame(() => document.getElementById(`${panelId(reportId)}-title`)?.focus());
      }}
    />
  );
  return (
    <>
      {mark}
      {button}
    </>
  );
}

/** Under a reply: what it filed, as it is now, and its open drafts. */
export function ReplyProposals({ reply, writable }: { reply: AgentMessage; writable: boolean }): ReactNode {
  return <AnchorProposals anchor={reply.seq} writable={writable} />;
}

/** Under a report's recommended actions: what they filed, as it is now, and the open draft. */
export function ReportProposals({ reportId, writable }: { reportId: string; writable: boolean }): ReactNode {
  return <AnchorProposals anchor={reportId} writable={writable} />;
}

function AnchorProposals({ anchor, writable }: { anchor: FilingAnchor; writable: boolean }): ReactNode {
  const context = useContext(ProposalContext);
  const userId = useViewer().user?.id;
  useFilings(userId);
  const filing = context ? filingOf(context.threadId, anchor) : undefined;
  const filed = useMemo(
    () => (context ? filedForReply(context.statuses, filing?.filed ?? {}, anchor) : []),
    [context, filing?.filed, anchor],
  );
  // Focus follows the work: once a submission settles (the button that
  // started it is gone), to what was filed, else back to the drafts.
  const filedRef = useRef<HTMLHeadingElement>(null);
  const phase = filing?.phase ?? null;
  const previous = useRef(phase);
  useEffect(() => {
    const was = previous.current;
    previous.current = phase;
    if (was !== "sending" || phase === "sending") return;
    const active = document.activeElement;
    if (active && active !== document.body) return;
    const target = filedRef.current ?? document.getElementById(`${panelId(anchor)}-title`);
    target?.focus();
  }, [phase, anchor]);
  if (!context) return null;
  return (
    <>
      {filed.length ? <FiledList statuses={filed} headingRef={filedRef} /> : null}
      {filing?.drafts.length && writable ? <DraftPanel threadId={context.threadId} filing={filing} /> : null}
    </>
  );
}

/**
 * Filed items no reply on screen claims: filed by another client, or from a
 * reply or report since removed. A report that still exists lists its own.
 */
export function ThreadFiled(): ReactNode {
  const context = useContext(ProposalContext);
  const filed = useMemo(
    () => (context ? filedForReply(context.statuses, {}, null, context.replies) : []),
    [context],
  );
  if (!filed.length) return null;
  return <FiledList statuses={filed} />;
}

/* ── Following back ───────────────────────────────────────────────────── */

/** Where an issue the thread's agent made stands in Work, once the thread's list has it. */
export function useActionIssue(actionId: string): { issue?: IssueRef; state: string } | undefined {
  const statuses = useContext(ProposalContext)?.statuses;
  const status = statuses?.find((candidate) => candidate.key === actionKey(actionId));
  return status && { issue: status.issue, state: stateLabel(status) };
}

function stateLabel(status: ThreadProposalStatus): string {
  const state = filedState(status);
  switch (state) {
    case "triage":
      return t("agentFile.state.triage");
    case "accepted":
      return t("agentFile.state.accepted", { status: issueStatusLabel(status.issue!.status) });
    case "dismissed":
      return t("agentFile.state.dismissed");
    case "deleted":
      return t("agentFile.state.deleted");
    case "no_access":
      return t("agentFile.state.noAccess");
    default:
      return issueStatusLabel(status.issue!.status);
  }
}

/** On a recommendation the thread already filed: the issue it became and where that stands. */
function AlreadyFiled({ status }: { status: ThreadProposalStatus }): ReactNode {
  if (!status.issue || !status.project) return null;
  return (
    <span className="agent-already">
      <span className="agent-filed__state">{t("agentFile.already")}</span>
      <WorkIssueLink projectId={status.project.id} issue={status.issue} className="agent-filed__link">
        <IssueLamp status={status.issue.status} />
        <span className="agent-filed__id">{status.issue.identifier}</span>
        <span className="agent-filed__state">{stateLabel(status)}</span>
      </WorkIssueLink>
    </span>
  );
}

function FiledList({
  statuses,
  headingRef,
}: {
  statuses: ThreadProposalStatus[];
  headingRef?: Ref<HTMLHeadingElement>;
}): ReactNode {
  const { byId } = useDestinations();
  const headingId = useId();
  return (
    <section className="agent-filed" aria-labelledby={headingId}>
      <h3 className="agent-filed__title" id={headingId} ref={headingRef} tabIndex={-1}>
        {t("agentFile.filed.title", { count: statuses.length })}
      </h3>
      <ul className="agent-filed__list">
        {statuses.map((status) => {
          const state = filedState(status);
          const projectName = status.project?.name || (status.project ? byId.get(status.project.id)?.name : "") || "";
          return (
            <li key={status.key} className="agent-filed__item" data-state={state}>
              {status.issue ? (
                <IssueLamp status={status.issue.status} />
              ) : (
                <span className="lamp" data-status="stopped" aria-hidden="true" />
              )}
              <span className="agent-filed__main">
                {status.issue && status.project ? (
                  <WorkIssueLink projectId={status.project.id} issue={status.issue} className="agent-filed__link">
                    <span className="agent-filed__id">{status.issue.identifier}</span>
                    <span className="agent-filed__name">{status.issue.title}</span>
                  </WorkIssueLink>
                ) : (
                  <span className="agent-filed__name agent-filed__name--gone">
                    {state === "no_access" ? t("agentFile.filed.hidden") : t("agentFile.filed.deletedName")}
                  </span>
                )}
              </span>
              <span className="agent-filed__state">
                {projectName ? t("agentFile.filed.where", { state: stateLabel(status), project: projectName }) : stateLabel(status)}
              </span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/**
 * A link that opens an issue in Work in its own project: the project is
 * selected first, as cross-project navigation does, and the link names the
 * issue by its id, never its identifier, whose prefix another project may
 * share. An archived project cannot be opened in Work, so its issue is text
 * that says so. Coming back to Agent restores the thread and its drafts.
 */
export function WorkIssueLink({
  projectId,
  issue,
  className,
  children,
}: {
  projectId: string;
  issue: Pick<IssueRef, "id" | "identifier" | "title">;
  className?: string;
  children: ReactNode;
}): ReactNode {
  const { select, activeProjects } = useProject();
  if (!activeProjects.some((project) => project.id === projectId)) {
    return (
      <span className={className} data-archived="true" title={t("agentFile.archivedIssue")}>
        {children}
      </span>
    );
  }
  const onClick = (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    select(projectId);
  };
  return (
    <Link to={issueHref({ id: issue.id, identifier: "" })} className={className} onClick={onClick} title={t("agentFile.openInWork")}>
      {children}
    </Link>
  );
}

/* ── Drafts ───────────────────────────────────────────────────────────── */

function failureText(failure: FilingFailure, project: string): string {
  switch (failure.code) {
    case "project_forbidden":
      return t("agentFile.error.projectForbidden", { project });
    case "role_forbidden":
      return t("agentFile.error.roleForbidden", { project });
    case "module_off":
      return t("agentFile.error.moduleOff", { project });
    case "project_archived":
      return t("agentFile.error.projectArchived", { project });
    case "offline":
      return t("agentFile.error.offline");
    case "not_found":
      return t("agentFile.error.notFound");
    case "proposal_changed":
      return t("agentFile.error.proposalChanged");
    case "issue_deleted":
      return t("agentFile.error.issueDeleted");
    default:
      return failure.message ? t("agentFile.error.other", { message: failure.message }) : t("agentFile.error.unknown");
  }
}

function useCountdown(until: number | undefined): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!until) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 250);
    return () => window.clearInterval(timer);
  }, [until]);
  return until ? Math.max(0, Math.ceil((until - now) / 1000)) : 0;
}

/** Under a choice: the issue it was already filed as, and its "Done when:". */
function choiceHint(draft: ProposalDraft, filedTexts?: ReadonlyMap<string, ThreadProposalStatus>): string | undefined {
  const already = filedTexts?.size ? filedTexts.get(textHash(draft)) : undefined;
  const parts: string[] = [];
  if (already?.issue) {
    parts.push(t("agentFile.alreadyShort", { identifier: already.issue.identifier, state: stateLabel(already) }));
  }
  if (draft.doneWhen) parts.push(t("agentFile.doneWhenShort", { text: draft.doneWhen }));
  return parts.join(" ") || undefined;
}

function DraftPanel({ threadId, filing }: { threadId: string; filing: Filing }): ReactNode {
  const userId = useViewer().user?.id;
  const { eligible, reason, byId } = useDestinations();
  const filedTexts = useContext(ProposalContext)?.filedTexts;
  const [reviewing, setReviewing] = useState(false);
  const undoRef = useRef<HTMLDivElement>(null);
  const fileRef = useRef<HTMLDivElement>(null);
  const reply = filing.reply;
  const update = (next: Filing) => putFiling(threadId, reply, next);
  const project = byId.get(filing.projectId);
  const projectName = project?.name ?? "";
  // A refusal names the project that refused, which the picker may have left.
  const refusedName = filing.error
    ? byId.get(filing.error.projectId ?? filing.projectId)?.name || t("agentFile.error.thatProject")
    : "";
  const selected = selectedDrafts(filing);
  const path = filingPath(filing);
  const busy = filing.phase !== "idle";
  const seconds = useCountdown(filing.phase === "holding" ? filing.holdUntil : undefined);

  // The chosen project stopped being eligible (role, Issues, archive): offer the first that is.
  const stale = filing.phase === "idle" && !eligible.some((candidate) => candidate.id === filing.projectId);
  useEffect(() => {
    if (!stale) return;
    const next = defaultDestination(eligible, rememberedDestination(userId));
    if (next !== filing.projectId) putFiling(threadId, reply, moveDestination(filing, next));
  }, [stale, eligible, userId, filing, threadId, reply]);

  useEffect(() => {
    if (filing.phase === "holding") undoRef.current?.querySelector("button")?.focus();
  }, [filing.phase]);

  // A refusal about the project means the list here is out of date: read it
  // again, so the picker stops offering a project that cannot take issues.
  const { reload } = useProject();
  const refusal = filing.error?.code;
  useEffect(() => {
    if (refusal && REFUSALS.has(refusal)) void reload().catch(() => undefined);
  }, [refusal, reload]);

  const discard = () => {
    undoFiling(threadId, reply);
    putFiling(threadId, reply, null);
  };
  const choose = (projectId: string) => {
    update(setDestination(filing, projectId));
    rememberDestination(userId, projectId);
  };
  const single = path === "single" ? selected[0] : undefined;
  const already = useAlreadyFiled(single);
  const titleId = `${panelId(reply)}-title`;

  return (
    <section className="agent-file" id={panelId(reply)} aria-labelledby={titleId}>
      <header className="agent-file__head">
        <h3 className="agent-file__title" id={titleId} tabIndex={-1}>
          {t("agentFile.title")}
        </h3>
        <IconButton
          label={t("agentFile.discard")}
          tooltip={t("agentFile.discard")}
          variant="ghost"
          size="sm"
          icon={<Icon name="close" size={13} />}
          isDisabled={filing.phase === "sending"}
          onClick={discard}
        />
      </header>

      {!eligible.length ? (
        <p className="agent-file__none" role="status">
          {reason === "issues_off"
            ? t("agentFile.none.issuesOff")
            : reason === "no_role"
              ? t("agentFile.none.noRole")
              : reason === "not_linked"
                ? t("agentFile.none.notLinked")
                : t("agentFile.none.noProjects")}
        </p>
      ) : (
        <>
          <Selector
            label={t("agentFile.project")}
            description={t("agentFile.project.hint")}
            size="sm"
            value={filing.projectId}
            isDisabled={busy}
            onChange={choose}
            options={eligible.map((candidate) => ({ value: candidate.id, label: candidate.name }))}
          />

          {filing.drafts.length > 1 || !filing.drafts[0]?.selected ? (
            <fieldset className="agent-file__choices" disabled={busy}>
              <legend className="agent-file__legend">{t("agentFile.choose", { count: filing.drafts.length })}</legend>
              {filing.drafts.map((draft) => (
                <CheckboxInput
                  key={draft.key}
                  size="sm"
                  label={draftTitle(draft) || t("agentFile.untitled")}
                  description={choiceHint(draft, filedTexts)}
                  value={draft.selected}
                  isDisabled={busy}
                  onChange={(checked) => update(toggleDraft(filing, draft.key, checked))}
                  className="checkbox-row agent-file__choice"
                />
              ))}
            </fieldset>
          ) : null}

          {single ? (
            <>
              <SharedPreview draft={single} project={projectName} />
              {already ? <AlreadyFiled status={already} /> : null}
              <Duplicates projectId={filing.projectId} title={single.title} exceptId={already?.issue?.id} />
            </>
          ) : null}

          {filing.error ? (
            <div className="agent-notice" data-tone="failed" role="alert">
              <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
              <p className="agent-notice__text">{failureText(filing.error, refusedName)}</p>
            </div>
          ) : null}
          {path !== "batch"
            ? filing.drafts
                .filter((draft) => filing.failures[draft.key])
                .map((draft) => (
                  <ItemFailure
                    key={draft.key}
                    draft={draft}
                    failure={filing.failures[draft.key]}
                    project={projectName}
                    onRefile={() => update(rekey(filing, draft.key, newProposalKey(reply)))}
                  />
                ))
            : null}

          <div className="agent-file__actions">
            {filing.phase === "holding" ? (
              <div className="agent-file__hold" ref={undoRef} role="status" aria-live="polite">
                <span className="agent-file__hold-text">
                  {t("agentFile.holding", { project: projectName, seconds })}
                </span>
                <Button label={t("agentFile.undo")} size="sm" variant="secondary" onClick={() => {
                  undoFiling(threadId, reply);
                  window.requestAnimationFrame(() => fileRef.current?.querySelector("button")?.focus());
                }} />
              </div>
            ) : filing.phase === "sending" ? (
              <span className="agent-file__hold-text" role="status">{t("agentFile.sending", { project: projectName })}</span>
            ) : path === "batch" ? (
              <div ref={fileRef} className="agent-file__buttons">
                <Button
                  label={t("agentFile.review", { count: selected.length })}
                  size="sm"
                  variant="primary"
                  isDisabled={!filing.projectId || selected.length > MAX_BATCH}
                  onClick={() => setReviewing(true)}
                />
                {selected.length > MAX_BATCH ? (
                  <span className="agent-file__hint">{t("agentFile.tooMany", { max: MAX_BATCH })}</span>
                ) : null}
              </div>
            ) : (
              <div ref={fileRef} className="agent-file__buttons">
                <Button
                  label={filing.error || Object.keys(filing.failures).length ? t("common.tryAgain") : already ? t("agentFile.again") : t("agentFile.file")}
                  size="sm"
                  variant="primary"
                  isDisabled={!canSubmit(filing)}
                  onClick={() => holdFiling(threadId, reply)}
                />
                {path === "single" ? (
                  <Button label={t("agentFile.edit")} size="sm" variant="ghost" onClick={() => setReviewing(true)} />
                ) : (
                  <span className="agent-file__hint">{t("agentFile.pick")}</span>
                )}
              </div>
            )}
          </div>
          {filing.phase === "holding" ? (
            <p className="agent-file__hint">{t("agentFile.undoHint", { seconds: Math.round(UNDO_MS / 1000) })}</p>
          ) : null}
        </>
      )}
      {reviewing ? (
        <PreviewDialog
          threadId={threadId}
          filing={filing}
          eligible={eligible}
          projectName={projectName}
          refusedName={refusedName}
          onChoose={choose}
          onClose={() => {
            setReviewing(false);
            window.requestAnimationFrame(() => document.getElementById(titleId)?.focus());
          }}
        />
      ) : null}
    </section>
  );
}

function ItemFailure({
  draft,
  failure,
  project,
  onRefile,
}: {
  draft: ProposalDraft;
  failure: FilingFailure;
  project: string;
  onRefile: () => void;
}): ReactNode {
  return (
    <div className="agent-notice" data-tone="failed" role="alert">
      <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
      <p className="agent-notice__text">
        <strong>{draftTitle(draft)}</strong> {failureText(failure, project)}
      </p>
      {failure.code === "issue_deleted" ? (
        <span className="agent-notice__actions">
          <Button label={t("agentFile.refile")} size="sm" variant="secondary" onClick={onRefile} />
        </span>
      ) : null}
    </div>
  );
}

/** Exactly what goes to the project: the title and the description, nothing else. */
function SharedPreview({ draft, project }: { draft: ProposalDraft; project: string }): ReactNode {
  const description = draftDescription(draft);
  return (
    <div className="agent-file__shared">
      <p className="agent-file__shared-lead">
        {project ? t("agentFile.shared", { project }) : t("agentFile.sharedNoProject")}
      </p>
      <div className="agent-file__shared-body">
        <p className="agent-file__shared-title">{draftTitle(draft) || t("agentFile.untitled")}</p>
        {description ? <Markdown content={description} className="agent-file__shared-text" /> : null}
      </div>
      {draftProblem(draft) === "title_long" ? (
        <p className="agent-file__hint" role="alert">{t("agentFile.titleLong", { max: MAX_TITLE_CHARS })}</p>
      ) : null}
    </div>
  );
}

/** Open issues in the project that may already cover a draft, by its title's words; exceptId is already named. */
function Duplicates({ projectId, title, exceptId }: { projectId: string; title: string; exceptId?: string }): ReactNode {
  const [query, setQuery] = useState(() => duplicateQuery(title));
  useEffect(() => {
    const timer = window.setTimeout(() => setQuery(duplicateQuery(title)), 400);
    return () => window.clearTimeout(timer);
  }, [title]);
  const found = useApi(
    (signal) => listIssues({ project_id: projectId, q: query, status: OPEN_STATUSES }, signal),
    [projectId, query],
    { enabled: Boolean(projectId && query) },
  );
  const issues = projectId && query ? found.data?.issues.filter((issue) => issue.id !== exceptId).slice(0, 3) ?? [] : [];
  if (!issues.length) return null;
  return (
    <div className="agent-file__dupes">
      <p className="agent-file__dupes-lead">{t("agentFile.duplicates", { count: issues.length })}</p>
      <ul className="agent-file__dupes-list">
        {issues.map((issue) => (
          <li key={issue.id}>
            <WorkIssueLink projectId={projectId} issue={issue} className="agent-file__dupe">
              <IssueLamp status={issue.status} />
              <span className="agent-filed__id">{issue.identifier}</span>
              <span className="agent-filed__name">{issue.title}</span>
              <span className="agent-filed__state">{issueStatusLabel(issue.status)}</span>
            </WorkIssueLink>
          </li>
        ))}
      </ul>
    </div>
  );
}

/* ── Preview (two or more, or a single draft to edit) ─────────────────── */

function PreviewDialog({
  threadId,
  filing,
  eligible,
  projectName,
  refusedName,
  onChoose,
  onClose,
}: {
  threadId: string;
  filing: Filing;
  eligible: Project[];
  projectName: string;
  refusedName: string;
  onChoose: (projectId: string) => void;
  onClose: () => void;
}): ReactNode {
  const reply = filing.reply;
  const update = (next: Filing) => putFiling(threadId, reply, next);
  const selected = selectedDrafts(filing);
  const sending = filing.phase === "sending";
  const failed = selected.filter((draft) => filing.failures[draft.key]).length;
  const submitted = useRef(false);

  // Everything filed: the dialog has done its job.
  useEffect(() => {
    if (submitted.current && filing.phase === "idle" && !selected.length) onClose();
  }, [filing.phase, selected.length, onClose]);

  const submit = () => {
    submitted.current = true;
    void sendFiling(threadId, reply);
  };
  const ready = canSubmit(filing);
  const filedTexts = useContext(ProposalContext)?.filedTexts;
  const allFiled = Boolean(filedTexts?.size && selected.length && selected.every((draft) => filedTexts.has(textHash(draft))));
  const label = sending
    ? t("agentFile.sending", { project: projectName })
    : failed && failed === selected.length
      ? t("agentFile.retry", { count: failed })
      : allFiled
        ? t("agentFile.again")
        : t("agentFile.fileCount", { count: selected.length });

  return (
    <Dialog
      open
      onClose={() => {
        if (!sending) onClose();
      }}
      title={t("agentFile.preview.title", { count: selected.length })}
      description={
        projectName
          ? t("agentFile.preview.description", { project: projectName })
          : t("agentFile.preview.descriptionNoProject")
      }
      width={720}
      className="agent-preview"
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={sending} onClick={onClose} />
          <Button label={label} variant="primary" isDisabled={!ready || sending} onClick={submit} />
        </>
      }
    >
      <div className="agent-preview__body">
        <Selector
          label={t("agentFile.project")}
          description={t("agentFile.project.hint")}
          value={filing.projectId}
          isDisabled={sending}
          onChange={onChoose}
          options={eligible.map((candidate) => ({ value: candidate.id, label: candidate.name }))}
        />
        {filing.error ? (
          <div className="agent-notice" data-tone="failed" role="alert">
            <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
            <p className="agent-notice__text">{failureText(filing.error, refusedName)}</p>
          </div>
        ) : null}
        {selected.length ? (
          selected.map((draft, index) => (
            <PreviewItem
              key={draft.key}
              draft={draft}
              index={index}
              count={selected.length}
              projectId={filing.projectId}
              projectName={projectName}
              failure={filing.failures[draft.key]}
              disabled={sending}
              onChange={(patch) => update(editDraft(filing, draft.key, patch))}
              onSplit={() => update(splitDraft(filing, draft.key, newProposalKey(reply)))}
              onRemove={() => update(removeDraft(filing, draft.key))}
              onRefile={() => update(rekey(filing, draft.key, newProposalKey(reply)))}
            />
          ))
        ) : (
          <p className="agent-file__hint">{t("agentFile.preview.empty")}</p>
        )}
      </div>
    </Dialog>
  );
}

function PreviewItem({
  draft,
  index,
  count,
  projectId,
  projectName,
  failure,
  disabled,
  onChange,
  onSplit,
  onRemove,
  onRefile,
}: {
  draft: ProposalDraft;
  index: number;
  count: number;
  projectId: string;
  projectName: string;
  failure?: FilingFailure;
  disabled: boolean;
  onChange: (patch: Partial<Pick<ProposalDraft, "title" | "context" | "doneWhen" | "labels" | "priority">>) => void;
  onSplit: () => void;
  onRemove: () => void;
  onRefile: () => void;
}): ReactNode {
  const [labelText, setLabelText] = useState(() => draft.labels.join(", "));
  const problem = draftProblem(draft);
  const already = useAlreadyFiled(draft);
  const legend = t("agentFile.preview.item", { index: index + 1, count });
  return (
    <fieldset className="agent-preview__item" disabled={disabled} aria-label={legend}>
      <div className="agent-preview__item-head">
        <legend className="agent-preview__legend">{legend}</legend>
        <span className="agent-preview__item-tools">
          <Button label={t("agentFile.split")} size="sm" variant="ghost" isDisabled={disabled} onClick={onSplit} />
          <Button label={t("agentFile.remove")} size="sm" variant="ghost" isDisabled={disabled} onClick={onRemove} />
        </span>
      </div>
      {failure ? (
        <ItemFailure draft={draft} failure={failure} project={projectName} onRefile={onRefile} />
      ) : null}
      <TextInput
        label={t("common.field.title")}
        isRequired
        value={draft.title}
        maxLength={MAX_TITLE_CHARS}
        status={problem ? { type: "error", message: problem === "title_long" ? t("agentFile.titleLong", { max: MAX_TITLE_CHARS }) : t("agentFile.titleMissing") } : undefined}
        onChange={(value) => onChange({ title: value.replace(/\n/g, " ") })}
      />
      <TextArea
        label={t("agentFile.context")}
        description={t("agentFile.context.hint")}
        isOptional
        rows={3}
        value={draft.context}
        onChange={(value) => onChange({ context: value })}
      />
      <TextArea
        label={t("agentFile.doneWhen")}
        description={t("agentFile.doneWhen.hint")}
        isOptional
        rows={2}
        value={draft.doneWhen}
        onChange={(value) => onChange({ doneWhen: value })}
      />
      <div className="agent-preview__grid field-row">
        <TextInput
          label={t("agentFile.labels")}
          description={t("agentFile.labels.hint")}
          isOptional
          value={labelText}
          onChange={(value) => {
            setLabelText(value);
            onChange({ labels: parseLabels(value) });
          }}
        />
        <Selector
          label={t("newIssueDialog.priority")}
          value={String(draft.priority)}
          isDisabled={disabled}
          onChange={(value) => onChange({ priority: Number(value) as ProposalDraft["priority"] })}
          options={PRIORITY_CHOICES.map((value) => ({ value: String(value), label: priorityLabel(value) }))}
        />
      </div>
      {already ? <AlreadyFiled status={already} /> : null}
      <Duplicates projectId={projectId} title={draft.title} exceptId={already?.issue?.id} />
    </fieldset>
  );
}
