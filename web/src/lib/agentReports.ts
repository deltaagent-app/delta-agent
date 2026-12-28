import type { ReportBasis, ReportSection, ReportSectionKey, TurnSourceProject, TurnSources } from "./api";

/*
 * A private report of an Agent thread, as pure state: the Markdown it is
 * copied and exported as, its file name, where its citations point and what
 * it rests on. No React, no i18n and no storage, so node --test imports it
 * (scripts/agentReports.test.mjs); pages/agent/ReportPane.tsx renders it.
 */

/** A report's sections in their order, as the server keeps them. */
export const REPORT_SECTIONS: readonly ReportSectionKey[] = ["summary", "evidence", "tables", "uncertainties", "actions"];

/** A report's address: inside its thread, so it is never a project's. */
export function reportHref(thread: string, report: string): string {
  return `/agent/${encodeURIComponent(thread)}/reports/${encodeURIComponent(report)}`;
}

/** Every section in the report's order, an absent one empty. */
export function orderedSections(sections: readonly ReportSection[] | undefined): ReportSection[] {
  const byKey = new Map((sections ?? []).map((section) => [section.key, section.body]));
  return REPORT_SECTIONS.map((key) => ({ key, body: byKey.get(key) ?? "" }));
}

/** One section as Markdown under its heading; an empty one is its heading alone. */
export function sectionMarkdown(heading: string, body: string): string {
  const text = body.trim();
  return text ? `## ${heading}\n\n${text}\n` : `## ${heading}\n`;
}

/**
 * The whole report as Markdown, exactly as copied and exported: its title,
 * then each section that has text under its heading. Raw HTML in a body
 * stays text: the app never renders it, and whoever opens the file decides.
 */
export function reportMarkdown(
  title: string,
  sections: readonly ReportSection[],
  heading: (key: ReportSectionKey) => string,
): string {
  const parts = [`# ${title.trim() || heading("summary")}\n`];
  for (const section of orderedSections(sections)) {
    if (section.body.trim()) parts.push(sectionMarkdown(heading(section.key), section.body));
  }
  return parts.join("\n");
}

/** A file name for the export: the title's words, lower case, at most 80 characters. */
export function reportFileName(title: string, revision?: number): string {
  const slug = title
    .normalize("NFKD")
    .replace(/[\u0300-\u036f]/g, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 80)
    .replace(/-+$/g, "");
  const name = slug || "report";
  return revision ? `${name}-r${revision}.md` : `${name}.md`;
}

/**
 * One record of the Work sources a revision rests on, for citation links
 * and the "Based on" line: each project once, in the order first read,
 * with the newest record's state and the citations of every record, a
 * newer record's citation winning. Projects the reader no longer reaches
 * arrive without citations (the server checks on every read), so their
 * references stay plain text.
 */
export function basisSources(work: readonly TurnSources[] | undefined): TurnSources | undefined {
  if (!work?.length) return undefined;
  const ordered = [...work].sort((a, b) => a.generated_at.localeCompare(b.generated_at));
  const newest = ordered[ordered.length - 1];
  const projects = new Map<string, TurnSourceProject>();
  for (const record of ordered) {
    for (const project of record.projects) {
      const seen = projects.get(project.id);
      const cites = seen?.cites || project.cites ? { ...seen?.cites, ...project.cites } : undefined;
      projects.set(project.id, { ...project, cites });
    }
  }
  return { ...newest, projects: [...projects.values()] };
}

/** What a revision says about its own sources, for the "Based on" block. */
export interface BasisSummary {
  turns: number;
  omitted: number;
  from?: string;
  to?: string;
  /** Files read, and whether each is still attached to the thread. */
  files: { name: string; kind: "csv" | "text"; included: string; truncated: boolean; attached: boolean }[];
  /** Work projects the reader no longer reaches, or that are gone. */
  unreachable: number;
  deleted: number;
  /** Projects a record left out (budget, access, archive). */
  dropped: number;
  truncated: boolean;
}

export function basisSummary(basis: ReportBasis | undefined, attached: ReadonlySet<string>): BasisSummary {
  const work = basis?.work ?? [];
  const projects = work.flatMap((record) => record.projects);
  return {
    turns: basis?.turns ?? 0,
    omitted: basis?.omitted ?? 0,
    from: basis?.from,
    to: basis?.to,
    files: (basis?.files ?? []).map((file) => ({
      name: file.name,
      kind: file.kind,
      included: file.included,
      truncated: Boolean(file.truncated),
      attached: attached.has(file.name),
    })),
    unreachable: new Set(projects.filter((p) => p.access === "no_access").map((p) => p.id)).size,
    deleted: new Set(projects.filter((p) => p.access === "missing").map((p) => p.id)).size,
    dropped: new Set(work.flatMap((record) => (record.dropped ?? []).map((d) => d.id))).size,
    truncated: work.some((record) => record.truncated || record.projects.some((p) => p.truncated)),
  };
}

/** True when the summary has something a reader should weigh: a source gone, cut or left out. */
export function basisGaps(summary: BasisSummary): boolean {
  return summary.omitted > 0 || summary.unreachable > 0 || summary.deleted > 0 || summary.dropped > 0 ||
    summary.truncated || summary.files.some((file) => file.truncated || !file.attached);
}

/** Lines the report marks as missing evidence ("Missing evidence: …"), for the uncertainty count. */
export function missingEvidence(sections: readonly ReportSection[]): string[] {
  const out: string[] = [];
  for (const section of sections) {
    for (const line of section.body.split("\n")) {
      const match = /^\s*(?:[-*]\s+|\d+[.)]\s+)?(?:\*\*|__)?missing evidence(?:\*\*|__)?\s*:?(?:\*\*|__)?\s*(.+)$/i.exec(line);
      if (match && match[1].trim()) out.push(match[1].replace(/^\*\*|\*\*$/g, "").trim());
    }
  }
  return out;
}
