import type {
  AgentMessage,
  AgentThreadView,
  SourceAccess,
  SourceRange,
  SourceWindow,
  ThreadSourcesView,
  TurnSourceProject,
  TurnSources,
} from "./api";
import type { MockResponse } from "./mock";
import type { SourceIssueRow } from "./mockIssues";
import { MAX_SOURCE_PROJECTS, customRangeProblem, dayIn, sourceRange } from "./workSources";

/* Work sources in the demo: the selection checks of
   PUT /api/threads/{id}/sources, a turn's data read from the mock's issues
   and tasks, and the thread as its owner reads it now, with projects out of
   reach reduced to their id. The server's rules live in
   internal/orchestrator/thread_sources.go. */

export interface SourceTaskRow {
  id: string;
  title: string;
  status: string;
  created_at: string;
  updated_at: string;
  finished_at?: string;
  cost_usd?: number;
}

export interface WorkSourcesMockDeps {
  /** Whether the signed-in person reads the project now. */
  reaches(projectId: string): boolean;
  project(projectId: string): { id: string; name: string; archived: boolean; issues: boolean } | undefined;
  issues(projectId: string): SourceIssueRow[];
  tasks(projectId: string): SourceTaskRow[];
  /** Questions, reviews and assigned issues waiting on the person in the project. */
  waiting(projectId: string): number;
  /** The person's timezone (their account's, else the browser's): every turn and window cut the days in it. */
  zone(): string;
  now(): Date;
  fail(status: number, code: string, message: string): MockResponse;
}

const PRESETS = new Set(["today", "this_week", "last_week", "last_7_days", "last_30_days", "custom"]);
const FIELDS = new Set(["projects", "range"]);
const RANGE_FIELDS = new Set(["preset", "from", "to", "timezone"]);
/** Records per list the demo keeps; the server keeps up to 20. */
const RECORD_CAP = 4;
const SETTLED = new Set(["review", "waiting", "done", "failed", "stopped"]);

function knownZone(zone: string): boolean {
  if (!zone || zone === "Local") return false;
  try {
    new Intl.DateTimeFormat("en", { timeZone: zone });
    return true;
  } catch {
    return false;
  }
}

/** Milliseconds a zone is ahead of UTC at an instant. */
function offset(at: number, zone: string): number {
  const parts = Object.fromEntries(
    new Intl.DateTimeFormat("en-US", {
      timeZone: zone, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", second: "2-digit",
    }).formatToParts(at).map((part) => [part.type, part.value]),
  );
  const local = Date.UTC(+parts.year, +parts.month - 1, +parts.day, +parts.hour, +parts.minute, +parts.second);
  return local - Math.floor(at / 1000) * 1000;
}

/** The instant a day starts in a zone. */
function midnight(day: string, zone: string): number {
  const guess = Date.parse(`${day}T00:00:00Z`);
  return guess - offset(guess - offset(guess, zone), zone);
}

function addDays(day: string, days: number): string {
  return new Date(Date.parse(`${day}T00:00:00Z`) + days * 86_400_000).toISOString().slice(0, 10);
}

/** A range at one moment, as the server resolves it: weeks start on Monday. */
export function mockWindow(range: SourceRange, now: Date): SourceWindow {
  const zone = knownZone(range.timezone) ? range.timezone : "UTC";
  const today = dayIn(now, zone);
  let from = today;
  let to = today;
  const monday = addDays(today, -((new Date(`${today}T00:00:00Z`).getUTCDay() + 6) % 7));
  if (range.preset === "this_week") from = monday;
  if (range.preset === "last_week") {
    from = addDays(monday, -7);
    to = addDays(monday, -1);
  }
  if (range.preset === "last_7_days") from = addDays(today, -6);
  if (range.preset === "last_30_days") from = addDays(today, -29);
  if (range.preset === "custom" && range.from && range.to) {
    from = range.from;
    to = range.to;
  }
  return {
    preset: range.preset, timezone: zone, from, to,
    start: new Date(midnight(from, zone)).toISOString(),
    end: new Date(midnight(addDays(to, 1), zone)).toISOString(),
  };
}

const money = (value: number) => `$${value.toFixed(2)}`;

export function createWorkSourcesMock(deps: WorkSourcesMockDeps) {
  const access = (id: string): { access: SourceAccess; name?: string } => {
    if (!deps.reaches(id)) return { access: "no_access" };
    const project = deps.project(id);
    if (!project) return { access: "missing" };
    return { access: project.archived ? "archived" : "ok", name: project.name };
  };

  /** PUT /api/threads/{id}/sources: the selection to store, or the refusal. */
  function select(input: Record<string, unknown>): { error: MockResponse } | { stored: ThreadSourcesView | undefined } {
    const strict = () => ({ error: deps.fail(400, "invalid_json", "Only projects and range (preset, from, to, timezone) are accepted.") });
    const invalid = (message: string) => ({ error: deps.fail(400, "invalid_input", message) });
    if (Object.keys(input).some((key) => !FIELDS.has(key))) return strict();
    const { projects, range } = input;
    if (projects != null && (!Array.isArray(projects) || projects.some((id) => typeof id !== "string"))) return strict();
    if (range != null && (typeof range !== "object" || Array.isArray(range) ||
        Object.keys(range).some((key) => !RANGE_FIELDS.has(key)))) return strict();
    const ids = [...new Set(((projects ?? []) as string[]).map((id) => id.trim()).filter(Boolean))];
    if (ids.length > MAX_SOURCE_PROJECTS) return invalid(`attach at most ${MAX_SOURCE_PROJECTS} projects`);
    if (!ids.length) return { stored: undefined };
    const r = (range ?? {}) as Partial<SourceRange>;
    if (!r.preset || !PRESETS.has(r.preset)) return invalid("range preset must be today, this_week, last_week, last_7_days, last_30_days or custom");
    // A range without a zone takes the person's.
    if (!r.timezone?.trim()) r.timezone = deps.zone();
    if (!knownZone(r.timezone)) return invalid("range timezone must be an IANA zone such as Europe/Amsterdam");
    if (r.preset === "custom" ? customRangeProblem(r.from, r.to) !== "" : r.from || r.to) {
      return invalid("a custom range runs from a date to the same or a later one, at most 366 days");
    }
    for (const id of ids) {
      const now = access(id);
      if (now.access === "no_access") return { error: deps.fail(403, "project_forbidden", "You are not a member of this project.") };
      if (now.access === "missing") return { error: deps.fail(404, "not_found", "Project not found.") };
      if (now.access === "archived") {
        return { error: deps.fail(409, "project_archived", `project is archived: restore ${now.name} in Work before attaching it`) };
      }
    }
    return {
      stored: { projects: ids.map((id) => ({ id, access: "ok" })), range: sourceRange(r.preset, r.timezone!, r.from, r.to) },
    };
  }

  /** A turn's record of a project whose Issues module is off now: issue
   *  figures and links go, as the server hides them. */
  function withoutIssues(p: TurnSourceProject): TurnSourceProject {
    const out = { ...p, partial: true };
    if (p.counts) {
      const c = p.counts;
      out.counts = {
        ...c,
        issues_opened: 0, issues_closed: 0,
        status_changes: c.status_changes - (c.issue_changes ?? 0),
        waiting: c.waiting - (c.waiting_issues ?? 0),
      };
      delete out.counts.issue_changes;
      delete out.counts.waiting_issues;
    }
    const cites = Object.fromEntries(Object.entries(p.cites ?? {}).filter(([cite]) => cite.startsWith("task:")));
    if (Object.keys(cites).length) out.cites = cites;
    else delete out.cites;
    return out;
  }

  /** A saved range as the person reads it now: in their zone, as the server cuts it. */
  function inPersonZone(range: SourceRange): SourceRange {
    const zone = deps.zone();
    return knownZone(zone) ? { ...range, timezone: zone } : range;
  }

  /** The thread as its owner reads it now: each project re-checked, also
   *  against what the thread's agent is linked to. */
  function describe(thread: AgentThreadView, allows: (projectId: string) => boolean = () => true): AgentThreadView {
    const view = structuredClone(thread);
    if (view.sources) {
      view.sources = {
        projects: view.sources.projects.map((p) => ({ id: p.id, ...access(p.id), ...(allows(p.id) ? {} : { access: "not_linked" as const }) })),
        range: view.sources.range,
        window: mockWindow(inPersonZone(view.sources.range), deps.now()),
      };
    }
    for (const message of view.messages) {
      if (message.sources) message.sources = recheck(message.sources);
    }
    return view;
  }

  /** A stored record as the reader may see it now: a project out of reach keeps only its id. */
  function recheck(stored: TurnSources): TurnSources {
    const record = structuredClone(stored);
    record.projects = record.projects.map((p) => {
      const now = access(p.id);
      if (now.access !== "ok" && now.access !== "archived") return { id: p.id, access: now.access };
      return deps.project(p.id)?.issues === false ? withoutIssues({ ...p, ...now }) : { ...p, ...now };
    });
    for (const dropped of record.dropped ?? []) {
      const now = access(dropped.id);
      if (now.access === "ok" || now.access === "archived") dropped.name = now.name;
      else delete dropped.name;
    }
    return record;
  }

  /** What a new turn reads from the selection, re-checked now. */
  function assemble(selection: ThreadSourcesView | undefined, allows: (projectId: string) => boolean = () => true): TurnSources | undefined {
    if (!selection?.projects.length) return undefined;
    const window = mockWindow(inPersonZone(selection.range), deps.now());
    const lo = Date.parse(window.start);
    const hi = Date.parse(window.end);
    const within = (at: string | undefined) => {
      const t = at ? Date.parse(at) : Number.NaN;
      return t >= lo && t < hi;
    };
    const record: TurnSources = { generated_at: deps.now().toISOString(), window, projects: [], dropped: [], bytes: 0 };
    for (const { id } of selection.projects) {
      if (!allows(id)) {
        record.dropped!.push({ id, reason: "not_linked" });
        continue;
      }
      const now = access(id);
      if (now.access !== "ok") {
        record.dropped!.push(now.access === "no_access" ? { id, reason: "no_access" } : { id, name: now.name, reason: now.access });
        continue;
      }
      const project = deps.project(id)!;
      const issues = project.issues ? deps.issues(id) : [];
      const opened = issues.filter((i) => within(i.created_at));
      const closed = issues.filter((i) => within(i.completed_at));
      const touched = issues
        .filter((i) => within(i.created_at) || within(i.completed_at) || within(i.updated_at))
        .sort((a, b) => b.updated_at.localeCompare(a.updated_at));
      const tasks = deps.tasks(id);
      const created = tasks.filter((t) => within(t.created_at));
      const settled = tasks.filter((t) => SETTLED.has(t.status) && within(t.finished_at ?? t.updated_at));
      const costed = created.filter((t) => (t.cost_usd ?? 0) > 0);
      const cost = costed.reduce((sum, t) => sum + (t.cost_usd ?? 0), 0);
      const shownTasks = [...new Map([...created, ...settled].map((t) => [t.id, t])).values()]
        .sort((a, b) => b.updated_at.localeCompare(a.updated_at));
      const cites: Record<string, string> = {};
      for (const issue of touched.slice(0, RECORD_CAP)) cites[issue.identifier] = issue.id;
      for (const task of shownTasks.slice(0, RECORD_CAP)) cites[`task:${task.id}`] = task.id;
      const p: TurnSourceProject = {
        id, name: project.name, access: "ok",
        counts: {
          issues_opened: opened.length, issues_closed: closed.length, status_changes: closed.length + settled.length,
          tasks_created: created.length, waiting: deps.waiting(id),
          ...(closed.length ? { issue_changes: closed.length } : {}),
          ...(costed.length || !created.length ? { cost_usd: Math.round(cost * 10_000) / 10_000 } : {}),
        },
        usage: !created.length ? "none" : !costed.length ? "missing" : costed.length < created.length ? "partial" : "complete",
        cites,
      };
      if (touched.length > RECORD_CAP || shownTasks.length > RECORD_CAP) p.truncated = true;
      if (created.some((t) => t.status === "running" || t.status === "starting")) p.stale = true;
      if (!project.issues) p.partial = true;
      record.projects.push(p);
    }
    if (!record.dropped!.length) delete record.dropped;
    record.truncated = record.projects.some((p) => p.truncated) || undefined;
    record.bytes = JSON.stringify(record).length * 3;
    return record;
  }

  /** The demo agent's answer: figures per project, cited, with the range it used. */
  function reply(record: TurnSources): string {
    const range = `${record.window.from} to ${record.window.to} (${record.window.timezone})`;
    const lines = [`Here is what changed from ${range}.`, ""];
    for (const p of record.projects) {
      const c = p.counts!;
      const issueCites = Object.keys(p.cites ?? {}).filter((cite) => !cite.startsWith("task:"));
      const taskCites = Object.entries(p.cites ?? {}).filter(([cite]) => cite.startsWith("task:"));
      lines.push(`**${p.name}**`, "");
      lines.push(`- Issues: ${c.issues_opened} opened, ${c.issues_closed} closed${issueCites.length ? `: ${issueCites.map((cite) => `[${cite}]`).join(", ")}` : ""}.`);
      const titles = taskCites.slice(0, 2).map(([cite, taskId]) => {
        const title = deps.tasks(p.id).find((t) => t.id === taskId)?.title ?? "A task";
        return `${title} [${cite}]`;
      });
      lines.push(`- Tasks: ${c.tasks_created} started${titles.length ? `, including ${titles.join(" and ")}` : ""}.`);
      if (p.usage === "missing") lines.push("- Cost: no run in this range reported its cost.");
      else if (p.usage === "none") lines.push("- Cost: no runs in this range.");
      else lines.push(`- Cost: ${money(c.cost_usd ?? 0)}${p.usage === "partial" ? ", from the runs that reported a cost" : ""}.`);
      if (p.stale) lines.push("- Some runs were still active, so their cost may still grow.");
      if (p.partial) lines.push("- Issues is off in this project, so its issues are not included.");
      lines.push(`- Waiting on you: ${c.waiting}.`, "");
    }
    for (const d of record.dropped ?? []) {
      lines.push(d.reason === "no_access" ? "One attached project was left out: you no longer have access to it."
        : d.reason === "not_linked" ? "One attached project was left out: it is not linked to this agent." : `${d.name ?? "A project"} was left out (${d.reason}).`);
    }
    if (record.truncated) lines.push("Some lists were truncated to the newest records.");
    lines.push("", `_Used: ${record.projects.map((p) => p.name).join(", ") || "no project"}, ${range}._`);
    return lines.join("\n").replace(/\n{3,}/g, "\n\n").trim();
  }

  /** A demo thread that already asked about its Work data, read as of hoursAgo. */
  function seedThread(id: string, title: string, selection: ThreadSourcesView, question: string, hoursAgo: number): AgentThreadView {
    const at = new Date(deps.now().getTime() - hoursAgo * 3_600_000).toISOString();
    const record = assemble(selection);
    if (record) record.generated_at = at;
    const messages: AgentMessage[] = [
      { seq: 1, turn: 1, role: "user", client_id: `${id}-1`, content: question, state: "completed", created_at: at, sources: record },
    ];
    if (record) messages.push({ seq: 2, turn: 1, role: "assistant", content: reply(record), created_at: at });
    return { id, title, archived: false, research: false, created_at: at, updated_at: at, last_activity_at: at, messages, sources: selection };
  }

  return { max: MAX_SOURCE_PROJECTS, select, describe, recheck, assemble, reply, seedThread };
}

export type WorkSourcesMock = ReturnType<typeof createWorkSourcesMock>;
