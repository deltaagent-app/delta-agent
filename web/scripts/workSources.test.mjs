import test from "node:test";
import assert from "node:assert/strict";
import {
  CITE_HREF,
  citeOf,
  citeTargets,
  customRangeProblem,
  dayIn,
  linkCitations,
  sourceRange,
} from "../src/lib/workSources.ts";

const sources = {
  generated_at: "2026-11-20T10:00:00Z",
  window: { preset: "this_week", timezone: "Europe/Amsterdam", from: "2026-11-16", to: "2026-11-22", start: "", end: "" },
  bytes: 100,
  projects: [
    { id: "prj_atlas", name: "Atlas", access: "ok", cites: { "ATL-2": "iss_a2", "task:tsk_a1": "tsk_a1", "issue:iss_x": "iss_x" } },
    { id: "prj_gone", access: "no_access", cites: { "GON-1": "iss_g1" } },
    { id: "prj_odd", name: "Odd", access: "ok", cites: { "ODD-1": "not_an_id" } },
  ],
};

test("cites link only records of projects the reader still reaches", () => {
  const targets = citeTargets(sources);
  assert.deepEqual(targets.get("ATL-2"), { projectId: "prj_atlas", href: "/issues/iss_a2", kind: "issue" });
  assert.deepEqual(targets.get("task:tsk_a1"), { projectId: "prj_atlas", href: "/tasks/tsk_a1", kind: "task" });
  assert.equal(targets.get("issue:iss_x")?.kind, "issue");
  assert.equal(targets.has("GON-1"), false);
  assert.equal(targets.has("ODD-1"), false);
  assert.equal(citeTargets(undefined).size, 0);
});

test("bracketed cites become links outside code, unknown ones stay text", () => {
  const known = citeTargets(sources);
  const link = (cite) => `[${cite}](${CITE_HREF}${encodeURIComponent(cite)})`;
  assert.equal(linkCitations("Opened [ATL-2] this week.", known), `Opened [${link("ATL-2")}] this week.`);
  assert.equal(
    linkCitations("Fix login [task:tsk_a1]; also [ATL-2, GON-1]", known),
    `Fix login [${link("task:tsk_a1")}]; also [${link("ATL-2")}, GON-1]`,
  );
  // Hidden after lost access, an existing link, an image, a reference, code.
  assert.equal(linkCitations("[GON-1]", known), "[GON-1]");
  assert.equal(linkCitations("[ATL-2](https://example.test)", known), "[ATL-2](https://example.test)");
  assert.equal(linkCitations("![ATL-2]", known), "![ATL-2]");
  assert.equal(linkCitations("[ATL-2]: https://example.test", known), "[ATL-2]: https://example.test");
  assert.equal(linkCitations("`[ATL-2]` and [ATL-2]", known), `\`[ATL-2]\` and [${link("ATL-2")}]`);
  assert.equal(linkCitations("```\n[ATL-2]\n```\n[ATL-2]", known), `\`\`\`\n[ATL-2]\n\`\`\`\n[${link("ATL-2")}]`);
  assert.equal(linkCitations("    [ATL-2]", known), "    [ATL-2]");
  assert.equal(linkCitations("[ATL-2]", new Map()), "[ATL-2]");
  // A record id the reader cannot open reads as a word, never the raw id.
  const hidden = { task: "task", issue: "issue" };
  assert.equal(linkCitations("Tidy [task:tsk_gone1] and [issue:iss_gone2]", new Map(), hidden), "Tidy [task] and [issue]");
  assert.equal(
    linkCitations("[GON-1, task:tsk_a1, task:tsk_gone1]", known, hidden),
    `[GON-1, ${link("task:tsk_a1")}, task]`,
  );
  assert.equal(linkCitations("`[task:tsk_gone1]` [task:not an id]", new Map(), hidden), "`[task:tsk_gone1]` [task:not an id]");
  assert.equal(citeOf(`${CITE_HREF}task%3Atsk_a1`), "task:tsk_a1");
  assert.equal(citeOf("/issues/iss_a2"), null);
  assert.equal(citeOf(`${CITE_HREF}%E0%A4%A`), null);
});

test("custom ranges include both days and stay within a year", () => {
  assert.equal(customRangeProblem("2026-11-16", "2026-11-16"), "");
  assert.equal(customRangeProblem("2026-11-17", "2026-11-16"), "order");
  assert.equal(customRangeProblem("2026-01-01", "2026-12-31"), "");
  assert.equal(customRangeProblem("2025-12-31", "2026-12-31"), "");
  assert.equal(customRangeProblem("2025-12-30", "2026-12-31"), "long");
  assert.equal(customRangeProblem("2026-11-16", undefined), "missing");
  assert.equal(customRangeProblem("16-11-2026", "2026-11-16"), "missing");
  assert.deepEqual(sourceRange("this_week", "Europe/Amsterdam", "2026-11-16", "2026-11-20"), {
    preset: "this_week", timezone: "Europe/Amsterdam",
  });
  assert.deepEqual(sourceRange("custom", "UTC", "2026-11-16", "2026-11-20"), {
    preset: "custom", timezone: "UTC", from: "2026-11-16", to: "2026-11-20",
  });
});

test("today is the day in the person's zone", () => {
  const late = new Date("2026-11-16T23:30:00Z");
  assert.equal(dayIn(late, "UTC"), "2026-11-16");
  assert.equal(dayIn(late, "Europe/Amsterdam"), "2026-11-17");
  assert.equal(dayIn(late, "America/Los_Angeles"), "2026-11-16");
  assert.match(dayIn(late, "Not/AZone"), /^\d{4}-\d{2}-\d{2}$/);
});
