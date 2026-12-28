import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createSensitiveActionsMock } = await import("../src/lib/mockSensitiveActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

// The demo handles a sensitive action the way the server does: a card at every
// level, for an admin only, and nothing changes when the value moved since.

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  const state = { admin: true, branches: ["main", "release/*", "release/1"], steps: [] };
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const nowIso = () => new Date().toISOString();
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso,
    emit: () => {},
    fail,
    compose: () => ({ text: "ok", delayMs: 1, chunkMs: 1, actions: plan }),
    actsIn: () => "prj_a",
    proposals: {
      access: () => null, target: () => null, readable: () => true, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => (id === "prj_a" ? { id, name: "Atlas", archived: false } : undefined),
    },
    sensitive: createSensitiveActionsMock({
      fail, nowIso, admin: () => state.admin, name: () => "Atlas",
      read: () => state.branches,
      write: (_project, branches) => { state.branches = branches; },
      log: (type) => state.steps.push(type),
    }),
  });
  const call = (method, path, body = {}) => mock.route("one", method, new URL("/api/" + path, "http://mock.invalid"), body);
  return {
    state,
    propose(autonomy, input) {
      const agent = call("POST", "thread-agents", { name: "Scout", project_ids: ["prj_a"], autonomy }).body;
      const thread = call("POST", "threads", { title: "T", agent_id: agent.id }).body.id;
      plan = [{ name: "change_protected_branches", input: { project_id: "prj_a", reason: "Because.", ...input } }];
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      const read = () => call("GET", `threads/${thread}`).body.messages.flatMap(({ actions }) => actions ?? [])[0];
      const card = read();
      return { card, read, decide: (decision, more = {}) => call("POST", `threads/${thread}/actions/${card.id}`, { decision, ...more }) };
    },
  };
}

test("a sensitive action waits at every level and shows what the change is", (t) => {
  const w = world(t);
  for (const level of ["ask", "manage", "autopilot"]) {
    const { card, decide } = w.propose(level, { add: ["stable"], remove: ["main", "release/1"] });
    assert.deepEqual([card.state, card.approval, card.sensitive], ["waiting", "sensitive", true]);
    assert.deepEqual(card.input.to, ["release/*", "stable"]);
    assert.deepEqual(card.input.covered, ["release/1"]);
    assert.equal(decide("reject").body.state, "rejected");
    assert.deepEqual(w.state.branches, ["main", "release/*", "release/1"]);
  }
  const { decide } = w.propose("autopilot", { remove: ["main"] });
  const done = decide("accept").body;
  assert.equal(done.state, "done");
  assert.ok(done.decided_at);
  assert.deepEqual(w.state.branches, ["release/*", "release/1"]);
  assert.deepEqual(w.state.steps.slice(-2), ["agent_action.proposed", "agent_action.accepted"]);
});

test("only an admin accepts it, and a list that moved is left alone", (t) => {
  const w = world(t);
  const { read, decide } = w.propose("manage", { remove: ["main"] });
  w.state.admin = false;
  assert.equal(decide("accept").status, 403);
  w.state.admin = true;
  w.state.branches = ["main"];
  assert.equal(decide("accept").status, 409);
  assert.equal(read().state, "waiting");
  assert.deepEqual(w.state.branches, ["main"]);
});

test("the typed text has to be the one on the card", () => {
  let branches = [];
  const mock = createSensitiveActionsMock({
    fail: (status, code) => ({ status, body: { error: { code } } }), nowIso: () => "2026-01-01T00:00:00Z", admin: () => true, name: () => "Atlas",
    read: () => branches, write: (_project, next) => { branches = next; }, log: () => {},
  });
  const card = { ...mock.propose({ name: "change_protected_branches", input: { project_id: "prj_a", add: ["main"], reason: "" } }, "act_1", 1), confirm: "Atlas" };
  for (const typed of [undefined, "", "atlas"]) assert.equal(mock.accept(card, typed).body.error.code, "confirmation_required");
  assert.deepEqual(branches, []);
  assert.equal(mock.accept(card, "Atlas"), null);
  assert.deepEqual(branches, ["main"]);
});

const { createCredentialActionsMock } = await import("../src/lib/mockCredentialActions.ts");

function credentials() {
  const calls = [];
  const connection = {
    id: "con_1", name: "tracker", description: "", kind: "mcp", transport: "stdio", command: "npx", args: ["tracker"], env_keys: ["TOKEN"], header_keys: [],
    enabled: true, auto_approve_tools: false, scope: "all", projects: [], updated_at: "2026-01-01T00:00:00Z",
  };
  const log = [];
  const mock = createSensitiveActionsMock({
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }), nowIso: () => "2026-01-01T00:00:00Z", admin: () => true, name: () => "Atlas",
    read: () => [], write: () => {}, log: (type, payload) => log.push({ type, payload }),
    credentials: createCredentialActionsMock({
      fail: (status, code, message) => ({ status, body: { error: { code, message } } }), nowIso: () => "2026-01-01T00:00:00Z", name: () => "Atlas",
      call(method, path, body) {
        if (method === "GET") return { status: 200, body: path.startsWith("/api/connections") ? connection : { secrets: [] } };
        calls.push({ method, path, body });
        return { status: 200, body: {} };
      },
    }),
  });
  return { mock, calls, connection, log };
}

test("a typed value goes to the store and stays off the card and the log", () => {
  const { mock, calls, log } = credentials();
  const card = mock.propose({ name: "save_secret", input: { project_id: "prj_a", name: "DEPLOY_TOKEN", reason: "Deploys." } }, "act_1", 1);
  assert.deepEqual([card.typed, card.sensitive, card.approval, card.state], [["value"], true, "sensitive", "waiting"]);
  assert.equal(mock.accept(card, undefined, undefined).status, 400);
  assert.equal(mock.accept(card, undefined, { value: "canary", other: "canary" }).status, 400);
  assert.equal(calls.length, 0);
  assert.equal(mock.accept(card, undefined, { value: "canary" }), null);
  assert.deepEqual(calls.map(({ method, path, body }) => [method, path, body.value]), [["POST", "/api/secrets", "canary"]]);
  assert.ok(!JSON.stringify([card, log]).includes("canary"));
});

test("a connection card says where stored values go, and one that moved is left alone", () => {
  const { mock, calls, connection } = credentials();
  const card = mock.propose({ name: "save_connection", input: { connection_id: "con_1", command: "uvx", values: [], reason: "Faster." } }, "act_1", 1);
  assert.equal(card.input.redirected, true);
  assert.deepEqual(card.input.kept, ["TOKEN"]);
  assert.equal(card.typed, undefined);
  connection.updated_at = "2026-01-02T00:00:00Z";
  assert.equal(mock.accept(card).status, 409);
  assert.equal(calls.length, 0);
});

test("a protected-branches card takes no typed value", () => {
  const { mock } = credentials();
  const card = mock.propose({ name: "change_protected_branches", input: { project_id: "prj_a", add: ["main"], reason: "" } }, "act_1", 1);
  assert.equal(mock.accept(card, undefined, { value: "canary" }).status, 400);
});

// Deleting from a card.
const { createDeleteActionsMock } = await import("../src/lib/mockDeleteActions.ts");
const { deleteConfirm } = await import("../src/lib/deleteActions.ts");

function deletes() {
  const state = { admin: true, operator: true, gone: [], items: {
    tsk_a: { id: "tsk_a", title: "Work A", status: "done", branches: [{ name: "a", base: "main", state: "unmerged", commits: 1 }], unsafe: true },
    tsk_b: { id: "tsk_b", title: "Work B", status: "done", unsafe: false },
    tsk_c: { id: "tsk_c", title: "Work C", status: "done", unsafe: false },
  } };
  const mock = createSensitiveActionsMock({
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }), nowIso: () => "2026-01-01T00:00:00Z", admin: () => state.admin, name: () => "Atlas",
    read: () => [], write: () => {}, log: () => {},
    deletes: createDeleteActionsMock({
      fail: (status, code, message) => ({ status, body: { error: { code, message } } }), admin: () => state.admin, operator: () => state.operator, name: () => "Atlas",
      item: (_kind, _project, id) => (state.items[id] ? structuredClone(state.items[id]) : `task ${id} is not there any more`),
      project: () => ({ contents: { issues: 2 }, folder: "/atlas" }),
      remove: (_kind, id) => { state.gone.push(id); delete state.items[id]; },
    }),
  });
  const propose = (name, input) => mock.propose({ name, input: { project_id: "prj_a", reason: "Twice.", ...input } }, "act_1", 1);
  return { state, mock, propose };
}

test("a list asks for the name only while an item with unmerged work stays on it", () => {
  const { propose } = deletes();
  const card = propose("delete_tasks", { ids: ["tsk_a", "tsk_b"] });
  assert.equal(card.confirm, "Atlas");
  assert.equal(deleteConfirm(card, []), "Atlas");
  assert.equal(deleteConfirm(card, ["tsk_a"]), undefined);
  assert.equal(propose("delete_tasks", { ids: ["tsk_a"] }).confirm, "Work A");
  assert.equal(propose("delete_tasks", { ids: ["tsk_b"] }).confirm, undefined);
  const project = propose("delete_project", {});
  assert.equal(deleteConfirm(project, ["tsk_a"]), "Atlas");
});

test("items can only be taken off the list, and one that changed stops it all", () => {
  const { state, mock, propose } = deletes();
  const card = propose("delete_tasks", { ids: ["tsk_a", "tsk_b", "tsk_c"] });
  for (const out of [["tsk_other"], ["tsk_b", "tsk_b"], ["tsk_a", "tsk_b", "tsk_c"]]) assert.equal(mock.accept(card, "Atlas", undefined, out).status, 400);
  assert.equal(mock.accept(card, "", undefined, []).body.error.code, "confirmation_required");
  state.items.tsk_c.status = "running";
  assert.equal(mock.accept(card, "Atlas").status, 409);
  assert.deepEqual(state.gone, []);
  assert.equal(mock.accept(card, "", undefined, ["tsk_a", "tsk_c"]), null);
  assert.deepEqual(state.gone, ["tsk_b"]);
  assert.deepEqual(card.input.items.map(({ id }) => id), ["tsk_b"]);
  assert.deepEqual(card.input.left_out.map(({ id }) => id), ["tsk_a", "tsk_c"]);
});

test("a project is an admin's to delete, and its name is always typed", () => {
  const { state, mock, propose } = deletes();
  const card = propose("delete_project", {});
  state.admin = false;
  assert.equal(mock.accept(card, "Atlas").status, 403);
  state.admin = true;
  assert.equal(mock.accept(card, "").body.error.code, "confirmation_required");
  assert.equal(mock.accept(card, "Atlas", undefined, ["tsk_a"]).status, 400);
  assert.equal(mock.accept(card, "Atlas"), null);
  assert.deepEqual(state.gone, ["prj_a"]);
});
