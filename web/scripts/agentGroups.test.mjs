import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { groupAgents, groupsWith, needsOf, projectNames } = await import("../src/lib/agentGroups.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

const link = (id, access = "ok") => ({ id, access, ...(access === "ok" ? { name: id } : {}) });
const agent = (id, ...projects) => ({ id, name: id, projects: projects.map((project) => (typeof project === "string" ? link(project) : project)) });
const group = (id, ...agent_ids) => ({ id, name: id, agent_ids });
const shape = (agents, groups) => groupAgents(agents, groups).map((g) => `${g.key}: ${g.agents.map((a) => a.id).join(" ")}`.trimEnd());

test("without groups of their own every agent is in one list", () => {
  assert.deepEqual(shape([], []), []);
  assert.deepEqual(shape([agent("a"), agent("b", "p1", "p2")], []), ["other: a b"]);
});

test("an agent linked to several projects has one row that names them", () => {
  const many = agent("a", "p1", "p2", "p3");
  assert.deepEqual(shape([many], []), ["other: a"]);
  assert.deepEqual(projectNames(many), ["p1", "p2", "p3"]);
});

test("only projects the person can open are named", () => {
  assert.deepEqual(projectNames(agent("a", "p1", link("old", "archived"), link("gone", "missing"), link("closed", "no_access"))), ["p1"]);
});

test("an agent that was in several groups stays in the first, in the person's order", () => {
  const agents = [agent("a"), agent("b"), agent("c")];
  assert.deepEqual(shape(agents, [group("g2", "c", "a"), group("g1", "a", "b")]), ["group:g2: a c", "group:g1: b"]);
  assert.deepEqual(shape(agents, [group("g1", "a", "b"), group("g2", "c", "a")]), ["group:g1: a b", "group:g2: c"]);
});

test("agents in no group stand below the groups, and no agent is ever out of the list", () => {
  assert.deepEqual(shape([agent("a"), agent("b")], [group("g", "gone", "b"), group("h", "gone")]), ["group:g: b", "group:h:", "other: a"]);
  assert.deepEqual(shape([agent("a")], [group("g", "a")]), ["group:g: a"]);
  const agents = Array.from({ length: 50 }, (_, i) => agent(`a${i}`, `p${i % 30}`));
  const shown = groupAgents(agents, [group("g", "a1", "a3"), group("h", "a3", "a4")]).flatMap((g) => g.agents.map((a) => a.id));
  assert.deepEqual([...shown].sort(), agents.map((a) => a.id).sort());
});

test("saving a group moves its agents out of the others", () => {
  const groups = [group("g", "a", "b"), group("h", "c")];
  const ids = (list) => list.map((g) => [g.id, g.agent_ids]);
  assert.deepEqual(ids(groupsWith(groups, group("h", "c", "a"))), [["g", ["b"]], ["h", ["c", "a"]]]);
  assert.deepEqual(ids(groupsWith(groups, group("new", "b", "c"))), [["g", ["a"]], ["h", []], ["new", ["b", "c"]]]);
});

test("a thread that needs the person counts once in a total", () => {
  const counts = { builtin: 2, a: 3, gone: 7 };
  assert.equal(needsOf([""], counts), 2);
  assert.equal(needsOf(["", "a", "a", "b"], counts), 5);
  assert.equal(needsOf(["a"], undefined), 0);
});

test("the mock keeps groups per person, in order, and drops deleted agents from them", () => {
  let next = 0;
  let events = 0;
  const mock = createThreadsMock({
    nowIso: () => "2026-01-02T03:04:05Z", makeId: (prefix) => `${prefix}_${next++}`, emit: () => { events += 1; },
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }),
    proposals: { project: () => undefined, readable: () => true },
  });
  const call = (owner, method, path, input = {}) => mock.route(owner, method, new URL(`http://mock/api/${path}`), input);
  const agentOf = (owner, name) => call(owner, "POST", "thread-agents", { name }).body.id;
  const [a, b, his] = [agentOf("me", "A"), agentOf("me", "B"), agentOf("bob", "His")];
  const made = (name, agent_ids) => call("me", "POST", "thread-agent-groups", { name, agent_ids }).body;
  const one = made(" One  group ", [b, a]);
  const two = made("Two");
  assert.deepEqual([one.name, one.agent_ids, two.agent_ids], ["One group", [a, b], []]);
  const names = (owner) => call(owner, "GET", "thread-agent-groups").body.groups.map((g) => g.name);
  assert.deepEqual(names("bob"), []);
  const refused = (owner, method, path, input) => call(owner, method, path, input).status;
  assert.equal(refused("bob", "PATCH", `thread-agent-groups/${one.id}`, { name: "Mine" }), 404);
  assert.equal(refused("me", "PATCH", `thread-agent-groups/${one.id}`, { agent_ids: [a, his] }), 404);
  assert.equal(refused("me", "PATCH", `thread-agent-groups/${one.id}`, {}), 400);
  assert.equal(refused("me", "POST", "thread-agent-groups", { name: "two" }), 409);
  assert.equal(refused("me", "POST", "thread-agent-groups", { name: " " }), 400);
  const before = events;
  assert.equal(call("me", "PATCH", `thread-agent-groups/${two.id}`, { position: 0 }).status, 200);
  assert.deepEqual(names("me"), ["Two", "One group"]);
  // An agent is in one group: putting it in another moves it.
  const members = () => Object.fromEntries(call("me", "GET", "thread-agent-groups").body.groups.map((g) => [g.name, g.agent_ids]));
  call("me", "PATCH", `thread-agent-groups/${two.id}`, { agent_ids: [a] });
  assert.deepEqual(members(), { Two: [a], "One group": [b] });
  call("me", "PATCH", `thread-agent-groups/${one.id}`, { agent_ids: [a, b] });
  assert.deepEqual(members(), { Two: [], "One group": [a, b] });
  call("me", "DELETE", `thread-agents/${b}`);
  assert.deepEqual(call("me", "GET", "thread-agent-groups").body.groups[1].agent_ids, [a]);
  call("me", "DELETE", `thread-agent-groups/${one.id}`);
  assert.deepEqual([names("me"), call("me", "GET", "thread-agents").body.agents.length], [["Two"], 1]);
  assert.equal(events, before + 5);
});
