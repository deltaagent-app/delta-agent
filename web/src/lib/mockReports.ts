import type {
  AgentReport,
  AgentReportView,
  AgentThreadView,
  ChatRun,
  ReportBasis,
  ReportContent,
  ReportJob,
  ReportSection,
  ReportSectionKey,
  TurnSources,
} from "./api";
import { reportOfKey } from "./agentProposals";
import { REPORT_SECTIONS, orderedSections, reportMarkdown } from "./agentReports";
import { sentHistory } from "./agentChat";
import type { MockMethod, MockResponse } from "./mock";

/*
 * A thread's private reports in demo mode (/api/threads/{id}/reports), in
 * the server's order of checks: owner only (the thread map is the owner's),
 * a client_id replays, an archived thread is read-only, one job at a time,
 * a change names the latest revision it saw. Generation streams a draft and
 * settles one revision; nothing here is shared with a project or an issue.
 */

/** A report as the demo writes it. */
export interface MockReportDraft {
  title: string;
  sections: ReportSection[];
  basis: ReportBasis;
  /** Settle as failed with this code instead. */
  failure?: string;
}

/** A report the demo starts with, already written. */
export interface MockReportSeed {
  id: string;
  title: string;
  minutesAgo: number;
  revisions: { kind: ReportContent["kind"]; section?: ReportSectionKey; restored_from?: number; sections: ReportSection[]; basis: ReportBasis; minutesAgo: number }[];
}

interface Entry {
  id: string;
  clientId: string;
  title: string;
  created_at: string;
  updated_at: string;
  revisions: ReportContent[];
  job?: ReportJob & { timer?: ReturnType<typeof setTimeout> };
}

const MAX_REPORTS = 20;
const MAX_REVISIONS = 200;
const MAX_BYTES = 64 << 10;
const MAX_INSTRUCTION = 4 << 10;
const SECTION_NAMES: Record<ReportSectionKey, string> = {
  summary: "Summary", evidence: "Evidence", tables: "Tables", uncertainties: "Uncertainties", actions: "Recommended actions",
};

const bytes = (value: string) => new TextEncoder().encode(value).length;

/** The server's report id: rpt_ and 24 hex digits. */
function reportId(): string {
  let hex = "";
  for (let i = 0; i < 24; i++) hex += Math.floor(Math.random() * 16).toString(16);
  return `rpt_${hex}`;
}

function words(text: string, size = 6): string[] {
  const all = text.match(/\S+\s*/g) ?? [text];
  const out: string[] = [];
  for (let i = 0; i < all.length; i += size) out.push(all.slice(0, i + size).join(""));
  return out;
}

export function createReportsMock(deps: {
  nowIso(): string;
  emit(thread: string): void;
  fail(status: number, code: string, message: string): MockResponse;
  /** The report a thread's conversation makes. */
  write(thread: AgentThreadView): MockReportDraft;
  /** One section rewritten as the person asked. */
  refine(key: ReportSectionKey, body: string, instruction: string): string;
  /** A stored Work record as the reader may see it now. */
  recheck?(record: TurnSources): TurnSources;
  /** Reports an owner's thread starts with. */
  seed?(thread: AgentThreadView): MockReportSeed[];
  /** The tab's copy, so a reload reopens what was saved, as the server would. */
  storage?: { read(): string | null; write(raw: string): void };
}) {
  /** owner → thread → report id → entry */
  const owners = restore();

  /** The stored reports; a job that was running is interrupted, as at a server restart. */
  function restore(): Map<string, Map<string, Map<string, Entry>>> {
    const out = new Map<string, Map<string, Map<string, Entry>>>();
    try {
      const data = JSON.parse(deps.storage?.read() ?? "[]") as [string, [string, Entry[]][]][];
      for (const [owner, threads] of data) {
        out.set(owner, new Map(threads.map(([thread, entries]) => [thread, new Map(entries.map((entry) => {
          if (entry.job?.state === "pending") {
            entry.job = { kind: entry.job.kind, state: "failed", failure: "interrupted", started_at: entry.job.started_at,
              ...(entry.job.section ? { section: entry.job.section, instruction: entry.job.instruction } : {}) };
          }
          return [entry.id, entry];
        }))])));
      }
    } catch {
      out.clear();
    }
    return out;
  }

  function persist() {
    if (!deps.storage) return;
    const data = [...owners].map(([owner, threads]) => [owner, [...threads].map(([thread, reports]) => [thread,
      [...reports.values()].map(({ job, ...entry }) => {
        if (!job) return entry;
        const { timer: _, draft: __, ...kept } = job;
        return { ...entry, job: kept };
      })])]);
    try {
      deps.storage.write(JSON.stringify(data));
    } catch {
      // Storage full or blocked: the reports still hold for this page's life.
    }
  }

  /** A change to a thread's reports: kept for a reload, then announced. */
  function changed(thread: string) {
    persist();
    deps.emit(thread);
  }
  const ok = (body: unknown, status = 200) => ({ status, body: structuredClone(body) });
  const missing = () => deps.fail(404, "not_found", "Report not found.");
  const invalid = (message = "Invalid report request.") => deps.fail(400, "invalid_input", message);
  const strict = (fields: string) => deps.fail(400, "invalid_json", `Only ${fields} are accepted.`);
  const conflict = (message: string) => deps.fail(409, "illegal_transition", message);
  const reportError = (code: string, message: string) => deps.fail(409, code, message);
  const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();

  function reportsOf(owner: string, thread: AgentThreadView): Map<string, Entry> {
    let threads = owners.get(owner);
    if (!threads) {
      threads = new Map();
      owners.set(owner, threads);
    }
    let reports = threads.get(thread.id);
    if (!reports) {
      reports = new Map();
      for (const seed of deps.seed?.(thread) ?? []) {
        const revisions = seed.revisions.map((rev, index): ReportContent => ({
          number: index + 1,
          kind: rev.kind,
          ...(rev.section ? { section: rev.section } : {}),
          ...(rev.restored_from ? { restored_from: rev.restored_from } : {}),
          sections: orderedSections(rev.sections),
          basis: rev.basis,
          created_at: ago(rev.minutesAgo),
        }));
        reports.set(seed.id, {
          id: seed.id, clientId: `seed-${seed.id}`, title: seed.title,
          created_at: ago(seed.minutesAgo), updated_at: revisions.at(-1)?.created_at ?? ago(seed.minutesAgo), revisions,
        });
      }
      threads.set(thread.id, reports);
    }
    return reports;
  }

  function summary(entry: Entry): AgentReport {
    const { timer: _, ...job } = entry.job ?? {};
    return {
      id: entry.id, title: entry.title, revisions: entry.revisions.length,
      ...(entry.job ? { job: job as ReportJob } : {}),
      created_at: entry.created_at, updated_at: entry.updated_at,
    };
  }

  function view(entry: Entry, number = 0): AgentReportView | null {
    const revision = number ? entry.revisions[number - 1] : entry.revisions.at(-1);
    if (number && !revision) return null;
    const shown = revision ? structuredClone(revision) : undefined;
    if (shown?.basis.work && deps.recheck) shown.basis.work = shown.basis.work.map((record) => deps.recheck!(record));
    return {
      ...summary(entry),
      ...(shown ? { revision: shown } : {}),
      history: entry.revisions.map(({ sections: _, basis: __, ...rev }) => rev).reverse(),
    };
  }

  function settle(thread: AgentThreadView, entry: Entry, content: Omit<ReportContent, "number" | "created_at">, title?: string) {
    const now = deps.nowIso();
    delete entry.job;
    if (entry.revisions.length >= MAX_REVISIONS) {
      entry.job = { kind: "generate", state: "failed", failure: "revisions_full", started_at: now };
    } else {
      entry.revisions.push({ ...content, number: entry.revisions.length + 1, created_at: now });
      if (title) entry.title = title;
    }
    entry.updated_at = now;
    changed(thread.id);
  }

  /** Streams the job's text as its draft, then settles it. */
  function launch(owner: string, thread: AgentThreadView, entry: Entry, text: string, done: () => void, failure?: string) {
    const parts = words(text);
    let shown = 0;
    const live = () => owners.get(owner)?.get(thread.id)?.get(entry.id) === entry && entry.job?.state === "pending";
    const step = () => {
      if (!live() || !entry.job) return;
      if (shown < parts.length && !(failure && shown >= 3)) {
        entry.job.draft = parts[shown++];
        changed(thread.id);
        entry.job.timer = setTimeout(step, 110);
        return;
      }
      if (failure) {
        entry.job = { kind: entry.job.kind, state: "failed", failure, started_at: entry.job.started_at, ...(entry.job.run ? { run: entry.job.run } : {}),
          ...(entry.job.section ? { section: entry.job.section, instruction: entry.job.instruction } : {}) };
        entry.updated_at = deps.nowIso();
        changed(thread.id);
        return;
      }
      done();
    };
    entry.job!.timer = setTimeout(step, 600);
  }

  /** A revision names the exact model that wrote it. */
  const wrote = (run: ChatRun | undefined) => (run ? { run: { ...run, model: run.model ?? "claude-opus-5-6" } } : {});

  function generate(owner: string, thread: AgentThreadView, entry: Entry, run?: ChatRun) {
    const draft = deps.write(thread);
    entry.job = { kind: "generate", state: "pending", started_at: deps.nowIso(), ...(run ? { run } : {}) };
    launch(owner, thread, entry, reportMarkdown(draft.title, draft.sections, (key) => SECTION_NAMES[key]), () =>
      settle(thread, entry, { kind: "generated", sections: orderedSections(draft.sections), basis: draft.basis, ...wrote(run),
        usage: { model: "claude-demo", input_tokens: 2400, output_tokens: 820, reasoning_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 } as ReportContent["usage"] },
      draft.title), draft.failure);
  }

  function refine(owner: string, thread: AgentThreadView, entry: Entry, key: ReportSectionKey, instruction: string, run?: ChatRun) {
    const base = entry.revisions.at(-1)!;
    const body = deps.refine(key, base.sections.find((section) => section.key === key)?.body ?? "", instruction);
    entry.job = { kind: "refine", state: "pending", section: key, instruction, started_at: deps.nowIso(), ...(run ? { run } : {}) };
    launch(owner, thread, entry, body, () =>
      settle(thread, entry, {
        kind: "refined", section: key, basis: base.basis, ...wrote(run),
        sections: base.sections.map((section) => (section.key === key ? { key, body } : section)),
      }));
  }

  /**
   * /api/threads/{id}/reports[/{report}[/job|/revisions]] for the thread's
   * owner. `changed` says the thread's updated event went out.
   */
  function route(owner: string, thread: AgentThreadView, method: MockMethod, id: string | undefined, sub: string | undefined,
    url: URL, input: Record<string, unknown>, run?: ChatRun): MockResponse {
    const reports = reportsOf(owner, thread);
    if (!id) {
      if (method === "GET") {
        const list = [...reports.values()].sort((a, b) => b.created_at.localeCompare(a.created_at) || b.id.localeCompare(a.id));
        return ok({ reports: list.map(summary) });
      }
      if (method !== "POST") return missing();
      if (Object.keys(input).some((key) => key !== "client_id")) return strict("client_id");
      const clientId = typeof input.client_id === "string" ? input.client_id : "";
      if (!clientId.trim() || bytes(clientId) > 128) return invalid("client_id must be 1 to 128 bytes");
      const prior = [...reports.values()].find((entry) => entry.clientId === clientId);
      if (prior) return ok(view(prior));
      if (thread.archived) return conflict("the thread is archived: restore it to create a report");
      if (!answered(thread).length) {
        return conflict("the thread has no answered question to report on yet");
      }
      if (reports.size >= MAX_REPORTS) return reportError("reports_full", `a thread keeps at most ${MAX_REPORTS} reports; delete one first`);
      const now = deps.nowIso();
      const entry: Entry = { id: reportId(), clientId, title: thread.title, created_at: now, updated_at: now, revisions: [] };
      reports.set(entry.id, entry);
      generate(owner, thread, entry, run);
      changed(thread.id);
      return ok(view(entry), 201);
    }
    const entry = reports.get(id);
    if (!entry) return missing();
    const latest = entry.revisions.length;
    if (!sub) {
      if (method === "GET") {
        const raw = url.searchParams.get("revision");
        if (raw !== null && (!/^\d{1,9}$/.test(raw) || Number(raw) < 1)) return invalid("revision is a revision number");
        const shown = view(entry, raw ? Number(raw) : 0);
        return shown ? ok(shown) : missing();
      }
      if (method !== "DELETE") return missing();
      if (entry.job?.timer) clearTimeout(entry.job.timer);
      reports.delete(id);
      changed(thread.id);
      return ok({ id, deleted: true });
    }
    const base = input.base;
    const stale = () => reportError("report_stale", "the report changed since revision " + String(base) + "; read it again");
    if (sub === "job") {
      if (method === "PUT") {
        if (Object.keys(input).some((key) => key !== "state")) return strict("state");
        if (input.state !== "cancelled") return invalid("state must be cancelled");
        if (entry.job) {
          if (entry.job.timer) clearTimeout(entry.job.timer);
          delete entry.job;
          entry.updated_at = deps.nowIso();
          changed(thread.id);
        }
        return ok(view(entry));
      }
      if (method !== "POST") return missing();
      if (Object.keys(input).some((key) => !["kind", "section", "instruction", "base"].includes(key))) return strict("kind, section, instruction and base");
      const { kind, section, instruction } = input;
      if (typeof base !== "number" || !Number.isInteger(base) || base < 0) return invalid("base is the latest revision you saw");
      if (kind !== "generate" && kind !== "refine") return invalid("kind is generate or refine");
      if (kind === "refine" && (typeof section !== "string" || !REPORT_SECTIONS.includes(section as ReportSectionKey))) return invalid("section names one of the report's sections");
      if (kind === "refine" && (typeof instruction !== "string" || !instruction.trim() || bytes(instruction) > MAX_INSTRUCTION)) return invalid("say how the section should change, in at most 4 KiB");
      if (kind === "generate" && (section || instruction)) return invalid("generate takes no section or instruction");
      if (thread.archived) return conflict("the thread is archived: its reports are read-only");
      if (entry.job?.state === "pending") return reportError("report_busy", "the report is being written; wait or stop it first");
      if (base !== latest) return stale();
      if (kind === "refine" && !latest) return conflict("the report has no revision to refine yet");
      if (latest >= MAX_REVISIONS) return reportError("revisions_full", `a report keeps at most ${MAX_REVISIONS} revisions`);
      if (kind === "refine") refine(owner, thread, entry, section as ReportSectionKey, (instruction as string).trim(), run);
      else generate(owner, thread, entry, run);
      entry.updated_at = deps.nowIso();
      changed(thread.id);
      return ok(view(entry));
    }
    if (sub !== "revisions" || method !== "POST") return missing();
    if (Object.keys(input).some((key) => !["base", "section", "body", "restore"].includes(key))) return strict("base, section, body and restore");
    const { section, body, restore } = input;
    if (typeof base !== "number" || !Number.isInteger(base) || base < 1) return invalid("base is the latest revision you saw");
    const editing = section !== undefined || body !== undefined;
    if (editing === (restore !== undefined)) return invalid("send section and body, or restore");
    if (editing && (typeof section !== "string" || !REPORT_SECTIONS.includes(section as ReportSectionKey) || typeof body !== "string")) {
      return invalid("section names one of the report's sections and body is its text");
    }
    if (restore !== undefined && (typeof restore !== "number" || !Number.isInteger(restore) || restore < 1)) return invalid("restore is a revision number");
    if (thread.archived) return conflict("the thread is archived: its reports are read-only");
    if (entry.job?.state === "pending") return reportError("report_busy", "the report is being written; wait or stop it first");
    if (base !== latest || !latest) return stale();
    const current = entry.revisions[latest - 1];
    let next: Omit<ReportContent, "number" | "created_at">;
    if (editing) {
      const text = (body as string).trim();
      if (current.sections.find((s) => s.key === section)?.body === text) return ok(view(entry));
      next = { kind: "edited", section: section as ReportSectionKey, basis: current.basis,
        sections: current.sections.map((s) => (s.key === section ? { key: s.key, body: text } : s)) };
    } else {
      const from = entry.revisions[(restore as number) - 1];
      if (!from) return missing();
      if (from.number === latest) return ok(view(entry));
      next = { kind: "restored", restored_from: from.number, sections: structuredClone(from.sections), basis: structuredClone(from.basis) };
    }
    if (bytes(next.sections.map((s) => s.body).join("")) > MAX_BYTES) return invalid("the report is longer than 64 KiB");
    if (latest >= MAX_REVISIONS) return reportError("revisions_full", `a report keeps at most ${MAX_REVISIONS} revisions`);
    // A change clears a failed job's notice.
    delete entry.job;
    settle(thread, entry, next);
    return ok(view(entry), 201);
  }

  return {
    route,
    /** Whether a submission key names a report the thread no longer holds. */
    gone(owner: string, thread: AgentThreadView, key: string): boolean {
      const report = reportOfKey(key);
      return report !== null && !reportsOf(owner, thread).has(report);
    },
    /**
     * A scheduled run's answer: the next revision of its report, or a new
     * report without one (deleted, or full). null when the thread is full.
     */
    saveScheduled(owner: string, thread: AgentThreadView, id: string | undefined, draft: MockReportDraft, run?: ChatRun): { id: string; revision: number } | null {
      const reports = reportsOf(owner, thread);
      let entry = id ? reports.get(id) : undefined;
      if (!entry || entry.revisions.length >= MAX_REVISIONS) {
        if (reports.size >= MAX_REPORTS) return null;
        const now = deps.nowIso();
        entry = { id: reportId(), clientId: `schedule-${now}`, title: draft.title, created_at: now, updated_at: now, revisions: [] };
        reports.set(entry.id, entry);
      }
      settle(thread, entry, { kind: "generated", sections: orderedSections(draft.sections), basis: draft.basis, ...wrote(run) }, draft.title);
      return { id: entry.id, revision: entry.revisions.length };
    },
    /** The thread was deleted: its reports go with it. */
    drop(owner: string, thread: string) {
      for (const entry of owners.get(owner)?.get(thread)?.values() ?? []) if (entry.job?.timer) clearTimeout(entry.job.timer);
      owners.get(owner)?.delete(thread);
    },
    dropOwner(owner: string) {
      for (const thread of owners.get(owner)?.keys() ?? []) this.drop(owner, thread);
      owners.delete(owner);
    },
  };
}

/* ── Demo content ─────────────────────────────────────────────────────── */

/** The demo's reports: made-up ids in the server's form. */
export const DEMO_ORDERS_REPORT = "rpt_0de000000000000000000a01";
export const DEMO_WEEK_REPORT = "rpt_0de000000000000000000b02";
export const DEMO_SCHEDULED_REPORT = "rpt_0de000000000000000000c03";

const ORDERS_SECTIONS: ReportSection[] = [
  { key: "summary", body: "North sold the most units in January and February: **27 units** for 3,262.25 in revenue [file: orders-demo.csv, rows 1, 5]. Two of the six rows miss a value, so the totals cover 54 units over five rows." },
  { key: "evidence", body: [
    "- North: 12 units in January and 15 in February [file: orders-demo.csv, rows 1, 5].",
    "- South: 20 units for 2,400.50 [file: orders-demo.csv, row 2].",
    "- East has revenue (620.00) but no units, and West has units (7) but no revenue [file: orders-demo.csv, rows 3-4].",
    "- The conversation: one question about the top region, answered from the attached file.",
  ].join("\n") },
  { key: "tables", body: "| Region | Units | Revenue |\n| --- | ---: | ---: |\n| North | 27 | 3,262.25 |\n| South | 20 | 2,400.50 |\n| West | 7 | (missing) |\n| East | (missing) | 620.00 |" },
  { key: "uncertainties", body: [
    "- Missing evidence: East's units and West's revenue are empty in the file, so neither is in the totals.",
    "- Time range: January and February only; the file has no later month.",
    "- The file is a demo export; nothing checks it against the order system.",
  ].join("\n") },
  { key: "actions", body: [
    "1. **Fill in the missing East and West values**",
    "   Ask whoever keeps the order export for East's units and West's revenue in January and February.",
    "   - Done when: every region has units and revenue for both months.",
    "2. **Compare North with last year**",
    "   Add last year's January and February rows so the lead can be read as growth or as normal.",
    "   - Done when: the table shows both years side by side.",
  ].join("\n") },
];

function answered(thread: AgentThreadView) {
  return sentHistory(thread.messages).filter((message) => message.role === "assistant");
}

function basisOf(thread: AgentThreadView, files: string[]): ReportBasis {
  const answers = answered(thread);
  const first = thread.messages[0]?.created_at;
  const last = answers.at(-1)?.created_at;
  const work = thread.messages.flatMap((message) => (message.sources ? [message.sources] : []));
  return {
    turns: answers.length,
    ...(first && last ? { from: first, to: last } : {}),
    ...(files.length ? { files: files.map((name) => ({ name, kind: name.endsWith(".csv") ? "csv" as const : "text" as const, included: name.endsWith(".csv") ? "all rows, 1-6" : "all lines, 1-40" })) } : {}),
    ...(work.length ? { work } : {}),
  };
}

function firstSentence(text: string): string {
  const plain = text.replace(/\s+/g, " ").trim();
  const end = plain.search(/[.!?](\s|$)/);
  return end > 0 ? plain.slice(0, end + 1) : plain.slice(0, 200);
}

/** What the demo writes for a thread: the orders report for the file thread, else one from the conversation. */
export function writeDemoReport(thread: AgentThreadView, files: string[], ordersThread: string): MockReportDraft {
  if (thread.id === ordersThread) {
    return { title: "Regional orders, January and February", sections: structuredClone(ORDERS_SECTIONS), basis: basisOf(thread, files) };
  }
  const answers = answered(thread);
  const questions = thread.messages.filter((message) => message.role === "user");
  const table = answers.map((answer) => /(^\|.*\|\s*$\n?)+/m.exec(answer.content)?.[0]).find(Boolean) ?? "";
  const lastAnswer = answers.at(-1)?.content ?? "";
  const evidence = questions.slice(0, 4).map((question, index) =>
    `- ${firstSentence(question.content)} ${answers[index] ? firstSentence(answers[index].content) : "No answer yet."}`).join("\n");
  return {
    title: thread.title,
    sections: [
      { key: "summary", body: lastAnswer.split(/\n\s*\n/)[0].trim().slice(0, 600) },
      { key: "evidence", body: evidence },
      { key: "tables", body: table.trim() },
      { key: "uncertainties", body: [
        files.length ? "" : "- Missing evidence: the answers rest on the conversation alone; no file or Work record backs them.",
        "- The demo agent wrote this report; check each figure before you share it.",
      ].filter(Boolean).join("\n") },
      { key: "actions", body: [
        "1. **Check the answers against a source**",
        "   Confirm the figures above with the people or records they come from.",
        "   - Done when: each figure has a source or is marked unconfirmed.",
      ].join("\n") },
    ],
    basis: basisOf(thread, files),
  };
}

/** What a scheduled run writes in the demo: figures per project, and what was left out. */
export function writeScheduledDemoReport(question: string, used: TurnSources | undefined, text: string): MockReportDraft {
  const waiting = used?.projects.reduce((sum, p) => sum + (p.counts?.waiting ?? 0), 0) ?? 0;
  const lost = used?.dropped?.length ?? 0;
  const left = lost ? ` ${lost === 1 ? "One attached project was" : `${lost} attached projects were`} left out: you no longer have access.` : "";
  const range = used ? `${used.window.from} to ${used.window.to}` : "";
  const figures = (used?.projects ?? []).map((p) =>
    `**${p.name}** had ${p.counts?.issues_opened ?? 0} issues opened, ${p.counts?.issues_closed ?? 0} closed and ${p.counts?.tasks_created ?? 0} tasks started`);
  return {
    title: used ? `What changed, ${range}` : firstSentence(question),
    sections: [
      { key: "summary", body: used ? `${figures.join(". ") || "No attached project could be read"}. ${waiting} ${waiting === 1 ? "item waits" : "items wait"} on you.${left}` : firstSentence(text) },
      { key: "evidence", body: used ? text.split("\n").slice(2, -2).join("\n").trim() : text },
      { key: "tables", body: "" },
      { key: "uncertainties", body: [
        used ? `- Time range: ${range} (${used.window.timezone}).` : "- Missing evidence: no file or Work record backs this answer.",
        ...(lost ? ["- Missing evidence: a project you can no longer open is not part of this report."] : []),
      ].join("\n") },
      { key: "actions", body: waiting ? "1. **Answer what waits on you**\n   The oldest questions and reviews hold up the most work.\n   - Done when: nothing in these projects waits on you." : "" },
    ],
    basis: { turns: 0, ...(used ? { work: [used] } : {}) },
  };
}

/** A section rewritten as asked: shorter when asked, else noted as checked again. */
export function refineDemoSection(_key: ReportSectionKey, body: string, instruction: string): string {
  if (/short|brief|concise|one sentence/i.test(instruction)) return firstSentence(body) || body;
  return `${body.trim()}\n\nChecked again as asked (“${instruction.slice(0, 120)}”): nothing in the conversation changes this.`;
}

/** The report a demo thread's scheduled run saved, from what the run read. */
export function seedScheduledReport(thread: AgentThreadView, text: (used: TurnSources) => string): MockReportSeed[] {
  const run = thread.messages.find((message) => message.schedule?.report_id);
  if (!run?.schedule?.report_id) return [];
  const { title, sections, basis } = writeScheduledDemoReport(run.content, run.sources, run.sources ? text(run.sources) : "");
  const minutesAgo = (Date.now() - Date.parse(run.created_at)) / 60_000;
  return [{ id: run.schedule.report_id, title, minutesAgo, revisions: [{ kind: "generated", sections, basis, minutesAgo }] }];
}

/** The reports the demo's threads start with. */
export function seedDemoReports(thread: AgentThreadView, ordersThread: string, weekThread: string, files: string[]): MockReportSeed[] {
  if (thread.id === ordersThread) {
    return [{
      id: DEMO_ORDERS_REPORT, title: "Regional orders, January and February", minutesAgo: 80,
      revisions: [{ kind: "generated", sections: structuredClone(ORDERS_SECTIONS), basis: basisOf(thread, files), minutesAgo: 80 }],
    }];
  }
  if (thread.id !== weekThread) return [];
  const record = thread.messages.find((message) => message.sources)?.sources;
  if (!record) return [];
  // Vault was readable when the report was written; the demo person no
  // longer reaches it, so it comes back as out of reach, names and links gone.
  const stored: TurnSources = structuredClone(record);
  stored.projects = [...stored.projects.filter((p) => p.id !== "prj_mock_vault"), {
    id: "prj_mock_vault", name: "Vault", access: "ok",
    counts: { issues_opened: 1, issues_closed: 0, status_changes: 2, tasks_created: 0, waiting: 1 },
    cites: { "VLT-4": "iss_mock_vault_4" },
  }];
  stored.dropped = (stored.dropped ?? []).filter((d) => d.id !== "prj_mock_vault");
  const lines = stored.projects.filter((p) => p.id !== "prj_mock_vault").map((p) => {
    const cites = Object.keys(p.cites ?? {}).filter((cite) => !cite.startsWith("task:")).slice(0, 2);
    return `- ${p.name}: ${p.counts?.issues_opened ?? 0} issues opened, ${p.counts?.issues_closed ?? 0} closed${cites.length ? ` ${cites.map((c) => `[${c}]`).join(" ")}` : ""}.`;
  });
  const basis: ReportBasis = { turns: 1, from: thread.messages[0].created_at, to: thread.messages.at(-1)!.created_at, work: [stored] };
  const range = `${record.window.from} to ${record.window.to}`;
  return [{
    id: DEMO_WEEK_REPORT, title: "What changed this week", minutesAgo: 70,
    revisions: [{
      kind: "generated", minutesAgo: 70, basis,
      sections: [
        { key: "summary", body: `Work moved in every project from ${range}. One security review in Vault waits on you [VLT-4].` },
        { key: "evidence", body: [...lines, "- Vault: the security review is waiting on you [VLT-4]."].join("\n") },
        { key: "tables", body: "" },
        { key: "uncertainties", body: [
          `- Time range: ${range} (${record.window.timezone}).`,
          "- Missing evidence: usage cost is not recorded for every run, so no cost is given.",
        ].join("\n") },
        { key: "actions", body: [
          "1. **Answer the Vault security review**",
          "   It has waited longest of everything on you this week.",
          "   - Done when: the review has your answer.",
        ].join("\n") },
      ],
    }],
  }];
}
