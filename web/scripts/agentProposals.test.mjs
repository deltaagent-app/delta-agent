import test from "node:test";
import assert from "node:assert/strict";
import { assertLinear } from "./linear.mjs";
import "./resolve-ts.mjs";
const { recommendations } = await import("../src/lib/agentChat.ts");
const {
  actionKey,
  MAX_BATCH,
  UNDO_MS,
  canSubmit,
  createFilingStore,
  defaultDestination,
  draftDescription,
  filedByText,
  textHash,
  draftInput,
  duplicateQuery,
  editDraft,
  eligibleProjects,
  filedForReply,
  filedIssueIds,
  filedState,
  filingFailure,
  filingPath,
  followsEvent,
  holdDue,
  moveDestination,
  noDestinationReason,
  openFiling,
  parseFilingBook,
  proposalKey,
  reconcile,
  refuse,
  removeDraft,
  replyOfKey,
  restoreFiling,
  setDestination,
  settle,
  splitDraft,
  startHold,
  startSend,
  toggleDraft,
  undoHold,
} = await import("../src/lib/agentProposals.ts");

const RECOMMENDED = `Here is what I would do:

1. **Add retries to the upload client** — uploads fail on flaky networks.
   Done when: a dropped connection retries three times before failing.
2. **Show upload progress**
   People cannot tell whether a large file is still going.
   - **Done when:** the bar moves while bytes are sent.
3. **Log failures**: keep the last error. Done when: the log names the file.

Want me to go deeper on any of these?`;

test("recommended work is read from numbered items with a Done when line", () => {
  const { source, items } = recommendations(RECOMMENDED);
  assert.equal(source, "recommended");
  assert.deepEqual(items, [
    {
      title: "Add retries to the upload client",
      context: "Uploads fail on flaky networks.",
      doneWhen: "a dropped connection retries three times before failing.",
    },
    {
      title: "Show upload progress",
      context: "People cannot tell whether a large file is still going.",
      doneWhen: "the bar moves while bytes are sent.",
    },
    { title: "Log failures", context: "Keep the last error.", doneWhen: "the log names the file." },
  ]);
});

test("recommendations fall back to list items, then to the whole reply", () => {
  const list = recommendations("Two things:\n\n- tidy the **README** first\n- rename the config option. It confuses people.\n  More on that later.\n\nThat is it.");
  assert.equal(list.source, "list");
  assert.deepEqual(list.items.map((item) => item.title), ["Tidy the README first", "Rename the config option"]);
  assert.equal(list.items[1].context, "Rename the config option. It confuses people.\nMore on that later.");
  assert.equal(list.items[0].doneWhen, "");

  // A nested list belongs to its item rather than becoming items.
  const nested = recommendations("1. Plan the move\n   - book a van\n   - pack\n2. Clean up");
  assert.deepEqual(nested.items.map((item) => item.title), ["Plan the move", "Clean up"]);
  assert.equal(nested.items[0].context, "- book a van\n- pack");

  // Code blocks are not read.
  const code = recommendations("Run this:\n\n```\n- not an item\n```\n\nThen check the log.");
  assert.equal(code.source, "reply");

  const reply = recommendations("Write the migration guide before the release. Done when: it covers every renamed flag.");
  assert.equal(reply.source, "reply");
  assert.equal(reply.items.length, 1);
  assert.equal(reply.items[0].title, "Write the migration guide before the release");
  assert.equal(reply.items[0].context, "Write the migration guide before the release. Done when: it covers every renamed flag.");

  assert.deepEqual(recommendations("   ").items, []);
});

test("a clarifying question's answer options are not work", () => {
  const asked = recommendations("Before I plan this, which do you mean?\n\n- The mobile app\n- The website");
  assert.equal(asked.source, "reply");
  assert.equal(asked.items.length, 1);
  // A list before the question still counts.
  const both = recommendations("I see two jobs:\n\n- fix the login form\n- move the docs\n\nWhich first?\n\n- The form\n- The docs");
  assert.deepEqual(both.items.map((item) => item.title), ["Fix the login form", "Move the docs"]);
});

test("a long title is cut to fit and a draft shares context and Done when", () => {
  const long = recommendations(`1. **${"Very long title ".repeat(20)}**\n   Done when: shipped.`);
  assert.ok(Array.from(long.items[0].title).length <= 120);
  assert.equal(draftDescription({ context: " Why. ", doneWhen: "" }), "Why.");
  assert.equal(draftDescription({ context: "", doneWhen: "it works" }), "**Done when:** it works");
  assert.equal(draftDescription({ context: "Why.", doneWhen: "it works" }), "Why.\n\n**Done when:** it works");
});

let counter = 0;
const nextKey = () => proposalKey(4, `k${++counter}`);

test("keys name their reply", () => {
  assert.equal(replyOfKey(proposalKey(12, "abc")), 12);
  assert.equal(replyOfKey("other-client-key"), null);
});

test("one selected draft takes the single path; Undo leaves it unsent", () => {
  let filing = openFiling(4, recommendations("Just do the thing. It helps.\n\nDone when: it is done.").items, "prj_a", nextKey);
  assert.equal(filing.drafts.length, 1);
  assert.equal(filing.drafts[0].selected, true, "a lone recommendation starts selected");
  assert.equal(filingPath(filing), "single");

  const held = startHold(filing, 1_000);
  assert.equal(held.phase, "holding");
  assert.equal(held.holdUntil, 1_000 + UNDO_MS);
  assert.equal(holdDue(held, 1_000 + UNDO_MS - 1), false);
  assert.equal(holdDue(held, 1_000 + UNDO_MS), true);
  // No edits while the window runs.
  assert.equal(editDraft(held, held.drafts[0].key, { title: "x" }), held);

  const undone = undoHold(held);
  assert.equal(undone.phase, "idle");
  assert.deepEqual(undone.drafts, filing.drafts);

  // A reload inside the window is an unsent draft, never a send.
  const reloaded = parseFilingBook(JSON.stringify({ thr_1: { 4: held } }));
  assert.equal(reloaded.thr_1["4"].phase, "idle");
  assert.equal(reloaded.thr_1["4"].holdUntil, undefined);
  assert.deepEqual(reloaded.thr_1["4"].drafts, filing.drafts);

  // The window ends: the request goes out with the draft's key.
  const sent = startSend(held);
  assert.ok(sent);
  assert.equal(sent.filing.phase, "sending");
  assert.deepEqual(sent.inputs, [{ key: filing.drafts[0].key, title: "Just do the thing", description: "Just do the thing. It helps.\n\n**Done when:** it is done." }]);
  assert.equal(restoreFiling(sent.filing).phase, "idle");

  const ref = { id: "iss_1", identifier: "ATL-9", title: "Just do the thing", status: "triage", priority: 0 };
  filing = settle(sent.filing, "prj_a", [{ key: filing.drafts[0].key, outcome: "created", issue: ref }]);
  assert.equal(filing.drafts.length, 0);
  assert.deepEqual(filing.filed[sent.inputs[0].key], { projectId: "prj_a", issue: ref });
});

test("two or more take the preview: edit, split, remove, cancel", () => {
  let filing = openFiling(4, recommendations(RECOMMENDED).items, "prj_a", nextKey);
  assert.equal(filingPath(filing), "none", "a list starts with nothing selected");
  const [a, b, c] = filing.drafts.map((draft) => draft.key);
  filing = toggleDraft(toggleDraft(filing, a), b);
  assert.equal(filingPath(filing), "batch");
  assert.equal(startHold(filing, 0), filing, "a batch never takes the undo path");

  filing = editDraft(filing, a, { title: "  Retry   uploads ", labels: ["upload"], priority: 2 });
  filing = splitDraft(filing, b, nextKey());
  assert.equal(filing.drafts.length, 4);
  const split = filing.drafts[2];
  assert.notEqual(split.key, b);
  assert.equal(split.title, "Show upload progress");
  filing = removeDraft(filing, c);
  assert.deepEqual(filing.drafts.map((draft) => draft.key), [a, b, split.key]);
  assert.equal(draftInput(filing.drafts[0]).title, "Retry uploads");
  assert.deepEqual(draftInput(filing.drafts[0]).labels, ["upload"]);
  assert.equal(draftInput(filing.drafts[0]).priority, 2);

  filing = editDraft(filing, b, { title: "   " });
  assert.equal(canSubmit(filing), false, "an empty title blocks the batch");
  filing = editDraft(filing, b, { title: "x".repeat(201) });
  assert.equal(canSubmit(filing), false, "so does one over 200 characters");
  filing = editDraft(filing, b, { title: "Show progress" });
  assert.equal(canSubmit(filing), true);
  assert.equal(canSubmit({ ...filing, projectId: "" }), false);

  // More than the server takes at once.
  const many = openFiling(4, Array.from({ length: MAX_BATCH + 1 }, (_, i) => ({ title: `T${i}`, context: "", doneWhen: "" })), "prj_a", nextKey);
  const all = many.drafts.reduce((next, draft) => toggleDraft(next, draft.key, true), many);
  assert.equal(canSubmit(all), false);
});

test("a partial failure keeps the failed draft; retry sends only it, with its key", () => {
  let filing = openFiling(4, recommendations(RECOMMENDED).items, "prj_a", nextKey);
  const keys = filing.drafts.map((draft) => draft.key);
  for (const key of keys) filing = toggleDraft(filing, key, true);
  let sent = startSend(filing);
  assert.equal(sent.inputs.length, 3);
  const ref = (id) => ({ id, identifier: id.toUpperCase(), title: id, status: "triage", priority: 0 });
  filing = settle(sent.filing, "prj_a", [
    { key: keys[0], outcome: "created", issue: ref("a") },
    { key: keys[1], outcome: "failed", error: { code: "invalid_input", message: "title too long" } },
    { key: keys[2], outcome: "replayed", issue: ref("c") },
  ]);
  assert.deepEqual(filing.drafts.map((draft) => draft.key), [keys[1]]);
  assert.equal(filing.failures[keys[1]].code, "invalid_input");
  assert.deepEqual(Object.keys(filing.filed).sort(), [keys[0], keys[2]].sort());

  sent = startSend(filing);
  assert.deepEqual(sent.inputs.map((input) => input.key), [keys[1]], "only the failed one is sent again");
  assert.equal(sent.filing.failures[keys[1]], undefined);
});

test("a refused or lost submission keeps every draft as it was", () => {
  let filing = openFiling(4, recommendations(RECOMMENDED).items, "prj_a", nextKey);
  for (const draft of filing.drafts) filing = toggleDraft(filing, draft.key, true);
  const sent = startSend(filing);
  const refused = refuse(sent.filing, filingFailure({ status: 403, code: "module_off", message: "Issues are off." }));
  assert.equal(refused.phase, "idle");
  assert.equal(refused.error.code, "module_off");
  assert.equal(refused.error.projectId, "prj_a", "a refusal remembers the project that refused");
  assert.deepEqual(refused.drafts, filing.drafts);
  // The picker leaves the refused project by itself: the reason stays…
  const moved = moveDestination(refused, "prj_b");
  assert.equal(moved.projectId, "prj_b");
  assert.equal(moved.error.projectId, "prj_a");
  // …until the list offers that project again, or the person picks one.
  assert.equal(moveDestination(moved, "prj_a").error, undefined);
  assert.equal(setDestination(moved, "prj_b").error, undefined);
  assert.equal(parseFilingBook(JSON.stringify({ t: { 4: moved } })).t[4].error.projectId, "prj_a");
  assert.deepEqual(filingFailure(new TypeError("Failed to fetch")), { code: "offline", message: "" });
  assert.equal(filingFailure({ status: 503, code: "unavailable" }).code, "offline");
  assert.equal(filingFailure({ status: 403, code: "project_forbidden" }).code, "project_forbidden");

  // The answer was lost but the server filed two: the thread's list says so.
  const statuses = [
    { key: filing.drafts[0].key, filed_at: "2026-12-21T10:00:00Z", readable: true },
    { key: filing.drafts[2].key, filed_at: "2026-12-21T10:00:00Z", readable: true },
  ];
  const reconciled = reconcile(refused, statuses);
  assert.deepEqual(reconciled.drafts.map((draft) => draft.key), [filing.drafts[1].key]);
  // A request still on the wire is left alone.
  assert.equal(reconcile(sent.filing, statuses), sent.filing);
});

test("only projects with operator rights, Issues on and not archived are offered", () => {
  const project = (id, extra = {}) => ({ id, name: id, archived: false, ...extra });
  const projects = [project("a"), project("b"), project("c", { archived: true }), project("d"), project("e")];
  const roles = { a: "operator", b: "viewer", c: "admin", d: "admin", e: "operator" };
  const roleIn = (id) => roles[id] ?? null;
  const issuesOn = (p) => p.id !== "e";
  assert.deepEqual(eligibleProjects(projects, roleIn, issuesOn).map((p) => p.id), ["a", "d"]);
  assert.equal(defaultDestination(eligibleProjects(projects, roleIn, issuesOn), "d"), "d");
  assert.equal(defaultDestination(eligibleProjects(projects, roleIn, issuesOn), "b"), "a", "a remembered project no longer eligible is skipped");
  assert.equal(defaultDestination([], "a"), "");

  assert.equal(noDestinationReason([project("b")], roleIn, issuesOn), "no_role");
  assert.equal(noDestinationReason([project("e")], roleIn, issuesOn), "issues_off");
  assert.equal(noDestinationReason([project("c", { archived: true })], roleIn, issuesOn), "no_projects");
  assert.equal(noDestinationReason([], roleIn, issuesOn), "no_projects");
});

test("a filed proposal's state follows its issue in Work", () => {
  const issue = (status) => ({ readable: true, issue: { id: "i", identifier: "A-1", title: "t", status, priority: 0 } });
  assert.equal(filedState(issue("triage")), "triage");
  assert.equal(filedState(issue("deferred")), "deferred");
  assert.equal(filedState(issue("backlog")), "accepted");
  assert.equal(filedState(issue("todo")), "accepted");
  assert.equal(filedState(issue("in_progress")), "in_progress");
  assert.equal(filedState(issue("in_review")), "in_review");
  assert.equal(filedState(issue("done")), "done");
  assert.equal(filedState({ ...issue("cancelled"), dismissed: true }), "dismissed");
  assert.equal(filedState(issue("cancelled")), "cancelled");
  assert.equal(filedState({ readable: true, issue_deleted: true }), "deleted");
  assert.equal(filedState({ readable: false }), "no_access");
});

test("filed items group under their reply; foreign keys under none", () => {
  const statuses = [
    { key: "r4-a", filed_at: "x", readable: true },
    { key: "r9-b", filed_at: "x", readable: false },
    { key: "elsewhere", filed_at: "x", readable: true },
  ];
  const ref = { id: "iss_2", identifier: "ATL-2", title: "t", status: "triage", priority: 0 };
  const local = { "r4-a": { projectId: "p", issue: ref }, "r4-c": { projectId: "p", issue: ref } };
  assert.deepEqual(filedForReply(statuses, local, 4).map((s) => s.key), ["r4-a", "r4-c"]);
  assert.deepEqual(filedForReply(statuses, local, 9).map((s) => s.key), ["r9-b"]);
  // r9 is not a reply on screen, so it shows with the unclaimed ones.
  assert.deepEqual(filedForReply(statuses, {}, null, new Set([4])).map((s) => s.key), ["r9-b", "elsewhere"]);
  // What the agent filed itself shows with the turn that did it.
  assert.deepEqual(filedForReply([{ key: actionKey("act_1"), filed_at: "", readable: true }], {}, null), []);
});

test("a recommendation already filed is recognised by its title and text", () => {
  // The same vectors as TestProposalTextHash in internal/orchestrator.
  assert.equal(textHash({ title: "Fix  the\tlogin ", context: " Café context\n", doneWhen: "it works" }), "d91a6986");
  assert.equal(textHash({ title: "Fix the login", context: "", doneWhen: "" }), "dcdb7d9c");
  const [first] = recommendations(RECOMMENDED).items;
  const issue = (id) => ({ id, identifier: id, title: "renamed in Work", status: "triage", priority: 0 });
  const row = (key, extra) => ({ key, filed_at: "x", readable: true, ...extra });
  const filed = filedByText([
    row("r4-a", { issue: issue("ATL-1"), text_hash: textHash(first) }),
    row("rpt_0-b", { issue: issue("ATL-2"), text_hash: textHash(first) }),
    row("r4-c", { issue_deleted: true }),
    { key: "r4-d", filed_at: "x", readable: false },
  ]);
  assert.equal(filed.size, 1);
  assert.equal(filed.get(textHash(first)).issue.identifier, "ATL-2", "the newest, whatever it was filed from");
  assert.equal(filed.get(textHash({ ...first, title: `${first.title}!` })), undefined);
  assert.equal(filed.get(textHash({ ...first, doneWhen: "something else" })), undefined);
});

test("duplicate search uses the title's most telling words", () => {
  assert.equal(duplicateQuery("Add retries to the upload client"), "retries upload");
  assert.equal(duplicateQuery("Fix it"), "");
  assert.equal(duplicateQuery("Make this work with the login-form"), "login-form work");
});

test("stored drafts are read forgivingly", () => {
  assert.deepEqual(Object.keys(parseFilingBook("not json")), []);
  assert.deepEqual(Object.keys(parseFilingBook(null)), []);
  assert.deepEqual(Object.keys(parseFilingBook('{"__proto__": {"1": {"drafts": [{"key": "r1-a"}]}}}')), ["__proto__"], "a hostile key stays data");
  const book = parseFilingBook(JSON.stringify({
    thr_1: {
      x: { drafts: [] },
      3: { projectId: "p", drafts: [{ key: "r3-a", title: "T", selected: true, priority: 9, labels: ["l", 2] }, { title: "no key" }], phase: "sending", failures: { "r3-a": { code: "module_off" } } },
      5: { projectId: "p", drafts: [] },
    },
  }));
  assert.deepEqual(Object.keys(book.thr_1), ["3"], "a filing with nothing left is dropped");
  const filing = book.thr_1["3"];
  assert.equal(filing.phase, "idle");
  assert.deepEqual(filing.drafts, [{ key: "r3-a", title: "T", context: "", doneWhen: "", labels: ["l"], priority: 0, selected: true }]);
  assert.equal(filing.failures["r3-a"].code, "module_off");
});

test("parser edges: answer options, fenced code, long runs of spaces", () => {
  // Answer options sharing the recommended list are not work; items with their own Done when are.
  const mixed = recommendations("1. **Queue uploads**. Done when: a crash loses nothing.\n2. **Retry uploads**. Done when: throttled uploads succeed.\n\n1. Start with the queue\n2. Start with retries\n\nWhich should I start with?");
  assert.equal(mixed.source, "recommended");
  assert.deepEqual(mixed.items.map((item) => item.title), ["Queue uploads", "Retry uploads"]);
  // The whole-reply fallback never reads fenced code for its title or Done when.
  const fenced = recommendations("```\nDone when: from the code\n```\nMove the cache. Done when: it lives in Redis.\n\nDone when: the old store is gone.");
  assert.equal(fenced.source, "reply");
  assert.equal(fenced.items[0].doneWhen, "the old store is gone.");
  assert.match(fenced.items[0].context, /Done when: from the code/);
  const codeFirst = recommendations("```\nrm -rf build\n```\nRebuild the site.");
  assert.equal(codeFirst.items[0].title, "Rebuild the site");
  // Linear on long runs of spaces wherever they sit.
  for (const input of [
    (spaces) => `1. Fix it${spaces}x\n2. b done when${spaces}x`,
    (spaces) => `1. a${spaces}b\n   Done when: ok`,
    (spaces) => `1. a\n   -${spaces}x\n   Done when: ok`,
    (spaces) => `- a${spaces}b`,
    (spaces) => `Which?${spaces}x\n\n- A\n- B`,
  ]) {
    assertLinear(recommendations, (n) => input(" ".repeat(n)));
  }
});

test("the thread's list follows only its own thread and the issues it filed", () => {
  const filed = filedIssueIds([
    { key: "p1-a", filed_at: "", readable: true, issue: { id: "iss_mine", identifier: "ATL-1", title: "", status: "triage", priority: 0 } },
    { key: "p1-b", filed_at: "", readable: false },
    { key: "p1-c", filed_at: "", readable: true, issue_deleted: true },
  ]);
  assert.deepEqual([...filed], ["iss_mine"]);
  assert.ok(followsEvent({ type: "issue.updated", issue_id: "iss_mine" }, "thr_1", filed));
  assert.ok(followsEvent({ type: "issue.dismissed", issue_id: "iss_mine" }, "thr_1", filed));
  assert.ok(followsEvent({ type: "thread.updated", thread_id: "thr_1" }, "thr_1", filed));
  // Another project's issue, another thread, an id-less sync event, an unrelated type: no read.
  assert.equal(followsEvent({ type: "issue.updated", issue_id: "iss_elsewhere" }, "thr_1", filed), false);
  assert.equal(followsEvent({ type: "issue.created", issue_id: "iss_new" }, "thr_1", filed), false);
  assert.equal(followsEvent({ type: "thread.updated", thread_id: "thr_2" }, "thr_1", filed), false);
  assert.equal(followsEvent({ type: "issue.updated" }, "thr_1", filed), false);
  assert.equal(followsEvent({ type: "task.updated", issue_id: "iss_mine" }, "thr_1", filed), false);
});

/** A filing store on a hand-driven clock, with answers the test resolves. */
function harness() {
  // Date.now() can be set back; timers run on elapsed time, as in a browser.
  const clock = { now: 1_000_000, elapsed: 0 };
  const timers = new Map();
  let nextTimer = 1;
  const storage = new Map();
  const calls = [];
  const store = createFilingStore({
    read: (owner) => storage.get(owner) ?? null,
    write: (owner, raw) => storage.set(owner, raw),
    file: (thread, projectId, inputs) => new Promise((resolve, reject) => calls.push({ thread, projectId, inputs, resolve, reject })),
    now: () => clock.now,
    setTimer: (run, ms) => {
      const id = nextTimer++;
      timers.set(id, { run, at: clock.elapsed + ms });
      return id;
    },
    clearTimer: (id) => timers.delete(id),
  });
  /** Moves the clock; `fire` sets when timers fire instead, as a browser may. */
  const advance = (ms, fire = clock.elapsed + ms) => {
    clock.now += ms;
    clock.elapsed += ms;
    for (const [id, timer] of [...timers]) {
      if (timer.at <= fire) {
        timers.delete(id);
        timer.run();
      }
    }
  };
  const single = () => openFiling(1, [{ title: "Queue uploads", context: "", doneWhen: "nothing is lost" }], "prj_a", () => "p1-k");
  return { clock, timers, storage, calls, store, advance, single };
}

const filedAnswer = (key) => ({
  project_id: "prj_a",
  results: [{ key, outcome: "created", issue: { id: "iss_1", identifier: "ATL-1", title: "Queue uploads", status: "triage", priority: 0 } }],
});

test("a hold that is due always files: on time, after an early timer, a missed timer or a clock moved back", async () => {
  // On time.
  let h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  assert.equal(h.store.filingOf("thr", 1).phase, "holding");
  h.advance(UNDO_MS - 1);
  assert.equal(h.calls.length, 0);
  h.advance(1);
  assert.equal(h.calls.length, 1);
  assert.equal(h.store.filingOf("thr", 1).phase, "sending");

  // The timer fires 5 ms early: it waits the rest instead of stranding the hold.
  h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  for (const timer of h.timers.values()) timer.at -= 5;
  h.advance(UNDO_MS - 5);
  assert.equal(h.calls.length, 0);
  assert.equal(h.store.filingOf("thr", 1).phase, "holding");
  assert.equal(h.timers.size, 1, "re-armed");
  h.advance(5);
  assert.equal(h.calls.length, 1);

  // The browser never ran the timer (a frozen page): the sweep on return files it.
  h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  h.advance(UNDO_MS * 10, -1);
  assert.equal(h.calls.length, 0);
  h.store.sweep();
  assert.equal(h.calls.length, 1);
  h.store.sweep();
  assert.equal(h.calls.length, 1, "sent once");

  // The clock moved back an hour mid-window: the window is over, not an hour longer.
  h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  h.clock.now -= 3_600_000;
  h.advance(UNDO_MS);
  assert.equal(h.calls.length, 1);

  // A hold whose drafts can no longer go is an unsent draft again, never stuck holding.
  h = harness();
  h.store.load("usr_a");
  const held = startHold(h.single(), h.clock.now);
  h.store.put("thr", 1, { ...held, drafts: held.drafts.map((draft) => ({ ...draft, selected: false })) });
  h.advance(UNDO_MS);
  assert.equal(h.calls.length, 0);
  assert.equal(h.store.filingOf("thr", 1).phase, "idle");
  assert.equal(h.timers.size, 0);

  // Undo stops the timer; nothing goes.
  h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  h.store.undo("thr", 1);
  h.advance(UNDO_MS * 2);
  h.store.sweep();
  assert.equal(h.calls.length, 0);
  assert.equal(h.store.filingOf("thr", 1).phase, "idle");

  // The answer lands; the list is read again.
  h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  h.advance(UNDO_MS);
  const tick = h.store.filedTick();
  h.calls[0].resolve(filedAnswer("p1-k"));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(h.store.filedTick(), tick + 1);
  assert.equal(h.store.filingOf("thr", 1).filed["p1-k"].issue.identifier, "ATL-1");
});

test("a reload inside the window leaves an unsent draft, as decided: never a silent send", () => {
  const h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  h.store.hold("thr", 1);
  // The reload: a new store reads what this tab stored, with no timers.
  const after = createFilingStore({
    read: (owner) => h.storage.get(owner) ?? null,
    write: () => {},
    file: () => assert.fail("a reload sent the hold"),
    now: () => h.clock.now + UNDO_MS * 2,
    setTimer: () => assert.fail("a reload armed a timer"),
    clearTimer: () => {},
  });
  after.load("usr_a");
  after.sweep();
  assert.equal(after.filingOf("thr", 1).phase, "idle");
  assert.equal(after.filingOf("thr", 1).drafts[0].key, "p1-k", "the same key: a retry cannot file twice");
});

test("an answer after sign-out never lands in the next person's book", async () => {
  for (const next of ["usr_b", "usr_a"]) {
    const h = harness();
    h.store.load("usr_a");
    h.store.put("thr", 1, h.single());
    const sending = h.store.send("thr", 1);
    assert.equal(h.calls.length, 1);
    // Sign-out (App clears the stored copy), then someone signs in.
    h.store.reset();
    h.storage.delete("usr_a");
    h.store.load(next);
    const tick = h.store.filedTick();
    h.calls[0].resolve(filedAnswer("p1-k"));
    await sending;
    assert.equal(h.store.filingOf("thr", 1), undefined, `answer landed for ${next}`);
    assert.equal(h.storage.get(next), undefined);
    assert.equal(h.store.filedTick(), tick);
  }
  // A failure that comes back late is dropped too.
  const h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  const sending = h.store.send("thr", 1);
  h.store.reset();
  h.store.load("usr_b");
  h.calls[0].reject(Object.assign(new Error("gone"), { status: 409, code: "conflict" }));
  await sending;
  assert.equal(h.store.filingOf("thr", 1), undefined);
  assert.equal(h.storage.get("usr_b"), undefined);
});

test("a deleted thread's drafts are gone: its hold is not sent and a late answer is not kept", async () => {
  const h = harness();
  h.store.load("usr_a");
  h.store.put("thr", 1, h.single());
  const sending = h.store.send("thr", 1);
  h.store.put("thr", 3, { ...h.single(), reply: 3 });
  h.store.hold("thr", 3);
  h.store.put("other", 1, h.single());
  h.store.forget("thr");
  assert.equal(h.timers.size, 0);
  h.advance(UNDO_MS * 2);
  h.store.sweep();
  assert.equal(h.calls.length, 1, "the hold was sent");
  h.calls[0].resolve(filedAnswer("p1-k"));
  await sending;
  assert.deepEqual(h.store.threadFilings("thr"), []);
  assert.deepEqual(Object.keys(JSON.parse(h.storage.get("usr_a"))), ["other"]);
});
