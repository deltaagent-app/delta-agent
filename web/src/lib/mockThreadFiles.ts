import type {
  AgentFile,
  AgentFileColumn,
  AgentFileProblem,
  AgentFileProfile,
  AgentFileSheet,
  AgentFileView,
  AgentMessage,
  AgentThreadView,
} from "./api";
import type { MockMethod, MockResponse } from "./mock";
import type { MockReplyPlan } from "./mockThreads";

/*
 * Private thread files in the demo (npm run dev:mock). A small stand-in for
 * internal/datafile: it sniffs the content, profiles a CSV and refuses what
 * the server refuses, closely enough to show every state of the UI. The
 * server's parser is the one that counts.
 */

export const MOCK_FILE_LIMITS = { max_bytes: 1 << 20, max_files: 5, max_rows: 20_000, max_columns: 50 };

interface Stored extends AgentFile {
  text: string;
}

type Read =
  | { file: Omit<Stored, "id" | "name" | "created_at" | "size">; sheet?: string }
  | { refuse: [number, string, string]; details?: { sheet?: string; sheets: AgentFileSheet[] } };

function signature(head: number[]): string | null {
  const starts = (...bytes: number[]) => bytes.every((b, i) => head[i] === b);
  if (starts(0xff, 0xfe) || starts(0xfe, 0xff)) return "utf16";
  if (starts(0x25, 0x50, 0x44, 0x46)) return "pdf";
  if (starts(0x89, 0x50, 0x4e, 0x47) || starts(0xff, 0xd8, 0xff) || starts(0x47, 0x49, 0x46, 0x38)) return "image";
  if (starts(0xd0, 0xcf, 0x11, 0xe0)) return "spreadsheet";
  if (starts(0x1f, 0x8b)) return "archive";
  if (starts(0x50, 0x4b, 0x03, 0x04)) return "zip";
  return null;
}

const REFUSALS: Record<string, string> = {
  empty: "the file is empty",
  binary: "only CSV, plain text and .xlsx, .xls or .ods workbooks are supported, and this is binary content",
  not_utf8: "the file is not UTF-8 text: save it as UTF-8 and attach it again",
  utf16: "the file is UTF-16 text: save it as UTF-8 and attach it again",
  spreadsheet:
    "this workbook cannot be read: binary (.xlsb), password-protected, damaged and Excel 95 or older workbooks are not supported; save it without a password as .xlsx, .xls or .ods, or export the sheet as CSV",
  pdf: "only CSV, plain text and .xlsx, .xls or .ods workbooks are supported, and this is pdf content",
  image: "only CSV, plain text and .xlsx, .xls or .ods workbooks are supported, and this is image content",
  archive: "only CSV, plain text and .xlsx, .xls or .ods workbooks are supported, and this is archive content",
};

/*
 * The demo cannot parse a workbook, so every .xlsx, .xls or .ods upload stands
 * for this made-up one: two order sheets, notes, a hidden archive and an
 * empty sheet, read as the server reads a sheet (its CSV export).
 */
const DEMO_SHEETS: { name: string; hidden?: boolean; text: string; problems?: AgentFileProblem[] }[] = [
  {
    name: "Q1 orders",
    text: "region,month,units,revenue\nNorth,2026-01-01,12,1450\n,2026-02-01,15,1812.25\nSouth,2026-01-01,9,1080.5\nEast,2026-03-01,4,#DIV/0!\n",
    problems: [{ code: "merged_cells", count: 1, cell: "A2" }, { code: "error_cells", count: 1, cell: "D5" }],
  },
  { name: "Q2 orders", text: "region,month,units,revenue\nNorth,2026-04-01,10,1210\nWest,2026-05-01,6,702.4\n" },
  { name: "Notes", text: "Note\nDemo figures, made up for the preview.\n" },
  { name: "Archive", hidden: true, text: "region,units\nNorth,3\n" },
  { name: "Empty", text: "" },
];

function sheetSize(text: string): { rows: number; columns: number } {
  const lines = text ? text.replace(/\n$/, "").split("\n") : [];
  return { rows: lines.length, columns: lines.length ? lines[0].split(",").length : 0 };
}

/** One sheet of the demo workbook, or file_sheet_required with the sheets. */
function readMockSheet(workbook: "xlsx" | "xls" | "ods", sheet: string | undefined): Read {
  const found = DEMO_SHEETS.find((s) => s.name === sheet);
  if (!found) {
    const sheets = DEMO_SHEETS.map((s) => ({ name: s.name, ...(s.hidden ? { hidden: true } : {}), ...sheetSize(s.text) }));
    const asked = sheet ? `the workbook has no sheet named "${sheet}"` : `the workbook has ${sheets.length} sheets`;
    return {
      refuse: [422, "file_sheet_required", `${asked}: send the sheet field with one of them`],
      details: { ...(sheet ? { sheet } : {}), sheets },
    };
  }
  if (!found.text) return { refuse: [415, "file_empty", `sheet "${found.name}" is empty`] };
  const bytes = new TextEncoder().encode(found.text);
  const read = readMockFile(`${found.name}.csv`, bytes.length, Array.from(bytes.subarray(0, 16)), found.text);
  if (!("file" in read)) return read;
  const problems = [...read.file.profile.problems, ...(found.problems ?? [])];
  return { file: { ...read.file, profile: { ...read.file.profile, problems, workbook, sheet: found.name } }, sheet: found.name };
}

/** RFC 4180 records with their starting line, quotes kept lenient. */
function records(text: string, comma: string): { cells: string[]; line: number; badQuote: boolean }[] {
  const out: { cells: string[]; line: number; badQuote: boolean }[] = [];
  let cells: string[] = [];
  let cell = "";
  let quoted = false;
  let line = 1;
  let start = 1;
  let badQuote = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quoted) {
      if (c === '"' && text[i + 1] === '"') {
        cell += '"';
        i++;
      } else if (c === '"') quoted = false;
      else {
        if (c === "\n") line++;
        cell += c;
      }
      continue;
    }
    if (c === '"' && cell === "") quoted = true;
    else if (c === '"') {
      badQuote = true;
      cell += c;
    } else if (c === comma) {
      cells.push(cell);
      cell = "";
    } else if (c === "\n" || c === "\r") {
      if (c === "\r" && text[i + 1] === "\n") i++;
      cells.push(cell);
      if (cells.length > 1 || cells[0] !== "") out.push({ cells, line: start, badQuote });
      cells = [];
      cell = "";
      badQuote = false;
      line++;
      start = line;
    } else cell += c;
  }
  if (quoted) badQuote = true;
  if (cell !== "" || cells.length) {
    cells.push(cell);
    out.push({ cells, line: start, badQuote });
  }
  return out;
}

function sniff(text: string): string | null {
  let best: string | null = null;
  let bestShare = 0;
  for (const comma of [",", ";", "\t"]) {
    const sample = records(text, comma).slice(0, 50);
    if (sample.length < 2 || sample.filter((r) => r.cells.length > 1).length * 5 < sample.length * 4) continue;
    const widths = new Map<number, number>();
    for (const r of sample) widths.set(r.cells.length, (widths.get(r.cells.length) ?? 0) + 1);
    const [width, count] = [...widths].sort((a, b) => b[1] - a[1] || b[0] - a[0])[0];
    const share = count / sample.length;
    if (width >= 2 && share > bestShare) [best, bestShare] = [comma, share];
  }
  return bestShare >= 0.5 ? best : null;
}

const NUMBER = /^[+-]?\d+(?:\.\d+)?$/;
const DATE = /^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?)?$/;
const BOOLEAN = /^(?:true|false|yes|no)$/i;

function isFormula(cell: string): boolean {
  const trimmed = cell.trimStart();
  return trimmed !== "" && "=+-@".includes(trimmed[0]) && !NUMBER.test(trimmed.trim());
}

const THOUSANDS = /^[+-]?[1-9]\d{0,2}\.\d{3}$/;

/** Like the server: in a ; or tab file, 1.500 may be 1500 or 1.5. */
function ambiguous(present: string[], comma: string): boolean {
  const dotted = present.filter((v) => v.includes("."));
  return comma !== "," && dotted.length > 0 && present.every((v) => NUMBER.test(v)) && dotted.every((v) => THOUSANDS.test(v));
}

function column(name: string, values: string[], comma: string): AgentFileColumn {
  const present = values.map((v) => v.trim()).filter(Boolean);
  const out: AgentFileColumn = { name, type: "empty", count: present.length, missing: values.length - present.length };
  if (!present.length) return out;
  if (!ambiguous(present, comma) && present.every((v) => NUMBER.test(v))) {
    const scale = Math.max(...present.map((v) => v.split(".")[1]?.length ?? 0));
    const numbers = present.map(Number);
    const sum = numbers.reduce((a, b) => a + b, 0);
    const pick = (value: number) => present[numbers.indexOf(value)];
    return {
      ...out, type: "number", sum: sum.toFixed(scale), mean: (sum / numbers.length).toFixed(scale + 2),
      min: pick(Math.min(...numbers)), max: pick(Math.max(...numbers)),
    };
  }
  if (present.every((v) => DATE.test(v))) {
    const sorted = [...present].sort();
    return { ...out, type: "date", min: sorted[0], max: sorted.at(-1) };
  }
  const counts = new Map<string, number>();
  for (const v of present) counts.set(v, (counts.get(v) ?? 0) + 1);
  const top = [...counts].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).slice(0, 3).map(([value, count]) => ({ value, count }));
  return { ...out, type: present.every((v) => BOOLEAN.test(v)) ? "boolean" : "text", distinct: counts.size, top };
}

/** Reads an upload as the server would, near enough for the demo. */
export function readMockFile(name: string, size: number, head: number[], raw: string, sheet?: string): Read {
  const refuse = (code: string): Read => ({ refuse: [415, `file_${code}`, REFUSALS[code]] });
  if (size > MOCK_FILE_LIMITS.max_bytes) return { refuse: [413, "file_too_large", "the file is larger than 1048576 bytes"] };
  const kind = signature(head);
  if (kind === "zip") {
    if (/xl\/workbook\.bin/.test(raw)) return refuse("spreadsheet");
    if (/xl\/workbook\.xml/.test(raw)) return readMockSheet("xlsx", sheet);
    if (/opendocument\.spreadsheet/.test(raw)) return readMockSheet("ods", sheet);
    return refuse("archive");
  }
  // An .xls names its records' stream in UTF-16; other compound files have none.
  if (kind === "spreadsheet" && raw.includes([..."Workbook"].join("\0"))) return readMockSheet("xls", sheet);
  if (kind) return refuse(kind);
  const bom = raw.startsWith("\uFEFF");
  const text = bom ? raw.slice(1) : raw;
  if (text.includes("\u0000")) return refuse("binary");
  if (text.includes("\uFFFD")) return refuse("not_utf8");
  if (!text.trim()) return refuse("empty");
  const problems: AgentFileProblem[] = [];
  const tableName = /\.(csv|tsv)$/i.test(name);
  const comma = sniff(text);
  const base: AgentFileProfile = {
    delimiter: "", bom, has_header: false, lenient_quotes: false, rows: 0, rows_in_file: 0, columns_in_file: 0, lines: 0, problems,
  };
  if (!comma) {
    if (tableName) problems.push({ code: "read_as_text" });
    const lines = text.replace(/\r?\n$/, "").split(/\r?\n/).length;
    return { file: { kind: "text", text, profile: { ...base, lines } } };
  }
  if (!tableName) problems.push({ code: "read_as_table" });
  const all = records(text, comma);
  const [header, ...body] = all;
  const width = header.cells.length;
  const rows = body.slice(0, MOCK_FILE_LIMITS.max_rows);
  const ragged = rows.filter((r) => r.cells.length !== width);
  if (ragged.length) {
    problems.push({ code: "ragged_rows", count: ragged.length, row: rows.indexOf(ragged[0]) + 1, line: ragged[0].line, expected: width, got: ragged[0].cells.length });
  }
  const quote = all.find((r) => r.badQuote);
  if (quote) problems.unshift({ code: "bad_quotes", line: quote.line });
  if (body.length > rows.length) problems.push({ code: "rows_truncated", count: body.length, limit: MOCK_FILE_LIMITS.max_rows });
  if (!rows.length) problems.push({ code: "no_rows" });
  const formulas = rows.reduce((n, r) => n + r.cells.filter(isFormula).length, 0);
  if (formulas) problems.push({ code: "formula_cells", count: formulas });
  const columns = header.cells.map((cell, i) => column(cell.trim() || `column ${i + 1}`, rows.map((r) => r.cells[i] ?? ""), comma));
  const unclear = columns
    .filter((_, i) => ambiguous(rows.map((r) => (r.cells[i] ?? "").trim()).filter(Boolean), comma))
    .map((c) => c.name);
  if (unclear.length) problems.push({ code: "ambiguous_numbers", count: unclear.length, columns: unclear });
  return {
    file: {
      kind: "csv", text,
      profile: {
        ...base, delimiter: comma, has_header: true, lenient_quotes: Boolean(quote),
        rows: rows.length, rows_in_file: body.length, columns_in_file: width, columns,
      },
    },
  };
}

function view(file: Stored, start: number, limit: number): AgentFileView {
  const { text, ...summary } = file;
  if (file.kind === "text") {
    const lines = text.replace(/\r?\n$/, "").split(/\r?\n/);
    const window = lines.slice(start - 1, start - 1 + limit);
    return {
      ...structuredClone(summary),
      preview: { start, rows: window.map((line, i) => ({ n: start + i, line: start + i, text: line })), more: start - 1 + limit < lines.length },
    };
  }
  const [header, ...body] = records(text, file.profile.delimiter);
  const window = body.slice(start - 1, start - 1 + limit);
  return {
    ...structuredClone(summary),
    preview: {
      start,
      header: file.profile.columns?.map((c) => c.name) ?? header.cells,
      rows: window.map((r, i) => ({ n: start + i, line: r.line, cells: r.cells.map((c) => (c.length > 512 ? `${c.slice(0, 511)}…` : c)) })),
      more: start - 1 + limit < Math.min(body.length, file.profile.rows),
    },
  };
}

function freeName(taken: Set<string>, name: string): string {
  const dot = name.lastIndexOf(".");
  const [base, ext] = dot > 0 ? [name.slice(0, dot), name.slice(dot)] : [name, ""];
  let candidate = name;
  for (let n = 2; taken.has(candidate); n++) candidate = `${base} (${n})${ext}`;
  return candidate;
}

export function createThreadFilesMock(deps: {
  makeId(prefix: string): string;
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  /** Files a thread starts with (demo content), by thread id. */
  seed?(): Record<string, { name: string; text: string; minutesAgo: number }[]>;
}) {
  /** owner → thread → files, oldest first. */
  const owners = new Map<string, Map<string, Stored[]>>();
  const ok = (body: unknown, status = 200) => ({ status, body: structuredClone(body) });

  function threadFiles(owner: string, thread: string): Stored[] {
    let threads = owners.get(owner);
    if (!threads) {
      threads = new Map();
      for (const [id, files] of Object.entries(deps.seed?.() ?? {})) {
        threads.set(id, files.flatMap(({ name, text, minutesAgo }) => {
          const bytes = new TextEncoder().encode(text);
          const read = readMockFile(name, bytes.length, Array.from(bytes.subarray(0, 16)), text);
          if (!("file" in read)) return [];
          const created_at = new Date(Date.now() - minutesAgo * 60_000).toISOString();
          return [{ ...read.file, id: `tfl_${id}_${name.replace(/\W/g, "")}`, name, size: bytes.length, created_at }];
        }));
      }
      owners.set(owner, threads);
    }
    let files = threads.get(thread);
    if (!files) {
      files = [];
      threads.set(thread, files);
    }
    return files;
  }

  /** /api/threads/{thread}/files[/{file}] of a thread the owner has. */
  function route(owner: string, thread: string, archived: boolean, method: MockMethod, url: URL, input: Record<string, unknown>): {
    response: MockResponse;
    changed: boolean;
  } {
    const files = threadFiles(owner, thread);
    const fileId = url.pathname.split("/")[5];
    const missing = () => ({ response: deps.fail(404, "not_found", "File not found."), changed: false });
    if (!fileId && method === "GET") {
      return { response: ok({ files: files.map(({ text: _, ...f }) => f), limits: MOCK_FILE_LIMITS }), changed: false };
    }
    if (!fileId && method === "POST") {
      const name = typeof input.name === "string" ? input.name : "";
      const text = typeof input.text === "string" ? input.text : "";
      const size = typeof input.size === "number" ? input.size : text.length;
      const head = Array.isArray(input.head) ? (input.head as number[]) : [];
      const sheet = typeof input.sheet === "string" ? input.sheet : undefined;
      if (archived) return { response: deps.fail(409, "illegal_transition", "the thread is archived"), changed: false };
      const read = readMockFile(name, size, head, text, sheet);
      if ("refuse" in read) {
        const response = deps.fail(...read.refuse);
        if (read.details) (response.body as { error: Record<string, unknown> }).error.details = read.details;
        return { response, changed: false };
      }
      if (files.length >= MOCK_FILE_LIMITS.max_files) {
        return { response: deps.fail(409, "file_limit", "a thread holds at most 5 files: remove one first"), changed: false };
      }
      const tidy = (value: string) =>
        value.replace(/\[/g, "(").replace(/\]/g, ")").replace(/[\u0000-\u001f\u007f\u202a-\u202e\u2066-\u2069]/g, "").trim();
      const clean = tidy(name.split(/[\\/]/).pop() ?? "");
      const fallback = read.sheet ? "workbook" : read.file.kind === "csv" ? "file.csv" : "file.txt";
      const stored: Stored = {
        ...read.file, id: deps.makeId("tfl"), created_at: deps.nowIso(),
        // A sheet is stored as its CSV, named after the workbook and itself.
        size: read.sheet ? new TextEncoder().encode(read.file.text).length : size,
        name: freeName(new Set(files.map((f) => f.name)), `${clean || fallback}${read.sheet ? `: ${tidy(read.sheet)}` : ""}`),
      };
      files.push(stored);
      const { text: _, ...summary } = stored;
      return { response: ok(summary, 201), changed: true };
    }
    const index = files.findIndex((f) => f.id === fileId);
    if (index < 0 || url.pathname.split("/").length > 6) return missing();
    if (method === "DELETE") {
      files.splice(index, 1);
      return { response: ok({ id: fileId, deleted: true }), changed: true };
    }
    if (method !== "GET") return missing();
    const start = Number(url.searchParams.get("start") ?? 1);
    const limit = Number(url.searchParams.get("limit") ?? 50);
    if (!Number.isInteger(start) || !Number.isInteger(limit) || start < 1 || limit < 1 || limit > 200) {
      return { response: deps.fail(400, "invalid_input", "start from 1 and a limit of 1 to 200 rows"), changed: false };
    }
    return { response: ok(view(files[index], start, limit)), changed: false };
  }

  return {
    route,
    /** The thread is gone: so are its files. */
    drop: (owner: string, thread: string) => owners.get(owner)?.delete(thread),
    dropOwner: (owner: string) => owners.delete(owner),
    names: (owner: string, thread: string) => threadFiles(owner, thread).map((f) => f.name),
  };
}

/** The demo's thread with files: orders with a gap, returns with problems. */
export const MOCK_FILE_THREAD = "thr_demo_files";

const ORDERS = `region,month,units,revenue,shipped
North,2026-01,12,1450.00,yes
South,2026-01,9,1080.50,yes
East,2026-01,,620.00,no
West,2026-01,7,,yes
North,2026-02,15,1812.25,yes
South,2026-02,11,1320.00,no
`;

const RETURNS = `order,reason,amount
A-101,damaged,25.00
A-102,"wrong size",40.00
A-103,=SUM(A1:A3),10.00
A-104,late,15.00,extra
`;

export function seedMockThreadFiles(): Record<string, { name: string; text: string; minutesAgo: number }[]> {
  return {
    [MOCK_FILE_THREAD]: [
      { name: "orders-demo.csv", text: ORDERS, minutesAgo: 95 },
      { name: "returns-demo.csv", text: RETURNS, minutesAgo: 92 },
    ],
  };
}

const ORDERS_ANSWER = `North sold the most units across January and February: **27 units** (12 + 15) for 3,262.25 in revenue [file: orders-demo.csv, rows 1, 5].

| Region | Units | Revenue |
| --- | --- | --- |
| North | 27 | 3,262.25 |
| South | 20 | 2,400.50 |
| West | 7 | (missing) |
| East | (missing) | 620.00 |

Two values are missing, so East's units and West's revenue are not in the totals [file: orders-demo.csv, rows 3-4]. The file's total is 54 units over 5 rows with a value.`;

export function seedMockFileThread(): AgentThreadView {
  const at = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const messages: AgentMessage[] = [
    { seq: 1, turn: 1, role: "user", client_id: "files-1", content: "Which region sold the most units?", state: "completed", created_at: at(90) },
    { seq: 2, turn: 1, role: "assistant", content: ORDERS_ANSWER, created_at: at(89) },
  ];
  return {
    id: MOCK_FILE_THREAD, title: "Regional orders", archived: false, research: false,
    created_at: at(96), updated_at: at(89), last_activity_at: at(89), messages,
  };
}

/** A demo reply that cites the thread's files, or null without files. */
export function composeMockFileReply(names: string[], content: string): MockReplyPlan | null {
  if (!names.length || !/\b(files?|csv|rows?|totals?|sum|column|data|attached|which|how many)\b/i.test(content)) return null;
  const [first, second] = names;
  const more = second ? ` The other file, ${second}, does not change this [file: ${second}].` : "";
  return {
    text: `From the attached data: the answer rests on the first rows of ${first} [file: ${first}, rows 1-3].${more} Ask me about a column or a region to go further.`,
  };
}
