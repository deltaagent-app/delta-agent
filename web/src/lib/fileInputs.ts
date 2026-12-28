/*
 * Private file inputs of an Agent thread: what a reply cites, and copying
 * a preview without a spreadsheet evaluating it. Pure, so the node tests
 * import it directly.
 */

/** A reply's reference to a file: [file: NAME, rows N-M] or [file: NAME]. */
export interface FileCitation {
  name: string;
  unit?: "rows" | "lines";
  /** Inclusive ranges, sorted, overlapping or adjacent ones merged. */
  ranges: [number, number][];
}

// Linear on any reply: a bounded body, split with string operations, since
// a name may hold commas ("sales, 2025.csv").
const CITATION = /\[file:([^\]\n]{1,300})\]/gi;
const UNIT = /^(rows?|lines?)\s+([0-9][0-9\s,–—-]*)$/i;
const UNIT_WORD = /^(rows?|lines?)\b/i;

/** A citation's body as name, unit and ranges; null when its ranges are not numbers. */
function splitCitation(body: string): { name: string; unit?: string; spec?: string } | null {
  for (let comma = body.lastIndexOf(","); comma > 0; comma = body.lastIndexOf(",", comma - 1)) {
    const rest = body.slice(comma + 1).trim();
    const unit = UNIT.exec(rest);
    if (unit) return { name: body.slice(0, comma).trim(), unit: unit[1], spec: unit[2] };
    if (UNIT_WORD.test(rest)) return null;
  }
  return { name: body.trim() };
}

/** The files and rows a reply says it relies on, each once, in order. */
export function fileCitations(content: string): FileCitation[] {
  const seen = new Map<string, FileCitation>();
  for (const match of content.matchAll(CITATION)) {
    const split = splitCitation(match[1]);
    if (!split?.name) continue;
    const name = split.name;
    const unit = split.unit ? (split.unit.toLowerCase().startsWith("row") ? "rows" : "lines") : undefined;
    const ranges: [number, number][] = [];
    for (const part of (split.spec ?? "").split(",")) {
      const [from, to] = part.split(/[–—-]/).map((value) => Number.parseInt(value.trim(), 10));
      if (!Number.isFinite(from) || from < 1) continue;
      const end = Number.isFinite(to) && to >= from ? to : from;
      ranges.push([from, end]);
    }
    const key = `${name}\u0000${unit ?? ""}`;
    const prior = seen.get(key);
    if (prior) {
      prior.ranges.push(...ranges);
      continue;
    }
    if (!unit) {
      // A citation of the whole file adds nothing beside one of its rows.
      if ([...seen.values()].some((c) => c.name === name)) continue;
    } else {
      seen.delete(`${name}\u0000`);
    }
    seen.set(key, { name, unit, ranges });
  }
  return [...seen.values()].map((citation) => ({ ...citation, ranges: mergeRanges(citation.ranges) }));
}

/** Ranges sorted, with overlapping or adjacent ones joined: 1–5 and 2 is 1–5. */
function mergeRanges(ranges: [number, number][]): [number, number][] {
  const merged: [number, number][] = [];
  for (const [from, to] of [...ranges].sort((a, b) => a[0] - b[0] || a[1] - b[1])) {
    const last = merged.at(-1);
    if (last && from <= last[1] + 1) last[1] = Math.max(last[1], to);
    else merged.push([from, to]);
  }
  return merged;
}

/** The first row or line a citation points at, for Inspect to start from. */
export function citationStart(citation: FileCitation): number {
  return citation.ranges.length ? Math.min(...citation.ranges.map(([from]) => from)) : 1;
}

const PLAIN_NUMBER = /^[+-]?\d+(?:[.,]\d+)?$/;

/**
 * Whether a spreadsheet would read the cell as a formula: it starts with
 * =, +, -, @, a tab or a carriage return, and is not just a signed number.
 */
export function isFormulaLike(cell: string): boolean {
  let value = cell.trim() || cell;
  // A paste strips the quotes around a cell: "=1+1" still runs.
  const unquoted = value.replace(/^"+|"+$/g, "").trim();
  if (unquoted && unquoted !== value) value = unquoted;
  if (!value || !"=+-@\t\r".includes(value[0])) return false;
  return !PLAIN_NUMBER.test(value.trim());
}

/** A cell made safe to paste into a spreadsheet: text stays text. */
export function neutraliseCell(cell: string): string {
  const flat = cell.replace(/[\t\r\n]+/g, " ");
  return isFormulaLike(cell) ? `'${flat}` : flat;
}

/** Tab-separated text of a preview, every cell neutralised. */
export function previewTsv(header: readonly string[] | undefined, rows: readonly (readonly string[])[]): string {
  const lines = header?.length ? [header, ...rows] : rows;
  return lines.map((row) => row.map(neutraliseCell).join("\t")).join("\n");
}

/** A workbook sheet as file_sheet_required offers it. */
export interface SheetOption {
  name: string;
  hidden?: boolean;
  rows: number;
  columns: number;
  too_large?: boolean;
}

/** Whether a sheet can be attached: it holds a value and fits. */
export function sheetAttachable(sheet: SheetOption): boolean {
  return sheet.rows > 0 && !sheet.too_large;
}

/**
 * The sheet a choice starts on: the one asked for when it is there, else
 * the first visible sheet that can be attached, else any that can.
 */
export function defaultSheet(sheets: readonly SheetOption[], asked?: string): string | undefined {
  const usable = sheets.filter(sheetAttachable);
  return (
    usable.find((s) => s.name === asked)?.name ?? usable.find((s) => !s.hidden)?.name ?? usable[0]?.name
  );
}
