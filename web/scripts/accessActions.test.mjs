import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { aloneOf } = await import("../src/lib/mockAccessActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

// The demo handles what agents may do without asking the way the server does:
// a card at every level, nothing before it is accepted, and nothing when the
// value moved since.

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  const state = {
    admin: true, steps: [], rules: new Map(),
    permissions: { permission_mode: "ask", unattended_permission_mode: "sandbox", close_merged_tasks: false },
  };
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
    access: {
      fail, nowIso, admin: () => state.admin, name: () => "Atlas",
      permissions: () => ({ ...state.permissions }), setPermissions: (_project, to) => { state.permissions = to; },
      rule: (_project, id) => state.rules.get(id), setRule: (_project, id = `drl_${++next}`, to) => { if (to) state.rules.set(id, to); else state.rules.delete(id); },
      log: (type, payload) => state.steps.push([type, payload.action]),
    },
  });
  const call = (method, path, body = {}, owner = "one") => mock.route(owner, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const agent = (autonomy) => call("POST", "thread-agents", { name: "Scout", project_ids: ["prj_a"], autonomy }).body;
  return {
    state, call, agent,
    agentNow: (id) => call("GET", "thread-agents").body.agents.find((agent) => agent.id === id),
    propose(from, name, input) {
      const thread = call("POST", "threads", { title: "T", agent_id: from.id }).body.id;
      plan = [{ name, input: { reason: "Because.", ...input } }];
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      const read = () => call("GET", `threads/${thread}`).body.messages.flatMap(({ actions }) => actions ?? [])[0];
      const card = read();
      return { card, read, decide: (decision) => call("POST", `threads/${thread}/actions/${card?.id}`, { decision }) };
    },
  };
}

test("a change of a level waits at every level, and rejecting it changes nothing", (t) => {
  const w = world(t);
  for (const level of ["ask", "manage", "autopilot"]) {
    const scout = w.agent(level);
    const to = level === "autopilot" ? "ask" : "autopilot";
    const { card, decide } = w.propose(scout, "change_agent_rules", { agent: scout.id, autonomy: to, close_tasks: true });
    assert.deepEqual([card.state, card.sensitive, card.input.self, card.input.from.autonomy, card.input.to.autonomy], ["waiting", true, true, level, to]);
    assert.equal(w.agentNow(scout.id).autonomy, level);
    assert.equal(decide("reject").body.state, "rejected");
    assert.equal(w.agentNow(scout.id).autonomy, level);
    const again = w.propose(scout, "change_agent_rules", { agent: scout.id, autonomy: to, close_tasks: true });
    assert.equal(again.decide("accept").body.state, "done");
    assert.deepEqual([w.agentNow(scout.id).autonomy, w.agentNow(scout.id).close_tasks], [to, true]);
  }
});

test("an agent that changed since, or is somebody else's, is left alone", (t) => {
  const w = world(t);
  const scout = w.agent("manage");
  const { read, decide } = w.propose(scout, "change_agent_rules", { agent: scout.id, autonomy: "autopilot" });
  w.call("PATCH", `thread-agents/${scout.id}`, { close_issues: true });
  assert.equal(decide("accept").status, 409);
  assert.equal(read().state, "waiting");
  assert.equal(w.agentNow(scout.id).autonomy, "manage");
  const theirs = w.call("POST", "thread-agents", { name: "Theirs", project_ids: ["prj_a"], autonomy: "ask" }, "two").body;
  assert.equal(w.propose(scout, "change_agent_rules", { agent: theirs.id, autonomy: "autopilot" }).card, undefined);
});

test("a paused agent proposes nothing, another one resumes it", (t) => {
  const w = world(t);
  const [scout, other] = [w.agent("manage"), w.agent("ask")];
  w.call("PUT", `thread-agents/${scout.id}/pause`, { paused: true });
  assert.equal(w.propose(scout, "change_agent_rules", { agent: scout.id, paused: false }).card, undefined);
  const { card, decide } = w.propose(other, "change_agent_rules", { agent: scout.id, paused: false });
  assert.deepEqual([card.input.self, card.input.from.alone.length], [false, 0]);
  assert.equal(decide("accept").body.state, "done");
  assert.equal(w.agentNow(scout.id).paused, undefined);
});

test("permissions and rules need an admin, and say which way they go", (t) => {
  const w = world(t);
  const scout = w.agent("autopilot");
  const wider = w.propose(scout, "change_project_permissions", { project_id: "prj_a", permission_mode: "full", unattended_permission_mode: "read_only" });
  assert.deepEqual([wider.card.input.more, wider.card.input.less], [["permission_mode"], ["unattended_permission_mode"]]);
  w.state.admin = false;
  assert.equal(wider.decide("accept").status, 403);
  assert.equal(w.state.permissions.permission_mode, "ask");
  w.state.admin = true;
  assert.equal(wider.decide("accept").body.state, "done");
  assert.equal(w.state.permissions.permission_mode, "full");

  const rule = { kind: "command", match: "prefix", pattern: "go test", enabled: true };
  assert.equal(w.propose(scout, "change_dialog_rule", { project_id: "prj_a", to: rule }).decide("accept").body.state, "done");
  const [[id, kept]] = w.state.rules;
  assert.deepEqual(kept, rule);
  const gone = w.propose(scout, "change_dialog_rule", { project_id: "prj_a", rule_id: id, to: null });
  assert.deepEqual([gone.card.input.from, gone.card.input.to], [rule, null]);
  assert.equal(gone.decide("accept").body.state, "done");
  assert.equal(w.state.rules.size, 0);
  assert.deepEqual(w.state.steps.at(-1), ["agent_action.accepted", "change_dialog_rule"]);
});

test("what an agent does alone follows its level, permissions, limits and pause", () => {
  const rules = { autonomy: "ask", limits: { turns_per_day: 0 }, close_tasks: false, close_issues: false, push_branches: true, pull_branches: false, paused: false };
  assert.deepEqual(aloneOf(rules), []);
  assert.deepEqual(aloneOf({ ...rules, autonomy: "manage" }), ["issues", "tasks", "push"]);
  assert.deepEqual(aloneOf({ ...rules, autonomy: "manage", limits: { turns_per_day: 0, tasks_per_day: 0 } }), ["issues", "push"]);
  assert.ok(aloneOf({ ...rules, autonomy: "autopilot" }).includes("finish"));
  assert.deepEqual(aloneOf({ ...rules, autonomy: "autopilot", paused: true }), []);
});
