import type {
  IssuePriority,
  IssueRef,
  IssueStatus,
  Project,
  ServerEvent,
  ThreadProposalInput,
  ThreadProposalResult,
  ThreadProposalStatus,
  UserRole,
} from "./api";

/*
 * Filing what an Agent thread recommends into Work, as pure state: the
 * drafts a person picks and edits, the undo window of the single path, the
 * outcome of each submission and what a retry sends. No React, no i18n and
 * no storage, so node --test imports it (scripts/agentProposals.test.mjs);
 * pages/agent/proposalStore.ts wires it to the page and the tab's storage.
 *
 * Every draft gets its submission key when it is made and keeps it: the
 * server answers a key it filed before with that issue, so a retry after a
 * lost response or a partial failure never files anything twice. A draft
 * leaves the state once its key is filed.
 */

/** The server's cap on one batch (contracts/api.md). */
export const MAX_BATCH = 10;
/** The single path holds its request this long, so Undo leaves no trace. */
export const UNDO_MS = 6_000;
/** An issue title's limit on the server, in characters. */
export const MAX_TITLE_CHARS = 200;

/** Where a draft starts: a recommendation in a reply. */
export interface DraftSource {
  title: string;
  context: string;
  doneWhen: string;
}

export interface ProposalDraft extends DraftSource {
  key: string;
  labels: string[];
  priority: IssuePriority;
  selected: boolean;
}

/** Why a submission, or one item of it, was not filed. */
export interface FilingFailure {
  code: string;
  message: string;
  /** The project that refused a whole submission, so the reason can still name it once the picker moves on. */
  projectId?: string;
}

export interface FiledProposal {
  projectId: string;
  issue: IssueRef;
}

/** idle: drafts wait for the person; holding: the undo window runs; sending: on the wire. */
export type FilingPhase = "idle" | "holding" | "sending";

/**
 * Where a filing starts: a reply's seq, or the id of a report (rpt_…) whose
 * recommended actions it files. A report keeps one filing, whatever
 * recommendation it was opened from.
 */
export type FilingAnchor = number | string;

/** A report id as an anchor: the server's rpt_ and 24 hex digits. */
const REPORT_ANCHOR = /^rpt_[0-9a-f]{24}$/;

/** One reply's or report's filing: the drafts still open, where they go, how the last attempt went. */
export interface Filing {
  reply: FilingAnchor;
  projectId: string;
  drafts: ProposalDraft[];
  phase: FilingPhase;
  /** The end of the undo window, in ms since the epoch. */
  holdUntil?: number;
  /** A refusal of the whole submission, or no answer: every draft is kept. */
  error?: FilingFailure;
  /** Per draft key, why the last attempt did not file it. */
  failures: Record<string, FilingFailure>;
  /** Per key, what this tab filed until the thread's list includes it. */
  filed: Record<string, FiledProposal>;
}

/** A submission key that names the reply or report the draft came from. */
export function proposalKey(reply: FilingAnchor, random: string): string {
  return typeof reply === "number" ? `r${reply}-${random}` : `${reply}-${random}`;
}

/** The reply a key's draft came from; null for a key this client did not make or a report's. */
export function replyOfKey(key: string): number | null {
  const match = /^r(\d{1,9})-/.exec(key);
  return match ? Number(match[1]) : null;
}

/** The report a key's draft came from; null for any other key. */
export function reportOfKey(key: string): string | null {
  const match = /^(rpt_[0-9a-f]{24})-/.exec(key);
  return match ? match[1] : null;
}

/** The key an agent's own change filed its issue under (AgentAction). */
export function actionKey(id: string): string {
  return `action:${id}`;
}

/** The reply or report a key's draft came from; null for a key this client did not make. */
export function anchorOfKey(key: string): FilingAnchor | null {
  return replyOfKey(key) ?? reportOfKey(key);
}

/** Drafts for a reply's recommendations; a lone one starts selected. */
export function openFiling(
  reply: FilingAnchor,
  sources: readonly DraftSource[],
  projectId: string,
  makeKey: () => string,
): Filing {
  return {
    reply,
    projectId,
    drafts: sources.map((source) => ({
      key: makeKey(),
      title: source.title,
      context: source.context,
      doneWhen: source.doneWhen,
      labels: [],
      priority: 0,
      selected: sources.length === 1,
    })),
    phase: "idle",
    failures: {},
    filed: {},
  };
}

/**
 * One recommendation picked to file on its own (a report's): it becomes the
 * only selected draft, so the single path with its undo window files it and
 * nothing else. A draft already made from it is reused, keeping its key and
 * edits; another is added with a fresh key. Not while a request is out.
 */
export function pickDraft(filing: Filing, source: DraftSource, makeKey: () => string): Filing {
  if (filing.phase !== "idle") return filing;
  const same = filing.drafts.find((draft) => draft.title === source.title && draft.context === source.context);
  const drafts = filing.drafts.map((draft) => ({ ...draft, selected: draft === same }));
  if (!same) {
    drafts.push({ key: makeKey(), title: source.title, context: source.context, doneWhen: source.doneWhen, labels: [], priority: 0, selected: true });
  }
  return { ...filing, drafts };
}

export function selectedDrafts(filing: Filing): ProposalDraft[] {
  return filing.drafts.filter((draft) => draft.selected);
}

/** The single path (one draft, Undo) or the preview (two or more). */
export function filingPath(filing: Filing): "none" | "single" | "batch" {
  const count = selectedDrafts(filing).length;
  return count === 0 ? "none" : count === 1 ? "single" : "batch";
}

/** The issue description exactly as it will be shared. */
export function draftDescription(draft: Pick<DraftSource, "context" | "doneWhen">): string {
  const parts: string[] = [];
  if (draft.context.trim()) parts.push(draft.context.trim());
  if (draft.doneWhen.trim()) parts.push(`**Done when:** ${draft.doneWhen.trim()}`);
  return parts.join("\n\n");
}

/** The title as the server stores it: whitespace runs become one space. */
export function draftTitle(draft: Pick<DraftSource, "title">): string {
  return draft.title.split(/\s+/).filter(Boolean).join(" ");
}

/**
 * Fingerprint of a recommendation's text as it would be filed: 32-bit FNV-1a
 * over its title, a newline and its description. The server computes the
 * same for what was filed (proposalTextHash in thread_proposals.go).
 */
export function textHash(source: DraftSource): string {
  let hash = 0x811c9dc5;
  for (const byte of new TextEncoder().encode(`${draftTitle(source)}\n${draftDescription(source)}`)) {
    hash = Math.imul(hash ^ byte, 0x01000193);
  }
  return (hash >>> 0).toString(16).padStart(8, "0");
}

export function draftInput(draft: ProposalDraft): ThreadProposalInput {
  const input: ThreadProposalInput = { key: draft.key, title: draftTitle(draft) };
  const description = draftDescription(draft);
  if (description) input.description = description;
  if (draft.priority) input.priority = draft.priority;
  if (draft.labels.length) input.labels = [...draft.labels];
  return input;
}

/** What keeps a draft from being filed: no title, or one too long. */
export function draftProblem(draft: ProposalDraft): "title_missing" | "title_long" | null {
  const title = draftTitle(draft);
  if (!title) return "title_missing";
  if (Array.from(title).length > MAX_TITLE_CHARS) return "title_long";
  return null;
}

/** True when the selected drafts can be submitted now. */
export function canSubmit(filing: Filing): boolean {
  const selected = selectedDrafts(filing);
  return filing.phase === "idle" && Boolean(filing.projectId) && selected.length >= 1 &&
    selected.length <= MAX_BATCH && selected.every((draft) => !draftProblem(draft));
}

function withDraft(filing: Filing, key: string, change: (draft: ProposalDraft) => ProposalDraft | ProposalDraft[] | null): Filing {
  if (filing.phase !== "idle") return filing;
  const drafts = filing.drafts.flatMap((draft) => {
    if (draft.key !== key) return [draft];
    const next = change(draft);
    return next === null ? [] : next;
  });
  return { ...filing, drafts };
}

export function toggleDraft(filing: Filing, key: string, selected?: boolean): Filing {
  return withDraft(filing, key, (draft) => ({ ...draft, selected: selected ?? !draft.selected }));
}

export function editDraft(
  filing: Filing,
  key: string,
  patch: Partial<Pick<ProposalDraft, "title" | "context" | "doneWhen" | "labels" | "priority">>,
): Filing {
  return withDraft(filing, key, (draft) => ({ ...draft, ...patch }));
}

/** Splits a draft into two selected ones to divide between them; the new one has its own key. */
export function splitDraft(filing: Filing, key: string, newKey: string): Filing {
  return withDraft(filing, key, (draft) => [
    { ...draft, selected: true },
    { ...draft, key: newKey, labels: [...draft.labels], selected: true },
  ]);
}

export function removeDraft(filing: Filing, key: string): Filing {
  const next = withDraft(filing, key, () => null);
  if (next === filing) return filing;
  const failures = { ...next.failures };
  delete failures[key];
  return { ...next, failures };
}

export function setDestination(filing: Filing, projectId: string): Filing {
  return filing.phase === "idle" ? { ...filing, projectId, error: undefined } : filing;
}

/**
 * The chosen project stopped being eligible and the picker moves on by
 * itself: a refusal stays, so the person still reads why, unless the move is
 * back to the project that refused, which the list now says can take issues.
 */
export function moveDestination(filing: Filing, projectId: string): Filing {
  if (filing.phase !== "idle") return filing;
  const error = filing.error?.projectId === projectId ? undefined : filing.error;
  return { ...filing, projectId, error };
}

/** Starts the single path's undo window: nothing is sent before it ends. */
export function startHold(filing: Filing, now: number): Filing {
  if (filingPath(filing) !== "single" || !canSubmit(filing)) return filing;
  return { ...filing, phase: "holding", holdUntil: now + UNDO_MS, error: undefined };
}

/** Undo inside the window: the draft is back as it was and nothing was written. */
export function undoHold(filing: Filing): Filing {
  return filing.phase === "holding" ? { ...filing, phase: "idle", holdUntil: undefined } : filing;
}

/**
 * The undo window is over. A window longer than it can be means the clock
 * moved back since it started: the person had their window, so it is over
 * too, rather than holding until the clock catches up.
 */
export function holdDue(filing: Filing, now: number): boolean {
  if (filing.phase !== "holding") return false;
  const left = (filing.holdUntil ?? 0) - now;
  return left <= 0 || left > UNDO_MS;
}

/**
 * The submission for the selected drafts, with the keys they were given:
 * after a partial failure that is the failed ones alone, because filed
 * drafts have left the state.
 */
export function startSend(filing: Filing): { filing: Filing; inputs: ThreadProposalInput[] } | null {
  const ready = filing.phase === "idle" ? canSubmit(filing) : filing.phase === "holding";
  if (!ready) return null;
  const selected = selectedDrafts(filing);
  if (!selected.length || selected.length > MAX_BATCH) return null;
  const failures = { ...filing.failures };
  for (const draft of selected) delete failures[draft.key];
  return {
    filing: { ...filing, phase: "sending", holdUntil: undefined, error: undefined, failures },
    inputs: selected.map(draftInput),
  };
}

/** Applies each item's outcome: filed drafts leave, failed ones stay with their reason. */
export function settle(filing: Filing, projectId: string, results: readonly ThreadProposalResult[]): Filing {
  const filed = { ...filing.filed };
  const failures = { ...filing.failures };
  const done = new Set<string>();
  for (const result of results) {
    if (result.outcome !== "failed" && result.issue) {
      filed[result.key] = { projectId, issue: result.issue };
      done.add(result.key);
      delete failures[result.key];
    } else {
      failures[result.key] = result.error ?? { code: "invalid_input", message: "" };
    }
  }
  return {
    ...filing,
    phase: "idle",
    holdUntil: undefined,
    drafts: filing.drafts.filter((draft) => !done.has(draft.key)),
    failures,
    filed,
  };
}

/** The whole submission was refused or got no answer: every draft is kept as it was. */
export function refuse(filing: Filing, failure: FilingFailure): Filing {
  return { ...filing, phase: "idle", holdUntil: undefined, error: { ...failure, projectId: filing.projectId } };
}

/**
 * After a reload: a window that was running or a request on the wire is an
 * unsent draft again, never a silent send. A request that did land shows up
 * in the thread's list, and reconcile then drops its draft.
 */
export function restoreFiling(filing: Filing): Filing {
  return filing.phase === "idle" ? filing : { ...filing, phase: "idle", holdUntil: undefined };
}

/** Drops drafts whose key the thread's list shows filed, and local copies it now holds. */
export function reconcile(filing: Filing, statuses: readonly ThreadProposalStatus[]): Filing {
  const known = new Set(statuses.map((status) => status.key));
  const drafts = filing.phase === "idle" ? filing.drafts.filter((draft) => !known.has(draft.key)) : filing.drafts;
  const stale = Object.keys(filing.filed).filter((key) => known.has(key));
  if (drafts.length === filing.drafts.length && !stale.length) return filing;
  const filed = { ...filing.filed };
  for (const key of stale) delete filed[key];
  const failures = { ...filing.failures };
  for (const draft of filing.drafts) if (known.has(draft.key)) delete failures[draft.key];
  return { ...filing, drafts, filed, failures };
}

/** A draft whose issue was deleted in Work, filed again as new on purpose: a fresh key. */
export function rekey(filing: Filing, key: string, newKey: string): Filing {
  const next = withDraft(filing, key, (draft) => ({ ...draft, key: newKey }));
  if (next === filing) return filing;
  const failures = { ...next.failures };
  delete failures[key];
  return { ...next, failures };
}

/** True when nothing is left to show: no drafts open and nothing awaiting the list. */
export function filingEmpty(filing: Filing): boolean {
  return !filing.drafts.length && !Object.keys(filing.filed).length;
}

/** A failure as the API threw it: its code, or offline when there was no answer. */
export function filingFailure(error: unknown): FilingFailure {
  const status = (error as { status?: unknown } | null)?.status;
  const code = (error as { code?: unknown } | null)?.code;
  const message = (error as { message?: unknown } | null)?.message;
  if (typeof status !== "number" || status === 0 || status === 502 || status === 503 || status === 504) {
    return { code: "offline", message: "" };
  }
  return { code: typeof code === "string" && code ? code : "unknown", message: typeof message === "string" ? message : "" };
}

/* ── Destinations ─────────────────────────────────────────────────────── */

const OPERATES: Record<UserRole, boolean> = { admin: true, operator: true, viewer: false };

/**
 * Projects a person may file into: not archived, Issues on, and operator
 * rights there (roleIn answers null for a project they do not reach).
 */
export function eligibleProjects(
  projects: readonly Project[],
  roleIn: (projectId: string) => UserRole | null,
  issuesOn: (project: Project) => boolean,
): Project[] {
  return projects.filter((project) => {
    const role = roleIn(project.id);
    return !project.archived && role !== null && OPERATES[role] && issuesOn(project);
  });
}

/** Why no project is offered, to say what would change that. */
export function noDestinationReason(
  projects: readonly Project[],
  roleIn: (projectId: string) => UserRole | null,
  issuesOn: (project: Project) => boolean,
): "no_projects" | "no_role" | "issues_off" {
  const active = projects.filter((project) => !project.archived && roleIn(project.id) !== null);
  if (!active.length) return "no_projects";
  const operated = active.filter((project) => OPERATES[roleIn(project.id)!]);
  if (!operated.length) return "no_role";
  return operated.some(issuesOn) ? "no_role" : "issues_off";
}

/** The remembered project when it is still eligible, else the first eligible one. */
export function defaultDestination(eligible: readonly Project[], remembered: string | null): string {
  if (remembered && eligible.some((project) => project.id === remembered)) return remembered;
  return eligible[0]?.id ?? "";
}

/* ── Following back ───────────────────────────────────────────────────── */

/** What a filed proposal's issue has come to, as the thread shows it. */
export type FiledState =
  | "triage"
  | "deferred"
  | "accepted"
  | "in_progress"
  | "in_review"
  | "done"
  | "dismissed"
  | "cancelled"
  | "deleted"
  | "no_access";

export function filedState(status: Pick<ThreadProposalStatus, "readable" | "issue" | "dismissed" | "issue_deleted">): FiledState {
  if (!status.readable) return "no_access";
  if (!status.issue) return "deleted";
  return issueFiledState(status.issue.status, Boolean(status.dismissed));
}

export function issueFiledState(status: IssueStatus, dismissed: boolean): FiledState {
  switch (status) {
    case "triage":
      return "triage";
    case "deferred":
      return "deferred";
    case "backlog":
    case "todo":
      return "accepted";
    case "in_progress":
      return "in_progress";
    case "in_review":
      return "in_review";
    case "done":
      return "done";
    default:
      return dismissed ? "dismissed" : "cancelled";
  }
}

/**
 * What a reply or report filed: the thread's list for keys made from it,
 * plus what this tab filed that the list does not show yet. `reply` null
 * collects the keys no reply claims (filed by another client, or from a
 * reply since removed). A report's page lists its own, so its keys join
 * the unclaimed ones only once the server says the report was deleted. What
 * the agent filed itself stands with the turn that did it (AgentActions.tsx).
 */
export function filedForReply(
  statuses: readonly ThreadProposalStatus[],
  local: Record<string, FiledProposal>,
  reply: FilingAnchor | null,
  replies?: ReadonlySet<number>,
): ThreadProposalStatus[] {
  const mine = (key: string, reportDeleted = false) => {
    if (key.startsWith(actionKey(""))) return false;
    const of = anchorOfKey(key);
    if (reply !== null) return of === reply;
    if (typeof of === "string") return reportDeleted;
    return of === null || (replies ? !replies.has(of) : false);
  };
  const out = statuses.filter((status) => mine(status.key, status.report_deleted));
  const known = new Set(statuses.map((status) => status.key));
  for (const [key, filed] of Object.entries(local)) {
    if (known.has(key) || !mine(key)) continue;
    out.push({ key, filed_at: "", readable: true, issue: filed.issue, project: { id: filed.projectId, name: "", archived: false } });
  }
  return out;
}

/**
 * What the thread filed, by the fingerprint of its text (textHash): the
 * newest issue that still exists. A deleted issue, or one in a project the
 * person no longer reads, has nothing to point at and is left out.
 */
export function filedByText(statuses: readonly ThreadProposalStatus[]): Map<string, ThreadProposalStatus> {
  const out = new Map<string, ThreadProposalStatus>();
  for (const status of statuses) if (status.issue && status.text_hash) out.set(status.text_hash, status);
  return out;
}

/** The issues the thread's list shows, to follow their events. */
export function filedIssueIds(statuses: readonly ThreadProposalStatus[]): Set<string> {
  const ids = new Set<string>();
  for (const status of statuses) if (status.issue?.id) ids.add(status.issue.id);
  return ids;
}

/**
 * Whether a server event can change the thread's list: its own
 * thread.updated, or an issue.* event about an issue it filed. Issue events
 * in other projects, or about other issues, read nothing. One without an
 * issue id (a tracker sync, a new key prefix) waits for the next open,
 * return to the tab or resync.
 */
export function followsEvent(
  event: Pick<ServerEvent, "type" | "thread_id" | "issue_id">,
  threadId: string,
  filedIssues: ReadonlySet<string>,
): boolean {
  if (event.type === "thread.updated") return event.thread_id === threadId;
  return event.type.startsWith("issue.") && Boolean(event.issue_id) && filedIssues.has(event.issue_id ?? "");
}

/* ── Possible duplicates ──────────────────────────────────────────────── */

const STOP = new Set([
  "about", "after", "again", "also", "and", "because", "before", "being", "from", "have", "into",
  "make", "more", "only", "over", "should", "that", "their", "them", "then", "there", "these",
  "they", "this", "when", "where", "which", "while", "with", "without", "would", "your",
]);

/**
 * The words to look for similar issues by: the search matches issues that
 * hold every word, so the two most telling (longest) words of the title.
 */
export function duplicateQuery(title: string): string {
  const words = draftTitle({ title })
    .toLowerCase()
    .split(/[^\p{L}\p{N}_-]+/u)
    .filter((word) => word.length >= 4 && !STOP.has(word));
  const unique = [...new Set(words)];
  unique.sort((a, b) => b.length - a.length);
  return unique.slice(0, 2).join(" ");
}

/* ── Storage ──────────────────────────────────────────────────────────── */

/** Per thread id, per reply seq or report id: the filings this tab keeps. */
export type FilingBook = Record<string, Record<string, Filing>>;

const PRIORITIES = new Set([0, 1, 2, 3, 4]);

function str(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function readDraft(value: unknown): ProposalDraft | null {
  const v = (value ?? {}) as Record<string, unknown>;
  const key = str(v.key);
  if (!key || key.length > 128) return null;
  return {
    key,
    title: str(v.title),
    context: str(v.context),
    doneWhen: str(v.doneWhen),
    labels: Array.isArray(v.labels) ? v.labels.filter((label): label is string => typeof label === "string") : [],
    priority: (PRIORITIES.has(v.priority as number) ? v.priority : 0) as IssuePriority,
    selected: v.selected === true,
  };
}

function readFailure(value: unknown): FilingFailure | undefined {
  const v = value as Record<string, unknown> | null;
  if (!v || typeof v.code !== "string") return undefined;
  const failure: FilingFailure = { code: v.code, message: str(v.message) };
  if (typeof v.projectId === "string" && v.projectId) failure.projectId = v.projectId;
  return failure;
}

/**
 * A stored book, forgivingly: anything malformed is dropped, and every
 * filing comes back restored (restoreFiling), so a reload never sends.
 */
export function parseFilingBook(raw: string | null): FilingBook {
  const book: FilingBook = Object.create(null);
  let data: unknown;
  try {
    data = JSON.parse(raw ?? "{}");
  } catch {
    return book;
  }
  for (const [thread, replies] of Object.entries((data ?? {}) as Record<string, unknown>)) {
    for (const [reply, value] of Object.entries((replies ?? {}) as Record<string, unknown>)) {
      const v = (value ?? {}) as Record<string, unknown>;
      const anchor: FilingAnchor = REPORT_ANCHOR.test(reply) ? reply : Number(reply);
      if (typeof anchor === "number" && (!Number.isInteger(anchor) || anchor < 1)) continue;
      if (!Array.isArray(v.drafts)) continue;
      const failures: Record<string, FilingFailure> = {};
      for (const [key, failure] of Object.entries((v.failures ?? {}) as Record<string, unknown>)) {
        const read = readFailure(failure);
        if (read) failures[key] = read;
      }
      const filed: Record<string, FiledProposal> = {};
      for (const [key, entry] of Object.entries((v.filed ?? {}) as Record<string, unknown>)) {
        const e = (entry ?? {}) as Record<string, unknown>;
        const issue = e.issue as IssueRef | undefined;
        if (typeof e.projectId === "string" && issue && typeof issue.id === "string" && typeof issue.identifier === "string") {
          filed[key] = { projectId: e.projectId, issue };
        }
      }
      const filing = restoreFiling({
        reply: anchor,
        projectId: str(v.projectId),
        drafts: v.drafts.map(readDraft).filter((draft): draft is ProposalDraft => draft !== null),
        phase: v.phase === "holding" || v.phase === "sending" ? v.phase : "idle",
        error: readFailure(v.error),
        failures,
        filed,
      });
      if (filingEmpty(filing)) continue;
      (book[thread] ??= Object.create(null))[String(anchor)] = filing;
    }
  }
  return book;
}

/* ── The tab's filings ────────────────────────────────────────────────── */

/** What the filing store takes from the page; tests pass their own clock, timers and answers. */
export interface FilingStoreDeps {
  /** The stored book of a person ("" when no one is signed in). */
  read(owner: string): string | null;
  write(owner: string, raw: string): void;
  file(
    thread: string,
    projectId: string,
    inputs: ThreadProposalInput[],
  ): Promise<{ project_id: string; results: ThreadProposalResult[] }>;
  now(): number;
  setTimer(run: () => void, ms: number): unknown;
  clearTimer(timer: unknown): void;
}

export interface FilingStore {
  /** Reads a person's book once; another person starts from theirs. */
  load(owner: string): void;
  /** Forgets the book in memory (sign-out); the caller clears the stored copy. */
  reset(): void;
  subscribe(listener: () => void): () => void;
  version(): number;
  /** Changes when an answer may have filed something. */
  filedTick(): number;
  filingOf(thread: string, reply: FilingAnchor): Filing | undefined;
  threadFilings(thread: string): Filing[];
  /** Stores a filing; null or an empty one drops it. */
  put(thread: string, reply: FilingAnchor, filing: Filing | null): void;
  /** Starts the undo window of the single path; the request goes when it ends. */
  hold(thread: string, reply: FilingAnchor): void;
  /** Undo inside the window: nothing was sent. */
  undo(thread: string, reply: FilingAnchor): void;
  send(thread: string, reply: FilingAnchor): Promise<void>;
  /** Drops all filings of a thread that is gone; a hold is not sent, and a late answer is not kept. */
  forget(thread: string): void;
  /** Files every hold that is due; for a page the browser froze past its timers. */
  sweep(): void;
}

/**
 * The tab's filings and the requests they make, outliving the page that
 * started them. A hold is never left holding: every holding filing has a
 * timer (put arms one), a timer that fires early waits the rest, a due hold
 * that cannot go returns to an unsent draft, and sweep files what a frozen
 * page missed. A reload reads every filing back unsent (parseFilingBook):
 * the window was cut short, so nothing is sent silently. An answer that
 * arrives after the person signed out, or someone else signed in, is
 * dropped: it never lands in the next person's book.
 */
export function createFilingStore(deps: FilingStoreDeps): FilingStore {
  let owner: string | null = null;
  /** Moves on every sign-in and sign-out: answers to an earlier one are dropped. */
  let session = 0;
  let book: FilingBook = Object.create(null);
  const timers = new Map<string, unknown>();
  /** Threads that are gone; an ID is never used again. */
  const gone = new Set<string>();
  const listeners = new Set<() => void>();
  let version = 0;
  let filedTick = 0;
  const slot = (thread: string, reply: FilingAnchor) => `${thread}/${reply}`;

  const changed = () => {
    version++;
    for (const listener of listeners) listener();
  };
  const stopTimer = (key: string) => {
    if (!timers.has(key)) return;
    deps.clearTimer(timers.get(key));
    timers.delete(key);
  };
  const stopTimers = () => {
    for (const timer of timers.values()) deps.clearTimer(timer);
    timers.clear();
  };
  const persist = () => {
    if (owner === null) return;
    try {
      deps.write(owner, JSON.stringify(book));
    } catch {
      // Storage full or blocked: the drafts still hold for this page's life.
    }
  };
  const filingOf = (thread: string, reply: FilingAnchor): Filing | undefined => book[thread]?.[String(reply)];

  const arm = (thread: string, reply: FilingAnchor) => {
    const key = slot(thread, reply);
    const filing = filingOf(thread, reply);
    if (timers.has(key) || filing?.phase !== "holding") return;
    const wait = Math.min(UNDO_MS, Math.max(0, (filing.holdUntil ?? 0) - deps.now()));
    timers.set(key, deps.setTimer(() => {
      timers.delete(key);
      due(thread, reply);
    }, wait));
  };
  const due = (thread: string, reply: FilingAnchor) => {
    const filing = filingOf(thread, reply);
    if (filing?.phase !== "holding") return;
    if (holdDue(filing, deps.now())) void send(thread, reply);
    else arm(thread, reply); // early: wait the rest
  };

  const put = (thread: string, reply: FilingAnchor, filing: Filing | null) => {
    if (gone.has(thread)) return;
    if (!filing || filingEmpty(filing)) {
      if (!filingOf(thread, reply)) return;
      delete book[thread][String(reply)];
      if (!Object.keys(book[thread]).length) delete book[thread];
    } else {
      (book[thread] ??= Object.create(null))[String(reply)] = filing;
    }
    if (filingOf(thread, reply)?.phase === "holding") arm(thread, reply);
    else stopTimer(slot(thread, reply));
    persist();
    changed();
  };

  const send = async (thread: string, reply: FilingAnchor): Promise<void> => {
    const filing = filingOf(thread, reply);
    if (!filing) return;
    const started = startSend(filing);
    if (!started) {
      if (filing.phase === "holding") put(thread, reply, undoHold(filing));
      return;
    }
    put(thread, reply, started.filing);
    const at = session;
    let answer: (current: Filing) => Filing;
    try {
      const result = await deps.file(thread, filing.projectId, started.inputs);
      answer = (current) => settle(current, result.project_id || filing.projectId, result.results);
    } catch (error) {
      answer = (current) => refuse(current, filingFailure(error));
    }
    if (session !== at) return;
    put(thread, reply, answer(filingOf(thread, reply) ?? started.filing));
    filedTick++;
    changed();
  };

  return {
    load(who) {
      if (owner === who) return;
      stopTimers();
      owner = who;
      session++;
      try {
        book = parseFilingBook(deps.read(who));
      } catch {
        book = Object.create(null);
      }
    },
    reset() {
      stopTimers();
      owner = null;
      session++;
      book = Object.create(null);
      changed();
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    version: () => version,
    filedTick: () => filedTick,
    filingOf,
    threadFilings: (thread) => Object.values(book[thread] ?? {}),
    put,
    hold(thread, reply) {
      const filing = filingOf(thread, reply);
      if (!filing) return;
      const held = startHold(filing, deps.now());
      if (held !== filing) put(thread, reply, held);
    },
    undo(thread, reply) {
      const filing = filingOf(thread, reply);
      if (filing?.phase === "holding") put(thread, reply, undoHold(filing));
    },
    send,
    forget(thread) {
      gone.add(thread);
      for (const { reply } of Object.values(book[thread] ?? {})) stopTimer(slot(thread, reply));
      delete book[thread];
      persist();
      changed();
    },
    sweep() {
      for (const [thread, replies] of Object.entries(book)) {
        for (const filing of Object.values(replies)) due(thread, filing.reply);
      }
    },
  };
}
