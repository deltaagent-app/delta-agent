import test from "node:test";
import assert from "node:assert/strict";
import { assertLinear } from "./linear.mjs";
import "./resolve-ts.mjs";
const {
  citationStart,
  defaultSheet,
  fileCitations,
  isFormulaLike,
  neutraliseCell,
  previewTsv,
  sheetAttachable,
} = await import("../src/lib/fileInputs.ts");
const { createThreadFilesMock, readMockFile } = await import("../src/lib/mockThreadFiles.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

test("a reply's file citations are read once each, with their rows", () => {
  const reply = `North led [file: orders.csv, rows 1, 5]. Gaps [file: orders.csv, rows 3–4] and [file: orders.csv, rows 1, 5].
See also [file: notes.txt, lines 2-2] and [file: notes.txt], [File: other.csv] and [file: orders.csv].
Not a citation: [link](https://example.test) or [file:] or [file: x.csv, rows abc].`;
  const cites = fileCitations(reply);
  assert.deepEqual(cites, [
    { name: "orders.csv", unit: "rows", ranges: [[1, 1], [3, 5]] },
    { name: "notes.txt", unit: "lines", ranges: [[2, 2]] },
    { name: "other.csv", unit: undefined, ranges: [] },
  ]);
  assert.equal(citationStart(cites[0]), 1);
  assert.equal(citationStart(cites[2]), 1);
  assert.deepEqual(fileCitations("no files here"), []);
  // A name may hold commas.
  assert.deepEqual(fileCitations("See [file: sales, 2025.csv, rows 2-3] and [file: q1, q2.csv]."), [
    { name: "sales, 2025.csv", unit: "rows", ranges: [[2, 3]] },
    { name: "q1, q2.csv", unit: undefined, ranges: [] },
  ]);
});

test("citation parsing stays linear on long whitespace", () => {
  for (const input of [
    (n) => "[file: x" + " ".repeat(n),
    (n) => "[file:".repeat(n / "[file:".length),
    (n) => "[file: x," + " ".repeat(n) + "rows 1]",
  ]) {
    assertLinear(fileCitations, input);
  }
  // What a live reply wrote: a whole-file range and a single row inside it.
  assert.deepEqual(fileCitations("Total [file: orders.csv, rows 1-5]; top [file: orders.csv, row 2]."), [
    { name: "orders.csv", unit: "rows", ranges: [[1, 5]] },
  ]);
});

test("copying a preview never hands a spreadsheet a formula", () => {
  for (const cell of ["=SUM(A1:A3)", "+1+2", "-2+3", "@cmd", " =1", "\t=1", "=", "-", "\"=1+1\"", " \"@SUM(A1)\" "]) {
    assert.ok(isFormulaLike(cell), cell);
    assert.ok(neutraliseCell(cell).startsWith("'"), cell);
  }
  for (const cell of ["-12", "+3.5", "-1,5", "North", "", "a=b", "2026-01-05", "\"-5\"", "\"quoted\""]) {
    assert.equal(isFormulaLike(cell), false, cell);
    assert.equal(neutraliseCell(cell), cell);
  }
  assert.equal(neutraliseCell("two\nlines\tand tab"), "two lines and tab");
  assert.equal(previewTsv(["a", "=b"], [["1", "@x"], ["-1", "ok"]]), "a\t'=b\n1\t'@x\n-1\tok");
  assert.equal(previewTsv(undefined, [["x"]]), "x");
});

const ORDERS = `region,units,revenue,shipped,closed_on
North,10,100.50,yes,2026-01-05
South,,250.25,no,2026-02-10
East,7,,yes,
West,3,49.25,,2026-03-01
North,5,0.00,no,2026-01-20
`;

const read = (name, text, head) => {
  const bytes = new TextEncoder().encode(text);
  return readMockFile(name, bytes.length, head ?? Array.from(bytes.subarray(0, 16)), text);
};

test("the demo reads files like the server: totals, problems and refusals", () => {
  const { file } = read("orders.csv", ORDERS);
  const columns = Object.fromEntries(file.profile.columns.map((c) => [c.name, c]));
  assert.equal(file.profile.rows, 5);
  assert.deepEqual([columns.units.sum, columns.units.min, columns.units.max, columns.units.missing], ["25", "3", "10", 1]);
  assert.deepEqual([columns.revenue.sum, columns.revenue.min, columns.revenue.max], ["400.00", "0.00", "250.25"]);
  assert.equal(columns.closed_on.type, "date");
  assert.equal(columns.shipped.type, "boolean");
  const ragged = read("r.csv", "a,b,c\n1,2,3\n4,5\n=1+1,2,3\n").file.profile.problems.map((p) => p.code);
  assert.deepEqual(ragged, ["ragged_rows", "formula_cells"]);
  assert.equal(read("notes.txt", "one\ntwo\n").file.kind, "text");
  assert.deepEqual(read("prose.csv", "Just a sentence.\n").file.profile.problems, [{ code: "read_as_text" }]);
  assert.equal(read("x.csv", "a,b\n1,\u0000\n").refuse[1], "file_binary");
  assert.equal(read("x.csv", "caf\uFFFD\n").refuse[1], "file_not_utf8");
  assert.equal(read("x.csv", "PK..xl/workbook.bin", [0x50, 0x4b, 3, 4]).refuse[1], "file_spreadsheet");
  assert.equal(read("old.xls", "....", [0xd0, 0xcf, 0x11, 0xe0]).refuse[1], "file_spreadsheet");
  assert.equal(read("x.docx", "PK..word/document.xml", [0x50, 0x4b, 3, 4]).refuse[1], "file_archive");
  assert.equal(read("x.csv", " \n").refuse[1], "file_empty");
  assert.equal(readMockFile("x.txt", (1 << 20) + 1, [], "a").refuse[0], 413);
});

test("thread files in the demo stay with their owner and thread", () => {
  let next = 0;
  const fail = (status, code) => ({ status, body: { error: { code } } });
  const files = createThreadFilesMock({ makeId: (p) => `${p}_${++next}`, nowIso: () => new Date().toISOString(), fail });
  const events = [];
  const mock = createThreadsMock({
    makeId: (p) => `${p}_${++next}`, nowIso: () => new Date().toISOString(), emit: (id) => events.push(id), fail,
    proposals: {}, files,
  });
  const call = (method, suffix, body = {}, owner = "one") =>
    mock.route(owner, method, new URL("/api/threads" + suffix, "http://mock.invalid"), body);
  const thread = call("POST", "", { title: "Data" }).body;
  const path = `/${thread.id}/files`;
  const upload = (name, text, owner) => call("POST", path, { name, text, size: text.length, head: [] }, owner);
  const added = upload("C:\\data\\[q1].csv", ORDERS);
  assert.equal(added.status, 201);
  assert.equal(added.body.name, "(q1).csv");
  assert.equal(upload("(q1).csv", ORDERS).body.name, "(q1) (2).csv");
  assert.equal(upload("x.csv", ORDERS, "two").status, 404);
  assert.equal(call("GET", path, {}, "two").status, 404);
  assert.equal(call("DELETE", `${path}/${added.body.id}`, {}, "two").status, 404);
  const list = call("GET", path).body;
  assert.equal(list.files.length, 2);
  assert.equal(list.limits.max_files, 5);
  assert.equal(list.files[0].text, undefined);
  const page = call("GET", `${path}/${added.body.id}?start=2&limit=2`).body.preview;
  assert.deepEqual(page.rows.map((r) => r.n), [2, 3]);
  assert.equal(page.more, true);
  assert.deepEqual(page.header, ["region", "units", "revenue", "shipped", "closed_on"]);
  for (let i = 0; i < 3; i++) assert.equal(upload(`n${i}.txt`, "note\n").status, 201);
  assert.equal(upload("six.txt", "one too many\n").body.error.code, "file_limit");
  assert.equal(call("DELETE", `${path}/${added.body.id}`).status, 200);
  assert.equal(call("GET", path).body.files.length, 4);
  assert.ok(events.length >= 6);
  call("DELETE", `/${thread.id}`);
  const again = call("POST", "", { title: "Again" }).body;
  assert.equal(call("GET", `/${again.id}/files`).body.files.length, 0);
  assert.equal(files.names("one", thread.id).length, 0);
});

test("the mock, like the server, keeps 1.500 in a ; file as text", () => {
  const text = "Bedrag;Prijs\n1.500;1.5\n2.250;2\n750;3\n";
  const read = readMockFile("bedragen.csv", text.length, [...new TextEncoder().encode(text.slice(0, 16))], text);
  const [bedrag, prijs] = read.file.profile.columns;
  assert.equal(bedrag.type, "text");
  assert.equal(bedrag.sum, undefined);
  assert.equal(prijs.type, "number");
  assert.deepEqual(read.file.profile.problems.find((p) => p.code === "ambiguous_numbers")?.columns, ["Bedrag"]);
});

test("a workbook asks for its sheet, and a sheet reads as its CSV", () => {
  const book = (sheet) => readMockFile("budget.xlsx", 2000, [0x50, 0x4b, 3, 4], "PK..xl/workbook.xml", sheet);
  const choice = book();
  assert.deepEqual(choice.refuse.slice(0, 2), [422, "file_sheet_required"]);
  assert.deepEqual(choice.details.sheets.map((s) => [s.name, s.rows, s.columns, Boolean(s.hidden)]), [
    ["Q1 orders", 5, 4, false],
    ["Q2 orders", 3, 4, false],
    ["Notes", 2, 1, false],
    ["Archive", 2, 2, true],
    ["Empty", 0, 0, false],
  ]);
  assert.equal(book("Nope").details.sheet, "Nope");
  assert.equal(book("Empty").refuse[1], "file_empty");
  const { file } = book("Q1 orders");
  assert.equal(file.kind, "csv");
  assert.deepEqual([file.profile.workbook, file.profile.sheet, file.profile.rows], ["xlsx", "Q1 orders", 4]);
  assert.deepEqual(file.profile.problems.map((p) => p.code), ["merged_cells", "error_cells"]);
  assert.equal(readMockFile("b.ods", 9, [0x50, 0x4b, 3, 4], "PK..mimetypeapplication/vnd.oasis.opendocument.spreadsheet", "Notes").file.profile.workbook, "ods");
  assert.equal(readMockFile("b.xls", 9, [0xd0, 0xcf, 0x11, 0xe0], "W\0o\0r\0k\0b\0o\0o\0k\0", "Notes").file.profile.workbook, "xls");

  assert.equal(defaultSheet(choice.details.sheets), "Q1 orders");
  assert.equal(defaultSheet(choice.details.sheets, "Notes"), "Notes");
  assert.equal(defaultSheet(choice.details.sheets, "Empty"), "Q1 orders");
  const hiddenOnly = [{ name: "A", rows: 0, columns: 0 }, { name: "B", rows: 4, columns: 2, too_large: true }, { name: "C", hidden: true, rows: 1, columns: 1 }];
  assert.equal(defaultSheet(hiddenOnly), "C");
  assert.equal(defaultSheet(hiddenOnly.slice(0, 2)), undefined);
  assert.deepEqual(hiddenOnly.map(sheetAttachable), [false, false, true]);
});

test("a sheet attached in the demo is named after its workbook", () => {
  let next = 0;
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const files = createThreadFilesMock({ makeId: (p) => `${p}_${++next}`, nowIso: () => new Date().toISOString(), fail });
  const call = (method, sheet) =>
    files.route("one", "thr_1", false, method, new URL("/api/threads/thr_1/files", "http://mock.invalid"), {
      name: "C:\\books\\budget.xlsx", text: "PK..xl/workbook.xml", size: 9000, head: [0x50, 0x4b, 3, 4], sheet,
    }).response;
  const asked = call("POST");
  assert.equal(asked.status, 422);
  assert.equal(asked.body.error.details.sheets.length, 5);
  const added = call("POST", "Q2 orders");
  assert.equal(added.status, 201);
  assert.equal(added.body.name, "budget.xlsx: Q2 orders");
  assert.equal(added.body.size, 76);
  assert.equal(call("POST", "Q2 orders").body.name, "budget (2).xlsx: Q2 orders");
});
