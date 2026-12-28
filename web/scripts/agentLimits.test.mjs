import assert from "node:assert/strict";
import test from "node:test";
import "./resolve-ts.mjs";
const { createIssueActionsMock } = await import("../src/lib/mockIssueActions.ts");
const { createIssueMock } = await import("../src/lib/mockIssues.ts");
const { createTaskActionsMock } = await import("../src/lib/mockTaskActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { LIMIT_DEFAULTS } = await import("../src/lib/mockAgentLimits.ts");
const { withLimit, withTurnsUnlimited } = await import("../src/lib/threadAgents.ts");

// The demo holds the limits of an agent, its pause, its activity and undo the
// way the server does, so the screens are tried against the real rules.

const PROJECT = "prj_a";
const START = (title) => ({ name: "start_task", input: { title, brief: "Do it.", difficulty: "small", reason: "One line" } });
const EDIT = (issue, fields) => ({ name: "update_issue", input: { issue, ...fields } });

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const state = { plan: [], left: 100, cost: 0, lost: false, day: 0 };
  let next = 0;
  const tasks = new Map();
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const nowIso = () => new Date(Date.now() + state.day * 86_400_000 + ++next).toISOString();
  const makeId = (prefix) => `${prefix}_${++next}`;
  const issues = createIssueMock({
    hasProjectSecret: () => false, fixtureProjectId: PROJECT, taskIds: {}, profileIds: { mara: "prf_m", jules: "prf_j", kai: "prf_k" }, triggerId: "trg_1",
    minutesAgo: (minutes) => new Date(Date.now() - minutes * 60_000).toISOString(), nowIso, makeId,
    tasks: () => [], task: () => undefined, taskView: () => undefined, profileSummary: () => undefined, profileActive: () => false,
    projectName: () => "Atlas", projectPath: () => "/srv/atlas", emit: () => {}, createTask: async () => ({ status: 500, body: {} }),
  });
  const make = (fields) => {
    const task = { id: makeId("tsk"), status: "running", ...fields };
    tasks.set(task.id, task);
    return task;
  };
  const mock = createThreadsMock({
    makeId, nowIso, fail, emit: () => {},
    compose: () => ({ text: "Done as asked", delayMs: 1, chunkMs: 1, actions: state.plan }),
    actsIn: () => PROJECT,
    issueActions: createIssueActionsMock(issues.agent, fail),
    taskActions: createTaskActionsMock({
      nowIso, fail,
      task: (id) => tasks.get(id), issue: (ref, project) => issues.agent.detail(ref, project), issueTasks: () => [],
      cost: () => state.cost,
      start: async (_by, _project, { title, choose }) => (state.left < (choose.keep_free ?? 0) ? fail(409, "kept_free", "less is left") : { status: 201, body: make({ title }) }),
      change: async (_by, id) => ({ status: 200, body: tasks.get(id) }),
      reorder: async () => ({ status: 200, body: {} }),
    }),
    proposals: {
      access: () => null, target: () => null, readable: () => !state.lost, dismissed: () => false, file: () => null,
      ref: (id) => issues.ref(id), project: (id) => (id === PROJECT ? { id, name: "Atlas", archived: false } : undefined),
    },
  });
  const call = (method, path, body = {}, as = "one") => mock.route(as, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  const tick = () => {
    for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
    return settle();
  };
  const last = (thread) => call("GET", `threads/${thread}`).body.messages.filter(({ role }) => role === "user").at(-1);
  const send = (thread, actions, content = "Go") => {
    state.plan = actions;
    return call("POST", `threads/${thread}/messages`, { client_id: makeId("c"), content });
  };
  return {
    state, tasks, call, tick, last, send, settle,
    issue: (ref) => issues.agent.detail(ref, PROJECT),
    edit: (ref, fields) => issues.agent.putBack(issues.agent.detail(ref, PROJECT).id, fields),
    thread: (fields = {}) => call("POST", "threads", { title: "T", ...fields }).body.id,
    limits: (limits, autonomy) => call("PATCH", "thread-agents/builtin", { limits, ...(autonomy ? { autonomy } : {}) }),
    activity: (query = "", agent = "builtin", as) => call("GET", `thread-agents/${agent}/activity${query}`, {}, as),
    async ask(thread, ...actions) {
      send(thread, actions);
      await tick();
      return last(thread).actions ?? [];
    },
  };
}

test("a limit left at the default of the level is not stored", () => {
  const { manage, autopilot } = LIMIT_DEFAULTS;
  assert.deepEqual(withLimit({}, manage, "tasks_per_day", 5), { tasks_per_day: 5 });
  assert.deepEqual(withLimit({ tasks_per_day: 5, turns_per_day: 0 }, manage, "tasks_per_day", 20), { turns_per_day: 0 });
  assert.deepEqual(withLimit({}, autopilot, "tasks_per_day", 20), { tasks_per_day: 20 });
});

test("no limit on automatic turns keeps their number, and off is not stored", (t) => {
  assert.deepEqual(withTurnsUnlimited({ turns_per_day: 0 }, true), { turns_per_day: 0, turns_unlimited: true });
  assert.deepEqual(withTurnsUnlimited({ turns_per_day: 0, turns_unlimited: true }, false), { turns_per_day: 0 });
  const { limits } = world(t);
  assert.deepEqual(limits({ turns_unlimited: true }).body.limits, { turns_unlimited: true });
  assert.deepEqual(limits({ turns_unlimited: false }).body.limits, {});
  assert.equal(limits({ turns_unlimited: 1 }).status, 400);
  assert.ok(Object.values(LIMIT_DEFAULTS).every(({ turns_unlimited }) => turns_unlimited === false));
});

test("only whole numbers within the bounds are limits", (t) => {
  const { limits, call } = world(t);
  for (const wrong of [{ tasks_per_day: -1 }, { tasks_per_day: 1.5 }, { kept_free_percent: 91 }, { other: 1 }, [], "3"]) {
    assert.equal(limits(wrong).status, 400, JSON.stringify(wrong));
  }
  assert.deepEqual(limits({ tasks_per_day: 0 }).body.limits, { tasks_per_day: 0 });
  assert.deepEqual(call("PATCH", "thread-agents/builtin", { autonomy: "autopilot" }).body.limits, { tasks_per_day: 0 }, "a level keeps them");
});

test("tasks a day wait at every level, and a new day starts at nothing", async (t) => {
  const { ask, thread, limits, state, tasks } = world(t);
  for (const level of ["autopilot", "manage", "ask"]) {
    limits({ tasks_per_day: 0 }, level);
    const [action] = await ask(thread(), START("One"));
    assert.deepEqual([action.state, action.approval, action.limit], ["waiting", "tasks_today", "tasks_today"], level);
  }
  limits({ tasks_per_day: 1 }, "autopilot");
  const [first, second] = await ask(thread(), START("One"), START("Two"));
  assert.deepEqual([first.state, second.approval, tasks.size], ["done", "tasks_today", 1]);
  state.day = 1;
  assert.equal((await ask(thread(), START("Three")))[0].state, "done");
});

test("money holds a start and a message, not a stop", async (t) => {
  const { ask, thread, limits, state, last } = world(t);
  const chat = thread();
  limits({ spend_per_day_cents: 200 }, "autopilot");
  const [made] = await ask(chat, START("One"));
  state.cost = 200;
  const task_id = made.tasks[0].id;
  const [again] = await ask(thread(), START("Two"));
  assert.deepEqual([again.state, again.approval], ["waiting", "spent_today"]);
  assert.equal((await ask(thread(), { name: "stop_task", input: { task_id } }))[0].approval, undefined);
  assert.equal(last(chat).actions[0].state, "done");
});

test("what is kept free holds a start until the person accepts it, once", async (t) => {
  const { ask, thread, call, limits, state, tick, last, tasks } = world(t);
  limits({}, "autopilot");
  state.left = 5;
  const chat = thread();
  const [held] = await ask(chat, START("One"));
  assert.deepEqual([held.state, held.approval, held.limit, tasks.size], ["waiting", "kept_free", "kept_free", 0]);
  assert.equal(call("POST", `threads/${chat}/actions/${held.id}`, { decision: "accept" }).status, 200);
  await tick();
  assert.deepEqual([last(chat).actions[0].state, tasks.size], ["done", 1]);
  assert.equal((await ask(chat, START("Two")))[0].approval, "kept_free");

  // A card accepted for another reason asks again, about this.
  limits({}, "ask");
  const asking = thread();
  const [card] = await ask(asking, START("Three"));
  assert.equal(card.approval, "ask_first");
  call("POST", `threads/${asking}/actions/${card.id}`, { decision: "accept" });
  await tick();
  assert.deepEqual([last(asking).actions[0].state, last(asking).actions[0].approval], ["waiting", "kept_free"]);
});

test("a pause stops a turn that runs and a card that waits, for one person", async (t) => {
  const { ask, thread, call, send, tick, last, limits, tasks } = world(t);
  limits({ tasks_per_day: 0 });
  const chat = thread();
  const [card] = await ask(chat, START("One"));
  limits({});
  const running = thread();
  send(running, [START("Two")]);
  assert.equal(call("PUT", "thread-agents/builtin/pause", { paused: "yes" }).status, 400);
  assert.equal(call("PUT", "thread-agents/tag_gone/pause", { paused: true }).status, 404);
  assert.deepEqual(call("PUT", "thread-agents/builtin/pause", { paused: true }).body, { paused: true });
  await tick();
  assert.deepEqual([last(running).state, last(running).actions, tasks.size], ["completed", undefined, 0]);
  assert.equal(call("GET", "thread-agents").body.builtin.paused, true);
  assert.equal(call("GET", "thread-agents", {}, "two").body.builtin.paused, undefined);

  const refused = call("POST", `threads/${chat}/actions/${card.id}`, { decision: "accept" });
  assert.deepEqual([refused.status, refused.body.error.code], [409, "agent_paused"]);
  call("PUT", "thread-agents/builtin/pause", { paused: false });
  assert.equal(call("POST", `threads/${chat}/actions/${card.id}`, { decision: "accept" }).status, 200);
  await tick();
  assert.equal(tasks.size, 1);
});

test("the activity is newest first, in pages, and only the person's own", async (t) => {
  const { ask, thread, activity, call } = world(t);
  const [one, two] = [thread(), thread()];
  await ask(one, START("First"), START("Second"));
  await ask(two, START("Third"));
  const page = activity("?limit=2").body;
  assert.deepEqual(page.entries.map(({ title }) => title), ["Third", "Second"]);
  assert.deepEqual([page.entries[0].thread_id, page.entries[0].why], [two, "Go"]);
  const rest = activity(`?limit=2&before=${page.next}`).body;
  assert.deepEqual([rest.entries.map(({ title }) => title), rest.next], [["First"], undefined]);
  assert.deepEqual(page.projects, [{ id: PROJECT, name: "Atlas", access: "ok" }]);
  assert.equal(activity(`?project=${PROJECT}`).body.entries.length, 3);
  assert.equal(activity("?project=prj_other").status, 404);
  assert.equal(activity("?limit=0").status, 400);
  assert.deepEqual(activity("", "builtin", "two").body.entries, []);
  call("DELETE", `threads/${two}`);
  assert.deepEqual(activity().body.entries.map(({ title }) => title), ["Second", "First"]);
});

test("a project out of reach leaves no details in the activity", async (t) => {
  const { ask, thread, activity, state } = world(t);
  await ask(thread(), START("Secret plan"));
  state.lost = true;
  const { entries, projects } = activity().body;
  assert.deepEqual([entries[0].hidden, entries[0].title, entries[0].input, entries[0].why, projects], [true, "", {}, undefined, []]);
  assert.equal(activity(`?project=${PROJECT}`).status, 404);
});

test("the person puts an edit back, and not after a later change", async (t) => {
  const { ask, thread, call, issue, edit, activity } = world(t);
  const chat = thread();
  const before = issue("ATL-27");
  const undo = (action) => call("POST", `threads/${chat}/actions/${action.id}/undo`);
  const [made] = await ask(chat, EDIT("ATL-27", { title: "New title", priority: "medium", parent: "ATL-14" }));
  assert.deepEqual([made.state, made.can_undo, issue("ATL-27").title], ["done", true, "New title"]);
  const back = undo(made);
  assert.equal(back.status, 200);
  assert.ok(back.body.undone_at && !back.body.can_undo);
  const after = issue("ATL-27");
  assert.deepEqual([after.title, after.priority, after.parent], [before.title, before.priority, undefined]);
  const event = after.events.findLast(({ type }) => type === "issue.updated");
  assert.deepEqual([event.payload.undo, event.payload.agent, event.payload.fields], [true, undefined, ["title", "priority", "parent_id"]]);
  assert.equal(undo(made).status, 200, "again gives the same");
  assert.ok(activity().body.entries[0].undone_at);

  const [other] = await ask(chat, EDIT("ATL-27", { title: "Newer", priority: "low" }));
  edit("ATL-27", { title: "Mine" });
  const refused = undo(other);
  assert.equal(refused.status, 409);
  assert.match(refused.body.error.message, /the title of ATL-27 was changed since/);
  assert.equal(issue("ATL-27").priority, 4, "none of it is put back");
});

test("a triage decision goes back to triage; a comment and a start have no undo", async (t) => {
  const { ask, thread, call, issue } = world(t);
  const chat = thread();
  const undo = (action) => call("POST", `threads/${chat}/actions/${action.id}/undo`);
  const [dismissed, comment, start] = await ask(chat,
    { name: "triage_issue", input: { issue: "ATL-29", decision: "dismiss" } },
    { name: "comment_issue", input: { issue: "ATL-27", comment: "Hi" } }, START("One"));
  assert.equal(issue("ATL-29").status, "cancelled");
  assert.equal(undo(dismissed).status, 200);
  assert.equal(issue("ATL-29").status, "triage");
  for (const action of [comment, start]) {
    assert.equal(action.can_undo, undefined);
    assert.equal(undo(action).status, 409);
  }
});

test("cancelling and reopening wait for the person at every level", async (t) => {
  const { ask, thread, limits, call, issue } = world(t);
  const status = () => issue("ATL-22").status;
  for (const level of ["ask", "manage", "autopilot"]) {
    limits({}, level);
    const id = thread();
    for (const [name, approval, to] of [["cancel_issue", "cancelling", "cancelled"], ["reopen_issue", "reopening", "backlog"]]) {
      const before = status();
      for (const [decision, after] of [["reject", before], ["accept", to]]) {
        const [action] = await ask(id, { name, input: { issue: "ATL-22", reason: "Because." } });
        assert.deepEqual([action.state, action.approval, status()], ["waiting", approval, before], `${name} on ${level}`);
        assert.equal(call("POST", `threads/${id}/actions/${action.id}`, { decision }).status, 200);
        assert.equal(status(), after, `${name} on ${level}, ${decision}`);
      }
    }
  }
});
