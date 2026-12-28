import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createAgentNotesMock, seedMockNotes } = await import("../src/lib/mockAgentNotes.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

const RULE = "Releases go out on Thursday.";

/** The demo's threads with notes: two people, and one project whose access a test sets. */
function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = {};
  const access = new Map([["prj_1", "ok"]]);
  const makeId = (prefix) => `${prefix}_${++next}`;
  const nowIso = () => new Date(Date.UTC(2026, 0, 1) + ++next * 1000).toISOString();
  const fail = (status, code) => ({ status, body: { code } });
  const project = (id) => ({ id, name: "Atlas", access: access.get(id) ?? "missing" });
  const mock = createThreadsMock({
    makeId, nowIso, fail,
    emit: () => {},
    compose: (_content, _earlier, _thread, research) => ({ text: "ok", delayMs: 1, chunkMs: 1, ...plan, ...(research ? { research: { pages: [] } } : {}) }),
    people: () => [{ id: "one", name: "One" }, { id: "two", name: "Two" }],
    proposals: {
      access: () => null, target: () => null, readable: (id) => access.get(id) === "ok", dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => (access.get(id) === "ok" ? { id, name: "Atlas", archived: false } : undefined),
    },
    notes: createAgentNotesMock({ makeId, nowIso, fail, project, changed: () => {} }),
  });
  const call = (method, path, body = {}, as = "one") => mock.route(as, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const view = (thread, as) => call("GET", `threads/${thread}`, {}, as).body;
  const last = (thread, as) => view(thread, as).messages.flatMap((message) => message.actions ?? []).at(-1);
  return {
    call, view, last, access,
    notes: (agent = "builtin", as = "one") => call("GET", `thread-agents/${agent}/notes`, {}, as).body,
    thread: (agent = "", as = "one") => call("POST", "threads", { title: "T", ...(agent ? { agent_id: agent } : {}) }, as).body.id,
    agent: (input = {}) => call("POST", "thread-agents", { name: "Scout", project_ids: [], autonomy: "manage", ...input }).body.id,
    /** One turn whose reply asks to save `text`, or nothing when it is empty. */
    say(thread, text = "", { as = "one", research = false, about, readsTask } = {}) {
      plan = {
        ...(text ? { actions: [{ name: "save_note", input: { text }, ...(about ? { about } : {}) }] } : {}),
        ...(readsTask ? { readsTask } : {}),
      };
      if (research) call("PATCH", `threads/${thread}`, { research }, as);
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Note this" }, as);
      for (let i = 0; i < 20; i++) t.mock.timers.tick(100);
      return last(thread, as);
    },
    used: (thread, as) => view(thread, as).messages.filter((message) => message.role === "user").at(-1).notes,
  };
}

test("a note from one thread goes along in the next, and undoing it takes it out", (t) => {
  const w = world(t);
  const first = w.thread();
  const saved = w.say(first, RULE);
  assert.equal(saved.state, "done");
  assert.equal(saved.note.text, RULE);
  assert.equal(w.used(first), undefined, "there was nothing to use yet");

  const second = w.thread();
  w.say(second);
  assert.deepEqual(w.used(second), { used: 1 });

  assert.equal(w.say(second, RULE).state, "failed", "the same note is not saved twice");
  assert.equal(w.notes().notes.length, 1);
  assert.equal(w.call("DELETE", `thread-agents/builtin/notes/${saved.note.id}`).status, 200);
  assert.equal(w.last(first).note, undefined);
  w.say(second);
  assert.equal(w.used(second), undefined);
});

test("a note waits at Ask first, after web pages and after task output, also in later turns", (t) => {
  const w = world(t);
  const asks = w.thread(w.agent({ autonomy: "ask" }));
  assert.equal(w.say(asks, RULE).approval, "ask_first");
  assert.equal(w.say(w.thread(), RULE, { research: true }).approval, "untrusted");

  const thread = w.thread();
  const waiting = w.say(thread, RULE, { readsTask: true });
  assert.deepEqual([waiting.state, waiting.approval], ["waiting", "task_output"]);
  assert.equal(w.notes().notes.length, 0);
  assert.equal(w.say(thread, "Another one.").approval, "task_output", "a later turn builds on it");
  w.call("POST", `threads/${thread}/actions/${waiting.id}`, { decision: "accept" });
  assert.deepEqual(w.notes().notes.map((note) => note.text), [RULE]);
});

test("switched off, nothing is saved or used, and the notes stay", (t) => {
  const w = world(t);
  const thread = w.thread();
  w.say(thread, RULE);
  assert.equal(w.call("PATCH", "thread-agents/builtin/notes", { on: false }).body.on, false);
  assert.equal(w.say(thread, "Not this.").state, "failed");
  assert.equal(w.used(thread), undefined);
  assert.deepEqual(w.notes().notes.map((note) => note.text), [RULE]);
  w.call("PATCH", "thread-agents/builtin/notes", { on: true });
  w.say(thread);
  assert.deepEqual(w.used(thread), { used: 1 });
});

test("each person has their own notes with a shared agent, and keeps them when it is not shared any more", (t) => {
  const w = world(t);
  const agent = w.agent({ project_ids: ["prj_1"], shared: true });
  w.say(w.thread(agent, "two"), RULE, { as: "two" });
  assert.equal(w.notes(agent, "two").notes.length, 1);
  assert.equal(w.notes(agent).notes.length, 0);
  assert.deepEqual(w.call("GET", "thread-agents").body.lost_notes, []);

  w.call("PATCH", `thread-agents/${agent}`, { shared: false });
  const left = w.notes(agent, "two");
  assert.ok(left.agent_off);
  const note = `thread-agents/${agent}/notes/${left.notes[0].id}`;
  assert.equal(w.call("GET", "thread-agents", {}, "two").body.lost_notes[0].notes, 1);
  assert.equal(w.call("PATCH", note, { text: "Changed" }, "two").status, 403);
  assert.equal(w.call("DELETE", note, {}, "two").status, 200);
  assert.deepEqual(w.call("GET", "thread-agents", {}, "two").body.lost_notes, []);
});

test("a note about a project is used only while that project can be used", (t) => {
  const w = world(t);
  const thread = w.thread(w.agent({ project_ids: ["prj_1"] }));
  assert.equal(w.say(thread, RULE, { about: true }).note.project.id, "prj_1");
  w.say(thread);
  assert.deepEqual(w.used(thread), { used: 1 });
  w.access.set("prj_1", "no_access");
  w.say(thread);
  assert.equal(w.used(thread), undefined);
  w.access.set("prj_1", "ok");
  w.say(thread);
  assert.deepEqual(w.used(thread), { used: 1 });
});

test("deleting a thread takes its notes along or leaves them", (t) => {
  const w = world(t);
  for (const [withNotes, left] of [[true, 0], [false, 1]]) {
    const thread = w.thread();
    w.say(thread, RULE);
    assert.equal(w.view(thread).notes_made, 1);
    assert.equal(w.call("DELETE", `threads/${thread}?notes=${withNotes}`).status, 200);
    const { notes } = w.notes();
    assert.equal(notes.length, left);
    assert.equal(notes[0]?.thread_id, undefined);
  }
});

test("an agent's notes go with it", (t) => {
  const w = world(t);
  const agent = w.agent();
  w.say(w.thread(agent), RULE);
  w.say(w.thread(), RULE);
  w.call("DELETE", `thread-agents/${agent}`);
  assert.deepEqual(w.call("GET", "thread-agents").body.lost_notes, []);
  assert.equal(w.notes().notes.length, 1);
});

test("a changed note keeps the limits", (t) => {
  const w = world(t);
  w.say(w.thread(), RULE);
  const [{ id }] = w.notes().notes;
  const change = (input) => w.call("PATCH", `thread-agents/builtin/notes/${id}`, input);
  assert.equal(change({ text: "  " }).status, 400);
  assert.equal(change({ text: "é".repeat(513) }).status, 400);
  assert.equal(change({ project_id: "prj_gone" }).status, 400);
  assert.equal(change({ text: "é".repeat(512), project_id: "prj_1" }).body.project.name, "Atlas");
});

test("the demo's own notes have distinct ids and fit the limit", () => {
  const notes = seedMockNotes({ project: "prj_1", agent: "tag_1", lostAgent: "tag_2" });
  assert.equal(new Set(notes.map((note) => note.id)).size, notes.length);
  assert.ok(notes.every((note) => note.text.length < 1024));
});
