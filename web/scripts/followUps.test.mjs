import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { createTaskActionsMock } = await import("../src/lib/mockTaskActions.ts");
const { activityOf } = await import("../src/lib/mockAgentLimits.ts");
const { chatTurns, unasked } = await import("../src/lib/agentChat.ts");

// The demo goes on by itself the way the server does: news of the agent's
// tasks becomes one turn that nobody typed, only so often without the person.

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = {};
  const state = { paused: false, readable: true, waits: [], answered: [] };
  const tasks = new Map();
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const make = (title, status = "running") => {
    const task = { id: `tsk_${++next}`, title, status };
    tasks.set(task.id, task);
    return task;
  };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {}, fail,
    compose: () => ({ text: "ok", delayMs: 1, chunkMs: 1, ...plan }),
    refuse: () => (state.paused ? fail(409, "paused", "Paused.") : null),
    waits: (thread) => state.waits.push(thread),
    actsIn: () => "prj_a",
    proposals: {
      access: () => null, target: () => null, readable: () => state.readable, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => ({ id, name: "Atlas", archived: false }),
    },
    taskActions: createTaskActionsMock({
      nowIso: () => new Date().toISOString(), fail,
      task: (id) => tasks.get(id), issue: () => undefined, issueTasks: () => [],
      start: async (_by, _project, { title }) => ({ status: 201, body: make(title) }),
      change: async (_by, id) => ({ status: 200, body: tasks.get(id) }),
      reorder: async () => ({ status: 200, body: {} }),
      question: (id) => (tasks.get(id)?.asks ? { id: "q1", text: "Which one?", options: ["Left", "Right"] } : undefined),
      answer: async (id, answer) => {
        state.answered.push(answer);
        return { status: 200, body: Object.assign(tasks.get(id), { status: "running" }) };
      },
    }),
  });
  const call = (method, path, body = {}) => mock.route("one", method, new URL("/api/" + path, "http://mock.invalid"), body);
  const settle = async () => {
    for (let i = 0; i < 40; i++) t.mock.timers.tick(500);
    await new Promise((resolve) => setImmediate(resolve));
  };
  const chat = call("POST", "threads", { title: "T" }).body.id;
  const view = () => call("GET", `threads/${chat}`).body;
  const say = async (more = {}) => {
    plan = more;
    call("POST", `threads/${chat}/messages`, { client_id: `c${++next}`, content: "Go" });
    await settle();
    return view().messages.filter(({ role }) => role === "user").at(-1).actions ?? [];
  };
  return {
    state, call, chat, view, make, settle, say,
    async start(...titles) {
      const actions = titles.map((title) => ({ name: "start_task", input: { title, brief: "Do it.", difficulty: "small", reason: "One" } }));
      const made = (await say({ actions })).map(({ tasks: [task] }) => tasks.get(task.id));
      for (const { id } of made) mock.taskChanged(id);
      return made;
    },
    move(task, status) {
      task.status = status;
      mock.taskChanged(task.id);
    },
    automatic: () => view().messages.filter(({ follow_up }) => follow_up),
  };
}

test("news that arrives together becomes one automatic turn", async (t) => {
  const { start, move, settle, automatic, view } = world(t);
  const [one, two, three] = await start("One", "Two", "Three");
  move(one, "review");
  move(two, "failed");
  move(three, "needs_input");
  move(three, "running"); // answered already: no news
  await settle();
  const [turn, ...more] = automatic();
  assert.equal(more.length, 0);
  assert.deepEqual(turn.follow_up.tasks.map(({ title, event }) => [title, event]), [["One", "review"], ["Two", "failed"]]);
  assert.equal(view().messages.at(-1).role, "assistant");
  assert.equal(view().follow_up, undefined);
  assert.equal(unasked(turn), true);
  // Two alike stay two turns: neither is the person's retry of the other.
  move(one, "running");
  move(one, "review");
  await settle();
  assert.equal(chatTurns(view().messages).filter(({ opener }) => opener.follow_up).length, 2);
});

test("an answered question is news, and other finished work is not", async (t) => {
  const { start, move, settle, automatic } = world(t);
  const [asked, work] = await start("Where is the limit?", "Work");
  asked.question = { text: asked.title, answered: true };
  move(asked, "done");
  move(work, "done");
  await settle();
  assert.deepEqual(automatic().map(({ follow_up }) => follow_up.tasks.map(({ title, event }) => [title, event])), [[["Where is the limit?", "answered"]]]);
});

test("a pause and five turns in a row hold the news until the person is there", async (t) => {
  const { start, move, settle, automatic, view, state, say, chat } = world(t);
  const [task] = await start("One");
  state.paused = true;
  move(task, "review");
  await settle();
  assert.deepEqual([automatic().length, view().follow_up], [0, { waiting: 1, held: "paused" }]);
  state.paused = false;
  await settle();
  assert.equal(automatic().length, 1);
  for (let i = 0; i < 5; i++) {
    move(task, "running");
    move(task, "review");
    await settle();
  }
  assert.deepEqual([automatic().length, view().follow_up.held, state.waits], [5, "in_a_row", [chat]]);
  await say();
  await settle();
  assert.deepEqual([automatic().length, view().follow_up], [6, undefined]);
});

test("a paused agent and the person's own limit hold the news until they change that", async (t) => {
  const { start, move, settle, automatic, view, state, call, say, chat } = world(t);
  const [one, two] = await start("One", "Two");
  const rules = (path, body, method = "PATCH") => assert.equal(call(method, `thread-agents/builtin${path}`, body).status, 200);
  rules("/pause", { paused: true }, "PUT");
  move(one, "review");
  await settle();
  assert.deepEqual([automatic().length, view().follow_up], [0, { waiting: 1, held: "agent_paused" }]);
  await say();
  await settle();
  assert.equal(automatic().length, 0, "writing does not end the pause");
  rules("/pause", { paused: false }, "PUT");
  await settle();
  assert.deepEqual([automatic().length, view().follow_up], [1, undefined]);
  rules("", { limits: { turns_per_day: 0 } });
  move(two, "review");
  await settle();
  assert.deepEqual([automatic().length, view().follow_up.held, state.waits], [1, "off", []], "they are not told of what they set");
  rules("", { limits: { turns_per_day: 1 } });
  await settle();
  assert.deepEqual([view().follow_up.held, state.waits], ["day", [chat]]);
  rules("", { limits: {} });
  await settle();
  assert.deepEqual([automatic().length, view().follow_up], [2, undefined]);
});

test("without a limit news goes on, and turns that tell nothing new stop", async (t) => {
  const { start, move, settle, automatic, view, state, call, chat } = world(t);
  const rules = (limits) => assert.equal(call("PATCH", "thread-agents/builtin", { limits: { tasks_before_asking: 50, ...limits } }).status, 200);
  rules({ turns_per_day: 2 });
  const tasks = await start(...Array.from({ length: 8 }, (_, index) => `Task ${index}`));
  for (const task of tasks.slice(0, 5)) {
    move(task, "review");
    await settle();
  }
  assert.deepEqual([automatic().length, view().follow_up], [2, { waiting: 3, held: "day" }]);
  rules({ turns_per_day: 2, turns_unlimited: true });
  await settle();
  assert.deepEqual([automatic().length, automatic().at(-1).follow_up.tasks.length, view().follow_up], [3, 3, undefined], "what waited is one turn");
  for (const task of tasks.slice(5, 8)) {
    move(task, "review");
    await settle();
  }
  assert.equal(automatic().length, 6, "more than five in a row");

  state.waits = [];
  for (let i = 0; i < 6; i++) {
    move(tasks[0], "running");
    move(tasks[0], "review");
    await settle();
  }
  assert.deepEqual([automatic().length, view().follow_up.held, state.waits], [11, "loop", [chat]]);
  move(tasks[1], "failed");
  await settle();
  assert.deepEqual([automatic().length, view().follow_up], [12, undefined], "other news goes on");
});

test("what an agent did in a turn nobody typed says so in its activity", () => {
  const action = { id: "a", name: "create_issue", title: "Issue", input: {}, state: "done", project: { id: "prj_a", access: "ok" }, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
  const opener = (more) => ({ role: "user", content: "Text", actions: [action], ...more });
  const entries = (message) => activityOf([{ id: "t", messages: [message] }], new URLSearchParams(), (id) => ({ id, name: "Atlas", access: "ok" })).entries;
  assert.deepEqual(entries(opener({})).map(({ why, automatic }) => [why, automatic]), [["Text", undefined]]);
  assert.deepEqual(entries(opener({ follow_up: {} })).map(({ why, automatic }) => [why, automatic]), [[undefined, true]]);
});

test("an answer from the options goes ahead, one in own words waits, a permission is the person's", async (t) => {
  const { start, say, move, state, call } = world(t);
  const [task] = await start("One");
  const answer = (input) => ({ readsTask: true, actions: [{ name: "answer_task", input: { task_id: task.id, question_id: "q1", ...input } }] });
  move(task, "needs_input");
  assert.deepEqual(await say(answer({ options: [0] })), [], "a permission request leaves no card");
  task.asks = true;
  const [picked] = await say(answer({ options: [1] }));
  assert.deepEqual([picked.state, picked.input.asked, picked.input.picked], ["done", "Which one?", ["Right"]]);
  assert.deepEqual(state.answered, [{ question: "q1", options: [1], text: "" }]);
  for (const level of ["manage", "autopilot", "ask"]) {
    call("PATCH", "thread-agents/builtin", { autonomy: level });
    move(task, "needs_input");
    const [own] = await say(answer({ text: "Neither" }));
    assert.deepEqual([own.state, own.approval], ["waiting", "own_words"], level);
  }
  assert.equal((await say(answer({ options: [0] })))[0].approval, "ask_first");
});

test("a lost project leaves nothing of its tasks in the thread", async (t) => {
  const { start, move, settle, state, view, automatic } = world(t);
  const [task] = await start("Secret name");
  move(task, "review");
  await settle();
  state.readable = false;
  const [action] = view().messages[0].actions;
  assert.deepEqual([action.title, action.input, action.tasks, action.project], ["", {}, undefined, { id: "prj_a", access: "no_access" }]);
  assert.equal(JSON.stringify(automatic()[0].follow_up), "{}");
});
