import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createCheckActionsMock } = await import("../src/lib/mockCheckActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { composeMockNews } = await import("../src/lib/mockFollowUps.ts");

// The demo's agent runs checks and proposes them the way the server does: a
// check is always a card, only for an admin, and only what the card shows.

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  const state = { admin: true, running: false };
  const task = { id: "tsk_1", title: "Flags", status: "review" };
  const checks = [
    { id: "chk_1", name: "lint", command: "make lint", timeout_seconds: 60, enabled: true, run_on_review: true },
    { id: "chk_2", name: "slow", command: "make slow", timeout_seconds: 60, enabled: false, run_on_review: true },
  ];
  const rubrics = [];
  const runs = [];
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const save = (list, prefix) => (_project, id, facts) => {
    const known = list.find((item) => item.id === id);
    if (known) Object.assign(known, facts);
    else list.push({ id: `${prefix}_${++next}`, ...facts });
    return null;
  };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail,
    compose: (_content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, actions: plan, ...(research ? { research: { pages: [] } } : {}),
    }),
    actsIn: () => "prj_a",
    proposals: {
      access: () => null, target: () => null, readable: () => true, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => (id === "prj_a" ? { id, name: "Atlas", archived: false } : undefined),
    },
    taskActions: {
      ref: (id) => (id === task.id ? { ...task } : undefined), answered: () => false, checking: () => state.running, asks: () => false,
      stateOf: () => undefined, nameOptions: () => {},
      choose: () => fail(400, "invalid_input", "this action has no options to change"),
    },
    checkActions: createCheckActionsMock({
      nowIso: () => new Date().toISOString(), fail,
      admin: () => state.admin, task: (id) => (id === task.id ? task : undefined), checking: () => state.running,
      checks: () => checks, rubrics: () => rubrics,
      run(id, check, ended) { runs.push([id, check, ended]); },
      saveCheck: save(checks, "chk"), saveRubric: save(rubrics, "rbc"),
    }),
    checkResults: () => "lint failed",
  });
  const call = (method, path, body = {}) => mock.route("one", method, new URL("/api/" + path, "http://mock.invalid"), body);
  const view = (thread) => call("GET", `threads/${thread}`).body;
  const tick = () => { for (let i = 0; i < 20; i++) t.mock.timers.tick(200); };
  return {
    state, task, checks, rubrics, runs, view, tick,
    thread(autonomy) {
      const agent = call("POST", "thread-agents", { name: "Scout", project_ids: ["prj_a"], autonomy }).body;
      return call("POST", "threads", { title: "T", agent_id: agent.id }).body.id;
    },
    ask(thread, ...actions) {
      plan = actions;
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      tick();
      return view(thread).messages.filter(({ role }) => role === "user").at(-1).actions ?? [];
    },
    decide: (thread, action, decision, more = {}) => call("POST", `threads/${thread}/actions/${action.id}`, { decision, ...more }),
  };
}

const PROPOSE = { name: "propose_check", input: { name: "test", command: "make test" } };

test("a check is a card on every level, and nothing changes before it is accepted", (t) => {
  const w = world(t);
  for (const level of ["ask", "manage", "autopilot"]) {
    const thread = w.thread(level);
    const [card] = w.ask(thread, PROPOSE);
    assert.deepEqual([card.state, card.approval], ["waiting", "check_command"]);
    assert.equal(card.input.shown.after.command, "make test");
    assert.equal(w.checks.length, 2);
    assert.equal(w.decide(thread, card, "reject").body.state, "rejected");
    assert.equal(w.checks.length, 2);
  }
  const thread = w.thread("autopilot");
  const [card] = w.ask(thread, PROPOSE);
  assert.equal(w.decide(thread, card, "accept", { options: { rubric: "rbc_1" } }).status, 400, "only a start has options");
  assert.equal(w.checks.length, 2);
  assert.equal(w.decide(thread, card, "accept").body.state, "done");
  assert.equal(w.checks.at(-1).command, "make test");
});

test("a check that changed meanwhile is shown again before it takes effect", (t) => {
  const w = world(t);
  const thread = w.thread("manage");
  const [card] = w.ask(thread, { name: "propose_check", input: { check_id: "chk_1", command: "make lint-all" } });
  assert.equal(card.input.shown.before.command, "make lint");
  w.checks[0].command = "make vet";
  const again = w.decide(thread, card, "accept").body;
  assert.equal(again.state, "waiting");
  assert.match(again.error, /changed since/);
  assert.deepEqual([again.input.shown.before.command, w.checks[0].command], ["make vet", "make vet"]);
  assert.equal(w.decide(thread, card, "accept").body.state, "done");
  assert.equal(w.checks[0].command, "make lint-all");
});

test("only an admin gets a check from an agent, at the call and at the acceptance", (t) => {
  const w = world(t);
  const thread = w.thread("autopilot");
  const [card] = w.ask(thread, PROPOSE);
  w.state.admin = false;
  assert.equal(w.decide(thread, card, "accept").status, 403);
  assert.deepEqual(w.ask(thread, PROPOSE), []);
  assert.match(w.view(thread).messages.at(-1).content, /only an admin/);
  assert.equal(w.checks.length, 2);
});

test("checks run on a task at rest, and the thread hears that they are finished", (t) => {
  const w = world(t);
  const thread = w.thread("manage");
  const run = { name: "run_checks", input: { task_id: "tsk_1" } };
  const [done] = w.ask(thread, run);
  assert.deepEqual([done.state, done.input.checks, w.runs.length], ["done", ["lint"], 1]);
  w.state.running = true;
  assert.deepEqual(w.ask(thread, run), [], "they run already");
  w.state.running = false;
  w.runs[0][2]();
  w.tick();
  const opener = w.view(thread).messages.filter(({ follow_up }) => follow_up).at(-1);
  assert.deepEqual(opener.follow_up.tasks.map(({ id, event }) => [id, event]), [["tsk_1", "checks"]]);
  assert.match(w.view(thread).messages.at(-1).content, /lint failed/);

  assert.deepEqual(w.ask(thread, { name: "run_checks", input: { task_id: "tsk_1", check_id: "chk_2" } }), [], "switched off");
  w.task.status = "running";
  assert.deepEqual(w.ask(thread, run), [], "the task works");
  assert.equal(w.runs.length, 1);
});

test("a rubric follows the level and keeps the check of a criterion that stays", (t) => {
  const w = world(t);
  const rubric = { name: "save_rubric", input: { name: "Done", criteria: [{ text: "Lint is clean", check_id: "chk_1" }] } };
  const asks = w.thread("ask");
  const [card] = w.ask(asks, rubric);
  assert.deepEqual([card.state, card.approval, w.rubrics.length], ["waiting", "ask_first", 0]);
  const thread = w.thread("manage");
  assert.equal(w.ask(thread, rubric)[0].state, "done");
  const [changed] = w.ask(thread, { name: "save_rubric", input: { rubric_id: w.rubrics[0].id, criteria: [{ text: "Docs match" }, { text: "Lint is clean" }] } });
  assert.equal(changed.state, "done");
  assert.deepEqual([w.rubrics[0].criteria, w.rubrics[0].check_ids], [["Docs match", "Lint is clean"], ["", "chk_1"]]);
});

test("the news of checks starts nothing by itself", () => {
  const plan = composeMockNews([{ id: "tsk_1", title: "Flags", status: "review", event: "checks" }], true, () => false, true, () => "lint passed");
  assert.equal(plan.actions, undefined);
  assert.match(plan.text, /lint passed/);
});
