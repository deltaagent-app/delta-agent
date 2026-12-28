import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { recommendations } = await import("../src/lib/agentChat.ts");
const {
  anchorOfKey,
  createFilingStore,
  filedForReply,
  openFiling,
  parseFilingBook,
  pickDraft,
  proposalKey,
  replyOfKey,
  reportOfKey,
  selectedDrafts,
} = await import("../src/lib/agentProposals.ts");
const {
  REPORT_SECTIONS,
  basisGaps,
  basisSources,
  basisSummary,
  missingEvidence,
  orderedSections,
  reportFileName,
  reportHref,
  reportMarkdown,
  sectionMarkdown,
} = await import("../src/lib/agentReports.ts");

const REPORT = "rpt_0123456789abcdef01234567";
const heading = (key) => ({ summary: "Summary", evidence: "Evidence", tables: "Tables", uncertainties: "Uncertainties", actions: "Recommended actions" })[key];

const ACTIONS = [
  "1. **Fill in the missing values**",
  "   East lacks units.",
  "   - Done when: every region has units.",
  "2. **Compare with last year**",
  "   Add last year's rows.",
  "   - Done when: both years show side by side.",
].join("\n");

test("a report is Markdown in section order, empty sections left out", () => {
  const sections = [
    { key: "actions", body: ACTIONS },
    { key: "summary", body: "North sold the most." },
    { key: "tables", body: "  " },
  ];
  assert.deepEqual(orderedSections(sections).map((s) => s.key), [...REPORT_SECTIONS]);
  const md = reportMarkdown("Orders", sections, heading);
  assert.equal(md, `# Orders\n\n## Summary\n\nNorth sold the most.\n\n## Recommended actions\n\n${ACTIONS}\n`);
  assert.equal(sectionMarkdown("Tables", ""), "## Tables\n");
  // Raw HTML stays text in the file: the app never renders it.
  assert.ok(reportMarkdown("x", [{ key: "summary", body: "<script>alert(1)</script>" }], heading).includes("<script>"));
  assert.equal(reportMarkdown("  ", [], heading), "# Summary\n");
});

test("the export's file name is the title's words", () => {
  assert.equal(reportFileName("Regional orders, January & February"), "regional-orders-january-february.md");
  assert.equal(reportFileName("Café résumé", 3), "cafe-resume-r3.md");
  assert.equal(reportFileName("../../etc/passwd"), "etc-passwd.md");
  assert.equal(reportFileName("¿?"), "report.md");
  assert.ok(reportFileName("a".repeat(300)).length <= 83);
});

test("a report's address is inside its thread", () => {
  assert.equal(reportHref("thr_a", REPORT), `/agent/thr_a/reports/${REPORT}`);
});

test("citations link through every Work record, a newer one winning", () => {
  const older = { generated_at: "2026-12-01T00:00:00Z", window: {}, bytes: 0, projects: [{ id: "p1", access: "ok", cites: { "ATL-1": "iss_old", "ATL-2": "iss_two" } }] };
  const newer = { generated_at: "2026-12-02T00:00:00Z", window: {}, bytes: 0, projects: [{ id: "p1", access: "ok", cites: { "ATL-1": "iss_new" } }, { id: "p2", access: "no_access" }] };
  const merged = basisSources([newer, older]);
  assert.equal(merged.generated_at, newer.generated_at);
  assert.deepEqual(merged.projects.map((p) => p.cites?.["ATL-1"] ?? p.access), ["iss_new", "no_access"]);
  assert.equal(merged.projects[0].cites["ATL-2"], "iss_two");
  assert.equal(basisSources([]), undefined);
});

test("a project read by several turns appears once, in its newest state", () => {
  // Two answered turns and the report's own read all carried the same two
  // projects; the "Based on" line named each three times.
  const record = (at, partial) => ({
    generated_at: at, window: {}, bytes: 0,
    projects: [{ id: "p1", name: "atlas", access: "ok" }, { id: "p2", name: "harbor", access: "ok", partial }],
    dropped: [{ id: "p3", name: "dock", reason: "budget" }],
  });
  const work = [record("2026-12-01T00:00:00Z", true), record("2026-12-02T00:00:00Z", true), record("2026-12-03T00:00:00Z", false)];
  const merged = basisSources(work);
  assert.deepEqual(merged.projects.map((p) => p.name), ["atlas", "harbor"]);
  assert.equal(merged.projects[1].partial, false);
  assert.equal(merged.projects[0].cites, undefined);
  assert.equal(basisSummary({ turns: 2, work }, new Set()).dropped, 1);
});

test("the basis shows every source that is gone, cut or out of reach", () => {
  const basis = {
    turns: 4, omitted: 2, from: "2026-12-01T09:00:00Z", to: "2026-12-01T10:00:00Z",
    files: [{ name: "orders.csv", kind: "csv", included: "all rows, 1-5" }, { name: "notes.txt", kind: "text", included: "lines 1-10 of 90", truncated: true }],
    work: [{ generated_at: "x", window: {}, bytes: 0, truncated: false, dropped: [{ id: "p9", reason: "budget" }],
      projects: [{ id: "p1", access: "ok" }, { id: "p2", access: "no_access" }, { id: "p3", access: "missing" }] }],
  };
  const summary = basisSummary(basis, new Set(["notes.txt"]));
  assert.deepEqual(summary.files.map((f) => [f.name, f.attached, f.truncated]), [["orders.csv", false, false], ["notes.txt", true, true]]);
  assert.deepEqual([summary.turns, summary.omitted, summary.unreachable, summary.deleted, summary.dropped], [4, 2, 1, 1, 1]);
  assert.equal(basisGaps(summary), true);
  const whole = basisSummary({ turns: 1 }, new Set());
  assert.equal(basisGaps(whole), false);
  assert.deepEqual(whole.files, []);
});

test("missing evidence is found however the line is marked", () => {
  const found = missingEvidence([
    { key: "uncertainties", body: "- Missing evidence: East's units.\n- **Missing evidence:** West's revenue\n1. missing evidence - nothing\nNot this one." },
  ]);
  assert.deepEqual(found, ["East's units.", "West's revenue", "- nothing"]);
});

test("a report's filing keys name the report, never a reply", () => {
  const key = proposalKey(REPORT, "abc");
  assert.equal(key, `${REPORT}-abc`);
  assert.equal(reportOfKey(key), REPORT);
  assert.equal(replyOfKey(key), null);
  assert.equal(anchorOfKey(key), REPORT);
  assert.equal(anchorOfKey(proposalKey(4, "abc")), 4);
  assert.equal(reportOfKey("rpt_short-abc"), null);
});

test("filing one recommendation sends only its text", async () => {
  const { items } = recommendations(ACTIONS);
  assert.equal(items.length, 2);
  let n = 0;
  const makeKey = () => proposalKey(REPORT, `k${++n}`);
  // The second action, picked alone.
  let filing = openFiling(REPORT, [items[1]], "prj_a", makeKey);
  assert.equal(selectedDrafts(filing).length, 1);
  // Picking the first adds it and makes it the only selected draft.
  filing = pickDraft(filing, items[0], makeKey);
  assert.deepEqual(filing.drafts.map((d) => [d.title, d.selected]), [["Compare with last year", false], ["Fill in the missing values", true]]);
  // Picking the second again reuses its draft and key.
  const again = pickDraft(filing, items[1], makeKey);
  assert.equal(again.drafts.length, 2);
  assert.equal(selectedDrafts(again)[0].key, filing.drafts[0].key);

  const sent = [];
  const timers = [];
  let now = 1_000;
  const store = createFilingStore({
    read: () => null,
    write: () => undefined,
    file: async (thread, projectId, inputs) => {
      sent.push({ thread, projectId, inputs });
      return { project_id: projectId, results: inputs.map((input) => ({ key: input.key, outcome: "created", issue: { id: "iss_1", identifier: "ATL-9", title: input.title, status: "triage" } })) };
    },
    now: () => now,
    setTimer: (run, ms) => timers.push({ run, at: now + ms }),
    clearTimer: () => undefined,
  });
  store.load("me");
  store.put("thr_a", REPORT, filing);
  store.hold("thr_a", REPORT);
  now += 7_000;
  timers.shift().run();
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.equal(sent.length, 1);
  assert.equal(sent[0].thread, "thr_a");
  assert.deepEqual(sent[0].inputs.map((input) => input.title), ["Fill in the missing values"]);
  const description = sent[0].inputs[0].description;
  assert.equal(description, "East lacks units.\n\n**Done when:** every region has units.");
  // What becomes the issue: the key stays in the thread's own filing record
  // (internal/api TestThreadReportsOwnerOnly reads the issue back).
  const shared = sent[0].inputs.map(({ key: _, ...fields }) => fields);
  for (const leak of ["Compare with last year", "last year's rows", REPORT, "thr_a", "North"]) {
    assert.ok(!JSON.stringify(shared).includes(leak), leak);
  }
  // The other action is still a draft, unsent.
  const left = store.filingOf("thr_a", REPORT);
  assert.deepEqual(left.drafts.map((d) => d.title), ["Compare with last year"]);
  assert.equal(Object.keys(left.filed).length, 1);
});

test("a stored report filing reads back; the chat's unclaimed list leaves it to the report", () => {
  const filing = openFiling(REPORT, [{ title: "One", context: "", doneWhen: "" }], "prj_a", () => `${REPORT}-k1`);
  const book = parseFilingBook(JSON.stringify({ thr_a: { [REPORT]: { ...filing, phase: "holding" }, rpt_nothex: filing, 0: filing } }));
  assert.deepEqual(Object.keys(book.thr_a), [REPORT]);
  assert.equal(book.thr_a[REPORT].reply, REPORT);
  assert.equal(book.thr_a[REPORT].phase, "idle");
  const statuses = [
    { key: `${REPORT}-k1`, filed_at: "", readable: true },
    { key: "r2-x", filed_at: "", readable: true },
    { key: "foreign", filed_at: "", readable: true },
  ];
  assert.deepEqual(filedForReply(statuses, {}, REPORT).map((s) => s.key), [`${REPORT}-k1`]);
  assert.deepEqual(filedForReply(statuses, {}, null, new Set([2])).map((s) => s.key), ["foreign"]);
  assert.deepEqual(filedForReply(statuses, {}, 2).map((s) => s.key), ["r2-x"]);
});

test("once a report is deleted, the chat's unclaimed list shows what it filed", () => {
  const kept = "rpt_89abcdef0123456789abcdef";
  const statuses = [
    { key: `${REPORT}-k1`, filed_at: "", readable: true, report_deleted: true },
    // Out of reach in Work: still listed, as a hidden issue.
    { key: `${REPORT}-k2`, filed_at: "", readable: false, report_deleted: true },
    { key: `${kept}-k1`, filed_at: "", readable: true },
    { key: "r2-x", filed_at: "", readable: true },
  ];
  assert.deepEqual(filedForReply(statuses, {}, null, new Set([2])).map((s) => s.key), [`${REPORT}-k1`, `${REPORT}-k2`]);
  assert.deepEqual(filedForReply(statuses, {}, kept).map((s) => s.key), [`${kept}-k1`]);
});
