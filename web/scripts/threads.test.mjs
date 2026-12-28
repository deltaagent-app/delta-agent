import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

test("private thread mock scopes search and suppresses duplicate messages and notifications", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const events = [];
  const mock = createThreadsMock({
    makeId: () => "thr_test",
    nowIso: () => new Date().toISOString(),
    emit: (id) => events.push(id),
    fail: (status, code) => ({ status, body: { code } }),
  });
  const call = (method, suffix, body = {}, owner = "one") =>
    mock.route(owner, method, new URL("/api/threads" + suffix, "http://mock.invalid"), body);
  const thread = call("POST", "", { title: "Plan" }).body;
  assert.equal("share_memory" in thread, false);
  const path = "/" + thread.id;
  const start = { client_id: "one", content: "Train trip" };
  const end = { state: "completed", content: "By train" };
  for (let i = 0; i < 2; i++) {
    assert.equal(call("POST", path + "/messages", start).body.seq, 1);
    assert.equal(call("PUT", path + "/turns/1", end).status, 400);
  }
  t.mock.timers.tick(50);
  assert.equal(call("GET", path).body.messages[0].draft, "You said");
  t.mock.timers.tick(150);
  assert.equal(call("PUT", path + "/turns/1", { state: "cancelled" }).status, 409);
  assert.deepEqual(call("GET", path).body.messages.map((m) => m.content), ["Train trip", "You said “Train trip”"]);
  assert.deepEqual(events, [thread.id, thread.id, thread.id, thread.id]);
  assert.equal(call("GET", "?q=train").body.threads.length, 1);
  assert.equal(call("GET", "?q=train", {}, "two").body.threads.length, 0);
  call("POST", path + "/messages", { client_id: "two", content: "Stop" });
  assert.equal(call("PUT", path + "/turns/3", { state: "cancelled" }).status, 200);
  t.mock.timers.tick(500);
  assert.equal(call("GET", path).body.messages.at(-1).state, "cancelled");
  assert.equal(call("DELETE", path, {}, "two").status, 404);
  assert.equal(call("PATCH", path, { archived: true }).body.archived, true);
  assert.deepEqual(call("GET", "").body.threads, []);
  mock.deleteOwner("one");
  assert.equal(call("GET", path).status, 404);
});

test("thread mock keeps a stopped reply and continues it on request", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const mock = createThreadsMock({
    makeId: () => "thr_test",
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail: (status, code) => ({ status, body: { code } }),
    compose: () => ({ text: "one two three four five six seven eight", delayMs: 10, chunkMs: 10 }),
  });
  const call = (method, suffix, body = {}) =>
    mock.route("one", method, new URL("/api/threads/thr_test" + suffix, "http://mock.invalid"), body);
  mock.route("one", "POST", new URL("/api/threads", "http://mock.invalid"), { title: "Plan" });
  const send = (client_id, continue_turn) => call("POST", "/messages", { client_id, content: client_id, continue_turn });
  const messages = () => call("GET", "").body.messages;

  // Stopped before the first words: nothing to keep or continue.
  send("early");
  call("PUT", "/turns/1", { state: "cancelled" });
  assert.equal(messages().length, 1);
  send("half");
  t.mock.timers.tick(10);
  for (let i = 0; i < 2; i++) assert.equal(call("PUT", "/turns/2", { state: "cancelled" }).body.draft, undefined);
  assert.deepEqual(messages().slice(1).map((m) => [m.seq, m.turn, m.content, m.stopped]), [
    [2, 2, "half", undefined], [3, 2, "one two three four ", true],
  ]);
  assert.equal(send("bad", -1).status, 400);
  for (const turn of [1, 3, 9]) assert.equal(send("bad", turn).status, 409);
  assert.equal(messages()[1].continued, undefined);
  assert.equal(send("on", 2).status, 200);
  t.mock.timers.tick(500);
  t.mock.timers.tick(90);
  assert.equal(messages()[1].continued, true);
  assert.equal(messages().at(-1).content, "five six seven eight");
  assert.equal(messages().at(-1).stopped, undefined);
});

test("thread proposal mock files triage issues once per key with independent outcomes", () => {
  const events = [];
  const issues = new Map();
  let next = 0;
  const projects = { atlas: "ok", old: "archived", quiet: "off", other: "forbidden" };
  const goneKeys = new Set();
  const mock = createThreadsMock({
    makeId: () => "thr_0123456789abcdef01234567",
    nowIso: () => new Date().toISOString(),
    emit: (id) => events.push(id),
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }),
    proposals: {
      access: (id) => (projects[id] === "forbidden" ? { status: 403, body: { error: { code: "project_forbidden" } } } : null),
      target: (id) =>
        !id ? { status: 400, body: { error: { code: "invalid_input" } } }
          : projects[id] === "archived" ? { status: 409, body: { error: { code: "project_archived" } } }
            : projects[id] === "off" ? { status: 409, body: { error: { code: "module_off" } } }
              : null,
      file: (project, fields) => {
        if (!fields.title.trim()) return { status: 400, body: { error: { code: "invalid_input", message: "title is required" } } };
        next += 1;
        const issue = { id: "iss_" + next, identifier: "ATL-" + next, title: fields.title, status: "triage", priority: fields.priority, project };
        issues.set(issue.id, issue);
        return { status: 201, body: issue };
      },
      ref: (id) => issues.get(id),
      readable: (id) => !revoked.has(id),
      project: (id) => (projects[id] ? { id, name: id.toUpperCase(), archived: false } : undefined),
      dismissed: (id) => dismissed.has(id),
    },
    reports: { gone: (_owner, _thread, key) => goneKeys.has(key) },
  });
  const revoked = new Set();
  const dismissed = new Set();
  const call = (suffix, body, owner = "one") =>
    mock.route(owner, "POST", new URL("/api/threads" + suffix, "http://mock.invalid"), body);
  const thread = call("", { title: "Plans" }).body;
  events.length = 0;
  const path = "/" + thread.id + "/proposals";
  const brief = (key, title = "Fix " + key) => ({ key, title, description: "Done when " + key + " works.", priority: 2, labels: ["agent"] });

  // Forged fields and refused targets file nothing.
  assert.equal(call(path, { project_id: "atlas", proposals: [{ ...brief("a"), status: "todo" }] }).status, 400);
  assert.equal(call(path, { project_id: "atlas", status: "todo", proposals: [brief("a")] }).body.error.code, "invalid_json");
  assert.equal(call(path, { project_id: "other", proposals: [brief("a")] }).status, 403);
  assert.equal(call(path, { project_id: "atlas", proposals: [brief("a")] }, "two").status, 404);
  assert.equal(call(path, { project_id: "old", proposals: [brief("a")] }).body.error.code, "project_archived");
  assert.equal(call(path, { project_id: "quiet", proposals: [brief("a")] }).body.error.code, "module_off");
  assert.equal(call(path, { project_id: "atlas", proposals: [] }).status, 400);
  assert.equal(issues.size, 0);
  assert.deepEqual(events, []);

  const first = call(path, { project_id: "atlas", proposals: [brief("a"), brief("b")] }).body;
  assert.deepEqual(first.results.map((r) => [r.outcome, r.issue.identifier]), [["created", "ATL-1"], ["created", "ATL-2"]]);
  assert.deepEqual(events, [thread.id]);
  const again = call(path, {
    project_id: "atlas",
    proposals: [brief("a"), brief("b", "Changed"), brief("c"), brief("c"), brief("d", "See " + thread.id), brief("e", " ")],
  }).body;
  assert.deepEqual(
    again.results.map((r) => [r.outcome, r.issue?.identifier ?? r.error.code]),
    [["replayed", "ATL-1"], ["failed", "proposal_changed"], ["created", "ATL-3"], ["failed", "invalid_input"], ["failed", "invalid_input"], ["failed", "invalid_input"]],
  );
  issues.delete("iss_2");
  assert.equal(call(path, { project_id: "atlas", proposals: [brief("b")] }).body.results[0].error.code, "issue_deleted");
  assert.equal(issues.size, 2);

  // Following back: oldest first, each issue as it is now.
  const list = (owner = "one") =>
    mock.route(owner, "GET", new URL("/api/threads" + path, "http://mock.invalid"), {});
  assert.equal(list("two").status, 404);
  issues.get("iss_1").status = "todo";
  issues.get("iss_3").status = "cancelled";
  dismissed.add("iss_3");
  const states = list().body.proposals;
  assert.deepEqual(states.map((s) => s.key), ["a", "b", "c"]);
  assert.deepEqual(states.map((s) => [s.issue?.status ?? null, Boolean(s.dismissed), Boolean(s.issue_deleted)]), [
    ["todo", false, false],
    [null, false, true],
    ["cancelled", true, false],
  ]);
  assert.equal(states[0].project.name, "ATLAS");
  // Lost access: the key stays, nothing about the issue or project does.
  revoked.add("atlas");
  for (const state of list().body.proposals) {
    assert.deepEqual(Object.keys(state).sort(), ["filed_at", "key", "readable"]);
    assert.equal(state.readable, false);
  }
  // A deleted report is about the thread, not the project: said either way.
  goneKeys.add("a");
  assert.deepEqual(list().body.proposals.map((s) => Boolean(s.report_deleted)), [true, false, false]);
  revoked.clear();
  assert.deepEqual(list().body.proposals.map((s) => Boolean(s.report_deleted)), [true, false, false]);
});

test("web research is off until turned on, and a pending turn shows its steps", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const found = { queries: ["train times"], pages: [{ url: "https://rail.example.test/", state: "read" }] };
  const asked = [];
  const mock = createThreadsMock({
    makeId: () => "thr_web", nowIso: () => new Date().toISOString(), emit: () => undefined,
    fail: (status, code) => ({ status, body: { code } }),
    compose: (_content, _earlier, _thread, research) => {
      asked.push(research);
      return { text: "Hourly.", ...(research ? { research: found } : {}) };
    },
  });
  const call = (method, suffix, body = {}) =>
    mock.route("one", method, new URL("/api/threads" + suffix, "http://mock.invalid"), body);
  assert.equal(call("POST", "", { title: "Trip" }).body.research, false);
  const send = (id) => call("POST", "/thr_web/messages", { client_id: id, content: "When?" }).body;
  const opener = (seq) => call("GET", "/thr_web").body.messages[seq - 1];
  // A tick runs only the timers already set; each step sets the next.
  const settle = () => {
    for (let i = 0; i < 10; i++) t.mock.timers.tick(2_000);
  };
  assert.equal(send("a").research, undefined);
  settle();
  assert.equal(opener(1).research, undefined);
  assert.equal(call("PATCH", "/thr_web", { research: "yes" }).status, 400);
  assert.equal(call("PATCH", "/thr_web", { research: true }).body.research, true);
  assert.equal(send("b").research.phase, "searching");
  t.mock.timers.tick(100);
  assert.equal(opener(3).research.queries[0], "train times");
  t.mock.timers.tick(1_200);
  assert.deepEqual(opener(3).research.pages, [{ url: "https://rail.example.test/", state: "reading" }]);
  settle();
  assert.deepEqual(opener(3).research, found);
  assert.deepEqual(asked, [false, true]);
});
