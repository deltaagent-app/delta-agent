import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createSensitiveActionsMock } = await import("../src/lib/mockSensitiveActions.ts");

function world() {
  const state = { may: true, mode: "read_only", steps: [], made: 0 };
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const mock = createSensitiveActionsMock({
    fail, nowIso: () => "2026-01-01T00:00:00Z", admin: () => false, name: () => "Atlas", read: () => [], write: () => {},
    log: (type, payload) => state.steps.push([type, payload]),
    tasks: {
      may: () => state.may,
      task: (id) => (id === "tsk_a" ? { id, title: "Write it", status: "queued" } : undefined),
      project: () => ({ id: "prj_a", name: "Atlas" }),
      facts: ({ input }) => (state.mode === "started" ? "it started" : { task_id: "tsk_a", from: state.mode, to: input.to, limit: "edit", reason: input.reason }),
      carryOut: (_action, input) => { state.mode = input.to; state.made++; return { status: 200, body: {} }; },
    },
  });
  const propose = (task_id = "tsk_a") => mock.propose({ name: "change_task_permission", input: { task_id, to: "edit", reason: "It writes." } }, "act_1", 1);
  return { state, mock, propose };
}

test("a decision about a task waits, is made once accepted, and is logged", () => {
  const { state, mock, propose } = world();
  const card = propose();
  assert.deepEqual([card.state, card.sensitive, card.title, state.made], ["waiting", true, "Write it", 0]);
  assert.equal(mock.accept(card), null);
  assert.deepEqual([state.mode, state.made], ["edit", 1]);
  assert.deepEqual(state.steps.map(([type]) => type), ["agent_action.proposed", "agent_action.accepted"]);
  assert.deepEqual(state.steps[0][1], { action: "change_task_permission", project_id: "prj_a", project_name: "Atlas", change: { task_id: "tsk_a", from: "read_only", to: "edit" } });
  // A repeated accept finds another state than the card shows.
  assert.equal(mock.accept(card).status, 409);
  assert.equal(state.made, 1);
});

test("a viewer, a value that moved and a task that went on change nothing", () => {
  const { state, mock, propose } = world();
  const card = propose();
  state.may = false;
  assert.equal(mock.accept(card).body.error.code, "role_forbidden");
  state.may = true;
  for (const mode of ["cli", "started"]) {
    state.mode = mode;
    assert.equal(mock.accept(card).status, 409);
  }
  assert.equal(state.made, 0);
  assert.equal(propose("tsk_gone"), null);
});
