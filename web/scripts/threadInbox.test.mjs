import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import "./resolve-ts.mjs";

const { asksAboveBox, handleable, inboxRows, reasonLamp, reasonsOf, rowsShown, steadyRows } = await import("../src/lib/threadInbox.ts");
const { MANY_THREADS, seedAskingThread, seedInboxThreads, seedManyThreads } = await import("../src/lib/mockInboxDemo.ts");

const REASONS = ["reply", "reply_failed", "approval", "plan", "question", "permission", "spend_limit", "input", "usage_limit", "task_failed", "review"];
const thread = (id, state, more = {}) => ({ id, title: id, state, ...more });
const ids = (rows) => Object.fromEntries(Object.entries(rows).map(([section, threads]) => [section, threads.map(({ id }) => id)]));

test("threads keep the server's order within their section", () => {
  const rows = inboxRows([thread("b", "needs_you"), thread("a", "needs_you"), thread("w", "working"), thread("z", "recent"), thread("y", "recent")]);
  assert.deepEqual(ids(rows), { needs_you: ["b", "a"], working: ["w"], recent: ["z", "y"] });
  assert.deepEqual(ids(inboxRows([])), { needs_you: [], working: [], recent: [] });
  // One just started here has no state yet.
  assert.deepEqual(ids(inboxRows([thread("new", undefined)])).recent, ["new"]);
});

test("held rows stay put and still tell what is new", () => {
  const held = inboxRows([thread("a", "needs_you"), thread("b", "working"), thread("gone", "recent")]);
  const live = [thread("new", "needs_you"), thread("b", "needs_you", { title: "Renamed" }), thread("a", "recent", { unread: true })];
  const rows = steadyRows(held, live);
  assert.deepEqual(ids(rows), { needs_you: ["a"], working: ["b"], recent: ["gone"] });
  assert.equal(rows.needs_you[0].unread, true);
  assert.equal(rows.working[0].title, "Renamed");
});

test("a section never hides a single row", () => {
  for (const section of ["needs_you", "working", "recent"]) {
    const first = rowsShown(section, 200);
    assert.ok(first > 0 && first < 200);
    assert.equal(rowsShown(section, 0), 0);
    assert.equal(rowsShown(section, first), first);
    assert.equal(rowsShown(section, first + 1), first + 1);
    assert.equal(rowsShown(section, first + 2), first);
  }
});

test("only what the server gave a handle can be marked as handled", () => {
  const needs = { reason: "approval", since: "", others: [{ reason: "task_failed", since: "", handle: "h1" }, { reason: "review", since: "" }, { reason: "reply", since: "", handle: "h2" }] };
  assert.deepEqual(reasonsOf(needs).map(({ reason }) => reason), ["approval", "task_failed", "review", "reply"]);
  assert.deepEqual(handleable(needs).map(({ handle }) => handle), ["h1", "h2"]);
  assert.deepEqual(reasonsOf(undefined), []);
  assert.deepEqual(handleable(undefined), []);
});

test("every reason has a lamp, and a place to go", () => {
  assert.deepEqual(REASONS.filter((reason) => reasonLamp(reason) === "failed"), ["reply_failed", "task_failed"]);
  assert.deepEqual(REASONS.filter((reason) => reasonLamp(reason) === "review"), ["review"]);
  assert.deepEqual(REASONS.filter((reason) => asksAboveBox({ reason })), ["question", "permission", "spend_limit", "input", "usage_limit"]);
});

test("the demo can fill the inbox", () => {
  const project = { id: "prj_a", name: "atlas-api" };
  const task = (id) => ({ id, title: id, status: "needs_input" });
  const many = seedManyThreads(MANY_THREADS, project, [task("tsk_a"), task("tsk_b")], ["", "tag_a"]);
  assert.equal(many.length, 200);
  const all = [...many, seedAskingThread(), ...seedInboxThreads({ failed: "tag_a", working: "tag_a" }, project, task("tsk_c"))];
  assert.equal(new Set(all.map(({ id }) => id)).size, all.length);
  assert.equal(new Set(all.map(({ title }) => title)).size, all.length);
  // The demo decides the state itself, as the server does.
  assert.ok(all.every((entry) => entry.state === undefined && entry.needs === undefined));
});

test("no two tasks of the demo share an id", () => {
  // A second record under an id replaces the first without a word.
  const source = readFileSync(new URL("../src/lib/mock.ts", import.meta.url), "utf8");
  const ids = [.../const TASK_IDS = \{([\s\S]*?)\n\};/.exec(source)[1].matchAll(/"(tsk_\w+)"/g)].map(([, id]) => id);
  assert.ok(ids.length > 20);
  assert.deepEqual(ids.filter((id, index) => ids.indexOf(id) !== index), []);
});
