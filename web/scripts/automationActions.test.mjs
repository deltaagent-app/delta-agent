import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createAutomationActionsMock } = await import("../src/lib/mockAutomationActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { composeMockReply } = await import("../src/lib/mockAgentReplies.ts");

// The demo's agent handles schedules and triggers the way the server does:
// creating, changing and resuming always are a card, the rest follows its level.

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  let reachable = true;
  const common = { prompt: "Look", agent_kind: "claude", permission_mode: "sandbox", worktree: false, repo_path: "/srv/atlas" };
  const records = {
    sch_on: { id: "sch_on", name: "Sweep", kind: "calendar", interval_minutes: 0, times: ["09:00"], weekdays: ["mon"], timezone: "Asia/Tokyo", missed_run: "skip", enabled: true, ...common },
    sch_off: { id: "sch_off", name: "Audit", kind: "interval", interval_minutes: 60, missed_run: "skip", enabled: false, ...common },
    trg: { id: "trg", name: "Build", action: "task", skip_while_active: true, min_interval_seconds: 0, enabled: true, ...common },
  };
  const typeOf = (id) => (id.startsWith("sch") ? "schedule" : "trigger");
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const nowIso = () => new Date().toISOString();
  const draft = (type, id, fields) => {
    if (fields.times?.includes("25:00")) return { error: "times must be HH:MM" };
    const blank = type === "schedule" ? { kind: "interval", interval_minutes: 0, missed_run: "skip", timezone: "Europe/Amsterdam" } : { action: "task", skip_while_active: true, min_interval_seconds: 0 };
    return { record: { ...(id ? records[id] : { id: "", name: "", enabled: true, ...common, ...blank }), ...fields } };
  };
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`, nowIso, emit: () => {}, fail,
    compose: (_content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, actions: plan, ...(research ? { research: { pages: [] } } : {}),
    }),
    actsIn: () => "prj_a",
    proposals: {
      access: () => (reachable ? null : fail(403, "forbidden", "no access")), target: () => null, readable: () => reachable, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => (id === "prj_a" ? { id, name: "Atlas", archived: false } : undefined),
    },
    automationActions: createAutomationActionsMock({
      nowIso, fail, draft,
      find: (id) => (records[id] ? { type: typeOf(id), record: records[id] } : undefined),
      runs: ({ timezone = "", times = [] }) => [`next ${times.join()} ${timezone}`.trim()],
      template: () => undefined, folder: () => "/srv/atlas",
      save(type, id, fields) {
        const { record } = draft(type, id, fields);
        const key = id ?? `${type === "schedule" ? "sch" : "trg"}_new`;
        records[key] = { ...record, id: key };
        return { status: 200, body: {} };
      },
      turn: (id, on) => { records[id].enabled = on; },
      run: (id) => ({ task: { id: `tsk_${id}`, title: records[id].name, status: "queued" } }),
    }),
  });
  const call = (method, path, body = {}) => mock.route("one", method, new URL("/api/" + path, "http://mock.invalid"), body);
  const messages = (thread) => call("GET", `threads/${thread}`).body.messages;
  const last = (thread) => messages(thread).filter(({ role }) => role === "user").at(-1).actions?.[0];
  return {
    records, call, messages, last,
    lose() { reachable = false; },
    thread(autonomy = "autopilot") {
      const agent = call("POST", "thread-agents", { name: "Scout", project_ids: ["prj_a"], autonomy }).body;
      return call("POST", "threads", { title: "T", agent_id: agent.id }).body.id;
    },
    ask(thread, name, input = {}) {
      plan = [{ name, input }];
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      return last(thread);
    },
    decide: (thread, action, decision) => call("POST", `threads/${thread}/actions/${action.id}`, { decision }),
  };
}

const MONDAY = { name: "Check", prompt: "Look for updates", times: ["09:00"], weekdays: ["mon"] };

test("a new schedule is a card on every level, with when, what and its next runs", (t) => {
  const w = world(t);
  const thread = w.thread();
  const turned = w.ask(thread, "save_schedule", MONDAY);
  assert.deepEqual([turned.state, turned.approval, turned.title], ["waiting", "automation", "Check"]);
  assert.deepEqual(turned.input.shown, { type: "schedule", next: {
    repeats: "calendar", times: ["09:00"], weekdays: ["mon"], timezone: "Europe/Amsterdam", missed_run: "skip", agent_kind: "claude", permission_mode: "sandbox",
  } });
  assert.deepEqual(turned.next_runs, ["next 09:00 Europe/Amsterdam"]);
  assert.equal(w.decide(thread, turned, "reject").body.state, "rejected");
  assert.equal(w.records.sch_new, undefined, "rejected: nothing is made");
  assert.equal(w.last(thread).next_runs, undefined);
  const done = w.decide(thread, w.ask(thread, "save_schedule", MONDAY), "accept").body;
  assert.deepEqual([done.state, done.next_runs, w.records.sch_new.weekdays], ["done", undefined, ["mon"]]);
});

test("a change shows both sides, and asks again when the schedule changed since", (t) => {
  const w = world(t);
  const thread = w.thread();
  const card = w.ask(thread, "save_schedule", { id: "sch_on", times: ["07:30"] });
  assert.deepEqual([card.input.shown.now.times, card.input.shown.next.times, card.input.shown.next.timezone], [["09:00"], ["07:30"], "Asia/Tokyo"]);
  w.records.sch_on.permission_mode = "full";
  const again = w.decide(thread, card, "accept").body;
  assert.deepEqual([again.state, again.input.shown.next.permission_mode, w.records.sch_on.times], ["waiting", "full", ["09:00"]]);
  assert.match(again.error, /look at it again/);
  assert.equal(w.decide(thread, card, "accept").body.state, "done");
  assert.deepEqual(w.records.sch_on.times, ["07:30"]);
  const paused = w.ask(thread, "save_schedule", { id: "sch_off", interval_minutes: 120 });
  assert.deepEqual([paused.input.shown.paused, paused.next_runs], [true, undefined], "a paused one has no next run");
  assert.match(w.ask(thread, "save_schedule", { ...MONDAY, times: ["25:00"] }) ?? w.messages(thread).at(-1).content, /times must be/);
});

test("pausing and running follow the level, resuming never does", (t) => {
  const w = world(t);
  const auto = w.thread();
  assert.equal(w.ask(auto, "pause_automation", { id: "sch_on" }).state, "done");
  assert.equal(w.records.sch_on.enabled, false);
  assert.equal(w.ask(auto, "pause_automation", { id: "sch_on" }), undefined);
  assert.match(w.messages(auto).at(-1).content, /paused already/);
  const card = w.ask(auto, "resume_automation", { id: "sch_on" });
  assert.deepEqual([card.state, card.approval, card.next_runs.length, w.records.sch_on.enabled], ["waiting", "automation", 1, false]);
  assert.equal(w.decide(auto, card, "accept").body.state, "done");
  assert.equal(w.records.sch_on.enabled, true);
  assert.deepEqual(w.ask(auto, "run_automation", { id: "sch_on" }).state, "done");

  const asks = w.thread("ask");
  assert.equal(w.ask(asks, "pause_automation", { id: "trg" }).approval, "ask_first");
  assert.equal(w.ask(asks, "run_automation", { id: "trg" }).approval, "ask_first");
  assert.equal(w.records.trg.enabled, true);
  w.call("PATCH", `threads/${asks}`, { research: true });
  assert.equal(w.ask(asks, "save_schedule", MONDAY).approval, "untrusted");
});

test("a card says nothing once the project is out of reach, and accepting is refused", (t) => {
  const w = world(t);
  const thread = w.thread();
  const card = w.ask(thread, "save_schedule", MONDAY);
  w.lose();
  const hidden = w.last(thread);
  assert.deepEqual([hidden.title, hidden.input, hidden.next_runs, hidden.project.name], ["", {}, undefined, undefined]);
  assert.ok(w.decide(thread, card, "accept").status >= 400);
  assert.equal(w.records.sch_new, undefined);
});

test("the demo knows what is asked of schedules and triggers", () => {
  const ask = (content, schedule = { on: "sch_on", off: "sch_off" }) => composeMockReply(content, [], { steer: [], refused: () => undefined, schedule });
  const asks = (content) => ask(content).actions?.[0];
  assert.deepEqual([asks("Run this every Monday").name, asks("Run this every Monday").input.times, asks("Run this every Monday").input.weekdays], ["save_schedule", ["09:00"], ["mon"]]);
  assert.deepEqual([asks("Run the checks every weekday at 8:30").input.times, asks("Run the checks every weekday at 8:30").input.weekdays.length], [["08:30"], 5]);
  assert.deepEqual(asks("Pause the schedule"), { name: "pause_automation", input: { id: "sch_on" } });
  assert.deepEqual(asks("Resume that schedule"), { name: "resume_automation", input: { id: "sch_off" } });
  assert.deepEqual(asks("Move the schedule").input.id, "sch_on");
  assert.equal(asks("Make a trigger for broken builds").name, "save_trigger");
  assert.doesNotMatch(JSON.stringify(ask("Make a trigger")), /ptrg_/);
  assert.equal(ask("Resume the schedule", {}).actions, undefined);
});
