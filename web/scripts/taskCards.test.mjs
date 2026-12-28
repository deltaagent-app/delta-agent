import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const {
  cardActions, cardedTasks, changesCard, changeStats, dialogLine, finishedShown, goOnBy, heldBy, limitGroups, limitWait, mayAsk,
  neededTasks, openRequest, pendingSecrets, reachableTasks, switchInput, taskTier, tasksByTier, touchesRequest, waitsForReset,
} = await import("../src/lib/taskCards.ts");

const action = (id, name, task, state = "done") => ({ id, name, state, ...(task ? { tasks: [{ id: task }] } : {}) });

test("each started task has one card, on the newest action that set it to work", () => {
  const messages = [
    { actions: [action("a1", "start_issue", "one"), action("a2", "start_task", "two"), action("a3", "reply_task", "one")] },
    {},
    { actions: [action("a4", "retry_task", "one"), action("a5", "stop_task", "two")] },
    // Neither one that waits or failed, nor one out of the reader's reach.
    { actions: [action("a6", "retry_task", "two", "waiting"), action("a7", "retry_task", "two", "failed"), action("a8", "start_task")] },
  ];
  assert.deepEqual(cardActions(messages), { one: "a4", two: "a2" });
  assert.deepEqual(cardActions([]), {});
});

test("a question about the code has its task's card, and the next one takes it along", () => {
  assert.deepEqual(cardActions([{ actions: [action("a1", "ask_code", "one")] }, { actions: [action("a2", "ask_code", "one")] }]), { one: "a2" });
});

test("a card follows its own task, and the queue while the task is in it", () => {
  assert.equal(changesCard({ type: "task.updated", task_id: "one" }, "one", false), true);
  assert.equal(changesCard({ type: "message.appended", task_id: "two" }, "one", true), false);
  assert.equal(changesCard({ type: "queue.updated" }, "one", true), true);
  assert.equal(changesCard({ type: "queue.updated" }, "one", false), false);
  assert.equal(changesCard({ type: "thread.updated", thread_id: "t" }, "one", true), false);
});

test("the card of a done task follows the issue that is left to close", () => {
  assert.equal(changesCard({ type: "issue.updated", issue_id: "i" }, "one", false, "i"), true);
  assert.equal(changesCard({ type: "issue.updated", issue_id: "other" }, "one", false, "i"), false);
  assert.equal(changesCard({ type: "issue.updated", issue_id: "i" }, "one", false), false);
  assert.equal(changesCard({ type: "thread.updated" }, "one", false), false);
});

test("changed files count only the task's own work in a shared checkout", () => {
  const files = [{ additions: 3, deletions: 1, touched: true }, { additions: 10, deletions: 0 }];
  assert.deepEqual(changeStats({ mode: "snapshot", attributed: true, files }), { files: 1, additions: 3, deletions: 1 });
  assert.deepEqual(changeStats({ mode: "snapshot", files }), { files: 2, additions: 13, deletions: 1 });
  assert.deepEqual(changeStats({ mode: "worktree", files: [] }), { files: 0, additions: 0, deletions: 0 });
});

/* ── What the tasks of a thread ask, above its message box ──────────────── */

// Shaped like what the server parses off each agent's screen.
const DIALOGS = {
  claude: {
    id: "c", title: "Bash command", question: "Do you want to proceed?", context: "go test ./...\nRun the tests",
    options: [{ index: 0, label: "Yes" }, { index: 1, label: "No" }], request: { kind: "command", command: "go test ./..." },
  },
  codex: {
    id: "x", question: "Would you like to run the following command?", context: "$ npm install\n  --save-dev vite",
    options: [{ index: 0, label: "Yes, proceed", key: "y" }, { index: 1, label: "No", key: "esc" }],
    request: { kind: "command", lines: ["npm install", "--save-dev vite"] },
  },
  opencode: {
    id: "o", question: "Which checks should run before the merge?", multi: true,
    options: [{ index: 0, label: "Unit tests", checked: true }, { index: 1, label: "Lint", checked: false }],
  },
  agy: {
    id: "a", title: "File access", question: "Allow access to this file?", context: "Read: /tmp/demo/.git",
    options: [{ index: 0, label: "Yes, allow access" }, { index: 1, label: "No, deny access" }],
  },
};

test("a request of every agent can be decided in the thread, and one line names it", () => {
  const lines = Object.entries(DIALOGS).map(([agent, dialog]) => {
    assert.equal(heldBy({ status: "needs_input", dialog }), "dialog", agent);
    return dialogLine(dialog);
  });
  assert.deepEqual(lines, [
    "go test ./...", "npm install", "Which checks should run before the merge?", "Allow access to this file? Read: /tmp/demo/.git",
  ]);
  const edit = { ...DIALOGS.claude, request: { kind: "edit", paths: ["web/app.ts"] } };
  assert.equal(dialogLine(edit), "web/app.ts");
  assert.equal(dialogLine({ title: "Trust this folder", context: "one\ntwo" }), "Trust this folder");
  assert.equal(dialogLine({ context: "\n one\ntwo" }), "one");
});

test("a screen that could not be read is no dialog to answer, and a settled task asks nothing", () => {
  assert.equal(heldBy({ status: "needs_input" }), "unread");
  assert.equal(heldBy({ status: "needs_input", spend: { paused: true } }), "spend");
  assert.equal(heldBy({ status: "needs_input", spend: { paused: true }, dialog: DIALOGS.agy }), "dialog");
  // Answered here, in Work or on another device: the next read says so.
  for (const status of ["queued", "running", "waiting", "review", "done", "failed", "stopped"]) {
    assert.equal(heldBy({ status, dialog: DIALOGS.claude }), null, status);
  }
});

test("every task the thread started is followed, however far back it is", () => {
  const plan = { items: [{ start: action("p1", "start_issue", "planned") }, {}] };
  // Far past the turns that the thread draws at first (TURN_WINDOW in ChatPane.tsx).
  const later = Array.from({ length: 200 }, () => ({}));
  const messages = [
    { plans: [plan], actions: [action("a1", "start_task", "one"), action("a2", "start_task", "two", "waiting")] },
    { actions: [action("a3", "ask_code", "three")] }, ...later, { actions: [action("a4", "retry_task", "planned")] },
  ];
  assert.deepEqual(cardedTasks(messages).map(({ task, action: { id } }) => [task.id, id]), [["planned", "a4"], ["one", "a1"], ["three", "a3"]]);
  // A task out of the person's reach is not named by the server: nothing is asked for it.
  assert.deepEqual(cardedTasks([{ actions: [{ id: "a1", name: "start_task", state: "done" }] }]), []);
});

test("of several that wait one is open: the first, the person's pick, or none once closed", () => {
  const waiting = ["one", "two", "three"];
  assert.equal(openRequest(waiting, undefined), "one");
  assert.equal(openRequest(waiting, "three"), "three");
  assert.equal(openRequest(waiting, null), undefined);
  assert.equal(openRequest(["one", "two"], "three"), "one", "the picked one was settled elsewhere");
  assert.equal(openRequest([], "three"), undefined);
});

test("the request open beside the chat has no second form above the message box", () => {
  const waiting = ["one", "two", "three"];
  assert.equal(openRequest(waiting, undefined, "one"), undefined);
  assert.equal(openRequest(waiting, undefined, "two"), undefined, "no other opens by itself");
  assert.equal(openRequest(waiting, "two", "two"), undefined);
  assert.equal(openRequest(waiting, "three", "two"), "three", "the person opened another one there");
  assert.equal(openRequest(waiting, null, "two"), undefined);
  // Settled in Work or on another device, or never a request: the bar holds nothing back.
  assert.equal(openRequest(["two", "three"], undefined, "one"), "two");
  assert.equal(openRequest(["two", "three"], "one", "one"), "two");
});

/* ── Every task of a thread, beside the chat ────────────────────────────── */

const started = (id, project = "atlas-api") => ({ ...action(`start-${id}`, "start_task", id), project: { id: "p", name: project } });
const row = (id, status, asks = false) => ({ id, status, asks });
const ids = (tiers) => Object.fromEntries(Object.entries(tiers).map(([tier, tasks]) => [tier, tasks.map(({ id }) => id)]));

test("a thread without tasks has none to show, and one of a lost project is not there at all", () => {
  assert.deepEqual(reachableTasks([]), []);
  assert.deepEqual(reachableTasks([{ content: "Hello" }, { actions: [action("a1", "create_issue")] }]), []);
  const lost = { ...started("two"), project: { id: "p" } };
  assert.deepEqual(reachableTasks([{ actions: [started("one"), lost] }]).map(({ task }) => task.id), ["one"]);
  // The server leaves out the task itself too.
  assert.deepEqual(reachableTasks([{ actions: [{ id: "a", name: "start_task", state: "done", project: { id: "p" } }] }]), []);
});

test("the tasks of turns the page does not draw are there, in the order they were started", () => {
  const messages = [{ actions: [started("one"), started("two")] }, ...Array.from({ length: 200 }, () => ({})), { actions: [started("three")] }];
  assert.deepEqual(reachableTasks(messages).map(({ task }) => task.id), ["one", "two", "three"]);
});

test("work to review and a failure wait only while the server says the thread needs its person for them", () => {
  const needs = { reason: "failed", task: { id: "one" }, others: [{ reason: "review", task: { id: "two" } }, { reason: "proposal" }] };
  assert.deepEqual([...neededTasks(needs)], ["one", "two"]);
  assert.deepEqual([...neededTasks(undefined)], []);
  const needed = neededTasks(needs);
  assert.equal(taskTier(row("one", "failed"), needed), "waiting");
  assert.equal(taskTier(row("two", "review"), needed), "waiting");
  assert.equal(taskTier(row("other", "failed"), needed), "finished", "set aside, or not this person's to settle");
  assert.equal(taskTier(row("other", "review"), needed), "active");
  assert.equal(taskTier(row("one", "running"), needed), "active", "retried since the thread was read");
  assert.equal(taskTier(row("one", "needs_input"), needed), "waiting", "its request is still being read");
  assert.equal(taskTier(row("other", "needs_input"), needed), "active", "a viewer cannot answer it");
});

test("a request settled elsewhere leaves the waiting ones at once", () => {
  const needed = neededTasks({ reason: "question", task: { id: "one" } });
  assert.equal(taskTier(row("one", "needs_input", true), needed), "waiting");
  assert.equal(taskTier(row("one", "running"), needed), "active");
  assert.equal(taskTier(row("one", "done"), needed), "finished");
});

test("one task and many: what waits comes first, then what goes on, then what is over", () => {
  assert.deepEqual(ids(tasksByTier([row("one", "queued")], new Set())), { waiting: [], active: ["one"], finished: [] });
  const tasks = [
    row("done-old", "done"), row("failed-needed", "failed"), row("running", "running"), row("failed-old", "failed"), row("review", "review"),
    row("asks", "needs_input", true), row("stopped", "stopped"), row("queued", "queued"), row("secret", "running", true), row("done-new", "done"),
  ];
  assert.deepEqual(ids(tasksByTier(tasks, new Set(["failed-needed", "review"]))), {
    waiting: ["asks", "secret", "review", "failed-needed"],
    active: ["running", "queued"],
    finished: ["failed-old", "done-new", "stopped", "done-old"],
  });
});

test("many finished tasks fold, and never for a single one more", () => {
  assert.deepEqual([0, 3, 4, 5, 40].map(finishedShown), [0, 3, 4, 3, 3]);
});

test("a task is read when its request can have changed, and after a reconnect or a change of access", () => {
  for (const type of ["task.needs_input", "task.question", "task.updated", "task.deleted", "run.updated"]) {
    assert.equal(touchesRequest({ type, task_id: "one" }, "one"), true, type);
    assert.equal(touchesRequest({ type, task_id: "two" }, "one"), false, type);
  }
  assert.equal(touchesRequest({ type: "message.appended", task_id: "one" }, "one"), false);
  assert.equal(changesCard({ type: "users.updated" }, "one", false), true);
  // The thread is read again after a reconnect: a status that moved meanwhile counts.
  // One that failed may have reached a usage limit at its start.
  for (const status of ["queued", "running", "needs_input", "review", "failed"]) assert.equal(mayAsk(status, false), true, status);
  for (const status of ["done", "stopped"]) {
    assert.equal(mayAsk(status, false), false, status);
    assert.equal(mayAsk(status, true), true, `${status}, retried in Work`);
  }
});

test("only an admin decides on the secrets a task asks for", () => {
  const secret_requests = [{ id: "s1", status: "pending" }, { id: "s2", status: "approved" }];
  assert.deepEqual(pendingSecrets({ secret_requests }, true).map(({ id }) => id), ["s1"]);
  assert.deepEqual(pendingSecrets({ secret_requests }, false), []);
  assert.deepEqual(pendingSecrets({}, true), []);
});

const stopped = (id, more = {}) => ({
  id, status: "review", limit_stop: { kind: "claude", account: "default", label: "Claude Code (Default)", window: "5-hour", since: "2026-12-20T12:00:00Z", ...more },
});

test("a reached limit is no request, and a request is no reached limit", () => {
  const { limit_stop } = stopped("one");
  // The menu on the screen is the CLI's own.
  assert.equal(heldBy({ status: "needs_input", dialog: DIALOGS.agy, limit_stop }), null);
  assert.equal(heldBy({ status: "needs_input", limit_stop }), null);
  assert.deepEqual(limitGroups([{ id: "one", status: "needs_input", dialog: DIALOGS.claude }]), []);
});

test("tasks on one limit are one suggestion, the first reset leads, and another limit has its own", () => {
  const groups = limitGroups([
    stopped("one", { resets_at: "2026-12-20T16:00:00Z" }),
    stopped("two", { queued: true, resets_at: "2026-12-20T15:59:00Z" }),
    stopped("work", { account: "acc_work" }),
    stopped("weekly", { window: "Weekly" }),
    stopped("remote", { runner: "rnr_1" }),
    stopped("over", { reset: true }),
    { id: "fine", status: "running" },
  ]);
  assert.deepEqual(groups.map(({ tasks }) => tasks.map(({ id }) => id)), [["one", "two"], ["work"], ["weekly"], ["remote"], ["over"]]);
  assert.equal(groups[0].stop.resets_at, "2026-12-20T15:59:00Z");
});

test("a limit waited out asks again once it has reset, for a new task and at the next stop", () => {
  const [one, two] = [stopped("one"), stopped("two")];
  const waits = [limitWait(one)];
  const waiting = (...tasks) => waitsForReset(limitGroups(tasks)[0], waits);
  assert.equal(waiting(one), true);
  assert.equal(waiting(one, two), false);
  assert.equal(waiting(stopped("one", { reset: true })), false);
  assert.equal(waiting(stopped("one", { since: "2026-12-21T12:00:00Z" })), false);
});

test("a switch asks for what was recommended, with an account for Claude alone", () => {
  assert.deepEqual(switchInput({ kind: "claude", account: "acc_work", model: "claude-opus-5-6", effort: "high" }),
    { agent_kind: "claude", agent_account: "acc_work", agent_model: "claude-opus-5-6", agent_effort: "high" });
  assert.deepEqual(switchInput({ kind: "codex", account: "", model: "gpt-6.2-sol" }), { agent_kind: "codex", agent_model: "gpt-6.2-sol", agent_effort: "" });
});

test("after the reset an open session gets a message, an ended one a new start, and a menu is for Work", () => {
  assert.equal(goOnBy({ status: "review", run: { status: "running" } }), "message");
  assert.equal(goOnBy({ status: "review", run: { status: "ended" } }), "retry");
  assert.equal(goOnBy({ status: "failed", run: { status: "ended" } }), "retry");
  assert.equal(goOnBy({ status: "needs_input", run: { status: "needs_input" } }), null);
  assert.equal(goOnBy({ status: "queued" }), null);
});
