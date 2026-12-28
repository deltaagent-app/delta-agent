import test from "node:test";
import assert from "node:assert/strict";
import { registerHooks } from "node:module";

// The mocks import their helpers as the bundler resolves them: without ".ts".
registerHooks({
  resolve: (specifier, context, next) =>
    next(/^\.\/\w+$/.test(specifier) ? `${specifier}.ts` : specifier, context),
});

const { chatTurns, turnFailure } = await import("../src/lib/agentChat.ts");
const { MAX_SCHEDULE_QUESTION_BYTES, draftInput, draftProblem, runSkipped, scheduleDraft, scheduleState, sourcesNote } =
  await import("../src/lib/agentSchedules.ts");
const { createAgentSchedulesMock } = await import("../src/lib/mockAgentSchedules.ts");
const { createReportsMock, writeScheduledDemoReport } = await import("../src/lib/mockReports.ts");
const { mockWindow } = await import("../src/lib/mockSources.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

const schedule = (extra = {}) => ({
  id: "ags_1", thread_id: "thr_1", thread_title: "Weekly", question: "What changed?", output: "report",
  weekdays: ["mon"], times: ["09:00"], timezone: "Europe/Amsterdam", missed_run: "run_once",
  enabled: true, notify: true, notify_text: false, failures: 0, next_run_at: "2026-01-05T08:00:00Z",
  created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", ...extra,
});

test("a schedule says what it is doing, the most telling first", () => {
  assert.equal(scheduleState(schedule()), "waiting");
  assert.equal(scheduleState(schedule({ enabled: false })), "paused");
  assert.equal(scheduleState(schedule({ enabled: false, stopped: true, failures: 5 })), "stopped");
  assert.equal(scheduleState(schedule({ thread_archived: true })), "archived");
  assert.equal(scheduleState(schedule({ enabled: false, last_run: { state: "pending" } })), "running");
  assert.ok(["paused", "missed", "busy", "account_off", "reports_full", "platform_budget_reached", "automation_budget_reached"].every((code) => runSkipped(code) && turnFailure(code) === code));
  assert.ok(!runSkipped("usage_exhausted") && !runSkipped(undefined));
});

test("the form starts weekly in the person's zone and never sends an answer without a notification", () => {
  const draft = scheduleDraft(null, "Europe/Amsterdam");
  assert.deepEqual([draft.weekdays, draft.times, draft.timezone, draft.output, draft.notify_text], [["mon"], ["09:00"], "Europe/Amsterdam", "report", false]);
  assert.equal(draftProblem(draft), "question");
  assert.equal(draftProblem({ ...draft, question: "é".repeat(MAX_SCHEDULE_QUESTION_BYTES / 2 + 1) }), "long");
  assert.equal(draftProblem({ ...draft, question: "Q", times: ["09:00", ""] }), "times");
  assert.equal(draftProblem({ ...draft, question: "Q" }), "");
  assert.equal(draftInput({ ...draft, question: " Q ", notify: false, notify_text: true }).notify_text, false);
  assert.equal(scheduleDraft(schedule({ weekdays: [] }), "UTC").weekdays.length, 7);
  assert.equal(sourcesNote(undefined), "none");
  assert.equal(sourcesNote({ projects: [{ id: "a" }], range: { preset: "custom" } }), "fixed");
  assert.equal(sourcesNote({ projects: [{ id: "a" }], range: { preset: "last_week" } }), "moving");
});

test("a scheduled run never folds into the run before it", () => {
  const run = (seq, state, failure) => ({ seq, turn: seq, role: "user", content: "What changed?", state, failure, created_at: "", schedule: { schedule_id: "ags_1" } });
  const turns = chatTurns([run(1, "failed", "paused"), run(2, "failed", "missed"), { ...run(3, "pending"), schedule: undefined }]);
  assert.deepEqual(turns.map((turn) => turn.opener.failure), ["paused", "missed", undefined]);
});

test("last week is the Monday to Sunday before this week, in the person's zone", () => {
  const range = { preset: "last_week", timezone: "Europe/Amsterdam" };
  // Sunday evening in UTC is already Monday in Amsterdam.
  for (const [now, from, to] of [
    ["2026-11-22T22:30:00Z", "2026-11-09", "2026-11-15"],
    ["2026-11-22T23:30:00Z", "2026-11-16", "2026-11-22"],
  ]) {
    const window = mockWindow(range, new Date(now));
    assert.deepEqual([window.from, window.to], [from, to]);
  }
});

function mocks(compose = () => ({ text: "Two issues closed. One waits.", delayMs: 1, chunkMs: 1 })) {
  const events = [];
  const fail = (status, code) => ({ status, body: { code } });
  let next = 0;
  let paused = false;
  const nowIso = () => new Date().toISOString();
  const emit = () => {};
  const schedules = createAgentSchedulesMock({
    makeId: (prefix) => `${prefix}_${++next}`, nowIso, emit, fail, zone: () => "Europe/Amsterdam",
    cadence: (fields) => (fields.times.length ? { ...fields, next_run_at: "2999-01-01T08:00:00Z" } : { error: "a calendar schedule needs at least one time of day" }),
  });
  const reports = createReportsMock({ nowIso, emit, fail, write: () => ({}), refine: () => "" });
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`, nowIso, emit, fail, schedules, reports,
    refuse: () => (paused ? fail(409, "paused") : null),
    compose,
    scheduledReport: writeScheduledDemoReport,
    scheduledEnded: (thread, turn) => events.push([thread, turn]),
  });
  const call = (method, suffix, body = {}, owner = "one") =>
    mock.route(owner, method, new URL("/api/threads" + suffix, "http://mock.invalid"), body);
  return { call, mock, events, pause: (value) => { paused = value; } };
}

test("the schedules mock is the owner's, checks its fields and goes with the thread", () => {
  const { call, mock } = mocks();
  const path = `/${call("POST", "", { title: "Weekly" }).body.id}`;
  const made = call("POST", `${path}/schedules`, { question: " What changed? ", weekdays: ["mon"], times: ["09:00"] });
  assert.equal(made.status, 201);
  assert.deepEqual([made.body.question, made.body.timezone, made.body.output, made.body.notify, made.body.notify_text],
    ["What changed?", "Europe/Amsterdam", "report", true, false]);
  assert.equal(call("POST", `${path}/schedules`, { question: "Q", times: ["09:00"], owner: "two" }).status, 400);
  assert.equal(call("POST", `${path}/schedules`, { question: "Q" }).status, 400);
  assert.equal(call("GET", `${path}/schedules`, {}, "two").status, 404);
  assert.equal(call("GET", "/schedules", {}, "two").body.schedules.length, 0);
  assert.equal(call("GET", "/schedules").body.schedules[0].thread_title, "Weekly");
  const one = `${path}/schedules/${made.body.id}`;
  assert.equal(call("PATCH", one, {}).status, 400);
  assert.equal(call("PATCH", one, { enabled: false }).body.enabled, false);
  assert.equal(call("PATCH", one, { notify_text: true }, "two").status, 404);
  assert.equal(call("DELETE", one).body.deleted, true);
  assert.equal(call("DELETE", one).status, 404);
  call("POST", `${path}/schedules`, { question: "Q", times: ["09:00"] });
  call("DELETE", path);
  assert.equal(call("GET", "/schedules").body.schedules.length, 0);
  mock.deleteOwner("one");
});

test("Run now adds a revision to one report and is refused while paused", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const { call, events, pause } = mocks();
  const id = call("POST", "", { title: "Weekly" }).body.id;
  const made = call("POST", `/${id}/schedules`, { question: "What changed?", times: ["09:00"] }).body;
  const run = `/${id}/schedules/${made.id}/run`;
  pause(true);
  assert.equal(call("POST", run).body.code, "paused");
  pause(false);
  for (const revision of [1, 2]) {
    assert.equal(call("POST", run).body.last_run.state, "pending");
    assert.equal(call("POST", run).status, 409);
    for (let i = 0; i < 10; i++) t.mock.timers.tick(1);
    const last = call("GET", `/${id}/schedules`).body.schedules[0].last_run;
    assert.deepEqual([last.state, last.revision], ["completed", revision]);
  }
  assert.equal(call("GET", `/${id}/reports`).body.reports.length, 1);
  assert.equal(call("GET", `/${id}`).body.messages.at(-1).content, "Two issues closed.");
  assert.deepEqual(events, [[id, 1], [id, 3]]);
});

test("a scheduled run researches the web only while the thread's switch is on", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const found = { queries: ["harbour news"], pages: [{ url: "https://harbour.example/", state: "read" }] };
  const { call } = mocks((_content, _earlier, _thread, research) =>
    ({ text: "Quiet week.", delayMs: 1, chunkMs: 1, ...(research ? { research: found } : {}) }));
  const id = call("POST", "", { title: "Harbour" }).body.id;
  const made = call("POST", `/${id}/schedules`, { question: "Any news?", times: ["09:00"] }).body;
  const run = () => {
    call("POST", `/${id}/schedules/${made.id}/run`);
    const pending = call("GET", `/${id}`).body.messages.at(-1).research;
    for (let i = 0; i < 200; i++) t.mock.timers.tick(1);
    return [pending, call("GET", `/${id}`).body.messages.at(-2).research];
  };
  assert.deepEqual(run(), [undefined, undefined]);
  call("PATCH", `/${id}`, { research: true });
  assert.deepEqual(run(), [{ phase: "searching" }, found]);
});

test("a stopped run keeps its text, saves no report and says the rest on Continue", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const { call, events } = mocks();
  const id = call("POST", "", { title: "Weekly" }).body.id;
  const made = call("POST", `/${id}/schedules`, { question: "What changed?", times: ["09:00"] }).body;
  call("POST", `/${id}/schedules/${made.id}/run`);
  for (let i = 0; i < 2 && !call("GET", `/${id}`).body.messages[0].draft; i++) t.mock.timers.tick(1);
  const shown = call("GET", `/${id}`).body.messages[0].draft;
  assert.equal(call("PUT", `/${id}/turns/1`, { state: "cancelled" }).status, 200);
  const kept = call("GET", `/${id}`).body.messages[1];
  assert.deepEqual([kept.content, kept.stopped], [shown, true]);
  assert.equal(call("GET", `/${id}/reports`).body.reports.length, 0);
  assert.deepEqual(events, []);
  assert.equal(call("POST", `/${id}/messages`, { client_id: "on", content: "Go on", continue_turn: 1 }).status, 200);
  t.mock.timers.tick(500);
  for (let i = 0; i < 10; i++) t.mock.timers.tick(90);
  assert.equal(shown + call("GET", `/${id}`).body.messages.at(-1).content, "Two issues closed. One waits.");
});
