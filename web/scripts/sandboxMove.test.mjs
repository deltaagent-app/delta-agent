import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import "./resolve-ts.mjs";
const { changeGroups, changeKey, fullOnHost, openChoices, storedMode } = await import("../src/lib/sandboxPlan.ts");
const { createSandboxMoveMock } = await import("../src/lib/mockSandboxMove.ts");

function setUp() {
  const project = { id: "p", name: "atlas", path: "/src/atlas", permission_mode: "edit", unattended_permission_mode: "sandbox" };
  const schedule = { id: "s", name: "Nightly", permission_mode: "cli", enabled: false };
  let accepted = false;
  let id = 0;
  const mock = createSandboxMoveMock({
    rows: () => [{ kind: "schedule", rows: [schedule] }],
    rules: () => [
      { id: "r1", kind: "fetch", match: "domain", pattern: "docs.example.org", enabled: true },
      { id: "r2", kind: "command", match: "exact", pattern: "make test", enabled: true },
    ],
    notice: () => ({ id: "claude_skip_permissions", agent: "claude", ...(accepted ? { accepted_at: "now" } : {}) }),
    acceptNotice: () => { accepted = true; },
    tasks: () => ({ queued: 1, live: 2 }),
    makeId: () => `m${++id}`,
    now: () => "2027-01-02T00:00:00Z",
  });
  const plan = (to) => mock.preview(project, to).body;
  return { project, schedule, mock, plan };
}

test("the panel has words for every effect the server sends", () => {
  const go = readFileSync(new URL("../../internal/model/sandbox_move.go", import.meta.url), "utf8");
  const words = readFileSync(new URL("../src/lib/sandboxMove.ts", import.meta.url), "utf8");
  const codes = [...go.matchAll(/SandboxEffect\w+\s+= "(\w+)"/g)].map(([, code]) => code);
  assert.ok(codes.length > 20);
  for (const code of codes) assert.ok(words.includes(`case "${code}":`), code);
});

test("an empty mode stands for the default of its kind", () => {
  assert.equal(storedMode("project_default", ""), "cli");
  assert.equal(storedMode("project_unattended", ""), "sandbox");
  assert.equal(storedMode("schedule", ""), "cli");
  assert.equal(storedMode("template", ""), "");
});

test("a schedule on the agent's own settings has to be chosen, and going back restores all", () => {
  const { project, schedule, mock, plan } = setUp();
  const preview = plan("sandbox");
  assert.deepEqual(changeGroups(preview.changes).map(({ kind }) => kind), ["project", "schedule", "rule"]);
  const [open] = openChoices(preview.changes, {});
  assert.equal(open.id, "s");
  assert.equal(openChoices(preview.changes, { [changeKey(open)]: "ask" }).length, 0);

  assert.equal(mock.move(project, { to: "sandbox", revision: preview.revision }).status, 400);
  assert.equal(mock.move(project, { to: "sandbox", revision: "old" }).status, 409);
  const input = { to: "sandbox", revision: preview.revision, choices: [{ kind: "schedule", id: "s", mode: "read_only" }], trust: ["claude"] };
  assert.equal(mock.move(project, input).sandbox, true);
  assert.deepEqual([project.permission_mode, schedule.permission_mode, project.sandbox_settings.hosts], ["ask", "read_only", ["docs.example.org"]]);

  const back = plan("host");
  assert.equal(back.undoes.id, "m1");
  mock.move(project, { to: "host", revision: back.revision });
  assert.deepEqual([project.sandbox, project.permission_mode, schedule.permission_mode, project.sandbox_settings.hosts], [false, "edit", "cli", []]);
  assert.deepEqual(mock.history(project).moves.map(({ from, to }) => [from, to]), [["sandbox", "host"], ["host", "sandbox"]]);
});

test("a note on the host is optional, can change by itself and comes back with the host", () => {
  const { project, mock, plan } = setUp();
  const write = (note) => mock.move(project, { to: "host", revision: plan("host").revision, note });
  assert.equal(write(" ").status, 409, "nothing changes");
  write("needs the GPU");
  assert.equal(project.host_note.note, "needs the GPU");
  assert.deepEqual([mock.history(project).moves[0].from, mock.history(project).moves[0].changes], ["host", []]);
  const choices = [{ kind: "schedule", id: "s", mode: "ask" }];
  mock.move(project, { to: "sandbox", revision: plan("sandbox").revision, choices });
  assert.equal(project.host_note, undefined);
  assert.equal(plan("host").restores.note, "needs the GPU");
  mock.move(project, { to: "host", revision: plan("host").revision });
  assert.equal(project.host_note.note, "needs the GPU");
  write("");
  assert.equal(project.host_note, undefined);
});

test("a project made in the sandbox keeps its modes on the host, and Full auto there is counted", () => {
  const { project, mock, plan } = setUp();
  project.unattended_permission_mode = "full";
  mock.born(project);
  assert.deepEqual([project.permission_mode, mock.history(project).moves[0].from], ["ask", ""]);
  const preview = plan("host");
  assert.deepEqual(preview.changes.slice(0, 2).map(({ from, to, effect }) => [from, to, effect]), [["ask", "ask", "on_host_ask"], ["full", "full", "on_host_full"]]);
  assert.equal(fullOnHost(preview), 1);
  assert.equal(fullOnHost(plan("host")), fullOnHost({ ...preview, from: "sandbox" }));
  assert.equal(fullOnHost({ ...preview, to: "sandbox" }), 0);
});

test("a new project needs the choice, and not the sandbox where it cannot start", () => {
  const { mock } = setUp();
  assert.match(mock.chosen(undefined, {}).body.error.message, /"sandbox".*"host"/);
  assert.equal(mock.chosen("both", {}).status, 400);
  assert.equal(mock.chosen("sandbox", {}), "sandbox");
  const off = createSandboxMoveMock({ works: () => false, runners: () => [{ id: "r", name: "away", labels: [], connected: false }] });
  assert.equal(off.places({}).blocked, true);
  assert.equal(off.chosen("sandbox", {}).status, 409);
  assert.equal(off.chosen("host", {}), "host");
  assert.deepEqual([off.places({ runner_id: "r" }).engine.status, off.chosen("sandbox", { runner_id: "r" })], ["warn", "sandbox"]);
});
