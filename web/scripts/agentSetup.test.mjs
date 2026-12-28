import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { chosenProposals, madeBefore, openProposals, sameDraft, setupScreen, splitResults } = await import("../src/lib/agentSetup.ts");
const { createAgentSetupsMock } = await import("../src/lib/mockAgentSetups.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

const proposed = (id, state = "proposed") => ({ id, name: id, state });
const setup = (extra = {}) => ({ project_id: "p", answers: {}, scan: false, files: [], listed: 0, revision: 0, agents: [], made: [], ...extra });

test("the screen follows from what the server keeps", () => {
  const open = { revision: 1, agents: [proposed("a"), proposed("b", "created")] };
  assert.equal(setupScreen(setup(), false), "questions");
  assert.equal(setupScreen(setup({ job: { state: "pending" } }), true), "writing");
  assert.equal(setupScreen(setup({ job: { state: "failed" } }), false), "failed");
  assert.equal(setupScreen(setup({ job: { state: "failed" } }), true), "questions");
  assert.equal(setupScreen(setup({ job: { state: "cancelled" } }), false), "questions");
  assert.equal(setupScreen(setup(open), false), "review");
  assert.equal(setupScreen(setup(open), true), "questions");
  // A failed change stands above the proposal it did not change.
  assert.equal(setupScreen(setup({ ...open, job: { state: "failed", request: "x" } }), false), "review");
  // Every agent is created: there are questions for more.
  assert.equal(setupScreen(setup({ revision: 1, agents: [proposed("a", "created"), proposed("b", "deleted")] }), false), "questions");
});

test("only open proposals the person kept are approved", () => {
  const view = setup({
    revision: 2, agents: [proposed("a"), proposed("b"), proposed("c", "created")],
    made: [{ id: "c", name: "c" }, { id: "old", name: "old" }, { id: "gone", name: "gone", deleted: true }],
  });
  assert.deepEqual(openProposals(view).map(({ id }) => id), ["a", "b"]);
  assert.deepEqual(chosenProposals(view, new Set(["b", "c"])), ["a"]);
  assert.deepEqual(madeBefore(view, "review").map(({ id }) => id), ["old"]);
  assert.deepEqual(madeBefore(view, "questions").map(({ id }) => id), ["c", "old"]);
  const { made, failed } = splitResults([
    { id: "a", outcome: "created", agent: { id: "a" } }, { id: "b", outcome: "existing", agent: { id: "b" } }, { id: "c", outcome: "failed", error: { code: "conflict", message: "" } },
  ]);
  assert.deepEqual([made.map(({ id }) => id), failed.map(({ id }) => id)], [["a", "b"], ["c"]]);
});

test("a skipped answer and an empty one are the same draft", () => {
  assert.ok(sameDraft({ answers: {}, scan: false }, { answers: { goal: "  ", work: undefined }, scan: false }));
  assert.ok(!sameDraft({ answers: {}, scan: false }, { answers: {}, scan: true }));
  assert.ok(!sameDraft({ answers: { work: "mixed" }, scan: false }, { answers: {}, scan: false }));
});

/** The demo server with two projects; "closed" is out of reach for everyone but Ada. */
function demo() {
  let next = 0;
  let paused = false;
  const base = {
    makeId: (prefix) => `${prefix}_${++next}`, nowIso: () => new Date().toISOString(), emit: () => {},
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }),
  };
  const names = { empty: "Empty", repo: "Repo", closed: "Closed" };
  const threads = createThreadsMock({
    ...base, proposals: { access: () => null, target: () => null, readable: () => true, dismissed: () => false, project: (id) => names[id] && { id, name: names[id], archived: false } },
  });
  const setups = createAgentSetupsMock({
    ...base, delayMs: 1, agents: threads.agents,
    refuse: () => (paused ? base.fail(409, "paused", "paused") : null),
    reach: () => null,
    project: (id) => names[id] && { id, name: names[id], archived: false, repository: id === "repo" },
  });
  const call = (method, path, input = {}, owner = "ada") => setups.route(owner, method, new URL(`/api/thread-agent-setups/${path}`, "http://mock"), input);
  const propose = async (project, input, owner) => {
    const started = call("POST", `${project}/job`, { client_id: base.makeId("client"), ...input }, owner);
    assert.equal(started.status, 201);
    assert.equal(started.body.job.state, "pending");
    await new Promise((resolve) => setTimeout(resolve, 15));
    return call("GET", project, {}, owner).body;
  };
  const agents = (owner = "ada") => threads.route(owner, "GET", new URL("/api/thread-agents", "http://mock"), {}).body.agents;
  return { call, propose, agents, pause: (on) => { paused = on; } };
}

for (const project of ["empty", "repo"]) {
  test(`every question skipped still leads to agents in the ${project} project`, async () => {
    const { call, propose, agents } = demo();
    assert.equal(call("GET", project).body.scan_offered, project === "repo");
    if (project === "repo") call("PATCH", project, { answers: {}, scan: true });
    const view = await propose(project, { revision: 0 });
    assert.equal(view.revision, 1);
    assert.equal(view.files.length > 0, project === "repo");
    const ids = view.agents.map(({ id }) => id);
    const { results } = call("POST", `${project}/approve`, { agents: ids }).body;
    assert.deepEqual(results.map(({ outcome }) => outcome), ids.map(() => "created"));
    assert.deepEqual(agents().map(({ id, projects }) => [id, projects.map((link) => link.id)]), ids.map((id) => [id, [project]]));
    // A second click returns the same agents.
    const again = call("POST", `${project}/approve`, { agents: ids }).body.results;
    assert.deepEqual(again.map(({ outcome, agent }) => [outcome, agent.id]), ids.map((id) => ["existing", id]));
    assert.equal(agents().length, ids.length);
  });
}

test("a requested change shows in the next proposal and spares created agents", async () => {
  const { call, propose } = demo();
  const first = await propose("empty", { revision: 0 });
  call("POST", "empty/approve", { agents: [first.agents[0].id] });
  const next = await propose("empty", { revision: 1, request: "Without the Reviewer please" });
  assert.equal(next.request, "Without the Reviewer please");
  assert.deepEqual(next.agents.map(({ name }) => name), ["Triager"]);
  assert.deepEqual(next.made.map(({ name }) => name), ["Planner"]);
  assert.equal(call("POST", "empty/job", { client_id: "late", revision: 1 }).body.error.code, "setup_stale");
});

test("a failure keeps the answers, and answers are each person's own", async () => {
  const { call, propose, pause } = demo();
  call("PATCH", "empty", { answers: { goal: "fail please", work: "research" }, scan: false });
  const failed = await propose("empty", { revision: 0 });
  assert.deepEqual([failed.job.state, failed.job.failure, failed.answers.work], ["failed", "provider_failed", "research"]);
  assert.deepEqual(call("GET", "empty", {}, "bob").body.answers, {});
  assert.equal(call("PATCH", "empty", { answers: { autonomy: "autopilot" } }).status, 400);
  pause(true);
  assert.equal(call("POST", "empty/job", { client_id: "c", revision: 0 }).body.error.code, "paused");
  assert.equal(call("DELETE", "empty").body.deleted, true);
  assert.deepEqual(call("GET", "empty").body.answers, {});
});

test("one agent that cannot be created leaves the others", async () => {
  const { call, propose, agents } = demo();
  call("PATCH", "empty", { answers: { goal: "refuse one" }, scan: false });
  const view = await propose("empty", { revision: 0 });
  const { results } = call("POST", "empty/approve", { agents: view.agents.map(({ id }) => id) }).body;
  assert.deepEqual(results.map(({ outcome }) => outcome), ["created", "created", "failed"]);
  assert.equal(agents().length, 2);
  assert.deepEqual(call("GET", "empty").body.agents.map(({ state }) => state), ["created", "created", "proposed"]);
});

test("an edited agent is created as edited; a stale edit is refused", async () => {
  const { call, propose, agents } = demo();
  const [agent] = (await propose("empty", { revision: 0 })).agents;
  const change = { id: agent.id, name: "Lead", purpose: "Leads.", instructions: "Lead.", autonomy: "autopilot", limits: { tasks_before_asking: 0 } };
  assert.equal(call("PATCH", "empty", { revision: 9, agent: change }).body.error.code, "setup_stale");
  assert.equal(call("PATCH", "empty", { revision: 1, agent: change }).body.agents[0].name, "Lead");
  call("POST", "empty/approve", { agents: [agent.id] });
  const [made] = agents();
  assert.deepEqual([made.name, made.instructions, made.autonomy, made.limits], ["Lead", "Leads.\n\nLead.", "autopilot", { tasks_before_asking: 0 }]);
  assert.equal(call("PATCH", "empty", { revision: 1, agent: change }).body.error.code, "setup_agent_created");
});
