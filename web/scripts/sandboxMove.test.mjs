import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import "./resolve-ts.mjs";
const { changeGroups, changeKey, openChoices, storedMode } = await import("../src/lib/sandboxPlan.ts");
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
  assert.equal(mock.history(project).back, "off");

  mock.move(project, { to: "back", revision: plan("back").revision });
  assert.deepEqual([project.sandbox, project.permission_mode, schedule.permission_mode, project.sandbox_settings.hosts], [false, "edit", "cli", []]);
  assert.equal(mock.history(project).back, undefined);
});

test("an exception needs a reason and comes back with going back", () => {
  const { project, mock, plan } = setUp();
  assert.equal(mock.move(project, { to: "outside", revision: plan("outside").revision, reason: " " }).status, 400);
  mock.move(project, { to: "outside", revision: plan("outside").revision, reason: "needs the GPU" });
  assert.equal(project.sandbox_exception.reason, "needs the GPU");
  assert.equal(mock.history(project).back, "off");
  const choices = [{ kind: "schedule", id: "s", mode: "ask" }];
  mock.move(project, { to: "sandbox", revision: plan("sandbox").revision, choices });
  assert.equal(project.sandbox_exception, undefined);
  assert.equal(plan("back").restores.reason, "needs the GPU");
});
