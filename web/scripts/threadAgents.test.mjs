import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { createIssueActionsMock } = await import("../src/lib/mockIssueActions.ts");
const { agentProjects, chosenAgentId, linkedProjects, readOnlyThreads, startingSources, threadAgentName, threadsOf, withNewAgent } = await import("../src/lib/threadAgents.ts");

const link = (id, access = "ok") => ({ id, access, ...(access === "ok" ? { name: id } : {}) });
const agent = (...projects) => ({ id: "tag_a", projects });
const one = agent(link("prj_a"));

test("a chosen agent stays until the list says it is gone", () => {
  assert.equal(chosenAgentId("tag_a", null), "tag_a");
  assert.equal(chosenAgentId("tag_a", [one]), "tag_a");
  assert.equal(chosenAgentId("tag_a", []), "");
  assert.equal(chosenAgentId("", [one]), "");
});

test("only the built-in Agent works with every project", () => {
  const projects = [{ id: "prj_a" }, { id: "prj_b" }];
  const reach = (id, agents) => agentProjects(projects, linkedProjects(id, agents)).map((project) => project.id);
  assert.deepEqual(reach("", [one]), ["prj_a", "prj_b"]);
  assert.deepEqual(reach("tag_a", [one]), ["prj_a"]);
  assert.deepEqual(reach("tag_a", [agent(link("prj_b"), link("prj_a"))]), ["prj_a", "prj_b"]);
  assert.deepEqual(reach("tag_a", [agent(link("prj_gone", "missing"))]), []);
  // No links, an agent the list does not have (yet) and a thread still loading.
  assert.deepEqual(reach("tag_a", [agent()]), []);
  assert.deepEqual(reach("tag_x", [one]), []);
  assert.deepEqual(reach(undefined, [one]), []);
});

test("a new chat starts with the linked projects that are open, or none past the cap", () => {
  const many = (n) => Array.from({ length: n }, (_, i) => link(`prj_${i}`));
  const start = (...projects) => startingSources(agent(...projects), "UTC")?.projects ?? null;
  assert.deepEqual(startingSources(one, "UTC"), { projects: ["prj_a"], range: { preset: "last_7_days", timezone: "UTC" } });
  assert.deepEqual(start(link("prj_a"), link("prj_b", "no_access"), link("prj_c")), ["prj_a", "prj_c"]);
  assert.equal(start(link("prj_a", "no_access")), null);
  assert.equal(start(), null);
  assert.equal(startingSources(undefined, "UTC"), null);
  assert.equal(start(...many(10)).length, 10);
  assert.equal(start(...many(11)), null);
});

test("the list shows the chosen agent's threads, a search every agent's", () => {
  const threads = [{ id: "1" }, { id: "2", agent_id: "tag_a" }];
  assert.deepEqual(threadsOf(threads, "", false).map((t) => t.id), ["1"]);
  assert.deepEqual(threadsOf(threads, "tag_a", false).map((t) => t.id), ["2"]);
  assert.equal(threadsOf(threads, "tag_a", true).length, 2);
});

test("a thread whose agent is out of reach is in no agent's list and never the built-in one's", () => {
  const gone = { id: "3", agent_id: "tag_gone", agent_name: "Guide", agent_off: "deleted" };
  const threads = [{ id: "1" }, gone];
  assert.deepEqual(threadsOf(threads, "", false).map((t) => t.id), ["1"]);
  assert.deepEqual(threadsOf(threads, "tag_gone", false), []);
  assert.deepEqual(readOnlyThreads(threads), [gone]);
  assert.equal(threadAgentName(gone, [one]), "Guide");
  assert.equal(threadAgentName({ agent_id: "tag_a" }, [{ ...one, name: "Lead" }]), "Lead");
  assert.equal(threadAgentName({ agent_id: "tag_x" }, []), undefined);
  assert.equal(threadAgentName({}, [one]), "");
  assert.equal(linkedProjects("tag_gone", [one]).length, 0);
});

test("a new agent joins the person's own, before those of others", () => {
  const list = withNewAgent([{ id: "a" }, { id: "s", owner: "Bob" }], { id: "b" });
  assert.deepEqual(list.map((a) => a.id), ["a", "b", "s"]);
});

test("the mock confines an agent to its links, which change under its threads", () => {
  let next = 0;
  const names = { prj_a: "Atlas", prj_b: "Pulse" };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail: (status, code) => ({ status, body: { code } }),
    seedAgents: () => [
      { id: "tag_old", name: "Old", instructions: "", projects: [], links_notice: true, threads: 0 },
      { id: "tag_older", name: "Older", instructions: "", projects: [], links_notice: true, threads: 0 },
    ],
    sources: {
      max: 10,
      select: ({ projects }) => ({ stored: { projects: projects.map((id) => ({ id, access: "ok" })), range: { preset: "today", timezone: "UTC" } } }),
      describe: (thread, allows) => ({
        ...thread,
        sources: thread.sources && { ...thread.sources, projects: thread.sources.projects.map((p) => (allows(p.id) ? p : { ...p, access: "not_linked" })) },
      }),
    },
    proposals: {
      access: () => null, target: () => null, readable: (id) => id !== "prj_secret", dismissed: () => false,
      project: (id) => (names[id] ? { id, name: names[id], archived: false } : undefined),
      file: () => ({ status: 201, body: { id: "iss_1" } }), ref: () => ({ id: "iss_1" }),
    },
  });
  const call = (method, path, body = {}, owner = "one") => mock.route(owner, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const agents = () => call("GET", "thread-agents").body.agents;
  assert.equal(call("POST", "thread-agents", { name: "S", project_ids: ["prj_a", "prj_secret"] }).status, 403);
  assert.equal(call("POST", "thread-agents", { name: "S", project_id: "prj_a" }).status, 400);
  assert.equal(call("POST", "thread-agents", { name: " " }).status, 400);
  const lead = call("POST", "thread-agents", { name: "Lead", project_ids: ["prj_a"] }).body;
  assert.deepEqual(lead.projects, [{ id: "prj_a", name: "Atlas", access: "ok" }]);
  assert.equal(lead.links_notice, undefined);
  assert.equal(call("POST", "threads", { title: "T", agent_id: lead.id }, "two").status, 404);

  const thread = call("POST", "threads", { title: "T", agent_id: lead.id }).body;
  const attached = () => call("GET", `threads/${thread.id}`).body.sources.projects.map((p) => [p.id, p.access]);
  assert.deepEqual(attached(), [["prj_a", "ok"]]);
  assert.equal(call("PUT", `threads/${thread.id}/sources`, { projects: ["prj_b"] }).body.code, "agent_bound");
  assert.equal(call("PUT", `threads/${thread.id}/sources`, { projects: ["prj_a"] }).status, 200);
  const file = (project_id) => call("POST", `threads/${thread.id}/proposals`, { project_id, proposals: [{ key: "k", title: "Fix" }] });
  assert.equal(file("prj_b").body.code, "agent_bound");
  assert.equal(file("prj_a").status, 200);

  // The links change: the thread's attachment stays and says so.
  const relink = (id, project_ids) => call("PATCH", `thread-agents/${id}`, { project_ids });
  assert.deepEqual(relink(lead.id, ["prj_b"]).body.projects.map((p) => p.id), ["prj_b"]);
  assert.deepEqual(attached(), [["prj_a", "not_linked"]]);
  assert.equal(file("prj_a").body.code, "agent_bound");
  assert.equal(call("PATCH", `thread-agents/${lead.id}`, { name: "Leader" }).body.projects.length, 1);
  assert.deepEqual(relink(lead.id, []).body.projects, []);
  assert.equal(file("prj_b").body.code, "agent_bound");

  // The notice leaves an agent that gets a project, and all once dismissed.
  const noticed = () => agents().filter((a) => a.links_notice).map((a) => a.id);
  assert.deepEqual(noticed(), ["tag_old", "tag_older"]);
  relink("tag_old", ["prj_a"]);
  assert.deepEqual(noticed(), ["tag_older"]);
  assert.equal(call("POST", "thread-agents/links-notice/dismiss").status, 200);
  assert.deepEqual(noticed(), []);

  const plain = call("POST", "threads", { title: "Plain" }).body;
  assert.equal(call("PUT", `threads/${plain.id}/sources`, { projects: ["prj_b"] }).status, 200);
  assert.equal(agents().find((a) => a.id === lead.id).threads, 1);
  assert.equal(call("DELETE", `thread-agents/${lead.id}`).status, 200);
  assert.equal(call("GET", `threads/${thread.id}`).status, 404);
  assert.equal(call("GET", `threads/${plain.id}`).status, 200);
});

test("the mock acts at the agent's level, and a waiting change is decided once", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let filed = 0;
  const fail = (status, code) => ({ status, body: { code } });
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail,
    actsIn: () => "prj_a",
    issueActions: createIssueActionsMock({
      detail: () => undefined, exportsTo: () => undefined,
      create: (_by, _project, fields) => ({ status: 201, body: { id: `iss_${++filed}`, title: fields.title, priority: fields.priority } }),
    }, fail),
    compose: (content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, actions: [{ name: "create_issue", input: { title: content, priority: "high" } }], ...(research ? { research: { pages: [] } } : {}),
    }),
    proposals: {
      access: () => null, target: () => null, readable: () => true, dismissed: () => false,
      project: (id) => ({ id, name: "Atlas", archived: false }),
      ref: (id) => ({ id }),
    },
  });
  const call = (method, path, body = {}, owner = "one") => mock.route(owner, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const act = (thread) => {
    const { seq } = call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Fix it" }).body;
    for (let i = 0; i < 20; i++) t.mock.timers.tick(100);
    return call("GET", `threads/${thread}`).body.messages[seq - 1].actions[0];
  };
  assert.equal(call("GET", "thread-agents").body.builtin.autonomy, "manage");
  const thread = call("POST", "threads", { title: "T" }).body.id;
  const made = act(thread);
  assert.deepEqual([made.state, made.approval, made.issue.id, made.input.priority], ["done", undefined, "iss_1", "high"]);

  // Web research always asks; so does every change once the level says so.
  call("PATCH", `threads/${thread}`, { research: true });
  assert.equal(act(thread).approval, "untrusted");
  call("PATCH", `threads/${thread}`, { research: false });
  assert.equal(call("PATCH", "thread-agents/builtin", { autonomy: "all" }).status, 400);
  assert.equal(call("PATCH", "thread-agents/builtin", { autonomy: "ask" }).body.autonomy, "ask");
  assert.equal(call("GET", "thread-agents", {}, "two").body.builtin.autonomy, "manage");
  const waiting = act(thread);
  assert.deepEqual([waiting.state, waiting.approval, filed], ["waiting", "ask_first", 1]);

  const decide = (decision, owner) => call("POST", `threads/${thread}/actions/${waiting.id}`, { decision }, owner);
  assert.equal(decide("accept", "two").status, 404);
  assert.equal(decide("maybe").status, 400);
  assert.equal(decide("accept").body.issue.id, "iss_2");
  assert.equal(decide("accept").body.issue.id, "iss_2");
  assert.equal(decide("reject").status, 409);
  assert.equal(filed, 2);

  // An own agent acts in its linked project, and nowhere without one.
  const agent = call("POST", "thread-agents", { name: "Lead", project_ids: ["prj_b"], autonomy: "ask" }).body;
  assert.equal(agent.autonomy, "ask");
  const own = call("POST", "threads", { title: "T", agent_id: agent.id }).body.id;
  const card = act(own);
  assert.deepEqual([card.state, card.input.project_id], ["waiting", "prj_b"]);
  assert.deepEqual(call("PATCH", `thread-agents/${agent.id}`, { project_ids: [] }).body.projects, []);
  assert.equal(call("POST", `threads/${own}/actions/${card.id}`, { decision: "accept" }).body.code, "agent_bound");
  const { seq } = call("POST", `threads/${own}/messages`, { client_id: "none", content: "Fix it" }).body;
  for (let i = 0; i < 40; i++) t.mock.timers.tick(100);
  const { messages } = call("GET", `threads/${own}`).body;
  assert.equal(messages[seq - 1].actions, undefined);
  assert.match(messages.at(-1).content, /not linked/);
  assert.equal(filed, 2);
});

test("an issue closes without a card only when its person allows that and a task of it is done", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const issue = { id: "iss_1", identifier: "ATL-1", title: "Export", status: "in_review", labels: [], blocked_by_issues: [], children: [], events: [], task_list: [], external: { provider: "github" } };
  const judged = [];
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`, nowIso: () => new Date().toISOString(), emit: () => {}, fail, actsIn: () => "prj_a",
    issueActions: createIssueActionsMock({
      detail: () => issue, exportsTo: () => undefined, place: () => "",
      judged: (_by, id, reason, accepted) => judged.push([id, reason, accepted]),
    }, fail),
    compose: (_content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, readsTask: true, actions: [{ name: "close_issue", input: { issue: "ATL-1", reason: "All there." } }], ...(research ? { research: { pages: [] } } : {}),
    }),
    proposals: { access: () => null, target: () => null, readable: () => true, dismissed: () => false, project: (id) => ({ id, name: "Atlas", archived: false }), ref: (id) => ({ id }) },
  });
  const call = (method, path, body = {}) => mock.route("one", method, new URL("/api/" + path, "http://mock.invalid"), body);
  const thread = call("POST", "threads", { title: "T" }).body.id;
  const act = () => {
    const { seq } = call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Close it" }).body;
    for (let i = 0; i < 20; i++) t.mock.timers.tick(100);
    const { state, approval, error } = call("GET", `threads/${thread}`).body.messages[seq - 1].actions[0];
    return [state, approval, error];
  };
  const allow = (fields) => call("PATCH", "thread-agents/builtin", fields).body;
  issue.task_list = [{ id: "a", title: "A", status: "done" }];
  assert.deepEqual(allow({ close_tasks: true }), { autonomy: "manage", limits: {}, close_tasks: true });
  assert.deepEqual(act(), ["waiting", "closing", undefined], "the permission for tasks is another one");
  assert.deepEqual(allow({ close_issues: true, close_tasks: false }), { autonomy: "manage", limits: {}, close_issues: true });
  assert.deepEqual(act(), ["done", undefined, undefined]);
  assert.deepEqual(judged, [["iss_1", "All there.", false]]);
  issue.task_list = [];
  assert.deepEqual(act(), ["waiting", "closing", undefined], "nothing to check");
  issue.task_list = [{ id: "a", title: "A", status: "running" }];
  assert.deepEqual(act(), ["failed", undefined, 'ATL-1 stays open: its task "A": it is not finished (running)']);
  issue.task_list = [{ id: "a", title: "A", status: "done" }];
  call("PATCH", `threads/${thread}`, { research: true });
  assert.equal(act()[1], "untrusted");
  assert.equal(judged.length, 1);
  const own = call("POST", "thread-agents", { name: "Lead", project_ids: ["prj_a"], close_issues: true }).body;
  assert.equal(own.close_issues, true);
  assert.equal(call("PATCH", `thread-agents/${own.id}`, { close_issues: false }).body.close_issues, undefined);
  assert.equal(call("PATCH", `thread-agents/${own.id}`, { push_branches: true }).body.push_branches, true);
  assert.equal(call("PATCH", `thread-agents/${own.id}`, { push_branches: "yes" }).status, 400);
  assert.equal(call("PATCH", `thread-agents/${own.id}`, { push_branches: false }).body.push_branches, undefined);
});

test("the mock shares an agent as the server does", () => {
  let next = 0;
  const names = { prj_a: "Atlas", prj_b: "Pulse" };
  const people = [{ id: "ada", name: "Ada" }, { id: "bob", name: "Bob" }];
  let caller = "";
  const opens = { ada: ["prj_a", "prj_b"], bob: ["prj_a"] };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail: (status, code) => ({ status, body: { code } }),
    people: () => people,
    proposals: {
      access: () => null, target: () => null, readable: (id) => opens[caller].includes(id), dismissed: () => false,
      project: (id) => (names[id] ? { id, name: names[id], archived: false } : undefined),
      file: () => ({ status: 201, body: { id: "iss_1" } }), ref: () => ({ id: "iss_1" }),
    },
  });
  const call = (owner, method, path, body = {}) => {
    caller = owner;
    return mock.route(owner, method, new URL("/api/" + path, "http://mock.invalid"), body);
  };
  const list = (owner) => call(owner, "GET", "thread-agents").body.agents;
  assert.equal(call("ada", "POST", "thread-agents", { name: "Lead", shared: true }).status, 400);
  const { id } = call("ada", "POST", "thread-agents", { name: "Lead", autonomy: "autopilot", shared: true, project_ids: ["prj_a", "prj_b"] }).body;
  const [seen] = list("bob");
  assert.deepEqual([seen.owner, seen.autonomy, seen.projects.map((p) => p.id)], ["Ada", "manage", ["prj_a"]]);
  assert.doesNotMatch(JSON.stringify(seen), /Pulse|prj_b/);
  assert.equal(list("ada")[0].owner, undefined);

  // Only the owner changes it; the level is each person's own.
  assert.equal(call("bob", "PATCH", `thread-agents/${id}`, { name: "Mine" }).status, 404);
  assert.equal(call("bob", "DELETE", `thread-agents/${id}`).status, 404);
  assert.equal(call("ada", "PUT", `thread-agents/${id}/level`, { autonomy: "ask", instructions_version: 1 }).status, 400);
  const level = (autonomy, instructions_version) => call("bob", "PUT", `thread-agents/${id}/level`, { autonomy, instructions_version });
  assert.equal(level("autopilot", 1).body.autonomy, "autopilot");
  call("ada", "PATCH", `thread-agents/${id}`, { instructions: "New" });
  assert.deepEqual([list("bob")[0].autonomy, list("bob")[0].instructions_changed, list("bob")[0].autopilot_ended], ["manage", true, true]);
  assert.equal(level("autopilot", 1).status, 409);
  assert.equal(level(undefined, 2).body.autonomy, "manage");
  assert.equal(list("bob")[0].instructions_changed, undefined);

  // His thread and group follow the sharing, and she sees neither.
  const thread = call("bob", "POST", "threads", { title: "T", agent_id: id }).body;
  assert.equal(thread.agent_name, "Lead");
  const group = call("bob", "POST", "thread-agent-groups", { name: "G", agent_ids: [id] }).body.id;
  assert.equal(list("ada")[0].threads, 0);
  assert.equal(call("ada", "GET", `threads/${thread.id}`).status, 404);
  const off = () => call("bob", "GET", `threads/${thread.id}`).body.agent_off;
  const send = () => call("bob", "POST", `threads/${thread.id}/messages`, { client_id: `c${++next}`, content: "Hi" });
  call("ada", "PATCH", `thread-agents/${id}`, { shared: false });
  assert.deepEqual([off(), list("bob").length, send().body.code], ["not_shared", 0, "agent_unavailable"]);
  assert.deepEqual(call("bob", "GET", "thread-agent-groups").body.groups[0].agent_ids, []);
  assert.equal(call("bob", "PATCH", `thread-agent-groups/${group}`, { agent_ids: [] }).status, 200);
  call("ada", "PATCH", `thread-agents/${id}`, { shared: true });
  assert.deepEqual([off(), call("bob", "GET", "thread-agent-groups").body.groups[0].agent_ids], [undefined, [id]]);
  opens.bob = [];
  assert.equal(off(), "no_access");
  opens.bob = ["prj_a"];
  people[0].disabled = true;
  assert.equal(off(), "owner_off");
  delete people[0].disabled;
  assert.equal(call("ada", "PATCH", `thread-agents/${id}`, { project_ids: [] }).body.shared, undefined);
  assert.equal(off(), "not_shared");
  call("ada", "DELETE", `thread-agents/${id}`);
  const last = call("bob", "GET", `threads/${thread.id}`).body;
  assert.deepEqual([last.agent_off, last.agent_name, last.agent_id], ["deleted", "Lead", id]);
  assert.equal(call("bob", "PATCH", `threads/${thread.id}`, { research: true }).body.code, "agent_unavailable");
  assert.equal(call("bob", "PATCH", `threads/${thread.id}`, { title: "Kept" }).body.agent_off, "deleted");
  assert.equal(call("bob", "DELETE", `threads/${thread.id}`).status, 200);
});
