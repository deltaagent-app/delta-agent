import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createProjectActionsMock } = await import("../src/lib/mockProjectActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

const FOLDER = { start: "new_folder", name: "Atlas", folder: "/work/atlas" };
const CLONE = { ...FOLDER, start: "clone", url: "https://git.example.com/owner/atlas.git" };

/** The demo's threads with projects that exist in a list, and clones the test ends. */
function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = FOLDER;
  const projects = [];
  const places = [];
  const clones = new Map();
  const create = (input) => {
    projects.push({ id: `prj_${projects.length + 1}`, name: input.name, archived: false });
    return { status: 201, body: projects.at(-1) };
  };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail: (status, code) => ({ status, body: { code } }),
    compose: (_content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, actions: [{ name: "create_project", input: plan }], ...(research ? { research: { pages: [] } } : {}),
    }),
    people: () => [{ id: "one", name: "One" }, { id: "two", name: "Two" }],
    proposals: {
      access: () => null, target: () => null, readable: () => true, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => projects.find((project) => project.id === id),
    },
    projectActions: createProjectActionsMock({
      nowIso: () => new Date().toISOString(),
      create(input, runsIn, ended) {
        places.push(runsIn);
        if (input.start !== "clone") return create(input);
        const id = `cln_${clones.size + 1}`;
        clones.set(id, (error) => ended(error ? { status: 502, body: { error: { message: error } } } : create(input)));
        return { status: 202, body: { id } };
      },
      stop: (id) => clones.delete(id),
    }),
  });
  const call = (method, path, body = {}, as = "one") => mock.route(as, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const last = (thread) => call("GET", `threads/${thread}`).body.messages.flatMap((message) => message.actions ?? []).at(-1);
  return {
    call, last, projects, clones, places,
    ask(thread, input = FOLDER) {
      plan = input;
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Make it" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(100);
      return last(thread);
    },
    thread(autonomy) {
      const agent = call("POST", "thread-agents", { name: "Scout", project_ids: [], autonomy }).body;
      return { agent: agent.id, id: call("POST", "threads", { title: "T", agent_id: agent.id }).body.id };
    },
    decide: (thread, decision, more = decision === "accept" ? { runs_in: "host" } : {}) => call("POST", `threads/${thread}/actions/${last(thread).id}`, { decision, ...more }),
  };
}

test("a new project waits at every level, for the person who chooses sandbox or host, and is linked to its agent", (t) => {
  const w = world(t);
  for (const [level, approval] of [["ask", "ask_first"], ["manage", "new_project"], ["autopilot", "new_project"]]) {
    const { id, agent } = w.thread(level);
    const before = w.projects.length;
    const asked = w.ask(id);
    assert.deepEqual([asked.state, asked.approval], ["waiting", approval]);
    assert.equal(w.decide(id, "accept", {}).status, 400, "nothing is made without the choice");
    assert.deepEqual([w.projects.length, w.last(id).state], [before, "waiting"]);
    assert.equal(w.decide(id, "accept", { runs_in: "sandbox" }).body.state, "done");
    assert.deepEqual([w.projects.length, w.places.at(-1)], [before + 1, "sandbox"]);
    const made = w.projects.at(-1).id;
    assert.deepEqual(w.last(id).project, { id: made, name: "Atlas", access: "ok" });
    const links = w.call("GET", "thread-agents").body.agents.find((candidate) => candidate.id === agent).projects;
    assert.deepEqual(links.map((project) => project.id), [made]);
  }
  const { id } = w.thread("autopilot");
  w.call("PATCH", `threads/${id}`, { research: true });
  assert.equal(w.ask(id).approval, "untrusted");
});

test("a clone runs on; it can be stopped, and one that fails asks again", (t) => {
  const w = world(t);
  const { id } = w.thread("manage");
  w.ask(id, CLONE);
  assert.deepEqual([w.decide(id, "accept").body.state, w.last(id).clone_job], ["running", "cln_1"]);
  assert.equal(w.decide(id, "accept").body.state, "running");
  w.clones.get("cln_1")("the repository was not cloned: no such branch");
  assert.deepEqual([w.last(id).state, w.last(id).error, w.last(id).clone_job],
    ["waiting", "the repository was not cloned: no such branch", undefined]);
  w.decide(id, "accept");
  w.clones.get("cln_2")();
  assert.deepEqual([w.last(id).state, w.last(id).error, w.projects.length], ["done", undefined, 1]);

  w.ask(id, CLONE);
  w.decide(id, "accept");
  const late = w.clones.get("cln_3");
  assert.equal(w.decide(id, "reject").body.state, "rejected");
  assert.equal(w.clones.has("cln_3"), false);
  late("too late");
  assert.deepEqual([w.last(id).state, w.projects.length], ["rejected", 1]);
});

test("someone else's agent gets no link to the project it creates", (t) => {
  const w = world(t);
  w.projects.push({ id: "prj_theirs", name: "Theirs", archived: false });
  const lead = w.call("POST", "thread-agents", { name: "Lead", project_ids: ["prj_theirs"], shared: true }, "two").body.id;
  const links = () => w.call("GET", "thread-agents", {}, "two").body.agents.find(({ id }) => id === lead).projects.map(({ id }) => id);
  const thread = w.call("POST", "threads", { title: "T", agent_id: lead }).body.id;
  const card = w.ask(thread);
  assert.deepEqual([card.state, card.approval, card.input.unlinked], ["waiting", "new_project", true]);
  const made = w.decide(thread, "accept").body;
  assert.deepEqual([made.state, made.project.access], ["done", "ok"]);
  assert.deepEqual(links(), ["prj_theirs"]);
  // The owner's own thread links it.
  const own = w.thread("manage");
  assert.equal(w.ask(own.id).input.unlinked, undefined);
});

test("deleting a thread stops the clone it runs", (t) => {
  const w = world(t);
  const { id } = w.thread("autopilot");
  w.ask(id, CLONE);
  assert.equal(w.decide(id, "accept").body.clone_job, "cln_1");
  assert.equal(w.clones.size, 1);
  assert.deepEqual(w.call("DELETE", `threads/${id}`).body, { id, deleted: true });
  assert.equal(w.clones.size, 0);
  assert.equal(w.call("DELETE", `threads/${id}`).status, 404);
});
