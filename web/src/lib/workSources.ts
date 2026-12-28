import type { SourcePreset, SourceRange, TurnSources } from "./api";

/* Pure helpers for Work sources in the Agent chat: no React, no i18n, so
   node --test can import them (scripts/workSources.test.mjs). */

/** The server's caps on one selection (contracts/api.md, Work sources). */
export const MAX_SOURCE_PROJECTS = 10;
export const MAX_SOURCE_RANGE_DAYS = 366;

/** The presets in the order the picker offers them. */
export const SOURCE_PRESETS: readonly SourcePreset[] = ["this_week", "last_week", "last_7_days", "today", "last_30_days", "custom"];

/** Today as YYYY-MM-DD in a zone; the browser's day for an unknown zone. */
export function dayIn(now: Date, timeZone: string): string {
  const parts = (zone: string | undefined) =>
    new Intl.DateTimeFormat("en-CA", { timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit" }).format(now);
  try {
    return parts(timeZone || undefined);
  } catch {
    return parts(undefined);
  }
}

/** Why a custom range cannot be sent, or "" when it can. */
export function customRangeProblem(from: string | undefined, to: string | undefined): "" | "missing" | "order" | "long" {
  const day = /^\d{4}-\d{2}-\d{2}$/;
  if (!from || !to || !day.test(from) || !day.test(to)) return "missing";
  const lo = Date.parse(`${from}T00:00:00Z`);
  const hi = Date.parse(`${to}T00:00:00Z`);
  if (Number.isNaN(lo) || Number.isNaN(hi)) return "missing";
  if (lo > hi) return "order";
  return (hi - lo) / 86_400_000 + 1 > MAX_SOURCE_RANGE_DAYS ? "long" : "";
}

/** The range to send: a preset alone, or a custom one with its days. */
export function sourceRange(preset: SourcePreset, timezone: string, from?: string, to?: string): SourceRange {
  return preset === "custom" ? { preset, timezone, from, to } : { preset, timezone };
}

/** Where a cited record opens, and the Work project it belongs to. */
export interface CiteTarget {
  projectId: string;
  href: string;
  kind: "issue" | "task";
}

/**
 * The records a turn's sources let a reply link to. A project the reader
 * no longer reaches comes back without cites, so its references stay text.
 */
export function citeTargets(sources: TurnSources | undefined): Map<string, CiteTarget> {
  const out = new Map<string, CiteTarget>();
  for (const project of sources?.projects ?? []) {
    if (project.access !== "ok") continue;
    for (const [cite, id] of Object.entries(project.cites ?? {})) {
      if (id.startsWith("iss_")) {
        out.set(cite, { projectId: project.id, href: `/issues/${encodeURIComponent(id)}`, kind: "issue" });
      } else if (id.startsWith("tsk_")) {
        out.set(cite, { projectId: project.id, href: `/tasks/${encodeURIComponent(id)}`, kind: "task" });
      }
    }
  }
  return out;
}

/** The fragment a linked citation carries; the chat renders it as a record link. */
export const CITE_HREF = "#cite=";

export function citeOf(href: string | undefined): string | null {
  if (!href?.startsWith(CITE_HREF)) return null;
  try {
    return decodeURIComponent(href.slice(CITE_HREF.length));
  } catch {
    return null;
  }
}

const BRACKETED = /(^|[^!\]\\])\[([^[\]\n]{1,200})\](?![([:])/g;

/** A reference by record id ([task:tsk_…], [issue:iss_…]) rather than by identifier. */
const RECORD_CITE = /^(?:task:tsk|issue:iss)_[A-Za-z0-9]+$/;

/** Words for a record-id reference the reader cannot open, so no raw id shows. */
export interface HiddenCiteLabels {
  task: string;
  issue: string;
}

function linkLine(line: string, known: ReadonlyMap<string, unknown>, hidden?: HiddenCiteLabels): string {
  const plain = (part: string) =>
    hidden && RECORD_CITE.test(part) ? (part.startsWith("task:") ? hidden.task : hidden.issue) : undefined;
  return line.replace(BRACKETED, (match, before: string, inner: string) => {
    const parts = inner.split(/\s*[,;]\s*/);
    if (!parts.some((part) => known.has(part) || plain(part))) return match;
    const linked = parts.map((part) =>
      known.has(part) ? `[${part}](${CITE_HREF}${encodeURIComponent(part)})` : plain(part) ?? part,
    );
    return `${before}[${linked.join(", ")}]`;
  });
}

/**
 * Turns [ABC-12] and [ABC-12, task:tsk_ab12cd] outside code into links for
 * the records it knows; anything else, a hidden record included, stays text.
 * With `hidden`, a record-id reference it cannot link reads as that word
 * ("task") rather than the raw id.
 */
export function linkCitations(content: string, known: ReadonlyMap<string, unknown>, hidden?: HiddenCiteLabels): string {
  if ((!known.size && !hidden) || !content.includes("[")) return content;
  let fence: string | null = null;
  return content
    .split("\n")
    .map((line) => {
      const marker = line.match(/^ {0,3}(`{3,}|~{3,})/)?.[1];
      if (fence) {
        if (marker && marker[0] === fence[0] && marker.length >= fence.length) fence = null;
        return line;
      }
      if (marker) {
        fence = marker;
        return line;
      }
      if (/^( {4}|\t)/.test(line)) return line;
      // Inline code keeps its brackets: only the text between spans changes.
      return line
        .split(/(`+[^`]*`+)/)
        .map((piece, index) => (index % 2 ? piece : linkLine(piece, known, hidden)))
        .join("");
    })
    .join("\n");
}
