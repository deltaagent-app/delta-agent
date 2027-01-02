import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { createIssueActionsMock } = await import("../src/lib/mockIssueActions.ts");
const { createProjectActionsMock } = await import("../src/lib/mockProjectActions.ts");
const { createTaskActionsMock } = await import("../src/lib/mockTaskActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { planEdit, removeItem } = await import("../src/lib/agentPlans.ts");

// The demo's plans follow the server: nothing in Work before the approval,
// everything once after it, and work that starts when what it waits for is
// done and merged.

const item = (id, ...blocked_by) => ({ id, title: `Do ${id}`, description: "Done when: it works", priority: 2, labels: [], blocked_by, difficulty: "small", reason: "One line" });
const DRAFT = { name: "draft_plan", input: { parent: { title: "The goal", priority: 1 }, items: [item("c", "b"), item("a"), item("b", "a")] } };
const NEW = { ...DRAFT, input: { ...DRAFT.input, new_project: { start: "new_folder", name: "Fresh", folder: "/tmp/fresh" } } };

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  let clone;
  const now = () => new Date().toISOString();
  const world = { tracker: undefined, unmerged: new Set(), projects: new Set(["prj_a"]), closed: new Set(), subs: { total: 0, closed: 0 }, pause: null, project: () => ({ status: 201, body: { id: "prj_new" } }) };
  const tasks = new Map();
  const issues = new Map();
  const closes = [];
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const tasksOf = (id) => [...tasks.values()].filter((task) => task.issue_id === id);
  const find = (ref, project) => {
    const issue = [...issues.values()].find((candidate) => (candidate.id === ref || candidate.identifier === ref) && candidate.project_id === project);
    return issue && { ...issue, task_list: tasksOf(issue.id), blocked_by_issues: issue.blocked_by.map((id) => issues.get(id)).filter(Boolean), sub_issues: world.subs, events: [] };
  };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`, nowIso: now, emit: () => {}, fail,
    compose: (_content, _earlier, _thread, research) => ({ text: "ok", delayMs: 1, chunkMs: 1, actions: plan, ...(research ? { research: { pages: [] } } : {}) }),
    refuse: () => world.pause,
    actsIn: () => "prj_a",
    unmerged: (task) => (world.unmerged.has(task) ? "unmerged" : undefined),
    proposals: {
      access: (id) => (world.closed.has(id) ? fail(403, "project_forbidden", "no member") : null), target: () => null, readable: (id) => !world.closed.has(id),
      dismissed: () => false, file: () => null, ref: (id) => issues.get(id),
      project: (id) => (world.projects.has(id) ? { id, name: id, archived: false } : undefined),
    },
    issueActions: createIssueActionsMock({
      detail: find, exportsTo: () => world.tracker, place: () => "",
      create(_by, project, input) {
        const id = `iss_${++next}`;
        const issue = { id, identifier: `A-${issues.size + 1}`, project_id: project, blocked_by: [], ...input };
        issues.set(id, issue);
        return { status: 201, body: issue };
      },
      close(by, id, task) {
        closes.push([by.agent, id, task]);
        issues.get(id).status = "done";
      },
    }, fail),
    projectActions: createProjectActionsMock({
      nowIso: now,
      create(input, _runsIn, ended) {
        if (input.start !== "clone") return world.project();
        clone = ended;
        return { status: 202, body: { id: "cln_1" } };
      },
      stop: () => {},
    }),
    taskActions: createTaskActionsMock({
      nowIso: now, fail, task: (id) => tasks.get(id), issue: find, issueTasks: tasksOf,
      async start(_by, _project, { issue }) {
        const task = { id: `tsk_${++next}`, status: "running", title: issues.get(issue).title, issue_id: issue };
        tasks.set(task.id, task);
        issues.get(issue).status = "in_progress";
        return { status: 201, body: task };
      },
      change: async () => ({ status: 200, body: {} }), reorder: async () => ({ status: 200, body: {} }),
      finish(_by, id) {
        tasks.get(id).status = "done";
        return { status: 200, body: tasks.get(id) };
      },
    }),
  });
  const call = (method, path, body = {}, as = "one") => mock.route(as, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const settle = async () => {
    mock.workChanged();
    t.mock.timers.tick(400);
    await new Promise((resolve) => setImmediate(resolve));
  };
  const read = (thread, as) => call("GET", `threads/${thread}`, {}, as).body.messages.flatMap(({ plans }) => plans ?? [])[0];
  return Object.assign(world, {
    call, settle, read, tasks, issues, closes, fail,
    endClone: (result) => clone(result),
    async ask(action, thread = call("POST", "threads", { title: "T" }).body.id) {
      plan = [action];
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      const made = read(thread);
      const path = `threads/${thread}/plans/${made?.id}`;
      return { thread, plan: made, path, approve: (body = {}) => call("POST", `${path}/approve`, { revision: read(thread).revision, ...body }) };
    },
    /** The agent finishes the task of an item by itself, after its turn. */
    async agentFinishes(thread, item) {
      const task = item.start.tasks[0].id;
      tasks.get(task).status = "review";
      issues.get(item.issue_id).status = "in_review";
      plan = [{ name: "finish_task", input: { task_id: task } }];
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go on" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      await new Promise((resolve) => setImmediate(resolve));
      return [task, tasks.get(task).status, issues.get(item.issue_id).status];
    },
    /** Finishes the issue of an item, with its task. */
    finish(item, status = "done") {
      issues.get(item.issue_id).status = status;
      for (const task of tasksOf(item.issue_id)) task.status = status === "in_review" ? "review" : "done";
    },
  });
}
const by = (plan, id) => plan.items.find((candidate) => candidate.id === id);

test("a plan changes nothing before its approval, which creates every issue once and blockers first", async (t) => {
  const w = world(t);
  const { thread, plan, approve } = await w.ask(DRAFT);
  assert.deepEqual([plan.state, plan.revision, w.issues.size], ["draft", 1, 0]);
  const made = approve();
  assert.equal(made.status, 200);
  assert.deepEqual([...w.issues.values()].map(({ title, status }) => [title, status]), [["The goal", "todo"], ["Do a", "todo"], ["Do b", "todo"], ["Do c", "todo"]]);
  assert.deepEqual(made.body.items.map(({ id, issue }) => [id, issue.identifier]), [["c", "A-4"], ["a", "A-2"], ["b", "A-3"]]);
  assert.equal(made.body.starts, undefined, "starting is a choice of its own");
  assert.deepEqual([approve().status, w.issues.size], [200, 4]);
  await w.settle();
  assert.equal(w.tasks.size, 0);
  assert.equal(w.read(thread).state, "created");
});

test("an edit of an old revision and a circle are refused, and a change in the chat keeps the person's edits", async (t) => {
  const w = world(t);
  const { thread, plan, path, approve } = await w.ask(DRAFT);
  const edited = w.call("PUT", path, planEdit(plan, { items: removeItem(plan.items, "b") }));
  assert.deepEqual([edited.status, edited.body.revision, edited.body.edited, by(edited.body, "c").blocked_by], [200, 2, true, ["a"]]);
  assert.equal(w.call("PUT", path, planEdit(plan)).body.error.code, "plan_stale");
  assert.equal(w.call("POST", `${path}/approve`, { revision: 1 }).body.error.code, "plan_stale");
  const circle = w.call("PUT", path, planEdit(edited.body, { items: [{ ...by(plan, "a"), blocked_by: ["c"] }, by(edited.body, "c")] }));
  assert.equal(circle.status, 400);
  assert.match(circle.body.error.message, /"Do a" waits for "Do c" and "Do c" waits for "Do a"/);

  assert.equal((await w.ask({ name: "revise_plan", input: { items: [item("d", "c")] } }, thread)).plan.revision, 3);
  assert.deepEqual([w.read(thread).items.map(({ id }) => id), w.read(thread).turn], [["c", "a", "d"], 3]);
  approve();
  assert.equal(w.call("PUT", path, planEdit(w.read(thread))).body.error.code, "plan_state");
  assert.equal(w.call("DELETE", path).body.error.code, "plan_state");
});

test("a new project comes first; when it fails there are no issues and the plan stays", async (t) => {
  const w = world(t);
  const { thread, approve } = await w.ask(NEW);
  w.project = () => w.fail(409, "illegal_transition", "the folder has files");
  assert.deepEqual([approve().status, w.read(thread).state], [400, "draft"], "the person who approves it chooses sandbox or host");
  const failed = approve({ start: true, runs_in: "sandbox" });
  assert.deepEqual([failed.status, failed.body.state, failed.body.error, w.issues.size], [200, "draft", "the folder has files", 0]);

  const other = await w.ask({ ...NEW, input: { ...NEW.input, new_project: { ...NEW.input.new_project, start: "clone", url: "https://example.com/a.git" } } });
  assert.deepEqual([other.approve({ runs_in: "host" }).body.state, w.read(other.thread).clone_job], ["creating", "cln_1"]);
  assert.equal(other.approve({ runs_in: "host" }).body.state, "creating", "a second approval starts no second clone");
  w.endClone(w.fail(502, "clone_failed", "no such repository"));
  assert.deepEqual([w.read(other.thread).state, w.read(other.thread).error, w.issues.size], ["draft", "no such repository", 0]);

  w.projects.add("prj_new");
  w.project = () => ({ status: 201, body: { id: "prj_new" } });
  assert.equal(approve({ runs_in: "host" }).body.state, "created");
  assert.deepEqual([w.read(thread).project.id, w.issues.size], ["prj_new", 4]);
});

test("work starts once what it waits for is done and merged, and never more at once than allowed", async (t) => {
  const w = world(t);
  const { thread, approve } = await w.ask(DRAFT);
  approve({ start: true });
  await w.settle();
  let plan = w.read(thread);
  assert.deepEqual([w.tasks.size, by(plan, "a").start.state, by(plan, "b").wait.why, plan.at_once], [1, "done", "blocked", 3]);
  assert.equal(w.call("GET", `threads/${thread}`).body.messages[0].actions, undefined, "a start shows on the plan alone");
  w.finish(by(plan, "a"), "in_review");
  await w.settle();
  assert.deepEqual([w.tasks.size, by(w.read(thread), "b").wait.why], [1, "blocked"]);
  const [first] = w.tasks.keys();
  // Its task is done, and a person has not closed the issue.
  w.tasks.get(first).status = "done";
  await w.settle();
  assert.deepEqual([w.tasks.size, by(w.read(thread), "b").wait.why], [1, "issue_open"]);
  w.unmerged.add(first);
  w.finish(by(plan, "a"));
  await w.settle();
  assert.deepEqual([w.tasks.size, by(w.read(thread), "b").wait.why], [1, "unmerged"]);
  w.unmerged.clear();
  await w.settle();
  assert.equal(w.tasks.size, 2);

  // A person finishes one without a task; another is cancelled.
  plan = w.read(thread);
  w.finish(by(plan, "b"), "cancelled");
  await w.settle();
  assert.deepEqual([w.tasks.size, by(w.read(thread), "c").wait.why], [2, "cancelled"]);
  w.issues.get(by(plan, "b").issue_id).status = "done";
  w.call("PATCH", "thread-agents/builtin", { limits: { tasks_before_asking: 0 } });
  await w.settle();
  assert.deepEqual([w.tasks.size, by(w.read(thread), "c").wait.why], [2, "many_tasks"]);
  w.call("PATCH", "thread-agents/builtin", { limits: {} });
  await w.settle();
  w.finish(by(plan, "c"));
  await w.settle();
  assert.deepEqual([w.tasks.size, w.read(thread).starts], [3, "done"]);
});

test("an agent on Autopilot closes the step whose task it finished, and the plan goes on", async (t) => {
  const w = world(t);
  w.call("PATCH", "thread-agents/builtin", { autonomy: "autopilot" });
  const { thread, approve } = await w.ask(DRAFT);
  approve({ start: true });
  await w.settle();
  const step = by(w.read(thread), "a");
  const [task, ...now] = await w.agentFinishes(thread, step);
  assert.deepEqual(now, ["done", "done"]);
  assert.deepEqual(w.closes.map(([, ...rest]) => rest), [[step.issue_id, task]], "the step, not its parent");
  await w.settle();
  const plan = w.read(thread);
  assert.deepEqual([w.tasks.size, by(plan, "b").start.state, plan.parent.issue.status], [2, "done", "todo"]);

  // With a sub-issue open it stays the person's, and the plan says so.
  w.subs = { total: 2, closed: 1 };
  assert.deepEqual((await w.agentFinishes(thread, by(plan, "b"))).slice(1), ["done", "in_review"]);
  await w.settle();
  assert.deepEqual([w.closes.length, by(w.read(thread), "c").wait.why], [1, "issue_open"]);
});

test("a stop, a pause, a lower level and a lost project keep the work from starting", async (t) => {
  const w = world(t);
  const { thread, path, approve } = await w.ask(DRAFT);
  w.call("PUT", "thread-agents/builtin/pause", { paused: true });
  assert.equal(approve().body.error.code, "agent_paused");
  w.call("PUT", "thread-agents/builtin/pause", { paused: false });
  approve({ start: true });
  assert.equal(w.call("POST", `${path}/starts`, { on: false }).body.starts, "stopped");
  await w.settle();
  assert.equal(w.tasks.size, 0);
  const held = async (why) => {
    await w.settle();
    assert.deepEqual([w.read(thread).hold?.why, w.tasks.size], [why, 0]);
  };
  w.call("PUT", "thread-agents/builtin/pause", { paused: true });
  w.call("POST", `${path}/starts`, { on: true });
  await held("agent_paused");
  w.call("PATCH", "thread-agents/builtin", { autonomy: "ask" });
  w.call("PUT", "thread-agents/builtin/pause", { paused: false });
  await held("level");
  w.closed.add("prj_a");
  await w.settle();
  assert.deepEqual([w.read(thread).parent.title, w.read(thread).items, w.tasks.size], ["", [], 0]);
  w.closed.clear();
  w.call("POST", `${path}/starts`, { on: true });
  await w.settle();
  assert.equal(w.tasks.size, 1, "going on agrees to the lower level");
  assert.equal(w.call("GET", `threads/${thread}`, {}, "two").status, 404);
});

test("an outline names the tracker and the web pages behind it before the approval", async (t) => {
  const w = world(t);
  w.tracker = "github";
  const { thread, approve } = await w.ask(DRAFT);
  assert.equal(w.read(thread).tracker, "github");
  assert.equal(approve().body.error.code, "plan_stale");
  assert.equal(approve({ tracker: "github" }).body.state, "created");
  const chat = w.call("POST", "threads", { title: "R" }).body.id;
  w.call("PATCH", `threads/${chat}`, { research: true });
  assert.equal((await w.ask(DRAFT, chat)).plan.untrusted, true);
});
