import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { createTaskActionsMock } = await import("../src/lib/mockTaskActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { pushRefusal } = await import("../src/lib/mockTaskPush.ts");

// The demo's agent starts and steers tasks the way the server does: what
// waits for the person, what is refused, and who hears where a task came from.

const START = (title) => ({ name: "start_task", input: { title, brief: "Do it.", difficulty: "small", reason: "One line" } });

function world(t, { library, starts = [] } = {}) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  let readsTask = false;
  const tasks = new Map();
  const issues = new Map([["ATL-1", "todo"], ["ATL-2", "triage"], ["ATL-3", "done"]]
    .map(([identifier, status]) => [identifier, { id: `iss_${identifier}`, identifier, title: `Issue ${identifier}`, status, priority: 0, description: "Text" }]));
  const told = [];
  const asked = [];
  const finished = [];
  const closed = [];
  const holds = new Map();
  const pushed = [];
  const push = { refusal: undefined, fails: undefined };
  const make = (fields) => {
    const task = { id: `tsk_${++next}`, status: "running", ...fields };
    tasks.set(task.id, task);
    return task;
  };
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail,
    compose: (_content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, actions: plan, ...(readsTask ? { readsTask } : {}), ...(research ? { research: { pages: [] } } : {}),
    }),
    actsIn: () => "prj_a",
    proposals: {
      access: () => null, target: () => null, readable: () => true, dismissed: () => false, file: () => null,
      ref: (id) => [...issues.values()].find((issue) => issue.id === id),
      project: (id) => (id === "prj_a" ? { id, name: "Atlas", archived: false } : undefined),
    },
    taskActions: createTaskActionsMock({
      nowIso: () => new Date().toISOString(), fail,
      options: library?.({ fail, task: (id) => tasks.get(id) }),
      task: (id) => tasks.get(id),
      issue: (ref) => [...issues.values()].find((issue) => issue.id === ref || issue.identifier === ref),
      issueTasks: (id) => [...tasks.values()].filter((task) => task.issue_id === id),
      async start(_by, _project, { issue, title, prompt, choose: _choose, ...options }) {
        starts.push(options);
        const about = [...issues.values()].find((candidate) => candidate.id === issue);
        if (about) about.status = "in_progress";
        return { status: 201, body: make({ title: title ?? about.title, prompt, issue_id: issue }) };
      },
      async change(by, id, what, message) {
        const task = tasks.get(id);
        if (what === "reply") told.push([by.agent, message]);
        task.status = what === "stop" ? "stopped" : "running";
        return { status: 200, body: task };
      },
      async ask(_by, _project, input) {
        asked.push(input);
        const task = input.route === "same_session" ? tasks.get(input.task_id) : make({ title: input.question, question: { text: input.question } });
        task.status = "running";
        return { status: input.route === "same_session" ? 200 : 201, body: task };
      },
      reorder: async () => ({ status: 200, body: {} }),
      closeRefusal: (id) => holds.get(id),
      close(_by, id, _reason, accepted) {
        closed.push([id, accepted]);
        return { status: 200, body: Object.assign(tasks.get(id), { status: "done" }) };
      },
      pushRefusal: () => push.refusal,
      pushShown: (_id, draft) => ({ branch: "fix", target: "main", count: 1, ...(draft ? { draft } : {}) }),
      push(_by, id, draft) {
        if (push.fails) return fail(502, "remote_unread", push.fails);
        pushed.push([id, draft]);
        return { status: 200, body: { task: tasks.get(id), request: { url: "https://git.example.test/pull/1", commits: 1 } } };
      },
      finish(_by, id) {
        finished.push(id);
        return { status: 200, body: Object.assign(tasks.get(id), { status: "done" }) };
      },
    }),
  });
  const call = (method, path, body = {}, as = "one") => mock.route(as, method, new URL("/api/" + path, "http://mock.invalid"), body);
  return {
    call, make, tasks, issues, told, asked, finished, closed, holds, pushed, push, mock,
    thread: (fields = {}) => call("POST", "threads", { title: "T", ...fields }).body.id,
    /** From here on, replies read what a task's agent wrote, or no longer do. */
    reads: (on) => { readsTask = on; },
    /** The actions of the turn that asks for these. */
    async ask(thread, ...actions) {
      plan = actions;
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      await new Promise((resolve) => setImmediate(resolve));
      return call("GET", `threads/${thread}`).body.messages.filter(({ role }) => role === "user").at(-1).actions ?? [];
    },
  };
}

test("an agent starts an issue once, and only its person hears from which chat", async (t) => {
  const { ask, thread, issues, tasks, mock } = world(t);
  const chat = thread();
  const start = { name: "start_issue", input: { issue: "ATL-1", brief: "Keep it small.", difficulty: "normal", reason: "Clear" } };
  const [made] = await ask(chat, start);
  assert.deepEqual([made.state, made.issue.status, made.tasks[0].status], ["done", "in_progress", "running"]);
  assert.equal(tasks.get(made.tasks[0].id).prompt, "Text\n\nKeep it small.");
  assert.deepEqual(mock.startedBy("one", made.tasks[0].id), { thread_id: chat });
  assert.equal(mock.startedBy("two", made.tasks[0].id), undefined);
  assert.deepEqual(await ask(chat, start), [], "the issue has a task already");
  for (const issue of ["ATL-2", "ATL-3"]) assert.deepEqual(await ask(chat, { ...start, input: { ...start.input, issue } }), []);

  const [again] = await ask(chat, { ...start, input: { ...start.input, again: true } });
  assert.deepEqual([again.state, again.approval], ["waiting", "open_task"]);
  assert.equal(issues.get("ATL-1").status, "in_progress");
});

test("on Manage the number of open tasks counts over every chat, until they end", async (t) => {
  const { ask, thread, call, tasks } = world(t);
  assert.deepEqual(call("GET", "thread-agents").body.builtin, { autonomy: "manage", limits: {} });
  assert.equal(call("GET", "thread-agents").body.limit_defaults.manage.tasks_before_asking, 3);
  assert.equal(call("PATCH", "thread-agents/builtin", { limits: { tasks_before_asking: 51 } }).status, 400);
  const limits = { tasks_before_asking: 2 };
  assert.deepEqual(call("PATCH", "thread-agents/builtin", { limits }).body, { autonomy: "manage", limits });
  const [first] = await ask(thread(), START("One"));
  const [second, third] = await ask(thread(), START("Two"), START("Three"));
  assert.deepEqual([first.state, second.state, third.state, third.approval], ["done", "done", "waiting", "many_tasks"]);
  tasks.get(first.tasks[0].id).status = "done";
  assert.equal((await ask(thread(), START("Four")))[0].state, "done");

  // The person's number holds on every level; without one, Autopilot goes further.
  call("PATCH", "thread-agents/builtin", { autonomy: "autopilot" });
  assert.equal((await ask(thread(), START("Five")))[0].approval, "many_tasks");
  call("PATCH", "thread-agents/builtin", { limits: {} });
  assert.equal((await ask(thread(), START("Five")))[0].state, "done");
  call("PATCH", "thread-agents/builtin", { autonomy: "ask", limits: { tasks_before_asking: 50 } });
  assert.equal((await ask(thread(), START("Six")))[0].approval, "ask_first");
});

test("a waiting start is made once accepted, and web research always waits", async (t) => {
  const { ask, thread, call, tasks } = world(t);
  const chat = thread();
  call("PATCH", `threads/${chat}`, { research: true });
  const [waiting] = await ask(chat, START("One"));
  assert.deepEqual([waiting.state, waiting.approval, tasks.size], ["waiting", "untrusted", 0]);
  const path = `threads/${chat}/actions/${waiting.id}`;
  assert.equal(call("POST", path, { decision: "accept" }).status, 200);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(call("POST", path, { decision: "accept" }).body.state, "done");
  assert.equal(tasks.size, 1);
});

test("once a chat read what a task's agent wrote, every start waits there, on Autopilot too", async (t) => {
  const { ask, thread, call, reads } = world(t);
  call("PATCH", "thread-agents/builtin", { autonomy: "autopilot" });
  const chat = thread();
  reads(true);
  assert.deepEqual((await ask(chat, START("One"))).map(({ state, approval }) => [state, approval]), [["waiting", "task_output"]]);
  reads(false);
  assert.equal((await ask(chat, START("Two")))[0].approval, "task_output", "a later turn builds on it");
  assert.equal((await ask(thread(), START("Three")))[0].state, "done", "another chat does not");
});

test("only on Autopilot an agent finishes a task, one it started and before it read a result", async (t) => {
  const { ask, thread, call, make, reads, finished } = world(t);
  const finish = (task) => ({ name: "finish_task", input: { task_id: task } });
  const chat = thread();
  const [{ tasks: [{ id }] }] = await ask(chat, START("One"));
  for (const autonomy of ["ask", "manage"]) {
    call("PATCH", "thread-agents/builtin", { autonomy });
    assert.deepEqual(await ask(chat, finish(id)), [], autonomy);
  }
  call("PATCH", "thread-agents/builtin", { autonomy: "autopilot" });
  assert.deepEqual(await ask(chat, finish(make({ title: "A person's" }).id)), [], "not its own");
  assert.deepEqual(finished, []);
  const [done] = await ask(chat, finish(id));
  assert.deepEqual([done.state, done.approval, finished], ["done", undefined, [id]]);
  assert.deepEqual(await ask(chat, finish(id)), [], "it is done already");
  const [{ tasks: [{ id: other }] }] = await ask(chat, START("Two"));
  reads(true);
  assert.deepEqual(await ask(chat, finish(other)), [], "it read what a task wrote");
  assert.deepEqual(finished, [id]);
});

test("an agent steers tasks, and answers no question", async (t) => {
  const { ask, thread, make, told } = world(t);
  const chat = thread();
  const review = make({ title: "R", status: "review" });
  const failed = make({ title: "F", status: "failed" });
  const running = make({ title: "W" });
  const asking = make({ title: "Q", status: "needs_input" });
  const reply = (task_id) => ({ name: "reply_task", input: { task_id, message: "Keep the names." } });
  const done = await ask(chat, reply(review.id), { name: "retry_task", input: { task_id: failed.id } }, { name: "stop_task", input: { task_id: running.id } }, reply(asking.id));
  assert.deepEqual(done.map(({ name, state }) => [name, state]), [["reply_task", "done"], ["retry_task", "done"], ["stop_task", "done"]]);
  assert.deepEqual([review.status, failed.status, running.status, asking.status], ["running", "running", "stopped", "needs_input"]);
  assert.deepEqual(told, [["General agent", 'Message from the agent "General agent", not typed by a person:\n\nKeep the names.']]);
});

const ASK = (question, more = {}) => ({ name: "ask_code", input: { question, ...more } });

test("a question about the code starts a small task that is counted and asked about like any start", async (t) => {
  const { ask, thread, call, asked, tasks, mock } = world(t);
  const chat = thread();
  const [made] = await ask(chat, ASK("Where is\nthe limit?"));
  assert.deepEqual([made.state, made.title, made.tasks[0].status], ["done", "Where is the limit?", "running"]);
  assert.deepEqual([asked[0].choose.difficulty, asked[0].route], ["small", ""]);
  assert.deepEqual(mock.startedBy("one", made.tasks[0].id), { thread_id: chat });
  await ask(chat, ASK("And why?", { hard: true }));
  assert.equal(asked[1].choose.difficulty, "hard");

  call("PATCH", "thread-agents/builtin", { limits: { tasks_before_asking: 2 } });
  assert.equal((await ask(chat, ASK("And when?")))[0].approval, "many_tasks");
  call("PATCH", "thread-agents/builtin", { autonomy: "ask", limits: { tasks_before_asking: 50 } });
  assert.equal((await ask(thread(), ASK("And who?")))[0].approval, "ask_first");
  assert.equal(tasks.size, 2, "what waits started nothing");
});

test("a next question goes on in the task before, unless a person took that over", async (t) => {
  const { ask, thread, asked, make, call } = world(t);
  call("PATCH", "thread-agents/builtin", { limits: { tasks_before_asking: 50 } });
  const chat = thread();
  const question = (fields = {}, status = "done") => make({ title: "Q", status, question: { text: "Q", ...fields } });
  const next = async (task, more = {}) => (await ask(chat, ASK("Next?", { task_id: task.id, ...more })))[0]?.input.route;
  assert.equal(await next(question({ answered: true })), "same_session");
  assert.equal(await next(question({ held: "changed" }, "review")), "same_session");
  assert.equal(await next(question({ taken_over: true, held: "person" }, "review")), "new_task");
  assert.equal(await next(question({ answered: true, cleaned: true })), "new_task");
  assert.equal(await next(question({}, "failed")), "new_task");
  assert.equal(await next(question({ answered: true }), { named: { model: "claude-opus" } }), "new_task");
  assert.equal(asked.length, 6);

  assert.equal(await next(question({}, "running")), undefined, "it still works on the one before");
  assert.equal(await next(make({ title: "T", status: "done" })), undefined, "an ordinary task answers no questions");
  const about = question({ answered: true });
  assert.deepEqual(await ask(chat, { name: "reply_task", input: { task_id: about.id, message: "And?" } }), []);
  assert.equal(asked.length, 6);
});

test("an agent closes a task by itself only when its person allows that, also after it read a result", async (t) => {
  const { ask, thread, call, make, reads, closed, holds } = world(t);
  const close = (task) => ({ name: "close_task", input: { task_id: task, reason: "It is all there." } });
  const chat = thread();
  const [{ tasks: [{ id: first }] }, { tasks: [{ id: second }] }] = await ask(chat, START("One"), START("Two"));
  reads(true);
  const [card] = await ask(chat, close(first));
  assert.deepEqual([card.state, card.approval, closed], ["waiting", "closing", []]);
  assert.deepEqual(call("PATCH", "thread-agents/builtin", { close_tasks: true }).body, { autonomy: "manage", limits: {}, close_tasks: true });
  const [done] = await ask(chat, close(first));
  assert.deepEqual([done.state, done.approval, closed], ["done", undefined, [[first, false]]]);
  const [other] = await ask(chat, close(make({ title: "A person's", status: "review" }).id));
  assert.deepEqual([other.state, other.approval], ["waiting", "closing"], "not its own");
  holds.set(second, "it stays open: its commits are not merged");
  const [refused] = await ask(chat, close(second));
  assert.deepEqual([refused.state, refused.approval, refused.error], ["failed", undefined, holds.get(second)]);
  holds.clear();
  call("PATCH", `threads/${chat}`, { research: true });
  assert.equal((await ask(chat, close(second)))[0].approval, "untrusted", "a web page can steer it");
  call("PATCH", `threads/${chat}`, { research: false });
  assert.deepEqual(call("PATCH", "thread-agents/builtin", { close_tasks: false }).body, { autonomy: "manage", limits: {} });
  assert.equal((await ask(chat, close(second)))[0].approval, "closing");
  assert.equal(closed.length, 1);
});

test("an agent pushes a branch on a card, or by itself when its person allows that", async (t) => {
  const { ask, thread, call, make, reads, pushed, push } = world(t);
  const out = (task, more = {}) => ({ name: "push_task", input: { task_id: task, ...more } });
  const chat = thread();
  const [{ tasks: [{ id: first }] }] = await ask(chat, START("One"));
  const [card] = await ask(chat, out(first, { draft: true }));
  assert.deepEqual([card.state, card.approval, pushed], ["waiting", "pushing", []]);
  assert.deepEqual([card.input.title, card.input.shown], ["One", { branch: "fix", target: "main", count: 1, draft: true }]);

  // A failed push waits again with the reason; accepting it once more gets it out.
  const accept = async () => {
    call("POST", `threads/${chat}/actions/${card.id}`, { decision: "accept" });
    await new Promise((resolve) => setImmediate(resolve));
    return call("GET", `threads/${chat}`).body.messages.flatMap(({ actions = [] }) => actions).find(({ id }) => id === card.id);
  };
  push.fails = "the Git host did not answer";
  const again = await accept();
  assert.deepEqual([again.state, again.approval, again.error], ["waiting", "pushing", push.fails]);
  push.fails = undefined;
  const done = await accept();
  assert.deepEqual([done.state, done.error, done.request.url, pushed], ["done", undefined, "https://git.example.test/pull/1", [[first, true]]]);

  assert.deepEqual(call("PATCH", "thread-agents/builtin", { push_branches: true }).body, { autonomy: "manage", limits: {}, push_branches: true });
  const [direct] = await ask(chat, out(first));
  assert.deepEqual([direct.state, direct.approval, pushed.length], ["done", undefined, 2]);
  assert.equal((await ask(chat, out(make({ title: "A person's", status: "review" }).id)))[0].approval, "pushing", "not its own");
  push.fails = "the Git host did not answer";
  const [failed] = await ask(chat, out(first));
  assert.deepEqual([failed.state, failed.approval, failed.error], ["waiting", "push_failed", push.fails]);
  push.fails = undefined;
  push.refusal = "it was not pushed: it is still working";
  const [refused] = await ask(chat, out(first));
  assert.deepEqual([refused.state, refused.approval, refused.error], ["failed", undefined, push.refusal]);
  push.refusal = undefined;

  // The level and a web page still ask, a result it read does not.
  call("PATCH", "thread-agents/builtin", { autonomy: "ask" });
  assert.equal((await ask(chat, out(first)))[0].approval, "ask_first");
  call("PATCH", "thread-agents/builtin", { autonomy: "autopilot" });
  reads(true);
  const [read] = await ask(chat, out(first));
  assert.deepEqual([read.state, read.approval, pushed.length], ["done", undefined, 3]);
  assert.equal((await ask(chat, START("Two")))[0].approval, "task_output", "starting still waits");
  call("PATCH", `threads/${chat}`, { research: true });
  assert.equal((await ask(chat, out(first)))[0].approval, "untrusted");
  call("PATCH", `threads/${chat}`, { research: false });
  call("PATCH", "thread-agents/builtin", { push_branches: false });
  assert.equal((await ask(chat, out(first)))[0].approval, "pushing", "off, it is a card");
  assert.equal(pushed.length, 3);
});

test("what holds a push back is said in words, one reason each", () => {
  const facts = { status: "review", busy: false, branch: "fix", base: "main", protectedBranch: false, uncommitted: false, conflicts: false, host: "h", provider: "gitlab", commits: [{ commit: "abc", subject: "Fix" }], unpushed: 1 };
  const why = (more, draft = false) => pushRefusal({ ...facts, ...more }, draft);
  assert.equal(why({}), undefined);
  assert.match(why({ status: "running" }), /still working/);
  assert.match(why({ status: "needs_input", asks: "question" }), /open question/);
  assert.match(why({ status: "needs_input", asks: "permission" }), /open permission request/);
  assert.match(why({ uncommitted: true, protectedBranch: true }), /protected branch.*; .*not committed/);
  assert.match(why({ conflicts: true }), /only be a draft/);
  assert.equal(why({ conflicts: true }, true), undefined);
  assert.match(why({ unpushed: 0, request: "https://h/1" }), /nothing to push.*https:\/\/h\/1/);
});

test("a start takes options, refuses what does not exist, and the person changes them on its card", async (t) => {
  const { createStartOptionsMock } = await import("../src/lib/mockStartOptions.ts");
  const library = {
    templates: () => [{ id: "tpl_1", name: "Bugfix", prompt: "Find the cause." }], rubrics: () => [{ id: "rub_1", name: "Release", criteria: [] }],
    skills: () => [{ id: "skl_1", name: "Go" }, { id: "skl_2", name: "Old", archived: true }], memories: () => [{ id: "mem_1", content: "Small\ndiffs" }],
    runners: () => [{ id: "rnr_1", name: "workstation" }],
  };
  const starts = [];
  const { ask, thread, call, make, tasks } = world(t, { library: (deps) => createStartOptionsMock({ ...deps, ...library }), starts });
  call("PATCH", "thread-agents/builtin", { autonomy: "ask" });
  const chat = thread();
  const first = make({ title: "First" });
  const start = (options) => ({ ...START("With options"), input: { ...START("With options").input, options } });
  const options = { template: "tpl_1", rubric: "rub_1", skills: ["skl_1"], memories: ["mem_1"], depends_on: first.id, start_branch: "fix", runner: "rnr_1" };

  for (const refused of [
    { template: "gone" }, { rubric: "gone" }, { skills: ["skl_2"] }, { memories: ["gone"] }, { depends_on: "gone" }, { runner: "gone" },
    { permission_mode: "full" }, { worktree: "no" }, { start_branch: "fix", worktree: false }, { start_branch: "fix", runner: "any" },
  ]) assert.deepEqual(await ask(chat, start(refused)), [], JSON.stringify(refused));
  const loop = make({ title: "Loop" });
  loop.depends_on = make({ title: "Back", depends_on: loop.id }).id;
  assert.deepEqual(await ask(chat, start({ depends_on: loop.id })), [], "a circle");

  const [card] = await ask(chat, start(options));
  assert.equal(card.state, "waiting");
  assert.deepEqual(card.option_names, { tpl_1: "Bugfix", rub_1: "Release", skl_1: "Go", mem_1: "Small diffs", [first.id]: "First", rnr_1: "workstation" });

  const decide = (more) => call("POST", `threads/${chat}/actions/${card.id}`, { decision: "accept", ...more });
  assert.equal(decide({ options: { rubric: "gone" } }).status, 400);
  const waiting = call("GET", `threads/${chat}`).body.messages.flatMap(({ actions }) => actions ?? []).find(({ id }) => id === card.id);
  assert.deepEqual([waiting.state, waiting.input.options], ["waiting", options], "a refusal leaves the card as it was");

  assert.equal(decide({ options: { template: "tpl_1", worktree: false, runner: "any:gpu" } }).status, 200);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(starts.at(-1), { template_id: "tpl_1", worktree: false, runner_id: "", runner_pool: true, runner_labels: ["gpu"] });
  assert.equal([...tasks.values()].at(-1).prompt, "Find the cause.\n\nDo it.");
});
