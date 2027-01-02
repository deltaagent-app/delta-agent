import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { holdsBelow, taskSandboxChange, taskSandboxDraft, taskSandboxHold } = await import("../src/lib/taskSandbox.ts");
const { mockTaskSandbox } = await import("../src/lib/sandboxMock.ts");

const held = { hosts: ["a.test"], cpus: "8", only_hosts: ["github.com"], max_cpus: "1", max_memory: "4G" };

test("an edit form that nobody touched changes nothing", () => {
  for (const saved of [undefined, held, { only_hosts: [] }]) {
    assert.equal(taskSandboxChange(saved, taskSandboxDraft(saved)), undefined);
  }
});

test("only what changed is sent, and an emptied field is not an absent one", () => {
  const draft = taskSandboxDraft(held);
  assert.deepEqual(taskSandboxChange(held, { ...draft, hosts: "a.test, b.test" }), { hosts: ["a.test", "b.test"] });
  assert.deepEqual(taskSandboxChange(held, { ...draft, hosts: " ", cpus: "" }), { hosts: [], cpus: "" });
  assert.deepEqual(taskSandboxChange(undefined, { ...taskSandboxDraft(undefined), memory: " 2G " }), { memory: "2G" });
});

test("removing the restriction takes off each part there is, and keeps the task's own limits", () => {
  const free = (saved) => taskSandboxChange(saved, { ...taskSandboxDraft(saved), freed: true });
  assert.deepEqual(free(held), { all_hosts: true, cpus: "8", memory: "" });
  assert.deepEqual(free({ max_memory: "4G" }), { memory: "" });
  assert.deepEqual(free({ only_hosts: [] }), { all_hosts: true });
  assert.deepEqual(mockTaskSandbox(held, free(held)), { hosts: ["a.test"], cpus: "8", only_hosts: undefined, max_cpus: undefined, memory: undefined, max_memory: undefined });
});

test("the form shows what still holds the task down", () => {
  const draft = taskSandboxDraft(held);
  assert.deepEqual(taskSandboxHold(held, draft), { hosts: ["github.com"], cpus: "1", memory: "4G" });
  assert.deepEqual(taskSandboxHold(held, { ...draft, cpus: "2" }), { hosts: ["github.com"], memory: "4G" });
  assert.equal(taskSandboxHold(held, { ...draft, freed: true }), null);
  assert.deepEqual(taskSandboxHold({ only_hosts: [] }, taskSandboxDraft({})), { hosts: [] });
  assert.equal(taskSandboxHold({ hosts: ["a.test"] }, taskSandboxDraft({ hosts: ["a.test"] })), null);
});

test("limits are compared by size", () => {
  assert.ok(holdsBelow("512M", "4G"));
  assert.ok(holdsBelow("1.5", "2"));
  assert.ok(holdsBelow("4G", undefined));
  assert.ok(!holdsBelow("4G", "4096M"));
});
