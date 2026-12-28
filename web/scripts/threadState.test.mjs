import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { createTaskActionsMock } = await import("../src/lib/mockTaskActions.ts");

// The demo's threads need their person, work or are recent, as the server
// decides it (internal/orchestrator/thread_state_test.go).

const ASKS = "Which one do you want?\n\n- The red one\n- The blue one";

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: Date.parse("2026-03-02T09:00:00Z") });
  const state = { plan: { text: "Fine." }, readable: true, emitted: [] };
  const tasks = new Map();
  let next = 0;
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const now = () => new Date().toISOString();
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`, nowIso: now, fail,
    emit: (id) => state.emitted.push(id),
    compose: () => ({ delayMs: 1, chunkMs: 1, ...state.plan }),
    actsIn: () => "prj_a",
    proposals: {
      access: () => null, target: () => null, readable: () => state.readable, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => ({ id, name: "Atlas", archived: false }),
    },
    taskActions: createTaskActionsMock({
      nowIso: now, fail, task: (id) => tasks.get(id), issue: () => undefined, issueTasks: () => [], waits: () => "permission", limit: (id) => tasks.get(id)?.limit,
      start: async (_by, _project, { title }) => {
        const task = { id: `tsk_${++next}`, title, status: "running", updated_at: now() };
        tasks.set(task.id, task);
        return { status: 201, body: task };
      },
      change: async (_by, id) => ({ status: 200, body: tasks.get(id) }),
      reorder: async () => ({ status: 200, body: {} }),
    }),
  });
  const call = (method, path = "", body = {}) => mock.route("one", method, new URL("/api/threads" + path, "http://mock.invalid"), body);
  const pass = async (ms) => {
    // In steps, for the timers a timer sets.
    for (let step = 0; step < 20; step++) {
      t.mock.timers.tick(ms / 20);
      for (let i = 0; i < 5; i++) await Promise.resolve();
    }
  };
  let sent = 0;
  return {
    state, tasks, call, pass,
    create: (title, more = {}) => call("POST", "", { title, ...more }).body.id,
    async say(id, plan) {
      state.plan = plan;
      assert.equal(call("POST", `/${id}/messages`, { client_id: `c${++sent}`, content: "Go on" }).status, 200);
      await pass(1000);
    },
    async become(task, status) {
      tasks.get(task).status = status;
      mock.taskChanged(task);
      await pass(0);
    },
    list: (query = "") => call("GET", query).body,
    of: (id) => call("GET", `/${id}`).body,
  };
}

test("an unanswered question and a failure wait until they are dealt with or handled", async (t) => {
  const w = world(t);
  const id = w.create("Colours");
  assert.equal(w.of(id).state, "recent");
  await w.say(id, { text: ASKS });
  let { needs_you: needs } = w.of(id);
  assert.deepEqual([needs.reason, needs.count, needs.handle], ["reply", 1, "reply:2"]);
  assert.equal(w.of(id).state, "needs_you", "opening it ends nothing");

  const moved = w.of(id).last_activity_at;
  await w.pass(5000);
  assert.equal(w.call("POST", `/${id}/handled`, {}).status, 400);
  assert.equal(w.call("POST", `/${id}/handled`, { handle: "reply:9" }).status, 409);
  const handled = w.call("POST", `/${id}/handled`, { handle: needs.handle }).body;
  assert.deepEqual([handled.state, handled.needs_you, handled.last_activity_at], ["recent", undefined, moved]);

  await w.say(id, { text: "", failure: "provider_failed" });
  needs = w.of(id).needs_you;
  assert.deepEqual([needs.reason, needs.handle], ["reply_failed", "failed:3"]);
  await w.say(id, { text: "Fine." });
  assert.equal(w.of(id).state, "recent");
});

test("a started task that waits is the thread's, and the longest wait comes first", async (t) => {
  const w = world(t);
  const id = w.create("Work");
  await w.say(id, { text: "I start it.", actions: [{ name: "start_task", input: { title: "Fix it" } }] });
  const action = w.of(id).messages.flatMap(({ actions = [] }) => actions)[0];
  if (action.state === "waiting") {
    assert.equal(w.of(id).needs_you.reason, "approval");
    assert.equal(w.of(id).needs_you.handle, undefined);
    w.call("POST", `/${id}/actions/${action.id}`, { decision: "accept" });
    await w.pass(10);
  }
  const [task] = w.tasks.keys();
  assert.equal(w.of(id).state, "working");

  w.state.emitted.length = 0;
  await w.become(task, "needs_input");
  assert.ok(w.state.emitted.includes(id), "open pages hear of it");
  assert.deepEqual([w.of(id).needs_you.reason, w.of(id).needs_you.task.id], ["permission", task]);
  await w.become(task, "running");
  assert.equal(w.of(id).state, "working");
  await w.become(task, "failed");
  assert.equal(w.of(id).needs_you.reason, "task_failed");
  await w.pass(60_000);
  await w.say(id, { text: ASKS });
  const { needs_you: needs } = w.of(id);
  assert.deepEqual([needs.reason, needs.count, needs.others.map(({ reason }) => reason)], ["task_failed", 2, ["reply"]]);

  w.state.readable = false;
  assert.deepEqual([w.of(id).needs_you.reason, w.of(id).needs_you.count], ["reply", 1]);
  assert.ok(!JSON.stringify(w.list().threads).includes("Fix it"));
});

test("only activity moves a thread, and a page never hides one that waits", async (t) => {
  const w = world(t);
  const ids = [];
  for (const title of ["a", "b", "c", "d"]) {
    ids.push(w.create(title));
    await w.pass(1000);
  }
  const [a, b, c, d] = ids;
  const order = (query) => w.list(query).threads.map(({ id }) => id);
  assert.deepEqual(order(), [d, c, b, a]);
  w.call("PATCH", `/${a}`, { title: "Renamed" });
  w.call("PATCH", `/${b}`, { archived: true });
  w.call("PATCH", `/${b}`, { archived: false });
  assert.deepEqual(order(), [d, c, b, a]);

  await w.say(a, { text: ASKS });
  await w.say(b, { text: ASKS });
  assert.deepEqual(order(), [a, b, d, c]);
  const first = w.list("?limit=1");
  assert.deepEqual(first.threads.map(({ id }) => id), [a, b, d]);
  const last = w.list(`?limit=1&cursor=${first.next_cursor}`);
  assert.deepEqual([last.threads.map(({ id }) => id), last.next_cursor], [[c], undefined]);
  assert.deepEqual(w.list().needs_you, { total: 2, other_agents: 0, agents: { builtin: 2 } });
  const other = w.list("?agent=tag_other");
  assert.deepEqual([other.threads, other.needs_you.other_agents], [[], 2]);
  w.call("PATCH", `/${a}`, { archived: true });
  assert.equal(w.list("?archived=true").needs_you.total, 1);
  assert.equal(w.call("GET", "?limit=0").status, 400);
});

test("a task that a usage limit stopped waits for the person until they switch it or wait, and again after the reset", async (t) => {
  const w = world(t);
  const id = w.create("Export", { agent_id: undefined });
  await w.say(id, { text: "It runs.", actions: [{ name: "start_task", input: { project_id: "prj_a", title: "Export", brief: "Do it.", difficulty: "normal", reason: "x" } }] });
  const [task] = w.tasks.keys();
  assert.ok(task);
  const since = new Date().toISOString();
  w.tasks.get(task).limit = { kind: "codex", account: "", label: "ChatGPT", since };
  await w.become(task, "review");
  const needs = w.of(id).needs_you;
  assert.deepEqual([needs.reason, needs.count, needs.since], ["usage_limit", 1, since]);
  assert.equal(w.call("POST", `/${id}/handled`, { handle: needs.handle }).status, 200);
  assert.equal(w.of(id).state, "recent");
  w.tasks.get(task).limit = { ...w.tasks.get(task).limit, reset: true };
  assert.equal(w.of(id).needs_you.reason, "usage_limit");
  delete w.tasks.get(task).limit;
  await w.become(task, "running");
  assert.equal(w.of(id).state, "working");
});

test("a reply is unread until the thread is opened or seen, and can be marked again", async (t) => {
  const w = world(t);
  const id = w.create("Colours");
  assert.equal(w.of(id).unread, false);
  await w.say(id, { text: ASKS });
  assert.equal(w.of(id).unread, true);

  const read = (seq, opened) => w.call("POST", `/${id}/read`, { seq, opened }).body;
  assert.equal(read(1, true).unread, true, "the reply was not shown yet");
  const moved = w.of(id).last_activity_at;
  const seen = read(2, false);
  assert.deepEqual([seen.unread, seen.state, seen.last_activity_at], [false, "needs_you", moved]);

  assert.equal(w.call("POST", `/${id}/unread`).body.unread, true);
  assert.equal(read(2, false).unread, true, "an open window leaves a mark");
  assert.equal(read(2, true).unread, false);

  w.call("POST", `/${id}/unread`);
  await w.say(id, { text: "Fine." });
  assert.equal(read(4, false).unread, false, "writing took the mark off");
});
